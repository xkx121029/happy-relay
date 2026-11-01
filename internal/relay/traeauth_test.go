package relay

// traeauth_test.go — TRAE 官方授权 / 续期的测试（假上游，不打真网络）。
//
// 覆盖三件事：授权页 URL 的参数逐字正确、回调链接各种形态的解析、
// ExchangeToken 两条路（设备绑定 / 经典）的请求与回退——其中 DeviceProof
// 的签名要能对着「路径+client+refresh+时间戳+nonce」那串原文验上，
// 这是整个续期机制的自证核心。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func parsePubForTest(t *testing.T, pubPEM string) *ecdsa.PublicKey {
	t.Helper()
	block, _ := pem.Decode([]byte(pubPEM))
	if block == nil {
		t.Fatalf("公钥不是合法 PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatalf("公钥解析失败：%v", err)
	}
	ec, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("公钥不是 ECDSA")
	}
	return ec
}

// ---------- 授权页 URL ----------

func TestTraeAuthorizeURLParams(t *testing.T) {
	site := TraeAuthSiteFor("cn")
	u := TraeAuthorizeURL(site, "1234567890123456", "abcdef0123456789abcdef0123456789", 54321)
	if !strings.HasPrefix(u, "https://www.trae.cn/authorization?") {
		t.Fatalf("授权页地址不对：%s", u)
	}
	q, err := url.ParseQuery(strings.SplitN(u, "?", 2)[1])
	if err != nil {
		t.Fatalf("query 解析失败：%v", err)
	}
	want := map[string]string{
		"login_version":     "1",
		"auth_from":         "solo",
		"login_channel":     "native_ide",
		"auth_type":         "local",
		"client_id":         "ono9krqynydwx5",
		"redirect":          "0",
		"auth_callback_url": "http://127.0.0.1:54321/authorize",
		"device_id":         "1234567890123456",
		"machine_id":        "abcdef0123456789abcdef0123456789",
		"x_device_id":       "1234567890123456",
		"x_machine_id":      "abcdef0123456789abcdef0123456789",
		"x_device_type":     "windows",
		"x_os_version":      "Windows 10 Pro",
		"x_app_type":        "stable",
		"hide_saas_login":   "false",
		"plugin_version":    site.PluginVersion,
		"x_app_version":     site.IDEVersion,
		"x_device_brand":    site.Brand,
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Fatalf("参数 %s 应为 %q，实际 %q", k, v, got)
		}
	}
	if trace := q.Get("login_trace_id"); len(trace) != 36 {
		t.Fatalf("login_trace_id 应是 UUID 形状，实际 %q", trace)
	}
}

func TestTraeAuthorizeURLGlobal(t *testing.T) {
	site := TraeAuthSiteFor("global")
	u := TraeAuthorizeURL(site, "1", "m", 12345)
	if !strings.HasPrefix(u, "https://www.trae.ai/authorization?") {
		t.Fatalf("国际版授权页地址不对：%s", u)
	}
}

// ---------- 设备 ----------

func TestTraeNewDeviceIDDigits(t *testing.T) {
	for _, c := range []struct {
		realm  string
		digits int
	}{{"cn", 16}, {"global", 19}} {
		id := TraeNewDeviceID(c.realm)
		if len(id) != c.digits {
			t.Fatalf("%s 的 device_id 应 %d 位，实际 %q", c.realm, c.digits, id)
		}
		if id[0] == '0' {
			t.Fatalf("device_id 首位不该是 0：%s", id)
		}
		for _, ch := range id {
			if ch < '0' || ch > '9' {
				t.Fatalf("device_id 应全是数字：%s", id)
			}
		}
	}
}

func TestTraeNewMachineID(t *testing.T) {
	m := TraeNewMachineID()
	if len(m) != 32 {
		t.Fatalf("machine_id 应 32 位十六进制，实际 %q", m)
	}
	if _, err := strconv.ParseUint(m[:8], 16, 64); err != nil {
		t.Fatalf("machine_id 应可当十六进制解析：%v", err)
	}
}

func TestTraeNewDeviceKeyIsP256(t *testing.T) {
	pubPEM, privPEM, err := TraeNewDeviceKey()
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	if !strings.HasPrefix(pubPEM, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("公钥 PEM 头不对：%s", pubPEM)
	}
	if !strings.HasPrefix(privPEM, "-----BEGIN PRIVATE KEY-----") {
		t.Fatalf("私钥 PEM 头不对")
	}
	block, _ := pem.Decode([]byte(privPEM))
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("私钥不是 PKCS#8：%v", err)
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		t.Fatalf("设备密钥应为 ECDSA P-256")
	}
}

// DeviceProof 是续期的自证核心：签名必须正好落在
// "POST\n<路径>\n<client>\n<refresh>\n<时间戳>\n<nonce>" 这串原文上。
func TestTraeDeviceProofRoundTrip(t *testing.T) {
	pubPEM, privPEM, err := TraeNewDeviceKey()
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	path, clientID, refresh, nonce := "/trae/api/v3/oauth/ExchangeToken", "ono9krqynydwx5", "refresh-xyz", "0123456789abcdef"
	at := int64(1710000000)
	sigB64, err := traeDeviceProof(privPEM, path, clientID, refresh, at, nonce)
	if err != nil {
		t.Fatalf("签名失败：%v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("签名不是 base64：%v", err)
	}
	text := strings.Join([]string{"POST", path, clientID, refresh, "1710000000", nonce}, "\n")
	digest := sha256.Sum256([]byte(text))
	pub := parsePubForTest(t, pubPEM)
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		t.Fatalf("DeviceProof 与签名串对不上")
	}
	// 原文改一个字符就不该过——防的是「签的别的串」这种静默错位。
	tampered := sha256.Sum256([]byte(text + "x"))
	if ecdsa.VerifyASN1(pub, tampered[:], sig) {
		t.Fatalf("签名不该通过篡改后的文本")
	}
}

func TestTraeDeviceProofRejectsBadKey(t *testing.T) {
	if _, err := traeDeviceProof("not-a-pem", "/p", "c", "r", 1, "n"); err == nil {
		t.Fatalf("坏私钥该报错")
	}
}

// ---------- 回调解析 ----------

func TestTraeParseCallbackFull(t *testing.T) {
	jwt := `{"Token":"tok-123","RefreshToken":"ref-456","TokenExpireAt":1893456000,"ClientID":"ono9krqynydwx5"}`
	info := `{"UserID":98765,"ScreenName":"阿鸭","Host":"https://api.trae.cn","AuthHost":"https://api.trae.cn"}`
	raw := "http://127.0.0.1:54321/authorize?userJwt=" + url.QueryEscape(jwt) + "&userInfo=" + url.QueryEscape(info)
	cb, err := TraeParseCallback(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cb.Token != "tok-123" || cb.Refresh != "ref-456" || cb.ClientID != "ono9krqynydwx5" {
		t.Fatalf("凭证不对：%+v", cb)
	}
	if cb.UID != "98765" || cb.Name != "阿鸭" {
		t.Fatalf("账号信息不对：%+v", cb)
	}
	if cb.Host != "https://api.trae.cn" || cb.AuthHost != "https://api.trae.cn" {
		t.Fatalf("host 不对：%+v", cb)
	}
	if cb.Expires != 1893456000 {
		t.Fatalf("过期时间不对：%d", cb.Expires)
	}
}

// 小写字段名 + 平铺回退参数（老页面形态）都要认。
func TestTraeParseCallbackLowercaseAndFallbacks(t *testing.T) {
	jwt := `{"token":"t1","refreshToken":"r1","tokenExpireAt":"1893456000","clientId":"cid"}`
	info := `{"userId":"7","screenName":"老页面"}`
	raw := "http://127.0.0.1:1/authorize?userJwt=" + url.QueryEscape(jwt) +
		"&userInfo=" + url.QueryEscape(info) + "&userId=7&clientId=cid"
	cb, err := TraeParseCallback(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cb.Token != "t1" || cb.Refresh != "r1" || cb.ClientID != "cid" {
		t.Fatalf("小写字段没认出来：%+v", cb)
	}
	if cb.UID != "7" || cb.Name != "老页面" {
		t.Fatalf("小写账号信息没认出来：%+v", cb)
	}
	if cb.Expires != 1893456000 {
		t.Fatalf("数字串过期时间没认出来：%d", cb.Expires)
	}
}

// 只有 refreshToken 平铺参数（没有 userJwt）也放行——经典换发能救。
func TestTraeParseCallbackRefreshOnly(t *testing.T) {
	cb, err := TraeParseCallback("http://127.0.0.1:1/authorize?refreshToken=r-only")
	if err != nil {
		t.Fatalf("只有 refresh 也该放行：%v", err)
	}
	if cb.Refresh != "r-only" || cb.Token != "" {
		t.Fatalf("refresh-only 解析不对：%+v", cb)
	}
}

func TestTraeParseCallbackErrors(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"空链接", ""},
		{"不是 URL", "压根不是链接"},
		{"授权页报错", "http://127.0.0.1:1/authorize?error=access_denied&error_description=" + url.QueryEscape("用户拒绝了授权")},
		{"没有凭证", "http://127.0.0.1:1/authorize?foo=bar"},
		{"userJwt 坏 JSON", "http://127.0.0.1:1/authorize?userJwt=not-json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := TraeParseCallback(c.raw); err == nil {
				t.Fatalf("该报错才对：%s", c.raw)
			}
		})
	}
}

// 回调里的 host 会原样拿去发 refresh token：非 https、非 TRAE 自家域名的一律忽略。
func TestTraeParseCallbackIgnoresUnsafeHost(t *testing.T) {
	jwt := `{"Token":"t","RefreshToken":"r"}`
	bad := "http://127.0.0.1:1/authorize?userJwt=" + url.QueryEscape(jwt) +
		"&userInfo=" + url.QueryEscape(`{"Host":"http://evil.example.com","AuthHost":"https://evil.example.com"}`)
	cb, err := TraeParseCallback(bad)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cb.Host != "" || cb.AuthHost != "" {
		t.Fatalf("不安全的 host 该被忽略：%+v", cb)
	}
	good := "http://127.0.0.1:1/authorize?userJwt=" + url.QueryEscape(jwt) +
		"&userInfo=" + url.QueryEscape(`{"Host":"https://api.trae.cn","AuthHost":"https://growsg-normal.trae.ai"}`)
	cb2, err := TraeParseCallback(good)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cb2.Host != "https://api.trae.cn" || cb2.AuthHost != "https://growsg-normal.trae.ai" {
		t.Fatalf("自家 https 域名该认：%+v", cb2)
	}
}

func TestTraeParseCallbackExpireFormats(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int64
	}{
		{"秒级数字", `{"Token":"t","RefreshToken":"r","TokenExpireAt":1893456000}`, 1893456000},
		{"数字串", `{"Token":"t","RefreshToken":"r","TokenExpireAt":"1893456000"}`, 1893456000},
		{"毫秒", `{"Token":"t","RefreshToken":"r","TokenExpireAt":1893456000000}`, 1893456000},
		{"RFC3339", `{"Token":"t","RefreshToken":"r","TokenExpireAt":"2030-01-01T00:00:00Z"}`,
			time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := "http://127.0.0.1:1/authorize?userJwt=" + url.QueryEscape(c.body)
			cb, err := TraeParseCallback(raw)
			if err != nil {
				t.Fatalf("解析失败：%v", err)
			}
			if cb.Expires != c.want {
				t.Fatalf("过期时间应为 %d，实际 %d", c.want, cb.Expires)
			}
		})
	}
}

func TestTraeJWTExpires(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1893456000,"uid":1}`))
	jwt := "eyJhbGciOiJSUzI1NiJ9." + payload + ".sig"
	if got := traeJWTExpires(jwt); got != 1893456000 {
		t.Fatalf("JWT exp 解不出来：%d", got)
	}
	if got := traeJWTExpires("not-a-jwt"); got != 0 {
		t.Fatalf("非 JWT 应返回 0，实际 %d", got)
	}
	// 回调没写 TokenExpireAt 时回退到 JWT exp。
	raw := "http://127.0.0.1:1/authorize?userJwt=" + url.QueryEscape(
		`{"Token":"`+jwt+`","RefreshToken":"r"}`)
	cb, err := TraeParseCallback(raw)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cb.Expires != 1893456000 {
		t.Fatalf("应回退到 JWT exp，实际 %d", cb.Expires)
	}
}

// ---------- ExchangeToken ----------

// traeFakeAuth 是假的授权/续期上游：按请求顺序记录，交给 respond 决定返回什么。
type traeFakeAuth struct {
	mu      sync.Mutex
	paths   []string
	headers []http.Header
	bodies  []map[string]any
	respond func(n int, path string, body map[string]any) (int, string)
}

func (f *traeFakeAuth) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.headers = append(f.headers, r.Header.Clone())
		f.bodies = append(f.bodies, body)
		n := len(f.paths) - 1
		f.mu.Unlock()
		code, resp := f.respond(n, r.URL.Path, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *traeFakeAuth) hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.paths)
}

func TestTraeExchangeClassic(t *testing.T) {
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		return 200, `{"Result":{"Token":"new-tok","RefreshToken":"new-ref","TokenExpireAt":1893456000,"ClientID":"cid-1","UserInfo":{"UserID":"42","ScreenName":"阿鸭","Host":"https://api.trae.cn"}}}`
	}}
	srv := fake.server(t)

	res, err := traeExchangeClassic(context.Background(), srv.URL, "cid-1", "old-ref", "")
	if err != nil {
		t.Fatalf("经典换发失败：%v", err)
	}
	if res.Token != "new-tok" || res.Refresh != "new-ref" || res.ClientID != "cid-1" {
		t.Fatalf("token 信息不对：%+v", res)
	}
	if res.UID != "42" || res.Name != "阿鸭" || res.Host != "https://api.trae.cn" {
		t.Fatalf("账号信息不对：%+v", res)
	}
	if !res.Expires.Equal(time.Unix(1893456000, 0)) {
		t.Fatalf("过期时间不对：%v", res.Expires)
	}
	// 请求路径与体字段（大小写都有讲法）。
	if fake.paths[0] != "/cloudide/api/v3/trae/oauth/ExchangeToken" {
		t.Fatalf("路径不对：%s", fake.paths[0])
	}
	body := fake.bodies[0]
	if body["ClientID"] != "cid-1" || body["RefreshToken"] != "old-ref" ||
		body["ClientSecret"] != "-" || body["UserID"] != "" {
		t.Fatalf("请求体字段不对：%+v", body)
	}
}

func TestTraeExchangeClassicFlatResponse(t *testing.T) {
	// 没有 Result 包裹的平铺响应也要认。
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		return 200, `{"Token":"flat-tok","RefreshToken":"flat-ref"}`
	}}
	srv := fake.server(t)
	res, err := traeExchangeClassic(context.Background(), srv.URL, "c", "r", "")
	if err != nil {
		t.Fatalf("平铺响应解析失败：%v", err)
	}
	if res.Token != "flat-tok" || res.Refresh != "flat-ref" {
		t.Fatalf("平铺响应不对：%+v", res)
	}
}

func TestTraeExchangeClassicRejections(t *testing.T) {
	cases := []struct {
		name     string
		code     int
		body     string
		rejected bool
	}{
		{"400 = refresh 被拒", 400, `{"message":"refresh token invalid"}`, true},
		{"401 = refresh 被拒", 401, `unauthorized`, true},
		{"500 = 抖动不算被拒", 500, `boom`, false},
		{"429 = 限流不算被拒", 429, `slow down`, false},
		{"200 但没 token = 被拒", 200, `{"Result":{}}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
				return c.code, c.body
			}}
			srv := fake.server(t)
			_, err := traeExchangeClassic(context.Background(), srv.URL, "c", "r", "")
			if err == nil {
				t.Fatalf("该报错")
			}
			if got := TraeAuthRejected(err); got != c.rejected {
				t.Fatalf("被拒判断应为 %v，实际 %v（%v）", c.rejected, got, err)
			}
		})
	}
}

func TestTraeExchangeClassicNeedsRefresh(t *testing.T) {
	if _, err := traeExchangeClassic(context.Background(), "http://127.0.0.1:1", "c", "", ""); err == nil {
		t.Fatalf("没有 refresh token 该报错")
	}
}

func TestTraeExchangeBound(t *testing.T) {
	pubPEM, privPEM, err := TraeNewDeviceKey()
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		return 200, `{"Result":{"Token":"bound-tok","TokenExpireAt":1893456000,"UserInfo":{"UserID":"9","ScreenName":"绑"}}}`
	}}
	srv := fake.server(t)
	site := TraeAuthSiteFor("cn")
	site.AuthHost = srv.URL
	cred := TraeAuthCred{
		Token: "cur-tok", Refresh: "ref-1", ClientID: "cid",
		DeviceID: "1234567890123456", MachineID: strings.Repeat("a", 32),
		PubPEM: pubPEM, PrivPEM: privPEM,
	}
	res, err := traeExchangeBound(context.Background(), site, cred)
	if err != nil {
		t.Fatalf("设备绑定续期失败：%v", err)
	}
	if res.Token != "bound-tok" {
		t.Fatalf("token 不对：%+v", res)
	}
	if res.Refresh != "ref-1" {
		t.Fatalf("CN 绑定不轮换 refresh，应沿用旧的，实际 %q", res.Refresh)
	}
	if res.UID != "9" || res.Name != "绑" {
		t.Fatalf("UserInfo 不对：%+v", res)
	}
	if fake.paths[0] != "/trae/api/v3/oauth/ExchangeToken" {
		t.Fatalf("绑定路径不对：%s", fake.paths[0])
	}
	// 有当前 token 就该带 Authorization 头。
	if got := fake.headers[0].Get("Authorization"); got != "Cloud-IDE-JWT cur-tok" {
		t.Fatalf("Authorization 头不对：%q", got)
	}
	body := fake.bodies[0]
	// 绑定请求的 ClientID 用的是平台自己的 client（IDE = ono9krqynydwx5），
	// 不是回调里的那个——与官方客户端一致。
	if body["ClientID"] != "ono9krqynydwx5" || body["ClientSecret"] != "" || body["IDEVersion"] != "3.3.99" {
		t.Fatalf("请求体字段不对：%+v", body)
	}
	di, _ := body["DeviceInfo"].(map[string]any)
	if di == nil {
		t.Fatalf("缺 DeviceInfo：%+v", body)
	}
	if di["DeviceID"] != "1234567890123456" || di["MachineID"] != strings.Repeat("a", 32) ||
		di["PlatformCode"] != "IDE_PC" || di["DeviceType"] != "PC" ||
		di["DevicePublicKey"] != pubPEM || di["DeviceBrand"] != site.Brand {
		t.Fatalf("DeviceInfo 不对：%+v", di)
	}
	// DeviceProof 三件套 + 签名要正好签在规范的那串原文上。
	proof, _ := body["DeviceProof"].(map[string]any)
	if proof == nil {
		t.Fatalf("缺 DeviceProof：%+v", body)
	}
	sigB64, _ := proof["Signature"].(string)
	ts, _ := proof["Timestamp"].(float64)
	nonce, _ := proof["Nonce"].(string)
	if sigB64 == "" || nonce == "" || int64(ts) < time.Now().Unix()-60 {
		t.Fatalf("DeviceProof 三件套不全或时间戳不合理：%+v", proof)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("签名不是 base64：%v", err)
	}
	text := strings.Join([]string{
		"POST", "/trae/api/v3/oauth/ExchangeToken", "ono9krqynydwx5", "ref-1",
		strconv.FormatInt(int64(ts), 10), nonce,
	}, "\n")
	digest := sha256.Sum256([]byte(text))
	if !ecdsa.VerifyASN1(parsePubForTest(t, pubPEM), digest[:], sig) {
		t.Fatalf("DeviceProof 与签名串对不上")
	}
}

// SOLO 绑定：client / 平台码 / 版本三件套全不同，签名串里的 client 也要跟着换。
func TestTraeExchangeBoundSolo(t *testing.T) {
	pubPEM, privPEM, _ := TraeNewDeviceKey()
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		return 200, `{"Result":{"Token":"solo-tok"}}`
	}}
	srv := fake.server(t)
	site := TraeAuthSiteFor("cn")
	site.AuthHost = srv.URL
	cred := TraeAuthCred{
		Token: "cur-tok", Refresh: "ref-1", ClientID: "cid", Solo: true,
		DeviceID: "1234567890123456", MachineID: strings.Repeat("a", 32),
		PubPEM: pubPEM, PrivPEM: privPEM,
	}
	if _, err := traeExchangeBound(context.Background(), site, cred); err != nil {
		t.Fatalf("SOLO 绑定失败：%v", err)
	}
	body := fake.bodies[0]
	if body["ClientID"] != "en1oxy7wnw8j9n" || body["IDEVersion"] != "0.1.64" {
		t.Fatalf("SOLO 三件套不对：%+v", body)
	}
	di, _ := body["DeviceInfo"].(map[string]any)
	if di["PlatformCode"] != "SOLO_PC" {
		t.Fatalf("SOLO 平台码不对：%+v", di)
	}
	proof, _ := body["DeviceProof"].(map[string]any)
	text := strings.Join([]string{
		"POST", "/trae/api/v3/oauth/ExchangeToken", "en1oxy7wnw8j9n", "ref-1",
		strconv.FormatInt(int64(proof["Timestamp"].(float64)), 10), proof["Nonce"].(string),
	}, "\n")
	digest := sha256.Sum256([]byte(text))
	sig, _ := base64.StdEncoding.DecodeString(proof["Signature"].(string))
	if !ecdsa.VerifyASN1(parsePubForTest(t, pubPEM), digest[:], sig) {
		t.Fatalf("SOLO 的 DeviceProof 与签名串对不上")
	}
}

// 只有 refresh：先经典换发出 token，再做设备绑定，两步都用换回来的新 refresh。
func TestTraeExchangeFlowRefreshOnly(t *testing.T) {
	pubPEM, privPEM, _ := TraeNewDeviceKey()
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		if strings.HasSuffix(path, "/cloudide/api/v3/trae/oauth/ExchangeToken") {
			return 200, `{"Result":{"Token":"tok-from-classic","RefreshToken":"ref-new"}}`
		}
		return 200, `{"Result":{"Token":"tok-bound"}}`
	}}
	srv := fake.server(t)
	site := TraeAuthSiteFor("cn")
	site.AuthHost = srv.URL
	res, err := TraeExchange(context.Background(), site, TraeAuthCred{
		Refresh: "r0", ClientID: "cid",
		DeviceID: "1234567890123456", MachineID: strings.Repeat("a", 32),
		PubPEM: pubPEM, PrivPEM: privPEM,
	})
	if err != nil {
		t.Fatalf("换 token 失败：%v", err)
	}
	if res.Token != "tok-bound" {
		t.Fatalf("最终应拿到绑定后的 token，实际 %q", res.Token)
	}
	if fake.hits() != 2 {
		t.Fatalf("应两次请求（经典+绑定），实际 %d", fake.hits())
	}
	if !strings.HasSuffix(fake.paths[0], "/cloudide/api/v3/trae/oauth/ExchangeToken") {
		t.Fatalf("第一步应是经典换发，实际 %s", fake.paths[0])
	}
	if fake.paths[1] != "/trae/api/v3/oauth/ExchangeToken" {
		t.Fatalf("第二步应是设备绑定，实际 %s", fake.paths[1])
	}
	// 绑定用的是经典换发轮换出来的新 refresh。
	if fake.bodies[1]["RefreshToken"] != "ref-new" {
		t.Fatalf("绑定该用新 refresh，实际 %v", fake.bodies[1]["RefreshToken"])
	}
	// 第一步没有 token，Authorization 头不该出现。
	if fake.headers[0].Get("Authorization") != "" {
		t.Fatalf("经典换发不该带 Authorization 头")
	}
}

// 绑定失败要回退经典换发（会轮换 refresh，但总比续不上强）。
func TestTraeExchangeBoundFailFallsBackClassic(t *testing.T) {
	pubPEM, privPEM, _ := TraeNewDeviceKey()
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		if strings.Contains(path, "/trae/api/v3/") {
			return 500, `boom`
		}
		return 200, `{"Result":{"Token":"tok-classic","RefreshToken":"ref-2"}}`
	}}
	srv := fake.server(t)
	site := TraeAuthSiteFor("cn")
	site.AuthHost = srv.URL
	res, err := TraeExchange(context.Background(), site, TraeAuthCred{
		Token: "t", Refresh: "r", ClientID: "cid",
		DeviceID: "1234567890123456", MachineID: strings.Repeat("a", 32),
		PubPEM: pubPEM, PrivPEM: privPEM,
	})
	if err != nil {
		t.Fatalf("回退经典换发失败：%v", err)
	}
	if res.Token != "tok-classic" || res.Refresh != "ref-2" {
		t.Fatalf("回退结果不对：%+v", res)
	}
	if fake.hits() != 2 {
		t.Fatalf("应绑一次（失败）+ 经典一次，实际 %d", fake.hits())
	}
}

// Global（无设备绑定）或没设备密钥：只走经典换发。
func TestTraeExchangeNoKeysClassicOnly(t *testing.T) {
	fake := &traeFakeAuth{respond: func(n int, path string, body map[string]any) (int, string) {
		return 200, `{"Result":{"Token":"tok-classic"}}`
	}}
	srv := fake.server(t)
	site := TraeAuthSiteFor("global") // DeviceExchange=false
	site.AuthHost = srv.URL
	if _, err := TraeExchange(context.Background(), site, TraeAuthCred{Refresh: "r", ClientID: "cid"}); err != nil {
		t.Fatalf("Global 经典换发失败：%v", err)
	}
	if fake.hits() != 1 || !strings.Contains(fake.paths[0], "/cloudide/api/v3/trae/oauth/ExchangeToken") {
		t.Fatalf("Global 应只走一次经典换发，实际 %v", fake.paths)
	}
}

// 只有 token 什么都没得换：原样返回，一个请求都不发。
func TestTraeExchangeTokenOnly(t *testing.T) {
	site := TraeAuthSiteFor("cn")
	site.AuthHost = "http://127.0.0.1:1" // 不通，发了就挂
	res, err := TraeExchange(context.Background(), site, TraeAuthCred{Token: "tok-only"})
	if err != nil {
		t.Fatalf("token-only 不该报错：%v", err)
	}
	if res.Token != "tok-only" {
		t.Fatalf("token 该原样返回：%+v", res)
	}
	if res.Expires.Before(time.Now()) {
		t.Fatalf("该有兜底过期时间，实际 %v", res.Expires)
	}
}

// 过期时间三级兜底：TokenExpireAt → JWT exp → 13 天倒推。
func TestTraeExchangeExpireFallback(t *testing.T) {
	site := TraeAuthSiteFor("cn")
	jwt := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1893456000}`)) + ".s"
	res, err := TraeExchange(context.Background(), site, TraeAuthCred{Token: jwt})
	if err != nil {
		t.Fatalf("不该报错：%v", err)
	}
	if !res.Expires.Equal(time.Unix(1893456000, 0)) {
		t.Fatalf("该用 JWT exp，实际 %v", res.Expires)
	}
	res2, err := TraeExchange(context.Background(), site, TraeAuthCred{Token: "opaque"})
	if err != nil {
		t.Fatalf("不该报错：%v", err)
	}
	d := time.Until(res2.Expires)
	if d < 12*24*time.Hour || d > 14*24*time.Hour {
		t.Fatalf("兜底过期时间应在 12~14 天，实际 %v", d)
	}
}

func TestTraeExchangeEmptyCred(t *testing.T) {
	if _, err := TraeExchange(context.Background(), TraeAuthSiteFor("cn"), TraeAuthCred{}); err == nil {
		t.Fatalf("空凭证该报错")
	}
}

func TestTraeParseExchangeResultVariants(t *testing.T) {
	// 平铺 + UserInfo 是 JSON 字符串。
	r, ok, err := traeParseExchangeResult([]byte(
		`{"Result":{"Token":"t2","UserInfo":"{\"UserID\":\"5\",\"ScreenName\":\"x\"}"}}`))
	if err != nil || !ok {
		t.Fatalf("解析失败：%v", err)
	}
	if r.Token != "t2" || r.UID != "5" || r.Name != "x" {
		t.Fatalf("UserInfo 字符串形态没解出来：%+v", r)
	}
	// 没 token：ok=false，由调用方按拒绝处理。
	if _, ok, _ := traeParseExchangeResult([]byte(`{"Result":{}}`)); ok {
		t.Fatalf("没 token 时 ok 应为 false")
	}
	// 坏 JSON。
	if _, _, err := traeParseExchangeResult([]byte(`not json`)); err == nil {
		t.Fatalf("坏 JSON 该报错")
	}
}

// 授权会话相关的小工具函数不该被漏掉。
func TestTraeUUIDShape(t *testing.T) {
	u := traeUUID()
	if len(u) != 36 || strings.Count(u, "-") != 4 {
		t.Fatalf("UUID 形状不对：%q", u)
	}
	if u == traeUUID() {
		t.Fatalf("两次 UUID 不该相同")
	}
	_ = fmt.Sprint(u) // 保持 import 使用
}
