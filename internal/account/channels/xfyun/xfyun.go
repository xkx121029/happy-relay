// Package xfyun 复刻讯飞星辰 AStudio（渠道 ID: xfyun）的反代逻辑。
// 来源: ck0.java。Cookie 登录，但聊天走 Cookie 里解析出的 api_key（Bearer）。
package xfyun

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost     = "https://agent.xfyun.cn/xingchen-studio"
	defaultAuthHost = "https://maas-api.cn-huabei-1.xf-yun.com"
	epChat          = "/v1/chat/completions"
	epModels        = "/bot/models/configs"
	ideVersion      = "3.4.4"
	clientPlatform  = "21"
)

// Adapter 实现 channel.Adapter。
type Adapter struct {
	// baseURLs 复刻源码 f614：模型 -> 专属 base_url。
	baseURLs sync.Map
}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "xfyun" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return "astronclaw-auto" }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func authHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("authHost", defaultAuthHost), "/")
}

// cleanCookie 去掉浏览器存储快照尾巴，并保证 sso_sessionid 存在。
func cleanCookie(raw string) string {
	c := raw
	if i := strings.Index(c, "---STORAGE---"); i >= 0 {
		c = c[:i]
	}
	if i := strings.Index(c, "---REQUESTS---"); i >= 0 {
		c = c[:i]
	}
	sid := cookieValue(c, "ssoSessionId")
	if sid == "" {
		sid = cookieValue(c, "sso_sessionid")
	}
	if sid == "" || cookieValue(c, "sso_sessionid") != "" {
		return c
	}
	return "sso_sessionid=" + sid + "; " + c
}

func cookieValue(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func accountID(cookie string) string {
	return util.NonEmpty(cookieValue(cookie, "account_id"), cookieValue(cookie, "ssoSessionId"), cookieValue(cookie, "sso_sessionid"))
}

// deriveUserID 复刻 m432：SHA256(accountId) 前 8 字节 -> xfyun-xxxxxxxxxxxxxxxx。
func deriveUserID(id string) string {
	return "xfyun-" + util.Truncate(util.SHA256HexStr(id), 16)
}

func cookieHeaders(acc *channel.Account, cookie string) map[string]string {
	return map[string]string{
		"Accept":        "application/json",
		"clientType":    clientPlatform,
		"X-Client-Type": "web",
		"studioVersion": acc.Conf("ideVersion", ideVersion),
		"Lang-Code":     "zh",
		"User-Agent":    "AStudio/3.7.0",
		"Cookie":        cookie,
	}
}

// Chat 聊天反代。上游返回 JSON 时按源码逻辑包成两段伪 SSE chunk。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "讯飞星辰账号缺少 Bearer，请重新登录")
	}
	body := req.Clone()
	body.Delete("prompt_cache_key", "_ap_cache_session")
	body.Set("stream", true)
	model := req.Model()
	if model == "" {
		model = "astronclaw-auto"
		body.Set("model", model)
	}

	chatURL := authHost(acc) + acc.Conf("epChat", epChat)
	if v, ok := a.baseURLs.Load(util.NonEmpty(acc.UserID, acc.ID) + "|" + model); ok {
		if base, _ := v.(string); base != "" {
			chatURL = strings.TrimRight(base, "/") + "/chat/completions"
		}
	}

	h := map[string]string{
		"Authorization":   "Bearer " + acc.GetToken(),
		"Content-Type":    "application/json; charset=utf-8",
		"Accept":          "text/event-stream, application/json",
		"Accept-Encoding": "identity",
	}
	resp, err := httpx.DoStream(ctx, http.MethodPost, chatURL, h, body.JSON())
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "讯飞星辰请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream") {
		return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
	}
	return &channel.Stream{
		ContentType: "text/event-stream",
		Body:        resp.Body,
		Translate:   func(w io.Writer, r io.Reader) error { return jsonToSSE(w, r, model) },
	}, nil
}

// jsonToSSE 把非流式 choices 包成 OpenAI 约定的两段 chunk + [DONE]。
func jsonToSSE(w io.Writer, r io.Reader, model string) error {
	data, _ := io.ReadAll(r)
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return oai.Emit(w, map[string]any{"error": map[string]any{"message": util.Truncate(string(data), 300), "type": "upstream_error"}})
	}
	id := util.NonEmpty(jx.Str(root, "id"), "chatcmpl-xfyun")
	choice := firstChoice(root)
	msg := jx.Map(choice["message"])
	delta := map[string]any{"role": util.NonEmpty(jx.Str(msg, "role"), "assistant")}
	if c := jx.Str(msg, "content"); c != "" {
		delta["content"] = c
	}
	if rc := jx.Str(msg, "reasoning_content"); rc != "" {
		delta["reasoning_content"] = rc
	}
	if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
		delta["tool_calls"] = tcs
	}
	if err := oai.EmitDelta(w, id, model, delta, nil); err != nil {
		return err
	}
	finish := util.NonEmpty(jx.Str(choice, "finish_reason"), "stop")
	if err := oai.EmitDelta(w, id, model, map[string]any{}, finish); err != nil {
		return err
	}
	if u := jx.Map(root["usage"]); u != nil {
		_ = oai.EmitUsage(w, id, model, oai.Usage{
			PromptTokens:     jx.Int(u, "prompt_tokens"),
			CompletionTokens: jx.Int(u, "completion_tokens"),
			TotalTokens:      jx.Int(u, "total_tokens"),
		})
	}
	return oai.EmitDone(w)
}

func firstChoice(root map[string]any) map[string]any {
	choices := jx.Maps(root, "choices")
	if len(choices) == 0 {
		return map[string]any{}
	}
	return choices[0]
}

// Models 模型列表，同时缓存 base_url 并挑出 api_key。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	cookie := cleanCookie(acc.Cookie)
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), cookieHeaders(acc, cookie), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "讯飞星辰模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "讯飞星辰模型列表返回非 JSON")
	}
	items := jx.Maps(root, "data")
	out := make([]oai.Model, 0, len(items))
	uid := util.NonEmpty(acc.UserID, deriveUserID(accountID(cookie)))
	apiKey := ""
	for _, it := range items {
		id := util.NonEmpty(jx.Str(it, "model"), jx.Str(it, "id"))
		if id == "" {
			continue
		}
		isCurrent := jx.Bool(it, "is_current") || jx.Bool(it, "isDefault")
		m := oai.Model{ID: id, Object: "model", OwnedBy: "xfyun"}
		m.Name = util.NonEmpty(jx.Str(it, "name"), jx.Str(it, "display_name"), jx.Str(it, "displayName"), id)
		if !isCurrent {
			m.Name += " · 按套餐可用"
		}
		if multi, ok := jx.Float(it, "point_multiplier"); ok {
			m.Credits = "x" + strings.TrimRight(strings.TrimRight(formatFloat(multi), "0"), ".")
		} else if multi, ok := jx.Float(it, "pointMultiplier"); ok {
			m.Credits = "x" + strings.TrimRight(strings.TrimRight(formatFloat(multi), "0"), ".")
		}
		m.IsDefault = isCurrent
		if base := util.NonEmpty(jx.Str(it, "base_url"), jx.Str(it, "baseUrl")); base != "" {
			a.baseURLs.Store(uid+"|"+id, strings.TrimRight(base, "/"))
		}
		if k := jx.Str(it, "api_key"); apiKey == "" && k != "" && (isCurrent || len(items) == 1) {
			apiKey = k
		}
		out = append(out, m)
	}
	if apiKey == "" {
		for _, it := range items {
			if k := jx.Str(it, "api_key"); k != "" {
				apiKey = k
				break
			}
		}
	}
	if apiKey != "" && acc.GetToken() == "" {
		acc.SetToken(apiKey)
	}
	return out, nil
}

func formatFloat(f float64) string {
	b, _ := util.MarshalNoEscape(f)
	return string(b)
}
