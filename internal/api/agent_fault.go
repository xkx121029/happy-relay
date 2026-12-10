package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/relay"
)

// agent_fault.go —— Agent 驱动的渠道故障自愈。
//
// 背景：new-api 这类多通道网关在通道临时不可用时，会用 HTTP 200 + SSE error 帧
// 返回「伪成功」。relay 层已把这类错误转成标准 UpstreamError 走故障转移，并通过
// onAnomaly 回调把事件投递到这里。本文件让 Agent 在后台诊断、临时停用坏渠道、
// 持续监控直到恢复再自动启用——全程不阻塞真实请求。
//
// 设计约束（别破坏）：
//  1. 只读旁路：relay 转发不等待结果，Agent 挂掉/关掉都不影响网关主链路。
//  2. 强防抖：同一渠道 cooldown 内只处理一次，避免一次抖动触发几十次 Agent 调用。
//  3. 串行处理：一次只处理一个事件；Agent 自己调用 API 产生的后续异常进队列排队，
//     不会并发打爆系统级模型。
//  4. 全程可关：设置 agent_fault_heal=off 时回调直接丢弃事件，零 Agent 调用。

const (
	// agentFaultQueueSize 是异常事件队列容量；满了丢弃新事件（旁路，不能反压转发）。
	agentFaultQueueSize = 256
	// agentFaultDefaultCooldown 是同一渠道两次自愈之间的默认最小间隔。
	agentFaultDefaultCooldown = 5 * time.Minute
	// agentFaultHealBudget 是单渠道一次自愈流程的时间上限（含监控等待）。
	agentFaultHealBudget = 12 * time.Minute
	// agentFaultWatchInterval 是「被 Agent 停用渠道」的监控探测间隔。
	agentFaultWatchInterval = 30 * time.Second
	// agentFaultWatchOKRounds 是判断渠道恢复所需的连续成功探测次数。
	// 连续多次成功才恢复，避免偶发一次通又立刻被停用（抖动）。
	agentFaultWatchOKRounds = 2
	// agentFaultWatchMax 是单渠道最长监控时间，超时放弃并通知人工介入。
	agentFaultWatchMax = 2 * time.Hour
)

// faultWatchState 是一条被 Agent 停用渠道的监控状态。
type faultWatchState struct {
	okRounds int       // 连续成功探测次数
	since    time.Time // 开始监控的时刻（超时保护）
}

// agentFaultScheduler 是 Agent 故障自愈的后台调度器。
type agentFaultScheduler struct {
	s        *Server
	events   chan relay.AnomalyEvent
	mu       sync.Mutex
	lastRun  map[int64]time.Time        // 渠道上次受理自愈的时刻（防抖）
	watching map[int64]*faultWatchState // 被 Agent 停用、正在监控等待恢复的渠道
}

func newAgentFaultScheduler(s *Server) *agentFaultScheduler {
	return &agentFaultScheduler{
		s:        s,
		events:   make(chan relay.AnomalyEvent, agentFaultQueueSize),
		lastRun:  make(map[int64]time.Time),
		watching: make(map[int64]*faultWatchState),
	}
}

// StartFaultHeal 在 StartBackground 里调用。
// 无论开关是否打开都起看守循环：开关由 relay 回调侧判断，这里只消费已经投递的事件。
func (s *Server) StartFaultHeal(ctx context.Context) {
	if s.fault == nil {
		return
	}
	go s.fault.loop(ctx)
}

// enqueue 由 relay 的 onAnomaly 回调调用：非阻塞投递。
// 队列满时丢弃——旁路通知永远不能反压真实转发。
func (f *agentFaultScheduler) enqueue(ev relay.AnomalyEvent) {
	select {
	case f.events <- ev:
	default:
		log.Printf("[fault-heal] 事件队列已满，丢弃渠道 #%d 的异常通知", ev.ProviderID)
	}
}

// loop 串行消费异常事件 + 定期监控被停用的渠道。
// 单协程 = 天然串行，避免 Agent 并发调用打爆系统级模型。
func (f *agentFaultScheduler) loop(ctx context.Context) {
	ticker := time.NewTicker(agentFaultWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-f.events:
			// 投递进来后再查一次开关：用户可能在事件入队后关掉了。
			if !f.s.options().AgentFaultHeal {
				continue
			}
			if !f.admit(ev.ProviderID) {
				continue
			}
			f.handle(ctx, ev)
		case <-ticker.C:
			if !f.s.options().AgentFaultHeal {
				continue
			}
			f.watchRound(ctx)
		}
	}
}

// admit 做渠道级防抖：cooldown 内同渠道只受理一次。
func (f *agentFaultScheduler) admit(providerID int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	cd := agentFaultDefaultCooldown
	last, ok := f.lastRun[providerID]
	if ok && time.Since(last) < cd {
		return false
	}
	f.lastRun[providerID] = time.Now()
	// 顺手淘汰过期条目，避免长期运行 map 无限增长。
	for id, t := range f.lastRun {
		if time.Since(t) > cd*10 {
			delete(f.lastRun, id)
		}
	}
	return true
}

// handle 跑一次完整的 Agent 故障自愈流程。
func (f *agentFaultScheduler) handle(parent context.Context, ev relay.AnomalyEvent) {
	systemModel := f.s.st.GetSetting(SettingSystemModel, "")
	if systemModel == "" {
		log.Printf("[fault-heal] 未配置系统级 AI，跳过渠道 #%d 自愈", ev.ProviderID)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentFaultHealBudget)
	defer cancel()
	// 用独立 ctx（不挂 parent）：父 ctx 是服务生命周期，正常不会取消；
	// 但若服务在自愈中途退出，这里也会随进程结束，无需额外联动。
	_ = parent

	history := []relay.ChatMessage{
		{Role: "system", Content: agentSystemPrompt(true)},
		{Role: "user", Content: faultHealTaskPrompt(ev)},
	}
	log.Printf("[fault-heal] 开始处理渠道 #%d(%s) 异常：kind=%s code=%s model=%s upstream=%s",
		ev.ProviderID, ev.ProviderName, ev.Kind, ev.Code, ev.Model, ev.Upstream)

	resp, err := f.s.agentCore(ctx, systemModel, history, nil)
	if err != nil {
		log.Printf("[fault-heal] 渠道 #%d Agent 自愈失败：%v", ev.ProviderID, err)
		f.s.notifyAlert("fault-heal:"+ev.ProviderName, "渠道故障自愈失败",
			fmt.Sprintf("渠道：%s\n错误：%v\n请到「Agent」页手动处理。", ev.ProviderName, err))
		return
	}
	// 汇总 Agent 做过的事，推一条告警让用户知情（停用了哪个渠道、监控结论）。
	actions := make([]string, 0, len(resp.Steps))
	for _, step := range resp.Steps {
		if step.Action == "" {
			continue
		}
		status := "成功"
		if !step.OK {
			status = "失败"
		}
		summary := step.Summary
		if summary == "" {
			summary = step.Error
		}
		if len(summary) > 80 {
			summary = summary[:80] + "…"
		}
		actions = append(actions, fmt.Sprintf("- %s（%s）：%s", step.Action, status, summary))
	}
	detail := fmt.Sprintf("渠道：%s (#%d)\n异常：%s\n上游码：%s\n\nAgent 处理过程：\n%s\n\n结论：%s",
		ev.ProviderName, ev.ProviderID, ev.Message, ev.Code,
		strings.Join(actions, "\n"), resp.Reply)
	f.s.notifyAlert("fault-heal:"+ev.ProviderName, "渠道故障自愈已完成", detail)
	log.Printf("[fault-heal] 渠道 #%d 自愈完成：%d 步，结论=%s", ev.ProviderID, len(resp.Steps), resp.Reply)

	// Agent 若把渠道停用了，纳入后台监控：健康巡检会跳过 disabled 渠道，
	// 所以必须由这里持续探测，恢复后自动重新启用（见 watchRound）。
	f.maybeWatch(ev.ProviderID)
}

// maybeWatch 检查渠道当前是否已停用；是则纳入监控等待恢复。
func (f *agentFaultScheduler) maybeWatch(providerID int64) {
	p, err := f.s.st.GetProvider(providerID)
	if err != nil || p.Enabled {
		return
	}
	f.mu.Lock()
	if _, exists := f.watching[providerID]; !exists {
		f.watching[providerID] = &faultWatchState{since: time.Now()}
	}
	f.mu.Unlock()
	log.Printf("[fault-heal] 渠道 #%d 已被停用，纳入后台监控（每 %s 探测一次）", providerID, agentFaultWatchInterval)
}

// watchRound 探测所有被停用的渠道：连续成功 agentFaultWatchOKRounds 次后自动恢复，
// 超过 agentFaultWatchMax 仍未恢复则放弃监控并通知人工介入。
func (f *agentFaultScheduler) watchRound(ctx context.Context) {
	type target struct {
		id    int64
		state *faultWatchState
	}
	f.mu.Lock()
	targets := make([]target, 0, len(f.watching))
	for id, st := range f.watching {
		targets = append(targets, target{id: id, state: st})
	}
	f.mu.Unlock()

	for _, tg := range targets {
		select {
		case <-ctx.Done():
			return
		default:
		}
		// 超时放弃：长期没恢复的渠道不该无限占用探测资源。
		if time.Since(tg.state.since) > agentFaultWatchMax {
			f.unwatch(tg.id)
			f.s.notifyAlert("fault-heal-watch:"+fmt.Sprint(tg.id), "渠道监控超时，需人工介入",
				fmt.Sprintf("渠道 #%d 已停用超过 %d 小时仍未恢复，已停止自动监控，请到「渠道」页检查。",
					tg.id, int(agentFaultWatchMax.Hours())))
			continue
		}
		p, err := f.s.st.GetProvider(tg.id)
		if err != nil {
			f.unwatch(tg.id)
			continue
		}
		// 用户已手动启用：移出监控。
		if p.Enabled {
			f.unwatch(tg.id)
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res := probeProviderHealth(pctx, p)
		cancel()
		if res.ok {
			tg.state.okRounds++
		} else {
			tg.state.okRounds = 0
		}
		if tg.state.okRounds >= agentFaultWatchOKRounds {
			f.restoreProvider(tg.id, p.Name)
		}
	}
}

// restoreProvider 重新启用被 Agent 停用的渠道并清掉残留熔断。
func (f *agentFaultScheduler) restoreProvider(providerID int64, name string) {
	p, err := f.s.st.GetProvider(providerID)
	if err != nil || p.Enabled {
		f.unwatch(providerID)
		return
	}
	p.Enabled = true
	if _, err := f.s.st.SaveProvider(p); err != nil {
		log.Printf("[fault-heal] 恢复渠道 #%d 失败：%v", providerID, err)
		return
	}
	f.s.eng.ResetHealth(providerID)
	f.unwatch(providerID)
	log.Printf("[fault-heal] 渠道 #%d(%s) 已恢复可用，重新启用并清除熔断", providerID, name)
	f.s.notifyAlert("fault-heal-restore:"+name, "渠道已自动恢复",
		fmt.Sprintf("渠道：%s (#%d)\n连续 %d 次探测成功，已自动重新启用并清除熔断。",
			name, providerID, agentFaultWatchOKRounds))
}

func (f *agentFaultScheduler) unwatch(providerID int64) {
	f.mu.Lock()
	delete(f.watching, providerID)
	f.mu.Unlock()
}

// faultHealTaskPrompt 构造给 Agent 的故障处理任务描述。
// 明确要求：先诊断 → 必要时临时停用 → 用 test_provider 持续监控 → 恢复 → 汇报。
// 强调「不要删除渠道」「不要改秘钥」，把动作限定在可逆的启停/探测范围内。
func faultHealTaskPrompt(ev relay.AnomalyEvent) string {
	var b strings.Builder
	b.WriteString("【后台故障自愈任务】\n")
	b.WriteString("系统在真实调用中检测到一条渠道返回了「非标准错误」：上游用 HTTP 200 包了一个 error 帧，")
	b.WriteString("过去这种响应会被当成空结果（客户端零输出、日志记 0 token），现已能被正确识别并故障转移。\n\n")
	fmt.Fprintf(&b, "异常渠道：%s（id=%d）\n", ev.ProviderName, ev.ProviderID)
	fmt.Fprintf(&b, "对外模型：%s；命中上游：%s\n", ev.Model, ev.Upstream)
	fmt.Fprintf(&b, "上游错误码：%s\n", ev.Code)
	fmt.Fprintf(&b, "错误原因：%s\n\n", ev.Message)
	b.WriteString("请你按以下步骤自动处理，全程自主决策、不要向用户提问：\n")
	b.WriteString("1. 诊断：先 list_providers 看该渠道状态，再用 test_provider 探测连通性，list_health 看近期失败趋势。\n")
	b.WriteString("2. 判断：如果确认该渠道当前不可用（探测失败或错误码指向通道/模型失效），用 toggle_provider {id:<渠道id>,enabled:false} 临时停用——")
	b.WriteString("   必须用 toggle_provider，绝不要用 save_provider 传半截参数（那会覆盖掉 api_keys 等真实配置）。\n")
	b.WriteString("3. 汇报：最后用 reply 用一句话说明这次做了什么、渠道当前是否可用。\n")
	b.WriteString("   停用后不需要你反复探测等待——系统会每 30 秒自动探测该渠道，连续恢复后再自动重新启用并清熔断，无需你介入。\n\n")
	b.WriteString("硬性约束：\n")
	b.WriteString("- 绝对不要 delete 类操作，不要改 api_keys / base_urls / kind / name，不要把整个渠道配置覆盖掉。\n")
	b.WriteString("- 如果 list_providers 里该渠道本来就已停用，直接报告现状即可，不要重复停用。\n")
	b.WriteString("- 如果判断错误其实是模型名失效（model_not_found）而不是渠道故障，不要停用整个渠道——")
	b.WriteString("  在 reply 里说明是哪个上游模型名失效，建议检查模型绑定即可。\n")
	return b.String()
}
