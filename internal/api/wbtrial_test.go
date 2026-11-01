package api

import (
	"context"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// newTrialProvider 造一个「观察期已满、有待探测模型」的 workbuddy 渠道。
func newTrialProvider(t *testing.T, s *Server, name string, trialUntil time.Time) store.Provider {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name:          name,
		Kind:          store.KindWorkBuddy,
		BaseURLs:      []string{"https://copilot.tencent.com"},
		NoVersionPath: true,
		Enabled:       true,
		Meta: map[string]string{
			"access_token": "tok",
			"realm":        "cn",
			"nickname":     name,
			relay.MetaTrialUntil: trialUntil.Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, _, err := s.st.ImportCatalogModels(p.ID, []store.CatalogModel{
		{ModelID: "hy3", Capability: "chat", Source: "probe", Enabled: true},
		{ModelID: "deepseek-v4-flash", Capability: "chat", Source: "probe", Enabled: true},
	}); err != nil {
		t.Fatalf("导入模型库失败：%v", err)
	}
	return p
}

func reload(t *testing.T, s *Server, id int64) store.Provider {
	t.Helper()
	p, err := s.st.GetProvider(id)
	if err != nil {
		t.Fatalf("重读渠道失败：%v", err)
	}
	return p
}

// 探测通过 → 清掉观察期并落 verified_at，渠道应该开始参与路由。
func TestWBTrialRoundPassesIntoPool(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-pass", time.Now().Add(-time.Hour))

	var probedModel string
	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		probedModel = model
		return nil
	}
	s.wbTrialRound(context.Background())

	if probedModel == "" {
		t.Fatalf("观察期已满却没触发探测")
	}
	// 应优先挑便宜型号（flash），省额度。
	if probedModel != "deepseek-v4-flash" {
		t.Fatalf("应优先挑带 flash 的型号，实际探测了 %q", probedModel)
	}
	got := reload(t, s, p.ID)
	if got.Meta[relay.MetaTrialUntil] != "" {
		t.Fatalf("入池后应清掉 trial_until，实际 %q", got.Meta[relay.MetaTrialUntil])
	}
	if got.Meta[relay.MetaVerifiedAt] == "" {
		t.Fatalf("入池后应记录 verified_at")
	}
	if relay.WBInTrial(got) || relay.WBIsRestricted(got) {
		t.Fatalf("入池后既不该在观察期，也不该是受限状态")
	}
}

// 探测返回 11140 → 标记受限并摘出路由，且不留观察期。
func TestWBTrialRoundMarksRestricted(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-banned", time.Now().Add(-time.Hour))

	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		return &relay.UpstreamError{
			StatusCode: 403,
			Body:       `{"code":11140,"msg":"request illegal","displayMsg":{"zh":"账号存在异常行为，已被限制使用"}}`,
		}
	}
	s.wbTrialRound(context.Background())

	got := reload(t, s, p.ID)
	if !relay.WBIsRestricted(got) {
		t.Fatalf("11140 应把渠道标记为受限")
	}
	if got.Meta[relay.MetaRestrictedReason] != "账号存在异常行为，已被限制使用" {
		t.Fatalf("受限原因应落上游中文文案，实际 %q", got.Meta[relay.MetaRestrictedReason])
	}
	if got.Meta[relay.MetaTrialUntil] != "" {
		t.Fatalf("判定受限后不该再留在观察期")
	}
}

// 网络抖动 / 非 11140 失败 → 保持观察期，次日再探，不能判死刑。
func TestWBTrialRoundKeepsTrialOnTransient(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-flaky", time.Now().Add(-time.Hour))

	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		return &relay.UpstreamError{StatusCode: 502, Body: `{"msg":"bad gateway"}`}
	}
	s.wbTrialRound(context.Background())

	got := reload(t, s, p.ID)
	if got.Meta[relay.MetaTrialUntil] == "" {
		t.Fatalf("临时失败不该清掉观察期（否则渠道会被误放行）")
	}
	if relay.WBIsRestricted(got) {
		t.Fatalf("临时失败不该判为受限")
	}
	if got.Meta[relay.MetaLastProbe] != relay.WBToday() {
		t.Fatalf("应记录当天已探测，避免同一天反复打")
	}
}

// 观察期内的渠道不探测：还没到上线时间，探测等于提前送风控信号。
func TestWBTrialRoundSkipsInTrial(t *testing.T) {
	s := newTestServer(t)
	newTrialProvider(t, s, "wb-waiting", time.Now().Add(48*time.Hour))

	called := false
	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		called = true
		return nil
	}
	s.wbTrialRound(context.Background())
	if called {
		t.Fatalf("观察期未满不该探测")
	}
}

// 同一天只探一次：避免一天内反复打上游。
func TestWBTrialRoundOncePerDay(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-daily", time.Now().Add(-time.Hour))

	calls := 0
	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		calls++
		return &relay.UpstreamError{StatusCode: 500, Body: `{"msg":"boom"}`}
	}
	s.wbTrialRound(context.Background())
	s.wbTrialRound(context.Background())
	if calls != 1 {
		t.Fatalf("同一天应只探一次，实际探了 %d 次", calls)
	}
	if got := reload(t, s, p.ID); got.Meta[relay.MetaLastProbe] != relay.WBToday() {
		t.Fatalf("应记录当天探测日期")
	}
}

// 已有受限标记的渠道不再探测，避免每天对死号白打一次。
func TestWBTrialRoundSkipsRestricted(t *testing.T) {
	s := newTestServer(t)
	p := newTrialProvider(t, s, "wb-dead", time.Now().Add(-time.Hour))
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaRestrictedAt] = time.Now().Format(time.RFC3339)
	})

	called := false
	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		called = true
		return nil
	}
	s.wbTrialRound(context.Background())
	if called {
		t.Fatalf("已标记受限的渠道不该再探测")
	}
}

// 模型库为空时跳过而不是判失败（刚导入还没拉目录的窗口期）。
func TestWBTrialRoundNoCatalogModel(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-nocatalog", Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://copilot.tencent.com"}, Enabled: true,
		Meta: map[string]string{
			"access_token":       "tok",
			relay.MetaTrialUntil: time.Now().Add(-time.Hour).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	called := false
	s.wbProbe = func(ctx context.Context, pp store.Provider, model string) error {
		called = true
		return nil
	}
	s.wbTrialRound(context.Background())
	if called {
		t.Fatalf("没有可用模型时不该探测")
	}
	got := reload(t, s, p.ID)
	if got.Meta[relay.MetaTrialUntil] == "" {
		t.Fatalf("跳过时观察期应保持，等模型导入后再探")
	}
}

func TestWBPickProbeModelPrefersCheap(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "wb-pick", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if got := s.wbPickProbeModel(p); got != "" {
		t.Fatalf("空模型库应返回空串，实际 %q", got)
	}
	if _, _, err := s.st.ImportCatalogModels(p.ID, []store.CatalogModel{
		{ModelID: "glm-4.6", Capability: "chat", Enabled: true},
		{ModelID: "minimax-m3.1-flash", Capability: "chat", Enabled: true},
		{ModelID: "step-5-preview", Capability: "chat", Enabled: true},
	}); err != nil {
		t.Fatalf("导入模型失败：%v", err)
	}
	if got := s.wbPickProbeModel(p); got != "minimax-m3.1-flash" {
		t.Fatalf("应挑带 flash 的便宜型号，实际 %q", got)
	}
}
