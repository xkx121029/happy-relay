// Package officeace 复刻华为云果办 OfficeAce（渠道 ID: officeace）的反代逻辑。
// 来源: l0.java。chat/models 用 Basic(appKey:appSecret)，辅助接口用 V11-HMAC-SHA256，
// 换票走华为云 STS + DPoP。
package officeace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/hwsign"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultGateway = "https://modelgw-0004.officeace.cn-southwest-2.huaweicloud-agentarts.com"
	defaultHost    = "https://agentarts.cn-southwest-2.myhuaweicloud.com"
	defaultSTSHost = "https://sts.cn-north-4.myhuaweicloud.com"
	epChat         = "/v2/chat/completions"
	epModels       = "/v2/models"
	epRefresh      = "/v1/oauth2/tokens"
	epPermValidate = "/v1/claw/client-permission-validate"
	epSubscribe    = "/v1/claw/client-subscription"
	uaValue        = "CodeArts-Agent/1.0 (Windows NT 10.0; Win64; x64)"
	// MaaS 凭据走网页控制台同源，出站 UA 必须是浏览器形态，否则网关按第三方客户端 403。
	webUAValue = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "officeace" }

// DefaultModel 由上游列表决定。
func (a *Adapter) DefaultModel() string { return "" }

// gateway 复刻 m1268：去掉结尾 "/" 与 "/v2"。
func gateway(acc *channel.Account) string {
	gw := acc.Conf("gateway", util.NonEmpty(acc.Gateway, defaultGateway))
	gw = strings.TrimRight(gw, "/")
	gw = strings.TrimSuffix(gw, "/v2")
	return gw
}

func stsHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("stsHost", defaultSTSHost), "/")
}

// basicAuthOf 复刻 m1257（appKey:appSecret 的 Basic 头）。
func basicAuthOf(appKey, appSecret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(appKey+":"+appSecret))
}

// ensureAppKey 拿到可用的 Basic 凭据：Meta 里有就直接用；缺失时用 STS
// ak/sk/st 现场做一次权限校验自愈（老渠道登录时漏存 app_key 的补救路径）。
func (a *Adapter) ensureAppKey(ctx context.Context, acc *channel.Account) (appKey, appSecret, gw string, err error) {
	appKey, appSecret, gw = acc.AppKey, acc.AppSecret, gateway(acc)
	if appKey != "" && appSecret != "" {
		return appKey, appSecret, gw, nil
	}
	if acc.AK == "" || acc.SK == "" {
		return "", "", "", channel.NewError(http.StatusUnauthorized, nil,
			"果办缺少 appKey/appSecret（也没有 STS ak/sk 可自愈，请重新登录）")
	}
	// 优先走「接入模型」写入口拿 Basic 凭据；老账号没接入 MaaS 时只有它能补发。
	// 只读的权限校验作为兜底（部分账号 model_info 已存在，无需写操作）。
	k, s, g, verr := SubscribeClientModelInfo(ctx, acc.Conf("host", defaultHost), acc.AK, acc.SK, acc.ST, acc.ProjectID)
	if verr != nil {
		k, s, g, _, verr = PermissionValidate(ctx, acc.Conf("host", defaultHost), acc.AK, acc.SK, acc.ST, acc.ProjectID)
		if verr != nil {
			return "", "", "", verr
		}
	}
	if g != "" {
		gw = g
	}
	acc.AppKey, acc.AppSecret, acc.Gateway = k, s, gw
	return k, s, gw, nil
}

// SubscribeClientModelInfo 调果办「接入模型」（POST /v1/claw/client-subscription）
// 让云端给账号补发 model_auth_info。这是拿 Basic(appKey:appSecret) 的写入口：
// client-permission-validate 只是只读检查，未接入 MaaS 时 subscription=null，
// 永远不会下发那两个值。实测（2026-12-05，线上账号 GT-xkx1029）本端点返回
// model_info.model_auth_info.model_app_key/model_app_secret 各 32 位 + 新网关地址。
//
// 注意两点（与只读权限校验不同）：
//   - 签名头里不能带 X-Sdk-Content-Sha256，否则报 APIGW.0301 body hash mismatch；
//   - User-Agent 必须浏览器形态且不参与签名（hwsign.SDK 之后单独赋值）。
func SubscribeClientModelInfo(ctx context.Context, host, ak, sk, st, pid string) (appKey, appSecret, gateway string, err error) {
	host = strings.TrimRight(host, "/")
	rawURL := host + epSubscribe
	body := []byte("{}")
	extra := map[string]string{
		"Content-Type":        "application/json;charset=utf8",
		"x-subscription-type": "v2",
	}
	if pid != "" {
		extra["X-Project-ID"] = pid
	}
	h := hwsign.SDK(http.MethodPost, rawURL, extra, body, ak, sk, st, hwsign.Options{NoContentSHA: true})
	h["User-Agent"] = webUAValue
	resp, data, err := httpx.Do(ctx, http.MethodPost, rawURL, h, body)
	if err != nil {
		return "", "", "", channel.NewError(http.StatusBadGateway, nil, "果办接入模型请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "", "", "", channel.NewError(http.StatusBadGateway, nil, "果办接入模型返回非 JSON")
	}
	mi := jx.Map(root["model_info"])
	if mi == nil {
		mi = jx.Map(jx.Map(root["subscription"])["model_info"])
	}
	auth := jx.Map(mi["model_auth_info"])
	appKey = jx.Str(auth, "model_app_key")
	appSecret = jx.Str(auth, "model_app_secret")
	if appKey == "" || appSecret == "" {
		return "", "", "", channel.NewError(http.StatusBadGateway, nil,
			"果办接入模型未返回 model_app_key/model_app_secret（账号可能未开通 MaaS）")
	}
	if base := jx.Str(mi, "model_api_url_base"); base != "" {
		if !strings.HasPrefix(base, "http") {
			base = "https://" + base
		}
		gateway = strings.TrimRight(base, "/")
	}
	return appKey, appSecret, gateway, nil
}

// subscriptionStatus 查网关域的 /v1/subscription（V11 签名），返回
// subscribe_status；查询失败返回空串（不阻断主流程）。
func subscriptionStatus(ctx context.Context, ak, sk, st, pid string) string {
	host := strings.TrimPrefix(defaultGateway, "https://")
	rawURL := "https://" + host + "/v1/subscription"
	h := hwsign.V11(http.MethodGet, rawURL, map[string]string{
		"x-subscription-type": "v2",
	}, nil, ak, sk, st, pid, "")
	resp, data, err := httpx.Do(ctx, http.MethodGet, rawURL, h, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	return jx.Str(root, "subscribe_status")
}

// PermissionValidate 果办爪客户端权限校验（l0.java:2870-2928 / 3277-3333）：
// GET {host}/v1/claw/client-permission-validate，SDK-HMAC-SHA256 签名。
// 响应 subscription.model_info 里带 Basic 鉴权用的 model_app_key /
// model_app_secret，以及网关 model_api_url_base。换票只产出 STS ak/sk/st，
// Basic 鉴权凭据必须靠这一步拿到——漏掉它 Models/Chat 全部 401。
func PermissionValidate(ctx context.Context, host, ak, sk, st, pid string) (appKey, appSecret, gateway, userName string, err error) {
	host = strings.TrimRight(host, "/")
	rawURL := host + epPermValidate
	extra := map[string]string{"Content-Type": "application/json;charset=utf8"}
	if pid != "" {
		extra["X-Project-ID"] = pid
	}
	h := hwsign.SDK(http.MethodGet, rawURL, extra, nil, ak, sk, st, hwsign.Options{})
	resp, data, err := httpx.Do(ctx, http.MethodGet, rawURL, h, nil)
	if err != nil {
		return "", "", "", "", channel.NewError(http.StatusBadGateway, nil, "果办权限校验请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", "", channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "", "", "", "", channel.NewError(http.StatusBadGateway, nil, "果办权限校验返回非 JSON")
	}
	// l0.java:2998-3005：model_info 是响应根级字段（model_info.model_auth_info.
	// model_app_key），subscription 只承载 account_id/user_name 等用户信息。
	// 旧版本若把 model_info 放在 subscription 下，这里也兜底兼容。
	mi := jx.Map(root["model_info"])
	sub := jx.Map(root["subscription"])
	if mi == nil {
		mi = jx.Map(sub["model_info"])
	}
	auth := jx.Map(mi["model_auth_info"])
	appKey = jx.Str(auth, "model_app_key")
	appSecret = jx.Str(auth, "model_app_secret")
	if appKey == "" || appSecret == "" {
		// 区分「未订阅」与「字段变更」：/v1/subscription（网关域）能查到状态。
		if status := subscriptionStatus(ctx, ak, sk, st, pid); status == "UNSUBSCRIBED" {
			return "", "", "", "", channel.NewError(http.StatusForbidden, nil,
				"该华为云账号未订阅果办模型服务（subscribe_status=UNSUBSCRIBED），请到果办应用/华为云控制台开通后再试")
		}
		snippet := string(data)
		if len(snippet) > 300 {
			snippet = snippet[:300] + "…"
		}
		return "", "", "", "", channel.NewError(http.StatusBadGateway, nil,
			"果办权限校验响应缺少 model_app_key/model_app_secret（可能未开通模型权限），响应："+snippet)
	}
	if base := jx.Str(mi, "model_api_url_base"); base != "" {
		if !strings.HasPrefix(base, "http") {
			base = "https://" + base
		}
		gateway = strings.TrimRight(base, "/")
	}
	userName = util.NonEmpty(jx.Str(sub, "user_name"), jx.Str(root, "user_name"))
	return appKey, appSecret, gateway, userName, nil
}

// Chat 聊天反代（Basic 鉴权，SSE 透传）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	appKey, appSecret, gw, err := a.ensureAppKey(ctx, acc)
	if err != nil {
		return nil, err
	}
	body := req.Clone()
	body.Set("stream", true)
	body.Delete("max_completion_tokens")

	h := map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "text/event-stream",
		"Authorization": basicAuthOf(appKey, appSecret),
		"User-Agent":    acc.Conf("ua", uaValue),
	}
	resp, err := httpx.DoStream(ctx, http.MethodPost, gw+acc.Conf("epChat", epChat), h, body.JSON())
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "果办请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	appKey, appSecret, gw, err := a.ensureAppKey(ctx, acc)
	if err != nil {
		return nil, err
	}
	h := map[string]string{
		"Authorization": basicAuthOf(appKey, appSecret),
		"Accept":        "application/json",
		"User-Agent":    acc.Conf("ua", uaValue),
	}
	resp, data, err := httpx.Do(ctx, http.MethodGet, gw+acc.Conf("epModels", epModels), h, nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "果办模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "果办模型列表返回非 JSON")
	}
	items := jx.PickMaps(root, "data", "models", "data.models")
	out := make([]oai.Model, 0, len(items))
	for _, it := range items {
		id := util.NonEmpty(jx.Str(it, "model_name"), jx.Str(it, "id"), jx.Str(it, "name"))
		if id == "" {
			continue
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "officeace"}
		m.Name = util.NonEmpty(jx.Str(it, "display_name"), jx.Str(it, "name"), id)
		m.Description = jx.Str(it, "description")
		m.MaxInputTokens = jx.Int(it, "context_length", "max_input_tokens")
		m.MaxOutputTokens = jx.Int(it, "max_tokens", "max_output_tokens")
		out = append(out, m)
	}
	return out, nil
}

// Refresh STS 换票（form-urlencoded + DPoP）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	rt := util.NonEmpty(acc.RefreshToken, acc.Cookie)
	if rt == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "果办缺少 refresh_token")
	}
	if acc.JWK == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "果办缺少 DPoP 私钥 jwk")
	}
	rawURL := stsHost(acc) + acc.Conf("epRefresh", epRefresh)
	dpop, err := util.DPoPJWT(acc.JWK, http.MethodPost, rawURL)
	if err != nil {
		return nil, channel.NewError(http.StatusBadRequest, nil, "果办 DPoP 签名失败: "+err.Error())
	}
	cid := util.NonEmpty(acc.ClientID, "pdp5_for_agentarts")
	form := "client_id=" + url.QueryEscape(cid) +
		"&grant_type=refresh_token" +
		"&refresh_token=" + url.QueryEscape(rt)
	h := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"DPoP":         dpop,
		"User-Agent":   acc.Conf("ua", uaValue),
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, rawURL, h, []byte(form))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "果办换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	cred := jx.Map(root["credentials"])
	ak := util.NonEmpty(jx.Str(cred, "access_key_id"), jx.Str(cred, "accessKeyId"))
	if ak == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "果办换票响应缺少 credentials")
	}
	pid := util.NonEmpty(jx.Str(cred, "project_id"), jx.Str(root, "project_id"))
	acc.AK, acc.SK, acc.ST, acc.ProjectID = ak,
		util.NonEmpty(jx.Str(cred, "secret_access_key"), jx.Str(cred, "secretAccessKey")),
		util.NonEmpty(jx.Str(cred, "security_token"), jx.Str(cred, "securityToken")),
		pid
	acc.RefreshToken = util.NonEmpty(jx.Str(root, "refresh_token"), rt)
	set := &channel.TokenSet{
		AccessToken:  ak,
		RefreshToken: acc.RefreshToken,
		Extra: map[string]string{
			"ak":  acc.AK,
			"sk":  acc.SK,
			"st":  acc.ST,
			"exp": jx.Str(cred, "expiration"),
			"pid": pid,
		},
	}
	// 顺手做一次权限校验：把 Basic 鉴权用的 app_key/app_secret 与网关一并
	// 落库（RefreshProvider 会把 Extra 写进 Meta）。失败不阻断换票——STS
	// 仍要持久化，凭据缺口留给 Models/Chat 的自愈路径补。
	log.Printf("[officeace] 换票成功 exp=%s pid=%q", set.Extra["exp"], pid)
	k, s, g, verr := SubscribeClientModelInfo(ctx, acc.Conf("host", defaultHost), acc.AK, acc.SK, acc.ST, pid)
	if verr != nil {
		k, s, g, _, verr = PermissionValidate(ctx, acc.Conf("host", defaultHost), acc.AK, acc.SK, acc.ST, pid)
	}
	if verr == nil {
		set.Extra["app_key"], set.Extra["app_secret"], set.Extra["gateway"] = k, s, g
		acc.AppKey, acc.AppSecret, acc.Gateway = k, s, g
		show := k
		if len(show) > 6 {
			show = show[:6]
		}
		log.Printf("[officeace] MaaS 凭据获取成功，appKey=%s… gateway=%s", show, g)
	} else {
		log.Printf("[officeace] MaaS 凭据获取失败：%v", verr)
	}
	return set, nil
}
