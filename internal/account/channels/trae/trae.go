// Package trae 复刻字节 TRAE（渠道 ID: trae）的反代逻辑。
// 来源: b80.java。鉴权用 Cloud-IDE-JWT，聊天 SSE 是自定义事件类型，需要转成 OpenAI chunk。
package trae

import (
	"context"
	"encoding/json"
	"fmt"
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
	defaultHost       = "https://trae-api-cn.mchost.guru"
	defaultAuthHost   = "https://api.trae.com.cn"
	directHost        = "https://api.trae.cn"
	epChat            = "/api/agent/v3/llm_utils_chat"
	epModels          = "/api/ide/v1/batch_get_detail_param"
	epRefresh         = "/cloudide/api/v3/trae/oauth/ExchangeToken"
	defaultModel      = "glm-5.2"
	appID             = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	tokenClientID     = "en1oxy7wnw8j9n"
	tokenClientSecret = "-"
)

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct {
	// fnCache 复刻源码 f350：[(uid, config_name) -> function]，聊天缺省 function 时回查。
	fnCache sync.Map
}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "trae" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return defaultModel }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func authHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("authHost", defaultAuthHost), "/")
}

func uaChat(acc *channel.Account) string { return acc.Conf("ua", "Trae/0.1.52") }
func ideVersion(acc *channel.Account) string {
	return acc.Conf("ideVersion", "0.1.52")
}
func ideVersionCode(acc *channel.Account) string {
	return acc.Conf("ideVersionCode", "20260811")
}
func clientPlatform(acc *channel.Account) string {
	return acc.Conf("clientPlatform", "macOS 15.7.4")
}

// chatHeaders 复刻 m198。
func chatHeaders(acc *channel.Account, accept string) map[string]string {
	uid := util.NonEmpty(acc.UserID, acc.ID)
	machineID := util.NonEmpty(acc.MachineID, util.MD5HexStr("machine:"+uid))
	deviceID := util.NonEmpty(acc.DeviceID, util.MD5HexStr("device:"+uid))
	tok := acc.GetToken()
	h := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               accept,
		"User-Agent":           uaChat(acc),
		"Authorization":        "Cloud-IDE-JWT " + tok,
		"X-Cloudide-Token":     tok,
		"X-Ide-Token":          tok,
		"X-App-Id":             appID,
		"X-App-Version":        ideVersion(acc),
		"X-Ide-Version":        ideVersion(acc),
		"X-Ide-Version-Code":   ideVersionCode(acc),
		"X-App-Version-Code":   ideVersionCode(acc),
		"X-Ide-Version-Type":   "stable",
		"X-Device-Type":        "macos",
		"X-OS-Version":         clientPlatform(acc),
		"X-Device-Brand":       "Apple",
		"X-Device-Cpu":         "Apple M1",
		"X-System-Type":        "macOS",
		"X-Request-Id":         util.UUID(),
		"Request-Traffic-Type": "prod",
		"X-Machine-Id":         machineID,
		"X-Device-Id":          deviceID,
	}
	h["X-Uid"] = uid
	if acc.EnterpriseID != "" {
		h["X-Tenant-Id"] = acc.EnterpriseID
	}
	return h
}

// Chat 聊天反代：请求体做 OpenAI -> TRAE 归一，响应 SSE 转 OpenAI chunk。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "TRAE 未登录")
	}
	body := a.buildChatBody(acc, req)
	resp, err := httpx.DoStream(ctx, http.MethodPost, host(acc)+acc.Conf("epChat", epChat),
		chatHeaders(acc, "text/event-stream"), []byte(body))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "TRAE 请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	model := req.Model()
	_ = model
	return &channel.Stream{
		ContentType: "text/event-stream",
		Body:        resp.Body,
		Translate:   func(w io.Writer, r io.Reader) error { return translate(w, r, req.Model()) },
	}, nil
}

func (a *Adapter) buildChatBody(acc *channel.Account, req *oai.Request) string {
	model := req.Model()
	if model == "" {
		model = defaultModel
	}
	base := util.Cut(model, "__")
	if strings.TrimSpace(base) == "" {
		base = defaultModel
	}
	uid := util.NonEmpty(acc.UserID, acc.ID)
	fn := req.Str("function", "")
	if fn == "" {
		if v, ok := a.fnCache.Load(uid + "|" + base); ok {
			fn, _ = v.(string)
		}
	}
	if fn == "" {
		fn = "solo_work_lite"
	}

	out := map[string]any{
		"model":       base,
		"config_name": base,
		"function":    fn,
		"stream":      true,
	}

	msgs := make([]any, 0, 16)
	for _, m := range req.Messages() {
		role := strings.ToLower(jx.Str(m, "role"))
		switch role {
		case "system", "user", "assistant", "tool":
		default:
			continue
		}
		o := map[string]any{"role": role}
		content := normalizeContent(m["content"], role)
		o["content"] = content
		if role == "tool" {
			if id := jx.Str(m, "tool_call_id"); id != "" {
				o["tool_call_id"] = id
			}
		}
		if role == "assistant" {
			if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) > 0 {
				o["tool_calls"] = convertToolCalls(tcs)
			}
		}
		msgs = append(msgs, o)
	}
	out["messages"] = msgs

	if tools := normalizeTools(req.Get("tools")); len(tools) > 0 {
		switch tc := req.Get("tool_choice").(type) {
		case string:
			switch strings.ToLower(tc) {
			case "none":
				// tool_choice=none -> 删除 tools
			case "auto", "required":
				out["tools"] = tools
				out["tool_choice"] = strings.ToLower(tc)
			default:
				out["tools"] = tools
			}
		case map[string]any:
			out["tools"] = tools
			out["tool_choice"] = tc
		default:
			out["tools"] = tools
		}
	}

	for _, k := range []string{"temperature", "max_tokens", "stop", "reasoning_effort"} {
		if v := req.Get(k); v != nil {
			out[k] = v
		}
	}
	b, _ := util.MarshalNoEscape(out)
	return string(b)
}

// normalizeContent 复刻 m196/m201：内容统一成内容块数组。
func normalizeContent(v any, role string) []any {
	switch c := v.(type) {
	case string:
		if c == "" && role == "tool" {
			c = "(no output)"
		}
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		out := make([]any, 0, len(c))
		for _, part := range c {
			m, ok := part.(map[string]any)
			if !ok {
				continue
			}
			switch jx.Str(m, "type") {
			case "image_url":
				out = append(out, map[string]any{"type": "image_url", "image_url": m["image_url"]})
			default:
				out = append(out, map[string]any{"type": "text", "text": jx.Str(m, "text")})
			}
		}
		if len(out) == 0 && role == "tool" {
			return []any{map[string]any{"type": "text", "text": "(no output)"}}
		}
		return out
	case nil:
		if role == "tool" {
			return []any{map[string]any{"type": "text", "text": "(no output)"}}
		}
		return []any{map[string]any{"type": "text", "text": ""}}
	default:
		return []any{map[string]any{"type": "text", "text": fmt.Sprintf("%v", c)}}
	}
}

func convertToolCalls(tcs []any) []any {
	out := make([]any, 0, len(tcs))
	for _, x := range tcs {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		fn := jx.Map(m["function"])
		out = append(out, map[string]any{
			"id":   jx.Str(m, "id"),
			"type": "function",
			"function_call": map[string]any{
				"name":      jx.Str(fn, "name"),
				"arguments": jx.StrAny(fn, "arguments"),
			},
		})
	}
	return out
}

func normalizeTools(v any) []any {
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
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        jx.Str(fn, "name"),
				"description": jx.Str(fn, "description"),
				"parameters":  fn["parameters"],
			},
		})
	}
	return out
}

// translate 把 TRAE 自定义 SSE 事件转成 OpenAI chunk。
func translate(w io.Writer, r io.Reader, model string) error {
	if model == "" {
		model = defaultModel
	}
	id := "chatcmpl-trae-" + util.RandHex(6)
	roleSent := false
	var finish any
	return oai.ScanSSE(r, func(ev oai.SSEEvent) error {
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			return nil
		}
		typ := jx.Str(m, "type")
		if typ == "" {
			typ = ev.Event
		}
		switch typ {
		case "output", "response":
			delta := map[string]any{}
			if !roleSent {
				delta["role"] = "assistant"
				roleSent = true
			}
			if c := util.NonEmpty(jx.Str(m, "content"), jx.Str(m, "response")); c != "" {
				delta["content"] = c
			}
			if rc := jx.Str(m, "reasoning_content"); rc != "" {
				delta["reasoning_content"] = rc
			}
			if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) > 0 {
				delta["tool_calls"] = convertStreamToolCalls(tcs)
			} else if fc, ok := m["function_call"].(map[string]any); ok {
				delta["tool_calls"] = []any{map[string]any{
					"index": 0, "type": "function",
					"function": map[string]any{"name": jx.Str(fc, "name"), "arguments": jx.StrAny(fc, "arguments")},
				}}
			}
			if len(delta) > 0 {
				return oai.EmitDelta(w, id, model, delta, nil)
			}
		case "token_usage", "usage":
			u := usageOf(m)
			if u.TotalTokens == 0 {
				u.TotalTokens = u.PromptTokens + u.CompletionTokens
			}
			if u.TotalTokens > 0 {
				return oai.EmitUsage(w, id, model, u)
			}
		case "done":
			finish = util.NonEmpty(jx.Str(m, "finish_reason"), jx.Str(m, "reason"), "stop")
			delta := map[string]any{}
			if !roleSent {
				delta["role"] = "assistant"
				roleSent = true
			}
			return oai.EmitDelta(w, id, model, delta, finish)
		case "error":
			msg := util.NonEmpty(jx.Str(m, "message"), jx.Str(m, "msg"), "上游返回错误")
			return oai.Emit(w, map[string]any{
				"error": map[string]any{
					"message": fmt.Sprintf("TRAE code=%v %s", m["code"], msg),
					"type":    "upstream_error",
					"code":    m["code"],
				},
			})
		}
		return nil
	})
}

func convertStreamToolCalls(tcs []any) []any {
	out := make([]any, 0, len(tcs))
	for i, x := range tcs {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		fn := jx.Map(m["function"])
		idx := i
		if v, ok := m["index"].(float64); ok {
			idx = int(v)
		}
		out = append(out, map[string]any{
			"index": idx,
			"type":  "function",
			"function": map[string]any{
				"name":      jx.Str(fn, "name"),
				"arguments": jx.StrAny(fn, "arguments"),
			},
		})
	}
	return out
}

func usageOf(m map[string]any) oai.Usage {
	u := jx.Map(m["usage"])
	if u == nil {
		u = m
	}
	return oai.Usage{
		PromptTokens:     jx.Int(u, "prompt_tokens", "promptTokens", "input_tokens"),
		CompletionTokens: jx.Int(u, "completion_tokens", "completionTokens", "output_tokens"),
		TotalTokens:      jx.Int(u, "total_tokens", "totalTokens"),
	}
}

var functions = []string{
	"ui_builder_v2", "solo_coder", "chat_v3", "solo_builder", "builder_v3", "builder",
	"chat", "inline_chat", "git_ai", "custom_agent_generation", "utils", "code_reviewer",
	"code_review_summary", "solo_agent", "solo_agent_remote", "solo_work_remote",
	"solo_agent_lite", "solo_work_lite", "solo_design_lite", "solo_design_remote",
	"multimodal", "system_diagnosis",
}

// Models 模型列表（batch_get_detail_param）。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	payload := map[string]any{
		"functions":                 functions,
		"agent_type":                "",
		"current_config_info":       map[string]any{"config_name": "", "is_custom_model": false},
		"mode_type":                 0,
		"access_type":               0,
		"ab_force_vids":             "",
		"ab_autotest_advanced_mode": 0,
		"show_custom_model":         true,
	}
	b, _ := util.MarshalNoEscape(payload)
	resp, data, err := httpx.Do(ctx, http.MethodPost, host(acc)+acc.Conf("epModels", epModels),
		chatHeaders(acc, "application/json"), b)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "TRAE 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "TRAE 模型列表返回非 JSON")
	}
	uid := util.NonEmpty(acc.UserID, acc.ID)
	funcs := jx.Maps(root, "function_configs")
	if funcs == nil {
		funcs = jx.Maps(root, "FunctionConfigs")
	}
	seen := map[string]bool{}
	out := make([]oai.Model, 0, 64)
	for _, fc := range funcs {
		fnName := jx.Str(fc, "function")
		cfgs := jx.Maps(fc, "config_info_list")
		if cfgs == nil {
			cfgs = jx.Maps(fc, "ConfigInfoList")
		}
		for _, ci := range cfgs {
			if v, ok := ci["config_switch"].(bool); ok && !v {
				continue
			}
			if jx.Bool(ci, "is_invisible_to_user") {
				continue
			}
			name := jx.Str(ci, "config_name")
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			a.fnCache.Store(uid+"|"+name, fnName)

			display := jx.Map(ci["display_config"])
			m := oai.Model{ID: name, Object: "model", OwnedBy: "trae", Function: fnName}
			m.Name = util.NonEmpty(jx.Str(display, "display_name"), name)
			if rate, ok := jx.Float(jx.Map(display["consumption_rate"]), "data"); ok {
				m.Credits = fmt.Sprintf("x%g", rate)
			} else if rate, ok := jx.Float(jx.Map(display["ConsumptionRate"]), "Data"); ok {
				m.Credits = fmt.Sprintf("x%g", rate)
			}
			m.SupportsImages = jx.Bool(display, "multimodal")
			if v, ok := ci["supportsToolCall"].(bool); ok {
				m.SupportsTools = v
			}
			for _, det := range jx.Maps(ci, "model_detail_list") {
				if v := jx.Int(det, "prompt_max_tokens"); v > m.MaxInputTokens {
					m.MaxInputTokens = v
				}
				if v := jx.Int(det, "max_tokens"); v > m.MaxOutputTokens {
					m.MaxOutputTokens = v
				}
			}
			if m.MaxInputTokens == 0 {
				m.MaxInputTokens = jx.Int(jx.Map(display["context_window_tokens"]), "max")
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// Refresh 换票（ExchangeToken）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	if acc.RefreshToken == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "TRAE 缺少 refresh_token")
	}
	body := util.OrderedJSON(
		util.KV{K: "ClientID", V: tokenClientID},
		util.KV{K: "RefreshToken", V: acc.RefreshToken},
		util.KV{K: "ClientSecret", V: tokenClientSecret},
		util.KV{K: "UserID", V: ""},
	)
	h := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"User-Agent":   uaChat(acc),
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, authHost(acc)+acc.Conf("epRefresh", epRefresh), h, []byte(body))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "TRAE 换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	r := jx.Map(root["Result"])
	if r == nil {
		r = jx.Map(root["result"])
	}
	tok := util.NonEmpty(jx.Str(r, "Token"), jx.Str(r, "token"))
	if tok == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "TRAE 换票响应缺少 Token")
	}
	set := &channel.TokenSet{
		AccessToken:  tok,
		RefreshToken: util.NonEmpty(jx.Str(r, "RefreshToken"), jx.Str(r, "refreshToken"), acc.RefreshToken),
		ExpiresAt:    parseExpire(r),
	}
	acc.SetToken(set.AccessToken)
	acc.RefreshToken = set.RefreshToken
	return set, nil
}

func parseExpire(r map[string]any) int64 {
	at := jx.Int64(r, "TokenExpireAt")
	switch {
	case at > 1e12:
		return at
	case at > 0:
		return at * 1000
	}
	if dur := jx.Int64(r, "TokenExpireDuration"); dur > 0 {
		return util.NowMillis() + dur*1000
	}
	return 0
}
