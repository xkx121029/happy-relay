package relay

// 超长上下文处理的回归测试。
//
// 最关键的一条：PlanContext 只改 in.Messages 是不够的——buildBody 以
// in.Raw 为基底组包，而客户端请求体必然自带 messages，裁剪会被静默覆盖。
// 因此下面多个用例直接断言「组包结果里的 messages」，而不是中间状态。

import (
	"strings"
	"testing"
	"time"

	"happy-relay/internal/store"
)

func ctxRawChat(msgs ...map[string]any) *ChatInput {
	arr := make([]any, 0, len(msgs))
	for _, m := range msgs {
		arr = append(arr, m)
	}
	return ParseChatInput(map[string]any{"model": "test-model", "messages": arr})
}

func ctxUserMsg(text string) map[string]any {
	return map[string]any{"role": "user", "content": text}
}

func ctxWireMessages(t *testing.T, in *ChatInput) []map[string]any {
	t.Helper()
	return bodyMessages(t, buildBody(store.Model{UpstreamName: "upstream-x"}, in))
}

// 裁剪结果必须同步回 Raw，并且保留客户端原始消息里的未建模字段。
func TestPlanContextSyncsRawMessages(t *testing.T) {
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "你是助手"},
		ctxUserMsg(strings.Repeat("历", 200)),
		map[string]any{
			"role": "assistant", "content": strings.Repeat("史", 200),
			"reasoning_content": "internal", "name": "bot",
		},
		ctxUserMsg("现在的问题"),
	)
	if EstimateChatTokens(in) <= 300 {
		t.Fatal("用例前提不成立：初始估算应超过预算")
	}

	got, plan, err := PlanContext(in, 300, 100, ContextPolicyTruncate)
	if err != nil {
		t.Fatalf("裁剪不应报错：%v", err)
	}
	if !plan.Fits || !plan.Applied || plan.Trimmed != 1 {
		t.Fatalf("裁剪结果异常：%+v", plan)
	}
	if plan.Used > plan.Budget {
		t.Fatalf("裁剪后仍超预算：used=%d budget=%d", plan.Used, plan.Budget)
	}
	if len(got.Messages) != 3 {
		t.Fatalf("结构化消息应为 3 条，实际 %d", len(got.Messages))
	}

	msgs := ctxWireMessages(t, got)
	if len(msgs) != 3 {
		t.Fatalf("wire 请求仍带着 %d 条消息，说明裁剪没同步到 Raw", len(msgs))
	}
	if role, _ := msgs[0]["role"].(string); role != "system" {
		t.Fatalf("系统提示应保留在最前，实际 role=%q", role)
	}
	if _, has := msgs[1]["reasoning_content"]; !has {
		t.Fatal("按原始下标回写失败：reasoning_content 丢了")
	}
	if name, _ := msgs[1]["name"].(string); name != "bot" {
		t.Fatalf("按原始下标回写失败：name=%q", name)
	}

	// engine 之后还会注入前置提示词，不能把裁掉的历史又带回来。
	injectSystemPrompt("模型前置提示", got)
	if msgs2 := ctxWireMessages(t, got); len(msgs2) != 3 {
		t.Fatalf("注入前置提示词后消息数变成 %d，历史被带回来了", len(msgs2))
	}

	// 原输入必须完全不变（auto / 多上游重试会复用同一份 in）。
	if len(in.Messages) != 4 {
		t.Fatalf("原 in.Messages 被改动：%d 条", len(in.Messages))
	}
	origRaw, _ := in.Raw["messages"].([]any)
	if len(origRaw) != 4 {
		t.Fatalf("原 in.Raw[\"messages\"] 被改动：%d 条", len(origRaw))
	}
}

// off / reject / 窗口未知三种情况都应原样放行或原样拒绝。
func TestPlanContextPolicies(t *testing.T) {
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		ctxUserMsg(strings.Repeat("长", 500)),
	)

	got, plan, err := PlanContext(in, 100, 100, ContextPolicyReject)
	if err == nil {
		t.Fatal("reject 策略应返回错误")
	}
	if _, ok := err.(*ContextError); !ok {
		t.Fatalf("错误类型应为 *ContextError，实际 %T", err)
	}
	if plan.Fits || plan.Applied || got != in {
		t.Fatalf("reject 应原样返回输入且不标记 Applied：%+v", plan)
	}

	got, plan, err = PlanContext(in, 100, 100, ContextPolicyOff)
	if err != nil || !plan.Fits || plan.Applied || got != in {
		t.Fatalf("off 策略应完全放行：plan=%+v err=%v", plan, err)
	}
	if plan.Budget != 100 {
		t.Fatalf("off 策略 Budget 应为窗口值，实际 %d", plan.Budget)
	}

	got, plan, err = PlanContext(in, 0, 90, ContextPolicyReject)
	if err != nil || !plan.Fits || got != in {
		t.Fatalf("窗口未知时应放行：plan=%+v err=%v", plan, err)
	}
}

// 裁到最少仍装不下时不能假装 Fits=true 把请求丢给上游 400。
func TestPlanContextRejectsWhenTrimCannotFit(t *testing.T) {
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": strings.Repeat("长", 500)},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
		}},
	)
	_, plan, err := PlanContext(in, 100, 100, ContextPolicyTruncate)
	if err == nil {
		t.Fatal("只剩一条含图片的超长消息时应报错")
	}
	if plan.Fits {
		t.Fatal("不应标记 Fits=true")
	}
	ce, ok := err.(*ContextError)
	if !ok {
		t.Fatalf("错误类型应为 *ContextError，实际 %T", err)
	}
	if ce.MinUsed != 0 {
		t.Fatalf("未真正裁剪过，MinUsed 应为 0，实际 %d", ce.MinUsed)
	}
}

// 尽力裁剪后仍超预算时，错误信息应回报裁剪后的最小用量。
func TestPlanContextReportsMinUsed(t *testing.T) {
	img := []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
	}
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": img},
		map[string]any{"role": "assistant", "content": img},
		map[string]any{"role": "user", "content": img},
	)
	_, plan, err := PlanContext(in, 100, 100, ContextPolicyTruncate)
	if err == nil || plan.Fits {
		t.Fatalf("图片消息无法压缩，应报错：plan=%+v err=%v", plan, err)
	}
	ce, ok := err.(*ContextError)
	if !ok {
		t.Fatalf("错误类型应为 *ContextError，实际 %T", err)
	}
	if ce.MinUsed <= ce.Budget {
		t.Fatalf("MinUsed 应大于预算，实际 %d", ce.MinUsed)
	}
	if !strings.Contains(err.Error(), "已尝试自动裁剪") {
		t.Fatalf("错误信息缺少裁剪提示：%s", err.Error())
	}
}

// 单条超长消息：保留头尾、中段省略，且压缩结果要落到 wire 上。
func TestPlanContextCompressesOversizedSingleMessage(t *testing.T) {
	long := strings.Repeat("长", 2000)
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		ctxUserMsg(long),
	)
	got, plan, err := PlanContext(in, 300, 100, ContextPolicyTruncate)
	if err != nil {
		t.Fatalf("压缩路径不应报错：%v", err)
	}
	if !plan.Compressed || plan.CompressedChars <= 0 {
		t.Fatalf("应触发单条压缩：%+v", plan)
	}
	if plan.Trimmed != 0 {
		t.Fatalf("没有历史可裁，Trimmed 应为 0，实际 %d", plan.Trimmed)
	}
	if plan.Used > plan.Budget {
		t.Fatalf("压缩后仍超预算：used=%d budget=%d", plan.Used, plan.Budget)
	}

	content := got.Messages[1].Content
	if !strings.Contains(content, compressionMarker) {
		t.Fatal("压缩结果缺少省略标记")
	}
	r := []rune(long)
	if !strings.HasPrefix(content, string(r[:50])) {
		t.Fatal("压缩结果没有保留开头")
	}
	if !strings.HasSuffix(content, string(r[len(r)-30:])) {
		t.Fatal("压缩结果没有保留结尾")
	}
	msgs := ctxWireMessages(t, got)
	if wire, _ := msgs[1]["content"].(string); wire != content {
		t.Fatal("wire 请求里的 content 不是压缩后的文本")
	}
	if in.Messages[1].Content != long {
		t.Fatal("原输入的结构化消息被改动了")
	}
	origRaw, _ := in.Raw["messages"].([]any)
	if m, ok := origRaw[1].(map[string]any); !ok || m["content"] != long {
		t.Fatal("原输入的 Raw 消息被改动了")
	}
}

// 分段数组形态的 content 压缩后仍保持数组形态，不变成裸字符串。
func TestPlanContextCompressionKeepsArrayContentShape(t *testing.T) {
	long := strings.Repeat("长", 1500)
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": long},
		}},
	)
	got, plan, err := PlanContext(in, 300, 100, ContextPolicyTruncate)
	if err != nil || !plan.Compressed {
		t.Fatalf("分段文本也应能压缩：plan=%+v err=%v", plan, err)
	}
	msgs := ctxWireMessages(t, got)
	parts, ok := msgs[1]["content"].([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("wire content 应仍是单个分段数组，实际 %T", msgs[1]["content"])
	}
	text, _ := parts[0].(map[string]any)["text"].(string)
	if text != got.Messages[1].Content {
		t.Fatal("wire 分段内容与压缩结果不一致")
	}
}

// 裁掉带 tool_calls 的 assistant 时，所有配对的 tool 结果必须一起消失。
func TestPlanContextTrimsToolCallGroupTogether(t *testing.T) {
	calls := []any{
		map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "get_a", "arguments": `{"q":"a"}`}},
		map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "get_b", "arguments": `{"q":"b"}`}},
	}
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		ctxUserMsg(strings.Repeat("问", 10)),
		map[string]any{"role": "assistant", "content": "", "tool_calls": calls},
		map[string]any{"role": "tool", "tool_call_id": "call_1", "content": strings.Repeat("答", 10)},
		map[string]any{"role": "tool", "tool_call_id": "call_2", "content": strings.Repeat("答", 10)},
		ctxUserMsg(strings.Repeat("尾", 10)),
	)
	got, plan, err := PlanContext(in, 30, 100, ContextPolicyTruncate)
	if err != nil {
		t.Fatalf("裁剪不应报错：%v", err)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("应只剩 system + 最后一条 user，实际 %d 条：%+v", len(got.Messages), plan)
	}
	for _, m := range got.Messages {
		if m.Role == "tool" {
			t.Fatal("留下了没有对应 tool_calls 的孤儿 tool 消息")
		}
	}
	if msgs := ctxWireMessages(t, got); len(msgs) != 2 {
		t.Fatalf("wire 请求应为 2 条，实际 %d", len(msgs))
	}
}

// 估算必须能拆成「固定开销 + 各条消息开销」，且 Options 里的长 schema 要计入。
func TestEstimateChatTokensIsIncremental(t *testing.T) {
	in := ctxRawChat(
		map[string]any{"role": "system", "content": "sys"},
		ctxUserMsg("你好"),
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
		}},
	)
	in.Options["response_format"] = map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"schema": map[string]any{"description": strings.Repeat("描", 400)},
		},
	}
	in.Options["tools"] = []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "f", "parameters": map[string]any{"type": "object"}}},
	}

	want := fixedTokens(in)
	for _, m := range in.Messages {
		want += messageTokens(m)
	}
	if got := EstimateChatTokens(in); got != want {
		t.Fatalf("增量拆分与整体估算不一致：%d != %d", got, want)
	}
	if fixedTokens(in) < 400 {
		t.Fatal("response_format 的长 schema 没有计入固定开销")
	}
}

// 4000 条历史必须在线性时间内裁完（旧实现每删一条全量重估 + 搬移数组）。
func TestPlanContextHandlesVeryLongHistory(t *testing.T) {
	const n = 4000
	msgs := make([]map[string]any, 0, n+1)
	msgs = append(msgs, map[string]any{"role": "system", "content": "sys"})
	for i := 0; i < n; i++ {
		msgs = append(msgs, ctxUserMsg(strings.Repeat("史", 100)))
	}
	in := ctxRawChat(msgs...)

	start := time.Now()
	got, plan, err := PlanContext(in, 500, 100, ContextPolicyTruncate)
	if err != nil {
		t.Fatalf("超长历史裁剪不应报错：%v", err)
	}
	if !plan.Fits || plan.Used > plan.Budget {
		t.Fatalf("裁剪后仍超预算：%+v", plan)
	}
	if len(got.Messages) >= len(in.Messages) {
		t.Fatal("没有任何裁剪生效")
	}
	if body := ctxWireMessages(t, got); len(body) != len(got.Messages) {
		t.Fatalf("wire 消息数 %d 与裁剪结果 %d 不一致", len(body), len(got.Messages))
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("%d 条历史裁剪耗时 %s，疑似退化成 O(n²)", n, d)
	}
}
