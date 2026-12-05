// Package codearts 复刻华为云 CodeArts / 码道（渠道 ID: codearts）的反代逻辑。
// 来源: C0763.java。鉴权是 STS 临时 AK/SK/ST 的 SDK-HMAC-SHA256 签名，失败时做 4 种变体重签。
package codearts

import (
	"context"
	"encoding/json"
	"io"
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
	defaultHost    = "https://snap-access.cn-north-4.myhuaweicloud.com"
	defaultSTSHost = "https://sts.cn-north-4.myhuaweicloud.com"
	epChat         = "/api/v2/chat/completions"
	epModels       = "/v1/model/builtin"
	epRefresh      = "/v1/oauth2/tokens"
	defaultModel   = "deepseek-v4.1-flash"
	appIDValue     = "CodeAgent3.0"
	agentType      = "PromptCenter"
	uaChat         = "codearts/1.0.0-1147257973136832"
	oauthClientID  = "codearts-agent"
)

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "codearts" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return defaultModel }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func stsHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("stsHost", defaultSTSHost), "/")
}

// request 复刻 O()：签名 -> 发请求 -> 失败时按 4 种变体重签。
// 若错误是 STS 过期（602），直接返回可读提示，不做变体重试。
func request(ctx context.Context, acc *channel.Account, method, rawURL string, extra map[string]string, body []byte) (int, http.Header, []byte, error) {
	variants := []hwsign.Options{
		{}, // 原样
		{DropST: true},
		{DropHost: true},
		{DropST: true, DropHost: true},
	}
	var lastBody []byte
	var lastStatus int
	var lastHeader http.Header
	for i, v := range variants {
		h := hwsign.SDK(method, rawURL, extra, body, acc.AK, acc.SK, acc.ST, v)
		resp, data, err := httpx.Do(ctx, method, rawURL, h, body)
		if err != nil {
			return 0, nil, nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 请求失败: "+err.Error())
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp.StatusCode, resp.Header, data, nil
		}
		lastStatus, lastHeader, lastBody = resp.StatusCode, resp.Header, data
		if i > 0 {
			continue
		}
		// 第一轮就报 STS 过期时不再尝试其他签名变体
		if isSTSExpired(data) {
			return lastStatus, lastHeader, lastBody, nil
		}
	}
	return lastStatus, lastHeader, lastBody, nil
}

// requestStream 与 request 相同，但成功时把活的响应体交出去（SSE 透传用）。
func requestStream(ctx context.Context, acc *channel.Account, method, rawURL string, extra map[string]string, body []byte) (*http.Response, *channel.Error) {
	variants := []hwsign.Options{{}, {DropST: true}, {DropHost: true}, {DropST: true, DropHost: true}}
	for i, v := range variants {
		h := hwsign.SDK(method, rawURL, extra, body, acc.AK, acc.SK, acc.ST, v)
		resp, err := httpx.DoStream(ctx, method, rawURL, h, body)
		if err != nil {
			return nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 请求失败: "+err.Error())
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if i == 0 && isSTSExpired(data) {
			return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
		}
		if i == len(variants)-1 {
			return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
		}
	}
	return nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 签名变体重试全部失败")
}

func isSTSExpired(body []byte) bool {
	if strings.Contains(strings.ToLower(string(body)), "security token has expired") {
		return true
	}
	switch c := parseCode(body).(type) {
	case float64:
		return int(c) == 602
	case string:
		return c == "602" || c == "apig.0602" || c == "apigw.0602"
	}
	return false
}

func parseCode(body []byte) any {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	if c, ok := m["code"]; ok {
		return c
	}
	if e := jx.Map(m["error"]); e != nil {
		return e["code"]
	}
	return nil
}

// baseHeaders 聊天/模型共用头。
func baseHeaders(isChat bool) map[string]string {
	h := map[string]string{
		"Content-Type": "application/json",
		"X-Language":   "zh-cn",
		"User-Agent":   uaChat,
	}
	if isChat {
		h["Accept"] = "text/event-stream"
		h["app-id"] = appIDValue
		h["is_confidential"] = "false"
		h["lang"] = "en"
		h["x-snap-traceid"] = util.RandHex(16)
	} else {
		h["Agent-Type"] = agentType
	}
	return h
}

// Chat 聊天反代（SSE 透传；benefit not found 时额外带头重试一次）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	model := req.Model()
	if model == "" {
		model = defaultModel
	}
	body := req.Clone()
	body.Set("model", model)
	body.Set("stream", true)

	chatID := body.Str("prompt_cache_key", "")
	if chatID == "" {
		sum := util.SHA256HexStr("codearts-session|" + util.NonEmpty(acc.UserID, acc.ID) + "|" + model)
		chatID = util.Truncate(sum, 32)
	}
	body.Set("chat_id", chatID)
	if body.Str("prompt_cache_key", "") == "" {
		body.Set("prompt_cache_key", chatID)
	}
	body.Set("tool_stream", true)
	if !body.Has("temperature") {
		body.Set("temperature", 0)
	}
	if !body.Has("stream_options") {
		body.Set("stream_options", map[string]any{"include_usage": true})
	}
	if !body.Has("enable_thinking") {
		body.Set("enable_thinking", false)
	}

	h := baseHeaders(true)
	h["Chat-Id"] = chatID
	h["Session-Id"] = chatID

	resp, uerr := requestStream(ctx, acc, http.MethodPost, host(acc)+acc.Conf("epChat", epChat), h, body.JSON())
	if uerr != nil {
		return nil, uerr
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.NewError(http.StatusBadGateway, nil,
			"CodeArts HTTP 200 返回非 SSE 响应（Content-Type="+resp.Header.Get("Content-Type")+"）："+util.Truncate(string(data), 300))
	}
	return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
}

// Models 模型列表（GET /v1/model/builtin）。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	h := map[string]string{
		"Content-Type": "application/json",
		"X-Language":   "zh-cn",
		"Agent-Type":   agentType,
	}
	status, hdr, data, err := request(ctx, acc, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), h, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, channel.ParseUpstreamError(status, hdr, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 模型列表返回非 JSON")
	}
	items := jx.PickMaps(root, "builtinModels", "data.builtinModels", "models")
	out := make([]oai.Model, 0, len(items))
	for _, it := range items {
		id := util.NonEmpty(jx.Str(it, "model_id"), jx.Str(it, "modelId"), jx.Str(it, "id"),
			jx.Str(it, "model_name"), jx.Str(it, "name"))
		if id == "" {
			continue
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "codearts"}
		m.Name = util.NonEmpty(jx.Str(it, "model_name"), jx.Str(it, "modelName"), jx.Str(it, "name"), id)
		m.MaxInputTokens = jx.Int(it, "context_window", "contextWindow", "max_input_tokens")
		m.MaxOutputTokens = jx.Int(it, "max_output_tokens", "max_tokens", "maxTokens")
		m.Description = util.NonEmpty(jx.Str(it, "model_desc"), jx.Str(it, "modelDesc"), jx.Str(it, "description"))
		m.Tags = append(jx.StrList(it, "model_category"), jx.StrList(it, "modelCategory")...)
		m.SupportsImages = jx.Bool(it, "supports_images")
		for _, c := range jx.Maps(it, "credit") {
			if ts := jx.Str(c, "time_slot_id"); ts != "" && ts != "default" {
				continue
			}
			if ratio := jx.Str(c, "ratio_display"); ratio != "" {
				m.Credits = "x" + strings.TrimSuffix(ratio, "x")
				break
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Refresh STS 续期（form-urlencoded + PKCE code_verifier + DPoP）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	if acc.RefreshToken == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "CodeArts 缺少 refresh_token")
	}
	if acc.JWK == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "CodeArts 缺少 DPoP 私钥 jwk")
	}
	rawURL := stsHost(acc) + acc.Conf("epRefresh", epRefresh)
	dpop, err := util.DPoPJWT(acc.JWK, http.MethodPost, rawURL)
	if err != nil {
		return nil, channel.NewError(http.StatusBadRequest, nil, "CodeArts DPoP 签名失败: "+err.Error())
	}
	cid := util.NonEmpty(acc.ClientID, oauthClientID)
	form := "client_id=" + url.QueryEscape(cid) +
		"&code_verifier=" + url.QueryEscape(acc.Conf("codeVerifier", "")) +
		"&grant_type=refresh_token" +
		"&refresh_token=" + url.QueryEscape(acc.RefreshToken)
	h := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"DPoP":         dpop,
		"User-Agent":   uaChat,
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, rawURL, h, []byte(form))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	cred := jx.Map(root["credentials"])
	if cred == nil {
		cred = jx.Map(root["credential"])
	}
	ak := util.NonEmpty(jx.Str(cred, "access_key_id"), jx.Str(cred, "accessKeyId"))
	if ak == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "CodeArts 换票响应缺少 credentials")
	}
	set := &channel.TokenSet{
		AccessToken:  ak,
		RefreshToken: util.NonEmpty(jx.Str(root, "refresh_token"), acc.RefreshToken),
		Extra: map[string]string{
			"ak":  ak,
			"sk":  util.NonEmpty(jx.Str(cred, "secret_access_key"), jx.Str(cred, "secretAccessKey")),
			"st":  util.NonEmpty(jx.Str(cred, "security_token"), jx.Str(cred, "securityToken")),
			"exp": jx.Str(cred, "expiration"),
		},
	}
	acc.AK, acc.SK, acc.ST = set.Extra["ak"], set.Extra["sk"], set.Extra["st"]
	acc.RefreshToken = set.RefreshToken
	acc.SetToken(ak)
	return set, nil
}
