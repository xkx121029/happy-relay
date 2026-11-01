package api

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// newHBProvider 造一个「已授权、启用、有模型库」的 workbuddy 渠道。
func newHBProvider(t *testing.T, s *Server, name string, meta map[string]string) store.Provider {
	t.Helper()
	if meta == nil {
		meta = map[string]string{}
	}
	if meta["access_token"] == "" {
		meta["access_token"] = "tok"
	}
	if meta["realm"] == "" {
		meta["realm"] = "cn"
	}
	p, err := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://copilot.tencent.com"}, NoVersionPath: true,
		Enabled: true, Meta: meta,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, _, err := s.st.ImportCatalogModels(p.ID, []store.CatalogModel{
		{ModelID: "hy3", Capability: "chat", Enabled: true},
		{ModelID: "deepseek-v4-flash", Capability: "chat", Enabled: true},
	}); err != nil {
		t.Fatalf("导入模型库失败：%v", err)
	}
	return p
}

func metaTime(t *testing.T, raw string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("时间解析失败 %q：%v", raw, err)
	}
	return tm
}

// providerByName 按渠道名取回落库后的最新状态。别假设 ID 从 1 开始——
// 测试库里 ID 是否有偏移取决于建表顺序，按名字查才稳。
func providerByName(t *testing.T, s *Server, name string) store.Provider {
	t.Helper()
	list, err := s.st.ListProviders()
	if err != nil {
		t.Fatalf("列渠道失败：%v", err)
	}
	for _, p := range list {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("找不到渠道 %q", name)
	return store.Provider{}
}

// 排期策略总测：固定「现在」在白天 10 点（让范围断言不被活跃窗口校正
// 干扰），验证四种形态的间隔边界与节奏抖动的可观测性。
func TestWBNextHeartbeatAtRange(t *testing.T) {
	base := time.Date(2026, 10, 24, 10, 0, 0, 0, time.Local)

	// 首次：40~160 分钟后（当天就该有活动痕迹）。
	for i := 0; i < 100; i++ {
		d := wbNextHeartbeatAt(base, true, false, false).Sub(base)
		if d < 39*time.Minute || d > 161*time.Minute {
			t.Fatalf("首次排期应在 40~160 分钟，实际 %v", d)
		}
	}
	// 失败重排：4~12 小时（短期恢复，不干等一天）。
	for i := 0; i < 100; i++ {
		d := wbNextHeartbeatAt(base, false, true, false).Sub(base)
		if d < 3*time.Hour+59*time.Minute || d > 12*time.Hour+time.Minute {
			t.Fatalf("失败重排应在 4~12 小时，实际 %v", d)
		}
	}
	// 观察期内：从简，固定 20~28 小时，不叠花样。
	for i := 0; i < 100; i++ {
		d := wbNextHeartbeatAt(base, false, false, true).Sub(base)
		if d < 19*time.Hour+59*time.Minute || d > 28*time.Hour+time.Minute {
			t.Fatalf("观察期内排期应在 20~28 小时，实际 %v", d)
		}
	}
	// 常规：三种节奏按概率出现，且必须全部落在活跃时段。
	//
	// 归类要按「原始形态」理解：候选点之后还会被 wbClampToActiveWindow 顺延进
	// 活跃时段，而原始区间只覆盖 3~6h / 20~28h / 44h+，所以校正完全可能把
	// 间隔送进 6~20h 这段「没有任何原始分支能落到」的中间带。那依然是合法结果，
	// 单独计数并限制比例即可，不能当成异常断言掉。
	normal, today2, skip, clamped := 0, 0, 0, 0
	for i := 0; i < 400; i++ {
		next := wbNextHeartbeatAt(base, false, false, false)
		if !wbIsActiveHour(next) {
			t.Fatalf("排期必须落在活跃时段，实际 %v", next)
		}
		switch d := next.Sub(base); {
		case d < 6*time.Hour: // 今天晚点再发一条
			today2++
			if next.Day() != base.Day() {
				t.Fatalf("「今天第二条」必须是同一天，实际 %v", next)
			}
		case d < 20*time.Hour: // 只能来自活跃时段顺延，不可能是原始候选
			clamped++
		case d <= 28*time.Hour+time.Minute:
			normal++
		case d >= 44*time.Hour-time.Minute:
			skip++
		default:
			t.Fatalf("间隔 %.1fh 不在任何合法形态内", d.Hours())
		}
	}
	if today2 == 0 || skip == 0 {
		t.Fatalf("节奏抖动应能观测到：第二条 %d、连休 %d", today2, skip)
	}
	// 顺延只是兜底，不能成为主流：真落进中间带的不该超过两成。
	if clamped > 80 {
		t.Fatalf("被活跃时段顺延的比例过高：%d/400", clamped)
	}
	if normal < 260 { // 400 × 76% ≈ 304，留足余量防偶发
		t.Fatalf("常规形态应占约七成半，实际 %d/400", normal)
	}
}

// 深夜出发的候选点必须被校正进活跃时段——「半夜秒回」是最扎眼的机器特征。
func TestWBNextHeartbeatNeverDeepNight(t *testing.T) {
	for _, h := range []int{23, 0, 3, 7} {
		base := time.Date(2026, 10, 24, h, 45, 0, 0, time.Local)
		for i := 0; i < 50; i++ {
			for _, form := range [][3]bool{
				{true, false, false}, {false, true, false}, {false, false, false}, {false, false, true},
			} {
				next := wbNextHeartbeatAt(base, form[0], form[1], form[2])
				if !wbIsActiveHour(next) {
					t.Fatalf("深夜（%d 点）出发的排期必须校正进活跃时段，实际 %v", h, next)
				}
			}
		}
	}
}

// 挑话题必须避开上一条，且池子要能被均匀随机到。
func TestWBPickHeartbeatPromptAvoidsRepeat(t *testing.T) {
	last := wbHeartbeatPrompts[0]
	for i := 0; i < 200; i++ {
		if got := wbPickHeartbeatPrompt(last); got == last {
			t.Fatalf("不应连续挑同一条话题：%q", last)
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		seen[wbPickHeartbeatPrompt("")] = true
	}
	if len(seen) < 10 {
		t.Fatalf("空 last 时应正常随机，只出现 %d 种", len(seen))
	}
}

// 同一轮多个账号到期时必须错峰：N 个号连着发就是批量脚本的指纹。
func TestWBHeartbeatRoundStaggers(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < 3; i++ {
		newHBProvider(t, s, fmt.Sprintf("hb-stagger-%d", i), map[string]string{
			relay.MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		})
	}
	var gaps []time.Duration
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool {
		gaps = append(gaps, d)
		return true
	}
	defer func() { wbStaggerSleep = orig }()

	sent := 0
	s.wbHeartbeat = func(ctx context.Context, p store.Provider) (relay.WBHeartbeatResult, error) {
		sent++
		return relay.WBHeartbeatResult{Model: "m", Prompt: "p", Reply: "r", LatencyMS: 1}, nil
	}
	s.wbHeartbeatRound(context.Background())

	if sent != 3 {
		t.Fatalf("3 个到期账号都该发，实际 %d", sent)
	}
	if len(gaps) != 2 {
		t.Fatalf("3 个账号之间应错峰 2 次，实际 %d", len(gaps))
	}
	for _, d := range gaps {
		if d < 20*time.Second || d > 90*time.Second {
			t.Fatalf("错峰间隔应在 20~90 秒，实际 %v", d)
		}
	}
}

// 错峰预算耗尽时必须停手：剩下账号留下轮，排期不动不会丢。
func TestWBHeartbeatRoundStopsAtStaggerBudget(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < 3; i++ {
		newHBProvider(t, s, fmt.Sprintf("hb-budget-%d", i), map[string]string{
			relay.MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		})
	}
	origBudget := wbHeartbeatStaggerBudget
	wbHeartbeatStaggerBudget = 10 * time.Second // 第一个间隔（≥20s）就超预算
	defer func() { wbHeartbeatStaggerBudget = origBudget }()
	orig := wbStaggerSleep
	wbStaggerSleep = func(ctx context.Context, d time.Duration) bool { return true }
	defer func() { wbStaggerSleep = orig }()

	sent := 0
	s.wbHeartbeat = func(ctx context.Context, p store.Provider) (relay.WBHeartbeatResult, error) {
		sent++
		return relay.WBHeartbeatResult{Model: "m", Prompt: "p", Reply: "r"}, nil
	}
	s.wbHeartbeatRound(context.Background())
	if sent != 1 {
		t.Fatalf("预算用完后应留下轮，只发 1 个，实际 %d", sent)
	}
	// 留下的账号排期必须原样不动，否则会丢。
	for i := 0; i < 3; i++ {
		got := providerByName(t, s, fmt.Sprintf("hb-budget-%d", i))
		if got.Meta[relay.MetaHeartbeatNext] == "" {
			t.Fatalf("账号 %s 的排期不该被抹掉", got.Name)
		}
	}
}

func TestWBHeartbeatPromptsVary(t *testing.T) {
	if len(wbHeartbeatPrompts) < 20 {
		t.Fatalf("话题池太小（%d 条），随机性不足容易雷同", len(wbHeartbeatPrompts))
	}
	seen := map[string]bool{}
	for _, p := range wbHeartbeatPrompts {
		if p == "" {
			t.Fatalf("话题池里有空串")
		}
		if seen[p] {
			t.Fatalf("话题池里有重复：%q", p)
		}
		seen[p] = true
	}
}

// 成功：计数 +1、连续失败清零、记回复与话题、排下一次。
func TestWBRecordHeartbeatSuccess(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-ok", map[string]string{
		relay.MetaHeartbeatOK:   "4",
		relay.MetaHeartbeatFail: "2",
	})
	if err := s.wbRecordHeartbeat(p, "什么是幂等？", "好的，我在", true, nil); err != nil {
		t.Fatalf("记录失败：%v", err)
	}
	got, _ := s.st.GetProvider(p.ID)
	if got.Meta[relay.MetaHeartbeatOK] != "5" {
		t.Fatalf("成功次数应 +1，实际 %q", got.Meta[relay.MetaHeartbeatOK])
	}
	if got.Meta[relay.MetaHeartbeatFail] != "0" {
		t.Fatalf("成功后连续失败应清零，实际 %q", got.Meta[relay.MetaHeartbeatFail])
	}
	if got.Meta[relay.MetaHeartbeatReply] != "好的，我在" {
		t.Fatalf("应记录回复摘要，实际 %q", got.Meta[relay.MetaHeartbeatReply])
	}
	if got.Meta[relay.MetaHeartbeatLastPrompt] != "什么是幂等？" {
		t.Fatalf("应记录本次话题（供下次去重），实际 %q", got.Meta[relay.MetaHeartbeatLastPrompt])
	}
	if got.Meta[relay.MetaHeartbeatLast] == "" {
		t.Fatalf("应记录最近发送时间")
	}
	next := metaTime(t, got.Meta[relay.MetaHeartbeatNext])
	if !wbIsActiveHour(next) {
		t.Fatalf("下一次排期必须落在活跃时段，实际 %v", next)
	}
	if d := time.Until(next); d < 20*time.Hour && next.Day() != time.Now().Day() {
		t.Fatalf("下一次应在 20 小时后（或今天的第二条），实际 %v", d)
	}
}

// 临时失败：连续失败 +1，但仍排下一次（短期再试），不关心跳。
func TestWBRecordHeartbeatTransientFailure(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-flaky", nil)
	if err := s.wbRecordHeartbeat(p, "", "", false, errors.New("timeout")); err != nil {
		t.Fatalf("记录失败：%v", err)
	}
	got, _ := s.st.GetProvider(p.ID)
	if got.Meta[relay.MetaHeartbeatFail] != "1" {
		t.Fatalf("连续失败应 +1，实际 %q", got.Meta[relay.MetaHeartbeatFail])
	}
	if got.Meta[relay.MetaHeartbeatOff] == "1" {
		t.Fatalf("一次失败不该关掉心跳")
	}
	next := metaTime(t, got.Meta[relay.MetaHeartbeatNext])
	if !wbIsActiveHour(next) {
		t.Fatalf("失败重排也必须落在活跃时段，实际 %v", next)
	}
	// 只验下界：上界可能被活跃窗口顺延（傍晚失败时 12 小时会落到凌晨），
	// 顺延后的间隔由 TestWBNextHeartbeatAtRange 在固定基准下覆盖。
	if d := time.Until(next); d < 3*time.Hour+59*time.Minute {
		t.Fatalf("失败重排应缩短到 4~12 小时，实际 %v", d)
	}
}

// 连续失败到阈值：自动关闭，避免对死号每天白打。
func TestWBRecordHeartbeatStopsAfterMaxFails(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-dead", map[string]string{
		relay.MetaHeartbeatFail: "4",
	})
	_ = s.wbRecordHeartbeat(p, "", "", false, errors.New("boom"))
	got, _ := s.st.GetProvider(p.ID)
	if got.Meta[relay.MetaHeartbeatFail] != "5" {
		t.Fatalf("应为 5 次，实际 %q", got.Meta[relay.MetaHeartbeatFail])
	}
	if got.Meta[relay.MetaHeartbeatOff] != "1" {
		t.Fatalf("连续失败达到阈值应自动关闭心跳")
	}
}

// 命中 11140：立刻标记账号受限并关心跳，不能继续每天打。
func TestWBRecordHeartbeatRestrictedStopsAndMarks(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-banned", nil)
	cause := &relay.UpstreamError{
		StatusCode: 403,
		Body:       `{"code":11140,"msg":"request illegal","displayMsg":{"zh":"账号存在异常行为，已被限制使用"}}`,
	}
	_ = s.wbRecordHeartbeat(p, "", "", false, cause)

	got, _ := s.st.GetProvider(p.ID)
	if !relay.WBIsRestricted(got) {
		t.Fatalf("11140 应标记受限")
	}
	if got.Meta[relay.MetaHeartbeatOff] != "1" {
		t.Fatalf("11140 应关掉心跳")
	}
	if got.Meta[relay.MetaRestrictedReason] != "账号存在异常行为，已被限制使用" {
		t.Fatalf("受限原因应落中文文案，实际 %q", got.Meta[relay.MetaRestrictedReason])
	}
}

// 到期才发；未到期不发。
func TestWBHeartbeatRoundRespectsSchedule(t *testing.T) {
	s := newTestServer(t)
	due := newHBProvider(t, s, "hb-due", map[string]string{
		relay.MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
	})
	newHBProvider(t, s, "hb-notdue", map[string]string{
		relay.MetaHeartbeatNext: time.Now().Add(5 * time.Hour).Format(time.RFC3339),
	})

	sent := map[string]int{}
	s.wbHeartbeat = func(ctx context.Context, p store.Provider) (relay.WBHeartbeatResult, error) {
		sent[p.Name]++
		return relay.WBHeartbeatResult{Model: "deepseek-v4-flash", Prompt: "在吗", Reply: "在的", LatencyMS: 12}, nil
	}
	s.wbHeartbeatRound(context.Background())

	if sent["hb-due"] != 1 {
		t.Fatalf("到期的账号应发 1 次，实际 %d", sent["hb-due"])
	}
	if sent["hb-notdue"] != 0 {
		t.Fatalf("没到期的账号不该发，实际 %d", sent["hb-notdue"])
	}
	got, _ := s.st.GetProvider(due.ID)
	if got.Meta[relay.MetaHeartbeatLast] == "" {
		t.Fatalf("发出后应记录时间")
	}
	if got.Meta[relay.MetaHeartbeatLastPrompt] == "" {
		t.Fatalf("发出后应记录话题，否则下次无法去重")
	}
	next := metaTime(t, got.Meta[relay.MetaHeartbeatNext])
	if !wbIsActiveHour(next) {
		t.Fatalf("发出后重排必须落在活跃时段，实际 %v", next)
	}
}

// 老账号（功能上线前就存在）第一轮自动补排期，不用人工逐个点。
func TestWBHeartbeatRoundAutoSchedulesLegacy(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-legacy", nil)

	s.wbHeartbeat = func(ctx context.Context, pp store.Provider) (relay.WBHeartbeatResult, error) {
		t.Fatalf("刚排期的账号不该马上发")
		return relay.WBHeartbeatResult{}, nil
	}
	s.wbHeartbeatRound(context.Background())

	got, _ := s.st.GetProvider(p.ID)
	if got.Meta[relay.MetaHeartbeatNext] == "" {
		t.Fatalf("老账号应被自动排入心跳")
	}
}

// 显式关掉的账号不会被自动重新排期。
func TestWBHeartbeatRoundHonorsOff(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "hb-off", map[string]string{
		relay.MetaHeartbeatOff: "1",
	})
	called := false
	s.wbHeartbeat = func(ctx context.Context, pp store.Provider) (relay.WBHeartbeatResult, error) {
		called = true
		return relay.WBHeartbeatResult{}, nil
	}
	s.wbHeartbeatRound(context.Background())
	if called {
		t.Fatalf("显式关闭的账号不该发心跳")
	}
	got, _ := s.st.GetProvider(p.ID)
	if got.Meta[relay.MetaHeartbeatNext] != "" {
		t.Fatalf("显式关闭的账号不该被自动排期")
	}
}

// 受限 / 停用 / 未授权的账号都不发。
func TestWBHeartbeatRoundSkipsUnhealthy(t *testing.T) {
	s := newTestServer(t)
	restricted := newHBProvider(t, s, "hb-r", map[string]string{
		relay.MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		relay.MetaRestrictedAt:  time.Now().Format(time.RFC3339),
	})
	disabled, err := s.st.SaveProvider(store.Provider{
		Name: "hb-disabled", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: false, Meta: map[string]string{
			"access_token":          "tok",
			relay.MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}

	called := 0
	s.wbHeartbeat = func(ctx context.Context, pp store.Provider) (relay.WBHeartbeatResult, error) {
		called++
		return relay.WBHeartbeatResult{}, nil
	}
	s.wbHeartbeatRound(context.Background())
	if called != 0 {
		t.Fatalf("受限/停用账号不该发心跳，实际发了 %d 次", called)
	}
	_ = restricted
	_ = disabled
}

// 没有模型库时不该瞎发（拿不到模型名），但也不该把账号标坏。
func TestWBSendHeartbeatWithoutCatalogModel(t *testing.T) {
	s := newTestServer(t)
	p, err := s.st.SaveProvider(store.Provider{
		Name: "hb-nomodel", Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true, Meta: map[string]string{"access_token": "tok"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	if _, herr := s.wbSendHeartbeat(context.Background(), p); herr == nil {
		t.Fatalf("没有模型时应报错而不是瞎发")
	}
	got, _ := s.st.GetProvider(p.ID)
	if relay.WBIsRestricted(got) {
		t.Fatalf("缺模型不是账号问题，不该标受限")
	}
}
