// Package dumate 复刻百度搭子（渠道 ID: dumate）的反代逻辑。
// 来源: C1143.java。聊天/模型走 Bearer，token 由 Cookie 换取；其余接口直接靠 Cookie。
package dumate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost     = "https://dumate-svc.baidu.com"
	defaultAuthHost = "https://dumate.baidu.com"
	epChat          = "/gateway/apis/v1/chat/completions"
	epModels        = "/gateway/apis/v1/models"
	epToken         = "/api/dumate/app/token/get"
	defaultModel    = "deepseek-v41-flash"
	uaValue         = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// contextLimit 复刻源码内置的上下文长度表。
var contextLimit = map[string]int{
	"deepseek-v41-flash":    384000,
	"dm-auto-model/text.L0": 393216,
	"model-text":            393216,
	"dm-auto-model/mm.L0":   393216,
	"dm-auto-model/mm.L2":   393216,
	"dm-auto-model/text.L1": 2000000,
	"dm-auto-model/text.L2": 131072,
}

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "dumate" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return defaultModel }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func authHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("authHost", defaultAuthHost), "/")
}

// browserHeaders 复刻 m4657 的浏览器伪装头。
func browserHeaders(acc *channel.Account) map[string]string {
	origin := authHost(acc)
	return map[string]string{
		"Origin":             origin,
		"Referer":            origin + "/app/",
		"Accept-Language":    "zh-CN,zh;q=0.9,en;q=0.8",
		"Sec-Fetch-Site":     "same-origin",
		"Sec-Fetch-Mode":     "cors",
		"Sec-Fetch-Dest":     "empty",
		"sec-ch-ua":          `"Chromium";v="131", "Not_A Brand";v="24", "Google Chrome";v="131"`,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"User-Agent":         acc.Conf("ua", uaValue),
	}
}

// cookieOnly 只保留 hm_lvt_ / hm_lpvt_ / hmaccount / ymgcid 这几个 Cookie。
func cookieOnly(raw string) string {
	var keep []string
	for _, part := range strings.Split(raw, ";") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		name := p
		if i := strings.Index(p, "="); i >= 0 {
			name = p[:i]
		}
		for _, marker := range []string{"hm_lvt_", "hm_lpvt_", "hmaccount", "ymgcid"} {
			if strings.Contains(name, marker) {
				keep = append(keep, p)
				break
			}
		}
	}
	return strings.Join(keep, "; ")
}

func cookieHeaders(acc *channel.Account) map[string]string {
	h := browserHeaders(acc)
	h["Accept"] = "application/json, text/plain, */*"
	h["Cookie"] = cookieOnly(util.NonEmpty(acc.Cookie, acc.Token))
	return h
}

func bearerHeaders(acc *channel.Account, token, accept string) map[string]string {
	h := browserHeaders(acc)
	h["Sec-Fetch-Site"] = "same-site"
	h["Content-Type"] = "application/json"
	h["Accept"] = accept
	h["Authorization"] = "Bearer " + token
	h["X-Dumate-Client-Type"] = "web"
	return h
}

// ensureToken 复刻 m4679：缓存有效则复用，否则用 Cookie 换 token。
func (a *Adapter) ensureToken(ctx context.Context, acc *channel.Account, force bool) (string, *channel.Error) {
	if !force && acc.GetToken() != "" && (acc.ExpiresAt == 0 || acc.ExpiresAt-5*60*1000 > util.NowMillis()) {
		return acc.GetToken(), nil
	}
	resp, data, err := httpx.Do(ctx, http.MethodGet, authHost(acc)+acc.Conf("epToken", epToken), cookieHeaders(acc), nil)
	if err != nil {
		return "", channel.NewError(http.StatusBadGateway, nil, "百度搭子取 token 失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return "", channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "", channel.NewError(http.StatusBadGateway, nil, "百度搭子取 token 返回非 JSON")
	}
	res := jx.Map(root["result"])
	tok := util.NonEmpty(jx.Str(res, "token"), jx.Str(root, "token"))
	if tok == "" {
		return "", channel.NewError(http.StatusUnauthorized, nil, "百度搭子取 token 失败（Cookie 可能已失效）")
	}
	acc.SetToken(tok)
	if exp := jx.Str(res, "expired_at"); exp != "" {
		acc.ExpiresAt = parseISO(exp)
	}
	return tok, nil
}

func parseISO(s string) int64 {
	for _, layout := range []string{"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05.000Z07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// Chat 聊天反代：401 时强制刷新 token 并重试一次。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	body := req.Clone()
	model := body.Model()
	if model == "" {
		model = defaultModel
		body.Set("model", model)
	}
	if !body.Has("max_tokens") && !body.Has("max_completion_tokens") {
		limit := contextLimit[model]
		if limit == 0 {
			limit = 65536
		}
		body.Set("max_tokens", limit)
	}
	body.Set("stream", true)

	tok, uerr := a.ensureToken(ctx, acc, false)
	if uerr != nil {
		return nil, uerr
	}
	url := host(acc) + acc.Conf("epChat", epChat)

	resp, err := httpx.DoStream(ctx, http.MethodPost, url, bearerHeaders(acc, tok, "text/event-stream"), body.JSON())
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "百度搭子请求失败: "+err.Error())
	}
	if resp.StatusCode == http.StatusOK {
		return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		tok2, e2 := a.ensureToken(ctx, acc, true)
		if e2 != nil {
			return nil, e2
		}
		resp2, err2 := httpx.DoStream(ctx, http.MethodPost, url, bearerHeaders(acc, tok2, "text/event-stream"), body.JSON())
		if err2 != nil {
			return nil, channel.NewError(http.StatusBadGateway, nil, "百度搭子重试失败: "+err2.Error())
		}
		if resp2.StatusCode == http.StatusOK {
			return &channel.Stream{ContentType: "text/event-stream", Body: resp2.Body}, nil
		}
		d2, _ := io.ReadAll(resp2.Body)
		resp2.Body.Close()
		return nil, channel.ParseUpstreamError(resp2.StatusCode, resp2.Header, d2)
	}
	return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	tok, uerr := a.ensureToken(ctx, acc, false)
	if uerr != nil {
		return nil, uerr
	}
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels),
		bearerHeaders(acc, tok, "application/json"), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "百度搭子模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "百度搭子模型列表返回非 JSON")
	}
	out := make([]oai.Model, 0, 32)
	for _, it := range jx.PickMaps(root, "data", "models", "data.models") {
		id := jx.Str(it, "id")
		if id == "" || isExcluded(id) {
			continue
		}
		limit := jx.Map(it["limit"])
		m := oai.Model{ID: id, Object: "model", OwnedBy: "dumate", Name: prettyName(id)}
		m.MaxInputTokens = jx.Int(limit, "input")
		m.MaxOutputTokens = jx.Int(limit, "output")
		mode := jx.Str(jx.Map(it["thinking"]), "mode")
		m.SupportsReasoning = jx.StrIn([]string{"auto", "enabled", "on", "true", "always", "required"}, strings.ToLower(mode))
		mods := jx.Map(it["modalities"])
		m.SupportsImages = jx.HasStrIn(mods, "input", "image")
		m.SupportsVideo = jx.HasStrIn(mods, "input", "video")
		out = append(out, m)
	}
	return out, nil
}

func isExcluded(id string) bool {
	lower := strings.ToLower(id)
	for _, kw := range []string{"embedding", "reranker", "ocr", "mock"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	if strings.HasPrefix(id, "model-") || strings.HasPrefix(id, "dm-auto-model/") {
		return true
	}
	return id == "" || strings.HasPrefix(id, "dumate-image0.1") || strings.HasPrefix(id, "llm-mock")
}

// prettyName 复刻 m4665 的可读名映射（保留核心词表，未命中的原样返回）。
func prettyName(id string) string {
	repl := []struct{ k, v string }{
		{"deepseek", "DeepSeek"}, {"glm", "GLM"}, {"kimi", "Kimi"}, {"qwen", "Qwen"},
		{"doubao", "豆包"}, {"ernie", "文心"}, {"hunyuan", "混元"}, {"minimax", "MiniMax"},
		{"mimo", "MiMo"}, {"step", "Step"}, {"space", "Space"}, {"qianfan", "千帆"},
		{"dm", "DM"}, {"mm", "多模态"}, {"text", "文本"}, {"image", "图像"},
	}
	out := id
	for _, r := range repl {
		out = strings.ReplaceAll(out, r.k, r.v)
	}
	return out
}

// Refresh 用 Cookie 重新换 token。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	tok, uerr := a.ensureToken(ctx, acc, true)
	if uerr != nil {
		return nil, uerr
	}
	return &channel.TokenSet{AccessToken: tok, ExpiresAt: acc.ExpiresAt}, nil
}
