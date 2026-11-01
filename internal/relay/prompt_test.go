package relay

// 前置提示词（system_prompt）注入的回归测试。
//
// 这个 bug 很隐蔽：注入逻辑「看起来」是对的（engine 确实往 in.Messages 里塞了
// system 消息），但组包阶段 buildBody 以 in.Raw 为基底，客户端请求体又必然带
// messages，于是注入被静默丢弃——不报错、不生效。
//
// 下面的用例直接断言「发往上游的请求体里有没有那条提示词」，
// 而不是断言中间状态，这样才拦得住真正的回归。

import (
	"encoding/json"
	"strings"
	"testing"

	"happy-relay/internal/store"
)

// bodyMessages 取出组包结果里的 messages 数组。
func bodyMessages(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["messages"]
	if !ok {
		t.Fatal("组包结果里没有 messages")
	}
	arr, ok := raw.([]any)
	if !ok {
		// 也可能是 []map[string]any（程序化调用路径）
		if ms, ok2 := raw.([]map[string]any); ok2 {
			return ms
		}
		t.Fatalf("messages 类型异常：%T", raw)
	}
	out := make([]map[string]any, 0, len(arr))
	for _, mv := range arr {
		m, ok := mv.(map[string]any)
		if !ok {
			t.Fatalf("消息元素类型异常：%T", mv)
		}
		out = append(out, m)
	}
	return out
}

// firstSystemContent 取第一条 system 消息的内容。
func firstSystemContent(t *testing.T, msgs []map[string]any) string {
	t.Helper()
	for _, m := range msgs {
		role, _ := m["role"].(string)
		if isSystemRole(role) {
			c, _ := m["content"].(string)
			return c
		}
	}
	return ""
}

// TestSystemPromptReachesOpenAIBody 是本 bug 的核心守卫：
// 客户端请求体带 messages 时，模型配置的前置提示词必须出现在最终组包结果里。
func TestSystemPromptReachesOpenAIBody(t *testing.T) {
	raw := map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
	}
	in := ParseChatInput(raw)
	if len(in.Messages) == 0 {
		t.Fatal("解析失败：in.Messages 为空")
	}
	// 模拟 engine 的注入
	injectSystemPrompt("你是一个专业的助手，请用中文回答。", in)

	m := store.Model{UpstreamName: "gpt-4o"}
	m.Config.SystemPrompt = "你是一个专业的助手，请用中文回答。"
	body := buildBody(m, in)

	msgs := bodyMessages(t, body)
	sys := firstSystemContent(t, msgs)
	if !strings.Contains(sys, "你是一个专业的助手") {
		t.Fatalf("组包结果里没有前置提示词，system=%q", sys)
	}
	// 用户的原始消息也要还在
	found := false
	for _, mm := range msgs {
		if c, _ := mm["content"].(string); c == "你好" {
			found = true
		}
	}
	if !found {
		t.Fatal("原始用户消息丢了")
	}
}

// TestSystemPromptMergesWithClientSystem 客户端自带 system 时，
// 两者应该合并（模型配置在前），而不是二选一丢弃。
func TestSystemPromptMergesWithClientSystem(t *testing.T) {
	raw := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "system", "content": "客户端的system"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	in := ParseChatInput(raw)
	injectSystemPrompt("模型配置的提示词", in)

	m := store.Model{UpstreamName: "gpt-4o"}
	body := buildBody(m, in)
	msgs := bodyMessages(t, body)
	sys := firstSystemContent(t, msgs)
	if !strings.Contains(sys, "模型配置的提示词") {
		t.Fatalf("客户端自带 system 时模型配置的提示词被丢了：%q", sys)
	}
	if !strings.Contains(sys, "客户端的system") {
		t.Fatalf("客户端自己的 system 被丢了：%q", sys)
	}
	// 合并后只应有一条 system
	count := 0
	for _, mm := range msgs {
		if role, _ := mm["role"].(string); isSystemRole(role) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("合并后有 %d 条 system，应为 1 条", count)
	}
}

// TestSystemPromptIdempotent 重复注入不能叠加（重试 / 多上游切换会重复调用）。
func TestSystemPromptIdempotent(t *testing.T) {
	raw := map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
	}
	in := ParseChatInput(raw)
	injectSystemPrompt("提示词", in)
	injectSystemPrompt("提示词", in)
	injectSystemPrompt("提示词", in)

	msgs := bodyMessages(t, buildBody(store.Model{UpstreamName: "gpt-4o"}, in))
	count := 0
	for _, mm := range msgs {
		if role, _ := mm["role"].(string); isSystemRole(role) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("重复注入后有 %d 条 system，应为 1 条", count)
	}
}

// TestSystemPromptKeepsClientExtraFields 客户端自带的扩展字段不能被注入过程弄丢。
func TestSystemPromptKeepsClientExtraFields(t *testing.T) {
	raw := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "assistant", "content": "上一轮回复", "reasoning_content": "思考过程"},
			map[string]any{"role": "user", "content": "继续"},
		},
	}
	in := ParseChatInput(raw)
	injectSystemPrompt("提示词", in)

	body := buildBody(store.Model{UpstreamName: "gpt-4o"}, in)
	msgs := bodyMessages(t, body)
	found := false
	for _, mm := range msgs {
		if mm["reasoning_content"] != nil {
			found = true
		}
	}
	if !found {
		t.Fatal("客户端的 reasoning_content 字段被注入过程弄丢了")
	}
}

// TestSystemPromptProgrammaticCallRawEmpty 程序化调用（agent / 面板调试台）
// 的 Raw 为空，提示词要经 in.Messages 兜底路径生效。
func TestSystemPromptProgrammaticCallRawEmpty(t *testing.T) {
	in := &ChatInput{
		Model:    "gpt-4o",
		Messages: []ChatMessage{{Role: "user", Content: "你好"}},
		Options:  map[string]any{},
		Raw:      map[string]any{},
	}
	injectSystemPrompt("程序化调用的提示词", in)

	body := buildBody(store.Model{UpstreamName: "gpt-4o"}, in)
	msgs := bodyMessages(t, body)
	sys := firstSystemContent(t, msgs)
	if !strings.Contains(sys, "程序化调用的提示词") {
		t.Fatalf("程序化调用路径下提示词没生效：%q", sys)
	}
}

// TestSystemPromptDeveloperRole OpenAI 新协议的 developer 角色也算系统提示。
func TestSystemPromptDeveloperRole(t *testing.T) {
	raw := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "developer", "content": "开发者指令"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	in := ParseChatInput(raw)
	injectSystemPrompt("模型配置的提示词", in)

	body := buildBody(store.Model{UpstreamName: "gpt-4o"}, in)
	msgs := bodyMessages(t, body)
	sys := firstSystemContent(t, msgs)
	if !strings.Contains(sys, "开发者指令") {
		t.Fatalf("developer 角色的内容丢了：%q", sys)
	}
	if !strings.Contains(sys, "模型配置的提示词") {
		t.Fatalf("模型配置的提示词丢了：%q", sys)
	}
}

// TestSystemPromptJSONRoundTrip 确认注入后的组包结果能被正常序列化（不会出现非法结构）。
func TestSystemPromptJSONRoundTrip(t *testing.T) {
	raw := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "system", "content": "客户端system"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	in := ParseChatInput(raw)
	injectSystemPrompt("模型提示词", in)
	body := buildBody(store.Model{UpstreamName: "gpt-4o"}, in)
	if _, err := json.Marshal(body); err != nil {
		t.Fatalf("组包结果无法序列化：%v", err)
	}
}
