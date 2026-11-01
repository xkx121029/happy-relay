package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbrename_test.go — 验证改名的排期、执行、失败重试与放弃。
//
// 改名是唯一一个会**写上游账号资料**的动作，所以这里每一条都要覆盖到
// 「失败会怎样」：一次网络抖动不能让号被永久放弃，也不能每 5 分钟重试到
// 把上游打烦。

// wbRenameFixture 造一个「已导入、排了改名」的渠道，并挂上假改名实现。
func wbRenameFixture(t *testing.T, meta map[string]string) (*Server, store.Provider, *[]string) {
	t.Helper()
	s := newTestServer(t)
	if meta == nil {
		meta = map[string]string{}
	}
	if meta["nickname"] == "" {
		meta["nickname"] = "974****3"
	}
	p := newHBProvider(t, s, "wb-rename", meta)

	var got []string
	s.wbRename = func(ctx context.Context, pp store.Provider, name string) error {
		got = append(got, name)
		return nil
	}
	return s, p, &got
}

// TestWBRenameRoundDue：到点就改，改完清排期、记原名与时间。
func TestWBRenameRoundDue(t *testing.T) {
	s, p, got := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
	})

	s.wbRenameRound(context.Background())

	if len(*got) != 1 {
		t.Fatalf("应改名 1 次，实际 %d 次（%v）", len(*got), *got)
	}
	if strings.TrimSpace((*got)[0]) == "" {
		t.Fatal("新昵称不能为空")
	}

	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		t.Fatalf("读回渠道失败：%v", err)
	}
	if fresh.Meta["nickname"] != (*got)[0] {
		t.Errorf("meta.nickname 未更新：%q != %q", fresh.Meta["nickname"], (*got)[0])
	}
	if fresh.Meta[relay.MetaNicknamePrev] != "974****3" {
		t.Errorf("应记下原名 974****3，实际 %q", fresh.Meta[relay.MetaNicknamePrev])
	}
	if fresh.Meta[relay.MetaRenamedAt] == "" {
		t.Error("应记录改名时间")
	}
	if fresh.Meta[relay.MetaRenameNext] != "" {
		t.Error("改名成功后必须清掉排期，否则每 5 分钟改一次")
	}
	if fresh.Meta[relay.MetaNicknameIsAuto] != "1" {
		t.Error("应标记昵称由系统生成")
	}
}

// TestWBRenameRoundNotDue：没到点不能动。
func TestWBRenameRoundNotDue(t *testing.T) {
	s, _, got := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	s.wbRenameRound(context.Background())
	if len(*got) != 0 {
		t.Fatalf("未到点不该改名，实际改了 %d 次", len(*got))
	}
}

// TestWBRenameRoundNoSchedule：没排期（= 已改过或没要求）必须完全不动。
func TestWBRenameRoundNoSchedule(t *testing.T) {
	s, _, got := wbRenameFixture(t, nil)
	s.wbRenameRound(context.Background())
	if len(*got) != 0 {
		t.Fatalf("无排期不该改名，实际改了 %d 次", len(*got))
	}
}

// TestWBRenameRoundOff：显式关闭的账号跳过，即使排期已过。
func TestWBRenameRoundOff(t *testing.T) {
	s, _, got := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(-time.Hour).Format(time.RFC3339),
		relay.MetaRenameOff:  "1",
	})
	s.wbRenameRound(context.Background())
	if len(*got) != 0 {
		t.Fatalf("已关闭的账号不该改名，实际改了 %d 次", len(*got))
	}
}

// TestWBRenameRoundBadSchedule：排期写坏时直接清掉，不进入无限重试。
func TestWBRenameRoundBadSchedule(t *testing.T) {
	s, p, got := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: "不是时间",
	})
	s.wbRenameRound(context.Background())
	if len(*got) != 0 {
		t.Fatal("排期非法时不该改名")
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta[relay.MetaRenameNext] != "" {
		t.Error("非法排期应被清掉，否则每轮都会解析失败重来")
	}
}

// TestWBRenameFailureReschedules：失败一次是网络抖动，推到 2 小时后重试。
func TestWBRenameFailureReschedules(t *testing.T) {
	s, p, _ := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
	})
	s.wbRename = func(ctx context.Context, pp store.Provider, name string) error {
		return errors.New("connection reset by peer")
	}

	s.wbRenameRound(context.Background())

	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta[relay.MetaRenameTry] != "1" {
		t.Errorf("失败计数应为 1，实际 %q", fresh.Meta[relay.MetaRenameTry])
	}
	if !strings.Contains(fresh.Meta[relay.MetaRenameErr], "connection reset") {
		t.Errorf("应记录失败原因，实际 %q", fresh.Meta[relay.MetaRenameErr])
	}
	next, err := time.Parse(time.RFC3339, fresh.Meta[relay.MetaRenameNext])
	if err != nil {
		t.Fatalf("应重排下一次时间，实际 %q", fresh.Meta[relay.MetaRenameNext])
	}
	if d := time.Until(next); d < 90*time.Minute {
		t.Errorf("重试间隔应约 2 小时，实际 %v", d)
	}
	// 原名不能被覆盖
	if fresh.Meta["nickname"] != "974****3" {
		t.Errorf("改名失败时昵称不该变，实际 %q", fresh.Meta["nickname"])
	}
}

// TestWBRenameGivesUpAfterThree：连续失败 3 次就放弃，避免长期无效重试。
func TestWBRenameGivesUpAfterThree(t *testing.T) {
	s, p, _ := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		relay.MetaRenameTry:  "2",
	})
	s.wbRename = func(ctx context.Context, pp store.Provider, name string) error {
		return errors.New("401 unauthorized")
	}

	s.wbRenameRound(context.Background())

	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta[relay.MetaRenameOff] != "1" {
		t.Error("第 3 次失败后应关闭自动改名")
	}
	if fresh.Meta[relay.MetaRenameNext] != "" {
		t.Error("放弃后应清掉排期")
	}
}

// TestWBRenameSkipsNonWorkBuddy：别的渠道类型不该被改名逻辑碰到。
func TestWBRenameSkipsNonWorkBuddy(t *testing.T) {
	s := newTestServer(t)
	_, err := s.st.SaveProvider(store.Provider{
		Name: "openai-x", Kind: "openai", Enabled: true,
		Meta: map[string]string{
			relay.MetaRenameNext: time.Now().Add(-time.Hour).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	called := 0
	s.wbRename = func(ctx context.Context, pp store.Provider, name string) error {
		called++
		return nil
	}
	s.wbRenameRound(context.Background())
	if called != 0 {
		t.Fatalf("非 workbuddy 渠道不该改名，实际调用 %d 次", called)
	}
}

// TestWBDoRenameExplicitName：手动指定名字时直接用，不再随机生成。
func TestWBDoRenameExplicitName(t *testing.T) {
	s, p, got := wbRenameFixture(t, nil)
	if _, err := s.wbDoRename(context.Background(), p, "苏晚舟"); err != nil {
		t.Fatalf("改名失败：%v", err)
	}
	if len(*got) != 1 || (*got)[0] != "苏晚舟" {
		t.Fatalf("应用指定昵称，实际 %v", *got)
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["nickname"] != "苏晚舟" {
		t.Errorf("落库昵称不符：%q", fresh.Meta["nickname"])
	}
}

// TestWBStaggerPlanSpreads：批量错峰必须单调递增且量级合理，
// 这是「分别随机等待时间」的核心——整批号不能挤在同一分钟动作。
func TestWBStaggerPlanSpreads(t *testing.T) {
	pl := wbNewStaggerPlan(10)
	if len(pl.rename) != 10 || len(pl.active) != 10 {
		t.Fatalf("计划长度不符：%d / %d", len(pl.rename), len(pl.active))
	}
	prevRename, prevActive := time.Duration(0), time.Duration(0)
	for i := 0; i < 10; i++ {
		r, a := pl.For(i)
		if r < 5*time.Minute {
			t.Errorf("第 %d 个号改名延迟过短：%v（会让改名看起来是脚本行为）", i, r)
		}
		if a < 30*time.Minute {
			t.Errorf("第 %d 个号首次活跃过短：%v", i, a)
		}
		if i > 0 && r <= prevRename {
			t.Errorf("第 %d 个号的改名延迟未单调递增：%v <= %v", i, r, prevRename)
		}
		if i > 0 && a <= prevActive {
			t.Errorf("第 %d 个号的活跃延迟未单调递增：%v <= %v", i, a, prevActive)
		}
		prevRename, prevActive = r, a
	}
	// 整批要真的散开：最末一个号至少比第一个晚半小时（否则错峰没意义）
	first, _ := pl.For(0)
	last9, _ := pl.For(9)
	if last9-first < 30*time.Minute {
		t.Errorf("整批改名时间跨度太小：首 %v 末 %v", first, last9)
	}
}

// TestWBStaggerPlanNilSafe：单条导入没有 plan，For 仍要给合理的随机延迟。
func TestWBStaggerPlanNilSafe(t *testing.T) {
	var pl *wbStaggerPlan
	r, a := pl.For(0)
	if r < 5*time.Minute || a < 30*time.Minute {
		t.Fatalf("nil plan 应返回默认随机延迟，实际 %v / %v", r, a)
	}
	// 越界也走默认，不能 panic
	if _, a2 := pl.For(99); a2 < 30*time.Minute {
		t.Fatalf("越界应回退默认值，实际 %v", a2)
	}
}

// TestHandleWBRenameNow：手动改名接口返回新昵称。
func TestHandleWBRenameNow(t *testing.T) {
	s, p, _ := wbRenameFixture(t, nil)
	req := httptest.NewRequest("POST", "/api/providers/"+strconv.FormatInt(p.ID, 10)+"/wb-rename",
		strings.NewReader(`{"action":"now"}`))
	w := httptest.NewRecorder()
	// pathID 依赖 mux 的 {id}，这里直接构造带 PathValue 的请求。
	req.SetPathValue("id", strconv.FormatInt(p.ID, 10))
	s.handleWBRename(w, req)

	if w.Code != 200 {
		t.Fatalf("应返回 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var resp struct {
		OK       bool   `json:"ok"`
		Nickname string `json:"nickname"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON：%v", err)
	}
	if !resp.OK || resp.Nickname == "" {
		t.Fatalf("改名结果不符：%+v", resp)
	}
}

// TestHandleWBRenameOff：关掉自动改名后，排期被清空。
func TestHandleWBRenameOff(t *testing.T) {
	s, p, _ := wbRenameFixture(t, map[string]string{
		relay.MetaRenameNext: time.Now().Add(time.Hour).Format(time.RFC3339),
	})
	req := httptest.NewRequest("POST", "/x", strings.NewReader(`{"action":"off"}`))
	req.SetPathValue("id", strconv.FormatInt(p.ID, 10))
	w := httptest.NewRecorder()
	s.handleWBRename(w, req)

	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta[relay.MetaRenameOff] != "1" {
		t.Error("应写入 rename_off")
	}
	if fresh.Meta[relay.MetaRenameNext] != "" {
		t.Error("关闭后应清掉排期")
	}
}

// TestHandleWBRenameRejectsNonWB：非 workbuddy 渠道直拒绝。
func TestHandleWBRenameRejectsNonWB(t *testing.T) {
	s := newTestServer(t)
	p, _ := s.st.SaveProvider(store.Provider{Name: "oai", Kind: "openai", Enabled: true})
	req := httptest.NewRequest("POST", "/x", strings.NewReader(`{"action":"now"}`))
	req.SetPathValue("id", strconv.FormatInt(p.ID, 10))
	w := httptest.NewRecorder()
	s.handleWBRename(w, req)
	if w.Code != 400 {
		t.Fatalf("应返回 400，实际 %d", w.Code)
	}
}

// TestWBAccountsExposeRename：概览接口要带上改名状态，前端才能显示「已改名/待改名」。
func TestWBAccountsExposeRename(t *testing.T) {
	s := newTestServer(t)
	newHBProvider(t, s, "wb-r", map[string]string{
		"nickname":              "林予安",
		relay.MetaRenamedAt:     time.Now().Add(-2 * time.Hour).Format(time.RFC3339),
		relay.MetaNicknamePrev:  "974****3",
		relay.MetaNicknameIsAuto: "1",
	})
	got := callWBAccounts(t, s)
	a, ok := got["wb-r"]
	if !ok {
		t.Fatal("没返回该账号")
	}
	if a.Nickname != "林予安" || !a.NicknameAuto {
		t.Errorf("昵称/自动标记不符：%q %v", a.Nickname, a.NicknameAuto)
	}
	if a.NicknamePrev != "974****3" {
		t.Errorf("原名不符：%q", a.NicknamePrev)
	}
	if a.RenamedAt == "" {
		t.Error("应返回改名时间")
	}
	if a.RenameOn {
		t.Error("已改完的账号不该还标着「待改名」")
	}
}

// TestWBAccountsExposeRenamePending：排期中且未执行时 RenameOn=true。
func TestWBAccountsExposeRenamePending(t *testing.T) {
	s := newTestServer(t)
	newHBProvider(t, s, "wb-p", map[string]string{
		"nickname":           "974****3",
		relay.MetaRenameNext: time.Now().Add(20 * time.Minute).Format(time.RFC3339),
	})
	got := callWBAccounts(t, s)
	a := got["wb-p"]
	if !a.RenameOn {
		t.Error("排期中的账号应标 rename_on")
	}
	if a.RenameNext == "" {
		t.Error("应返回排期时间，前端要显示「N 分钟后改名」")
	}
}
