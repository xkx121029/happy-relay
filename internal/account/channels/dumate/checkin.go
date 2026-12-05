package dumate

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

func (*checkiner) Channel() string { return "dumate" }

// Checkin 复刻 mo209：Cookie 鉴权。先查 loginBonusInfo（hasIssued），未签则
// POST loginBonus，再回查确认（到账=回查 totalPoints 差）。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.Cookie == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	info, err := bonusInfo(ctx, acc)
	if err != nil {
		return nil, err
	}
	if info.HasIssued {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到"}, nil
	}
	before := info.TotalPoints
	_, data, err := httpx.Do(ctx, http.MethodPost, authHost(acc)+"/api/dumate/points/loginBonus", cookieHeaders(acc), []byte("{}"))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Code    int   `json:"code"`
		Success *bool `json:"success"`
	}
	_ = json.Unmarshal(data, &resp)
	if resp.Code != 0 || (resp.Success != nil && !*resp.Success) {
		return nil, fmt.Errorf("签到失败：%s", string(data[:min(len(data), 160)]))
	}
	after, err := bonusInfo(ctx, acc)
	if err != nil {
		return &channel.CheckinResult{Status: channel.CheckinOK, Detail: "签到已提交，回查失败"}, nil
	}
	if !after.HasIssued {
		return nil, fmt.Errorf("签到已提交，但上游状态未变更")
	}
	gain := after.TotalPoints - before
	if gain < 0 {
		gain = 0
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Points: gain, Detail: fmt.Sprintf("到账积分 %.0f", gain)}, nil
}

type bonus struct {
	HasIssued   bool    `json:"hasIssued"`
	TotalPoints float64 `json:"totalPoints"`
}

func bonusInfo(ctx context.Context, acc *channel.Account) (*bonus, error) {
	_, data, err := httpx.Do(ctx, http.MethodGet, authHost(acc)+"/api/dumate/points/loginBonusInfo", cookieHeaders(acc), nil)
	if err != nil {
		return nil, err
	}
	var b bonus
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("积分状态响应异常：%w", err)
	}
	return &b, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
