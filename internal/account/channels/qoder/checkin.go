package qoder

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "qoder" }

// Checkin 复刻 mo209：COSY 签名（flags=10）。先 GET
// /sash/api/v1/me/campaigns 找 CLAIMABLE 活动，再 POST /{id}/claim body={}。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	listURL := authHost(acc) + "/sash/api/v1/me/campaigns"
	h := sign(acc, listURL, "", "", false, "application/json")
	h["cosy-clienttype"] = "10"
	_, data, err := httpx.Do(ctx, http.MethodGet, listURL, h, nil)
	if err != nil {
		return nil, err
	}
	var root struct {
		Campaigns []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"campaigns"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if len(root.Campaigns) == 0 {
		return nil, fmt.Errorf("签到状态获取失败：响应缺少 campaigns 数组")
	}
	// 找一个可领取的活动。
	claimID := ""
	allClaimed := true
	for _, c := range root.Campaigns {
		switch c.Status {
		case "CLAIMABLE", "CLAIM_BENEFIT":
			claimID = c.ID
			allClaimed = false
		case "CLAIMED", "SAME_PERSON_ALREADY_CLAIMED", "BLOCKED", "CONFIRMED", "CONSUMED":
			// 已领/不可领
		default:
			allClaimed = false
			if claimID == "" {
				claimID = c.ID
			}
		}
	}
	if claimID == "" || allClaimed {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到或无可领活动"}, nil
	}
	claimURL := authHost(acc) + "/sash/api/v1/me/campaigns/" + claimID + "/claim"
	ch := sign(acc, claimURL, "{}", "", false, "application/json")
	ch["cosy-clienttype"] = "10"
	_, data, err = httpx.Do(ctx, http.MethodPost, claimURL, ch, []byte("{}"))
	if err != nil {
		return nil, err
	}
	var claimResp struct {
		Code int    `json:"code"`
		Msg  string `json:"message"`
	}
	_ = json.Unmarshal(data, &claimResp)
	if claimResp.Code != 0 {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "领取返回：" + firstNonEmpty(claimResp.Msg, "", string(data[:minQ(len(data), 120)]))}, nil
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Detail: "签到成功"}, nil
}

func minQ(a, b int) int {
	if a < b {
		return a
	}
	return b
}
