package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 本文件负责「把一次主模型调用跑稳」：
//   - 自愈重试（裁剪历史 / 备用模型接力）与单轮时间预算；
//   - 上下文窗口自适应（工具结果回灌上限、输出 max_tokens）；
//   - 工具结果的结构化截断（保证回灌给模型的仍是合法 JSON）。

// agentChatSelfHeal 带自愈的主模型调用，解决「调用中途上游挂了/上下文超限导致整轮失败」：
//  1. 常规调用失败且历史偏长 → 裁剪历史（保留 system + 最近若干条）后用原模型重试一次；
//  2. 仍失败 → 在已启用且支持对话的模型里挑备用模型接力（最多 2 个），命中上下文类错误时
//     同样先裁剪再发。
//
// 每次降级都发一条 failover 轨迹，前端时间线可见；全部失败才把最后一个错误抛回循环。
// 只服务 Agent 自身（/v1 对外的模型是调用方指定的，不能擅自换）。
func (s *Server) agentChatSelfHeal(ctx context.Context, systemModel string, history []relay.ChatMessage, emitStep func(agentStep)) (*relay.ChatOutput, string, error) {
	try := func(modelName string, msgs []relay.ChatMessage) (*relay.ChatOutput, error) {
		m, ps, err := s.eng.ResolveAll(modelName)
		if err != nil {
			return nil, err
		}
		in := &relay.ChatInput{
			Model:    modelName,
			Messages: msgs,
			Options:  map[string]any{"temperature": 0.2, "max_tokens": agentMaxTokens(m)},
			Raw:      map[string]any{},
		}
		// 单轮主模型调用有独立上限：全局超时是给长流式请求用的（默认 600s），
		// 拿来当 agent 的一轮预算等于「界面卡十分钟」。挂起时尽快失败，
		// 让后面的整理上下文重试 / 备用模型接力有机会生效。
		callCtx := ctx
		if ctx != nil {
			var cancel context.CancelFunc
			callCtx, cancel = context.WithTimeout(ctx, agentCallBudget())
			defer cancel()
		}
		out, _, err := s.eng.Chat(callCtx, m, ps, in, nil)
		return out, err
	}

	out, err := try(systemModel, history)
	if err == nil {
		return out, systemModel, nil
	}

	// 1) 整理上下文重试：历史够长才值得裁，短历史重试也省不出多少。
	if compacted := compactAgentHistory(history, agentHistoryKeep); len(compacted) < len(history) {
		emitStep(agentStep{Action: "failover", OK: true,
			Summary: fmt.Sprintf("主模型「%s」调用失败（%s），已整理上下文 %d→%d 条重试",
				systemModel, truncateStr(err.Error(), 120), len(history), len(compacted))})
		if out2, err2 := try(systemModel, compacted); err2 == nil {
			return out2, systemModel, nil
		} else {
			err = err2
		}
	}

	// 2) 备用模型接力：启用的对话模型（排除当前主模型），最多试 2 个。
	list, lerr := s.st.ListModels()
	if lerr != nil {
		return nil, systemModel, err
	}
	msgs := history
	if ctxOverflowRe.MatchString(err.Error()) {
		msgs = compactAgentHistory(history, agentHistoryKeep)
	}
	tried := 0
	for _, mm := range list {
		if tried >= 2 {
			break
		}
		if !mm.Enabled || (mm.Capability != "" && mm.Capability != store.CapChat) || mm.Name == systemModel {
			continue
		}
		tried++
		emitStep(agentStep{Action: "failover", OK: true,
			Summary: fmt.Sprintf("切换备用模型「%s」重试（原模型错误：%s）", mm.Name, truncateStr(err.Error(), 120))})
		if out3, err3 := try(mm.Name, msgs); err3 == nil {
			return out3, mm.Name, nil
		} else {
			err = err3
		}
	}
	return nil, systemModel, err
}

// ctxOverflowRe 识别上下文长度类错误（各家措辞不一，中英都收）。
var ctxOverflowRe = regexp.MustCompile(`(?i)(context.{0,16}(length|window|overflow|exceed)|maximum context|too many tokens|token limit|prompt is too long|input is too long|length exceed|上下文(长度|超限|过长|溢出)|令牌(超出|超限)|超出.*上下文|请求体过长)`)

// agentCallBudgetSec 是一轮主模型调用的时间上限（秒）。超时即视为这次失败，
// 交给自愈逻辑重试或切备用模型，避免用户在界面上干等。
const agentCallBudgetSec = 90

func agentCallBudget() time.Duration {
	return time.Duration(agentCallBudgetSec) * time.Second
}

// agentHistoryKeep 是上下文超限自愈时保留的最近消息条数。
// 原先硬编码 12，偏小：裁剪后模型常常刚探测到的模型清单就丢了。
const agentHistoryKeep = 32

// compactAgentHistory 裁剪对话历史：保留首条（system 提示词）与最近 keep 条，
// 并追加一条裁剪说明让模型知道上文被截断过。历史不够长时原样返回。
func compactAgentHistory(history []relay.ChatMessage, keep int) []relay.ChatMessage {
	if len(history) <= keep+2 {
		return history
	}
	merged := make([]relay.ChatMessage, 0, keep+3)
	merged = append(merged, history[0])
	merged = append(merged, history[len(history)-keep:]...)
	merged = append(merged, relay.ChatMessage{Role: "user",
		Content: "[系统提示] 因上下文长度限制，早前对话已裁剪；请基于以上最近上下文继续当前任务。"})
	return merged
}

// agentResultDefaultRunes / agentResultCeilRunes 是工具结果回灌给主模型的字符（rune）上限。
// 原先写死 60000，对大上下文模型太小（list_models/list_catalog 一多就砍），对小上下文模型又可能撑爆单次调用。
// 现改为按主模型上下文窗口自适应（见 agentResultCap）：大窗口尽量给足，小窗口自动收口。
const (
	agentResultDefaultRunes = 60000  // 探不到上下文窗口时的兜底值
	agentResultCeilRunes    = 200000 // 无论如何不超过这么多 rune，避免单条结果吃掉整段上下文
)

// agentResultCap 按主模型的有效上下文窗口给出工具结果上限：约取窗口的 75% 折算成 rune，
// 给系统提示词 + 历史 + 输出留余量；窗口探不到时退回默认值。
func agentResultCap(m store.Model) int {
	if cl := m.EffectiveContextLength(); cl > 0 {
		v := cl * 3 / 4
		if v > agentResultCeilRunes {
			v = agentResultCeilRunes
		}
		return v
	}
	return agentResultDefaultRunes
}

// agentMaxTokens 是主模型单轮输出的 token 上限。
// 不显式设置时各家上游默认偏小（常见 1024~2048），agent 的最终回复或大段 markdown 会被截半，
// 表现为「agent 输出被截断」。这里给足预算；小上下文模型按比例收口，避免超过其输出能力被上游拒绝。
const agentOutTokensDefault = 8192

func agentMaxTokens(m store.Model) int {
	if cl := m.EffectiveContextLength(); cl > 0 && cl < agentOutTokensDefault*2 {
		v := cl / 4
		if v < 2048 {
			v = 2048
		}
		return v
	}
	return agentOutTokensDefault
}

// agentResultText 组装回灌给主模型的工具结果文本：优先完整 Detail（各工具的
// 全量 JSON），没有再用人类可读的 Summary。
//
// 截断策略：**按结构截断**，不按字符硬砍。
// 硬砍会把 JSON 数组砍成语法错误的一半，模型解析不了；
// 按数组元素边界截断则能保留完整可解析的前 N 条，并显式告知还剩多少。
func agentResultText(step agentStep, maxRunes int) string {
	text := strings.TrimSpace(step.Detail)
	if text == "" {
		text = step.Summary
	}
	r := []rune(text)
	if len(r) <= maxRunes {
		return text
	}
	return truncateAgentResultJSON(text, maxRunes)
}

// truncateAgentResultJSON 按 JSON 数组的元素边界截断，保证结果仍是合法 JSON。
// 不是数组时退回字符截断（但会补一句说明，避免模型误以为数据完整）。
func truncateAgentResultJSON(text string, maxRunes int) string {
	const note = "结果过长已按条目截断：以下是前 N 条，共 M 条。需要更多请用更精确的查询条件（如指定名称/筛选），不要基于不完整数据下结论。"

	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(text), &arr); err != nil {
		// 不是 JSON 数组：退回字符截断（按 rune 计数，避免中文被按字节算短导致多砍）。
		r := []rune(text)
		if len(r) > maxRunes {
			return string(r[:maxRunes]) + "\n…(" + note + ")"
		}
		return text
	}

	total := len(arr)
	kept := make([]json.RawMessage, 0, len(arr))
	used := 2 // '[' + ']'
	for _, item := range arr {
		// 按 rune 计，与 maxRunes(rune) 口径一致；原先 len(item) 数的是字节，
		// 中文结果每条被多算 2~3 倍体积，循环会提前 break → 数组被砍掉更多条目。
		cost := utf8.RuneCount(item)
		if len(kept) > 0 {
			cost++ // 逗号
		}
		if used+cost > maxRunes {
			break
		}
		kept = append(kept, item)
		used += cost
	}
	if len(kept) == total {
		// 实际没截掉什么（可能只是紧凑格式），直接用原文。
		return text
	}
	// 追加一条说明，让模型知道被截断了以及总量。
	meta, _ := json.Marshal(map[string]any{
		"_truncated": true,
		"_total":     total,
		"_returned":  len(kept),
		"_note":      note,
	})
	kept = append(kept, meta)
	out, err := json.Marshal(kept)
	if err != nil {
		return text
	}
	return string(out)
}
