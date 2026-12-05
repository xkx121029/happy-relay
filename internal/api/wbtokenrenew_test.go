package api

import (
	"strconv"
	"testing"
	"time"

	"happy-relay/internal/store"
)

// wbTokenRenewDue 是「这一轮要不要刷」的唯一判据。它把「重启就全量强刷」
// 改成了「临期才刷」，是令牌被上游判 revoked 的核心修复点，必须有回归。
func TestWBTokenRenewDue(t *testing.T) {
	now := time.Now()
	exp := func(d time.Duration) string {
		return strconv.FormatInt(now.Add(d).Unix(), 10)
	}
	mk := func(v string) store.Provider {
		return store.Provider{Kind: store.KindWorkBuddy, Meta: map[string]string{"expires_at": v}}
	}
	lead := 5 * 24 * time.Hour

	cases := []struct {
		name string
		p    store.Provider
		want bool
	}{
		{"缺少 expires_at 时补一次寿命", mk(""), true},
		{"脏值当作缺失处理", mk("not-a-number"), true},
		{"零值当作缺失处理", mk("0"), true},
		{"剩余 10 天不动它", mk(exp(10 * 24 * time.Hour)), false},
		{"剩余 6 天仍不动它", mk(exp(6 * 24 * time.Hour)), false},
		{"剩余 5 天进入窗口", mk(exp(5 * 24 * time.Hour)), true},
		{"剩余 3 天必须刷", mk(exp(3 * 24 * time.Hour)), true},
		{"已经过期必须刷", mk(exp(-time.Hour)), true},
	}
	for _, c := range cases {
		if got := wbTokenRenewDue(c.p, lead); got != c.want {
			t.Fatalf("%s: wbTokenRenewDue=%v want %v", c.name, got, c.want)
		}
	}
}

func TestWBTokenRenewLeadEnv(t *testing.T) {
	if got := wbTokenRenewLead(); got != time.Duration(wbTokenRenewLeadDays)*24*time.Hour {
		t.Fatalf("默认提前量 = %v", got)
	}
	t.Setenv("WB_TOKEN_RENEW_LEAD_DAYS", "7")
	if got := wbTokenRenewLead(); got != 7*24*time.Hour {
		t.Fatalf("环境变量覆盖后 = %v", got)
	}
	// 越界值回落默认，避免 0 天 / 几十天的荒谬配置把续期关掉或刷爆。
	t.Setenv("WB_TOKEN_RENEW_LEAD_DAYS", "0")
	if got := wbTokenRenewLead(); got != time.Duration(wbTokenRenewLeadDays)*24*time.Hour {
		t.Fatalf("越界值应回落默认，got %v", got)
	}
}

// 失效渠道的后台任务每轮都会失败一次，告警必须节流；正常渠道一律放行。
func TestWBShouldLogThrottle(t *testing.T) {
	healthy := store.Provider{ID: 900001, Meta: map[string]string{}}
	if !wbShouldLog(healthy) {
		t.Fatal("正常渠道不该被节流")
	}
	if !wbShouldLog(healthy) {
		t.Fatal("正常渠道连续输出不该被节流")
	}

	invalid := store.Provider{ID: 900002, Meta: map[string]string{"auth_invalid": "1"}}
	if !wbShouldLog(invalid) {
		t.Fatal("失效渠道第一次告警应放行")
	}
	if wbShouldLog(invalid) {
		t.Fatal("失效渠道的重复告警应被节流")
	}
	// 不同渠道互不影响。
	other := store.Provider{ID: 900003, Meta: map[string]string{"auth_invalid": "1"}}
	if !wbShouldLog(other) {
		t.Fatal("节流应按渠道独立计算")
	}
}
