package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// fakeJSONUpstream 起一个非流式 OpenAI 兼容假上游，并交出收到的请求体供断言。
func fakeJSONUpstream(t *testing.T, capture func(map[string]any)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if capture != nil {
			capture(body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"u1","object":"chat.completion","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
}

// 本文件锁定「思考等级」的对外契约：
//   - GET /v1/models 每个模型带 reasoning 能力（不支持的模型不输出该字段）
//   - GET /v1/reasoning 返回档位阶梯 + 每模型支持情况
//   - POST /v1/chat/completions 的 reasoning_effort 会被翻译成上游方言

// setupReasoningModels 建一个可用渠道与三个思考能力不同的模型。
func setupReasoningModels(t *testing.T, s *Server) string {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name: "思考渠道", Kind: store.KindOpenAI,
		BaseURLs: []string{"http://127.0.0.1:1"}, APIKeys: []string{"sk-up"}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	for _, item := range []struct{ name, upstream string }{
		{"gpt-5.1", "gpt-5.1"},
		{"glm-4.6", "glm-4.6"},
		{"agnes-3.0-flash", "agnes-3.0-flash"},
	} {
		if _, err := s.st.SaveModel(store.Model{
			Name: item.name, UpstreamName: item.upstream, Capability: store.CapChat,
			ProviderIDs: []int64{p.ID}, Enabled: true,
		}); err != nil {
			t.Fatalf("建模型 %s 失败：%v", item.name, err)
		}
	}
	k, err := s.st.SaveAPIKey(store.APIKey{Name: "t", Key: "sk-test-reasoning", Enabled: true})
	if err != nil {
		t.Fatalf("建秘钥失败：%v", err)
	}
	return k.Key
}

// v1Get 带秘钥请求一个对外只读接口，返回解析后的 JSON。
func v1Get(t *testing.T, s *Server, key, path string) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s 期望 200，实际 %d：%s", path, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s 返回不是合法 JSON：%v", path, err)
	}
	return out
}

// modelsByID 把 /v1/models 的 data 数组整理成 id → 条目。
func modelsByID(t *testing.T, payload map[string]any) map[string]map[string]any {
	t.Helper()
	data, _ := payload["data"].([]any)
	out := map[string]map[string]any{}
	for _, it := range data {
		entry, _ := it.(map[string]any)
		if entry == nil {
			continue
		}
		id, _ := entry["id"].(string)
		out[id] = entry
	}
	return out
}

func TestModelsExposeReasoning(t *testing.T) {
	s := finishReasonServer(t)
	key := setupReasoningModels(t, s)
	models := modelsByID(t, v1Get(t, s, key, "/v1/models"))

	// GPT-5：四档，含 minimal。
	gpt, ok := models["gpt-5.1"]
	if !ok {
		t.Fatalf("模型列表里没有 gpt-5.1：%v", models)
	}
	r, _ := gpt["reasoning"].(map[string]any)
	if r == nil {
		t.Fatalf("gpt-5.1 应带 reasoning 能力")
	}
	if r["supported"] != true || r["granularity"] != relay.GranularityLevels {
		t.Fatalf("gpt-5.1 reasoning 字段异常：%v", r)
	}
	levels, _ := r["levels"].([]any)
	if len(levels) != 4 {
		t.Fatalf("gpt-5.1 期望 4 个档位，实际 %v", levels)
	}
	if r["param"] != "reasoning_effort" {
		t.Fatalf("设置入口字段名应为 reasoning_effort，实际 %v", r["param"])
	}

	// GLM-4.6：只有开关，granularity=toggle。
	glm, _ := models["glm-4.6"]
	rg, _ := glm["reasoning"].(map[string]any)
	if rg == nil || rg["granularity"] != relay.GranularityToggle {
		t.Fatalf("glm-4.6 应为开关型档位，实际 %v", glm["reasoning"])
	}

	// 认不出的模型：不输出 reasoning 字段，客户端据此隐藏入口。
	unknown, _ := models["agnes-3.0-flash"]
	if _, has := unknown["reasoning"]; has {
		t.Fatalf("agnes-3.0-flash 不该输出 reasoning，实际 %v", unknown["reasoning"])
	}
}

func TestReasoningCatalogEndpoint(t *testing.T) {
	s := finishReasonServer(t)
	key := setupReasoningModels(t, s)
	payload := v1Get(t, s, key, "/v1/reasoning")

	if payload["object"] != "reasoning.catalog" {
		t.Fatalf("object 字段异常：%v", payload["object"])
	}
	// 档位阶梯必须是规范的 5 档且按强弱排序。
	ladder, _ := payload["levels"].([]any)
	if len(ladder) != len(relay.ReasoningLadder) {
		t.Fatalf("期望 %d 个规范档位，实际 %d", len(relay.ReasoningLadder), len(ladder))
	}
	for i, lv := range ladder {
		entry, _ := lv.(map[string]any)
		if entry["id"] != relay.ReasoningLadder[i] {
			t.Fatalf("第 %d 档期望 %s，实际 %v", i, relay.ReasoningLadder[i], entry["id"])
		}
		if _, ok := entry["label"].(string); !ok {
			t.Fatalf("档位 %v 缺少 label", entry["id"])
		}
	}

	items, _ := payload["models"].([]any)
	found := map[string]any{}
	for _, it := range items {
		m, _ := it.(map[string]any)
		id, _ := m["id"].(string)
		found[id] = m["reasoning"]
	}
	if support, _ := found["gpt-5.1"].(map[string]any); support == nil {
		t.Fatalf("目录里 gpt-5.1 应支持思考：%v", found)
	}
	if found["agnes-3.0-flash"] != nil {
		t.Fatalf("目录里 agnes-3.0-flash 应为 null，实际 %v", found["agnes-3.0-flash"])
	}
}

// reasoning_effort 必须真的被翻译成上游参数，而不是原样透传。
func TestChatTranslatesReasoningEffort(t *testing.T) {
	var got map[string]any
	up := fakeJSONUpstream(t, func(body map[string]any) {
		got = body
	})
	defer up.Close()

	s := finishReasonServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "GLM 渠道", Kind: store.KindOpenAI, BaseURLs: []string{up.URL},
		APIKeys: []string{"sk-up"}, NoVersionPath: true, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, err := s.st.SaveModel(store.Model{
		Name: "glm-4.6", UpstreamName: "glm-4.6", Capability: store.CapChat,
		ProviderIDs: []int64{p.ID}, Enabled: true,
	}); err != nil {
		t.Fatalf("建模型失败：%v", err)
	}
	k, _ := s.st.SaveAPIKey(store.APIKey{Name: "t", Key: "sk-test-rsn-chat", Enabled: true})

	body := `{"model":"glm-4.6","stream":false,"reasoning_effort":"high",` +
		`"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+k.Key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("期望 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	th, _ := got["thinking"].(map[string]any)
	if th == nil || th["type"] != "enabled" {
		t.Fatalf("GLM 上游应收到 thinking.type=enabled，实际 body=%v", got)
	}
	if _, has := got["reasoning_effort"]; has {
		t.Fatalf("开关型方言不应把 reasoning_effort 透传给上游，实际 body=%v", got)
	}
}
