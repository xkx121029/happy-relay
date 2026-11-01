package api

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// wbTestJWT 造一个只有载荷有意义的 JWT（不验签，只用来验证 sub/exp 兜底）。
func wbTestJWT(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// 官方 CLI 落的文件就是这种嵌套格式。
func TestParseWBCredentialNested(t *testing.T) {
	raw := `{
	  "account": {"enterpriseId": "", "nickname": "974****3", "uid": "a43037f0-7682-4884-b3ff-9f35d26a1247"},
	  "auth": {
	    "accessToken": "tok-abc", "refreshToken": "ref-abc",
	    "domain": "www.codebuddy.cn", "realm": "cn", "expiresAt": 1795089262
	  }
	}`
	cred, err := parseWBCredential([]byte(raw))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cred.UID != "a43037f0-7682-4884-b3ff-9f35d26a1247" {
		t.Errorf("uid 解析错误：%q", cred.UID)
	}
	if cred.AccessToken != "tok-abc" || cred.RefreshToken != "ref-abc" {
		t.Errorf("令牌解析错误：%+v", cred)
	}
	if cred.Realm != "cn" || cred.Domain != "www.codebuddy.cn" {
		t.Errorf("realm/domain 解析错误：%q / %q", cred.Realm, cred.Domain)
	}
	if cred.ExpiresAt != 1795089262 {
		t.Errorf("expiresAt 解析错误：%d", cred.ExpiresAt)
	}
	if cred.Nickname != "974****3" {
		t.Errorf("nickname 解析错误：%q", cred.Nickname)
	}
}

// 有些客户端把字段摊在顶层，也要能吃。
func TestParseWBCredentialFlat(t *testing.T) {
	raw := `{"accessToken":"tok-flat","refreshToken":"ref-flat","uid":"u-1","realm":"global","expiresAt":1795000000}`
	cred, err := parseWBCredential([]byte(raw))
	if err != nil {
		t.Fatalf("平铺格式解析失败：%v", err)
	}
	if cred.AccessToken != "tok-flat" || cred.UID != "u-1" {
		t.Errorf("平铺字段未读到：%+v", cred)
	}
	// 平铺格式没给 domain 时应按 realm 补默认域。
	if cred.Domain != "www.workbuddy.ai" {
		t.Errorf("global 应补 www.workbuddy.ai，实际 %q", cred.Domain)
	}
}

// uid / expiresAt 缺失时从 JWT 载荷兜底（官方令牌的 sub 就是 uid）。
func TestParseWBCredentialJWTFallback(t *testing.T) {
	tok := wbTestJWT(map[string]any{
		"sub": "b1234567-89ab-cdef-0123-456789abcdef",
		"exp": 1795111111,
	})
	raw, _ := json.Marshal(map[string]any{
		"auth": map[string]any{"accessToken": tok, "domain": "www.codebuddy.cn"},
	})
	cred, err := parseWBCredential(raw)
	if err != nil {
		t.Fatalf("JWT 兜底解析失败：%v", err)
	}
	if cred.UID != "b1234567-89ab-cdef-0123-456789abcdef" {
		t.Errorf("应从 JWT sub 取 uid，实际 %q", cred.UID)
	}
	if cred.ExpiresAt != 1795111111 {
		t.Errorf("应从 JWT exp 取到期时间，实际 %d", cred.ExpiresAt)
	}
	if cred.Realm != "cn" {
		t.Errorf("codebuddy.cn 应判为 cn，实际 %q", cred.Realm)
	}
}

func TestParseWBCredentialRejectsJunk(t *testing.T) {
	cases := map[string]string{
		"空文件":           "   ",
		"非 JSON":        "hello",
		"缺 accessToken": `{"account":{"uid":"u-1"}}`,
	}
	for name, raw := range cases {
		if _, err := parseWBCredential([]byte(raw)); err == nil {
			t.Errorf("%s 应报错，实际通过了", name)
		}
	}
}

func TestWBCredentialName(t *testing.T) {
	cases := map[string]string{
		"a43037f0-7682-4884-b3ff-9f35d26a1247": "wb-a43037f0",
		"shortid":                              "wb-shortid",
		"":                                     "wb-imported",
	}
	for uid, want := range cases {
		if got := wbCredentialName(uid); got != want {
			t.Errorf("wbCredentialName(%q) = %q，期望 %q", uid, got, want)
		}
	}
	if n := wbCredentialName("a43037f0-7682-4884-b3ff-9f35d26a1247"); strings.Contains(n, "-7") {
		t.Errorf("渠道名不该把 uuid 后半段带进来：%q", n)
	}
}

// 第三方账号管理工具导出的数组形态（snake_case + 毫秒时间戳 + auth_raw/profile_raw）。
func TestParseWBCredentialArraySnake(t *testing.T) {
	raw := []byte(`[{
		"id": "workbuddy_abc",
		"uid": "73ad2128-99b6-4f1d-8232-42f207d31709",
		"nickname": "15233125568",
		"access_token": "AT",
		"refresh_token": "RT",
		"expires_at": 1796057913000,
		"domain": "www.codebuddy.cn",
		"auth_raw": {"accessToken": "AT2", "refreshToken": "RT2", "domain": "www.codebuddy.cn"},
		"profile_raw": {"uid": "u2", "nickname": "n2"}
	}]`)
	cred, err := parseWBCredential(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != "AT" || cred.RefreshToken != "RT" {
		t.Fatalf("tokens wrong: %+v", cred)
	}
	if cred.ExpiresAt != 1796057913 {
		t.Fatalf("expires_at should be ms→s, got %d", cred.ExpiresAt)
	}
	if cred.Realm != "cn" {
		t.Fatalf("realm should resolve from domain to cn, got %q", cred.Realm)
	}
	if cred.UID == "" || cred.Nickname != "15233125568" {
		t.Fatalf("uid/nickname wrong: %+v", cred)
	}
}
