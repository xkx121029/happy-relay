package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

func callWBAccounts(t *testing.T, s *Server) map[string]wbAccountStage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/workbuddy/accounts", nil)
	w := httptest.NewRecorder()
	s.handleWBAccounts(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("接口应返回 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var resp struct {
		Accounts []wbAccountStage `json:"accounts"`
		Today    string           `json:"today"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON：%v", err)
	}
	if resp.Today != relay.WBToday() {
		t.Fatalf("today 应为北京时区当天，实际 %q", resp.Today)
	}
	out := map[string]wbAccountStage{}
	for _, a := range resp.Accounts {
		out[a.Name] = a
	}
	return out
}

func TestWBAccountsStages(t *testing.T) {
	s := newTestServer(t)

	// 观察期中
	newHBProvider(t, s, "st-trial", map[string]string{
		relay.MetaTrialUntil:     time.Now().Add(60 * time.Hour).Format(time.RFC3339),
		relay.MetaTrialDays:      "3",
		"last_checkin":           relay.WBToday(),
		relay.MetaHeartbeatNext:  time.Now().Add(3 * time.Hour).Format(time.RFC3339),
		relay.MetaHeartbeatOK:    "2",
		relay.MetaHeartbeatReply: "在的",
	})
	// 已入池
	newHBProvider(t, s, "st-active", map[string]string{
		relay.MetaVerifiedAt:    time.Now().Add(-48 * time.Hour).Format(time.RFC3339),
		relay.MetaHeartbeatNext: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	// 受限
	newHBProvider(t, s, "st-restricted", map[string]string{
		relay.MetaRestrictedAt:     time.Now().Add(-time.Hour).Format(time.RFC3339),
		relay.MetaRestrictedReason: "账号存在异常行为，已被限制使用",
		relay.MetaHeartbeatOff:     "1",
	})
	// 停用
	if _, err := s.st.SaveProvider(store.Provider{
		Name: "st-disabled", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: false, Meta: map[string]string{"access_token": "tok"},
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	// 未授权
	if _, err := s.st.SaveProvider(store.Provider{
		Name: "st-unauth", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true, Meta: map[string]string{},
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}

	got := callWBAccounts(t, s)

	if a := got["st-trial"]; a.Stage != "trial" {
		t.Fatalf("观察期账号 stage 应为 trial，实际 %q", a.Stage)
	} else {
		if a.TrialDaysLeft < 2 || a.TrialDaysLeft > 3 {
			t.Fatalf("剩余天数应约 3 天，实际 %d", a.TrialDaysLeft)
		}
		if a.TrialTotalDays != 3 {
			t.Fatalf("观察期总天数应为 3，实际 %d", a.TrialTotalDays)
		}
		if a.TrialProgress <= 0 || a.TrialProgress >= 1 {
			t.Fatalf("进度应在 0~1 之间，实际 %v", a.TrialProgress)
		}
		if !a.CheckinToday {
			t.Fatalf("今天签过到应反映为 checkin_today")
		}
		if !a.HeartbeatOn || a.HeartbeatReply != "在的" || a.HeartbeatOK != 2 {
			t.Fatalf("心跳字段没带出来：%+v", a)
		}
	}
	if a := got["st-active"]; a.Stage != "active" || a.VerifiedAt == "" {
		t.Fatalf("已入池账号 stage 应为 active 且有 verified_at，实际 %+v", a)
	}
	if a := got["st-restricted"]; a.Stage != "restricted" || a.RestrictedReason == "" {
		t.Fatalf("受限账号 stage 应为 restricted 且带原因，实际 %+v", a)
	}
	if a := got["st-disabled"]; a.Stage != "disabled" {
		t.Fatalf("停用账号 stage 应为 disabled，实际 %q", a.Stage)
	}
	if a := got["st-unauth"]; a.Stage != "unauthorized" {
		t.Fatalf("未授权账号 stage 应为 unauthorized，实际 %q", a.Stage)
	}
	if got["st-restricted"].HeartbeatOn {
		t.Fatalf("已关心跳的账号不该显示 heartbeat_on")
	}
}

// 今日调用次数要按 provider_name 聚合出来（面板靠它判断账号是否真的在干活）。
func TestWBAccountsCallsToday(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "st-calls", nil)
	for i := 0; i < 3; i++ {
		s.st.AddUsageLog(store.UsageLog{
			Model: "m", ProviderName: p.Name, Status: 200, LatencyMS: 10,
		})
	}
	// 用量日志是异步落库的，查询前必须刷一次队列，否则会读到不完整的计数。
	s.st.FlushUsageLogs()
	got := callWBAccounts(t, s)
	if got["st-calls"].CallsToday < 3 {
		t.Fatalf("今日调用数应 >=3，实际 %d", got["st-calls"].CallsToday)
	}
}

// 非 workbuddy 渠道不该出现在这个列表里。
func TestWBAccountsIgnoresOtherKinds(t *testing.T) {
	s := newTestServer(t)
	if _, err := s.st.SaveProvider(store.Provider{
		Name: "plain-openai", Kind: store.KindOpenAI, BaseURLs: []string{"https://api.x.com"},
		APIKeys: []string{"sk-1"}, Enabled: true,
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	got := callWBAccounts(t, s)
	if _, has := got["plain-openai"]; has {
		t.Fatalf("普通渠道不该出现在账号养成列表")
	}
}

// TestWBCheckinOffSkipsAndSurfaces：国际版没有签到活动——
// 一旦认下来就必须「停止自动签到 + 面板能看见原因」，而令牌等其它 Meta 一点不能动。
func TestWBCheckinOffSkipsAndSurfaces(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "st-no-checkin", map[string]string{
		relay.MetaVerifiedAt: time.Now().Add(-48 * time.Hour).Format(time.RFC3339),
	})
	s.wbMarkCheckinOff(p, `HTTP 400：{"code":10001,"msg":"签到活动未开启或已过期"}`)

	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		t.Fatalf("读渠道失败：%v", err)
	}
	if fresh.Meta[relay.MetaCheckinOff] != "1" {
		t.Fatalf("应写入 checkin_off=1，实际 %q", fresh.Meta[relay.MetaCheckinOff])
	}
	if fresh.Meta[relay.MetaCheckinOffWhy] == "" {
		t.Error("应记下上游原文，方便面板解释「为什么没签到」")
	}
	// 关键回归：判定「没有签到活动」绝不能顺手改坏凭证。
	if fresh.Meta["access_token"] != p.Meta["access_token"] {
		t.Errorf("令牌被改动了：%q", fresh.Meta["access_token"])
	}

	got := callWBAccounts(t, s)["st-no-checkin"]
	if !got.CheckinOff {
		t.Error("账号列表应把 checkin_off 暴露出去，否则面板还会显示「待签到」")
	}
	if got.CheckinOffWhy == "" {
		t.Error("原因要一并返回")
	}
}

// 签到也要错峰：N 个号在同一分钟里依次签到是最典型的机器特征。
func TestWBCheckinAllStaggers(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < 3; i++ {
		newHBProvider(t, s, fmt.Sprintf("ci-stagger-%d", i), nil)
	}
	var gaps []time.Duration
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool {
		gaps = append(gaps, d)
		return true
	}
	defer func() { wbStaggerSleep = orig }()

	checked := 0
	s.wbCheckin = func(p store.Provider) (string, error) {
		checked++
		return "ok", nil
	}
	s.wbCheckinAll()

	if checked != 3 {
		t.Fatalf("3 个待签到账号都该签，实际 %d", checked)
	}
	if len(gaps) != 2 {
		t.Fatalf("账号之间应错峰 2 次，实际 %d", len(gaps))
	}
	for _, d := range gaps {
		if d < 15*time.Second || d > 75*time.Second {
			t.Fatalf("签到错峰间隔应在 15~75 秒，实际 %v", d)
		}
	}
	// 注入路径也必须落 last_checkin，否则下一轮还会再签一遍。
	for i := 0; i < 3; i++ {
		got := providerByName(t, s, fmt.Sprintf("ci-stagger-%d", i))
		if got.Meta["last_checkin"] != relay.WBToday() {
			t.Fatalf("账号 %s 应落今天的签到日期，实际 %q", got.Name, got.Meta["last_checkin"])
		}
	}
}

// 今天已签过的账号不再签，也不该产生错峰等待。
func TestWBCheckinAllSkipsAlready(t *testing.T) {
	s := newTestServer(t)
	newHBProvider(t, s, "ci-done", map[string]string{"last_checkin": relay.WBToday()})
	staggered := false
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool {
		staggered = true
		return true
	}
	defer func() { wbStaggerSleep = orig }()

	checked := 0
	s.wbCheckin = func(p store.Provider) (string, error) {
		checked++
		return "ok", nil
	}
	s.wbCheckinAll()

	if checked != 0 {
		t.Fatalf("今天已签过的不该再签，实际 %d", checked)
	}
	if staggered {
		t.Fatal("没有要签的账号时不该有无谓的错峰等待")
	}
}

// 错峰预算耗尽必须停手，剩下的留下轮（幂等语义保证当天不丢）。
func TestWBCheckinAllStopsAtBudget(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < 3; i++ {
		newHBProvider(t, s, fmt.Sprintf("ci-budget-%d", i), nil)
	}
	origBudget := wbCheckinStaggerBudget
	wbCheckinStaggerBudget = 10 * time.Second // 第一个间隔（≥15s）就超预算
	defer func() { wbCheckinStaggerBudget = origBudget }()
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool { return true }
	defer func() { wbStaggerSleep = orig }()

	checked := 0
	s.wbCheckin = func(p store.Provider) (string, error) {
		checked++
		return "ok", nil
	}
	s.wbCheckinAll()

	if checked != 1 {
		t.Fatalf("预算用完后应留下轮，只签 1 个，实际 %d", checked)
	}
}
