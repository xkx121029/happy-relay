package api

import (
	"testing"
	"time"
)

func TestParseHM(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"23:00", 23*60 + 0, true},
		{"07:30", 7*60 + 30, true},
		{"0:00", 0, true},
		{"24:00", 0, false},
		{"12:60", 0, false},
		{"abc", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := parseHM(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseHM(%q) = %d,%v want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestQuietNow(t *testing.T) {
	mk := func(h, m int) time.Time { return time.Date(2026, 10, 31, h, m, 0, 0, time.Local) }
	// 未启用
	if quietNow("", "", mk(12, 0)) {
		t.Error("empty start/end should disable quiet hours")
	}
	// 同日窗口 12:00-14:00
	if !quietNow("12:00", "14:00", mk(13, 0)) {
		t.Error("13:00 should be inside 12:00-14:00")
	}
	if quietNow("12:00", "14:00", mk(15, 0)) {
		t.Error("15:00 should be outside 12:00-14:00")
	}
	if quietNow("12:00", "14:00", mk(12, 0)) == false {
		t.Error("12:00 should be inside (inclusive start)")
	}
	// 跨零点 23:00-07:30
	if !quietNow("23:00", "07:30", mk(23, 30)) {
		t.Error("23:30 should be inside 23:00-07:30")
	}
	if !quietNow("23:00", "07:30", mk(2, 0)) {
		t.Error("02:00 should be inside 23:00-07:30")
	}
	if quietNow("23:00", "07:30", mk(12, 0)) {
		t.Error("12:00 should be outside 23:00-07:30")
	}
	// 非法格式视为未启用
	if quietNow("bad", "07:30", mk(2, 0)) {
		t.Error("invalid start should disable quiet hours")
	}
}

// 新错误签名：第一次出现返回 true，重复出现返回 false；容量淘汰不 panic。
func TestNoteNewError(t *testing.T) {
	s := &Server{}
	if !s.noteNewError("scope-a", "上游返回 500: system exception") {
		t.Fatal("first occurrence should be new")
	}
	if s.noteNewError("scope-a", "上游返回 500: system exception") {
		t.Fatal("second occurrence should NOT be new")
	}
	// 同错误不同 scope 视为新签名
	if !s.noteNewError("scope-b", "上游返回 500: system exception") {
		t.Fatal("same error under different scope should be new")
	}
	// 空详情不算
	if s.noteNewError("scope-c", "  \n  ") {
		t.Fatal("empty detail should be ignored")
	}
	// 容量淘汰
	for i := 0; i < errSeenMax+10; i++ {
		s.noteNewError("s", "err line")
	}
	if len(s.errSeenKeys) > errSeenMax {
		t.Fatalf("signature set should be capped at %d, got %d", errSeenMax, len(s.errSeenKeys))
	}
}

func TestToNotifyActions(t *testing.T) {
	out := toNotifyActions([]notifyAction{{Text: "面板", URL: "http://x"}, {Text: "", URL: ""}})
	if len(out) != 2 || out[0].Text != "面板" {
		t.Fatalf("unexpected conversion: %+v", out)
	}
}

func TestSparkline(t *testing.T) {
	if got := sparkline(nil); got != "—" {
		t.Fatalf("empty vals should render dash, got %q", got)
	}
	if got := sparkline([]int64{0, 0, 0}); got != "▁▁▁" {
		t.Fatalf("all-zero should be flat baseline, got %q", got)
	}
	got := sparkline([]int64{10, 20, 40, 80, 40, 20, 10})
	want := "▂▃▄▇▄▃▂"
	if got != want {
		t.Fatalf("sparkline = %q want %q", got, want)
	}
}

func TestFailColor(t *testing.T) {
	cases := []struct {
		failed, total int64
		want          string
	}{
		{0, 100, "green"},
		{1, 100, "grey"},
		{2, 100, "orange"},
		{6, 100, "red"},
		{0, 0, "grey"},
	}
	for _, c := range cases {
		if got := failColor(c.failed, c.total); got != c.want {
			t.Errorf("failColor(%d,%d) = %s want %s", c.failed, c.total, got, c.want)
		}
	}
}
