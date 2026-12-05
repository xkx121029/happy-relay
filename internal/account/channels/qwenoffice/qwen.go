// Package qwen_office 复刻阿里千问办公（渠道 ID: qwen_office）的反代逻辑。
// 来源: fc.java + z9.java。COSY 签名的变体：meta.info 放 AES 加密的用户信息，
// Cosy-Key 放 RSA 加密的随机 AES 密钥；请求体用私有 6bit 编码。
package qwenoffice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHostAPI = "https://gateway.qwenwork.cn"
	defaultHostWeb = "https://qwenwork.cn"
	epChat         = "/algo/api/v2/service/pro/sse/agent_chat_generation?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
	epModels       = "/algo/api/v2/model/list?Encode=1"
	epUserInfo     = "/user/info"
	product        = "qoder_work"
	version        = "1.1.59"
	uaValue        = "qoderwork/2.1.0"
)

// Adapter 实现 channel.Adapter。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "qwen_office" }

// DefaultModel 由上游列表决定。
func (a *Adapter) DefaultModel() string { return "" }

func hostAPI(acc *channel.Account) string {
	return normHost(acc.Conf("host", defaultHostAPI), defaultHostAPI)
}

func hostWeb(acc *channel.Account) string {
	return normHost(acc.Conf("webHost", defaultHostWeb), defaultHostWeb)
}

func normHost(s, def string) string {
	if s == "" {
		return def
	}
	if !strings.HasPrefix(s, "http") {
		s = "https://" + s
	}
	return strings.TrimRight(s, "/")
}

// machineID 复刻 m771：MD5("qwenwork-machine|"+userId) -> UUID 形式。
func machineID(userID string) string {
	return util.UUIDSplit(util.MD5HexStr("qwenwork-machine|" + userID))
}

// digestUUID 复刻 m774：SHA-256 全量 hex -> UUID 形式。
func digestUUID(s string) string {
	return util.UUIDSplit(util.SHA256HexStr(s))
}

type jwtInfo struct {
	UserID string
	Name   string
	Email  string
}

func parseJWT(token string) jwtInfo {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return jwtInfo{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return jwtInfo{}
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return jwtInfo{}
	}
	return jwtInfo{
		UserID: jx.Str(m, "user_id"),
		Name:   util.NonEmpty(jx.Str(m, "username"), jx.Str(m, "name")),
		Email:  jx.Str(m, "email"),
	}
}

// sign 复刻 z9.m2459。
func sign(acc *channel.Account, fullURL, encodedBody, modelKey string, isChat bool) map[string]string {
	tok := acc.GetToken()
	id := parseJWT(tok)
	uid := util.NonEmpty(id.UserID, acc.UserID)
	machine := machineID(uid)
	ts := util.Itoa(util.NowSec())

	info := util.OrderedJSON(
		util.KV{K: "uid", V: uid},
		util.KV{K: "aid", V: ""},
		util.KV{K: "name", V: id.Name},
		util.KV{K: "email", V: id.Email},
		util.KV{K: "security_oauth_token", V: tok},
	)
	aesKey := []byte(util.Truncate(util.UUIDNoDash(), 16))
	infoEnc, keyEnc, err := util.CosyWrapInfo(info, aesKey)
	if err != nil {
		infoEnc, keyEnc = "", ""
	}
	meta := base64.StdEncoding.EncodeToString([]byte(util.OrderedJSON(
		util.KV{K: "version", V: "v1"},
		util.KV{K: "requestId", V: util.UUID()},
		util.KV{K: "info", V: infoEnc},
		util.KV{K: "cosyVersion", V: version},
		util.KV{K: "ideVersion", V: ""},
	)))
	path := urlPath(fullURL)
	raw := meta + "\n" + keyEnc + "\n" + ts + "\n" + encodedBody + "\n" + path
	auth := "Bearer COSY." + meta + "." + util.MD5HexStr(raw)

	h := map[string]string{
		"Accept":                     acceptOf(isChat),
		"Accept-Encoding":            "identity",
		"Content-Type":               "application/json",
		"Authorization":              auth,
		"Cosy-Business-Product":      product,
		"Cosy-Business-Type":         "agent",
		"Cosy-ClientIp":              machine,
		"Cosy-ClientType":            "6",
		"Cosy-Data-Policy":           "disagree",
		"Cosy-Date":                  ts,
		"Cosy-Key":                   keyEnc,
		"Cosy-MachineId":             machine,
		"Cosy-MachineToken":          machine,
		"Cosy-MachineType":           "5",
		"Cosy-MachineOS":             "aarch64_android",
		"Cosy-Scene":                 "qwork",
		"Cosy-User":                  uid,
		"Cosy-Version":               version,
		"Login-Version":              "v2",
		"User-Agent":                 uaValue,
		"X-Request-Id":               util.UUID(),
		"X-QwenWork-Version":         "2.1.0",
		"X-QwenWork-Release-Version": "2.1.0",
		"X-QwenWork-Build":           "2.1.0-",
		"X-QwenWork-Platform":        "android",
		"X-QwenWork-Arch":            "aarch64",
		"X-QwenWork-Channel":         "stable",
	}
	if isChat {
		delete(h, "Cosy-ClientIp")
		delete(h, "Cosy-MachineToken")
		delete(h, "Cosy-MachineType")
		h["Cache-Control"] = "no-cache"
		h["X-Model-Key"] = modelKey
		h["X-Model-Source"] = "system"
	}
	return h
}

func acceptOf(isChat bool) string {
	if isChat {
		return "text/event-stream"
	}
	return "application/json"
}

func urlPath(fullURL string) string {
	u, err := url.Parse(fullURL)
	if err != nil {
		return "/"
	}
	p := u.Path
	if strings.HasPrefix(p, "/algo") {
		p = p[5:]
	}
	if p == "" {
		return "/"
	}
	return p
}

// buildChatBody 复刻 fc.java 的聊天请求体。
func buildChatBody(acc *channel.Account, req *oai.Request) map[string]any {
	model := req.Model()
	jwt := acc.GetToken()
	id := parseJWT(jwt)
	uid := util.NonEmpty(id.UserID, acc.UserID)

	msgs := req.Messages()
	// 会话指纹：prompt_cache_key 优先，否则 SHA256_UUID(model + 前两条消息)
	var fpInput strings.Builder
	fpInput.WriteString(model)
	for i, m := range msgs {
		if i >= 2 {
			break
		}
		fpInput.WriteString("|" + jx.Str(m, "role") + ":" + contentText(m["content"]))
	}
	sessionID := req.Str("prompt_cache_key", "")
	if sessionID == "" {
		sessionID = digestUUID(fpInput.String())
	}

	lastUser := ""
	lastUserIdx := -1
	for i, m := range msgs {
		if jx.Str(m, "role") == "user" {
			lastUser = contentText(m["content"])
			lastUserIdx = i
		}
	}
	reqSetInput := fpInput.String()
	if lastUserIdx >= 0 {
		reqSetInput += "|u" + util.Itoa(int64(lastUserIdx)) + ":" + lastUser
	} else {
		reqSetInput += "|no-user"
	}
	requestSetID := digestUUID(reqSetInput)
	requestID := util.UUID()

	maxTokens := req.Int("max_tokens", req.Int("max_completion_tokens", 32000))
	out := map[string]any{
		"request_id":     requestID,
		"request_set_id": requestSetID,
		"chat_record_id": requestID,
		"session_id":     sessionID,
		"parameters": map[string]any{
			"enable_thinking": true,
			"max_tokens":      maxTokens,
			"context_length":  pickContextLength(msgs, maxTokens),
		},
		"business": map[string]any{
			"product":   product,
			"version":   version,
			"type":      "agent",
			"id":        requestSetID,
			"qwen-work": "name",
		},
		"messages": normalizeMessages(msgs),
		"stream":   true,
	}
	if temp, ok := jx.Float(req.Raw, "temperature"); ok && temp >= 0 {
		out["parameters"].(map[string]any)["temperature"] = temp
	}
	if tools := normalizeTools(req.Get("tools")); len(tools) > 0 && req.Str("tool_choice", "auto") != "none" {
		out["tools"] = tools
	}
	_ = uid
	return out
}

func contentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, p := range c {
			if pm, ok := p.(map[string]any); ok && jx.Str(pm, "type") == "text" {
				sb.WriteString(jx.Str(pm, "text"))
			}
		}
		return sb.String()
	}
	return ""
}

func normalizeMessages(msgs []map[string]any) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		copyM := map[string]any{}
		for k, v := range m {
			copyM[k] = v
		}
		if jx.Str(m, "role") == "tool" {
			t := contentText(m["content"])
			if t == "" {
				t = "(no output)"
			}
			copyM["content"] = t
			if jx.Bool(m, "is_error") || jx.Bool(m, "isError") {
				copyM["content"] = "错误: " + t
			}
		}
		out = append(out, copyM)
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
		params := fn["parameters"]
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        jx.Str(fn, "name"),
				"description": jx.Str(fn, "description"),
				"parameters":  params,
			},
		})
	}
	return out
}

// pickContextLength 复刻源码的 100k/200k/400k/1M 分档。
func pickContextLength(msgs []map[string]any, maxTokens int) int {
	b, _ := json.Marshal(msgs)
	need := len(b)/3 + maxTokens
	for _, tier := range []int{100000, 200000, 400000, 1000000} {
		if need <= tier {
			return tier
		}
	}
	return 1000000
}

// Chat 聊天反代（私有编码 + COSY 签名，SSE 透传）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "千问办公未登录")
	}
	body := buildChatBody(acc, req)
	raw, _ := util.MarshalNoEscape(body)
	encoded := util.QwenBodyEncode(raw)
	fullURL := hostAPI(acc) + acc.Conf("epChat", epChat)
	h := sign(acc, fullURL, encoded, req.Model(), true)

	resp, err := httpx.DoStream(ctx, http.MethodPost, fullURL, h, []byte(encoded))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "千问办公请求失败: "+err.Error())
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
	fullURL := hostAPI(acc) + acc.Conf("epModels", epModels)
	h := sign(acc, fullURL, util.QwenBodyEncode(nil), "", false)
	resp, data, err := httpx.Do(ctx, http.MethodGet, fullURL, h, nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "千问办公模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "千问办公模型列表返回非 JSON")
	}
	var out []oai.Model
	for _, it := range jx.PickMaps(root, "qwork", "data.qwork", "data", "models") {
		if v, ok := it["enable"].(bool); ok && !v {
			continue
		}
		key := jx.Str(it, "key")
		if key == "" {
			continue
		}
		m := oai.Model{ID: key, Object: "model", OwnedBy: "qwenwork"}
		m.Name = util.NonEmpty(jx.Str(it, "display_name"), key)
		m.Description = jx.Str(it, "description")
		if pf, ok := jx.Float(it, "price_factor"); ok && pf >= 0 {
			m.Credits = "x" + strings.TrimRight(strings.TrimRight(util.FormatFloat(pf), "0"), ".")
		}
		m.SupportsImages = jx.Bool(it, "is_vl")
		m.SupportsReasoning = jx.Bool(it, "is_reasoning")
		m.MaxInputTokens = jx.Int(it, "max_input_tokens")
		out = append(out, m)
	}
	return out, nil
}

var jwtRe = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)

// Refresh 复刻 mo213：用 Cookie 请求 /user/info，从中抓新的 JWT。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	cookie := cleanCookie(acc.Cookie)
	if cookie == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "千问办公缺少 Cookie")
	}
	h := map[string]string{
		"Cookie":     cookie,
		"Accept":     "application/json",
		"Referer":    hostWeb(acc) + "/app/",
		"User-Agent": uaValue,
	}
	resp, data, err := httpx.Do(ctx, http.MethodGet, hostWeb(acc)+epUserInfo, h, nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "千问办公换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	tok := ""
	if m := jwtRe.FindSubmatch(data); len(m) > 0 {
		tok = string(m[0])
	}
	if tok == "" {
		for _, c := range resp.Header.Values("Set-Cookie") {
			if m := jwtRe.FindString(c); m != "" {
				tok = m
				break
			}
		}
	}
	if tok == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "千问办公换票响应里没有新 JWT")
	}
	acc.SetToken(tok)
	return &channel.TokenSet{AccessToken: tok, ExpiresAt: jwtExpMs(tok)}, nil
}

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

func jwtExpMs(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0
	}
	return jx.Int64(m, "exp") * 1000
}
