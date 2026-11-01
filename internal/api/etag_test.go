package api

// ETag 中间件的回归测试。
//
// 为什么这些用例必须存在：ETag 是「允许中间缓存复用响应」的唯一开关，
// 一旦白名单写错一个路径，就可能把管理面数据或密钥缓存到 Cloudflare 边缘。
// 下面几条就是守住这条边界的护栏。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestApiETagRevalidation /api/meta 带 If-None-Match 回来时必须 304 且空 body。
func TestApiETagRevalidation(t *testing.T) {
	s := newTestServer(t)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/meta", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("首次请求状态码 = %d，期望 200", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("首次响应缺少 ETag")
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age=300") {
		t.Fatalf("Cache-Control = %q，应含 max-age=300", cc)
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/api/meta", nil)
	req2.Header.Set("If-None-Match", etag)
	s.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("带 If-None-Match 状态码 = %d，期望 304", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("304 不应带 body，实际 %d 字节", rec2.Body.Len())
	}
}

// TestApiETagNotOnSensitiveEndpoints 敏感接口绝不能带缓存语义。
//
// 这是本文件最重要的一条：密钥、渠道、日志、统计这些一旦被边缘缓存，
// 会出现「改了配置但页面还是旧值」，密钥类接口更可能把明文留在 CDN。
func TestApiETagNotOnSensitiveEndpoints(t *testing.T) {
	s := newTestServer(t)
	forbidden := []string{
		"/api/keys",           // 对外密钥
		"/api/providers",      // 渠道（含上游密钥）
		"/api/settings",       // 管理设置
		"/api/logs",           // 调用日志（实时）
		"/api/overview",       // 概览（实时）
		"/api/admin/status",   // 管理面
		"/api/openapi/tokens", // 令牌管理
	}
	for _, p := range forbidden {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("%s 不该带 ETag，实际 %q", p, etag)
		}
		if cc := rec.Header().Get("Cache-Control"); strings.Contains(cc, "max-age") {
			t.Fatalf("%s 不该带 max-age 缓存，实际 Cache-Control=%q", p, cc)
		}
	}
}

// TestApiETagNotOnWriteMethods 写接口绝不能被缓存。
func TestApiETagNotOnWriteMethods(t *testing.T) {
	s := newTestServer(t)
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		req := httptest.NewRequest(m, "/api/meta", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("%s /api/meta 不该带 ETag，实际 %q", m, etag)
		}
	}
}

// TestApiETagChangesWithContent 内容变了 ETag 必须跟着变，
// 否则 304 会让客户端一直拿到过期数据。
func TestApiETagChangesWithContent(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/meta", nil))
	first := rec.Header().Get("ETag")

	// 改一个会进 meta 的设置项，再取一次。
	if err := s.st.SetSetting("panel_title", "改过的标题"); err != nil {
		t.Fatalf("写入设置失败：%v", err)
	}
	rec2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec2, httptest.NewRequest("GET", "/api/meta", nil))
	second := rec2.Header().Get("ETag")

	if first == second {
		t.Fatal("内容变了但 ETag 未变，客户端会一直拿到旧数据")
	}
	// 旧 ETag 必须失效
	rec3 := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/meta", nil)
	req.Header.Set("If-None-Match", first)
	s.Handler().ServeHTTP(rec3, req)
	if rec3.Code != http.StatusOK {
		t.Fatalf("内容已变却返回 %d，应回 200 而不是 304", rec3.Code)
	}
}

// TestApiETagRespectsNoCacheRequest 客户端明确要求不复用时不得回 304。
func TestApiETagRespectsNoCacheRequest(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/meta", nil))
	etag := rec.Header().Get("ETag")

	rec2 := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/meta", nil)
	req.Header.Set("If-None-Match", etag)
	req.Header.Set("Cache-Control", "no-cache")
	s.Handler().ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("客户端要求 no-cache 却返回 %d，应回 200", rec2.Code)
	}
}

// TestEtagMatches 覆盖客户端可能发来的各种 If-None-Match 写法。
func TestEtagMatches(t *testing.T) {
	cases := []struct {
		header string
		etag   string
		want   bool
	}{
		{`"abc"`, `"abc"`, true},
		{`"x", "abc"`, `"abc"`, true},   // 多值列表
		{`W/"abc"`, `"abc"`, true},      // 弱校验前缀
		{`  "abc"  `, `"abc"`, true},    // 带空白
		{`*`, `"abc"`, true},            // 通配
		{`"other"`, `"abc"`, false},     // 不匹配
		{``, `"abc"`, false},            // 空
		{`"abc-extra"`, `"abc"`, false}, // 前缀不算命中
	}
	for _, c := range cases {
		if got := etagMatches(c.header, c.etag); got != c.want {
			t.Fatalf("etagMatches(%q, %q) = %v，期望 %v", c.header, c.etag, got, c.want)
		}
	}
}
