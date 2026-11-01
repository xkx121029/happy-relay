package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"happy-relay/internal/store"
)

// setupRouteWithModel 与 setupWBRoute 相同，但允许指定模型名与上游名——
// 思考能力的识别是按上游模型名做的，得用一个真能被识别的名字（gpt-oss 家族三档）。
func setupRouteWithModel(t *testing.T, s *Server, base, modelName, upstreamName string) string {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name: "假上游", Kind: store.KindOpenAI, BaseURLs: []string{base},
		NoVersionPath: true, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, err := s.st.SaveModel(store.Model{
		Name: modelName, UpstreamName: upstreamName, Capability: store.CapChat,
		ProviderIDs: []int64{p.ID}, Enabled: true,
	}); err != nil {
		t.Fatalf("建模型失败：%v", err)
	}
	k, err := s.st.SaveAPIKey(store.APIKey{Name: "t", Key: "sk-test-fb", Enabled: true})
	if err != nil {
		t.Fatalf("建秘钥失败：%v", err)
	}
	return k.Key
}

// callChatOnce 发一次非流式对话，返回响应体 map。
func callChatOnce(t *testing.T, s *Server, key, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("期望 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	return out
}

func msgContent(t *testing.T, resp map[string]any) string {
	t.Helper()
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("响应没有 choices：%v", resp)
	}
	ch, _ := choices[0].(map[string]any)
	msg, _ := ch["message"].(map[string]any)
	if msg == nil {
		t.Fatalf("choices[0] 没有 message：%v", ch)
	}
	c, _ := msg["content"].(string)
	return c
}

func finishOf(t *testing.T, resp map[string]any) string {
	t.Helper()
	choices, _ := resp["choices"].([]any)
	ch, _ := choices[0].(map[string]any)
	fr, _ := ch["finish_reason"].(string)
	return fr
}

// TestNonStreamReasoningFallback 覆盖长输出保障：
// 上游第一次把 max_tokens 全花在思考上、正文空手而归，relay 应降一档思考重试并拿到正文。
func TestNonStreamReasoningFallback(t *testing.T) {
	var first = `{"id":"u1","object":"chat.completion","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"","reasoning_content":"` + strings.Repeat("思", 5000) + `"},` +
		`"finish_reason":"length"}]}`

	var calls int32
	var secondEffort atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(first))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		secondEffort.Store(m["reasoning_effort"])
		_, _ = w.Write([]byte(`{"id":"u2","object":"chat.completion","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"降档后拿到的正文"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()

	s := finishReasonServer(t)
	s.opts.Store(&Options{ReasoningFallback: true})
	key := setupRouteWithModel(t, s, up.URL, "gpt-oss-fb", "openai/gpt-oss-20b")

	resp := callChatOnce(t, s, key,
		`{"model":"gpt-oss-fb","messages":[{"role":"user","content":"写点东西"}],"max_tokens":4000,"reasoning_effort":"high"}`)

	if got := msgContent(t, resp); got != "降档后拿到的正文" {
		t.Fatalf("应返回降档重试后的正文，实际 %q", got)
	}
	if got := finishOf(t, resp); got != "stop" {
		t.Fatalf("finish_reason 应为重试结果的 stop，实际 %q", got)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("应调用上游 2 次（原请求 + 降档重试），实际 %d", n)
	}
	// 重试必须真的降了一档：gpt-oss 是 low/medium/high，high 的下一档是 medium。
	if got, _ := secondEffort.Load().(string); got != "medium" {
		t.Fatalf("重试的 reasoning_effort = %v，期望 medium", secondEffort.Load())
	}
}

// TestNonStreamReasoningFallbackDisabled 关掉开关时不应重试，原样返回空正文。
func TestNonStreamReasoningFallbackDisabled(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"u1","object":"chat.completion","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"","reasoning_content":"` + strings.Repeat("思", 5000) + `"},` +
			`"finish_reason":"length"}]}`))
	}))
	defer up.Close()

	s := finishReasonServer(t)
	s.opts.Store(&Options{ReasoningFallback: false})
	key := setupRouteWithModel(t, s, up.URL, "gpt-oss-fb2", "openai/gpt-oss-20b")

	resp := callChatOnce(t, s, key,
		`{"model":"gpt-oss-fb2","messages":[{"role":"user","content":"写点东西"}],"max_tokens":4000,"reasoning_effort":"high"}`)

	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("关闭后不应重试，上游被调了 %d 次", n)
	}
	if got := msgContent(t, resp); got != "" {
		t.Fatalf("关闭后应原样返回空正文，实际 %q", got)
	}
}

// TestNonStreamReasoningFallbackSkipsNormalCases 正常响应不该触发重试。
func TestNonStreamReasoningFallbackSkipsNormalCases(t *testing.T) {
	cases := []struct {
		name, resp, note string
	}{
		{"有正文", `{"id":"u1","choices":[{"index":0,"message":{"role":"assistant","content":"有内容"},"finish_reason":"stop"}]}`, "有正文"},
		{"正文空但没思考", `{"id":"u1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`, "没思考"},
		{"正文空有思考但 finish=stop", `{"id":"u1","choices":[{"index":0,"message":{"role":"assistant","content":"","reasoning_content":"想了想"},"finish_reason":"stop"}]}`, "finish 不是 length"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&calls, 1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(c.resp))
			}))
			defer up.Close()

			s := finishReasonServer(t)
			s.opts.Store(&Options{ReasoningFallback: true})
			key := setupRouteWithModel(t, s, up.URL, "gpt-oss-skip", "openai/gpt-oss-20b")
			callChatOnce(t, s, key,
				`{"model":"gpt-oss-skip","messages":[{"role":"user","content":"hi"}],"max_tokens":4000,"reasoning_effort":"high"}`)

			if n := atomic.LoadInt32(&calls); n != 1 {
				t.Fatalf("%s：不应触发重试，上游被调了 %d 次", c.note, n)
			}
		})
	}
}

// TestNonStreamReasoningFallbackRetryFails 重试也失败时沿用原响应，不能把错误抛给客户端。
func TestNonStreamReasoningFallbackRetryFails(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","choices":[{"index":0,` +
				`"message":{"role":"assistant","content":"","reasoning_content":"` + strings.Repeat("思", 5000) + `"},` +
				`"finish_reason":"length"}]}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()

	s := finishReasonServer(t)
	s.opts.Store(&Options{ReasoningFallback: true})
	key := setupRouteWithModel(t, s, up.URL, "gpt-oss-fb3", "openai/gpt-oss-20b")

	resp := callChatOnce(t, s, key,
		`{"model":"gpt-oss-fb3","messages":[{"role":"user","content":"写点东西"}],"max_tokens":4000,"reasoning_effort":"high"}`)

	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("应尝试重试一次，上游被调了 %d 次", n)
	}
	// 重试失败也要把原响应交回去，而不是 502——原响应虽然空，但语义上是上游的真实结果。
	if got := msgContent(t, resp); got != "" {
		t.Fatalf("应沿用原响应（空正文），实际 %q", got)
	}
	if got := finishOf(t, resp); got != "length" {
		t.Fatalf("应沿用原 finish_reason=length，实际 %q", got)
	}
}
