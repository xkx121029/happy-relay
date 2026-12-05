package loomy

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

func (*checkiner) Channel() string { return "loomy" }

// Checkin 复刻 mo209：POST {HOST}/points/first-login body={}，
// token 头（非 Authorization），响应 code 必须 "000000"。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	h := map[string]string{
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"token":         acc.GetToken(),
		"User-Agent":    uaValue,
		"loomy-version": loomyVersion,
	}
	url := host(acc) + acc.Conf("epCheckin", "/points/first-login")
	_, data, err := httpx.Do(ctx, http.MethodPost, url, h, []byte("{}"))
	if err != nil {
		return nil, fmt.Errorf("签到请求失败：%w", err)
	}
	var root struct {
		Code string `json:"code"`
		Desc string `json:"desc"`
		Data struct {
			DailyQuota       float64 `json:"dailyQuota"`
			DailyBalance     float64 `json:"dailyBalance"`
			DailyConsumed    float64 `json:"dailyConsumed"`
			AlreadyProcessed bool    `json:"alreadyProcessed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("签到响应不是 JSON：%w", err)
	}
	if root.Code != "000000" {
		return nil, fmt.Errorf("签到失败：%s", nonEmpty(root.Desc, "code="+root.Code))
	}
	if root.Data.AlreadyProcessed {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已领取"}, nil
	}
	return &channel.CheckinResult{
		Status: channel.CheckinOK,
		Points: root.Data.DailyQuota - root.Data.DailyConsumed,
		Detail: fmt.Sprintf("到账积分 %.0f", root.Data.DailyQuota-root.Data.DailyConsumed),
	}, nil
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
