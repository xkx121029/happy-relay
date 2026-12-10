package minimax

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/util"
)

// cloudSig 复刻网页版（agent.minimax.cn prod-web-sh-0.1.304 chunk 94461）拦截器：
// x-signature = md5(时间戳秒 + "I*7Cf%WZ#S&%1RlZJ&C2" + body)，body 为空串或 JSON 文本。
// minimax-cloud 网关要求该头存在，缺失回 {"error":"invalid signature"}（HTTP 400）。
func cloudSig(ts int64, body string) string {
	secret := "I*7Cf%WZ#S&%1RlZJ&C2"
	sum := md5.Sum([]byte(fmt.Sprintf("%d%s%s", ts, secret, body)))
	return hex.EncodeToString(sum[:])
}

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "minimax" }

// Checkin 复刻网页版契约：POST /minimax-cloud/api/v1/signin/claim?timezone_id=…，
// Bearer + Mavis 头 + x-timestamp/x-signature（minimax-cloud 网关校验，缺失报
// {"error":"invalid signature"}；/mavis 域不需要），body={}。
// claim_result: 1=成功 2=今日已签；**首次签成时无 claim_result 字段**（只有 points+panel）。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	// 官方客户端发 TimeZone.getDefault().getID()（中国设备即 Asia/Shanghai）。
	// 容器时区常是 UTC/Local，上游对未知时区会静默返回空 data（无 claim_result）。
	tzName := acc.Conf("timezone", "Asia/Shanghai")
	tz := url.QueryEscape(tzName)
	u := host(acc) + acc.Conf("epCheckin", "/minimax-cloud/api/v1/signin/claim") + "?timezone_id=" + tz
	h := mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxCode")
	h["Authorization"] = "Bearer " + acc.GetToken()
	h["Content-Type"] = "application/json"
	h["Accept"] = "application/json"
	const body = "{}"
	ts := util.NowMillis() / 1000
	h["x-timestamp"] = strconv.FormatInt(ts, 10)
	h["x-signature"] = cloudSig(ts, body)
	_, data, err := httpx.Do(ctx, http.MethodPost, u, h, []byte(body))
	if err != nil {
		return nil, err
	}
	var root struct {
		BaseResp struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
		GatewayError string `json:"error"`
		Data         struct {
			ClaimResult int     `json:"claim_result"`
			Points      float64 `json:"points"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	// 网关级拒绝（签名缺失/无效等）是 {"error":"..."} 形状，直接透传。
	if root.GatewayError != "" {
		return nil, &channel.Error{Status: http.StatusBadGateway, Message: "网关拒绝: " + root.GatewayError}
	}
	if root.BaseResp.StatusCode != 0 {
		return nil, &channel.Error{Status: http.StatusBadGateway, Message: root.BaseResp.StatusMsg}
	}
	switch {
	case root.Data.ClaimResult == 1 || (root.Data.ClaimResult == 0 && root.Data.Points > 0):
		return &channel.CheckinResult{Status: channel.CheckinOK, Points: root.Data.Points, Detail: "签到成功"}, nil
	case root.Data.ClaimResult == 2:
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到"}, nil
	default:
		return nil, &channel.Error{Status: http.StatusBadGateway, Message: "签到响应缺少有效的 claim_result（原文 " + string(data[:min(len(data), 160)]) + "）"}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
