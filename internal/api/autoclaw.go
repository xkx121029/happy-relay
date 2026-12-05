package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// AutoGLM 账号渠道的授权登录：手机号 → 发验证码 → 提交验证码 → 存令牌。
//
// 与 WorkBuddy 渠道同形态：用户只需要「登录账号」，本站负责拿令牌、定期续期，
// 之后该渠道就能直接反代模型。令牌存渠道 Meta，永不下发前端。

// autoClawState 是面板展示用的登录态（不含令牌）。
type autoClawState struct {
	ProviderID int64  `json:"provider_id"`
	Name       string `json:"name"`
	Enable     bool   `json:"enabled"`
	LoggedIn   bool   `json:"logged_in"`
	Phone      string `json:"phone,omitempty"`
	UserName   string `json:"user_name,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	// ExpiringSoon 表示访问令牌 30 分钟内到期（续期任务会处理，仅提示用）。
	ExpiringSoon bool `json:"expiring_soon,omitempty"`
	// NeedRelogin 表示访问令牌与 refresh_token 都没了，只能重新收验证码。
	NeedRelogin bool `json:"need_relogin,omitempty"`
	// TokenLen / HasRefresh 是诊断用的摘要（不含令牌明文）：
	// 换票后长度会变，用来判断「续期到底换没换到新令牌」。
	TokenLen   int  `json:"token_len,omitempty"`
	HasRefresh bool `json:"has_refresh,omitempty"`

	// ---- 每日签到（与账号渠道共用同一套 Meta 键）----
	CheckinSupported bool    `json:"checkin_supported,omitempty"`
	CheckinToday     bool    `json:"checkin_today,omitempty"`
	LastCheckin      string  `json:"last_checkin,omitempty"`
	CheckinOK        int     `json:"checkin_ok,omitempty"`
	CheckinOff       bool    `json:"checkin_off,omitempty"`
	CheckinOffWhy    string  `json:"checkin_off_why,omitempty"`
	CheckinPoints    float64 `json:"checkin_points,omitempty"`
	CheckinDetail    string  `json:"checkin_detail,omitempty"`
}

func autoClawStateOf(p store.Provider) autoClawState {
	st := autoClawState{
		ProviderID: p.ID,
		Name:       p.Name,
		Enable:     p.Enabled,
		Phone:      p.Meta[relay.MetaACPhone],
		UserName:   p.Meta[relay.MetaACUserName],
		UserID:     p.Meta[relay.MetaACUserID],
	}
	if exp := relay.AutoClawExpiry(p.Meta); !exp.IsZero() {
		st.ExpiresAt = exp.Format(time.RFC3339)
		st.ExpiringSoon = time.Until(exp) < 30*time.Minute
	}
	st.LoggedIn = strings.TrimSpace(p.Meta[relay.MetaACAccessToken]) != ""
	st.TokenLen = len(p.Meta[relay.MetaACAccessToken])
	st.HasRefresh = strings.TrimSpace(p.Meta[relay.MetaACRefreshToken]) != ""
	st.NeedRelogin = !st.LoggedIn && strings.TrimSpace(p.Meta[relay.MetaACRefreshToken]) == ""
	// 签到：AutoClaw 有签到实现，状态复用统一 Meta 键。
	st.CheckinSupported = true
	st.LastCheckin = strings.TrimSpace(p.Meta[relay.MetaCheckinLast])
	st.CheckinToday = st.LastCheckin == relay.WBToday()
	st.CheckinOff = strings.TrimSpace(p.Meta[relay.MetaCheckinOff]) == "1"
	st.CheckinOffWhy = p.Meta[relay.MetaCheckinOffWhy]
	st.CheckinDetail = p.Meta[relay.MetaCheckinDetail]
	if n, e := strconv.Atoi(strings.TrimSpace(p.Meta[relay.MetaCheckinOK])); e == nil {
		st.CheckinOK = n
	}
	if f, e := strconv.ParseFloat(strings.TrimSpace(p.Meta[relay.MetaCheckinPoints]), 64); e == nil {
		st.CheckinPoints = f
	}
	return st
}

// autoClawDeviceID 取渠道的稳定设备号；首次调用时生成并落库。
// 上游把 device_id 当作「这台客户端」的标识，登录与后续调用必须一致，
// 每次随机会被判成新设备。
func (s *Server) autoClawDeviceID(p store.Provider) (string, error) {
	if v := strings.TrimSpace(p.Meta[relay.MetaACDeviceID]); v != "" {
		return v, nil
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	err := s.wbPatchMeta(p, func(m map[string]string) { m[relay.MetaACDeviceID] = id })
	if err != nil {
		return "", err
	}
	return id, nil
}

// autoClawProvider 取渠道并校验类型，供各 handler 复用。
func (s *Server) autoClawProvider(w http.ResponseWriter, r *http.Request) (store.Provider, bool) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return store.Provider{}, false
	}
	if p.Kind != store.KindAutoClaw {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道不是 AutoGLM 账号渠道")
		return store.Provider{}, false
	}
	return p, true
}

// handleAutoClawAccounts 列出所有 AutoGLM 渠道的登录态。
//
//	GET /api/autoclaw/accounts
func (s *Server) handleAutoClawAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	out := make([]autoClawState, 0, len(list))
	for _, p := range list {
		if p.Kind != store.KindAutoClaw {
			continue
		}
		out = append(out, autoClawStateOf(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// handleAutoClawSendCode 发送短信验证码。
//
//	POST /api/providers/{id}/autoclaw/send-code {"phone":"13800000000"}
func (s *Server) handleAutoClawSendCode(w http.ResponseWriter, r *http.Request) {
	p, ok := s.autoClawProvider(w, r)
	if !ok {
		return
	}
	var body struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON")
		return
	}
	phone := strings.TrimSpace(body.Phone)
	if phone == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请填写手机号")
		return
	}
	deviceID, err := s.autoClawDeviceID(p)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "生成设备标识失败："+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := relay.AutoClawSendCode(ctx, phone, deviceID); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	// 记住手机号，登录时不用再传，也方便面板回显。
	_ = s.wbPatchMeta(p, func(m map[string]string) { m[relay.MetaACPhone] = phone })
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAutoClawLogin 提交验证码换令牌并落库。
//
//	POST /api/providers/{id}/autoclaw/login {"phone":"...","code":"123456"}
func (s *Server) handleAutoClawLogin(w http.ResponseWriter, r *http.Request) {
	p, ok := s.autoClawProvider(w, r)
	if !ok {
		return
	}
	var body struct {
		Phone string `json:"phone"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON")
		return
	}
	phone := strings.TrimSpace(body.Phone)
	if phone == "" {
		phone = strings.TrimSpace(p.Meta[relay.MetaACPhone])
	}
	if phone == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请填写手机号")
		return
	}
	if strings.TrimSpace(body.Code) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请填写验证码")
		return
	}
	deviceID, err := s.autoClawDeviceID(p)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "生成设备标识失败："+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	tk, err := relay.AutoClawLogin(ctx, phone, body.Code, deviceID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if tk.AccessToken == "" {
		writeErr(w, http.StatusBadGateway, "upstream_error", "上游没有返回访问令牌")
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaACAccessToken] = tk.AccessToken
		if tk.RefreshToken != "" {
			m[relay.MetaACRefreshToken] = tk.RefreshToken
		}
		if !tk.ExpiresAt.IsZero() {
			m[relay.MetaACExpiresAt] = tk.ExpiresAt.Format(time.RFC3339)
		}
		m[relay.MetaACPhone] = phone
		if tk.UserID != "" {
			m[relay.MetaACUserID] = tk.UserID
		}
		if tk.UserName != "" {
			m[relay.MetaACUserName] = tk.UserName
		}
		if len(tk.Cookies) > 0 {
			m[relay.MetaACCookie] = strings.Join(tk.Cookies, "; ")
		}
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, autoClawStateOf(fresh))
}

// handleAutoClawRefresh 手动触发一次令牌换发（面板「续期」按钮）。
//
//	POST /api/providers/{id}/autoclaw/refresh
func (s *Server) handleAutoClawRefresh(w http.ResponseWriter, r *http.Request) {
	p, ok := s.autoClawProvider(w, r)
	if !ok {
		return
	}
	refresh := strings.TrimSpace(p.Meta[relay.MetaACRefreshToken])
	if refresh == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有 refresh_token，请重新用手机号登录")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	tk, err := relay.AutoClawRefresh(ctx, refresh, p.Meta[relay.MetaACDeviceID])
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		if tk.AccessToken != "" {
			m[relay.MetaACAccessToken] = tk.AccessToken
		}
		if tk.RefreshToken != "" {
			m[relay.MetaACRefreshToken] = tk.RefreshToken
		}
		if !tk.ExpiresAt.IsZero() {
			m[relay.MetaACExpiresAt] = tk.ExpiresAt.Format(time.RFC3339)
		}
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, autoClawStateOf(fresh))
}

// handleAutoClawLogout 清除令牌（不动渠道本身与其他配置）。
//
//	POST /api/providers/{id}/autoclaw/logout
func (s *Server) handleAutoClawLogout(w http.ResponseWriter, r *http.Request) {
	p, ok := s.autoClawProvider(w, r)
	if !ok {
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		delete(m, relay.MetaACAccessToken)
		delete(m, relay.MetaACRefreshToken)
		delete(m, relay.MetaACExpiresAt)
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, autoClawStateOf(fresh))
}

// handleAutoClawDiagnose 连通自检：用渠道令牌按几种请求形态各打一次上游聊天接口。
//
//	POST /api/providers/{id}/autoclaw/diagnose
//
// 用途：401 说明令牌/签名不对，406 之类说明请求形态不对；四种组合一次给全，
// 面板上不用反复试参数。
func (s *Server) handleAutoClawDiagnose(w http.ResponseWriter, r *http.Request) {
	p, ok := s.autoClawProvider(w, r)
	if !ok {
		return
	}
	token := strings.TrimSpace(p.Meta[relay.MetaACAccessToken])
	if token == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "渠道尚未登录")
		return
	}
	type outcome struct {
		Name   string `json:"name"`
		Status int    `json:"status"`
		Body   string `json:"body"`
		Error  string `json:"error,omitempty"`
	}
	cases := []struct {
		name      string
		bodyModel string
		reqModel  string
	}{
		{"body=auto 头=zai_auto", "auto", "zai_auto"},
		{"body=glm-5.3 头=zaicoding_glm-5.3", "glm-5.3", "zaicoding_glm-5.3"},
		{"body=zai_glm-5.3-flash 头同", "zai_glm-5.3-flash", "zai_glm-5.3-flash"},
		{"body=glm-5.3-flash 头=zai_glm-5.3-flash", "glm-5.3-flash", "zai_glm-5.3-flash"},
		{"Content-Type 带 charset", "zai_auto", "zai_auto"},
		{"X-Authorization 裸 token", "zai_auto", "zai_auto"},
		{"Authorization 裸 token", "zai_auto", "zai_auto"},
	}
	out := make([]outcome, 0, len(cases))
	for _, c := range cases {
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		variant := "full"
		switch c.name {
		case "Content-Type 带 charset":
			variant = "charset"
		case "X-Authorization 裸 token":
			variant = "xauth-bare"
		case "Authorization 裸 token":
			variant = "auth-bare"
		}
		status, body, err := relay.AutoClawProbeChatVariant(ctx, token, false, false, variant, c.bodyModel, c.reqModel)
		cancel()
		o := outcome{Name: c.name, Status: status, Body: body}
		if err != nil {
			o.Error = err.Error()
		}
		out = append(out, o)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}
