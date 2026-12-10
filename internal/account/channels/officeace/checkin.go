package officeace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/hwsign"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "officeace" }

// Checkin 复刻 l0.java 第1073行：POST {gateway}/v1/subscription/bonus/claim，
// V11-HMAC-SHA256 签名，header x-subscription-type=v2，body={}。
// 响应无 bonus_skus 视为已领取/无签到（与客户端一致）。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.AK == "" || acc.SK == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	host := strings.TrimRight(acc.Conf("host", defaultHost), "/")
	gw := acc.Gateway
	if gw == "" {
		gw = defaultGateway
	}
	rawURL := strings.TrimRight(gw, "/") + "/v1/subscription/bonus/claim"
	h := hwsign.V11(http.MethodPost, rawURL, map[string]string{
		"x-subscription-type": "v2",
	}, []byte("{}"), acc.AK, acc.SK, acc.ST, acc.ProjectID, "application/json;charset=utf8")
	_ = host // 网关地址可能与 host 不同，签到固定走网关域
	resp, data, err := httpx.Do(ctx, http.MethodPost, rawURL, h, []byte("{}"))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 「未订购套餐」是账号事实（该号没有可领奖励的套餐），不是故障——
		// 按无活动处理置 off，否则每 30 分钟撞一次 403 永远重试（2026-12-06）。
		body := string(data[:minO(len(data), 200)])
		if resp.StatusCode == http.StatusForbidden || strings.Contains(body, "未订购") {
			return &channel.CheckinResult{Status: channel.CheckinNoActivity, Detail: "该账号未订购套餐，无签到奖励"}, nil
		}
		return nil, fmt.Errorf("签到失败 HTTP %d：%s", resp.StatusCode, body)
	}
	var root struct {
		Code      int `json:"code"`
		BonusSKUS []struct {
			Amount float64 `json:"amount"`
		} `json:"bonus_skus"`
	}
	_ = json.Unmarshal(data, &root)
	if len(root.BonusSKUS) == 0 {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到或无签到奖励"}, nil
	}
	points := 0.0
	for _, s := range root.BonusSKUS {
		points += s.Amount
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Points: points, Detail: "签到成功"}, nil
}

func minO(a, b int) int {
	if a < b {
		return a
	}
	return b
}
