package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/store"
)

// 国际站的渠道校验要求会话头族齐备，缺一个就 400 code=11128 "request illegal"。
// 逐项实测结论：单给 X-Conversation-ID 或 X-Conversation-Request-ID 都不放行。

func TestWBChatHeadersGlobalHasSessionHeaderFamily(t *testing.T) {
	h := wbChatHeaders(wbAccount{Realm: "global", UID: "u-1", AccessToken: "tok"})

	required := []string{
		"X-Conversation-ID",
		"X-Conversation-Request-ID",
		"X-Conversation-Message-ID",
		"X-Request-ID",
		"X-Root-Request-ID",
		"X-Trace-ID",
		"X-B3-TraceId",
		"X-B3-SpanId",
		"X-B3-Sampled",
	}
	for _, k := range required {
		if h[k] == "" {
			t.Errorf("global 缺会话头 %s", k)
		}
	}

	// B3 规范只认 16/32 位 hex。
	if got := len(h["X-B3-TraceId"]); got != 32 {
		t.Errorf("X-B3-TraceId 应为 32 hex，实际 %d: %q", got, h["X-B3-TraceId"])
	}
	if got := len(h["X-B3-SpanId"]); got != 16 {
		t.Errorf("X-B3-SpanId 应为 16 hex，实际 %d: %q", got, h["X-B3-SpanId"])
	}
	if strings.ContainsAny(h["X-B3-TraceId"], "-") {
		t.Errorf("X-B3-TraceId 不该带连字符: %q", h["X-B3-TraceId"])
	}
	// 消息级 ID 与 X-Request-ID 同值（官方 CLI 的形态）。
	if h["X-Conversation-Message-ID"] != h["X-Request-ID"] {
		t.Error("X-Conversation-Message-ID 与 X-Request-ID 应同值")
	}
}

func TestWBChatHeadersCNUnaffected(t *testing.T) {
	h := wbChatHeaders(wbAccount{Realm: "cn", UID: "u-1", AccessToken: "tok", Domain: "www.codebuddy.cn"})
	if h["X-Conversation-ID"] != "" {
		t.Error("cn 侧不该注入会话头族，保持原行为")
	}
	if h["X-Domain"] != "www.codebuddy.cn" {
		t.Errorf("cn 的 X-Domain 应透传原值，实际 %q", h["X-Domain"])
	}
}

func TestWBUUIDShape(t *testing.T) {
	id := wbUUID()
	if len(id) != 36 {
		t.Fatalf("UUID 长度应为 36，实际 %d: %q", len(id), id)
	}
	if strings.Count(id, "-") != 4 {
		t.Errorf("UUID 应有 4 个连字符: %q", id)
	}
	// v4：第 13 位是 4
	if id[14] != '4' {
		t.Errorf("应为 v4 UUID，第 13 位是 %c: %q", id[14], id)
	}
	if wbUUID() == id {
		t.Error("两次生成不应相同")
	}
}

// global 要求首条是 system，否则 400 "first message is not system prompt"。

func TestWBPrepareBodyGlobalInjectsSystemFirst(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	out := wbPrepareBody(body, "global")
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("应补出一条 system，实际 %d 条", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Errorf("首条应为 system，实际 %v", first["role"])
	}
}

func TestWBPrepareBodyGlobalKeepsExistingSystem(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "你是助手"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	out := wbPrepareBody(body, "global")
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("已有 system 时不该重复插，实际 %d 条", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	if first["content"] != "你是助手" {
		t.Error("原有 system 内容被改动了")
	}
}

func TestWBPrepareBodyCNDoesNotInjectSystem(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	out := wbPrepareBody(body, "cn")
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 1 {
		t.Errorf("cn 侧不该插 system，实际 %d 条", len(msgs))
	}
}

func TestWBPrepareBodyDeveloperBecomesSystem(t *testing.T) {
	// developer 角色先被归一成 system，随后就不该再补一条。
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "developer", "content": "你是助手"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	out := wbPrepareBody(body, "global")
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Errorf("developer 归一后已满足 system 首条，不该再插，实际 %d 条", len(msgs))
	}
}

// TestWBChatGlobalEndToEnd 走完整的 Chat() 链路（真实出站构造 + 假上游），
// 断言国际站请求确实带上了会话头族与 system 首条 —— 单测辅助函数通过不等于
// 生产路径生效，这里补住「调用点是否接上」这一环。
func TestWBChatGlobalEndToEnd(t *testing.T) {
	var (
		gotHeader http.Header
		gotBody   map[string]any
		gotPath   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	ad := &WorkBuddyAdapter{}
	up := Upstream{
		BaseURL:  srv.URL,
		Provider: store.Provider{Meta: map[string]string{
			"access_token": "tok-test",
			"realm":        "global",
			"uid":          "u-1",
			"expires_at":   fmt.Sprintf("%d", time.Now().Add(24*time.Hour).Unix()),
		}},
	}
	m := store.Model{Name: "deepseek-v4.1-flash", UpstreamName: "deepseek-v4.1-flash"}
	in := &ChatInput{Messages: []ChatMessage{{Role: "user", Content: "你好"}}}

	out, err := ad.Chat(context.Background(), up, m, in, nil)
	if err != nil {
		t.Fatalf("Chat 失败：%v", err)
	}
	if out == nil || out.Content != "ok" {
		t.Fatalf("流式聚合结果异常：%+v", out)
	}

	if gotPath != wbChatPath {
		t.Errorf("出站路径应为 %s，实际 %s", wbChatPath, gotPath)
	}

	// 1) 会话头族必须全在真实出站请求里。
	required := []string{
		"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID",
		"X-Request-ID", "X-Root-Request-ID", "X-Trace-ID",
		"X-B3-TraceId", "X-B3-SpanId", "X-B3-Sampled",
	}
	for _, k := range required {
		if gotHeader.Get(k) == "" {
			t.Errorf("出站请求缺会话头 %s", k)
		}
	}
	if a, b := gotHeader.Get("X-Request-ID"), gotHeader.Get("X-Conversation-Message-ID"); a != b {
		t.Errorf("X-Request-ID 应与 Message-ID 同值：%q vs %q", a, b)
	}

	// 2) 国际站 UA 的 platform 段必须是 WorkBuddy AI。
	if ua := gotHeader.Get("User-Agent"); !strings.Contains(ua, "WorkBuddy AI") {
		t.Errorf("global UA 缺少 WorkBuddy AI 平台段：%q", ua)
	}

	// 3) 请求体：首条必须是 system（上游硬校验），且强制流式。
	msgs, ok := gotBody["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages 应为 system+user 两条，实际 %#v", gotBody["messages"])
	}
	first, _ := msgs[0].(map[string]any)
	if role, _ := first["role"].(string); role != "system" {
		t.Errorf("首条 role 应为 system，实际 %q", role)
	}
	if stream, _ := gotBody["stream"].(bool); !stream {
		t.Errorf("上游强制流式，请求体 stream 应为 true")
	}
}
