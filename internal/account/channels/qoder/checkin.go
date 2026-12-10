package qoder

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "qoder" }

// Checkin 复刻 rc.java mo216（官方 i=10：设备头 + Cosy-MachineToken，无 Bearer）。
// GET /sash/api/v1/me/campaigns 找可领活动，POST /{id}/claim body={}。
// campaigns 解析复刻 m1795：root.campaigns | root.data(数组) | data.campaigns。
// 2026-12-06 修正：之前误用 gateway 域的 COSY Bearer 签名头，上游回 TOKEN_INVALID
// ——/sash 系端点只认设备头（m1805），签名头是 /algo 系（gateway）专用的。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" && acc.RefreshToken == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	h := deviceHeaders(acc, 3, map[string]string{"cosy-clienttype": "10"}) // auth+cosy（官方 i=10 两者都带）
	listURL := authHost(acc) + "/sash/api/v1/me/campaigns"
	_, data, err := httpx.Do(ctx, http.MethodGet, listURL, h, nil)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("签到状态响应非 JSON：%s", rawSnippet(data, 200))
	}
	campaigns := pickCampaigns(root)
	if len(campaigns) == 0 {
		return nil, fmt.Errorf("签到状态获取失败：响应缺少 campaigns 数组；原文=%s", rawSnippet(data, 400))
	}
	// 找一个可领取的活动。
	claimID := ""
	allClaimed := true
	for _, c := range campaigns {
		status := jx.Str(c, "status")
		switch status {
		case "CLAIMABLE", "CLAIM_BENEFIT":
			claimID = jx.Str(c, "id")
			allClaimed = false
		case "CLAIMED", "SAME_PERSON_ALREADY_CLAIMED", "BLOCKED", "CONFIRMED", "CONSUMED":
			// 已领/不可领
		default:
			allClaimed = false
			if claimID == "" {
				claimID = jx.Str(c, "id")
			}
		}
	}
	if claimID == "" || allClaimed {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到或无可领活动"}, nil
	}
	claimURL := authHost(acc) + "/sash/api/v1/me/campaigns/" + claimID + "/claim"
	_, data, err = httpx.Do(ctx, http.MethodPost, claimURL, h, []byte("{}"))
	if err != nil {
		return nil, err
	}
	var claimResp struct {
		Code    int    `json:"code"`
		Msg     string `json:"message"`
		Status  string `json:"status"`
		Success bool   `json:"success"`
	}
	_ = json.Unmarshal(data, &claimResp)
	if claimResp.Code != 0 && !claimResp.Success && claimResp.Status != "OK" {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "领取返回：" + firstNonEmpty(claimResp.Msg, claimResp.Status, rawSnippet(data, 120))}, nil
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Detail: "签到成功"}, nil
}

// pickCampaigns 复刻 m1795：三处都可能放 campaigns。
func pickCampaigns(root map[string]any) []map[string]any {
	if arr := jx.Maps(root, "campaigns"); len(arr) > 0 {
		return arr
	}
	// root.data 是数组
	if arr, ok := root["data"].([]any); ok {
		out := make([]map[string]any, 0, len(arr))
		for _, it := range arr {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	// data.campaigns
	if d, ok := root["data"].(map[string]any); ok {
		if arr := jx.Maps(d, "campaigns"); len(arr) > 0 {
			return arr
		}
	}
	return nil
}

func rawSnippet(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n])
	}
	return string(b)
}
