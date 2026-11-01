package relay

// traeauth.go — TRAE 官方授权登录与 token 自动续期。
//
// 背景：签到要 Cloud-IDE-JWT。手动抄 token 有两个痛点——不好找（要在桌面 app
// 的 DevTools 里翻 Local Storage）、会过期（JWT 约 14 天，到期只能再抄一遍）。
// TRAE 自己有官方授权页（IDE 客户端走的就是这条）：授权完回传
// token + refresh token。拿着 refresh token 就能在服务端自动续期，
// 「抄 token」从每两周一次变成一次授权长期有效。
//
// 协议要点（逆向自官方客户端与开源实现，用的都是公开 app 常量，无用户数据）：
//
//	授权页  GET https://www.trae.cn/authorization?client_id=...&auth_callback_url=...
//	        回调只认 http://127.0.0.1:<port>/authorize（页面不接受别的回调形式），
//	        带 userJwt（token / refresh / 过期时间）与 userInfo（账号信息）
//	        两个 JSON query 参数回来。
//	续期    CN：POST /trae/api/v3/oauth/ExchangeToken，带 DeviceInfo +
//	        DeviceProof（设备 ECDSA P-256 私钥对
//	        "POST\n<路径>\n<client>\n<refresh>\n<时间戳>\n<nonce>" 的 SHA256 签名）。
//	        设备绑定续期不消耗 refresh token，授权一次≈永久；
//	        失败回退 POST /cloudide/api/v3/trae/oauth/ExchangeToken（经典换发，
//	        会轮换 refresh token）。Global 只有经典换发。
//
// 部署形态上的妥协：中转站跑在 NAS 上，浏览器里的 127.0.0.1 回调到不了服务端，
// 所以授权完由用户把地址栏里的回调链接复制回面板（那串链接里就带着全部凭证）。
// 社区开源实现（opencode-trae-auth）在本地起服务收回调，协议与此完全一致。

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TRAE 授权 realm。两套是完全不同的服务（域名、账号体系都不通），
// 一个 realm 的 token 在另一个 realm 上换不来任何东西。
const (
	TraeRealmCN     = "cn"     // www.trae.cn / api.trae.cn
	TraeRealmGlobal = "global" // www.trae.ai / growsg-normal.trae.ai
)

// TraeAuthSite 是一个 realm 的授权相关常量表（照官方客户端抄的）。
type TraeAuthSite struct {
	Realm          string
	Name           string // 展示名
	WebHost        string // 授权页
	AuthHost       string // 换 token 的 host
	ClientID       string // IDE 客户端 client_id
	IDEVersion     string // 授权页 x-app-version
	PluginVersion  string // 授权页 plugin_version
	Brand          string // 设备品牌（授权页 x-device-brand / DeviceInfo.DeviceBrand）
	DeviceDigits   int    // device_id 位数：CN 16、Global 19
	DeviceExchange bool   // CN 支持设备绑定续期
}

var (
	traeAuthSiteCN = TraeAuthSite{
		Realm:          TraeRealmCN,
		Name:           "TRAE 国内版",
		WebHost:        "https://www.trae.cn",
		AuthHost:       "https://api.trae.cn",
		ClientID:       "ono9krqynydwx5",
		IDEVersion:     "3.3.65",
		PluginVersion:  "2.3.24254",
		Brand:          "ASUS TUF Gaming A15 FA507RM_FA507RM",
		DeviceDigits:   16,
		DeviceExchange: true,
	}
	traeAuthSiteGlobal = TraeAuthSite{
		Realm:          TraeRealmGlobal,
		Name:           "TRAE 国际版",
		WebHost:        "https://www.trae.ai",
		AuthHost:       "https://growsg-normal.trae.ai",
		ClientID:       "ono9krqynydwx5",
		IDEVersion:     "3.5.51",
		PluginVersion:  "2.3.62834",
		Brand:          "ASUS TUF Gaming A15 FA507RM_FA507RM",
		DeviceDigits:   19,
		DeviceExchange: false,
	}
)

// TraeAuthSiteFor 按 realm 取站点表，缺省国内版。
func TraeAuthSiteFor(realm string) TraeAuthSite {
	if strings.EqualFold(strings.TrimSpace(realm), TraeRealmGlobal) {
		return traeAuthSiteGlobal
	}
	return traeAuthSiteCN
}

// ---------- 设备 ----------

// TraeNewDeviceID 生成一个 device_id：CN 16 位、Global 19 位数字，
// 首位 1-9（官方设备服务下发的就是这个形状）。
func TraeNewDeviceID(realm string) string {
	digits := TraeAuthSiteFor(realm).DeviceDigits
	if digits < 4 {
		digits = 16
	}
	var b strings.Builder
	b.WriteByte(byte('1' + rand.Intn(9)))
	for i := 1; i < digits; i++ {
		b.WriteByte(byte('0' + rand.Intn(10)))
	}
	return b.String()
}

// TraeNewMachineID 生成 32 位十六进制 machine_id。
func TraeNewMachineID() string {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		// crypto/rand 失败是系统级故障，退一步用时间熵也别返回空。
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// TraeNewDeviceKey 生成设备密钥对：ECDSA P-256（与官方客户端同款），
// 公钥 SPKI PEM 随续期请求上报，私钥 PKCS#8 PEM 留在库里给 DeviceProof 签名用。
// 私钥是整个续期机制的自证材料，泄露等于能冒充这个设备续期——只进 Meta，不外泄。
func TraeNewDeviceKey() (pubPEM, privPEM string, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("生成设备密钥失败：%v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("导出设备公钥失败：%v", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", "", fmt.Errorf("导出设备私钥失败：%v", err)
	}
	pubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))
	privPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))
	return pubPEM, privPEM, nil
}

// ---------- 授权页 URL ----------

// TraeAuthorizeURL 拼授权页链接。参数与官方客户端逐字一致（含那些看着像
// 遗留物的 login_version / auth_from / redirect）。回调地址由调用方给端口
// ——那台机器上并没有真服务，用户复制地址栏链接粘回面板就用。
func TraeAuthorizeURL(site TraeAuthSite, deviceID, machineID string, callbackPort int) string {
	q := url.Values{}
	q.Set("login_version", "1")
	q.Set("auth_from", "solo")
	q.Set("login_channel", "native_ide")
	q.Set("plugin_version", site.PluginVersion)
	q.Set("auth_type", "local")
	q.Set("client_id", site.ClientID)
	q.Set("redirect", "0")
	q.Set("login_trace_id", traeUUID())
	q.Set("auth_callback_url", fmt.Sprintf("http://127.0.0.1:%d/authorize", callbackPort))
	q.Set("machine_id", machineID)
	q.Set("device_id", deviceID)
	q.Set("x_device_id", deviceID)
	q.Set("x_machine_id", machineID)
	q.Set("x_device_brand", site.Brand)
	q.Set("x_device_type", "windows")
	q.Set("x_os_version", "Windows 10 Pro")
	q.Set("x_env", "")
	q.Set("x_app_version", site.IDEVersion)
	q.Set("x_app_type", "stable")
	q.Set("hide_saas_login", "false")
	return site.WebHost + "/authorization?" + q.Encode()
}

// ---------- 回调解析 ----------

// TraeCallback 是授权页回调链接里带回来的凭证与账号信息。
type TraeCallback struct {
	Token    string // Cloud-IDE-JWT 本体
	Refresh  string // refresh token（自动续期的凭据；老版页面可能不给）
	Expires  int64  // token 过期时间（unix 秒），0 = 链接里没写
	ClientID string // 授权页认定的 client（缺省用站点默认）
	UID      string
	Name     string // 账号昵称
	Host     string // 页面指定的 API host（已过滤，只认 TRAE 自家 https 域名）
	AuthHost string // 页面指定的续期 host（同上）
}

// TraeParseCallback 解析授权后地址栏里那串链接。
// 认两种参数形态：userJwt/userInfo 两个 JSON（现行页面），
// 以及 refreshToken/clientId/userId 等平铺回退参数（老页面）。
func TraeParseCallback(rawURL string) (*TraeCallback, error) {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return nil, fmt.Errorf("回调链接是空的")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("回调链接不是合法 URL：%v", err)
	}
	q := u.Query()
	if e := strings.TrimSpace(q.Get("error")); e != "" {
		msg := strings.TrimSpace(q.Get("error_description"))
		if msg == "" {
			msg = e
		}
		return nil, fmt.Errorf("授权页返回了错误：%s", msg)
	}
	jwtRaw := strings.TrimSpace(q.Get("userJwt"))
	infoRaw := strings.TrimSpace(q.Get("userInfo"))
	refreshFallback := strings.TrimSpace(q.Get("refreshToken"))
	if jwtRaw == "" && refreshFallback == "" {
		return nil, fmt.Errorf("链接里没有授权信息：既没有 userJwt 也没有 refreshToken——请确认复制的是授权完成后地址栏里的完整链接")
	}

	var jwtObj, infoObj map[string]any
	if jwtRaw != "" {
		if err := json.Unmarshal([]byte(jwtRaw), &jwtObj); err != nil {
			return nil, fmt.Errorf("userJwt 不是合法 JSON：%v", err)
		}
	}
	if infoRaw != "" {
		// userInfo 坏了不致命：丢个账号昵称而已，token 照用。
		_ = json.Unmarshal([]byte(infoRaw), &infoObj)
	}

	out := &TraeCallback{
		Token:    traeAnyString(traeField(jwtObj, "Token", "token")),
		Refresh:  traeAnyString(traeField(jwtObj, "RefreshToken", "refreshToken")),
		ClientID: traeAnyString(traeField(jwtObj, "ClientID", "clientId")),
		UID:      traeAnyString(traeField(infoObj, "UserID", "userId")),
		Name:     traeAnyString(traeField(infoObj, "ScreenName", "screenName")),
		Host:     traeSafeHost(q.Get("host")),
		AuthHost: traeSafeHost(q.Get("authHost")),
	}
	if out.Host == "" {
		out.Host = traeSafeHost(traeAnyString(traeField(infoObj, "Host", "host")))
	}
	if out.AuthHost == "" {
		out.AuthHost = traeSafeHost(q.Get("auth_host"))
		if out.AuthHost == "" {
			out.AuthHost = traeSafeHost(traeAnyString(traeField(infoObj, "AuthHost", "authHost")))
		}
	}
	if out.Refresh == "" {
		out.Refresh = refreshFallback
	}
	if out.ClientID == "" {
		out.ClientID = strings.TrimSpace(q.Get("clientId"))
	}
	if out.UID == "" {
		out.UID = strings.TrimSpace(q.Get("userId"))
	}
	out.Expires = traeWhenAny(traeField(jwtObj, "TokenExpireAt", "tokenExpireAt"))
	if out.Expires == 0 {
		out.Expires = traeJWTExpires(out.Token)
	}
	if out.Token == "" && out.Refresh == "" {
		return nil, fmt.Errorf("授权页既没给 token 也没给 refresh token")
	}
	return out, nil
}

// traeSafeHost 只认 https 的 TRAE 自家域名。回调里的 host 会原样拿去发
// refresh token，乱认主机等于把令牌送人——宁可忽略用默认域名。
func traeSafeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if !strings.HasPrefix(h, "https://") {
		return ""
	}
	host := strings.TrimSuffix(strings.TrimPrefix(h, "https://"), "/")
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	for _, d := range []string{"trae.cn", "trae.ai", "mchost.guru"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			return h
		}
	}
	return ""
}

// ---------- 换 token ----------

// TraeAuthCred 是一份可换 token 的凭证：授权回调拿到的，或库里存的。
type TraeAuthCred struct {
	Token     string
	Refresh   string
	ClientID  string
	DeviceID  string
	MachineID string
	PubPEM    string // 设备公钥（SPKI PEM）
	PrivPEM   string // 设备私钥（PKCS#8 PEM）
	Solo      bool   // SOLO 绑定（平台码不同），否则 IDE 绑定
	Proxy     string // 可选代理出口
}

// TraeTokenResult 是换回来的新 token。Refresh 为空表示上游没轮换，
// 调用方沿用旧 refresh。
type TraeTokenResult struct {
	Token    string
	Refresh  string
	Expires  time.Time
	ClientID string
	UID      string
	Name     string
	Host     string
	AuthHost string
}

// TraeExchange 拿一份凭证换新 token。路径选择：
//
//  1. 只有 refresh 没有 token（授权页只回了 refresh）：先经典换发一个出来；
//  2. CN 且有设备密钥：设备绑定续期——不消耗 refresh，一次授权长期有效；
//  3. 绑定失败（网络抖动或被拒都算）：回退经典换发（会轮换 refresh）；
//  4. Global 或没有设备密钥：只能经典换发；
//  5. 只有 token 什么都不能换：原样返回（调用方自己想办法）。
//
// 副作用告知：续期会让该账号的其他客户端（IDE）登录失效——这是官方
// 单设备令牌策略决定的，开源实现也一样。JWT 14 天有效，实际约 13 天踢一次。
func TraeExchange(ctx context.Context, site TraeAuthSite, cred TraeAuthCred) (*TraeTokenResult, error) {
	cred.Token = strings.TrimSpace(cred.Token)
	cred.Refresh = strings.TrimSpace(cred.Refresh)
	if cred.Token == "" && cred.Refresh == "" {
		return nil, fmt.Errorf("TRAE 授权凭证为空：没有 token 也没有 refresh token")
	}
	if cred.ClientID == "" {
		cred.ClientID = site.ClientID
	}

	bindable := site.DeviceExchange && cred.PrivPEM != "" && cred.PubPEM != "" &&
		cred.DeviceID != "" && cred.MachineID != ""

	// 只有 refresh 没有 token（授权页只回了 refresh）：先经典换发一个出来。
	// 不能再绑（Global/无密钥）的话，这个结果就是最终结果。
	var classicRes *TraeTokenResult
	if cred.Token == "" {
		r, err := traeExchangeClassic(ctx, site.AuthHost, cred.ClientID, cred.Refresh, cred.Proxy)
		if err != nil {
			return nil, err
		}
		classicRes = r
		cred.Token = r.Token
		if r.Refresh != "" {
			cred.Refresh = r.Refresh
		}
		if r.ClientID != "" {
			cred.ClientID = r.ClientID
		}
		if !bindable {
			return r, nil
		}
	}

	// CN 且有设备密钥：设备绑定续期——不消耗 refresh，一次授权长期有效。
	if bindable {
		if r, err := traeExchangeBound(ctx, site, cred); err == nil {
			return r, nil
		}
		// 绑定失败：手头有经典换发的结果就直接用，否则现换一个
		//（经典换发会轮换 refresh，但总比续不上强）。
		if classicRes != nil {
			return classicRes, nil
		}
		if cred.Refresh != "" {
			return traeExchangeClassic(ctx, site.AuthHost, cred.ClientID, cred.Refresh, cred.Proxy)
		}
	}

	// 没得换（Global 无 refresh、或 CN 绑定失败又没 refresh）：token 照用。
	if cred.Refresh == "" && cred.Token != "" {
		return &TraeTokenResult{
			Token:    cred.Token,
			ClientID: cred.ClientID,
			Expires:  traeResolveExpires(nil, cred.Token),
		}, nil
	}
	return traeExchangeClassic(ctx, site.AuthHost, cred.ClientID, cred.Refresh, cred.Proxy)
}

// traeExchangeClassic 经典换发：POST /cloudide/api/v3/trae/oauth/ExchangeToken。
// 会轮换 refresh token（作废旧、发新），Global 只有这一条路。
func traeExchangeClassic(ctx context.Context, host, clientID, refresh, proxy string) (*TraeTokenResult, error) {
	if strings.TrimSpace(refresh) == "" {
		return nil, fmt.Errorf("TRAE 经典换发缺少 refresh token")
	}
	code, raw, err := traeAuthRequest(ctx, proxy, strings.TrimRight(host, "/")+
		"/cloudide/api/v3/trae/oauth/ExchangeToken", nil, map[string]any{
		"ClientID":     clientID,
		"RefreshToken": refresh,
		"ClientSecret": "-",
		"UserID":       "",
	})
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, traeExchangeHTTPErr("经典换发", code, raw)
	}
	r, ok, perr := traeParseExchangeResult(raw)
	if perr != nil {
		return nil, perr
	}
	if !ok || r.Token == "" {
		return nil, traeRejected("经典换发未返回 token（HTTP %d）：%s", code, truncate(string(raw), 200))
	}
	if r.Refresh == "" {
		r.Refresh = refresh // 上游没轮换就沿用旧的
	}
	return r, nil
}

// traeExchangeBound 设备绑定续期：POST /trae/api/v3/oauth/ExchangeToken。
// 请求带 DeviceInfo（设备身份证）与 DeviceProof（私钥签名自证），
// 上游验过就把 token 续上且不消耗 refresh token。
func traeExchangeBound(ctx context.Context, site TraeAuthSite, cred TraeAuthCred) (*TraeTokenResult, error) {
	clientID, platform, version := traeBindClient(cred.Solo)
	path := "/trae/api/v3/oauth/ExchangeToken"
	at := time.Now().Unix()
	nonce := traeNonce()
	sig, err := traeDeviceProof(cred.PrivPEM, path, clientID, cred.Refresh, at, nonce)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	if cred.Token != "" {
		headers["Authorization"] = "Cloud-IDE-JWT " + cred.Token
	}
	code, raw, err := traeAuthRequest(ctx, cred.Proxy, strings.TrimRight(site.AuthHost, "/")+path, headers, map[string]any{
		"ClientID":     clientID,
		"ClientSecret": "",
		"RefreshToken": cred.Refresh,
		"DeviceInfo": map[string]any{
			"DeviceID":        cred.DeviceID,
			"MachineID":       cred.MachineID,
			"PlatformCode":    platform,
			"DeviceType":      "PC",
			"DeviceName":      "",
			"DeviceModel":     "",
			"ClientVersion":   version,
			"DevicePublicKey": cred.PubPEM,
			"DeviceBrand":     site.Brand,
			"DeviceCPU":       "AMD",
			"OSInfo":          "Windows",
			"OSVersion":       "10.0.22631",
		},
		"DeviceProof": map[string]any{
			"Signature": sig,
			"Timestamp": at,
			"Nonce":     nonce,
		},
		"IDEVersion": version,
	})
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, traeExchangeHTTPErr("设备绑定续期", code, raw)
	}
	r, ok, perr := traeParseExchangeResult(raw)
	if perr != nil {
		return nil, perr
	}
	if !ok || r.Token == "" {
		return nil, traeRejected("设备绑定续期未返回 token（HTTP %d）：%s", code, truncate(string(raw), 200))
	}
	if r.Refresh == "" {
		r.Refresh = cred.Refresh // CN 绑定续期不轮换 refresh，沿用
	}
	return r, nil
}

// traeBindClient 按 SOLO / IDE 取绑定用的 client 三件套（平台码决定服务端
// 按哪个客户端形态续期）。
func traeBindClient(solo bool) (clientID, platform, version string) {
	if solo {
		return "en1oxy7wnw8j9n", "SOLO_PC", "0.1.64"
	}
	return "ono9krqynydwx5", "IDE_PC", "3.3.99"
}

// traeDeviceProof 生成 DeviceProof：设备私钥对
// "POST\n<路径>\n<client>\n<refresh>\n<unix秒>\n<nonce>" 的
// ECDSA-SHA256 签名（DER，base64）——与官方客户端的签名串逐字一致。
func traeDeviceProof(privPEM, path, clientID, refresh string, at int64, nonce string) (string, error) {
	block, _ := pem.Decode([]byte(privPEM))
	if block == nil {
		return "", fmt.Errorf("TRAE 设备私钥不是合法 PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("TRAE 设备私钥解析失败：%v", err)
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return "", fmt.Errorf("TRAE 设备私钥不是 ECDSA 密钥")
	}
	text := strings.Join([]string{
		"POST", path, clientID, refresh, strconv.FormatInt(at, 10), nonce,
	}, "\n")
	digest := sha256.Sum256([]byte(text))
	sig, err := ecdsa.SignASN1(crand.Reader, ec, digest[:])
	if err != nil {
		return "", fmt.Errorf("TRAE 设备签名失败：%v", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// traeAuthRequest 发一次授权/续期请求，返回 HTTP 状态码与响应体。
func traeAuthRequest(ctx context.Context, proxy, url string, headers map[string]string, body any) (int, []byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: TransportForProxy(proxy), Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if rerr != nil {
		return resp.StatusCode, nil, rerr
	}
	return resp.StatusCode, raw, nil
}

// ---------- 响应解析 ----------

// traeExchangePayload 覆盖 ExchangeToken 响应体。字段名大小写混用
// （Token/token、Result/result），Go 的 json 匹配大小写不敏感，一个 tag 全覆盖。
// UserInfo 可能是对象也可能是 JSON 字符串，用 RawMessage 两种都接。
type traeExchangePayload struct {
	Token         string          `json:"Token"`
	RefreshToken  string          `json:"RefreshToken"`
	TokenExpireAt json.RawMessage `json:"TokenExpireAt"`
	ClientID      string          `json:"ClientID"`
	UserInfo      json.RawMessage `json:"UserInfo"`
}

// traeParseExchangeResult 解析换 token 的响应。Result 包裹与平铺两种形态都认。
// 返回 ok=false 表示「响应没内容」——由调用方按拒绝处理。
func traeParseExchangeResult(raw []byte) (*TraeTokenResult, bool, error) {
	var wrapped struct {
		Result *traeExchangePayload `json:"Result"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Result != nil {
		return traePayloadResult(wrapped.Result)
	}
	var flat traeExchangePayload
	if err := json.Unmarshal(raw, &flat); err != nil {
		return nil, false, fmt.Errorf("TRAE 换 token 响应解析失败：%v", err)
	}
	return traePayloadResult(&flat)
}

func traePayloadResult(p *traeExchangePayload) (*TraeTokenResult, bool, error) {
	out := &TraeTokenResult{
		Token:    strings.TrimSpace(p.Token),
		Refresh:  strings.TrimSpace(p.RefreshToken),
		ClientID: strings.TrimSpace(p.ClientID),
		Expires:  traeResolveExpires(p.TokenExpireAt, p.Token),
	}
	var info map[string]any
	if len(p.UserInfo) > 0 {
		if err := json.Unmarshal(p.UserInfo, &info); err != nil {
			// UserInfo 可能是 JSON 字符串，剥一层再解。
			var s string
			if err2 := json.Unmarshal(p.UserInfo, &s); err2 == nil {
				_ = json.Unmarshal([]byte(s), &info)
			}
		}
	}
	out.UID = traeAnyString(traeField(info, "UserID", "userId"))
	out.Name = traeAnyString(traeField(info, "ScreenName", "screenName"))
	out.Host = traeSafeHost(traeAnyString(traeField(info, "Host", "host")))
	out.AuthHost = traeSafeHost(traeAnyString(traeField(info, "AuthHost", "authHost")))
	if out.Token == "" {
		return out, false, nil
	}
	return out, true, nil
}

// traeResolveExpires 定 token 过期时间，三级兜底：
// 响应里的 TokenExpireAt → JWT 自带 exp 声明 → 按 14 天有效期倒推 13 天
// （宁可早一天续，也别因为不知道过期时间而永远不续）。
func traeResolveExpires(expireAtRaw json.RawMessage, token string) time.Time {
	if at := traeWhenRaw(expireAtRaw); at > 0 {
		return time.Unix(at, 0)
	}
	if at := traeJWTExpires(token); at > 0 {
		return time.Unix(at, 0)
	}
	return time.Now().Add(13 * 24 * time.Hour)
}

// traeWhenRaw 解析 TokenExpireAt 原始 JSON：数字 / 数字串 / RFC3339 都可能，
// 秒/毫秒时间戳都认。
func traeWhenRaw(raw json.RawMessage) int64 {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		if i, err := n.Int64(); err == nil {
			return traeNormalizeEpoch(i)
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return traeNormalizeEpoch(i)
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// traeWhenAny 解析回调 userJwt 里的 TokenExpireAt（已 decoded 的 any）。
func traeWhenAny(v any) int64 {
	switch t := v.(type) {
	case float64:
		return traeNormalizeEpoch(int64(t))
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return traeNormalizeEpoch(i)
		}
	case string:
		s := strings.TrimSpace(t)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return traeNormalizeEpoch(i)
		}
		if ts, err := time.Parse(time.RFC3339, s); err == nil {
			return ts.Unix()
		}
	}
	return 0
}

// traeNormalizeEpoch 兼容秒 / 毫秒时间戳。
func traeNormalizeEpoch(v int64) int64 {
	if v > 1e12 {
		return v / 1000
	}
	return v
}

// traeJWTExpires 从 JWT 中段解出 exp 声明（unix 秒）。Cloud-IDE-JWT 是标准
// JWT，exp 必有；解析不了返回 0，由调用方兜底。
func traeJWTExpires(token string) int64 {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

// ---------- 错误判据 ----------

// TraeAuthRejected 判断错误是否「refresh token 被上游拒绝」——重试无意义，
// 只能让用户重新走授权。与 TraeAuthExpired（1001）是两个不同场景：
// 1001 是 token 过期，被拒是 refresh 本身死了。
func TraeAuthRejected(err error) bool {
	return err != nil && strings.Contains(err.Error(), "trae auth rejected")
}

func traeRejected(format string, args ...any) error {
	return fmt.Errorf("trae auth rejected: "+format, args...)
}

// traeExchangeHTTPErr 把换 token 的 HTTP 失败分类：4xx 基本等于刷新令牌被拒
// （永久），5xx/429/408 算抖动（下轮还能试）。
func traeExchangeHTTPErr(what string, code int, raw []byte) error {
	msg := truncate(string(raw), 200)
	if code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
		return traeRejected("%s被拒（HTTP %d）：%s", what, code, msg)
	}
	return fmt.Errorf("TRAE %s失败：HTTP %d：%s", what, code, msg)
}

// ---------- 小工具 ----------

func traeField(m map[string]any, names ...string) any {
	for _, n := range names {
		if v, ok := m[n]; ok && v != nil {
			return v
		}
	}
	return nil
}

func traeAnyString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case json.Number:
		return t.String()
	}
	return ""
}

func traeNonce() string {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// traeUUID 生成一个 UUID v4 形状的串（授权页 login_trace_id 要的）。
func traeUUID() string {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
