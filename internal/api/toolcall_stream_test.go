package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/store"
)

// 本文件回归「流式 tool_calls 参数必须按增量下发」。
//
// 背景：出口层曾把「到目前为止的完整 JSON」当成本帧增量发出去，
// 标准客户端按 arguments += 每帧.arguments 拼接会拼成 {{"city"...，
// JSON.parse 失败后工具参数变成 {}，客户端报 invalid arguments 并死循环重试。
// 断言口径与真实客户端一致：帧里的 arguments 必须逐帧拼接才等于完整 JSON。

// setupToolRoute 建渠道（指定上游协议）+ 模型 + 秘钥，返回 Bearer 用的秘钥串。
func setupToolRoute(t *testing.T, s *Server, base, kind string) string {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name: "假上游", Kind: kind, BaseURLs: []string{base},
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
	k, err := s.st.SaveAPIKey(store.APIKey{Name: "t", Key: "sk-test-tool", Enabled: true})
	if err != nil {
		t.Fatalf("建秘钥失败：%v", err)
	}
	return k.Key
}

// toolRequest 是一帧里被客户端看到的工具增量。
type toolFrame struct {
	index int
	id    string
	typ   string
	name  string
	args  string
}

// streamToolFrames 跑一次流式对话，抽出所有 tool_calls 增量帧（保持下发顺序），
// 同时返回原始 SSE 文本用于断言 [DONE]。
func streamToolFrames(t *testing.T, s *Server, key string) ([]toolFrame, string) {
	t.Helper()
	body := `{"model":"test-model","stream":true,"messages":[{"role":"user","content":"北京天气"}],` +
		`"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("期望 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()

	var frames []toolFrame
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		choices, _ := chunk["choices"].([]any)
		for _, cv := range choices {
			ch, _ := cv.(map[string]any)
			if ch == nil {
				continue
			}
			delta, _ := ch["delta"].(map[string]any)
			calls, _ := delta["tool_calls"].([]any)
			for _, tcv := range calls {
				tc, _ := tcv.(map[string]any)
				if tc == nil {
					continue
				}
				f := toolFrame{
					id:   strOf(tc["id"]),
					typ:  strOf(tc["type"]),
					args: "",
				}
				if n, ok := tc["index"].(float64); ok {
					f.index = int(n)
				}
				if fn, ok := tc["function"].(map[string]any); ok {
					f.name = strOf(fn["name"])
					f.args = strOf(fn["arguments"])
				}
				frames = append(frames, f)
			}
		}
	}
	return frames, raw
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

// joinByIndex 按 index 把各帧 args 拼起来，模拟客户端的 arguments += 每帧.arguments。
func joinByIndex(frames []toolFrame) map[int]string {
	out := map[int]string{}
	for _, f := range frames {
		out[f.index] += f.args
	}
	return out
}

// TestStreamToolCallArgumentsIncremental 单工具：出口必须是两段增量片段本身，
// 而不是「首帧带全量、次帧带全量」的累加快照。
func TestStreamToolCallArgumentsIncremental(t *testing.T) {
	up := fakeUpstream(t, []string{
		`{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"get_weather","arguments":""}}]},"finish_reason":null}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\": \""}}]},"finish_reason":null}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"北京\"}"}}]},"finish_reason":null}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	})
	defer up.Close()

	s := finishReasonServer(t)
	key := setupToolRoute(t, s, up.URL, store.KindOpenAI)
	frames, raw := streamToolFrames(t, s, key)

	if len(frames) != 3 {
		t.Fatalf("期望 3 个工具增量帧（首帧带 name、两段参数），实际 %d 个：%+v", len(frames), frames)
	}
	// 首帧：带 id / type / name，参数为空串。
	if frames[0].id != "call_abc" || frames[0].typ != "function" || frames[0].name != "get_weather" {
		t.Fatalf("首帧应带 id/type/name，实际 %+v", frames[0])
	}
	if frames[0].args != "" {
		t.Fatalf("首帧 arguments 应为空串，实际 %q", frames[0].args)
	}
	// 后两帧：只能是新增片段，且不得重复 id / type / name。
	want := []string{"{\"city\": \"", "北京\"}"}
	for i, w := range want {
		got := frames[i+1]
		if got.args != w {
			t.Fatalf("第 %d 段增量应为 %q，实际 %q（累加快照说明仍在整发）", i+1, w, got.args)
		}
		if got.id != "" || got.typ != "" || got.name != "" {
			t.Fatalf("第 %d 段不该重复 id/type/name，实际 %+v", i+1, got)
		}
	}
	// 客户端拼接结果必须能解析。
	joined := joinByIndex(frames)[0]
	var obj map[string]any
	if err := json.Unmarshal([]byte(joined), &obj); err != nil {
		t.Fatalf("拼接结果不是合法 JSON：%q（err=%v）", joined, err)
	}
	if obj["city"] != "北京" {
		t.Fatalf("拼接结果字段错：%+v", obj)
	}
	// finish_reason 与 [DONE]。
	chunks := streamChunks(t, s, "sk-test-tool")
	if fr, ok := lastFinishReason(chunks); !ok || fr != "tool_calls" {
		t.Fatalf("期望 finish_reason=tool_calls，实际 %q（ok=%v）", fr, ok)
	}
	if !strings.Contains(raw, "data: [DONE]") {
		t.Fatalf("缺少 data: [DONE] 收尾")
	}
}

// TestStreamParallelToolCallsIndependent 并行两工具：各自 index 独立拼接，
// 且上游只在某一帧里出现 index=1 时，出口不能把它标成 index=0。
func TestStreamParallelToolCallsIndependent(t *testing.T) {
	up := fakeUpstream(t, []string{
		`{"id":"c2","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[` +
			`{"index":0,"id":"call_a","type":"function","function":{"name":"get_weather","arguments":""}},` +
			`{"index":1,"id":"call_b","type":"function","function":{"name":"get_time","arguments":""}}]},"finish_reason":null}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"tz\": "}}]},"finish_reason":null}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\": \"北京\"}"}}]},"finish_reason":null}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"Asia/Shanghai\"}"}}]},"finish_reason":null}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	})
	defer up.Close()

	s := finishReasonServer(t)
	key := setupToolRoute(t, s, up.URL, store.KindOpenAI)
	frames, _ := streamToolFrames(t, s, key)

	joined := joinByIndex(frames)
	if len(joined) != 2 {
		t.Fatalf("期望 2 个不同的 index，实际 %d 个：%+v", len(joined), joined)
	}
	for idx, want := range map[int]string{
		0: `{"city": "北京"}`,
		1: `{"tz": "Asia/Shanghai"}`,
	} {
		var obj map[string]any
		if err := json.Unmarshal([]byte(joined[idx]), &obj); err != nil {
			t.Fatalf("index %d 拼接结果不是合法 JSON：%q（err=%v）", idx, joined[idx], err)
		}
		if joined[idx] != want {
			t.Fatalf("index %d 拼接结果应为 %q，实际 %q", idx, want, joined[idx])
		}
	}
}

// TestStreamAnthropicToolCallArgumentsIncremental 协议转换层同一条规则：
// Anthropic 的 input_json_delta 也只能发新增片段，不能发累加值。
func TestStreamAnthropicToolCallArgumentsIncremental(t *testing.T) {
	events := []string{
		`event: message_start`,
		`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`,
		`event: content_block_start`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
		`event: content_block_delta`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\": \""}}`,
		`event: content_block_delta`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"北京\"}"}}`,
		`event: message_delta`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		`event: message_stop`,
		`{"type":"message_stop"}`,
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		for i := 0; i < len(events); i += 2 {
			_, _ = w.Write([]byte(events[i] + "\n" + "data: " + events[i+1] + "\n\n"))
			f.Flush()
		}
	}))
	defer up.Close()

	s := finishReasonServer(t)
	key := setupToolRoute(t, s, up.URL, store.KindAnthropic)
	frames, raw := streamToolFrames(t, s, key)

	joined := joinByIndex(frames)[0]
	var obj map[string]any
	if err := json.Unmarshal([]byte(joined), &obj); err != nil {
		t.Fatalf("Anthropic 流拼接结果不是合法 JSON：%q（err=%v）", joined, err)
	}
	if obj["city"] != "北京" {
		t.Fatalf("Anthropic 流拼接结果字段错：%+v", obj)
	}
	// 参数必须分两帧到，一帧全量说明仍在整发快照。
	argFrames := 0
	for _, f := range frames {
		if f.args != "" {
			argFrames++
		}
	}
	if argFrames != 2 {
		t.Fatalf("期望 2 个带参数的增量帧，实际 %d 个：%+v", argFrames, frames)
	}
	if !strings.Contains(raw, "data: [DONE]") {
		t.Fatalf("缺少 data: [DONE] 收尾")
	}
}
