package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 只刷新「启用 + 已授权 + 未作废」的 WorkBuddy 渠道，避免拿废令牌撞 401。
func TestWBCatalogTargets(t *testing.T) {
	provs := []store.Provider{
		{ID: 1, Kind: store.KindWorkBuddy, Enabled: true, Meta: map[string]string{"access_token": "a"}},
		{ID: 2, Kind: store.KindWorkBuddy, Enabled: true, Meta: map[string]string{}},
		{ID: 3, Kind: store.KindWorkBuddy, Enabled: true, Meta: map[string]string{
			"access_token": "a", relay.MetaWBAuthInvalid: "1"}},
		{ID: 4, Kind: store.KindWorkBuddy, Enabled: false, Meta: map[string]string{"access_token": "a"}},
		{ID: 5, Kind: store.KindOpenAI, Enabled: true, Meta: map[string]string{"access_token": "a"}},
	}
	got := wbCatalogTargets(provs)
	if len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("应只保留 #1，实际 %v", got)
	}
}

// 设置项默认值与「保存后立即生效」。
func TestWBCatalogOptionsDefaults(t *testing.T) {
	s := newTestServer(t)
	o := s.options()
	if !o.WBCatalogAuto || o.WBCatalogIntervalH != 6 {
		t.Fatalf("默认应为 开启/6 小时，实际 %v/%d", o.WBCatalogAuto, o.WBCatalogIntervalH)
	}
	if err := s.st.SetSetting(SettingWBCatalogAuto, "off"); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetSetting(SettingWBCatalogInterval, "24"); err != nil {
		t.Fatal(err)
	}
	s.reloadOptions()
	o2 := s.options()
	if o2.WBCatalogAuto || o2.WBCatalogIntervalH != 24 {
		t.Fatalf("保存后应为 关闭/24 小时，实际 %v/%d", o2.WBCatalogAuto, o2.WBCatalogIntervalH)
	}
	// 越界值要被夹回合法区间，不能让循环算出 0 或负的间隔。
	if err := s.st.SetSetting(SettingWBCatalogInterval, "9999"); err != nil {
		t.Fatal(err)
	}
	if got := s.loadOptions().WBCatalogIntervalH; got != 168 {
		t.Fatalf("超上限应夹到 168，实际 %d", got)
	}
}

// 手动刷新在没有候选渠道时应空跑成功，不报错、不打上游。
func TestWBCatalogRefreshEmpty(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.handleWBCatalogRefresh(w, httptest.NewRequest(http.MethodPost, "/api/catalog/wb-refresh", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d：%s", w.Code, w.Body.String())
	}
}
