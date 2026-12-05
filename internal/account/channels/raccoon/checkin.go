package raccoon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "raccoon" }

// Checkin 复刻 mo209/m380：Cookie+Bearer 鉴权。先查 setting_info 的
// point_grant_popups（source=daily 表示今日已到账），否则 POST
// /api/web/desktop/v1/login/points/grant 领取。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" && acc.Cookie == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	// 先查今日是否已到账。
	granted, pts, err := todayGranted(ctx, acc)
	if err != nil {
		return nil, err
	}
	if granted {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Points: pts, Detail: "今日网页登录积分已到账"}, nil
	}
	h := authHeaders(acc)
	h["X-Client-Platform"] = acc.Conf("checkinPlatform", "desktop-windows")
	h["User-Agent"] = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/142.0.0.0 Safari/537.36"
	u := host(acc) + acc.Conf("epCheckin", "/api/web/desktop/v1/login/points/grant")
	_, data, err := httpx.Do(ctx, http.MethodPost, u, h, []byte(""))
	if err != nil {
		return nil, err
	}
	var root struct {
		Code int `json:"code"`
		Data struct {
			Granted bool `json:"granted"`
			Popup   struct {
				Points float64 `json:"points"`
			} `json:"popup"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("签到失败：%s", string(data[:minI(len(data), 160)]))
	}
	if !root.Data.Granted {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "上游未发放（今日可能已领）"}, nil
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Points: root.Data.Popup.Points, Detail: fmt.Sprintf("到账积分 %.0f", root.Data.Popup.Points)}, nil
}

func todayGranted(ctx context.Context, acc *channel.Account) (bool, float64, error) {
	h := authHeaders(acc)
	h["User-Agent"] = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/142.0.0.0 Safari/537.36"
	h["Referer"] = host(acc) + "/work/home"
	u := host(acc) + "/api/web/office/v3/setting_info"
	_, data, err := httpx.Do(ctx, http.MethodGet, u, h, nil)
	if err != nil {
		return false, 0, err
	}
	var root struct {
		Code int `json:"code"`
		Data struct {
			Popups []struct {
				Source string  `json:"source"`
				Points float64 `json:"points"`
			} `json:"point_grant_popups"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return false, 0, err
	}
	if root.Code != 0 {
		return false, 0, fmt.Errorf("查询签到状态失败 code=%d", root.Code)
	}
	_ = time.Now() // 保留时间语义（签到按天判定由调度层负责）
	for _, p := range root.Data.Popups {
		if p.Source == "daily" {
			return true, p.Points, nil
		}
	}
	return false, 0, nil
}

func minI(a, b int) int {
	if a < b {
		return a
	}
	return b
}
