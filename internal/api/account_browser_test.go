package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"happy-relay/internal/account/channel"
)

func TestAddCookiesScopedByDomain(t *testing.T) {
	sess := &browserLoginSession{Cookies: map[string]scopedCookie{}}
	sess.addCookies([]string{
		"SESSION=abc123; Path=/; HttpOnly; Secure",
		"BDUSS=xyz; expires=Wed, 01 Jan 2031 00:00:00 GMT; Path=/",
		"EMPTY=; Path=/",
		"weird-no-equals",
	}, "meoo.com")
	// 第二个域的 Cookie 必须与第一个隔离（秒悟：aliyun ↔ meoo 跨域登录）
	sess.addCookies([]string{"ALIYUN_T=ali; Domain=aliyun.com; Path=/"}, "account.aliyun.com")

	// 按域过滤发送
	got := sess.cookieHeader("meoo.com")
	if !strings.Contains(got, "SESSION=abc123") {
		t.Fatalf("meoo.com 应收到 SESSION：%q", got)
	}
	if strings.Contains(got, "ALIYUN_T") {
		t.Fatalf("aliyun 的 Cookie 不应发给 meoo.com：%q", got)
	}
	ali := sess.cookieHeader("account.aliyun.com")
	if !strings.Contains(ali, "ALIYUN_T=ali") {
		t.Fatalf("aliyun 域应收到 ALIYUN_T：%q", ali)
	}
	if strings.Contains(ali, "SESSION=abc123") {
		t.Fatalf("meoo 的 host-only Cookie 不应发给 aliyun：%q", ali)
	}
	// Domain=aliyun.com 的 Cookie 应匹配子域
	if !strings.Contains(sess.cookieHeader("login.aliyun.com"), "ALIYUN_T=ali") {
		t.Fatalf("Domain Cookie 应匹配子域")
	}
	// 空/删除语义
	sess.addCookies([]string{"EMPTY=; Path=/"}, "meoo.com")
}

// roundTripFunc 用来替换 browserProxyTransport，把请求打到 httptest 服务器。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// testBrowserChannel 是测试专用的 browser 型平台（走注册表注入，不污染真实平台）。
const testBrowserChannel = "test-browser"

func TestBrowserProxyCapturesCookiesAndStripsCSP(t *testing.T) {
	// mock 上游：返回带 Set-Cookie 和 CSP 的页面
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "RACCOON_SESSION=mock-token; Path=/; HttpOnly")
		w.Header().Add("Set-Cookie", "other=1; Path=/")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `<html><head><script src="/app/test.js"></script></head><body>login page</body></html>`)
	}))
	defer upstream.Close()

	// 注册测试平台 spec（可插拔：handler 从注册表取白名单）
	upURL, _ := url.Parse(upstream.URL)
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: upstream.URL + "/login", Hosts: []string{upURL.Host},
		Hint: "测试",
	})

	origTransport := browserProxyTransport
	defer func() { browserProxyTransport = origTransport }()
	browserProxyTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = upURL.Host
		return http.DefaultTransport.RoundTrip(req)
	})

	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/account/browser/p/"+sess.Token+"/login", nil)
	rec := httptest.NewRecorder()
	// 直接调 handler（绕过 admin gate，本就是免密路径）
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("代理应返回 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "login page") {
		t.Fatalf("代理没返回上游页面：%s", rec.Body.String())
	}
	// 根相对资源必须被改写成走代理，否则 iframe 里 404
	if !strings.Contains(rec.Body.String(), "/api/account/browser/p/"+sess.Token+"/http") {
		t.Fatalf("根相对资源没被改写成代理 URL：%s", rec.Body.String())
	}
	// CSP 必须被剥掉（否则 iframe 白屏）
	if rec.Header().Get("Content-Security-Policy") != "" || rec.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("CSP/X-Frame-Options 没被剥掉：%v", rec.Header())
	}
	// Cookie 必须被会话捕获（按响应域归档；cookieHeaderForHosts 内部自己加锁）
	ck := sess.cookieHeaderForHosts([]string{upURL.Host})
	if !strings.Contains(ck, "RACCOON_SESSION=mock-token") {
		t.Fatalf("Cookie 没被捕获：%q", ck)
	}
}

func TestBrowserProxyRewritesRootRelativeLocation(t *testing.T) {
	// 上游未登录时 302 -> /overview（根相对），必须改写成代理 URL，
	// 否则 iframe 按中转站自己的域解析会跳出代理（xfyun 实测踩过）。
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/overview")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: upstream.URL + "/login", Hosts: []string{upURL.Host},
	})
	origTransport := browserProxyTransport
	defer func() { browserProxyTransport = origTransport }()
	browserProxyTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = upURL.Host
		return http.DefaultTransport.RoundTrip(req)
	})

	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/account/browser/p/"+sess.Token+"/", nil)
	rec := httptest.NewRecorder()
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("应透传上游 302，实际 %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	want := "/api/account/browser/p/" + sess.Token + "/http://" + upURL.Host + "/overview"
	if loc != want {
		t.Fatalf("Location 未改写：got %q want %q", loc, want)
	}
}

// TestBrowserProxyRewritesCrossHostLocation 复刻秒悟的登录链路：
// meoo.com 302 -> account.aliyun.com（跨域绝对地址），必须改写走代理，
// 否则浏览器跳出 iframe 直奔真域，Cookie 抓不到（2026-12-04 实测踩过）。
func TestBrowserProxyRewritesCrossHostLocation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://account.aliyun.com/sso/login.htm?response_type=code&client_id=oneday")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: upstream.URL + "/login",
		Hosts:    []string{upURL.Host, "account.aliyun.com"},
	})
	origTransport := browserProxyTransport
	defer func() { browserProxyTransport = origTransport }()
	browserProxyTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = upURL.Host
		return http.DefaultTransport.RoundTrip(req)
	})

	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/account/browser/p/"+sess.Token+"/login", nil)
	rec := httptest.NewRecorder()
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)

	loc := rec.Header().Get("Location")
	want := "/api/account/browser/p/" + sess.Token + "/https://account.aliyun.com/sso/login.htm?response_type=code&client_id=oneday"
	if loc != want {
		t.Fatalf("跨域 Location 未改写：got %q want %q", loc, want)
	}
}

// TestBrowserProxyPassesThroughForeignLocation 白名单外的绝对地址（第三方风控页等）
// 保持原样放行，不能误改写。
func TestBrowserProxyPassesThroughForeignLocation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://third-party.example.com/risk")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: upstream.URL + "/login", Hosts: []string{upURL.Host},
	})
	origTransport := browserProxyTransport
	defer func() { browserProxyTransport = origTransport }()
	browserProxyTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = upURL.Host
		return http.DefaultTransport.RoundTrip(req)
	})

	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/account/browser/p/"+sess.Token+"/login", nil)
	rec := httptest.NewRecorder()
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)

	if loc := rec.Header().Get("Location"); loc != "https://third-party.example.com/risk" {
		t.Fatalf("白名单外 Location 应原样透传，实际 %q", loc)
	}
}

// TestRewriteProxyHTMLAbsoluteAndJS 覆盖 HTML 里白名单内绝对地址与 JS 跳转的改写。
func TestRewriteProxyHTMLAbsoluteAndJS(t *testing.T) {
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Content-Type", "text/html")
	resp.Body = io.NopCloser(strings.NewReader(
		`<a href="https://account.aliyun.com/login">登阿里云</a>` +
			`<img src="https://g.alicdn.com/x.png">` +
			`<script>location.href='https://meoo.com/aliyunLogin?code=1'</script>`))
	up, _ := url.Parse("https://meoo.com")
	allowed := func(host string) bool {
		h := strings.ToLower(host)
		return h == "meoo.com" || h == "account.aliyun.com"
	}
	rewriteProxyHTML(resp, up, "tok", allowed)
	b, _ := io.ReadAll(resp.Body)
	s := string(b)
	if !strings.Contains(s, `href="/api/account/browser/p/tok/https://account.aliyun.com/login"`) {
		t.Fatalf("白名单内绝对地址未改写：%s", s)
	}
	if !strings.Contains(s, `src="https://g.alicdn.com/x.png"`) {
		t.Fatalf("白名单外绝对地址应保持原样：%s", s)
	}
	if !strings.Contains(s, "location.href='/api/account/browser/p/tok/https://meoo.com/aliyunLogin?code=1'") {
		t.Fatalf("JS 跳转未改写：%s", s)
	}
}

// TestBrowserProxyStripsForwardedHeaders 复刻线上反代场景：面板前面挂了
// nginx，请求带着 X-Forwarded-Host 进来；代理给上游的请求必须剥掉这些头，
// 否则秒悟会用它拼 OAuth redirect_uri，阿里云判定不匹配拒绝授权
// （2026-12-04 线上实测踩过）。
func TestBrowserProxyStripsForwardedHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, r.Header.Get("X-Forwarded-Host")+"|"+r.Header.Get("Forwarded")+"|"+r.Host)
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: upstream.URL + "/login", Hosts: []string{upURL.Host},
	})
	origTransport := browserProxyTransport
	defer func() { browserProxyTransport = origTransport }()
	browserProxyTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = upURL.Host
		return http.DefaultTransport.RoundTrip(req)
	})

	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/account/browser/p/"+sess.Token+"/login", nil)
	req.Header.Set("X-Forwarded-Host", "model.iepose.cn")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Forwarded", "host=model.iepose.cn")
	rec := httptest.NewRecorder()
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)

	body := rec.Body.String()
	if body != "||"+upURL.Host {
		t.Fatalf("Forwarded 系头未剥干净 / Host 不对：%q", body)
	}
}

func TestBrowserProxyRejectsNonWhitelistHost(t *testing.T) {
	upURL, _ := url.Parse("https://allowed.example.com")
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: testBrowserChannel, Name: "测试平台", Mode: channel.LoginModeBrowser,
		StartURL: "https://allowed.example.com/login", Hosts: []string{upURL.Host},
	})
	store := NewBrowserLoginStore()
	sess, err := store.create(1, testBrowserChannel)
	if err != nil {
		t.Fatal(err)
	}
	// 请求一个不在白名单里的 URL
	req := httptest.NewRequest(http.MethodGet,
		"/api/account/browser/p/"+sess.Token+"/?url="+url.QueryEscape("https://evil.example.com/"), nil)
	rec := httptest.NewRecorder()
	s := &Server{browserLogin: store}
	s.handleAccountBrowserProxy(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非白名单 host 应返回 403，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

func TestInjectTokenHook(t *testing.T) {
	html := `<!doctype html><html><head><title>x</title></head><body>hi</body></html>`
	out := injectTokenHook(html, "tok123", "https://meoo.com")
	if !strings.Contains(out, "__relayCap") {
		t.Fatal("未注入 hook 脚本")
	}
	if !strings.Contains(out, "/api/account/browser/capture/tok123") {
		t.Fatal("capture 端点路径错误")
	}
	// 运行时 iframe 改写常量应带上代理前缀与上游站点
	if !strings.Contains(out, "var PB='/api/account/browser/p/tok123/'") {
		t.Fatal("缺少 PB 常量")
	}
	if !strings.Contains(out, "var SITE='https://meoo.com'") {
		t.Fatal("缺少 SITE 常量")
	}
	// 注入应在 <head> 之后、body 之前
	if strings.Index(out, "__relayCap") > strings.Index(out, "<body") {
		t.Fatal("hook 应注入在 head 区域")
	}
	// 幂等：已注入过就不再重复
	out2 := injectTokenHook(out, "tok123", "https://meoo.com")
	if strings.Count(out2, "__relayCap") != strings.Count(out, "__relayCap") {
		t.Fatal("重复注入了 hook")
	}
}

func TestJWTLikeAndPayload(t *testing.T) {
	// 三段标准 JWT
	tok := "eyJhbGciOiJIUzI1NiJ9.eyJ1c2VyX2lkIjoiMTIzIiwiZXhwIjoxOTAwMDAwMDAwfQ.abc123sig"
	if !jwtLike(tok) {
		t.Fatal("合法 JWT 应被识别")
	}
	if got := jwtUserID(tok); got != "123" {
		t.Fatalf("uid=%q，期望 123", got)
	}
	if got := jwtExpiry(tok); got != 1900000000 {
		t.Fatalf("exp=%d，期望 1900000000", got)
	}
	for _, bad := range []string{"", "abc", "a.b.c", "xxx.yyy.zzz", "Bearer " + tok} {
		if jwtLike(bad) && bad != "" {
			// Bearer 前缀允许（setCapturedToken 会剥掉），这里只验非法串
			if bad != "Bearer "+tok {
				t.Fatalf("非法串被当 JWT: %q", bad)
			}
		}
	}
	sess := &browserLoginSession{}
	sess.setCapturedToken("Bearer " + tok)
	if sess.capturedToken() != tok {
		t.Fatalf("Bearer 前缀未剥掉：%q", sess.capturedToken())
	}
	sess.setCapturedToken("garbage")
	if sess.capturedToken() != tok {
		t.Fatal("垃圾值不应覆盖已抓到的 JWT")
	}
}
