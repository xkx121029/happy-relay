package minimax

import (
	"testing"

	"happy-relay/internal/account/channel"
)

// 回归：2026-12-05 事故。用户渠道 base_url 带了 API 路径
// （https://agent.minimax.cn/mavis/api/v1/llm/v1），accountFromProvider 会把
// base_url[0] 整个塞进 Options["host"]，老实现直接拼 epModels 导致路径叠加，
// 打进 MiniMax 开放平台路由 → 50115 direct_route_not_configured。
// host() 必须剥到 scheme://域名。
func TestHostStripsAPIPath(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://agent.minimax.cn/mavis/api/v1/llm/v1", "https://agent.minimax.cn"},
		{"https://agent.minimax.cn", "https://agent.minimax.cn"},
		{"https://agent.minimax.cn/", "https://agent.minimax.cn"},
		{"", defaultHost},
	}
	for _, c := range cases {
		acc := &channel.Account{Options: map[string]string{}}
		if c.in != "" {
			acc.Options["host"] = c.in
		}
		if got := host(acc); got != c.want {
			t.Errorf("host(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
