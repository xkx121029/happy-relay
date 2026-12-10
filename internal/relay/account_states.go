package relay

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/store"
)

// 本文件是「账号渠道一键登录」在 relay 层的通用桥接。
//
// 与 AutoClaw 不同，账号类 11 家上游都没有短信发码端点（见解包调研），
// 首次凭据只能在官方客户端获取后粘贴进来。但其中 9 家实现了 channel.Refresher，
// 所以站内仍可做到：凭据一次录入 → 自动续期 → 自动拉模型 → 直接反代。
//
// 凭据统一存 Provider.Meta（json:"-" 永不下发前端），键名与 accountFromProvider 一致。

// AccountState 是面板展示用的账号登录态（不含任何令牌明文）。
type AccountState struct {
	ProviderID   int64  `json:"provider_id"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	Channel      string `json:"channel"`
	LoggedIn     bool   `json:"logged_in"`
	CanRefresh   bool   `json:"can_refresh"`
	UserID       string `json:"user_id,omitempty"`
	UserName     string `json:"user_name,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	ExpiringSoon bool   `json:"expiring_soon,omitempty"`
	NeedRelogin  bool   `json:"need_relogin,omitempty"`
	// TokenLen 是诊断摘要：换票后长度变化说明真的换到了新凭据。
	TokenLen int `json:"token_len,omitempty"`

	// ---- 每日签到（各账号渠道统一）----
	CheckinSupported bool    `json:"checkin_supported,omitempty"` // 该平台是否有签到实现
	CheckinToday     bool    `json:"checkin_today,omitempty"`     // 今天是否已签（北京时区）
	LastCheckin      string  `json:"last_checkin,omitempty"`      // 最近签到日期
	CheckinOK        int     `json:"checkin_ok,omitempty"`        // 累计成功次数
	CheckinOff       bool    `json:"checkin_off,omitempty"`       // 无签到活动，永久跳过
	CheckinOffWhy    string  `json:"checkin_off_why,omitempty"`
	CheckinPoints    float64 `json:"checkin_points,omitempty"` // 本次到账积分
	CheckinDetail    string  `json:"checkin_detail,omitempty"` // 最近一次说明
}

// AccountStateOf 从渠道 Meta 派生登录态摘要。
func AccountStateOf(p store.Provider) AccountState {
	st := AccountState{
		ProviderID: p.ID,
		Name:       p.Name,
		Enabled:    p.Enabled,
		Channel:    strings.TrimSpace(p.Meta[AccountMetaChannel]),
		UserID:     p.Meta[MetaACUserID],
		UserName:   p.Meta[MetaACUserName],
	}
	if st.Channel == "" && p.Kind == store.KindAutoClaw {
		st.Channel = "autoclaw"
	}
	token := strings.TrimSpace(p.Meta[MetaACAccessToken])
	cookie := strings.TrimSpace(p.Meta[MetaACCookie])
	ak := strings.TrimSpace(p.Meta["ak"])
	st.TokenLen = len(token)
	st.LoggedIn = token != "" || cookie != "" || ak != ""
	if raw := strings.TrimSpace(p.Meta[MetaACExpiresAt]); raw != "" {
		st.ExpiresAt = raw
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			st.ExpiringSoon = time.Until(t) < 30*time.Minute
		}
	}
	refresh := strings.TrimSpace(p.Meta[MetaACRefreshToken])
	st.CanRefresh = refresh != "" || cookie != ""
	st.NeedRelogin = !st.LoggedIn
	// 签到状态：注册表里有的平台才算支持；签到日期按北京时区对比今天。
	_, st.CheckinSupported = channel.LookupCheckiner(st.Channel)
	st.LastCheckin = strings.TrimSpace(p.Meta[MetaCheckinLast])
	st.CheckinToday = st.LastCheckin == WBToday()
	st.CheckinOff = strings.TrimSpace(p.Meta[MetaCheckinOff]) == "1"
	st.CheckinOffWhy = p.Meta[MetaCheckinOffWhy]
	st.CheckinDetail = p.Meta[MetaCheckinDetail]
	if n, err := strconv.Atoi(strings.TrimSpace(p.Meta[MetaCheckinOK])); err == nil {
		st.CheckinOK = n
	}
	if f, err := strconv.ParseFloat(strings.TrimSpace(p.Meta[MetaCheckinPoints]), 64); err == nil {
		st.CheckinPoints = f
	}
	return st
}

// 签到状态的 Meta 键。MetaCheckinOff / MetaCheckinOffWhy 复用 trial.go 的既有常量
// （WorkBuddy 签到已用），其余为本模块新增。
const (
	MetaCheckinLast   = "checkin_last"
	MetaCheckinOK     = "checkin_ok"
	MetaCheckinPoints = "checkin_points"
	MetaCheckinDetail = "checkin_detail"
)

// AccountExpiry 读渠道的凭据过期时间（RFC3339）。
func AccountExpiry(meta map[string]string) time.Time {
	raw := strings.TrimSpace(meta[MetaACExpiresAt])
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// RefreshProvider 对指定渠道执行一次上游换票，并把结果写回 Meta。
//
// 返回错误时 Meta 不变。华为云系换票会同时刷新 ak/sk/st，一并写回。
func (a *AccountAdapter) RefreshProvider(ctx context.Context, p store.Provider) error {
	ad, err := a.adapterFor(p)
	if err != nil {
		return err
	}
	fr, ok := ad.(channel.Refresher)
	if !ok {
		id := strings.TrimSpace(p.Meta[AccountMetaChannel])
		return fmt.Errorf("%s 没有可用的站内续期接口，凭据过期后需重新粘贴", id)
	}
	set, err := fr.Refresh(ctx, accountFromProvider(p))
	if err != nil {
		return err
	}
	if set == nil || (set.AccessToken == "" && set.ExpiresAt == 0 && len(set.Extra) == 0) {
		return fmt.Errorf("上游换票结果为空")
	}
	if a.st == nil || p.ID == 0 {
		return fmt.Errorf("渠道尚未保存，无法写入续期结果")
	}
	// 读最新行再改，避免整行回写覆盖别的字段（Meta 是整体替换语义）。
	fresh, err := a.st.GetProvider(p.ID)
	if err != nil {
		return err
	}
	meta := fresh.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	if set.AccessToken != "" {
		meta[MetaACAccessToken] = set.AccessToken
		// 令牌已进 Meta，APIKeys 里可能还留着用户最初粘贴的值，清掉避免歧义。
		fresh.APIKeys = nil
	}
	if set.RefreshToken != "" {
		meta[MetaACRefreshToken] = set.RefreshToken
	}
	if set.ExpiresAt > 0 {
		meta[MetaACExpiresAt] = time.UnixMilli(set.ExpiresAt).Format(time.RFC3339)
	}
	for k, v := range set.Extra {
		if v != "" {
			meta[k] = v
		}
	}
	fresh.Meta = meta
	_, err = a.st.SaveProvider(fresh)
	return err
}

// AccountRefresh 是包级便捷入口，供 api / worker 层调用。
func AccountRefresh(ctx context.Context, st *store.Store, p store.Provider) error {
	return NewAccountAdapter(st).RefreshProvider(ctx, p)
}

// AccountCanRefresh 判断某渠道是否具备站内续期条件。
func AccountCanRefresh(p store.Provider) bool {
	st := AccountStateOf(p)
	return st.CanRefresh
}

// AccountPrepare 签到等非聊天路径的临期换票入口：令牌为空或临期且有续期凭据
// 时补一次换票，结果落库并回填 p.Meta（与聊天路径的 prepare 同一逻辑）。
// 轮换式 refresh token 的渠道必须走这里——直接调适配器 Refresh 不落库会把
// 旧 refresh_token 立刻作废（2026-12-06 minimax 实测翻车）。
func AccountPrepare(ctx context.Context, st *store.Store, p *store.Provider) {
	NewAccountAdapter(st).prepare(ctx, p)
}

// prepare 在聊天/拉模型前补一次换票：令牌为空或临期且有续期凭据时才动。
// 轮换式 refresh token 不能每次请求都换，否则旧票立刻作废。
func (a *AccountAdapter) prepare(ctx context.Context, p *store.Provider) {
	if a.st == nil || p.ID == 0 {
		return
	}
	token := strings.TrimSpace(p.Meta[MetaACAccessToken])
	if token == "" && strings.TrimSpace(p.Meta["ak"]) != "" {
		token = p.Meta["ak"]
	}
	exp := AccountExpiry(p.Meta)
	need := token == "" || (!exp.IsZero() && time.Now().After(exp.Add(-5*time.Minute)))
	if !need {
		return
	}
	if strings.TrimSpace(p.Meta[MetaACRefreshToken]) == "" && strings.TrimSpace(p.Meta[MetaACCookie]) == "" {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := a.RefreshProvider(reqCtx, *p); err != nil {
		return // 换取失败不阻断本次调用，让渠道实现自己报更具体的上游错误
	}
	if fresh, err := a.st.GetProvider(p.ID); err == nil {
		p.Meta = fresh.Meta
	}
}
