package minimax

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "minimax" }

// Checkin 复刻 mo209：POST /minimax-cloud/api/v1/signin/claim?timezone_id=…，
// Bearer + Mavis 头，body={}。claim_result: 1=成功 2=今日已签。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	tz := url.QueryEscape(time.Local.String())
	u := host(acc) + acc.Conf("epCheckin", "/minimax-cloud/api/v1/signin/claim") + "?timezone_id=" + tz
	h := mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxCode")
	h["Content-Type"] = "application/json"
	h["Accept"] = "application/json"
	_, data, err := httpx.Do(ctx, http.MethodPost, u, h, []byte("{}"))
	if err != nil {
		return nil, err
	}
	var root struct {
		BaseResp struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
		Data struct {
			ClaimResult int     `json:"claim_result"`
			Points      float64 `json:"points"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if root.BaseResp.StatusCode != 0 {
		return nil, &channel.Error{Status: http.StatusBadGateway, Message: root.BaseResp.StatusMsg}
	}
	switch root.Data.ClaimResult {
	case 1:
		return &channel.CheckinResult{Status: channel.CheckinOK, Points: root.Data.Points, Detail: "签到成功"}, nil
	case 2:
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到"}, nil
	default:
		return nil, &channel.Error{Status: http.StatusBadGateway, Message: "签到响应缺少有效的 claim_result"}
	}
}
