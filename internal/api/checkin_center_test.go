package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 单账号开关与全局总闸都要能让 checkinAutoPaused 返回 true。
func TestCheckinAutoPaused(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-auto", Kind: store.KindWorkBuddy, Enabled: true,
		Meta: map[string]string{"access_token": "tok"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if s.checkinAutoPaused(p) {
		t.Fatal("默认不该暂停")
	}

	// 单账号关
	if err := s.wbPatchMeta(p, func(m map[string]string) { m[MetaCheckinAutoOff] = "1" }); err != nil {
		t.Fatalf("写 Meta 失败：%v", err)
	}
	if fresh, _ := s.st.GetProvider(p.ID); !s.checkinAutoPaused(fresh) {
		t.Fatal("单账号开关应生效")
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) { delete(m, MetaCheckinAutoOff) }); err != nil {
		t.Fatalf("清 Meta 失败：%v", err)
	}

	// 全局总闸
	if err := s.st.SetSetting(SettingCheckinAutoOff, "1"); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}
	if fresh, _ := s.st.GetProvider(p.ID); !s.checkinAutoPaused(fresh) {
		t.Fatal("全局总闸应生效")
	}
}

// TRAE 自动签到要认「单账号关闭」，手动签不受影响。
func TestTraeCheckinAllRespectsAutoOff(t *testing.T) {
	s := newTestServer(t)
	newTraeProvider(t, s, "trae-auto-off", map[string]string{MetaCheckinAutoOff: "1"})
	newTraeProvider(t, s, "trae-normal", nil)

	checked := map[string]int{}
	s.traeCheckin = func(p store.Provider) (string, error) {
		checked[p.Name]++
		return "ok", nil
	}
	s.traeCheckinAll()

	if checked["trae-auto-off"] != 0 {
		t.Fatalf("关掉自动签到的号不该被签，实际 %d 次", checked["trae-auto-off"])
	}
	if checked["trae-normal"] != 1 {
		t.Fatalf("正常号应签 1 次，实际 %d 次", checked["trae-normal"])
	}
}

// WorkBuddy 自动签到同样认开关。
func TestWBCheckinAllRespectsAutoOff(t *testing.T) {
	s := newTestServer(t)
	for name, meta := range map[string]map[string]string{
		"wb-off":    {"access_token": "tok", MetaCheckinAutoOff: "1"},
		"wb-normal": {"access_token": "tok"},
	} {
		if _, err := s.st.SaveProvider(store.Provider{
			Name: name, Kind: store.KindWorkBuddy, Enabled: true, Meta: meta,
		}); err != nil {
			t.Fatalf("建渠道失败：%v", err)
		}
	}

	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool { return true }
	defer func() { wbStaggerSleep = orig }()

	checked := map[string]int{}
	s.wbCheckin = func(p store.Provider) (string, error) {
		checked[p.Name]++
		return "ok", nil
	}
	s.wbCheckinAll()

	if checked["wb-off"] != 0 {
		t.Fatalf("关掉自动签到的号不该被签，实际 %d 次", checked["wb-off"])
	}
	if checked["wb-normal"] != 1 {
		t.Fatalf("正常号应签 1 次，实际 %d 次", checked["wb-normal"])
	}
}

// 聚合视图：三类账号都要出现，状态与统计正确。
func TestCheckinOverviewShapes(t *testing.T) {
	s := newTestServer(t)
	today := relay.WBToday()

	// WorkBuddy：今天已签
	if _, err := s.st.SaveProvider(store.Provider{
		Name: "wb-done", Kind: store.KindWorkBuddy, Enabled: true,
		Meta: map[string]string{"access_token": "tok", "last_checkin": today, relay.MetaCheckinOK: "7"},
	}); err != nil {
		t.Fatalf("建 WB 渠道失败：%v", err)
	}
	// TRAE：待签
	newTraeProvider(t, s, "trae-todo", nil)
	// 账号渠道：未登录
	if _, err := s.st.SaveProvider(store.Provider{
		Name: "acc-unlogged", Kind: store.KindAccount, Enabled: true,
		Meta: map[string]string{relay.AccountMetaChannel: "loomy"},
	}); err != nil {
		t.Fatalf("建账号渠道失败：%v", err)
	}

	rr := httptest.NewRecorder()
	s.handleCheckinOverview(rr, httptest.NewRequest(http.MethodGet, "/api/checkin/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	var res struct {
		Today   string         `json:"today"`
		AutoOff bool           `json:"auto_off"`
		Items   []checkinItem  `json:"items"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}
	if res.Today != today {
		t.Fatalf("today 应为 %s，实际 %s", today, res.Today)
	}

	byName := map[string]checkinItem{}
	for _, it := range res.Items {
		byName[it.Name] = it
	}
	if len(res.Items) != 3 {
		t.Fatalf("应有 3 个账号，实际 %d：%v", len(res.Items), byName)
	}
	if got := byName["wb-done"]; got.Status != "done" || got.OKCount != 7 {
		t.Fatalf("wb-done 状态不对：%+v", got)
	}
	if got := byName["trae-todo"]; got.Status != "pending" || got.Platform != "trae" {
		t.Fatalf("trae-todo 状态不对：%+v", got)
	}
	if got := byName["acc-unlogged"]; got.Status != "unlogged" || got.Platform != "loomy" {
		t.Fatalf("acc-unlogged 状态不对：%+v", got)
	}
	if res.Summary["total"] != 3 || res.Summary["done"] != 1 || res.Summary["pending"] != 1 || res.Summary["unlogged"] != 1 {
		t.Fatalf("统计不对：%v", res.Summary)
	}
	// 排序：待签最前
	if res.Items[0].Status != "pending" {
		t.Fatalf("待签账号应排最前，实际首行 %+v", res.Items[0])
	}
}
