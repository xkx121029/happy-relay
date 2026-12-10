package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 账号类 11 家渠道的通用「站内登录」端点。
//
// AutoClaw 有短信发码接口，走自己的 /autoclaw/* 流程；其余 11 家首次凭据
// 只能在官方客户端获取，但大多支持 refresh_token 续期。这一组端点提供：
//   - 列出全部账号渠道的登录态（GET /api/account/accounts）
//   - 结构化凭据一次写入 Meta（POST /api/providers/{id}/account/connect）
//   - 手动续期（POST /api/providers/{id}/account/refresh）
//   - 清除凭据（POST /api/providers/{id}/account/logout）
//
// 凭据只进 Meta、永不下发前端，沿用 workbuddy / autoclaw 的既有约定。

// accountProvider 取渠道并校验是 kind=account 的账号渠道。
func (s *Server) accountProvider(w http.ResponseWriter, r *http.Request) (store.Provider, bool) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return store.Provider{}, false
	}
	if p.Kind != store.KindAccount {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道不是 账号型渠道")
		return store.Provider{}, false
	}
	return p, true
}

// handleAccountAccounts 列出所有账号型渠道（AutoClaw + 账号类）的登录态。
//
//	GET /api/account/accounts
func (s *Server) handleAccountAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	out := make([]relay.AccountState, 0, len(list))
	for _, p := range list {
		if p.Kind == store.KindAccount {
			out = append(out, relay.AccountStateOf(p))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// accountCredentialAliases 是凭据字段的别名表：前端表单名 → Meta 键。
// 与 admin.go 的 expandAccountCredential 保持一致，额外补 email/name/pid 等。
var accountCredentialAliases = map[string]string{
	"token": "access_token", "access_token": "access_token", "api_key": "access_token",
	"refresh_token": "refresh_token", "refresh": "refresh_token", "rt": "refresh_token",
	"cookie": "cookie", "cookies": "cookie",
	"ak": "ak", "access_key_id": "ak", "sk": "sk", "secret_access_key": "sk",
	"st": "st", "security_token": "st", "pid": "pid", "project_id": "pid",
	"app_key": "app_key", "appkey": "app_key", "app_secret": "app_secret", "appsecret": "app_secret",
	"gateway": "gateway", "client_id": "client_id", "cid": "client_id", "jwk": "jwk",
	"org_code": "org_code", "orgcode": "org_code",
	"machine_id": "machine_id", "machineid": "machine_id",
	"device_id": "device_id", "deviceid": "device_id",
	"enterprise_id": "enterprise_id", "user_id": "user_id", "uid": "user_id",
	"user_name": "user_name", "name": "user_name", "nickname": "user_name", "email": "email",
	"code_verifier": "codeVerifier", "codeverifier": "codeVerifier", "cv": "codeVerifier",
	"phone": "phone",
}

// handleAccountConnect 把结构化凭据写进渠道 Meta，并顺手拉一次模型验证。
//
//	POST /api/providers/{id}/account/connect {"token":"...","refresh_token":"...", ...}
//
// 凭据字段按渠道不同（token / cookie / ak+sk+st / appKey+appSecret …），
// 前端按 ProviderPreset.credential_fields 渲染表单后整体提交。
func (s *Server) handleAccountConnect(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	var fields map[string]any
	if err := decodeBody(r, &fields); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "凭据不是合法 JSON 对象")
		return
	}
	// 归一化：键名转小写、去空格；值只允许字符串（数字 UID 也接受）。
	parsed := map[string]string{}
	for k, v := range fields {
		key := strings.ToLower(strings.TrimSpace(k))
		metaKey, exists := accountCredentialAliases[key]
		if !exists {
			continue
		}
		switch val := v.(type) {
		case string:
			parsed[metaKey] = strings.TrimSpace(val)
		case float64:
			// JSON 数字（如 uid），只在整数时接受，避免精度问题。
			if val == float64(int64(val)) {
				parsed[metaKey] = strconv.FormatInt(int64(val), 10)
			}
		}
	}
	if len(parsed) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有识别到任何凭据字段")
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		for k, v := range parsed {
			if v != "" {
				m[k] = v
			}
		}
		// 换一批凭据时旧的过期时间失效，让 prepare 重新判断。
		delete(m, relay.MetaACExpiresAt)
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(fresh))
}

// handleAccountRefresh 手动触发一次上游换票。
//
//	POST /api/providers/{id}/account/refresh
func (s *Server) handleAccountRefresh(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	if !relay.AccountCanRefresh(p) {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有 refresh_token / Cookie，无法站内续期，请重新录入凭据")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := relay.AccountRefresh(ctx, s.st, p); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(fresh))
}

// handleAccountLogout 清除凭据，不动渠道本身与其它配置。
//
//	POST /api/providers/{id}/account/logout
func (s *Server) handleAccountLogout(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		for _, k := range []string{
			relay.MetaACAccessToken, relay.MetaACRefreshToken, relay.MetaACExpiresAt,
			relay.MetaACCookie, relay.MetaACUserID, relay.MetaACUserName,
			"ak", "sk", "st", "pid", "app_key", "app_secret", "gateway", "client_id", "jwk",
			"org_code", "machine_id", "device_id", "enterprise_id", "email", "codeVerifier",
		} {
			delete(m, k)
		}
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(fresh))
}

// ---------- 站内一键登录（loomy 短信 / minimax + qoder 设备码） ----------

// handleAccountLoginStart 发起登录。
//
//	POST /api/providers/{id}/account/login/start {"phone":"13800000000"}
//
// 短信渠道需要 phone；设备码渠道忽略 phone，返回 auth_url / user_code 让前端展示。
func (s *Server) handleAccountLoginStart(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	channel := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
	if !relay.AccountLoginSupported(channel) {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			channel+" 暂不支持站内一键登录，请在渠道里粘贴凭据")
		return
	}
	var body struct {
		Phone string `json:"phone"`
	}
	_ = decodeBody(r, &body)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// 回调地址用 publicBaseURL：cfg.PublicURL 没配时从本次请求的 Host / X-Forwarded-*
	// 推导（反代场景下更准），避免拼出相对路径导致授权后回不来。
	callbackURL := s.publicBaseURL(r) + "/api/account/oauth/callback"
	start, err := s.accountLogin.AccountLoginStart(ctx, channel, strings.TrimSpace(body.Phone), callbackURL)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	// 把它绑定到当前渠道，后续 poll 才知道用哪套会话。
	s.accountLogin.AdoptStart(p.ID)
	// 设备码类：服务端自己起后台完成器持续收授权——前端弹窗关掉、
	// 页面刷新都不丢；SMS 要用户输码，不适用。
	if start.Mode == "device" {
		s.startLoginCompleter(p.ID, start.Interval)
	}
	// start 阶段把 provider id 一起返回，前端轮询要带上（其实路径里已有）。
	writeJSON(w, http.StatusOK, start)
}

// handleAccountLoginPoll 完成登录（提交验证码 / 轮询设备授权）。
//
//	POST /api/providers/{id}/account/login/poll {"code":"123456"}
//
// 设备码未授权时返回 {"pending":true}，前端按 interval 秒继续轮询，不报错。
func (s *Server) handleAccountLoginPoll(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	_ = decodeBody(r, &body)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.accountLogin.AccountLoginPoll(ctx, p.ID, strings.TrimSpace(body.Code))
	if err != nil {
		if relay.IsPending(err) {
			writeJSON(w, http.StatusOK, map[string]any{"pending": true, "hint": "等待授权，请稍候…"})
			return
		}
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	// 凭据写 Meta（后台完成器成功时也走这里，保证幂等）。
	if err := s.finishAccountLogin(p, res); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(fresh))
}

// handleAccountLoginCode 接收用户粘回来的 OAuth 回调链接（codearts 场景：
// 授权完成浏览器跳 127.0.0.1 回环打不开，用户复制地址栏链接提交），
// 服务端用会话里的 PKCE verifier + DPoP 直接向华为 STS 换凭据。
func (s *Server) handleAccountLoginCode(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	_ = decodeBody(r, &body)
	if strings.TrimSpace(body.URL) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "请粘贴回调链接（浏览器地址栏完整 URL）")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.accountLogin.SubmitOAuthCode(ctx, p.ID, body.URL)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if err := s.finishAccountLogin(p, res); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(fresh))
}

// finishAccountLogin 把换到的凭据写进 Provider.Meta，沿用 accountFromProvider
// 的键名约定；令牌不返回前端。可重入：写同样的值没有副作用。
func (s *Server) finishAccountLogin(p store.Provider, res *relay.AccountLoginResult) error {
	return s.wbPatchMeta(p, func(m map[string]string) {
		if res.AccessToken != "" {
			m[relay.MetaACAccessToken] = res.AccessToken
		}
		if res.RefreshToken != "" {
			m[relay.MetaACRefreshToken] = res.RefreshToken
		}
		if res.Cookie != "" {
			m[relay.MetaACCookie] = res.Cookie
			// 多字段凭据 JSON（{"ak":..,"sk":..,"jwk":..,"appKey":..}）同时
			// 展开成独立 Meta 键，accountFromProvider 按这些键装载凭据。
			// 不展开的话续期拿不到 jwk、果办拉模型拿不到 app_key。
			var blob map[string]any
			if json.Unmarshal([]byte(res.Cookie), &blob) == nil {
				for k, v := range blob {
					s, ok := v.(string)
					if !ok || s == "" {
						continue
					}
					if mk, known := accountCredentialAliases[strings.ToLower(k)]; known {
						m[mk] = s
					}
				}
			}
		}
		if res.UserID != "" {
			m[relay.MetaACUserID] = res.UserID
		}
		if res.UserName != "" {
			m[relay.MetaACUserName] = res.UserName
		}
		if res.ExpiresAt != "" {
			m[relay.MetaACExpiresAt] = res.ExpiresAt
		}
		delete(m, relay.MetaACPhone)
	})
}

// handleAccountOAuthCallback 接收 OAuth 授权码渠道（trae）的浏览器回调。
//
// TRAE 授权完成后 redirect 到 {PublicURL}/api/account/oauth/callback?state=...&refreshToken=...
// 这里把 refreshToken 写回按 state 匹配的进行中会话，前端 poll 会用它换 access_token。
// 返回一段简单 HTML 让用户关掉标签页回到面板。
func (s *Server) handleAccountOAuthCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	refresh := strings.TrimSpace(q.Get("refreshToken"))
	if refresh == "" {
		// 有的实现把 userJwt / data 塞成 JSON：{"Token":..,"RefreshToken":..}
		for _, k := range []string{"userJwt", "data", "userInfo"} {
			raw := q.Get(k)
			if raw == "" {
				continue
			}
			var m map[string]any
			if json.Unmarshal([]byte(raw), &m) == nil {
				if v, _ := m["RefreshToken"].(string); v != "" {
					refresh = v
				} else if v, _ := m["refresh_token"].(string); v != "" {
					refresh = v
				}
			}
			break
		}
	}
	ok := state != "" && s.accountLogin.SetOAuthCallback(state, refresh)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	msg := "授权成功，可以关闭本页回到面板"
	if !ok {
		msg = "回调已收到，但登录会话已过期或 state 不匹配，请回到面板重新发起登录"
	}
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><title>授权完成</title></head>`+
		`<body style="font:15px/1.6 system-ui;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;background:#0f1115;color:#e8e8e8">`+
		`<div style="text-align:center"><div style="font-size:32px;margin-bottom:12px">%s</div><p>%s</p></div></body></html>`,
		map[bool]string{true: "✓", false: "!"}[ok], msg)
}
