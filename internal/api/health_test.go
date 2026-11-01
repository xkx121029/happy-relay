package api

import (
	"testing"

	"happy-relay/internal/store"
)

// TestShouldProbeProvider 锁住「哪些渠道进巡检」的判定。
//
// 背景：巡检原先只看 APIKeys，WorkBuddy 官方渠道的令牌存在渠道 Meta 里，
// 于是它们永远被跳过 —— 首页的渠道健康速览、上游画像里都看不到这些渠道，
// 面板像是「漏了一整类上游」。
func TestShouldProbeProvider(t *testing.T) {
	cases := []struct {
		name string
		p    store.Provider
		want bool
	}{
		{
			name: "普通渠道有密钥 → 巡检",
			p:    store.Provider{Kind: store.KindOpenAI, APIKeys: []string{"sk-x"}},
			want: true,
		},
		{
			name: "普通渠道无密钥 → 跳过（必然 401）",
			p:    store.Provider{Kind: store.KindOpenAI},
			want: false,
		},
		{
			name: "WorkBuddy 已授权（令牌在 Meta）→ 巡检",
			p: store.Provider{
				Kind: store.KindWorkBuddy,
				Meta: map[string]string{"access_token": "tok-123"},
			},
			want: true,
		},
		{
			name: "WorkBuddy 令牌只有空白 → 跳过",
			p: store.Provider{
				Kind: store.KindWorkBuddy,
				Meta: map[string]string{"access_token": "   "},
			},
			want: false,
		},
		{
			name: "WorkBuddy 无 Meta → 跳过",
			p:    store.Provider{Kind: store.KindWorkBuddy},
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := shouldProbeProvider(c.p); got != c.want {
				t.Fatalf("shouldProbeProvider() = %v，期望 %v", got, c.want)
			}
		})
	}
}
