// Package autoclaw 复刻智谱 AutoGLM（渠道 ID: autoclaw）的反代逻辑。
// 来源: C0395.java。特点是自建请求签名 X-Auth-Sign = SHA256(appId&ts&secret)。
package autoclaw

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost = "https://autoglm-acceleration-api.zhipuai.cn"
	appID       = "100001"
	secret      = "f327a8dd69decacbd47a7e388731f788"
	version     = "1.18.5"

	epChat    = "/autoclaw-proxy/proxy/autoclaw/v1/chat/completions"
	epModels  = "/autoclaw-proxy/proxy/autoclaw-model-config"
	epRefresh = "/userapi/v1/refresh"
)

const systemPrompt = "You are a personal assistant running inside OpenClaw.\n\n## Tooling\nAvailable tools are policy-filtered. Names are case-sensitive; call exactly as listed.\n"

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "autoclaw" }

// DefaultModel 源码默认模型。
func (a *Adapter) DefaultModel() string { return "zai_auto" }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

// sign 复刻 buildAuthHeaders：秒级时间戳 + SHA256(appId&ts&secret)。
// useMD5 为 true 时用于换票接口（源码第 594 行改为 MD5）。
func sign(useMD5 bool) (ts, signature string) {
	ts = fmt.Sprintf("%d", util.NowSec())
	raw := appID + "&" + ts + "&" + secret
	if useMD5 {
		signature = util.MD5HexStr(raw)
	} else {
		signature = util.SHA256HexStr(raw)
	}
	return ts, signature
}

func authHeaders(acc *channel.Account, isChat bool) map[string]string {
	ts, sig := sign(false)
	h := map[string]string{
		"Content-Type":     "application/json",
		"User-Agent":       "autoglm_app/1.0",
		"X-Version":        version,
		"X-Tm":             "mac",
		"X-Product":        "autoclaw",
		"X-Client-Type":    "pc",
		"X-Channel":        "official",
		"X-Lang":           "zh-CN",
		"X-Auth-Appid":     appID,
		"X-Auth-TimeStamp": ts,
		"X-Auth-Sign":      sig,
	}
	if isChat {
		h["Accept"] = "text/event-stream, application/json"
	} else {
		h["Accept"] = "application/json, text/plain, */*"
	}
	if tok := acc.GetToken(); tok != "" {
		bearer := tok
		if !strings.HasPrefix(strings.ToLower(bearer), "bearer ") {
			bearer = "Bearer " + bearer
		}
		h["Authorization"] = bearer
		h["X-Authorization"] = bearer
	}
	return h
}

// mapModel 复刻 mo218 内联的模型名映射。
func mapModel(m string) string {
	switch {
	case strings.HasPrefix(m, "zai_") || strings.HasPrefix(m, "zaicoding_"):
		return m
	case strings.EqualFold(m, "auto"), strings.EqualFold(m, "main-auto"):
		return "zai_auto"
	case strings.Contains(m, "glm-5.3-flashx-legal"):
		return "zai_glm-5.3-flashx-legal"
	case strings.Contains(m, "glm-5.3-flash"):
		return "zai_glm-5.3-flash"
	case strings.Contains(m, "glm-5.3"):
		return "zaicoding_glm-5.3"
	case strings.Contains(m, "glm-x-preview"):
		return "zai_glm-x-preview"
	case strings.Contains(m, "auto-fast"):
		return "zai_auto-fast"
	default:
		return "zai_auto"
	}
}

// Chat 聊天反代（SSE 透传）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, 410000, "AutoClaw 未登录")
	}
	model := req.Model()
	if model == "" {
		model = "zai_auto"
	}
	body := req.Clone()
	body.Set("model", model)
	body.Delete("user")
	injectSystem(body)
	if body.Bool("stream", false) && !body.Has("stream_options") {
		body.Set("stream_options", map[string]any{"include_usage": true})
	}

	h := authHeaders(acc, true)
	h["X-Request-Model"] = mapModel(model)

	resp, err := httpx.DoStream(ctx, http.MethodPost, host(acc)+acc.Conf("epChat", epChat), h, body.JSON())
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "AutoClaw 请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
}

func injectSystem(body *oai.Request) {
	msgs, ok := body.Raw["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return
	}
	first, ok := msgs[0].(map[string]any)
	role, _ := first["role"].(string)
	if !ok || role != "system" {
		body.Raw["messages"] = append([]any{map[string]any{"role": "system", "content": systemPrompt}}, msgs...)
		return
	}
	content, _ := first["content"].(string)
	if !strings.HasPrefix(content, "You are a personal assistant running inside OpenClaw.") {
		first["content"] = systemPrompt + content
	}
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), authHeaders(acc, false), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "AutoClaw 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "AutoClaw 模型列表返回非 JSON")
	}
	items := jx.PickMaps(root, "models", "list", "data", "data.models", "data.model_list")
	out := make([]oai.Model, 0, len(items))
	for _, it := range items {
		id := util.NonEmpty(jx.Str(it, "id"), jx.Str(it, "model"), jx.Str(it, "model_id"), jx.Str(it, "name"))
		if id == "" {
			continue
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "autoclaw"}
		m.Name = util.NonEmpty(jx.Str(it, "display_name"), jx.Str(it, "name"), id)
		if rate, ok := jx.Float(it, "creditCostFactor"); ok && rate > 0 {
			m.Credits = fmt.Sprintf("x%g", rate)
		}
		m.MaxInputTokens = jx.Int(it, "contextWindow", "context_window")
		m.MaxOutputTokens = jx.Int(it, "maxTokens", "max_tokens")
		m.SupportsReasoning = jx.Bool(it, "reasoning")
		m.SupportsImages = jx.Bool(it, "multimodal") || jx.HasStrIn(jx.Map(it["modalities"]), "input", "image")
		m.Description = jx.Str(it, "tooltip")
		out = append(out, m)
	}
	return out, nil
}

// Refresh 换票（源码用 MD5 签名）。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	if acc.RefreshToken == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "AutoClaw 缺少 refresh_token")
	}
	ts, sig := sign(true)
	h := map[string]string{
		"Content-Type":     "application/json",
		"Accept":           "application/json, text/plain, */*",
		"User-Agent":       "autoglm_app/1.0",
		"X-Version":        version,
		"X-Product":        "autoclaw",
		"X-Auth-Appid":     appID,
		"X-Auth-TimeStamp": ts,
		"X-Auth-Sign":      sig,
	}
	body := util.OrderedJSON(
		util.KV{K: "refresh_token", V: acc.RefreshToken},
		util.KV{K: "source_id", V: "autoclaw"},
		util.KV{K: "device_id", V: util.NonEmpty(acc.DeviceID, util.MD5HexStr("device:"+acc.ID))},
	)
	resp, data, err := httpx.Do(ctx, http.MethodPost, host(acc)+acc.Conf("epRefresh", epRefresh), h, []byte(body))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "AutoClaw 换票失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	d := jx.Map(root["data"])
	token := util.NonEmpty(jx.Str(d, "access_token"), jx.Str(root, "access_token"))
	if token == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "AutoClaw 换票响应缺少 access_token")
	}
	ts2 := &channel.TokenSet{AccessToken: token, RefreshToken: jx.Str(d, "refresh_token")}
	if exp := jx.Int64(d, "expires_at"); exp > 0 {
		ts2.ExpiresAt = exp * 1000
	}
	acc.SetToken(token)
	if ts2.RefreshToken != "" {
		acc.RefreshToken = ts2.RefreshToken
	}
	return ts2, nil
}
