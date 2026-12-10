package raccoon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "raccoon" }

// rootHost 签到/积分端点都挂在根域，而聊天 base_url 可能带 /api/web/... 路径。
// 从 host option 里只取 scheme+host，避免拼出 /api/web/llm/v2/api/web/... 的 404。
func rootHost(acc *channel.Account) string {
	h := acc.Conf("host", defaultHost)
	if u, err := url.Parse(h); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	// 没有 scheme 时按域名切第一段路径。
	if i := strings.Index(h, "/api"); i > 0 {
		return strings.TrimRight(h[:i], "/")
	}
	return strings.TrimRight(h, "/")
}

// checkinHeaders 直接用 authHeaders（已含 Bearer/xhx_token 与 Cookie）。
// 上游签到要 Bearer token；只有 Cookie 没 token 的号会返回 AUTH_ACCESS_TOKEN_MISSING，
// 属于凭据不全，需要重新授权，代码侧无法凭空造 token。
func checkinHeaders(acc *channel.Account) map[string]string {
	return authHeaders(acc)
}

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
	h := checkinHeaders(acc)
	h["X-Client-Platform"] = acc.Conf("checkinPlatform", "desktop-windows")
	h["User-Agent"] = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/142.0.0.0 Safari/537.36"
	u := rootHost(acc) + acc.Conf("epCheckin", "/api/web/desktop/v1/login/points/grant")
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
	h := checkinHeaders(acc)
	h["User-Agent"] = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/142.0.0.0 Safari/537.36"
	h["Referer"] = rootHost(acc) + "/work/home"
	u := rootHost(acc) + "/api/web/office/v3/setting_info"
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
		raw := string(data)
		if len(raw) > 300 {
			raw = raw[:300]
		}
		return false, 0, fmt.Errorf("签到状态响应解析失败：%w；原文=%s", err, raw)
	}
	if root.Code != 0 {
		raw := string(data)
		if len(raw) > 200 {
			raw = raw[:200]
		}
		return false, 0, fmt.Errorf("查询签到状态失败 code=%d：%s", root.Code, raw)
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
