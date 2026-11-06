package relay

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"happy-relay/internal/store"
)

func TestWBIsRefreshRevoked(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"上游原文 revoked", errors.New("上游返回 401：12153:refresh token failed:idsvc token: invalid_grant: refresh token revoked (http 401)"), true},
		{"包装后的判死消息", errors.New("workbuddy refresh token 已作废，请在渠道面板重新完成网页 CLI 授权：invalid_grant"), true},
		{"refresh token 过期", errors.New("refresh token expired"), true},
		{"网络抖动不能误判", errors.New("Post \"https://example.com\": dial tcp: i/o timeout"), false},
		{"5xx 不能误判", errors.New("上游返回 502：bad gateway"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := WBIsRefreshRevoked(c.err); got != c.want {
				t.Fatalf("WBIsRefreshRevoked(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// 已标记作废的渠道必须原地短路：既不能返回可用令牌，也不能真去打上游。
// 这里 st=nil 且没有 mock 上游，一旦短路失效测试就会因外呼失败而暴露。
func TestWBEnsureTokenShortCircuitsInvalid(t *testing.T) {
	p := store.Provider{
		Name: "wb-invalid",
		Kind: store.KindWorkBuddy,
		Meta: map[string]string{
			"access_token":       "old-access",
			"refresh_token":      "old-refresh",
			MetaWBAuthInvalid:    "1",
			MetaWBAuthInvalidWhy: "invalid_grant: refresh token revoked",
		},
	}
	_, err := WBEnsureToken(context.Background(), nil, p, false)
	if err == nil {
		t.Fatal("已作废渠道应返回错误，不能当作令牌可用")
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusUnauthorized {
		t.Fatalf("期望 401 鉴权错误，实际 %v", err)
	}

	// force=true 同样要短路（401 重试路径也会走到这里）。
	_, err = WBEnsureToken(context.Background(), nil, p, true)
	if err == nil {
		t.Fatal("force 刷新也不该绕过作废熔断")
	}
}
