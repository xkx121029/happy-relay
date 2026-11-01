package api

// trae_test.go — TRAE 签到 api 层的测试（注入假签到，不打真上游）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// newTraeProvider 造一个 TRAE 签到账号。只在调用方没传 token 键时补默认值——
// 显式传空串要保留（「没配 token」本身就是要测的场景）。
func newTraeProvider(t *testing.T, s *Server, name string, meta map[string]string) store.Provider {
	t.Helper()
	if meta == nil {
		meta = map[string]string{}
	}
	if _, ok := meta[MetaTraeToken]; !ok {
		meta[MetaTraeToken] = "tok-abc"
	}
	p, err := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindTrae,
		BaseURLs: []string{relay.TraeBaseURL}, NoVersionPath: true,
		Enabled: true, Meta: meta,
	})
	if err != nil {
		t.Fatalf("建 TRAE 账号失败：%v", err)
	}
	return p
}

// traeSkipReason 的跳过/不跳过场景。
func TestTraeSkipReason(t *testing.T) {
	today := relay.WBToday()
	cases := []struct {
		name string
		meta map[string]string
		want bool // true = 应跳过
	}{
		{"正常账号", map[string]string{MetaTraeToken: "t"}, false},
		{"没配 token", map[string]string{MetaTraeToken: ""}, true},
		{"今日已签", map[string]string{MetaTraeToken: "t", "last_checkin": today}, true},
		{"token 今天过期", map[string]string{
			MetaTraeToken: "t", MetaTraeTokenDeadAt: time.Now().Add(-2 * time.Hour).Format(time.RFC3339),
		}, true},
		{"token 昨天过期", map[string]string{
			MetaTraeToken: "t", MetaTraeTokenDeadAt: time.Now().Add(-30 * time.Hour).Format(time.RFC3339),
		}, false},
		{"没有签到活动", map[string]string{MetaTraeToken: "t", MetaTraeCheckinOff: "1"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTestServer(t)
			p := newTraeProvider(t, s, "trae-x", c.meta)
			if got := traeSkipReason(p) != ""; got != c.want {
				t.Fatalf("跳过判断应为 %v，实际 %v（%q）", c.want, got, traeSkipReason(p))
			}
		})
	}
}

// 到期的账号该签；已签/停用/token 过期的不该签。
func TestTraeCheckinAllRespectsSkip(t *testing.T) {
	s := newTestServer(t)
	today := relay.WBToday()
	newTraeProvider(t, s, "trae-due", nil)
	newTraeProvider(t, s, "trae-done", map[string]string{"last_checkin": today})
	newTraeProvider(t, s, "trae-dead", map[string]string{
		MetaTraeTokenDeadAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
	})

	checked := map[string]int{}
	s.traeCheckin = func(p store.Provider) (string, error) {
		checked[p.Name]++
		return "ok", nil
	}
	s.traeCheckinAll()

	if checked["trae-due"] != 1 {
		t.Fatalf("到期账号应签 1 次，实际 %d", checked["trae-due"])
	}
	if checked["trae-done"] != 0 || checked["trae-dead"] != 0 {
		t.Fatalf("已签/token 过期的账号不该签：%v", checked)
	}
	// 签完要落 last_checkin 与累计。
	got := providerByName(t, s, "trae-due")
	if got.Meta["last_checkin"] != today {
		t.Fatalf("应落今天的签到日期，实际 %q", got.Meta["last_checkin"])
	}
	if got.Meta[MetaTraeCheckinOK] != "1" {
		t.Fatalf("累计签到应为 1，实际 %q", got.Meta[MetaTraeCheckinOK])
	}
}

// 多账号之间必须错峰：N 个号同一分钟齐签是机器特征。
func TestTraeCheckinAllStaggers(t *testing.T) {
	s := newTestServer(t)
	for _, n := range []string{"trae-stg-a", "trae-stg-b", "trae-stg-c"} {
		newTraeProvider(t, s, n, nil)
	}
	var gaps []time.Duration
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool {
		gaps = append(gaps, d)
		return true
	}
	defer func() { wbStaggerSleep = orig }()

	s.traeCheckin = func(p store.Provider) (string, error) { return "ok", nil }
	s.traeCheckinAll()

	if len(gaps) != 2 {
		t.Fatalf("3 个账号之间应错峰 2 次，实际 %d", len(gaps))
	}
	for _, d := range gaps {
		if d < 15*time.Second || d > 75*time.Second {
			t.Fatalf("错峰间隔应在 15~75 秒，实际 %v", d)
		}
	}
}

// 没有签到活动的账号：标记永久跳过，之后不再打扰。
func TestTraeCheckinMarksNotEnabled(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-noact", nil)
	s.traeCheckin = func(pp store.Provider) (string, error) {
		return "", errors.New("trae_not_enabled：该账号没有签到活动")
	}
	if _, err := s.traeCheckinProvider(p); err == nil {
		t.Fatalf("应返回错误")
	}
	got := providerByName(t, s, "trae-noact")
	if got.Meta[MetaTraeCheckinOff] != "1" {
		t.Fatalf("应标记永久跳过，实际 %q", got.Meta[MetaTraeCheckinOff])
	}
	called := false
	s.traeCheckin = func(pp store.Provider) (string, error) { called = true; return "ok", nil }
	s.traeCheckinAll()
	if called {
		t.Fatalf("已标记没有签到活动的账号不该再签")
	}
}

// token 过期（1001）：标记 + 当天暂停尝试。
func TestTraeCheckinMarksTokenDead(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-expired", nil)
	s.traeCheckin = func(pp store.Provider) (string, error) {
		return "", relay.TraeCodeError(relay.TraeCodeAuthExpired, "token expired")
	}
	if _, err := s.traeCheckinProvider(p); err == nil {
		t.Fatalf("应返回错误")
	}
	got := providerByName(t, s, "trae-expired")
	if got.Meta[MetaTraeTokenDeadAt] == "" {
		t.Fatalf("应标记 token 过期时间")
	}
	called := false
	s.traeCheckin = func(pp store.Provider) (string, error) { called = true; return "ok", nil }
	s.traeCheckinAll()
	if called {
		t.Fatalf("token 今天过期的账号当天不该再试")
	}
}

// 手动签到接口：清掉过期/跳过标记给一次翻身机会。
func TestTraeCheckinHandlerClearsMarks(t *testing.T) {
	s := newTestServer(t)
	p := newTraeProvider(t, s, "trae-manual", map[string]string{
		MetaTraeCheckinOff:  "1",
		MetaTraeTokenDeadAt: time.Now().Format(time.RFC3339),
	})
	s.traeCheckin = func(pp store.Provider) (string, error) { return "ok", nil }

	// 走完整 Handler()：pathID 依赖 mux 的 PathValue，裸 httptest 请求不填。
	req := httptest.NewRequest(http.MethodPost, "/api/providers/"+strconv.FormatInt(p.ID, 10)+"/trae-checkin", nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var resp struct {
		OK     bool   `json:"ok"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	if !resp.OK {
		t.Fatalf("应签到成功：%s", w.Body.String())
	}
	got := providerByName(t, s, "trae-manual")
	if got.Meta[MetaTraeCheckinOff] == "1" || got.Meta[MetaTraeTokenDeadAt] != "" {
		t.Fatalf("手动签到应清掉跳过/过期标记")
	}
	if got.Meta["last_checkin"] != relay.WBToday() {
		t.Fatalf("手动签到应落日期")
	}
}

// 列表接口：token 必须打码，敏感不裸奔。
func TestTraeAccountsHandlerMasksToken(t *testing.T) {
	s := newTestServer(t)
	newTraeProvider(t, s, "trae-list", map[string]string{
		MetaTraeToken:    "eyJhbGciOiJSUzI1NiJ9.secret.signature",
		MetaTraeDeviceID: "device-abcdef-123456",
	})
	req := httptest.NewRequest(http.MethodGet, "/api/trae/accounts", nil)
	w := httptest.NewRecorder()
	s.handleTraeAccounts(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "eyJhbGciOiJSUzI1NiJ9.secret.signature") {
		t.Fatalf("token 明文不该出现在响应里：%s", body)
	}
	if !strings.Contains(body, "trae-list") {
		t.Fatalf("账号名该出现：%s", body)
	}
}

// 非 TRAE 渠道不出现在 TRAE 账号列表里。
func TestTraeAccountsIgnoresOtherKinds(t *testing.T) {
	s := newTestServer(t)
	newHBProvider(t, s, "wb-not-trae", nil)
	newTraeProvider(t, s, "trae-only", nil)
	req := httptest.NewRequest(http.MethodGet, "/api/trae/accounts", nil)
	w := httptest.NewRecorder()
	s.handleTraeAccounts(w, req)
	if strings.Contains(w.Body.String(), "wb-not-trae") {
		t.Fatalf("workbuddy 账号不该混进 TRAE 列表")
	}
	if !strings.Contains(w.Body.String(), "trae-only") {
		t.Fatalf("TRAE 账号该在列表里")
	}
}

// 添加接口：token 必填，落库后 kind 正确。
func TestTraeAccountAdd(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/trae/accounts",
		strings.NewReader(`{"token":"tok-xyz","device_id":"dev-1","req_source":2,"name":"我的TRAE"}`))
	w := httptest.NewRecorder()
	s.handleTraeAccountAdd(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d：%s", w.Code, w.Body.String())
	}
	got := providerByName(t, s, "我的TRAE")
	if got.Kind != store.KindTrae {
		t.Fatalf("kind 应为 trae，实际 %q", got.Kind)
	}
	if got.Meta[MetaTraeToken] != "tok-xyz" || got.Meta[MetaTraeReqSource] != "2" {
		t.Fatalf("Meta 落库不对：%v", got.Meta)
	}
	// 空 token 必须拒。
	req2 := httptest.NewRequest(http.MethodPost, "/api/trae/accounts", strings.NewReader(`{"token":""}`))
	w2 := httptest.NewRecorder()
	s.handleTraeAccountAdd(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("空 token 应返回 400，实际 %d", w2.Code)
	}
}
