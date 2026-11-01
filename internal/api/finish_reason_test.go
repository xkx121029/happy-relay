package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/config"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// finishReasonServer 构造带限流器的完整 Server（与 New() 等价的最小集），
// 专门用于走 withKey + handleChat 的端到端流式回归。
func finishReasonServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存 store 失败：%v", err)
	}
	eng := relay.NewEngine(st, 3, 60, 30)
	s := &Server{st: st, eng: eng, cfg: &config.Config{}}
	s.limiter = newKeyLimiter()
	s.mlimiter = newModelLimiter()
	return s
}

// fakeUpstream 返回一个按给定 SSE 行回包的 OpenAI 兼容假上游。
func fakeUpstream(t *testing.T, events []string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		for _, ev := range events {
			_, _ = w.Write([]byte("data: " + ev + "\n\n"))
			f.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		f.Flush()
	}))
}

// setupWBRoute 建渠道 + 模型 + 秘钥，返回 Bearer 用的秘钥串。
func setupWBRoute(t *testing.T, s *Server, base string) string {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name: "假上游", Kind: store.KindOpenAI, BaseURLs: []string{base},
		NoVersionPath: true, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, err := s.st.SaveModel(store.Model{
		Name: "test-model", UpstreamName: "test-model", Capability: store.CapChat,
		ProviderIDs: []int64{p.ID}, Enabled: true,
	}); err != nil {
		t.Fatalf("建模型失败：%v", err)
	}
	k, err := s.st.SaveAPIKey(store.APIKey{Name: "t", Key: "sk-test-fr", Enabled: true})
	if err != nil {
		t.Fatalf("建秘钥失败：%v", err)
	}
	return k.Key
}

// streamChunks 调 /v1/chat/completions（流式）并收集客户端实际收到的 chunk。
func streamChunks(t *testing.T, s *Server, key string) []map[string]any {
	t.Helper()
	body := `{"model":"test-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("期望 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var chunks []map[string]any
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err == nil {
			chunks = append(chunks, m)
		}
	}
	return chunks
}

// lastFinishReason 返回最后一个非空 finish_reason（客户端判定收尾的依据）。
func lastFinishReason(chunks []map[string]any) (string, bool) {
	found := ""
	for _, c := range chunks {
		choices, _ := c["choices"].([]any)
		for _, cv := range choices {
			ch, _ := cv.(map[string]any)
			if ch == nil {
				continue
			}
			if fr, _ := ch["finish_reason"].(string); fr != "" {
				found = fr
			}
		}
	}
	return found, found != ""
}

// TestStreamFinishReasonForwarded 回归：上游收尾块 {delta:{},finish_reason:"stop"}
// 曾被「len(delta)==0 就丢弃」的逻辑整块吞掉，客户端收不到 finish_reason。
func TestStreamFinishReasonForwarded(t *testing.T) {
	up := fakeUpstream(t, []string{
		`{"id":"u1","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`{"id":"u1","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":null}]}`,
		`{"id":"u1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	})
	defer up.Close()

	s := finishReasonServer(t)
	key := setupWBRoute(t, s, up.URL)
	chunks := streamChunks(t, s, key)

	fr, ok := lastFinishReason(chunks)
	if !ok {
		t.Fatalf("客户端未收到任何 finish_reason，共 %d 个 chunk", len(chunks))
	}
	if fr != "stop" {
		t.Fatalf("期望 finish_reason=stop，实际 %q", fr)
	}
}

// TestStreamFinishReasonSynthesized 上游全程不发 finish_reason（如 WorkBuddy 官方流）时，
// relay 必须补一个 finish_reason=stop 的收尾块。
func TestStreamFinishReasonSynthesized(t *testing.T) {
	up := fakeUpstream(t, []string{
		`{"id":"u2","choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
		`{"id":"u2","choices":[{"index":0,"delta":{"content":"abc"}}]}`,
	})
	defer up.Close()

	s := finishReasonServer(t)
	key := setupWBRoute(t, s, up.URL)
	chunks := streamChunks(t, s, key)

	fr, ok := lastFinishReason(chunks)
	if !ok {
		t.Fatalf("上游不发 finish_reason 时，relay 未补收尾块，共 %d 个 chunk", len(chunks))
	}
	if fr != "stop" {
		t.Fatalf("期望补发 finish_reason=stop，实际 %q", fr)
	}
}
