package api

import (
	"context"
	"errors"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbheartbeat.go — 账号每日「网页端活跃」心跳。
//
// 每个 workbuddy 账号每天随机一个时间点，用网页端形态发一条随机话题的
// 真实对话，然后重新排下一次（20~28 小时后，带随机抖动）。
//
// 设计取舍：
//   - 随机时间 + 随机话题：固定整点、固定内容是最容易被识别的机器特征；
//   - 每天只发一条：成本可忽略，也不会把观察期里的号打出异常频率；
//   - 失败不清零排期：网络抖动不该让账号「停摆」，但也累计失败次数，
//     连续失败到阈值就自动关掉，避免对死号每天白打一次。
//
// 它治不了已判定的封号（11140 是账号级），只是让还没被判定的号
// 不像个「注册完就扔」的空壳。

// wbHeartbeatPrompts 是话题池。都是普通的日常提问，不涉及工具调用、
// 不要求长输出——既像真人随手一问，也把每次的 token 成本压到最低。
var wbHeartbeatPrompts = []string{
	"今天有点闲，随便和我聊两句吧",
	"帮我写一句给同事的生日祝福，简短一点",
	"解释一下什么是向量数据库，用大白话",
	"推荐三本你觉得值得读的书，说一句理由",
	"把这句话改得委婉些：这个方案不行",
	"写个 Python 脚本，遍历目录下所有图片并按日期重命名",
	"什么是幂等？举个生活里的例子",
	"帮我想个周报开头，语气正常点",
	"用一句话说清 REST 和 RPC 的区别",
	"帮我列个三天两夜的杭州行程，别太赶",
	"这句话有语法问题吗：我昨天去了公司开会",
	"如何快速记住一个陌生人的名字？",
	"帮我把这段话压缩到 50 字以内：我们这次的目标是提升系统的稳定性，减少线上故障发生的频率，同时优化用户的整体体验",
	"解释一下什么是「技术债」，为什么大家都讨厌它",
	"给我三个提高专注力的小方法",
	"为什么冬天的静电特别多？",
	"帮我想五个适合团队破冰的问题",
	"用比喻解释什么是递归",
	"如果要学一门新语言，你会建议先学什么，为什么",
	"帮我写一段简单的 Git 提交说明",
	"什么是「第一性原理」？举个商业上的例子",
	"帮我起五个咖啡店的名字，风格干净一点",
	"解释一下为什么会下雨",
	"给我讲讲怎么判断一段代码写得好不好",
	"写一句适合发朋友圈的秋天句子",
	"如何跟一个很难沟通的人协作？",
	"帮我把「这件事我做不到」换成更专业的说法",
	"解释一下什么是缓存穿透，怎么避免",
	"推荐几个适合周末在家做的菜，简单点的",
	"为什么有些人记不住梦？",
	"帮我想三个能提升会议效率的规则",
	"用一句话解释什么是通货膨胀",
	"如何优雅地拒绝一个不合理的需求？",
	"帮我写个正则，匹配以 http 开头的网址",
	"解释一下什么是「涌现」",
	"如果只能保留一个习惯，你会建议保留什么",
	"帮我把这段需求拆成三个开发任务：做一个用户反馈收集页面，支持上传截图，提交后进入审核流程",
	"什么是沉没成本？为什么人总是被它影响",
	"给我讲讲怎么有效地做笔记",
	"帮我写一句给项目组加油的话",
}

// wbHeartbeatInterval 是巡检间隔。心跳只要「当天内发出去」即可，
// 10 分钟粒度足够把随机时间落得比较自然，又不至于长期占着 goroutine。
const wbHeartbeatInterval = 10 * time.Minute

// wbHeartbeatMaxFails 连续失败到这个次数就自动关闭心跳，
// 免得对一个长期调不通的号每天白打一次。
const wbHeartbeatMaxFails = 5

// ---------- 拟人化排期 ----------

// 活跃时段窗口：真人不会半夜找 AI 聊天。20~28 小时的纯随机落点有约
// 三分之一概率掉进深夜，而「固定间隔 + 深夜活跃」正是最容易看出来的
// 机器特征之一。所有候选时间都过一遍 wbClampToActiveWindow 校正：
// 宁可少发一条，也不留「半夜秒回」的记录。
const (
	wbActiveFromMin = 8 * 60      // 08:00
	wbActiveToMin   = 23*60 + 30  // 23:30
)

// wbIsActiveHour 判断时刻（本地时区）是否落在人类活跃时段内。
func wbIsActiveHour(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	return m >= wbActiveFromMin && m < wbActiveToMin
}

// wbClampToActiveWindow 把落在深夜的候选点顺延到次日 08:00~09:30 的随机点；
// 已在窗口内的原样返回。真人的活跃度本来就有「夜里没人」这一刀切，
// 系统照做即可，不需要更精细的模型。
func wbClampToActiveWindow(t time.Time) time.Time {
	if wbIsActiveHour(t) {
		return t
	}
	y, mo, d := t.Date()
	next := time.Date(y, mo, d, wbActiveFromMin/60, wbActiveFromMin%60, 0, 0, t.Location()).
		Add(time.Duration(rand.Intn(90)) * time.Minute) // 08:00~09:30
	if !next.After(t) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// wbNextHeartbeatAt 排下一次心跳时间，四种形态：
//
//   - first：新号首条，40~160 分钟后，让账号当天就有活动痕迹；
//   - failed：上次没发出去，4~12 小时后重试——干等 24 小时只会让账号
//     空窗更久，而短期重试在真人眼里就是「刚才网不好，过会儿再聊」；
//   - inTrial：观察期内的号从简，固定 20~28 小时，不叠「一天两条 /
//     连休」的花样——新号先保证「有痕迹」，再谈「痕迹自然」；
//   - 常规：掷骰决定节奏，让活跃度曲线有真人那样的胖尾：
//     ~12% 今天晚点再发一条（3~6 小时后，仍须同日且在活跃窗口内，
//     否则作罢按正常排）；~12% 连休一天（44~56 小时）；其余 20~28 小时。
//
// 无论哪种形态，最后都过活跃窗口校正。
func wbNextHeartbeatAt(now time.Time, first, failed, inTrial bool) time.Time {
	var cand time.Time
	switch {
	case first:
		cand = now.Add(time.Duration(40+rand.Intn(121)) * time.Minute)
	case failed:
		cand = now.Add(time.Duration(4*60+rand.Intn(8*60+1)) * time.Minute)
	case inTrial:
		cand = now.Add(time.Duration(20*60+rand.Intn(8*60)) * time.Minute)
	default:
		switch roll := rand.Intn(100); {
		case roll < 12: // 今天晚点再发一条
			again := now.Add(time.Duration(3*60+rand.Intn(3*60+1)) * time.Minute)
			if again.Day() == now.Day() && wbIsActiveHour(again) {
				cand = again
				break
			}
			cand = now.Add(time.Duration(20*60+rand.Intn(8*60)) * time.Minute)
		case roll < 24: // 连休一天
			cand = now.Add(time.Duration(44*60+rand.Intn(13*60)) * time.Minute)
		default:
			cand = now.Add(time.Duration(20*60+rand.Intn(8*60)) * time.Minute)
		}
	}
	return wbClampToActiveWindow(cand)
}

// wbPickHeartbeatPrompt 从话题池随机挑一条，避开上一条。
// 「连续两天同一话题」概率虽小但可观测，挡掉它几乎零成本。
func wbPickHeartbeatPrompt(last string) string {
	n := len(wbHeartbeatPrompts)
	if n == 0 {
		return ""
	}
	for i := 0; n > 1 && i < 8; i++ {
		p := wbHeartbeatPrompts[rand.Intn(n)]
		if last == "" || p != last {
			return p
		}
	}
	return wbHeartbeatPrompts[rand.Intn(n)]
}

// wbStaggerSleep 是轮内账号间错峰用的可睡眠函数。抽成变量是为了单测能
// 把「等待」压缩成 no-op，同时又能断言它确实被调用过。
var wbStaggerSleep = func(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// wbHeartbeatStaggerBudget 是一轮内心跳错峰的总预算。一批账号同时到期时，
// 让它们之间隔 20~90 秒再发；超过预算的账号留下轮（10 分钟后），排期不
// 动不会丢。宁可少发一轮，也不能让 N 个号的心跳在同一分钟里连着发出去。
// 抽成变量是为了单测能把预算压到极小，验证「超预算即停」的分支。
var wbHeartbeatStaggerBudget = 5 * time.Minute

// wbHeartbeatLoop 心跳巡检循环。启动后等 3 分钟，避开启动自检与签到。
func (s *Server) wbHeartbeatLoop(ctx context.Context) {
	select {
	case <-time.After(3 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.wbHeartbeatRound(ctx)
		select {
		case <-time.After(wbHeartbeatInterval):
		case <-ctx.Done():
			return
		}
	}
}

// wbHeartbeatRound 扫一遍到期的账号并逐个发心跳。
// 账号之间带随机错峰（20~90 秒，总预算 5 分钟）：一批号同时到期时，
// 连着发出去就是「批量脚本」的指纹；错峰后每条的到达时间各自独立，
// 更像真人在不同时刻各自上线。超预算的账号留下轮，排期不动不会丢。
func (s *Server) wbHeartbeatRound(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	budget := wbHeartbeatStaggerBudget
	first := true
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled {
			continue
		}
		if p.Meta["access_token"] == "" {
			continue
		}
		// 被封的号发过去只会 403，纯浪费。
		if relay.WBIsRestricted(p) {
			continue
		}
		if p.Meta[relay.MetaHeartbeatOff] == "1" {
			continue
		}
		// 从没排过期的老账号（功能上线前就存在的）第一轮自动补一次排期，
		// 不用用户逐个点「开启」。显式关过的有 heartbeat_off 标记，不会误开。
		if p.Meta[relay.MetaHeartbeatNext] == "" {
			if err := s.wbStartHeartbeat(p); err == nil {
				log.Printf("[heartbeat] 渠道「%s」已排入每日心跳", p.Name)
			}
			continue
		}
		if !relay.WBHeartbeatDue(p) {
			continue
		}
		if !first {
			d := time.Duration(20+rand.Intn(71)) * time.Second
			if d > budget {
				log.Printf("[heartbeat] 本轮错峰预算用完，剩余账号下一轮再发")
				return
			}
			budget -= d
			if !wbStaggerSleep(ctx, d) {
				return // 服务要退了，剩下的留下轮
			}
		}
		first = false
		cctx, cancel := context.WithTimeout(ctx, 150*time.Second)
		res, herr := s.wbSendHeartbeat(cctx, p)
		cancel()
		if herr != nil {
			if wbShouldLog(p) {
				log.Printf("WARN: [heartbeat] 渠道「%s」心跳失败：%v", p.Name, herr)
			}
			continue
		}
		log.Printf("[heartbeat] 渠道「%s」已发送活跃消息（%s · %dms）：%s",
			p.Name, res.Model, res.LatencyMS, res.Reply)
	}
}

// wbSendHeartbeat 给单个账号发一条心跳，并把结果写回 Meta（含重排下一次）。
func (s *Server) wbSendHeartbeat(ctx context.Context, p store.Provider) (relay.WBHeartbeatResult, error) {
	var out relay.WBHeartbeatResult
	if s.wbHeartbeat != nil {
		// 单测注入：不真的打上游。流水照记——活动记录是主流程的一部分，
		// 不该因为「心跳是假的」就跳过（否则单测永远验不到流水这条链路）。
		res, err := s.wbHeartbeat(ctx, p)
		_ = s.wbRecordHeartbeat(p, res.Prompt, res.Reply, err == nil, err)
		s.wbLogActivity(p, store.WBActHeartbeat, err == nil, res.Model, res.Prompt, res.Reply,
			res.LatencyMS, wbErrorText(err))
		return res, err
	}

	model := s.wbPickProbeModel(p)
	if model == "" {
		err := errors.New("该渠道还没有模型库记录，无法挑心跳用的模型（请先拉取模型）")
		_ = s.wbRecordHeartbeat(p, "", "", false, err)
		s.wbLogActivity(p, store.WBActHeartbeat, false, "", "", "", 0, wbErrorText(err))
		return out, err
	}
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		_ = s.wbRecordHeartbeat(p, "", "", false, err)
		s.wbLogActivity(p, store.WBActHeartbeat, false, model, "", "", 0, wbErrorText(err))
		return out, err
	}
	prompt := wbPickHeartbeatPrompt(p.Meta[relay.MetaHeartbeatLastPrompt])
	out, err = relay.WBHeartbeat(ctx, acc, model, prompt)
	// 上游 401：令牌被服务端作废/轮换（JWT exp 仍有效）→ 强制刷新一次重试。
	if err != nil && relay.WBIsUnauthorized(err) && acc.RefreshToken != "" {
		if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
			acc = fresh
			out, err = relay.WBHeartbeat(ctx, acc, model, prompt)
		} else if ferr != nil {
			err = ferr
		}
	}
	// 代理不通要立刻处理：隔离这个出口并把这个号迁走，别等下一个巡检周期，
	// 否则接下来每次心跳都撞同一面墙，还会把这个号的活动记录打得全是失败。
	if err != nil && relay.IsProxyError(err) {
		s.wbNoteProxyFailure(p, err)
	}
	_ = s.wbRecordHeartbeat(p, prompt, out.Reply, err == nil, err)
	// 流水里必须同时留下「问了什么、答了什么」：面板的活动页就是靠这两列
	// 让人一眼看出这个号是真的在跟上游对话，而不是本地伪造的成功计数。
	s.wbLogActivity(p, store.WBActHeartbeat, err == nil, model, prompt, out.Reply, out.LatencyMS, wbErrorText(err))
	return out, err
}

// wbRecordHeartbeat 把一次心跳结果落到 Meta。
//
// 成功：累计 +1、连续失败清零、记回复摘要与本次话题、排下一次
// （含「一天两条 / 连休一天」的节奏抖动，全部落在活跃时段内）。
// 失败：连续失败 +1、4~12 小时后重排（短期恢复比干等一天更真人）；
// 判定账号受限则直接标记并关掉心跳；连续失败到阈值也关掉，避免对
// 长期不通的号每天白打。
func (s *Server) wbRecordHeartbeat(p store.Provider, prompt, reply string, ok bool, cause error) error {
	now := time.Now()
	inTrial := relay.WBInTrial(p)
	return s.wbPatchMeta(p, func(m map[string]string) {
		if ok {
			n, _ := strconv.Atoi(m[relay.MetaHeartbeatOK])
			m[relay.MetaHeartbeatOK] = strconv.Itoa(n + 1)
			m[relay.MetaHeartbeatFail] = "0"
			m[relay.MetaHeartbeatLast] = now.Format(time.RFC3339)
			if reply != "" {
				m[relay.MetaHeartbeatReply] = reply
			}
			if prompt != "" {
				m[relay.MetaHeartbeatLastPrompt] = prompt
			}
			m[relay.MetaHeartbeatNext] = wbNextHeartbeatAt(now, false, false, inTrial).Format(time.RFC3339)
			return
		}
		fails, _ := strconv.Atoi(m[relay.MetaHeartbeatFail])
		fails++
		m[relay.MetaHeartbeatFail] = strconv.Itoa(fails)
		m[relay.MetaHeartbeatNext] = wbNextHeartbeatAt(now, false, true, inTrial).Format(time.RFC3339)
		if cause != nil && relay.WBAccountRestricted(cause) {
			// 账号被判定了，心跳立刻停：继续发只会加深风控印象。
			m[relay.MetaHeartbeatOff] = "1"
			if m[relay.MetaRestrictedAt] == "" {
				readable := relay.WBErrReadable(cause)
				if readable == "" {
					readable = cause.Error()
				}
				m[relay.MetaRestrictedAt] = now.Format(time.RFC3339)
				m[relay.MetaRestrictedReason] = readable
				delete(m, relay.MetaTrialUntil)
			}
			return
		}
		if fails >= wbHeartbeatMaxFails {
			m[relay.MetaHeartbeatOff] = "1"
		}
	})
}

// wbStartHeartbeat 给渠道开启心跳排期（导入新账号时调用）。
func (s *Server) wbStartHeartbeat(p store.Provider) error {
	return s.wbPatchMeta(p, func(m map[string]string) {
		delete(m, relay.MetaHeartbeatOff)
		m[relay.MetaHeartbeatNext] = wbNextHeartbeatAt(time.Now(), true, false, relay.WBInTrial(p)).Format(time.RFC3339)
		m[relay.MetaHeartbeatFail] = "0"
	})
}

// ---------- HTTP ----------

// handleWBHeartbeat 手动触发一次心跳。
//
//	POST /api/providers/{id}/wb-heartbeat  {"action":"now"}    立刻发一条
//	POST /api/providers/{id}/wb-heartbeat  {"action":"on"}     开启每日心跳
//	POST /api/providers/{id}/wb-heartbeat  {"action":"off"}    关闭每日心跳
func (s *Server) handleWBHeartbeat(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持心跳")
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	_ = decodeBody(r, &req)

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "now", "":
		ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
		defer cancel()
		res, herr := s.wbSendHeartbeat(ctx, p)
		if herr != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "reason": herr.Error(),
				"restricted": relay.WBAccountRestricted(herr),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "model": res.Model, "reply": res.Reply, "latency_ms": res.LatencyMS,
		})

	case "on":
		if err := s.wbStartHeartbeat(p); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		fresh, _ := s.st.GetProvider(p.ID)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "status": "on", "next": fresh.Meta[relay.MetaHeartbeatNext],
		})

	case "off":
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaHeartbeatOff] = "1"
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "off"})

	default:
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "action 只支持 now / on / off")
	}
}
