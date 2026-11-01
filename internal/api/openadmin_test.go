package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/store"
)

// newOpenTestServer 构造一个带开放 API Token 的测试实例。
func newOpenTestServer(t *testing.T, token string) *Server {
	t.Helper()
	s := newTestServer(t)
	if token != "" {
		s.cfg.AdminAPITokens = token
	}
	return s
}

// callOpen 发起一次开放 API 请求。
func callOpen(t *testing.T, s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	// 走完整 Handler，验证路由与鉴权链路的真实行为。
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// TestOpenAPIFailClosed 未配置 Token 时开放 API 必须一律 401。
// 这是整套设计最重要的性质：漏配配置不能等于「敞开管理面」。
func TestOpenAPIFailClosed(t *testing.T) {
	s := newOpenTestServer(t, "")

	for _, path := range []string{
		"/open/v1", "/open/v1/meta", "/open/v1/providers", "/open/v1/models",
		"/open/v1/keys", "/open/v1/catalog", "/open/v1/settings", "/open/v1/backup",
	} {
		rec := callOpen(t, s, http.MethodGet, path, "", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s 未配 Token 时应 401，实际 %d", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "open_api_disabled") {
			t.Fatalf("%s 错误语义应为 open_api_disabled，实际 %s", path, rec.Body.String())
		}
	}

	// 写接口同样要拦住——否则「读不了但能删」比不开放更危险。
	rec := callOpen(t, s, http.MethodDelete, "/open/v1/models/1", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未配 Token 时删除模型应 401，实际 %d", rec.Code)
	}
}

// TestOpenAPIRejectsBadToken 配了 Token 后，错 Token 必须被拒。
func TestOpenAPIRejectsBadToken(t *testing.T) {
	s := newOpenTestServer(t, "right-token")

	for _, tok := range []string{"", "wrong-token", "right-token-extra", "tokenn"} {
		req := httptest.NewRequest(http.MethodGet, "/open/v1/meta", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("Token %q 应被拒，实际 %d", tok, rec.Code)
		}
	}
	// 大小写与首尾空格按「手工抄录友好」处理，视为同一枚 Token。
	req := httptest.NewRequest(http.MethodGet, "/open/v1/meta", nil)
	req.Header.Set("Authorization", "Bearer  RIGHT-TOKEN  ")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("首尾空格应被容忍，实际 %d", rec.Code)
	}
}

// TestOpenAPIAcceptsValidToken 正确 Token 放行。
func TestOpenAPIAcceptsValidToken(t *testing.T) {
	s := newOpenTestServer(t, "right-token")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/meta", "right-token", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("正确 Token 应放行，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

// TestOpenAPIHashedTokenStoredInSettings 设置里存的是哈希，明文也能通过校验。
func TestOpenAPIHashedTokenStoredInSettings(t *testing.T) {
	s := newOpenTestServer(t, "")
	plain, hash, err := newOpenToken()
	if err != nil {
		t.Fatalf("生成 Token 失败：%v", err)
	}
	if err := s.setOpenTokens([]string{hash}); err != nil {
		t.Fatalf("写入 Token 失败：%v", err)
	}
	if got := s.st.GetSetting(SettingAdminAPITokens, ""); strings.Contains(got, plain) {
		t.Fatalf("库里不应出现明文 Token，实际存了 %q", got)
	}
	if !s.openAPIEnabled() {
		t.Fatalf("配了哈希 Token 后应视为已启用")
	}
	if rec := callOpen(t, s, http.MethodGet, "/open/v1/meta", plain, ""); rec.Code != http.StatusOK {
		t.Fatalf("明文 Token 应能通过哈希校验，实际 %d", rec.Code)
	}
}

// TestOpenTokenRevoke 吊销后立即失效。
func TestOpenTokenRevoke(t *testing.T) {
	s := newOpenTestServer(t, "")
	plain, hash, err := newOpenToken()
	if err != nil {
		t.Fatalf("生成 Token 失败：%v", err)
	}
	if err := s.setOpenTokens([]string{hash}); err != nil {
		t.Fatalf("写入失败：%v", err)
	}
	if rec := callOpen(t, s, http.MethodGet, "/open/v1/meta", plain, ""); rec.Code != http.StatusOK {
		t.Fatalf("吊销前应放行，实际 %d", rec.Code)
	}
	ok, err := s.revokeOpenToken(hash)
	if err != nil || !ok {
		t.Fatalf("吊销失败：ok=%v err=%v", ok, err)
	}
	if rec := callOpen(t, s, http.MethodGet, "/open/v1/meta", plain, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("吊销后应 401，实际 %d", rec.Code)
	}
}

// TestOpenAPINotFound 未注册路径返回 404 而不是 SPA 页面。
func TestOpenAPINotFound(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/nope", "tok", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未注册路径应 404，实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "meta") {
		t.Fatalf("404 应提示可用接口清单，实际 %s", rec.Body.String())
	}
}

// TestOpenAPICatalogMatchesRoutes 端点目录与真实路由必须一致。
// 这是「文档 = 实现」的守卫：目录里写了但没注册（或反之）都会被抓到。
func TestOpenAPICatalogMatchesRoutes(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	handler := s.Handler()

	for _, ep := range openEndpointCatalog() {
		// 把 {id} / {hash} 换成合法样例值
		path := strings.NewReplacer("{id}", "1", "{hash}", "deadbeef").Replace(ep["path"])
		req := httptest.NewRequest(ep["method"], path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		// 404 说明目录里写了但没注册路由（openNotFound 会命中）。
		if rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "开放 API 没有这个接口") {
			t.Errorf("端点目录里的 %s %s 未注册路由", ep["method"], ep["path"])
		}
	}
}

// TestOpenAPIAllCatalogRoutesRegistered 反向校验：注册了的路由都在目录里。
func TestOpenAPIAllCatalogRoutesRegistered(t *testing.T) {
	// 收集目录里的 METHOD+PATH
	known := map[string]bool{}
	for _, ep := range openEndpointCatalog() {
		known[ep["method"]+" "+ep["path"]] = true
	}
	// 从路由表反推：用一个「一定 404 的 id」探测每个候选路径，
	// 若返回的不是 openNotFound 说明路由存在但不在目录里。
	s := newOpenTestServer(t, "tok")
	candidates := []string{
		"GET /open/v1/meta", "GET /open/v1/schema", "GET /open/v1/openapi.json",
		"POST /open/v1/auth/tokens", "GET /open/v1/auth/status",
		"POST /open/v1/providers/test", "POST /open/v1/providers/batch",
		"GET /open/v1/providers/health", "POST /open/v1/providers/reset",
		"POST /open/v1/catalog/import", "POST /open/v1/catalog/discover",
		"POST /open/v1/models/batch", "POST /open/v1/models/preset",
		"POST /open/v1/models/aggregate", "POST /open/v1/models/ai-create",
		"POST /open/v1/models/ai-create/commit", "POST /open/v1/models/benchmark",
		"POST /open/v1/keys/batch", "POST /open/v1/skills/generate",
		"POST /open/v1/settings/public-url-check", "POST /open/v1/selfcheck",
		"GET /open/v1/health/history", "POST /open/v1/notify/test",
		"GET /open/v1/overview", "GET /open/v1/stats", "GET /open/v1/upstreams",
		"GET /open/v1/setup", "GET /open/v1/backup", "POST /open/v1/backup",
		"DELETE /open/v1/logs",
	}
	for _, c := range candidates {
		parts := strings.SplitN(c, " ", 2)
		if known[c] {
			continue // 已登记，跳过
		}
		req := httptest.NewRequest(parts[0], parts[1], strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), "开放 API 没有这个接口") {
			t.Errorf("路由 %s 已注册但不在端点目录里", c)
		}
	}
}

// TestOpenAPIRevealMasksSecrets 列表默认脱敏，reveal=1 才给明文。
// 防的是「脚本把列表结果打进 CI 日志 = 凭据泄露」。
func TestOpenAPIRevealMasksSecrets(t *testing.T) {
	s := newOpenTestServer(t, "tok")

	if _, err := s.st.SaveProvider(store.Provider{
		Name: "P1", Kind: store.KindOpenAI,
		BaseURLs: []string{"https://example.com/v1"},
		APIKeys:  []string{"sk-super-secret-key-value"},
		Enabled:  true,
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, err := s.st.SaveAPIKey(store.APIKey{
		Name: "K1", Enabled: true, Models: []string{},
	}); err != nil {
		t.Fatalf("建密钥失败：%v", err)
	}

	rec := callOpen(t, s, http.MethodGet, "/open/v1/providers", "tok", "")
	if strings.Contains(rec.Body.String(), "sk-super-secret-key-value") {
		t.Fatalf("渠道列表默认不应泄露上游密钥明文")
	}
	if !strings.Contains(rec.Body.String(), "******") {
		t.Fatalf("应返回打码值，实际 %s", rec.Body.String())
	}

	rec = callOpen(t, s, http.MethodGet, "/open/v1/providers?reveal=1", "tok", "")
	if !strings.Contains(rec.Body.String(), "sk-super-secret-key-value") {
		t.Fatalf("reveal=1 时应返回明文，实际 %s", rec.Body.String())
	}

	// 对外密钥同理
	rec = callOpen(t, s, http.MethodGet, "/open/v1/keys", "tok", "")
	var keys []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &keys); err != nil {
		t.Fatalf("解析密钥列表失败：%v", err)
	}
	if len(keys) == 0 {
		t.Fatalf("密钥列表应非空")
	}
	raw, _ := keys[0]["key"].(string)
	if !strings.Contains(raw, "*") {
		t.Fatalf("对外密钥列表默认应脱敏，实际 %q", raw)
	}
}

// TestMaskSecret 脱敏函数本身的边界：短密钥不能整体暴露。
func TestMaskSecret(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"short", "*****"},
		{"0123456789abcdef", "012345********cdef"},
	}
	for _, c := range cases {
		if got := maskSecret(c.in); got != c.want {
			t.Fatalf("maskSecret(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestOpenAggregateDryRun 聚合建模的 dry_run 不应真的写库。
func TestOpenAggregateDryRun(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	p, err := s.st.SaveProvider(store.Provider{
		Name: "NIM", Kind: store.KindOpenAI,
		BaseURLs: []string{"https://example.com/v1"},
		APIKeys:  []string{"k"}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	for _, m := range []string{"up-a", "up-b"} {
		if _, err := s.st.SaveCatalogModel(store.CatalogModel{
			ProviderID: p.ID, ModelID: m, Capability: store.CapChat, Enabled: true,
		}); err != nil {
			t.Fatalf("建模型库条目失败：%v", err)
		}
	}

	body := `{"provider_id":` + itoa(p.ID) + `,"name":"agg-test","dry_run":true}`
	rec := callOpen(t, s, http.MethodPost, "/open/v1/models/aggregate", "tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("聚合干跑应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"committed":false`) {
		t.Fatalf("干跑响应应标明未落库，实际 %s", rec.Body.String())
	}
	if _, err := s.st.GetModelByName("agg-test"); err == nil {
		t.Fatalf("dry_run 不应写入模型")
	}

	// 真跑一次：应落库且带上两个上游
	body = `{"provider_id":` + itoa(p.ID) + `,"name":"agg-test"}`
	rec = callOpen(t, s, http.MethodPost, "/open/v1/models/aggregate", "tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("聚合应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	m, err := s.st.GetModelByName("agg-test")
	if err != nil {
		t.Fatalf("聚合后模型应存在：%v", err)
	}
	if got := len(m.AllInputs()); got != 2 {
		t.Fatalf("聚合模型应含 2 个上游，实际 %d", got)
	}
}

// TestOpenAggregateRejectsDuplicate 默认不允许覆盖同名模型。
func TestOpenAggregateRejectsDuplicate(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	p, _ := s.st.SaveProvider(store.Provider{
		Name: "NIM", Kind: store.KindOpenAI,
		BaseURLs: []string{"https://example.com/v1"}, APIKeys: []string{"k"}, Enabled: true,
	})
	_, _ = s.st.SaveCatalogModel(store.CatalogModel{
		ProviderID: p.ID, ModelID: "up-a", Capability: store.CapChat, Enabled: true,
	})
	if _, err := s.st.SaveModel(store.Model{
		Name: "dup", Capability: store.CapChat, Enabled: true,
		Inputs: []store.ModelInput{{ProviderID: p.ID, UpstreamName: "up-a"}},
	}); err != nil {
		t.Fatalf("预置模型失败：%v", err)
	}
	rec := callOpen(t, s, http.MethodPost, "/open/v1/models/aggregate", "tok",
		`{"provider_id":`+itoa(p.ID)+`,"name":"dup"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("同名模型应 409，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

// TestOpenProviderCRUDViaAPI 验证「面板能做的 API 也能做」这条核心承诺。
func TestOpenProviderCRUDViaAPI(t *testing.T) {
	s := newOpenTestServer(t, "tok")

	// 建
	rec := callOpen(t, s, http.MethodPost, "/open/v1/providers", "tok",
		`{"name":"ViaAPI","kind":"openai","base_urls":["https://api.example.com"],"api_keys":["sk-abc123456789"],"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("建渠道应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var p store.Provider
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if p.ID == 0 {
		t.Fatalf("建渠道应返回 id")
	}

	// 读
	rec = callOpen(t, s, http.MethodGet, "/open/v1/providers/"+itoa(p.ID), "tok", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("读渠道应 200，实际 %d", rec.Code)
	}

	// 改
	rec = callOpen(t, s, http.MethodPut, "/open/v1/providers/"+itoa(p.ID), "tok",
		`{"name":"ViaAPI2","kind":"openai","base_urls":["https://api.example.com"],"api_keys":["sk-abc123456789"],"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("改渠道应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if got, _ := s.st.GetProvider(p.ID); got.Name != "ViaAPI2" || got.Enabled {
		t.Fatalf("更新未生效：%+v", got)
	}

	// 删
	rec = callOpen(t, s, http.MethodDelete, "/open/v1/providers/"+itoa(p.ID), "tok", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("删渠道应 200，实际 %d", rec.Code)
	}
	if _, err := s.st.GetProvider(p.ID); err == nil {
		t.Fatalf("渠道应已删除")
	}
}

// TestOpenKeyCreateReturnsPlaintextOnce 新建密钥返回一次明文，之后列表只给脱敏值。
func TestOpenKeyCreateReturnsPlaintextOnce(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodPost, "/open/v1/keys", "tok",
		`{"name":"api-key-1","models":[],"enabled":true,"rpm":60}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("建密钥应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var k store.APIKey
	if err := json.Unmarshal(rec.Body.Bytes(), &k); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.HasPrefix(k.Key, "sk-") {
		t.Fatalf("新建密钥应返回明文 sk- 开头的值，实际 %q", k.Key)
	}

	rec = callOpen(t, s, http.MethodGet, "/open/v1/keys", "tok", "")
	if strings.Contains(rec.Body.String(), k.Key) {
		t.Fatalf("列表不应再出现明文密钥")
	}
}

// TestOpenProvisionDryRun 一站式接入的干跑只给计划不改数据。
func TestOpenProvisionDryRun(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	// store.Open 会种入内置渠道，这里按「数量不变」判断更稳。
	before, _ := s.st.ListProviders()
	body := `{"provider":{"name":"NewUp","kind":"openai","base_urls":["https://new.example.com"],"api_keys":["sk-x"]},"discover":true,"model":{"name":"new-model"},"dry_run":true}`
	rec := callOpen(t, s, http.MethodPost, "/open/v1/provision", "tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("provision 干跑应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"committed":false`) {
		t.Fatalf("干跑应标明未提交，实际 %s", rec.Body.String())
	}
	after, _ := s.st.ListProviders()
	if len(after) != len(before) {
		t.Fatalf("干跑不应创建渠道，实际从 %d 个变成 %d 个", len(before), len(after))
	}
}

// TestOpenProvisionCreatesProvider 一站式接入真的建出渠道。
func TestOpenProvisionCreatesProvider(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	// 不开 discover，避免测试去连真实上游。
	body := `{"provider":{"name":"RealOne","kind":"openai","base_urls":["https://real.example.com"],"api_keys":["sk-secret"]},"api_key":{"name":"k1","rpm":30}}`
	rec := callOpen(t, s, http.MethodPost, "/open/v1/provision", "tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("provision 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"committed":true`) {
		t.Fatalf("应标明已提交，实际 %s", rec.Body.String())
	}
	// 按名字找，比断言总数稳（内置渠道数可能随版本变）
	provs, _ := s.st.ListProviders()
	var found *store.Provider
	for i := range provs {
		if provs[i].Name == "RealOne" {
			found = &provs[i]
		}
	}
	if found == nil {
		t.Fatalf("渠道 RealOne 未建成")
	}
	if len(found.APIKeys) != 1 || found.APIKeys[0] != "sk-secret" {
		t.Fatalf("上游密钥未正确落库：%+v", found.APIKeys)
	}
	keys, _ := s.st.ListAPIKeys()
	if len(keys) != 1 {
		t.Fatalf("对外密钥未建成，实际 %d 个", len(keys))
	}
	if keys[0].RPM != 30 {
		t.Fatalf("密钥参数未生效，rpm=%d", keys[0].RPM)
	}
	// 密钥明文只在 provision 响应里回显一次
	if !strings.Contains(rec.Body.String(), keys[0].Key) {
		t.Fatalf("provision 响应应回显一次密钥明文")
	}
}

// TestOpenSettingsSave 开放 API 能改设置并立即生效。
func TestOpenSettingsSave(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodPost, "/open/v1/settings", "tok",
		`{"panel_title":"来自 API 的标题"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("存设置应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if got := s.st.GetSetting(SettingPanelTitle, ""); got != "来自 API 的标题" {
		t.Fatalf("设置未生效，got %q", got)
	}
	// 密码哈希绝不能通过开放 API 读出去
	rec = callOpen(t, s, http.MethodGet, "/open/v1/settings", "tok", "")
	if strings.Contains(rec.Body.String(), SettingAdminSalt) {
		t.Fatalf("设置响应不应包含管理员盐值")
	}
}

// TestOpenMetaSelfDescribing meta 至少要列出若干接口与鉴权方式。
func TestOpenMetaSelfDescribing(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/meta", "tok", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("meta 应 200，实际 %d", rec.Code)
	}
	for _, want := range []string{"/open/v1/providers", "/open/v1/models/aggregate", "Authorization"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("meta 缺少 %s：%s", want, rec.Body.String())
		}
	}
}

// TestOpenOpenAPISpecValid 生成的 OpenAPI 规格必须是结构完整的 JSON。
func TestOpenOpenAPISpecValid(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/openapi.json", "tok", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi.json 应 200，实际 %d", rec.Code)
	}
	var spec map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("规格不是合法 JSON：%v", err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi 版本应为 3.1.0，实际 %v", spec["openapi"])
	}
	paths, ok := spec["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Fatalf("规格里应有 paths")
	}
	if _, ok := paths["/open/v1/models/aggregate"]; !ok {
		t.Fatalf("规格缺少聚合建模接口")
	}
	comps, ok := spec["components"].(map[string]any)
	if !ok {
		t.Fatalf("规格缺少 components")
	}
	if _, ok := comps["securitySchemes"]; !ok {
		t.Fatalf("规格缺少鉴权方案声明")
	}
}

// TestOpenSpecCoversAllCatalogEndpoints 规格要覆盖端点目录里的每一条。
func TestOpenSpecCoversAllCatalogEndpoints(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/openapi.json", "tok", "")
	var spec struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("解析规格失败：%v", err)
	}
	for _, ep := range openEndpointCatalog() {
		methods, ok := spec.Paths[ep["path"]]
		if !ok {
			t.Errorf("规格缺少路径 %s", ep["path"])
			continue
		}
		if _, ok := methods[strings.ToLower(ep["method"])]; !ok {
			t.Errorf("规格缺少 %s %s", ep["method"], ep["path"])
		}
	}
}

// TestOpenSchemaHasAllEntities 字段说明要覆盖各主要实体。
func TestOpenSchemaHasAllEntities(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodGet, "/open/v1/schema", "tok", "")
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	for _, key := range []string{"provider", "catalog_model", "model", "api_key", "skill"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("schema 缺少实体 %s", key)
		}
	}
}

// TestOpenCatalogDiscoverNeedsProvider discover 缺参数要给出可读错误。
func TestOpenCatalogDiscoverNeedsProvider(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	rec := callOpen(t, s, http.MethodPost, "/open/v1/catalog/discover", "tok", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 provider_id 应 400，实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "provider_id") {
		t.Fatalf("错误信息应点名缺失字段，实际 %s", rec.Body.String())
	}
}

// TestOpenCatalogManualEntry 通过 API 手工新建模型库条目（无需探测）。
func TestOpenCatalogManualEntry(t *testing.T) {
	s := newOpenTestServer(t, "tok")
	p, _ := s.st.SaveProvider(store.Provider{
		Name: "M", Kind: store.KindOpenAI,
		BaseURLs: []string{"https://e.com"}, APIKeys: []string{"k"}, Enabled: true,
	})
	rec := callOpen(t, s, http.MethodPost, "/open/v1/catalog", "tok",
		`{"provider_id":`+itoa(p.ID)+`,"model_id":"manual-model","capability":"chat","context_length":128000,"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("手工登记模型库条目应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var cm store.CatalogModel
	if err := json.Unmarshal(rec.Body.Bytes(), &cm); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cm.ContextLength != 128000 {
		t.Fatalf("上下文长度应保留，实际 %d", cm.ContextLength)
	}
	list, _ := s.st.ListCatalogModels(p.ID, "")
	if len(list) != 1 || list[0].ModelID != "manual-model" {
		t.Fatalf("模型库未落库：%+v", list)
	}
}

// TestSanitizeModelName 模型名清洗要能生成合法字符。
func TestSanitizeModelName(t *testing.T) {
	cases := map[string]string{
		"NVIDIA NIM":  "nvidia-nim",
		"腾讯 混元":     "model",
		"gpt-4.1":     "gpt-4-1",
		"":            "model",
	}
	for in, want := range cases {
		if got := sanitizeModelName(in); got != want {
			t.Fatalf("sanitizeModelName(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestModalityRank 纯文本排最前（便宜的先走）。
func TestModalityRank(t *testing.T) {
	text := modalityRank([]string{store.ModalityText})
	vision := modalityRank([]string{store.ModalityText, store.ModalityImage})
	if !(text < vision) {
		t.Fatalf("纯文本 rank(%d) 应小于多模态 rank(%d)", text, vision)
	}
}

// TestPanelOpenTokensNeverLeakPlaintext 面板令牌列表绝不能出现明文。
// 这是「只存哈希」承诺的回归守卫：哪天有人图省事改成存明文，这里立刻红。
func TestPanelOpenTokensNeverLeakPlaintext(t *testing.T) {
	s := newOpenTestServer(t, "")
	plain, hash, err := newOpenToken()
	if err != nil {
		t.Fatalf("生成 Token 失败：%v", err)
	}
	if err := s.setOpenTokens([]string{hash}); err != nil {
		t.Fatalf("写入令牌失败：%v", err)
	}
	rec := httptest.NewRecorder()
	s.handlePanelOpenTokens(rec, httptest.NewRequest("GET", "/api/openapi/tokens", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, plain) {
		t.Fatalf("列表里泄漏了令牌明文：%s", body)
	}
	if !strings.Contains(body, shortHash(hash)) {
		t.Fatalf("列表应含哈希前缀 %s，实际：%s", shortHash(hash), body)
	}
	// 库里令牌用「哈希前缀…」做辨认标签
	if !strings.Contains(body, shortHash(hash)+"…") {
		t.Fatalf("preview 应为 %s…，实际：%s", shortHash(hash), body)
	}
}

// TestPanelOpenTokensEnvPreviewDistinguishes 两枚 env 令牌界面上必须能分辨。
// 它们的明文前 8 位可能相同（都是 env_tok_ 开头），只显示前缀会让人分不清谁是谁。
// 短令牌（如 env_alpha / env_beta）更极端：整体打码会变成两个一样的 ****。
func TestPanelOpenTokensEnvPreviewDistinguishes(t *testing.T) {
	s := newOpenTestServer(t, "env_tok_alpha,env_tok_beta")
	rec := httptest.NewRecorder()
	s.handlePanelOpenTokens(rec, httptest.NewRequest("GET", "/api/openapi/tokens", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", rec.Code)
	}
	var out struct {
		EnvCount int `json:"env_count"`
		Tokens   []struct {
			Preview string `json:"preview"`
			Source  string `json:"source"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if out.EnvCount != 2 || len(out.Tokens) != 2 {
		t.Fatalf("env_count=%d tokens=%d，期望都是 2", out.EnvCount, len(out.Tokens))
	}
	if out.Tokens[0].Preview == out.Tokens[1].Preview {
		t.Fatalf("两枚 env 令牌的 preview 相同（%q），界面上无法分辨", out.Tokens[0].Preview)
	}
	// env 令牌不能被库接口吊销，必须明确报错而不是假装成功
	rec2 := httptest.NewRecorder()
	s.handlePanelOpenTokenRevoke(rec2, httptest.NewRequest("DELETE", "/api/openapi/tokens/env_tok_alpha", nil))
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("吊销 env 令牌状态码 = %d，期望 400（明确拒绝）", rec2.Code)
	}
}

// TestEnvTokenPreviewShortTokens 短令牌也要能分辨。
// 这是真实踩过的坑：maskSecret 对 <=10 位的串整体打码，
// env_alpha 和 env_beta 会双双显示成 ********，用户没法知道该改 env 里的哪一条。
func TestEnvTokenPreviewShortTokens(t *testing.T) {
	cases := map[string]string{
		"env_alpha": "env…pha",
		"env_beta":  "env…eta",
	}
	for in, want := range cases {
		if got := envTokenPreview(in); got != want {
			t.Fatalf("envTokenPreview(%q) = %q，期望 %q", in, got, want)
		}
	}
	a, b := envTokenPreview("env_alpha"), envTokenPreview("env_beta")
	if a == b {
		t.Fatalf("短令牌 preview 撞了：%q", a)
	}
	// 过短的串原样返回，别整条打码成什么都看不出
	if got := envTokenPreview("abc"); got != "abc" {
		t.Fatalf("envTokenPreview(\"abc\") = %q，期望原样返回", got)
	}
}

// TestPublicBaseURLForUsageExample 示例里的地址必须用户真能访问。
// 写死 127.0.0.1:8080 的话，部署在 8787 或反代后面的人复制 curl 直接 404。
func TestPublicBaseURLForUsageExample(t *testing.T) {
	s := newOpenTestServer(t, "")

	// 1) 配了 PublicURL 就用它
	s.cfg.PublicURL = "https://relay.example.com/"
	if got := s.publicBaseURL(httptest.NewRequest("GET", "/api/openapi/tokens", nil)); got != "https://relay.example.com" {
		t.Fatalf("配了 PublicURL 时 = %q，期望 https://relay.example.com", got)
	}

	// 2) 没配就用请求的真实 Host（面板跑在 9523 就该给 9523）
	s.cfg.PublicURL = ""
	req := httptest.NewRequest("GET", "/api/openapi/tokens", nil)
	req.Host = "127.0.0.1:9523"
	if got := s.publicBaseURL(req); got != "http://127.0.0.1:9523" {
		t.Fatalf("用请求 Host 时 = %q，期望 http://127.0.0.1:9523", got)
	}

	// 3) 反代后面：X-Forwarded-Proto/Host 优先
	rev := httptest.NewRequest("GET", "/api/openapi/tokens", nil)
	rev.Host = "internal:8787"
	rev.Header.Set("X-Forwarded-Proto", "https")
	rev.Header.Set("X-Forwarded-Host", "relay.example.com")
	if got := s.publicBaseURL(rev); got != "https://relay.example.com" {
		t.Fatalf("反代场景 = %q，期望 https://relay.example.com", got)
	}

	// 4) 多级反代串成 "a, b" 时取第一个
	multi := httptest.NewRequest("GET", "/api/openapi/tokens", nil)
	multi.Header.Set("X-Forwarded-Host", "outer.example.com, inner:8787")
	if got := s.publicBaseURL(multi); got != "http://outer.example.com" {
		t.Fatalf("多级反代 = %q，期望 http://outer.example.com", got)
	}

	// 5) Host 也空时才退到本机兜底，不能是空串
	none := httptest.NewRequest("GET", "/api/openapi/tokens", nil)
	none.Host = ""
	if got := s.publicBaseURL(none); got == "" {
		t.Fatal("兜底地址不应为空串")
	}
}

// TestPanelTokenUsageExampleIsUsable 生成的 curl 示例要指向真实可访问的地址。
func TestPanelTokenUsageExampleIsUsable(t *testing.T) {
	s := newOpenTestServer(t, "")
	req := httptest.NewRequest("POST", "/api/openapi/tokens", nil)
	req.Host = "10.0.0.9:8787"
	rec := httptest.NewRecorder()
	s.handlePanelOpenTokenCreate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200：%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Token string `json:"token"`
		Usage string `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.Contains(out.Usage, "10.0.0.9:8787") {
		t.Fatalf("示例未用真实 Host：%s", out.Usage)
	}
	if !strings.Contains(out.Usage, out.Token) {
		t.Fatalf("示例里应带上刚生成的令牌明文：%s", out.Usage)
	}
	// 这枚示例里的令牌必须真的能用
	if rec := callOpen(t, s, "GET", "/open/v1/meta", out.Token, ""); rec.Code != http.StatusOK {
		t.Fatalf("示例令牌调 /open/v1/meta = %d，期望 200：%s", rec.Code, rec.Body.String())
	}
}

// itoa 避免测试里到处 strconv 导包。
func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}