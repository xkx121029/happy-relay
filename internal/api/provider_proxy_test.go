package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// putProvider 直接调 handler，绕开 mux（用 SetPathValue 补上路由参数）。
func putProvider(t *testing.T, s *Server, id int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/providers/x", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", strconv.FormatInt(id, 10))
	w := httptest.NewRecorder()
	s.handleProviderSave(w, req)
	return w
}

// timeFuture 返回一个「观察期未满」的时间点。
func timeFuture() time.Time { return time.Now().Add(48 * time.Hour) }

// 关键回归：面板保存渠道时只回写可见字段（不含 Meta），
// 不能把 workbuddy 的令牌顺手抹掉——这是「随便点一次保存就掉授权」的经典事故。
func TestHandleProviderSavePreservesWBMeta(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-token", Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://copilot.tencent.com"}, Enabled: true,
		Meta: map[string]string{"access_token": "secret-token", "realm": "cn", "uid": "u1"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}

	// 只改备注、完全不带 proxy 字段
	w := putProvider(t, s, p.ID, `{"name":"wb-token","kind":"workbuddy","enabled":true,"remark":"改个备注"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("保存应成功，实际 %d：%s", w.Code, w.Body.String())
	}
	got, _ := s.st.GetProvider(p.ID)
	if got.Meta["access_token"] != "secret-token" {
		t.Fatalf("保存后令牌被抹掉了（Meta=%v），这是严重事故", got.Meta)
	}
	if got.Remark != "改个备注" {
		t.Fatalf("备注没写进去：%q", got.Remark)
	}

	// 带 proxy：应写进 Meta，同时令牌仍在
	w = putProvider(t, s, p.ID, `{"name":"wb-token","kind":"workbuddy","enabled":true,"proxy":"http://1.2.3.4:8080"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("保存代理应成功，实际 %d：%s", w.Code, w.Body.String())
	}
	got, _ = s.st.GetProvider(p.ID)
	if got.Meta["proxy"] != "http://1.2.3.4:8080" {
		t.Fatalf("代理没写进 Meta：%v", got.Meta)
	}
	if got.Meta["access_token"] != "secret-token" {
		t.Fatalf("写代理时把令牌弄丢了：%v", got.Meta)
	}
	if got.Meta["uid"] != "u1" || got.Meta["realm"] != "cn" {
		t.Fatalf("写代理时把其它元数据弄丢了：%v", got.Meta)
	}

	// 传空串：清掉代理，令牌仍保留
	w = putProvider(t, s, p.ID, `{"name":"wb-token","kind":"workbuddy","enabled":true,"proxy":"  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("清代理应成功，实际 %d", w.Code)
	}
	got, _ = s.st.GetProvider(p.ID)
	if _, has := got.Meta["proxy"]; has {
		t.Fatalf("空串应删除代理配置，实际仍在：%v", got.Meta["proxy"])
	}
	if got.Meta["access_token"] != "secret-token" {
		t.Fatalf("清代理时把令牌弄丢了：%v", got.Meta)
	}
}

// 列表响应里代理口令不能明文出网。
func TestProviderListMasksProxyPassword(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-proxy", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true, Meta: map[string]string{
			"access_token": "tok",
			"proxy":        "socks5://alice:s3cr3t@1.2.3.4:1080",
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	got, _ := s.st.GetProvider(p.ID)
	if got.WBAuth == nil {
		t.Fatalf("workbuddy 渠道应派生 wb_auth 摘要")
	}
	if strings.Contains(got.WBAuth.Proxy, "s3cr3t") {
		t.Fatalf("代理口令不能明文返回前端：%q", got.WBAuth.Proxy)
	}
	if !strings.Contains(got.WBAuth.Proxy, "alice:****@1.2.3.4:1080") {
		t.Fatalf("口令应被打码，实际 %q", got.WBAuth.Proxy)
	}
	// 令牌本身绝不能出现在派生摘要里。
	raw, _ := json.Marshal(got.WBAuth)
	if strings.Contains(string(raw), "tok") {
		t.Fatalf("wb_auth 里不该带令牌：%s", raw)
	}
}

// 观察期 / 受限状态要能通过列表接口透出给面板。
func TestProviderListExposesTrialAndRestricted(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-state", timeFuture())
	got, _ := s.st.GetProvider(p.ID)
	if got.WBAuth == nil || !got.WBAuth.InTrial {
		t.Fatalf("观察期渠道应标记 in_trial")
	}

	_ = s.wbPatchMeta(got, func(m map[string]string) {
		delete(m, relay.MetaTrialUntil)
		m[relay.MetaRestrictedAt] = "2026-10-23T22:00:00+08:00"
		m[relay.MetaRestrictedReason] = "账号存在异常行为，已被限制使用"
	})
	got, _ = s.st.GetProvider(p.ID)
	if got.WBAuth.RestrictedAt == "" {
		t.Fatalf("受限渠道应透出 restricted_at")
	}
	if got.WBAuth.RestrictedReason == "" {
		t.Fatalf("受限渠道应透出受限原因")
	}
	if got.WBAuth.InTrial {
		t.Fatalf("已判定受限后不该还显示观察期")
	}
}

// 反向保护：显式传非 nil 空 Meta 仍要能清空（解除授权靠这个语义）。
// 这次修 nil 处理时最容易顺手破坏的就是它。
func TestSaveProviderExplicitEmptyMetaStillClears(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-logout", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true, Meta: map[string]string{"access_token": "tok", "uid": "u"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	got, _ := s.st.GetProvider(p.ID)
	got.Meta = map[string]string{} // 与 handleWBAuthLogout 一致
	if _, err := s.st.SaveProvider(got); err != nil {
		t.Fatalf("清空失败：%v", err)
	}
	after, _ := s.st.GetProvider(p.ID)
	if after.Meta["access_token"] != "" {
		t.Fatalf("显式空 Meta 应清空令牌，实际仍有：%v", after.Meta)
	}
}
