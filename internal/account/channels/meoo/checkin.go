package meoo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "meoo" }

// Checkin 复刻 mo209：Cookie 鉴权。先 GET entitlement/get 查 DAILY_LOGIN
// 的 effectiveDate/expiresDate 判断今日是否已发；未发则 GET entitlement/init 领取。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	cookie := cleanCookie(acc.Cookie)
	if cookie == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	h := headers(acc, cookie)
	today := time.Now().Format("2006-01-02")
	// 1) 查发放状态。
	_, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+"/api/mc/entitlement/get", h, nil)
	if err != nil {
		return nil, err
	}
	var ent struct {
		Data struct {
			UserPointInfo *struct {
				GrantDetails []struct {
					Type          string `json:"type"`
					EffectiveDate string `json:"effectiveDate"`
					ExpiresDate   string `json:"expiresDate"`
				} `json:"grantDetails"`
			} `json:"userPointInfo"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &ent); err != nil {
		return nil, err
	}
	// NEED_LOGIN 明确报出来（Cookie 过期），别落到「没有发放状态」的泛化错误里。
	var probe struct {
		ErrCode string `json:"errCode"`
		Data    struct {
			RedirectURL string `json:"redirectUrl"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &probe)
	if probe.ErrCode == "NEED_LOGIN" || strings.Contains(string(data), "NEED_LOGIN") {
		// meoo 登录走 account.aliyun.com，人机验证绑官方域名：站内网页授权的
		// 滑块注定过不去（同小浣熊）。指引用户走官方站登录 + 粘贴 Cookie 兜底。
		return nil, fmt.Errorf("登录态已失效（NEED_LOGIN），请到授权页用「官方站直登 + 粘贴 Cookie」重新授权")
	}
	if ent.Data.UserPointInfo == nil {
		return nil, fmt.Errorf("上游没有给出今日发放状态，未发起签到；原文=%s", string(data[:minM(len(data), 200)]))
	}
	for _, g := range ent.Data.UserPointInfo.GrantDetails {
		if g.Type == "DAILY_LOGIN" && withinToday(g.EffectiveDate, g.ExpiresDate, today) {
			return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日登录积分已领过"}, nil
		}
	}
	// 2) 领取。
	_, data, err = httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epCheckin", "/api/mc/entitlement/init"), h, nil)
	if err != nil {
		return nil, err
	}
	var init struct {
		Code int `json:"code"`
		Data struct {
			NeedLogin bool `json:"needLogin"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &init)
	if init.Data.NeedLogin {
		return nil, fmt.Errorf("登录态已失效，请重新登录")
	}
	if init.Code != 0 && init.Code != 200 {
		return nil, fmt.Errorf("签到失败：%s", string(data[:minM(len(data), 120)]))
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Detail: "今日登录积分已领取"}, nil
}

func withinToday(eff, exp, today string) bool {
	// eff/exp 形如 2026-12-05 或完整 RFC3339，取日期段比较。
	toDate := func(s string) string {
		if len(s) >= 10 {
			return s[:10]
		}
		return s
	}
	e, x := toDate(eff), toDate(exp)
	return (e == "" || e <= today) && (x == "" || x >= today)
}

func minM(a, b int) int {
	if a < b {
		return a
	}
	return b
}
