package xfyun

import (
	"context"
	"encoding/json"
	"net/http"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "xfyun" }

// Checkin 复刻 mo209：Cookie 鉴权。GET /client-popups/pending 找
// DAILY_REWARD_DIALOG，有则 POST /client-popups/complete 领取（带 popupId/instanceKey）。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	cookie := cleanCookie(acc.Cookie)
	if cookie == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	h := cookieHeaders(acc, cookie)
	base := host(acc) + "/client-popups"
	_, data, err := httpx.Do(ctx, http.MethodGet, base+"/pending", h, nil)
	if err != nil {
		return nil, err
	}
	var pending struct {
		Data []struct {
			ComponentType string `json:"componentType"`
			PopupID       int    `json:"popupId"`
			InstanceKey   string `json:"instanceKey"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &pending); err != nil {
		return nil, err
	}
	var dialog *struct {
		PopupID     int    `json:"popupId"`
		InstanceKey string `json:"instanceKey"`
	}
	for i := range pending.Data {
		if pending.Data[i].ComponentType == "DAILY_REWARD_DIALOG" {
			dialog = &struct {
				PopupID     int    `json:"popupId"`
				InstanceKey string `json:"instanceKey"`
			}{pending.Data[i].PopupID, pending.Data[i].InstanceKey}
			break
		}
	}
	if dialog == nil {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日登录积分已领取"}, nil
	}
	body, _ := json.Marshal(map[string]any{"popupId": dialog.PopupID, "instanceKey": dialog.InstanceKey})
	_, data, err = httpx.Do(ctx, http.MethodPost, base+"/complete", h, body)
	if err != nil {
		return nil, err
	}
	var done struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(data, &done)
	if done.Code != 0 {
		text := string(data)
		if len(text) > 160 {
			text = text[:160]
		}
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "已领取或无需领取：" + text}, nil
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Detail: "每日奖励已领取"}, nil
}
