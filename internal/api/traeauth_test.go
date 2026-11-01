package api

// traeauth_test.go — TRAE 官方授权与自动续期 api 层的测试（注入假换 token，不打真上游）。
//
// 覆盖：授权两步的全流程（含凭证合并与建号 meta）、会话生命周期
// （过期/重试保留/被拒销毁）、续期的落库与标记、临期判断与错峰。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// traeInjectExchange 替换 traeExchangeCred，返回恢复函数。
func traeInjectExchange(t *testing.T, fn func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error)) {
	t.Helper()
	orig := traeExchangeCred
	traeExchangeCred = fn
	t.Cleanup(func() { traeExchangeCred = orig })
}

// traeCallbackURL 拼一个授权页回调链接（测试用）。
func traeCallbackURL(jwt, info string) string {
	return "http://127.0.0.1:54321/authorize?userJwt=" + url.QueryEscape(jwt) +
		"&userInfo=" + url.QueryEscape(info)
}

// traeDoJSON 发一个 JSON 请求并解响应。
func traeDoJSON(t *testing.T, s *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("响应不是 JSON：%s", w.Body.String())
		}
	}
	return w.Code, out
}

// 授权全流程：start → finish → 建号，meta 一件不少。
func TestTraeAuthorizeStartFinish(t *testing.T) {
	s := newTestServer(t)
	var gotSite relay.TraeAuthSite
	var gotCred relay.TraeAuthCred
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		gotSite, gotCred = site, cred
		return &relay.TraeTokenResult{
			Token: "new-tok", Refresh: "new-ref",
			Expires: time.Now().Add(14 * 24 * time.Hour),
			UID:     "424242", Name: "阿鸭",
		}, nil
	})

	// 第一步：拿授权链接。
	code, start := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/start",
		`{"realm":"cn","req_source":1,"remark":"测试号"}`)
	if code != http.StatusOK || start["ok"] != true {
		t.Fatalf("start 应成功：%d %v", code, start)
	}
	state, _ := start["state"].(string)
	authURL, _ := start["url"].(string)
	if state == "" || !strings.HasPrefix(authURL, "https://www.trae.cn/authorization?") {
		t.Fatalf("授权链接不对：%v", start)
	}

	// 第二步：粘回回调链接。
	cbURL := traeCallbackURL(
		`{"Token":"cb-tok","RefreshToken":"cb-ref","TokenExpireAt":1893456000,"ClientID":"ono9krqynydwx5"}`,
		`{"UserID":"424242","ScreenName":"阿鸭","Host":"https://api.trae.cn"}`)
	code, fin := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		fmt.Sprintf(`{"state":%q,"callback_url":%q,"remark":"测试号"}`, state, cbURL))
	if code != http.StatusOK || fin["ok"] != true {
		t.Fatalf("finish 应成功：%d %v", code, fin)
	}
	if fin["renew"] != true {
		t.Fatalf("拿到 refresh 就该标记可续期：%v", fin)
	}
	name, _ := fin["name"].(string)
	if !strings.Contains(name, "阿鸭") {
		t.Fatalf("账号名该带昵称，实际 %q", name)
	}

	// 换 token 用的凭证：回调的 token/refresh + pending 里的设备与密钥。
	if gotSite.Realm != relay.TraeRealmCN {
		t.Fatalf("realm 不对：%v", gotSite)
	}
	if gotCred.Token != "cb-tok" || gotCred.Refresh != "cb-ref" {
		t.Fatalf("凭证该来自回调：%+v", gotCred)
	}
	if gotCred.DeviceID == "" || gotCred.MachineID == "" ||
		!strings.HasPrefix(gotCred.PrivPEM, "-----BEGIN PRIVATE KEY-----") ||
		!strings.HasPrefix(gotCred.PubPEM, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("设备与密钥该由 pending 提供：%+v", gotCred)
	}

	// 账号落库：meta 齐全（token 用换发后的，设备信息留底）。
	p := providerByName(t, s, name)
	if p.Kind != store.KindTrae {
		t.Fatalf("kind 应为 trae，实际 %q", p.Kind)
	}
	if p.Meta[MetaTraeToken] != "new-tok" || p.Meta[MetaTraeRefresh] != "new-ref" {
		t.Fatalf("token/refresh 落库不对：%v", p.Meta)
	}
	if p.Meta[MetaTraeDeviceID] != gotCred.DeviceID || p.Meta[MetaTraeMachineID] != gotCred.MachineID {
		t.Fatalf("设备信息落库不对：%v", p.Meta)
	}
	if p.Meta[MetaTraePrivKey] == "" || p.Meta[MetaTraePubKey] == "" {
		t.Fatalf("设备密钥该落库（续期要签名用）")
	}
	if p.Meta[MetaTraeUID] != "424242" || p.Meta[MetaTraeAccountName] != "阿鸭" {
		t.Fatalf("账号信息落库不对：%v", p.Meta)
	}
	if p.Meta[MetaTraeRealm] != "cn" || p.Meta[MetaTraeExpireAt] == "" {
		t.Fatalf("realm/过期时间落库不对：%v", p.Meta)
	}
	if p.Meta[MetaTraeReqSource] != "1" {
		t.Fatalf("req_source 落库不对：%v", p.Meta)
	}
	// 授权会话用完即毁。
	if _, ok := traePendingPeek(state); ok {
		t.Fatalf("成功后授权会话应销毁")
	}
}

// finish 用不存在的 state：明确告诉用户会话过期了。
func TestTraeAuthorizeFinishUnknownState(t *testing.T) {
	s := newTestServer(t)
	code, resp := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		`{"state":"nope","callback_url":"http://127.0.0.1:1/authorize?refreshToken=r"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("应 400，实际 %d", code)
	}
	if msg, _ := resp["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "过期") {
		t.Fatalf("错误信息该说明会话过期：%v", resp)
	}
}

// 授权页报了错（用户拒绝）：错误信息要带出来。
func TestTraeAuthorizeFinishCallbackError(t *testing.T) {
	s := newTestServer(t)
	_, start := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/start", `{"realm":"cn"}`)
	state, _ := start["state"].(string)
	cb := "http://127.0.0.1:1/authorize?error=access_denied&error_description=" + url.QueryEscape("用户拒绝")
	code, _ := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		fmt.Sprintf(`{"state":%q,"callback_url":%q}`, state, cb))
	if code != http.StatusBadRequest {
		t.Fatalf("应 400，实际 %d", code)
	}
}

// 换 token 抖动失败：保留会话，用户重试本步即可，不用重登一遍。
func TestTraeAuthorizeFinishRetryKeepsSession(t *testing.T) {
	s := newTestServer(t)
	_, start := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/start", `{"realm":"cn"}`)
	state, _ := start["state"].(string)
	cbURL := traeCallbackURL(`{"Token":"cb-tok","RefreshToken":"cb-ref"}`, `{"UserID":"1","ScreenName":"重试"}`)

	var fail sync.Map
	fail.Store("on", true)
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		if on, _ := fail.Load("on"); on.(bool) {
			return nil, fmt.Errorf("TRAE 经典换发失败：HTTP 500：boom")
		}
		return &relay.TraeTokenResult{Token: "new-tok", Refresh: "cb-ref", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})

	// 第一次：失败但 ok=false，会话还在。
	code, resp := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		fmt.Sprintf(`{"state":%q,"callback_url":%q}`, state, cbURL))
	if code != http.StatusOK || resp["ok"] != false {
		t.Fatalf("抖动失败应返回 ok=false：%d %v", code, resp)
	}
	if _, ok := traePendingPeek(state); !ok {
		t.Fatalf("抖动失败该保留会话供重试")
	}
	// 第二次：成功，账号建成。
	fail.Store("on", false)
	code, resp = traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		fmt.Sprintf(`{"state":%q,"callback_url":%q}`, state, cbURL))
	if code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("重试应成功：%d %v", code, resp)
	}
	if _, ok := traePendingPeek(state); ok {
		t.Fatalf("成功后会话应销毁")
	}
}

// refresh 被拒：会话直接销毁（重试没意义），提示重新授权。
func TestTraeAuthorizeFinishRejectedDropsSession(t *testing.T) {
	s := newTestServer(t)
	_, start := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/start", `{"realm":"cn"}`)
	state, _ := start["state"].(string)
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		return nil, fmt.Errorf("trae auth rejected: 经典换发被拒（HTTP 400）：refresh token invalid")
	})
	cbURL := traeCallbackURL(`{"Token":"t","RefreshToken":"r"}`, `{"UserID":"1"}`)
	code, resp := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/finish",
		fmt.Sprintf(`{"state":%q,"callback_url":%q}`, state, cbURL))
	if code != http.StatusOK || resp["ok"] != false || resp["auth_rejected"] != true {
		t.Fatalf("被拒应返回 ok=false + auth_rejected：%d %v", code, resp)
	}
	if _, ok := traePendingPeek(state); ok {
		t.Fatalf("被拒该销毁会话")
	}
}

// 国际版的签到端点没适配，授权一开始就劝退，别建天天失败的号。
func TestTraeAuthorizeStartRejectsGlobal(t *testing.T) {
	s := newTestServer(t)
	code, _ := traeDoJSON(t, s, http.MethodPost, "/api/trae/authorize/start", `{"realm":"global"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("国际版应被拒，实际 %d", code)
	}
}

// 续期成功：新 token 落库、失效标记清掉、累计 +1、refresh 沿用旧的。
func TestTraeRenewProviderSuccess(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-renew", map[string]string{
		MetaTraeToken:       "old-tok",
		MetaTraeRefresh:     "ref-1",
		MetaTraeDeviceID:    "1234567890123456",
		MetaTraeMachineID:   strings.Repeat("m", 32),
		MetaTraePubKey:      "PUB",
		MetaTraePrivKey:     "PRIV",
		MetaTraeClientID:    "cid",
		MetaTraeRealm:       "cn",
		MetaTraeReqSource:   "1",
		MetaTraeExpireAt:    time.Now().Add(5 * time.Minute).Format(time.RFC3339),
		MetaTraeTokenDeadAt: time.Now().Format(time.RFC3339), // 之前被判失效
	})
	var gotCred relay.TraeAuthCred
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		gotCred = cred
		return &relay.TraeTokenResult{Token: "new-tok", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})

	exp, err := s.traeRenewProvider(p)
	if err != nil {
		t.Fatalf("续期失败：%v", err)
	}
	if exp.Before(time.Now().Add(13 * 24 * time.Hour)) {
		t.Fatalf("新过期时间不对：%v", exp)
	}
	// 凭证透传：设备密钥要带到（DeviceProof 靠它签）。
	if gotCred.Token != "old-tok" || gotCred.Refresh != "ref-1" ||
		gotCred.PrivPEM != "PRIV" || gotCred.PubPEM != "PUB" ||
		gotCred.DeviceID != "1234567890123456" || gotCred.MachineID != strings.Repeat("m", 32) {
		t.Fatalf("续期凭证透传不对：%+v", gotCred)
	}
	if gotCred.Solo {
		t.Fatalf("req_source=1 不该按 SOLO 绑定")
	}
	got := providerByName(t, s, "trae-renew")
	if got.Meta[MetaTraeToken] != "new-tok" {
		t.Fatalf("新 token 该落库：%v", got.Meta)
	}
	if got.Meta[MetaTraeRefresh] != "ref-1" {
		t.Fatalf("上游没轮换 refresh 时该沿用旧的，实际 %q", got.Meta[MetaTraeRefresh])
	}
	if got.Meta[MetaTraeTokenDeadAt] != "" {
		t.Fatalf("续期成功该清掉失效标记")
	}
	if got.Meta[MetaTraeRenewOK] != "1" {
		t.Fatalf("累计续期应为 1，实际 %q", got.Meta[MetaTraeRenewOK])
	}
}

// refresh 被拒：标记授权失效（当天暂停），错误要能判出来。
func TestTraeRenewProviderRejectedMarksDead(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-renew-dead", map[string]string{
		MetaTraeRefresh: "ref-1", MetaTraeExpireAt: time.Now().Add(time.Minute).Format(time.RFC3339),
	})
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		return nil, fmt.Errorf("trae auth rejected: 设备绑定续期被拒（HTTP 401）")
	})
	if _, err := s.traeRenewProvider(p); !relay.TraeAuthRejected(err) {
		t.Fatalf("错误该判为被拒：%v", err)
	}
	got := providerByName(t, s, "trae-renew-dead")
	if got.Meta[MetaTraeTokenDeadAt] == "" {
		t.Fatalf("被拒该标记授权失效")
	}
}

// 手动号没有 refresh：直接报错，一个请求都不该发。
func TestTraeRenewProviderManualAccount(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-renew-manual", map[string]string{MetaTraeRefresh: ""})
	called := false
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		called = true
		return &relay.TraeTokenResult{Token: "x"}, nil
	})
	if _, err := s.traeRenewProvider(p); err == nil {
		t.Fatalf("没 refresh 该报错")
	}
	if called {
		t.Fatalf("不该打上游")
	}
}

// 临期判断：没过期不续、临期才续、手动号不续、不知道过期时间不续。
func TestTraeRenewIfNeeded(t *testing.T) {
	s := newTestServer(t)
	notExpiring := newTraeProvider(t, s, "trae-need-a", map[string]string{
		MetaTraeRefresh: "r", MetaTraeExpireAt: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	expiring := newTraeProvider(t, s, "trae-need-b", map[string]string{
		MetaTraeRefresh: "r", MetaTraeExpireAt: time.Now().Add(time.Minute).Format(time.RFC3339),
	})
	manual := newTraeProvider(t, s, "trae-need-c", map[string]string{
		MetaTraeExpireAt: time.Now().Add(time.Minute).Format(time.RFC3339), // 没 refresh
	})
	unknown := newTraeProvider(t, s, "trae-need-d", map[string]string{MetaTraeRefresh: "r"})

	calls := 0
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		calls++
		return &relay.TraeTokenResult{Token: "nt", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})

	if s.traeRenewIfNeeded(notExpiring) || calls != 0 {
		t.Fatalf("没过期不该续")
	}
	if s.traeRenewIfNeeded(manual) || calls != 0 {
		t.Fatalf("手动号不该续")
	}
	if s.traeRenewIfNeeded(unknown) || calls != 0 {
		t.Fatalf("不知道过期时间不该续（乱续=白踢 IDE）")
	}
	if !s.traeRenewIfNeeded(expiring) || calls != 1 {
		t.Fatalf("临期该续，实际 calls=%d", calls)
	}
}

// 巡检开头的续期轮：只有临期的授权号该被续，且账号间错峰。
func TestTraeRenewAllOnlyExpiring(t *testing.T) {
	s := newTestServer(t)
	newTraeProvider(t, s, "trae-ra-expiring", map[string]string{
		MetaTraeRefresh: "r-expiring", MetaTraeExpireAt: time.Now().Add(5 * time.Minute).Format(time.RFC3339),
	})
	newTraeProvider(t, s, "trae-ra-expiring2", map[string]string{
		MetaTraeRefresh: "r-expiring2", MetaTraeExpireAt: time.Now().Add(8 * time.Minute).Format(time.RFC3339),
	})
	newTraeProvider(t, s, "trae-ra-fresh", map[string]string{
		MetaTraeRefresh: "r-fresh", MetaTraeExpireAt: time.Now().Add(10 * 24 * time.Hour).Format(time.RFC3339),
	})
	newTraeProvider(t, s, "trae-ra-manual", map[string]string{
		MetaTraeExpireAt: time.Now().Add(time.Minute).Format(time.RFC3339), // 没 refresh
	})

	var mu sync.Mutex
	var refreshed []string
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		mu.Lock()
		refreshed = append(refreshed, cred.Refresh)
		mu.Unlock()
		return &relay.TraeTokenResult{Token: "nt", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})
	// 错峰睡眠打成 no-op（否则测试要真睡）。
	origSleep := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool { return true }
	defer func() { wbStaggerSleep = origSleep }()

	s.traeRenewAll()

	mu.Lock()
	defer mu.Unlock()
	if len(refreshed) != 2 {
		t.Fatalf("只有两个临期号该续，实际 %v", refreshed)
	}
	if providerByName(t, s, "trae-ra-fresh").Meta[MetaTraeToken] != "tok-abc" {
		t.Fatalf("非临期号的 token 不该被动")
	}
	if providerByName(t, s, "trae-ra-manual").Meta[MetaTraeRenewOK] != "" {
		t.Fatalf("手动号不该被续")
	}
	if providerByName(t, s, "trae-ra-expiring").Meta[MetaTraeRenewOK] != "1" {
		t.Fatalf("临期号该续上")
	}
}

// 签到前先续期：注入的假签到拿到的是续过的新 token。
func TestTraeCheckinProviderRenewsBeforeCheckin(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-renew-first", map[string]string{
		MetaTraeRefresh:   "ref-1",
		MetaTraeExpireAt:  time.Now().Add(3 * time.Minute).Format(time.RFC3339),
		MetaTraeDeviceID:  "1234567890123456",
		MetaTraeMachineID: strings.Repeat("m", 32),
		MetaTraePrivKey:   "PRIV",
		MetaTraePubKey:    "PUB",
	})
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		return &relay.TraeTokenResult{Token: "renewed-tok", Refresh: "ref-1", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})
	var seen string
	s.traeCheckin = func(pp store.Provider) (string, error) {
		seen = pp.Meta[MetaTraeToken]
		return "ok", nil
	}
	if _, err := s.traeCheckinProvider(p); err != nil {
		t.Fatalf("签到不该失败：%v", err)
	}
	if seen != "renewed-tok" {
		t.Fatalf("签到该用续期后的新 token，实际 %q", seen)
	}
}

// 手动续期接口：授权号续得上，手动号明确拒绝并指路官方授权。
func TestHandleTraeRenew(t *testing.T) {
	s := newTestServer(t)
	auth := newTraeProvider(t, s, "trae-renew-btn", map[string]string{
		MetaTraeRefresh: "r", MetaTraeExpireAt: time.Now().Add(time.Minute).Format(time.RFC3339),
	})
	manual := newTraeProvider(t, s, "trae-renew-btn-manual", nil)
	traeInjectExchange(t, func(ctx context.Context, site relay.TraeAuthSite, cred relay.TraeAuthCred) (*relay.TraeTokenResult, error) {
		return &relay.TraeTokenResult{Token: "nt", Expires: time.Now().Add(14 * 24 * time.Hour)}, nil
	})

	code, resp := traeDoJSON(t, s, http.MethodPost,
		"/api/providers/"+strconv.FormatInt(auth.ID, 10)+"/trae-renew", "")
	if code != http.StatusOK || resp["ok"] != true || resp["expires"] == "" {
		t.Fatalf("授权号续期应成功：%d %v", code, resp)
	}
	code, resp = traeDoJSON(t, s, http.MethodPost,
		"/api/providers/"+strconv.FormatInt(manual.ID, 10)+"/trae-renew", "")
	if code != http.StatusOK || resp["ok"] != false {
		t.Fatalf("手动号该被拒：%d %v", code, resp)
	}
	if reason, _ := resp["reason"].(string); !strings.Contains(reason, "官方授权") {
		t.Fatalf("拒绝原因该指路官方授权：%v", resp)
	}
}

// 授权账号的列表行要带上授权信息（前端靠它显示「自动续期」徽标）。
func TestTraeAccountsStageHasAuthFields(t *testing.T) {
	s := newTestServer(t)
	newTraeProvider(t, s, "trae-stage-auth", map[string]string{
		MetaTraeRefresh: "r", MetaTraeExpireAt: time.Now().Add(48 * time.Hour).Format(time.RFC3339),
		MetaTraeRealm: "cn", MetaTraeAccountName: "阿鸭", MetaTraeUID: "42", MetaTraeRenewOK: "3",
	})
	newTraeProvider(t, s, "trae-stage-manual", nil)
	code, resp := traeDoJSON(t, s, http.MethodGet, "/api/trae/accounts", "")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	accounts, _ := resp["accounts"].([]any)
	if len(accounts) != 2 {
		t.Fatalf("应 2 个账号，实际 %d", len(accounts))
	}
	for _, raw := range accounts {
		a := raw.(map[string]any)
		name, _ := a["name"].(string)
		if name == "trae-stage-auth" {
			if a["has_refresh"] != true || a["realm"] != "cn" ||
				a["account_name"] != "阿鸭" || a["renew_ok"] != float64(3) ||
				a["expires_at"] == "" {
				t.Fatalf("授权账号的字段不全：%v", a)
			}
		}
		if name == "trae-stage-manual" {
			if a["has_refresh"] != false {
				t.Fatalf("手动号不该有 refresh：%v", a)
			}
		}
	}
}

// 授权失效时的跳过提示与手动号不同：一个说重新授权，一个说换 token。
func TestTraeSkipReasonAuthVsManual(t *testing.T) {
	s := newTestServer(t)
	dead := time.Now().Add(-time.Hour).Format(time.RFC3339)
	authAcc := newTraeProvider(t, s, "trae-dead-auth", map[string]string{
		MetaTraeRefresh: "r", MetaTraeTokenDeadAt: dead,
	})
	manualAcc := newTraeProvider(t, s, "trae-dead-manual", map[string]string{
		MetaTraeTokenDeadAt: dead,
	})
	if why := traeSkipReason(authAcc); !strings.Contains(why, "重新") {
		t.Fatalf("授权号的提示该说重新授权，实际 %q", why)
	}
	if why := traeSkipReason(manualAcc); !strings.Contains(why, "token") {
		t.Fatalf("手动号的提示该说更新 token，实际 %q", why)
	}
}

// 权益快照：总积分 + 积分包 JSON 落 meta，面板的充值决策靠它。
func TestTraeRefreshEntitlementsStoresSnapshot(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-ent", nil)
	expire := time.Now().Add(20 * 24 * time.Hour)
	orig := traeEntitlementsFn
	traeEntitlementsFn = func(ctx context.Context, acc relay.TraeAccount) (relay.TraeEntitlement, error) {
		return relay.TraeEntitlement{
			Packs: []relay.TraeCreditPack{
				{Name: "会员 Pro 月度积分", Credits: 3800, Total: 4000, ExpireAt: &expire},
				{Name: "增购积分包", Credits: 1500},
			},
			Total: 5300,
		}, nil
	}
	defer func() { traeEntitlementsFn = orig }()

	s.traeRefreshEntitlements(p)

	got := providerByName(t, s, "trae-ent")
	if got.Meta[MetaTraeCredits] != "5300" {
		t.Fatalf("总积分该落 5300，实际 %q", got.Meta[MetaTraeCredits])
	}
	if got.Meta[MetaTraeCreditsAt] == "" {
		t.Fatalf("该落快照时间")
	}
	var packs []relay.TraeCreditPack
	if err := json.Unmarshal([]byte(got.Meta[MetaTraeEntPacks]), &packs); err != nil {
		t.Fatalf("积分包快照不是合法 JSON：%v", err)
	}
	if len(packs) != 2 || packs[0].Name != "会员 Pro 月度积分" || packs[0].Credits != 3800 {
		t.Fatalf("积分包快照内容不对：%+v", packs)
	}
}

// 查询失败：不落任何东西（旧快照保留），不报错蔓延。
func TestTraeRefreshEntitlementsFailureKeepsOldSnapshot(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-ent-fail", map[string]string{
		MetaTraeCredits: "777", MetaTraeCreditsAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
	})
	orig := traeEntitlementsFn
	traeEntitlementsFn = func(ctx context.Context, acc relay.TraeAccount) (relay.TraeEntitlement, error) {
		return relay.TraeEntitlement{}, fmt.Errorf("TRAE 查询积分失败：HTTP 500")
	}
	defer func() { traeEntitlementsFn = orig }()

	s.traeRefreshEntitlements(p)
	got := providerByName(t, s, "trae-ent-fail")
	if got.Meta[MetaTraeCredits] != "777" {
		t.Fatalf("失败不该动旧快照，实际 %q", got.Meta[MetaTraeCredits])
	}
}

// 列表行：积分包明细 + 低积分预警（有快照且 0<积分<1000 才报）。
func TestTraeAccountsStagePacksAndLowCredits(t *testing.T) {
	s := newTestServer(t)
	expire := time.Now().Add(15 * 24 * time.Hour)
	packsJSON, _ := json.Marshal([]relay.TraeCreditPack{
		{Name: "会员 Lite 月度积分", Credits: 800, Total: 2000, ExpireAt: &expire},
	})
	now := time.Now().Format(time.RFC3339)
	newTraeProvider(t, s, "trae-low", map[string]string{
		MetaTraeCredits: "800", MetaTraeCreditsAt: now, MetaTraeEntPacks: string(packsJSON),
	})
	newTraeProvider(t, s, "trae-plenty", map[string]string{
		MetaTraeCredits: "5000", MetaTraeCreditsAt: now,
	})
	// 没快照的低积分不报（怕是解析失败造成的 0/低值误报）。
	newTraeProvider(t, s, "trae-nosnap", map[string]string{MetaTraeCredits: "500"})
	// 快照损坏的积分包按没有包处理，不影响别的字段。
	newTraeProvider(t, s, "trae-badjson", map[string]string{
		MetaTraeCredits: "3000", MetaTraeCreditsAt: now, MetaTraeEntPacks: "{不是JSON",
	})

	code, resp := traeDoJSON(t, s, http.MethodGet, "/api/trae/accounts", "")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	accounts, _ := resp["accounts"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range accounts {
		a := raw.(map[string]any)
		byName[a["name"].(string)] = a
	}
	if byName["trae-low"]["low_credits"] != true {
		t.Fatalf("800 积分该触发预警：%v", byName["trae-low"])
	}
	packs, _ := byName["trae-low"]["credit_packs"].([]any)
	if len(packs) != 1 {
		t.Fatalf("该有 1 个积分包行，实际 %v", byName["trae-low"]["credit_packs"])
	}
	pk := packs[0].(map[string]any)
	if pk["name"] != "会员 Lite 月度积分" || pk["credits"] != float64(800) || pk["total"] != float64(2000) {
		t.Fatalf("积分包行内容不对：%v", pk)
	}
	if want := expire.Format("2006-01-02"); pk["expire"] != want {
		t.Fatalf("到期日期应为 %s，实际 %v", want, pk["expire"])
	}
	if byName["trae-plenty"]["low_credits"] != false {
		t.Fatalf("5000 积分不该预警：%v", byName["trae-plenty"])
	}
	if byName["trae-nosnap"]["low_credits"] != false {
		t.Fatalf("没快照不该预警：%v", byName["trae-nosnap"])
	}
	if byName["trae-badjson"]["low_credits"] != false {
		t.Fatalf("3000 积分不该预警：%v", byName["trae-badjson"])
	}
	if packs, _ := byName["trae-badjson"]["credit_packs"].([]any); len(packs) != 0 {
		t.Fatalf("坏 JSON 的积分包该按没有处理，实际 %v", packs)
	}
}
