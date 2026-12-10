// Package minimax 复刻 MiniMax（渠道 ID: minimax）的反代逻辑。
// 来源: C2002.java。请求体从 OpenAI 风格转成 Anthropic/Mavis 风格，响应 SSE 直接透传。
package minimax

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost     = "https://agent.minimax.cn"
	defaultAuthHost = "https://account.minimax.cn"
	epChat          = "/mavis/api/v1/llm/v1/messages"
	epModels        = "/mavis/api/v1/models"
	epRefresh       = "/oauth2/token"
	defaultModel    = "MiniMax-M3"
)

// 复刻源码里按模型的 reasoning_effort 白名单。
var effortWhitelist = map[string][]string{
	"MiniMax-M3.1-Flash-Preview": {"default", "low", "medium", "high", "xhigh", "max"},
	"MiniMax-M3":                 {"on", "none"},
	"M2.7-highspeed":             {"on", "none"},
	"M2.7":                       {"on", "none"},
}

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "minimax" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return defaultModel }

func host(acc *channel.Account) string {
	// host 必须剥到 scheme://域名：用户可能把带 API 路径的 base_url
	// （如 https://agent.minimax.cn/mavis/api/v1/llm/v1）填进来，
	// 而本渠道所有端点都是根域下的固定路径，路径叠加会打进 MiniMax
	// 开放平台路由 → 50115 direct_route_not_configured（2026-12-05 事故）。
	h := strings.TrimRight(acc.Conf("host", defaultHost), "/")
	if u, err := url.Parse(h); err == nil && u.Scheme != "" && u.Host != "" {
		h = u.Scheme + "://" + u.Host
	}
	return h
}

func authHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("authHost", defaultAuthHost), "/")
}

// buildSessionID 复刻 m6031。
func buildSessionID(acc *channel.Account, req *oai.Request) string {
	if req != nil {
		if pck := req.Str("prompt_cache_key", ""); pck != "" {
			if d, err := url.QueryUnescape(pck); err == nil && d != "" {
				return d
			}
			return pck
		}
	}
	seed := util.NonEmpty(acc.MachineID, acc.DeviceID, acc.UserID, acc.ID)
	if seed == "" {
		return "magpie-" + util.RandHex(8)
	}
	return "magpie-" + util.MD5HexStr("mavis-session|"+seed)
}

func mavisHeaders(acc *channel.Account, sessionID, uaTag string) map[string]string {
	_, offset := time.Now().Zone()
	h := map[string]string{
		"X-Mavis-Agent-Id":        "main",
		"X-Mavis-Timezone-Offset": itoa(offset),
		"X-Mavis-Session-Id":      sessionID,
		"x-api-key":               "sk-xxx",
	}
	if ua := acc.Conf("ua", ""); ua != "" {
		h["User-Agent"] = ua
	} else if uaTag != "" {
		h["User-Agent"] = uaTag
	}
	return h
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Chat 聊天反代。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "MiniMax 未登录")
	}
	body := convertRequest(req)

	h := map[string]string{
		"Authorization":     "Bearer " + acc.GetToken(),
		"Content-Type":      "application/json",
		"Accept":            "text/event-stream, application/json",
		"Accept-Encoding":   "identity",
		"anthropic-version": "2023-06-01",
	}
	for k, v := range mavisHeaders(acc, buildSessionID(acc, req), "MiniMaxAgent") {
		h[k] = v
	}
	b, _ := util.MarshalNoEscape(body)
	resp, err := httpx.DoStream(ctx, http.MethodPost, host(acc)+acc.Conf("epChat", epChat), h, b)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "MiniMax 请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	// mavis /messages 返回的是 Anthropic 风格 SSE（message_start/content_block_delta…），
	// 中继聚合层只认 OpenAI 分片，必须翻译（2026-12-05：没翻译导致正文恒为空）。
	return &channel.Stream{
		ContentType: "text/event-stream",
		Body:        resp.Body,
		Translate: func(w io.Writer, r io.Reader) error {
			return oai.TranslateAnthropicSSE(w, r, req.Model())
		},
	}, nil
}

// convertRequest 把 OpenAI 请求转成 Mavis（Anthropic 风格）。
func convertRequest(req *oai.Request) map[string]any {
	model := req.Model()
	out := map[string]any{
		"model":      model,
		"max_tokens": req.Int("max_tokens", 8192),
		"stream":     true,
	}

	var systems []string
	var msgs []any
	for _, m := range req.Messages() {
		role := strings.ToLower(jx.Str(m, "role"))
		switch role {
		case "system":
			systems = append(systems, contentText(m["content"]))
		case "user":
			msgs = append(msgs, map[string]any{"role": "user", "content": userBlocks(m["content"])})
		case "assistant":
			blocks := assistantBlocks(m)
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			msgs = append(msgs, map[string]any{
				"role": "user",
				"content": []any{map[string]any{
					"type":        "tool_result",
					"tool_use_id": jx.Str(m, "tool_call_id"),
					"content":     util.NonEmpty(contentText(m["content"]), "(no output)"),
				}},
			})
		}
	}
	if sys := req.Str("system", ""); sys != "" {
		systems = append([]string{sys}, systems...)
	}
	if len(systems) > 0 {
		out["system"] = strings.Join(systems, "\n\n")
	}
	out["messages"] = msgs

	if v := req.Get("temperature"); v != nil {
		out["temperature"] = v
	}
	if v := req.Get("top_p"); v != nil {
		out["top_p"] = v
	}
	if v := req.Get("stop"); v != nil {
		switch t := v.(type) {
		case string:
			out["stop_sequences"] = []string{t}
		case []any:
			out["stop_sequences"] = t
		}
	}
	if tools := convertTools(req.Get("tools")); len(tools) > 0 {
		out["tools"] = tools
		if tc := mapToolChoice(req.Get("tool_choice")); tc != nil {
			out["tool_choice"] = tc
		}
	}
	applyThinking(out, model, req.Str("reasoning_effort", ""))
	return out
}

func contentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, p := range c {
			if pm, ok := p.(map[string]any); ok {
				switch jx.Str(pm, "type") {
				case "text", "":
					sb.WriteString(jx.Str(pm, "text"))
				}
			}
		}
		return sb.String()
	}
	return ""
}

func userBlocks(v any) []any {
	switch c := v.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		out := make([]any, 0, len(c))
		for _, p := range c {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if jx.Str(pm, "type") == "image_url" {
				if block := imageBlock(pm); block != nil {
					out = append(out, block)
				}
				continue
			}
			out = append(out, map[string]any{"type": "text", "text": jx.Str(pm, "text")})
		}
		return out
	}
	return []any{map[string]any{"type": "text", "text": ""}}
}

// imageBlock 只支持 data: URI（源码同款限制）。
func imageBlock(part map[string]any) map[string]any {
	iu := jx.Map(part["image_url"])
	raw := util.NonEmpty(jx.Str(iu, "url"), jx.Str(part, "url"))
	if !strings.HasPrefix(raw, "data:") {
		return nil
	}
	meta, data, ok := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
	if !ok {
		return nil
	}
	mime := util.Cut(meta, ";")
	return map[string]any{
		"type": "image",
		"source": map[string]any{
			"type":       "base64",
			"media_type": mime,
			"data":       data,
		},
	}
}

func assistantBlocks(m map[string]any) []any {
	blocks := []any{}
	if text := contentText(m["content"]); text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, tc := range jx.Maps(m, "tool_calls") {
		fn := jx.Map(tc["function"])
		var input any = map[string]any{}
		args := jx.StrAny(fn, "arguments")
		if args != "" {
			var parsed any
			if err := json.Unmarshal([]byte(args), &parsed); err == nil {
				input = parsed
			}
		}
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    jx.Str(tc, "id"),
			"name":  jx.Str(fn, "name"),
			"input": input,
		})
	}
	return blocks
}

func convertTools(v any) []any {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0, len(arr))
	for _, x := range arr {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		fn := jx.Map(m["function"])
		schema := fn["parameters"]
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{
			"name":         jx.Str(fn, "name"),
			"description":  jx.Str(fn, "description"),
			"input_schema": schema,
		})
	}
	return out
}

func mapToolChoice(v any) map[string]any {
	switch t := v.(type) {
	case string:
		switch strings.ToLower(t) {
		case "auto":
			return map[string]any{"type": "auto"}
		case "required":
			return map[string]any{"type": "any"}
		case "none":
			return nil
		}
	case map[string]any:
		fn := jx.Map(t["function"])
		if name := jx.Str(fn, "name"); name != "" {
			return map[string]any{"type": "tool", "name": name}
		}
	}
	return nil
}

// applyThinking 复刻 reasoning_effort -> thinking/output_config 的映射。
func applyThinking(out map[string]any, model, effort string) {
	allowed, hasWhitelist := effortWhitelist[model]
	if effort == "" {
		return
	}
	if hasWhitelist && !jx.StrIn(allowed, effort) {
		return
	}
	switch effort {
	case "none":
		out["thinking"] = map[string]any{"type": "disabled"}
	case "on":
		out["thinking"] = map[string]any{"type": "adaptive"}
	default:
		out["thinking"] = map[string]any{"type": "adaptive"}
		out["output_config"] = map[string]any{"effort": effort}
	}
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	h := map[string]string{
		"Authorization": "Bearer " + acc.GetToken(),
		"Accept":        "application/json",
	}
	for k, v := range mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxAgent") {
		h[k] = v
	}
	urlModels := host(acc) + acc.Conf("epModels", epModels) + "?region=cn&buildEnv=prod"
	resp, data, err := httpx.Do(ctx, http.MethodGet, urlModels, h, nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "MiniMax 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "MiniMax 模型列表返回非 JSON")
	}
	var cfg map[string]any
	for _, p := range jx.Maps(root, "providers") {
		if jx.Str(p, "providerId") == "minimax" {
			cfg = jx.Map(jx.Map(p["config"])["models"])
			break
		}
	}
	if cfg == nil {
		cfg = jx.Map(root["models"])
	}
	out := make([]oai.Model, 0, len(cfg))
	for name, raw := range cfg {
		it := jx.Map(raw)
		m := oai.Model{ID: name, Object: "model", OwnedBy: "minimax", Name: name}
		limit := jx.Map(it["limit"])
		m.MaxInputTokens = jx.Int(limit, "context_window", "context", "context_length")
		m.MaxOutputTokens = jx.Int(limit, "max_output_tokens", "max_tokens")
		m.SupportsImages = jx.HasStrIn(jx.Map(it["modalities"]), "input", "image")
		out = append(out, m)
	}
	return out, nil
}

// Refresh 换票（form-urlencoded，client_id=mcode-public）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	if acc.RefreshToken == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "MiniMax 缺少 refresh_token")
	}
	form := "grant_type=refresh_token" +
		"&refresh_token=" + url.QueryEscape(acc.RefreshToken) +
		"&client_id=mcode-public" +
		"&scope=agent.default" +
		"&audience=agent-backend"
	h := map[string]string{
		"Accept":       "application/json",
		"Content-Type": "application/x-www-form-urlencoded",
	}
	if ua := acc.Conf("ua", ""); ua != "" {
		h["User-Agent"] = ua
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, authHost(acc)+acc.Conf("epRefresh", epRefresh), h, []byte(form))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "MiniMax 换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	tok := jx.Str(root, "access_token")
	if tok == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "MiniMax 换票响应缺少 access_token")
	}
	set := &channel.TokenSet{
		AccessToken:  tok,
		RefreshToken: util.NonEmpty(jx.Str(root, "refresh_token"), acc.RefreshToken),
	}
	if sec := jx.Int64(root, "expires_in"); sec > 0 {
		set.ExpiresAt = util.NowMillis() + sec*1000
	} else {
		set.ExpiresAt = jwtExpMs(tok)
	}
	acc.SetToken(tok)
	acc.RefreshToken = set.RefreshToken
	return set, nil
}

// jwtExpMs 从 JWT payload 里读 exp（秒）。
func jwtExpMs(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64URLDecode(parts[1])
	if err != nil {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0
	}
	return jx.Int64(m, "exp") * 1000
}

func base64URLDecode(s string) ([]byte, error) {
	if pad := len(s) % 4; pad != 0 {
		s += strings.Repeat("=", 4-pad)
	}
	return base64.URLEncoding.DecodeString(s)
}
