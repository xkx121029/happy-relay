// Package raccoon 复刻商汤小浣熊（渠道 ID: raccoon）的反代逻辑。
// 来源: cd.java。无任何哈希签名，鉴权靠 Bearer + X-Org-Code。
package raccoon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost     = "https://xiaohuanxiong.com"
	epChat          = "/api/web/llm/v2/chat/completions"
	epModels        = "/api/web/llm/v2/model_catalog"
	epRefresh       = "/api/web/auth/v1/refresh"
	defaultModel    = "sensenova-6.0-flash"
	defaultPlatform = "desktop-windows"
	defaultAppVer   = "v1.0.35"
	defaultUA       = "Raccoon Work/1.0.35 (Windows)"
)

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "raccoon" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return defaultModel }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func authHeaders(acc *channel.Account) map[string]string {
	h := map[string]string{
		"Accept":             "application/json",
		"Content-Type":       "application/json",
		"X-Raccoon-Language": "zh",
		"X-Client-Platform":  acc.Conf("clientPlatform", defaultPlatform),
		"X-Client-Version":   acc.Conf("appVersion", defaultAppVer),
		"User-Agent":         acc.Conf("ua", defaultUA),
	}
	// 网页登录（Cookie 兜底）拿不到组织码，个人账号不带头也能通；企业组织码仍可凭据粘贴补。
	if acc.OrgCode != "" {
		h["X-Org-Code"] = acc.OrgCode
	}
	// Bearer：显式 token 优先，其次网页版 xhx_token。
	if tok := bearerOf(acc); tok != "" {
		h["Authorization"] = "Bearer " + tok
	}
	// 网页版会话 Cookie 一并带上（部分端点认 Cookie 会话，带上无害）。
	if acc.Cookie != "" {
		h["Cookie"] = acc.Cookie
	}
	return h
}

// Chat 聊天反代：system 提到 messages[0]，thinking 放进 extra_body。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	model := req.Model()
	if model == "" {
		model = defaultModel
	}
	body := map[string]any{"model": model, "stream": true}

	msgs := make([]any, 0, 16)
	if system := req.Str("system", ""); system != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	for _, m := range req.Messages() {
		msgs = append(msgs, m)
	}
	body["messages"] = msgs

	for _, k := range []string{"temperature", "top_p", "max_tokens", "stop", "tools", "tool_choice"} {
		if v := req.Get(k); v != nil {
			body[k] = v
		}
	}
	if thinking := req.Get("thinking"); thinking != nil {
		body["extra_body"] = map[string]any{"thinking": thinking}
	} else if re := req.Str("reasoning_effort", ""); re != "" {
		typ := "enabled"
		if re == "none" {
			typ = "disabled"
		}
		body["extra_body"] = map[string]any{"thinking": map[string]any{"type": typ}}
	}

	h := map[string]string{
		"Accept":             "text/event-stream",
		"Content-Type":       "application/json",
		"X-Raccoon-Language": "zh",
		"X-Client-Platform":  acc.Conf("clientPlatform", defaultPlatform),
		"User-Agent":         acc.Conf("ua", defaultUA),
	}
	if acc.OrgCode != "" {
		h["X-Org-Code"] = acc.OrgCode
	}
	if tok := bearerOf(acc); tok != "" {
		h["Authorization"] = "Bearer " + tok
	}
	if acc.Cookie != "" {
		h["Cookie"] = acc.Cookie
	}
	b, _ := util.MarshalNoEscape(body)
	resp, err := httpx.DoStream(ctx, http.MethodPost, host(acc)+acc.Conf("epChat", epChat), h, b)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Raccoon 请求失败: "+err.Error())
	}
	if resp.StatusCode == http.StatusOK {
		return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
}

// Models 模型列表：data.categories[] 里 type=="chat" 的 models[]。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), authHeaders(acc), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Raccoon 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Raccoon 模型列表返回非 JSON")
	}
	var out []oai.Model
	for _, cat := range jx.Maps(jx.Map(root["data"]), "categories") {
		if jx.Str(cat, "type") != "chat" {
			continue
		}
		for _, it := range jx.Maps(cat, "models") {
			if v, ok := it["visible"].(bool); ok && !v {
				continue
			}
			name := jx.Str(it, "name")
			if name == "" {
				continue
			}
			m := oai.Model{ID: name, Object: "model", OwnedBy: "raccoon"}
			m.Name = util.NonEmpty(jx.Str(it, "description"), jx.Str(it, "display_name"), name)
			m.Description = jx.Str(it, "display_description")
			m.Credits = multiplier(it)
			params := jx.Map(it["params"])
			m.MaxInputTokens = jx.Int(params, "context_window", "context_length")
			m.MaxOutputTokens = jx.Int(params, "max_tokens")
			m.SupportsImages = jx.StrIn(jx.StrList(it, "tags"), "vision")
			m.Tags = jx.StrList(it, "tags")
			out = append(out, m)
		}
	}
	return out, nil
}

// multiplier 复刻倍率展示：x{eff} 或 x{eff}→x{mult}。
func multiplier(it map[string]any) string {
	eff, ok1 := jx.Float(it, "billing_effective_multiplier")
	mult, ok2 := jx.Float(it, "billing_multiplier")
	switch {
	case !ok1 && !ok2:
		return ""
	case ok2 && mult > eff:
		return fmt.Sprintf("x%g→x%g", eff, mult)
	case ok1:
		return fmt.Sprintf("x%g", eff)
	default:
		return fmt.Sprintf("x%g", mult)
	}
}

var refreshTokenRe = regexp.MustCompile(`(?:^|;)\s*raccoon_refresh_token=([^;]+)`)

// xhxTokenRe 网页版登录态：官方网页把 access token 种在 xhx_token Cookie（JS 可读），
// 桌面客户端那套 raccoon_refresh_token 网页登录不种（2026-12-05 用户实测 Cookie 清单）。
var xhxTokenRe = regexp.MustCompile(`(?:^|;)\s*xhx_token=([^;]+)`)

// cookieVal 从 acc.Cookie 里抠指定名字的值。
func cookieVal(acc *channel.Account, name string) string {
	re := regexp.MustCompile(`(?:^|;)\s*` + regexp.QuoteMeta(name) + `=([^;]+)`)
	if m := re.FindStringSubmatch(acc.Cookie); len(m) == 2 {
		return m[1]
	}
	return ""
}

// bearerOf 取请求用的 Bearer token：显式 token 优先，其次网页版 xhx_token Cookie。
func bearerOf(acc *channel.Account) string {
	if tok := acc.GetToken(); tok != "" {
		return tok
	}
	return cookieVal(acc, "xhx_token")
}

// Refresh 换票（先从 Cookie 里找 refresh_token；网页登录只有 xhx_token 时
// 也尝试拿它换——格式不符会被上游拒绝，调用方应容忍失败继续用 Cookie 直连）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	rt := ""
	if m := refreshTokenRe.FindStringSubmatch(acc.Cookie); len(m) == 2 {
		rt = m[1]
	}
	if rt == "" {
		rt = util.NonEmpty(acc.RefreshToken, cookieVal(acc, "xhx_token"), acc.GetToken())
	}
	body, _ := util.MarshalNoEscape(map[string]any{"refresh_token": rt})
	h := map[string]string{
		"Content-Type":      "application/json",
		"Accept":            "application/json",
		"User-Agent":        acc.Conf("ua", defaultUA),
		"X-Client-Platform": acc.Conf("clientPlatform", defaultPlatform),
	}
	if tok := bearerOf(acc); tok != "" {
		h["Authorization"] = "Bearer " + tok
	}
	if strings.Contains(acc.Cookie, "=") {
		h["Cookie"] = acc.Cookie
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, host(acc)+acc.Conf("epRefresh", epRefresh), h, body)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Raccoon 换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	if jx.Int(root, "code") == 200003 {
		return nil, channel.NewError(http.StatusUnauthorized, 200003, "登录态已过期，请重新登录")
	}
	d := jx.Map(root["data"])
	tok := util.NonEmpty(jx.Str(d, "access_token"), jx.Str(root, "token"))
	if tok == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Raccoon 换票响应缺少 access_token")
	}
	acc.SetToken(tok)
	return &channel.TokenSet{AccessToken: tok, RefreshToken: util.NonEmpty(jx.Str(d, "refresh_token"), acc.Cookie)}, nil
}
