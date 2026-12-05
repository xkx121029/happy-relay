// Package meoo 复刻秒悟 Meoo（渠道 ID: meoo）的反代逻辑。
// 来源: C25568.java。纯 Cookie 鉴权；聊天先 /assistant/start，非 SSE 时轮询消息接口。
package meoo

import (
	"context"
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
	defaultHost  = "https://meoo.com"
	epChatStart  = "/api/assistant/start"
	epModels     = "/api/v1/agent/models"
	epMessages   = "/api/v1/agent/chat/messages"
	defaultUA    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.6099.291 Safari/537.36"
	pollTimeout  = 90 * time.Second
	pollInterval = 1500 * time.Millisecond
)

// Adapter 实现 channel.Adapter。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "meoo" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return "auto" }

func host(acc *channel.Account) string {
	h := strings.TrimRight(acc.Conf("host", defaultHost), "/")
	if h == "" {
		h = defaultHost
	}
	if !strings.HasPrefix(h, "http") {
		h = "https://" + h
	}
	return h
}

// cleanCookie 复刻 m5904：截断浏览器存储快照并 URL 解码。
func cleanCookie(raw string) string {
	c := raw
	if i := strings.Index(c, "---STORAGE---"); i >= 0 {
		c = c[:i]
	}
	if i := strings.Index(c, "---REQUESTS---"); i >= 0 {
		c = c[:i]
	}
	if d, err := url.QueryUnescape(strings.TrimSpace(c)); err == nil {
		c = d
	}
	return strings.TrimSpace(c)
}

func headers(acc *channel.Account, cookie string) map[string]string {
	return map[string]string{
		"Accept":             "application/json",
		"Accept-Language":    "zh-CN,zh;q=0.9",
		"User-Agent":         acc.Conf("ua", defaultUA),
		"Content-Type":       "application/json",
		"Origin":             host(acc),
		"Referer":            host(acc) + "/",
		"Sec-Fetch-Site":     "same-origin",
		"Sec-Fetch-Mode":     "cors",
		"Sec-Fetch-Dest":     "empty",
		"sec-ch-ua":          `"Chromium";v="120", "Not_A Brand";v="8", "Google Chrome";v="120"`,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"Cookie":             cookie,
	}
}

// needLogin 复刻 m5911：出现 NEED_LOGIN / redirectUrl 即登录失效。
func needLogin(root map[string]any) bool {
	if jx.Str(jx.Map(root["error"]), "code") == "NEED_LOGIN" {
		return true
	}
	if jx.Str(root, "errCode") == "NEED_LOGIN" {
		return true
	}
	if jx.Str(jx.Map(root["data"]), "redirectUrl") != "" {
		return true
	}
	if success, ok := root["success"].(bool); ok && !success && root["error"] != nil {
		return true
	}
	return false
}

// Chat 聊天反代。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	cookie := cleanCookie(acc.Cookie)
	if cookie == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "秒悟 Meoo 未登录")
	}
	model := req.Model()
	if model == "" {
		model = "auto"
	}
	text := lastUserText(req)
	if text == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "秒悟 Meoo：请求缺少 user 消息文本")
	}
	body, _ := util.MarshalNoEscape(map[string]any{"message": text, "model": model})
	urlChat := host(acc) + acc.Conf("epChat", epChatStart)

	resp, err := httpx.DoStream(ctx, http.MethodPost, urlChat, headers(acc, cookie), body)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "秒悟 Meoo 请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var root map[string]any
		_ = json.Unmarshal(data, &root)
		if needLogin(root) {
			return nil, channel.NewError(http.StatusUnauthorized, nil, "登录态已失效，请重新登录")
		}
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream") {
		return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var root map[string]any
	_ = json.Unmarshal(raw, &root)
	if needLogin(root) {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "登录态已失效，请重新登录")
	}
	taskID := pickTaskID(root)
	if taskID == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "上游返回了无法识别的内容："+util.Truncate(string(raw), 360))
	}
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		if err := a.poll(ctx, acc, cookie, taskID, model, pw); err != nil {
			_ = oai.Emit(pw, map[string]any{"error": map[string]any{"message": err.Error(), "type": "upstream_error"}})
		}
	}()
	return &channel.Stream{ContentType: "text/event-stream", Body: pr}, nil
}

func lastUserText(req *oai.Request) string {
	text := ""
	for _, m := range req.Messages() {
		if jx.Str(m, "role") != "user" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			text = c
		case []any:
			var sb strings.Builder
			for _, part := range c {
				if pm, ok := part.(map[string]any); ok && jx.Str(pm, "type") == "text" {
					sb.WriteString(jx.Str(pm, "text"))
				}
			}
			text = sb.String()
		}
	}
	if text == "" {
		text = req.Str("message", "")
	}
	return text
}

func pickTaskID(root map[string]any) string {
	keys := []string{"taskId", "task_id", "id", "sessionId", "session_id"}
	for _, k := range keys {
		if v := jx.StrAny(root, k); v != "" {
			return v
		}
	}
	data := jx.Map(root["data"])
	for _, k := range append(keys, "projectId", "project_id") {
		if v := jx.StrAny(data, k); v != "" {
			return v
		}
	}
	return ""
}

// poll 轮询消息接口，把新增的 assistant 文本按增量转成 OpenAI chunk。
func (a *Adapter) poll(ctx context.Context, acc *channel.Account, cookie, taskID, model string, w io.Writer) error {
	deadline := time.Now().Add(pollTimeout)
	urlPoll := host(acc) + epMessages + "?change_id=0&task_id=" + url.QueryEscape(taskID) + "&page=1&page_size=100"
	emitted := ""
	roleSent := false
	id := "chatcmpl-meoo-" + util.RandHex(6)

	for time.Now().Before(deadline) {
		resp, data, err := httpx.Do(ctx, http.MethodGet, urlPoll, headers(acc, cookie), nil)
		if err != nil {
			return channel.NewError(http.StatusBadGateway, nil, "秒悟 Meoo 轮询失败: "+err.Error())
		}
		if resp.StatusCode == http.StatusUnauthorized {
			var root map[string]any
			_ = json.Unmarshal(data, &root)
			if needLogin(root) || resp.StatusCode == http.StatusUnauthorized {
				return channel.NewError(http.StatusUnauthorized, nil, "登录态已失效，请重新登录")
			}
		}
		if resp.StatusCode != http.StatusOK {
			time.Sleep(pollInterval)
			continue
		}
		var root map[string]any
		if err := json.Unmarshal(data, &root); err != nil {
			time.Sleep(pollInterval)
			continue
		}
		text, done := extractAssistant(root)
		if len(text) > len(emitted) {
			if !roleSent {
				_ = oai.EmitDelta(w, id, model, map[string]any{"role": "assistant"}, nil)
				roleSent = true
			}
			delta := text[len(emitted):]
			emitted = text
			for _, chunk := range splitRunes(delta, 512) {
				if err := oai.EmitDelta(w, id, model, map[string]any{"content": chunk}, nil); err != nil {
					return nil
				}
			}
		}
		if done {
			if !roleSent {
				_ = oai.EmitDelta(w, id, model, map[string]any{"role": "assistant"}, nil)
			}
			_ = oai.EmitDelta(w, id, model, map[string]any{}, "stop")
			return oai.EmitDone(w)
		}
		time.Sleep(pollInterval)
	}
	if !roleSent {
		_ = oai.EmitDelta(w, id, model, map[string]any{"role": "assistant"}, nil)
	}
	_ = oai.EmitDelta(w, id, model, map[string]any{}, "stop")
	return oai.EmitDone(w)
}

// extractAssistant 从轮询响应里取当前 assistant 全文与是否结束。
func extractAssistant(root map[string]any) (string, bool) {
	data := jx.Map(root["data"])
	msgs := jx.Maps(data, "messages")
	if msgs == nil {
		msgs = jx.Maps(root, "messages")
	}
	var sb strings.Builder
	done := false
	for _, m := range msgs {
		if jx.Str(m, "role") != "assistant" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			sb.WriteString(c)
		case []any:
			for _, part := range c {
				if pm, ok := part.(map[string]any); ok && jx.Str(pm, "type") == "text" {
					sb.WriteString(jx.Str(pm, "text"))
				}
			}
		}
		if fr := jx.Str(m, "finish_reason"); fr != "" {
			done = true
		}
		if st := strings.ToLower(util.NonEmpty(jx.Str(m, "status"), jx.Str(m, "state"))); st == "done" || st == "completed" || st == "finished" {
			done = true
		}
	}
	if st := strings.ToLower(util.NonEmpty(jx.Str(data, "status"), jx.Str(root, "status"))); st == "done" || st == "completed" || st == "finished" {
		done = true
	}
	return sb.String(), done
}

func splitRunes(s string, n int) []string {
	r := []rune(s)
	var out []string
	for len(r) > n {
		out = append(out, string(r[:n]))
		r = r[n:]
	}
	if len(r) > 0 {
		out = append(out, string(r))
	}
	return out
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	cookie := cleanCookie(acc.Cookie)
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), headers(acc, cookie), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "秒悟 Meoo 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "秒悟 Meoo 模型列表返回非 JSON")
	}
	if needLogin(root) {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "登录态已失效，请重新登录")
	}
	var out []oai.Model
	for _, it := range jx.PickMaps(root, "data.models", "models", "data.list") {
		id := util.NonEmpty(jx.Str(it, "key"), jx.Str(it, "value"), jx.Str(it, "apiModelId"))
		if id == "" {
			continue
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "meoo"}
		m.Name = util.NonEmpty(jx.Str(it, "label"), jx.Str(it, "name"), id)
		m.MaxInputTokens = jx.Int(it, "context_window")
		m.MaxOutputTokens = jx.Int(it, "max_token", "max_tokens")
		m.SupportsReasoning = jx.HasStrIn(it, "features", "思考") || jx.HasStrIn(it, "features", "推理")
		m.SupportsImages = jx.Bool(it, "multimodal")
		out = append(out, m)
	}
	return out, nil
}
