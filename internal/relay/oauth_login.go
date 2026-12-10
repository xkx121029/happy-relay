package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/account/channels/officeace"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
)

// OAuth 授权码型渠道的「站内自动获取凭据」实现。
//
// 与设备码的区别：这 3 家要先在浏览器里点「同意授权」，但它们都提供了
// 「服务端可轮询的端点」拿 code/ticket——轮询不需要浏览器 Cookie，
// 也不需要本地回环，Go 服务端就能独立完成换票：
//
//   - officeace（果办）：
//       POST /v1/claw/auth/state            -> state（32位hex）
//       浏览器授权页 authui/v1/oauth2/authorize
//       GET  /v1/claw/auth/code?state=...   -> code（服务端轮询）
//       POST sts /v1/oauth2/tokens (DPoP)  -> ak/sk/st + refresh_token
//       GET  /v1/claw/client-permission-validate (SDK-HMAC) -> appKey/appSecret/gateway
//
//   - codearts（华为云）：
//       本地生成 ticket_id/secret/PKCE/JWK
//       浏览器授权页 codearts.huaweicloud.com/portal/authorize
//       GET  /snap-manager/v1/login/ticket?ticket_id=&secret= -> ak/sk/st（服务端轮询）
//
//   - trae（字节）：
//       本地生成 machine_id/device_id/state
//       浏览器授权页 www.trae.cn/authorization（回调可指向中转站）
//       POST /cloudide/api/v3/trae/oauth/GetRefreshToken (Cookie)
//       POST /cloudide/api/v3/trae/oauth/ExchangeToken  -> access_token
//
// 解包证据见各函数注释。所有 host/端点可被远程配置覆盖，这里用源码默认值。

const (
	officeaceHost = "https://agentarts.cn-southwest-2.myhuaweicloud.com"
	officeaceSTS  = "https://sts.cn-north-4.myhuaweicloud.com"
	officeaceAuth = "https://auth.huaweicloud.com"
	officeaceCID  = "pdp5_for_agentarts"
	officeaceUA   = "CodeArts-Agent/1.0 (Windows NT 10.0; Win64; x64)"

	codeartsHost      = "https://snap-access.cn-north-4.myhuaweicloud.com"
	codeartsSTS       = "https://sts.cn-north-4.myhuaweicloud.com"
	codeartsAuthorize = "https://codearts.huaweicloud.com/portal/authorize"
	codeartsCID       = "codearts-agent"

	traeAuthHost = "https://www.trae.cn"
	traeAPIHost  = "https://api.trae.com.cn"
	traeClientID = "en1oxy7wnw8j9n"
)

// oauthStartResult 是 start 阶段要暂存到会话里的上下文（不返回前端）。
type oauthStartResult struct {
	authURL   string
	userCode  string
	interval  int
	expiresIn int
	hint      string

	// officeace
	state    string
	verifier string
	jwk      string
	skew     int64

	// codearts
	ticketID     string
	secret       string
	challenge    string
	loopbackPort int

	// trae
	machineID string
	deviceID  string
}

// ---------------------------------------------------------------------------
// officeace（果办）
// ---------------------------------------------------------------------------

// officeaceStart：向服务端要 state，本地生成 PKCE + DPoP 密钥，构造授权 URL。
// 解包：RunnableC0100.java:262-338；l0.java:876-887(JWK), 1275(PKCE)
func officeaceStart(ctx context.Context) (*oauthStartResult, error) {
	// 1. POST /v1/claw/auth/state 拿 state（同时读 Date 头做时钟校正）。
	hdr := map[string]string{"User-Agent": officeaceUA, "Content-Type": "application/json", "Accept": "application/json"}
	resp, data, err := httpx.Do(ctx, http.MethodPost, officeaceHost+"/v1/claw/auth/state", hdr, []byte("{}"))
	if err != nil {
		return nil, fmt.Errorf("获取授权 state 失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("获取 state HTTP %d：%s", resp.StatusCode, truncate(string(data), 160))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	state := jx.Str(root, "state")
	if !isHex32(state) {
		return nil, fmt.Errorf("服务端返回的 state 非法：%s", truncate(state, 40))
	}
	// 时钟校正：本机 - 服务器（秒）。
	var skew int64
	if date := resp.Header.Get("Date"); date != "" {
		if t, e := http.ParseTime(date); e == nil {
			skew = time.Now().Unix() - t.Unix()
		}
	}

	// 2. 本地生成 PKCE verifier/challenge + DPoP P-256 密钥。
	verifier, err := randomURLSafe(64)
	if err != nil {
		return nil, err
	}
	challenge := b64url(sha256Bytes([]byte(verifier)))
	key, err := NewDPoPKey()
	if err != nil {
		return nil, err
	}

	// 3. 构造授权 URL（service 参数再包一层 login.html）。
	authURL := officeaceAuthorizeURL(challenge, state)

	return &oauthStartResult{
		authURL: authURL, interval: 3, expiresIn: 600,
		hint:  "在弹出的果办官方页面用华为云账号登录并同意授权；本页会自动获取凭据",
		state: state, verifier: verifier, jwk: key.JWKJSON, skew: skew,
	}, nil
}

// officeaceAuthorizeURL 构造果办授权页 URL。
// 华为 IAM 的 code_challenge_method 认字面量 "SHA-256"，标准 RFC 的 "S256"
// 会报 IAM.0007 codeChallengeMethod must be SHA-256（解包 RunnableC0100.java:337 实证）。
func officeaceAuthorizeURL(challenge, state string) string {
	q := url.Values{
		"client_id":             {officeaceCID},
		"code_challenge":        {challenge},
		"code_challenge_method": {"SHA-256"},
		"state":                 {state},
		"scope":                 {"openid"},
		"redirect_uri":          {officeaceHost + "/v1/claw/auth/callback"},
		"response_type":         {"code"},
	}
	authURL := officeaceAuth + "/authui/v1/oauth2/authorize?" + q.Encode()
	return officeaceAuth + "/authui/login.html?service=" + url.QueryEscape(authURL)
}

// officeacePoll：服务端轮询 /v1/claw/auth/code?state= 拿 code，再换 ak/sk/st。
// 解包：RunnableC0100.java:535-723（轮询），l0.java:2798-2807（换票），2870-3037（权限校验）
func officeacePoll(ctx context.Context, sess *oauthStartResult) (*AccountLoginResult, error) {
	q := url.Values{"state": {sess.state}}
	codeURL := officeaceHost + "/v1/claw/auth/code?" + q.Encode()
	resp, data, err := httpx.Do(ctx, http.MethodGet, codeURL, map[string]string{
		"Accept": "application/json", "User-Agent": officeaceUA,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("轮询授权码失败：%w", err)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
		return nil, errPending
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("轮询授权码 HTTP %d：%s", resp.StatusCode, truncate(string(data), 160))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	code := firstNonEmpty(jx.Str(root, "code"), jx.Str(root, "authorization_code"), jx.Str(root, "auth_code"))
	if code == "" {
		return nil, errPending
	}

	// code -> AK/SK/ST（DPoP 签名）。
	key, err := DPoPKeyFromJWK(sess.jwk)
	if err != nil {
		return nil, fmt.Errorf("DPoP 密钥损坏：%w", err)
	}
	tokenURL := officeaceSTS + "/v1/oauth2/tokens"
	body := url.Values{
		"client_id":     {officeaceCID},
		"code":          {code},
		"code_verifier": {sess.verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {officeaceHost + "/v1/claw/auth/callback"},
	}.Encode()
	dpop, err := key.SignDPoP(http.MethodPost, tokenURL, nowIAT(sess.skew))
	if err != nil {
		return nil, err
	}
	resp, data, err = httpx.Do(ctx, http.MethodPost, tokenURL, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"DPoP":         dpop,
		"User-Agent":   officeaceUA,
	}, []byte(body))
	if err != nil {
		return nil, fmt.Errorf("换取 STS 凭据失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("换取 STS 凭据 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	var tok map[string]any
	_ = json.Unmarshal(data, &tok)
	cred := jx.Map(tok["credentials"])
	if cred == nil {
		cred = tok
	}
	ak := firstNonEmpty(jx.Str(cred, "access_key_id"), jx.Str(cred, "accessKeyId"))
	sk := firstNonEmpty(jx.Str(cred, "secret_access_key"), jx.Str(cred, "secretAccessKey"))
	st := firstNonEmpty(jx.Str(cred, "security_token"), jx.Str(cred, "securityToken"))
	if ak == "" || sk == "" {
		return nil, fmt.Errorf("STS 凭据缺少 ak/sk：%s", truncate(string(data), 200))
	}
	exp := firstNonEmpty(jx.Str(cred, "expiration"), jx.Str(cred, "expires_at"))
	rt := firstNonEmpty(jx.Str(root, "refresh_token"), jx.Str(tok, "refresh_token"))
	pid := firstNonEmpty(jx.Str(cred, "project_id"), jx.Str(tok, "project_id"))

	res := &AccountLoginResult{
		AccessToken:  ak,
		RefreshToken: rt,
		UserID:       firstNonEmpty(jx.Str(tok, "user_id"), jx.Str(tok, "uid")),
		UserName:     firstNonEmpty(jx.Str(tok, "user_name"), "果办"),
		ExpiresAt:    exp,
	}
	// 把多字段凭据打包成 JSON 存进 Cookie 字段（Meta 里统一承载）。
	blob := map[string]any{
		"ak": ak, "sk": sk, "st": st, "exp": exp, "rt": rt,
		"cv": sess.verifier, "jwk": sess.jwk,
		"uid": res.UserID, "nick": res.UserName, "cid": officeaceCID,
		"pid": pid,
	}
	// 换票只产出 STS 凭据；Models/Chat 用的是 Basic(appKey:appSecret)。
	// 这对值只有「接入模型」写入口（client-subscription）才会补发；
	// 只读的 client-permission-validate 在未开通 MaaS 时返回 subscription:null。
	if k, s, g, e := officeace.SubscribeClientModelInfo(ctx, officeaceHost, ak, sk, st, pid); e == nil {
		blob["appKey"], blob["appSecret"], blob["gateway"] = k, s, g
	} else if k, s, g, uname, e2 := officeace.PermissionValidate(ctx, officeaceHost, ak, sk, st, pid); e2 == nil {
		blob["appKey"], blob["appSecret"], blob["gateway"] = k, s, g
		if uname != "" {
			res.UserName = uname
			blob["nick"] = uname
		}
	}
	if b, e := json.Marshal(blob); e == nil {
		res.Cookie = string(b)
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// codearts（华为云码道）
// ---------------------------------------------------------------------------

// codeartsLoopbackPort 镜像桌面客户端的首选本地回环端口（C0763.java:1957）。
const codeartsLoopbackPort = 12800

// codeartsLoopbackRedirect 授权完成后浏览器会被重定向到的回环地址。
// 我们并不监听它——浏览器打不开是预期行为，用户把地址栏链接粘回来即可。
func codeartsLoopbackRedirect() string {
	return fmt.Sprintf("http://127.0.0.1:%d/oauth/callback", codeartsLoopbackPort)
}

// codeartsStart：本地生成 ticket_id/secret/PKCE/JWK，构造授权 URL。
// 解包：C0763.java:1929-2011（回环+ticket/secret/PKCE/JWK），:1990（授权 URL）
// 授权 URL 逐参数镜像官方客户端（port/state/plugin-name 都要带，缺了
// 授权页可能不给绑定 ticket——2026-12-05 授权完成后 ticket 轮询永远 pending）。
func codeartsStart(ctx context.Context) (*oauthStartResult, error) {
	ticketID := uuid()
	secret, err := randomURLSafe(16)
	if err != nil {
		return nil, err
	}
	verifier, err := randomURLSafe(64)
	if err != nil {
		return nil, err
	}
	oauthState, err := randomURLSafe(32)
	if err != nil {
		return nil, err
	}
	challenge := b64url(sha256Bytes([]byte(verifier)))
	key, err := NewDPoPKey()
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"theme":                 {"2"},
		"locale":                {"zh-cn"},
		"uri_scheme":            {"codearts-agent"},
		"client_id":             {codeartsCID},
		"port":                  {strconv.Itoa(codeartsLoopbackPort)},
		"code_challenge":        {challenge},
		"code_challenge_method": {"SHA-256"}, // 华为 IAM 认字面量 "SHA-256"（C0763.java:1990）
		"ticket_id":             {ticketID},
		"auth_callback_url":     {codeartsLoopbackRedirect()},
		"state":                 {oauthState},
		"plugin-name":           {"snap_vscode"},
		"plugin-version":        {"1.0.0"},
	}
	authURL := codeartsAuthorize + "?" + q.Encode()
	return &oauthStartResult{
		authURL: authURL, interval: 3, expiresIn: 600,
		hint:  "在弹出的华为云授权页登录并同意；授权完成后浏览器跳到打不开的 127.0.0.1 地址属正常，本页会自动获取凭据（也可手动粘贴地址栏链接）",
		state: oauthState, verifier: verifier, jwk: key.JWKJSON,
		ticketID: ticketID, secret: secret, challenge: challenge,
		loopbackPort: codeartsLoopbackPort,
	}, nil
}

// codeartsPoll：服务端轮询 /snap-manager/v1/login/ticket 拿 ak/sk/st。
// 解包：C0763.java:1191-1223
func codeartsPoll(ctx context.Context, sess *oauthStartResult) (*AccountLoginResult, error) {
	q := url.Values{"ticket_id": {sess.ticketID}, "secret": {sess.secret}}
	ticketURL := codeartsHost + "/snap-manager/v1/login/ticket?" + q.Encode()
	resp, data, err := httpx.Do(ctx, http.MethodGet, ticketURL, map[string]string{
		"Content-Type":   "application/json;charset=UTF-8",
		"plugin-name":    "snap_jetbrains",
		"plugin-version": "26.3.3",
		"Accept":         "application/json",
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("轮询 ticket 失败：%w", err)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
		return nil, errPending
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("轮询 ticket HTTP %d：%s", resp.StatusCode, truncate(string(data), 160))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	// 兼容 credential / credentials / result 三种包装。
	cred := jx.Map(root["credential"])
	if cred == nil {
		cred = jx.Map(root["credentials"])
	}
	if cred == nil {
		if arr := jx.Maps(root, "credentials"); len(arr) > 0 {
			cred = arr[0]
		}
	}
	if cred == nil {
		cred = jx.Map(root["result"])
	}
	if cred == nil {
		cred = root
	}
	ak := firstNonEmpty(jx.Str(cred, "accessKeyId"), jx.Str(cred, "access"), jx.Str(cred, "access_key_id"))
	sk := firstNonEmpty(jx.Str(cred, "secretAccessKey"), jx.Str(cred, "secret"), jx.Str(cred, "secret_access_key"))
	st := firstNonEmpty(jx.Str(cred, "securityToken"), jx.Str(cred, "security_token"), jx.Str(cred, "securitytoken"))
	if ak == "" || sk == "" {
		return nil, errPending
	}
	exp := firstNonEmpty(jx.Str(cred, "expiration"), jx.Str(cred, "expiresAt"), jx.Str(cred, "expires_at"))
	rt := firstNonEmpty(jx.Str(cred, "refresh_token"), jx.Str(root, "refresh_token"))
	res := &AccountLoginResult{
		AccessToken:  ak,
		RefreshToken: rt,
		UserID:       firstNonEmpty(jx.Str(cred, "user_id"), jx.Str(cred, "uid"), jx.Str(root, "user_id")),
		UserName:     firstNonEmpty(jx.Str(cred, "user_name"), jx.Str(cred, "nickname"), "华为云"),
		ExpiresAt:    exp,
	}
	blob := map[string]any{
		"ak": ak, "sk": sk, "st": st, "exp": exp, "rt": rt,
		"cv": sess.verifier, "jwk": sess.jwk,
		"uid": res.UserID, "nick": res.UserName, "cid": codeartsCID,
	}
	if b, e := json.Marshal(blob); e == nil {
		res.Cookie = string(b)
	}
	return res, nil
}

// codeartsExchange 用授权码直接向华为 STS 换凭据——官方桌面客户端的主路径。
// 解包：m4249（C0763.java:1380-1445）：POST sts /v1/oauth2/tokens，
// form: client_id/code/code_verifier/grant_type/redirect_uri + DPoP 头；
// 响应解析：m4239（:1015）：access_key_id/secret_access_key/security_token/expiration。
// 使用场景：授权完成后浏览器被重定向到 127.0.0.1 回环（桌面客户端行为），
// 用户把地址栏链接粘回来，服务端用会话里保存的 verifier/JWK 完成换票。
func codeartsExchange(ctx context.Context, o *oauthStartResult, code string) (*AccountLoginResult, error) {
	tokURL := "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"
	key, err := DPoPKeyFromJWK(o.jwk)
	if err != nil {
		return nil, fmt.Errorf("DPoP 密钥恢复失败：%w", err)
	}
	dp, err := key.SignDPoP(http.MethodPost, tokURL, time.Now().Unix())
	if err != nil {
		return nil, fmt.Errorf("DPoP 签名失败：%w", err)
	}
	redirect := codeartsLoopbackRedirect()
	if o.loopbackPort > 0 && o.loopbackPort != codeartsLoopbackPort {
		redirect = fmt.Sprintf("http://127.0.0.1:%d/oauth/callback", o.loopbackPort)
	}
	form := []byte(url.Values{
		"client_id":     {codeartsCID},
		"code":          {code},
		"code_verifier": {o.verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirect},
	}.Encode())
	resp, data, err := httpx.Do(ctx, http.MethodPost, tokURL, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"DPoP":         dp,
		"Accept":       "application/json",
	}, form)
	if err != nil {
		return nil, fmt.Errorf("STS 换票网络异常：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("STS 换票 HTTP %d：%s（授权码可能已被使用或过期，请重新授权）", resp.StatusCode, truncate(string(data), 160))
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("STS 响应非 JSON：%s", truncate(string(data), 120))
	}
	// 响应形状与 ticket 轮询一致：credential / credentials / result / 顶层四种包装。
	cred := jx.Map(root["credentials"])
	if cred == nil {
		cred = jx.Map(root["credential"])
	}
	if cred == nil {
		if arr := jx.Maps(root, "credentials"); len(arr) > 0 {
			cred = arr[0]
		}
	}
	if cred == nil {
		cred = jx.Map(root["result"])
	}
	if cred == nil {
		cred = root
	}
	ak := firstNonEmpty(jx.Str(cred, "access_key_id"), jx.Str(cred, "accessKeyId"), jx.Str(cred, "access"))
	sk := firstNonEmpty(jx.Str(cred, "secret_access_key"), jx.Str(cred, "secretAccessKey"), jx.Str(cred, "secret"))
	st := firstNonEmpty(jx.Str(cred, "security_token"), jx.Str(cred, "securityToken"), jx.Str(cred, "securitytoken"))
	if ak == "" || sk == "" {
		return nil, fmt.Errorf("STS 响应缺凭据字段：%s", truncate(string(data), 160))
	}
	exp := firstNonEmpty(jx.Str(cred, "expiration"), jx.Str(cred, "expires_at"), jx.Str(cred, "expiresAt"))
	rt := firstNonEmpty(jx.Str(root, "refresh_token"), jx.Str(cred, "refresh_token"))
	res := &AccountLoginResult{
		AccessToken:  ak,
		RefreshToken: rt,
		UserID:       firstNonEmpty(jx.Str(root, "user_id"), jx.Str(root, "uid"), jx.Str(cred, "user_id")),
		UserName:     firstNonEmpty(jx.Str(root, "user_name"), jx.Str(root, "nickname"), "华为云"),
		ExpiresAt:    exp,
	}
	blob := map[string]any{
		"ak": ak, "sk": sk, "st": st, "exp": exp, "rt": rt,
		"cv": o.verifier, "jwk": o.jwk,
		"uid": res.UserID, "nick": res.UserName, "cid": codeartsCID,
	}
	if b, e := json.Marshal(blob); e == nil {
		res.Cookie = string(b)
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// trae（字节）—— 授权码经中转站回调，服务端换票
// ---------------------------------------------------------------------------

// traeStart：本地随机 machine/device/state，构造授权 URL（回调指向中转站）。
// 解包：C0091.java:118-184；g80.java:254-258
func traeStart(callbackURL string) (*oauthStartResult, error) {
	machineID, err := randomURLSafe(16)
	if err != nil {
		return nil, err
	}
	deviceID, err := randomURLSafe(16)
	if err != nil {
		return nil, err
	}
	state, err := randomURLSafe(16)
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"login_version":     {"1"},
		"auth_from":         {"web"},
		"login_channel":     {"native_ide"},
		"plugin_version":    {"2.3.62834"},
		"auth_type":         {"local"},
		"client_id":         {traeClientID},
		"redirect":          {"0"},
		"state":             {state},
		"auth_callback_url": {callbackURL},
		"machine_id":        {machineID},
		"device_id":         {deviceID},
		"x_device_id":       {deviceID},
		"x_machine_id":      {machineID},
		"x_device_brand":    {"Apple"},
		"x_device_type":     {"macos"},
		"x_os_version":      {"macOS 15.7.4"},
		"x_app_version":     {"0.1.52"},
		"x_app_type":        {"stable"},
	}
	authURL := traeAuthHost + "/authorization?" + q.Encode()
	return &oauthStartResult{
		authURL: authURL, interval: 3, expiresIn: 600,
		hint:  "在弹出的 TRAE 官方页登录并同意授权；本页会自动获取凭据",
		state: state, machineID: machineID, deviceID: deviceID,
	}, nil
}

// traePoll：用 state 查中转站收到的回调（回调把 refreshToken 存进 session），
// 再 ExchangeToken 换 access_token。
// 解包：g80.java:43-94（ExchangeToken），:119-149（GetUserInfo）
func traePoll(ctx context.Context, sess *oauthStartResult) (*AccountLoginResult, error) {
	if sess.userCode == "" {
		// userCode 复用为回调拿到的 refreshToken（由 API 层写入）。
		return nil, errPending
	}
	body := url.Values{
		"ClientID":     {traeClientID},
		"RefreshToken": {sess.userCode},
		"ClientSecret": {"-"},
		"UserID":       {""},
	}.Encode()
	tokenURL := traeAPIHost + "/cloudide/api/v3/trae/oauth/ExchangeToken"
	resp, data, err := httpx.Do(ctx, http.MethodPost, tokenURL, map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"User-Agent":   "Trae/0.1.52",
	}, []byte(body))
	if err != nil {
		return nil, fmt.Errorf("TRAE 换票失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("TRAE 换票 HTTP %d：%s", resp.StatusCode, truncate(string(data), 160))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	res := jx.Map(root["Result"])
	if res == nil {
		res = jx.Map(root["result"])
	}
	tok := firstNonEmpty(jx.Str(res, "Token"), jx.Str(res, "token"))
	if tok == "" {
		return nil, errPending
	}
	rt := firstNonEmpty(jx.Str(res, "RefreshToken"), jx.Str(res, "refresh_token"), sess.userCode)
	exp := firstNonEmpty(jx.Str(res, "TokenExpireAt"), jx.Str(res, "token_expire_at"))
	return &AccountLoginResult{
		AccessToken: tok, RefreshToken: rt, UserName: "TRAE", ExpiresAt: exp,
	}, nil
}

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------

func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'))
	}) < 0
}
