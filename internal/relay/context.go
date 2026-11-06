package relay

import "fmt"

// 上下文超限的处理策略。
const (
	// ContextPolicyOff 不做校验，完全交给上游判断。
	ContextPolicyOff = "off"
	// ContextPolicyReject 估算超出时直接返回可读的错误（默认）。
	ContextPolicyReject = "reject"
	// ContextPolicyTruncate 自动裁剪最早的历史消息，必要时压缩超长单条后继续调用。
	ContextPolicyTruncate = "truncate"
)

// DefaultSafetyPercent 是默认的上下文安全系数（百分比）：
// 只用窗口的该比例容纳输入，其余留给输出与估算误差。
const DefaultSafetyPercent = 90

// compressionMarker 是压缩单条超长消息时插入的中段省略标记。
const compressionMarker = "\n\n…（中间内容因超出上下文预算已省略）…\n\n"

// ContextPlan 是一次请求的上下文容量规划结果。
type ContextPlan struct {
	Limit   int  `json:"limit"`   // 模型上下文窗口，0 表示未知
	Budget  int  `json:"budget"`  // 本次可用于输入的预算
	Used    int  `json:"used"`    // 估算的输入 token（Applied 时为裁剪后的值）
	Fits    bool `json:"fits"`    // 是否装得下
	OverBy  int  `json:"over_by"` // 超出预算多少
	Trimmed int  `json:"trimmed"` // 被裁掉的消息条数
	Applied bool `json:"applied"` // 是否真的执行了裁剪/压缩
	// Compressed 表示对某条超长消息做了「保留头尾、中段省略」压缩。
	Compressed bool `json:"compressed,omitempty"`
	// CompressedChars 是被省略掉的字符数。
	CompressedChars int `json:"compressed_chars,omitempty"`
}

// ContextError 表示估算输入超过了模型可用的上下文预算。
type ContextError struct {
	Limit  int
	Budget int
	Used   int
	// MinUsed 是自动裁剪/压缩后仍需的最小 token 数；0 表示未尝试或已装下。
	MinUsed int
}

func (e *ContextError) Error() string {
	msg := fmt.Sprintf("输入约 %d tokens，超过模型上下文可用预算 %d（窗口 %d）。"+
		"可精简历史消息或输入内容，或改用上下文更大的模型；"+
		"也可以在「设置 → 上下文超限策略」里改为自动裁剪。",
		e.Used, e.Budget, e.Limit)
	if e.MinUsed > e.Budget {
		msg += fmt.Sprintf("（已尝试自动裁剪历史并压缩超长消息，仍需约 %d tokens）", e.MinUsed)
	}
	return msg
}

// PlanContext 评估请求相对模型上下文窗口的占用，并按策略调整消息列表。
// 返回的输入是调整后的副本，原输入不会被修改；limit<=0 或策略为 off 时原样返回。
//
// truncate 策略下依次：按「工具调用组」从最早的历史开始裁剪 →
// 只剩一条非系统消息仍超预算时，对它做保留头尾的压缩 →
// 仍装不下才返回 ContextError（绝不带着估算超限的请求去撞上游 400）。
//
// 裁剪结果会同时写回 Messages 与 Raw["messages"]：OpenAI 兼容适配器以 Raw
// 为基底组包，而请求体必然自带 messages，只改 Messages 会被静默覆盖
// （prompt.go 记录过前置提示词失效的同款坑）。
func PlanContext(in *ChatInput, limit, safetyPercent int, policy string) (*ChatInput, ContextPlan, error) {
	plan := ContextPlan{Limit: limit}
	if in == nil {
		plan.Fits = true
		return in, plan, nil
	}
	plan.Used = EstimateChatTokens(in)
	if limit <= 0 || policy == ContextPolicyOff {
		// 窗口未知或已关闭校验：不拦截，只回报估算结果。
		plan.Fits = true
		plan.Budget = limit
		return in, plan, nil
	}
	if safetyPercent <= 0 || safetyPercent > 100 {
		safetyPercent = DefaultSafetyPercent
	}
	budget := limit * safetyPercent / 100
	plan.Budget = budget
	if plan.Used <= budget {
		plan.Fits = true
		return in, plan, nil
	}
	plan.OverBy = plan.Used - budget
	if policy != ContextPolicyTruncate {
		plan.Fits = false
		return in, plan, &ContextError{Limit: limit, Budget: budget, Used: plan.Used}
	}

	out := trimMessages(in, budget)
	if out == nil {
		plan.Fits = false
		return in, plan, &ContextError{Limit: limit, Budget: budget, Used: plan.Used}
	}
	if out.used > budget {
		ce := &ContextError{Limit: limit, Budget: budget, Used: plan.Used}
		if out.removed > 0 || out.compressedIdx >= 0 {
			ce.MinUsed = out.used
		}
		plan.Fits = false
		return in, plan, ce
	}
	if out.removed == 0 && out.compressedIdx < 0 {
		plan.Fits = false
		return in, plan, &ContextError{Limit: limit, Budget: budget, Used: plan.Used}
	}

	cp := *in
	cp.Messages = out.msgs
	if raw := syncRawMessages(in, out); raw != nil {
		cp.Raw = raw
	}
	plan.Used = out.used
	plan.Trimmed = out.removed
	plan.Compressed = out.compressedIdx >= 0
	plan.CompressedChars = out.compressedChars
	plan.Applied = true
	plan.Fits = true
	plan.OverBy = 0
	return &cp, plan, nil
}

// trimOutcome 是一次裁剪/压缩决策的结果。
type trimOutcome struct {
	msgs    []ChatMessage
	idx     []int // msgs[i] 对应原始 in.Messages[idx[i]]，用于按原样回写 Raw
	removed int
	used    int // 裁剪/压缩后的估算用量
	// compressedIdx 是被压缩的消息在 msgs 中的下标，-1 表示没有压缩。
	compressedIdx   int
	compressedText  string
	compressedChars int
}

// trimState 维护裁剪过程中的增量 token 账本。
//
// 删除只打 alive 标记、不物理搬移 slice（append(msgs[:i], msgs[i+1:]...)
// 每删一条都要搬后半段，超长会话下是 O(n²)），最后统一 collect 一次。
// total 始终等于 fixedTokens + Σ alive 的 tokens，删一条只做一次减法。
type trimState struct {
	msgs   []ChatMessage
	alive  []bool
	tokens []int
	total  int
	dialog int // 仍存活的非系统消息条数
	head   int // 第一条存活的非系统消息下标，随裁剪单调推进
}

func (s *trimState) nextHead(from int) int {
	for i := from; i < len(s.msgs); i++ {
		if s.alive[i] && !isSystemRole(s.msgs[i].Role) {
			return i
		}
	}
	return -1
}

// removeGroup 删除（标记）下标 i 的消息，并连带删除与之配对的工具调用/结果。
// 按 tool_call id 匹配而不是假设相邻位置，避免留下孤立 tool 消息、
// 或缺结果的 tool_calls 被上游直接拒绝。
func (s *trimState) removeGroup(i int) int {
	msg := s.msgs[i]
	ids := make(map[string]bool)
	if msg.Role == "assistant" {
		for _, tc := range msg.ToolCalls {
			if tc.ID != "" {
				ids[tc.ID] = true
			}
		}
	} else if msg.Role == "tool" && msg.ToolCallID != "" {
		ids[msg.ToolCallID] = true
		// 同一条 assistant 发起的并行调用，结果要一起删，否则仍会留下孤儿。
		for _, m := range s.msgs {
			if m.Role != "assistant" {
				continue
			}
			belongs := false
			for _, tc := range m.ToolCalls {
				if tc.ID == msg.ToolCallID {
					belongs = true
					break
				}
			}
			if belongs {
				for _, tc := range m.ToolCalls {
					if tc.ID != "" {
						ids[tc.ID] = true
					}
				}
			}
		}
	}

	kill := map[int]bool{i: true}
	if len(ids) > 0 {
		for j, m := range s.msgs {
			if !s.alive[j] || j == i {
				continue
			}
			if m.Role == "tool" && ids[m.ToolCallID] {
				kill[j] = true
				continue
			}
			if msg.Role == "tool" && m.Role == "assistant" {
				for _, tc := range m.ToolCalls {
					if ids[tc.ID] {
						kill[j] = true
						break
					}
				}
			}
		}
	}
	n := 0
	for j := range kill {
		if !s.alive[j] {
			continue
		}
		s.alive[j] = false
		s.total -= s.tokens[j]
		if !isSystemRole(s.msgs[j].Role) {
			s.dialog--
		}
		n++
	}
	return n
}

func (s *trimState) collect() ([]ChatMessage, []int) {
	msgs := make([]ChatMessage, 0, len(s.msgs))
	idx := make([]int, 0, len(s.msgs))
	for i, m := range s.msgs {
		if s.alive[i] {
			msgs = append(msgs, m)
			idx = append(idx, i)
		}
	}
	return msgs, idx
}

// trimMessages 从最早的历史消息开始裁剪，保留系统提示与最近的对话。
// 与旧实现的差别：增量算账 + 标记删除（整体 O(n)，旧实现每删一条都全量
// 重算 token 且搬移数组，是 O(n²)）、按 tool_call id 连带删除、
// 裁无可裁时尝试压缩唯一剩下的超长单条消息。
func trimMessages(in *ChatInput, budget int) *trimOutcome {
	if in == nil || len(in.Messages) == 0 {
		return nil
	}
	s := &trimState{
		msgs:   append([]ChatMessage(nil), in.Messages...),
		alive:  make([]bool, len(in.Messages)),
		tokens: make([]int, len(in.Messages)),
		total:  fixedTokens(in),
	}
	for i, m := range in.Messages {
		s.alive[i] = true
		s.tokens[i] = messageTokens(m)
		s.total += s.tokens[i]
		if !isSystemRole(m.Role) {
			s.dialog++
		}
	}
	s.head = s.nextHead(0)

	removed := 0
	for s.dialog > 1 && s.total > budget && s.head >= 0 {
		removed += s.removeGroup(s.head)
		s.head = s.nextHead(s.head)
	}

	out := &trimOutcome{used: s.total, removed: removed, compressedIdx: -1}
	compressedAt := -1
	if s.total > budget && s.head >= 0 {
		if text, chars, ok := compressAt(s, s.head, budget); ok {
			out.used = s.total
			compressedAt = s.head
			out.compressedText = text
			out.compressedChars = chars
		}
	}
	out.msgs, out.idx = s.collect()
	if compressedAt >= 0 {
		for i, orig := range out.idx {
			if orig == compressedAt {
				out.compressedIdx = i
				break
			}
		}
	}
	return out
}

// spliceRunes 保留前 60% + 后 40% 的字符，中间插入省略标记。
func spliceRunes(runes []rune, keep int) string {
	head := keep * 6 / 10
	tail := keep - head
	if tail <= 0 {
		return string(runes[:head]) + compressionMarker
	}
	return string(runes[:head]) + compressionMarker + string(runes[len(runes)-tail:])
}

// compressAt 对 s.msgs[i] 的纯文本内容做「保留头尾、中段省略」压缩，
// 让整份输入落进 budget。图片 / 工具调用 / 思考内容不压缩，交由上层报错，
// 免得悄悄破坏结构化语义。
func compressAt(s *trimState, i int, budget int) (string, int, bool) {
	msg := &s.msgs[i]
	if len(msg.ToolCalls) > 0 || msg.Reasoning != "" {
		return "", 0, false
	}
	for _, p := range msg.Parts {
		if p.Type == "image" {
			return "", 0, false
		}
	}
	runes := []rune(msg.Content)
	if len(runes) < 128 {
		return "", 0, false
	}
	// 摘掉 content 后的固定开销；新 content 的估算必须 <= contentBudget。
	without := s.total - EstimateTokens(msg.Content)
	contentBudget := budget - without
	if contentBudget <= EstimateTokens(compressionMarker)+8 {
		return "", 0, false
	}

	best, bestKeep := "", 0
	lo, hi := 0, len(runes)
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := spliceRunes(runes, mid)
		if EstimateTokens(cand) <= contentBudget {
			best, bestKeep = cand, mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best == "" || bestKeep >= len(runes) {
		return "", 0, false
	}

	oldTokens := s.tokens[i]
	msg.Content = best
	// Parts 也要同步：openAIMessages 在存在 Parts 时按分段重建 content，
	// 只改 Content 会让压缩在 wire 上失效。
	msg.Parts = []ContentPart{{Type: "text", Text: best}}
	s.tokens[i] = messageTokens(*msg)
	s.total += s.tokens[i] - oldTokens
	return best, len(runes) - bestKeep, true
}

// syncRawMessages 把裁剪/压缩结果写进一份 Raw 浅拷贝。
//
// 这是裁剪对 OpenAI 兼容渠道生效的关键：buildBody 以 in.Raw 为基底组包，
// 而 /v1/chat/completions 请求体必然自带 messages，只改 in.Messages 会被
// 客户端原始消息静默覆盖（见 prompt.go 开头记录的同类事故）。
// 对齐时按原始下标取回原 map，保留 reasoning_content / name 等未建模字段；
// 不对齐时退化为按结构化消息重建，宁可丢字段也不能让裁剪失效。
func syncRawMessages(in *ChatInput, out *trimOutcome) map[string]any {
	if in.Raw == nil {
		return nil // 程序化调用：buildBody 会走 in.Messages 兜底
	}
	raw := make(map[string]any, len(in.Raw))
	for k, v := range in.Raw {
		raw[k] = v
	}
	rawMsgs, ok := in.Raw["messages"].([]any)
	aligned := ok && len(rawMsgs) == len(in.Messages)
	var kept []any
	if aligned {
		kept = make([]any, 0, len(out.idx))
		for i, orig := range out.idx {
			if orig < 0 || orig >= len(rawMsgs) {
				aligned = false
				break
			}
			mv := rawMsgs[orig]
			if i == out.compressedIdx {
				mv = withRawContent(mv, out.compressedText)
			}
			kept = append(kept, mv)
		}
	}
	if !aligned {
		kept = make([]any, 0, len(out.msgs))
		for _, m := range openAIMessages(out.msgs) {
			kept = append(kept, m)
		}
	}
	raw["messages"] = kept
	return raw
}

// withRawContent 复制一条原始消息并替换 content，保持原有形态：
// 字符串仍是字符串，分段数组则收成单个 text 段。
func withRawContent(mv any, text string) any {
	m, ok := mv.(map[string]any)
	if !ok {
		return mv
	}
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	if _, isArray := cp["content"].([]any); isArray {
		cp["content"] = []any{map[string]any{"type": "text", "text": text}}
	} else {
		cp["content"] = text
	}
	return cp
}

// firstNonSystemIndex 返回第一条非系统消息的下标，没有则返回 -1。
func firstNonSystemIndex(msgs []ChatMessage) int {
	for i, m := range msgs {
		if !isSystemRole(m.Role) {
			return i
		}
	}
	return -1
}
