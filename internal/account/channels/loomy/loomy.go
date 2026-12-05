// Package loomy 复刻讯飞 Loomy（渠道 ID: loomy）的反代逻辑。
// 来源: C2546D.java。没有请求签名，MD5 只用于生成 chatid/msgid；鉴权是自定义 token 头。
package loomy

import (
	"context"
	"encoding/json"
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
	defaultHost  = "https://loomyad.xunfei.cn/api/v1"
	epChat       = "/chat/completions"
	epModels     = "/models"
	uaValue      = "Loomy|Desktop|Electron|macOS"
	loomyVersion = "0.9.38"
)

// Adapter 实现 channel.Adapter。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "loomy" }

// DefaultModel Loomy 没有明确默认模型，交给上游兜底。
func (a *Adapter) DefaultModel() string { return "" }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

// traceID 复刻 m5841：prefix + "-" + MD5("prefix|" + seed)。
func traceID(acc *channel.Account, prefix string) string {
	seed := util.NonEmpty(acc.UserID, acc.ID, "loomy")
	return prefix + "-" + util.MD5HexStr(prefix+"|"+seed)
}

func baseHeaders(acc *channel.Account) map[string]string {
	return map[string]string{
		"Accept":     "application/json",
		"token":      acc.GetToken(),
		"User-Agent": uaValue,
	}
}

// Chat 聊天反代（强制流式，SSE 透传）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "Loomy 未登录")
	}
	body := req.Clone()
	body.Set("stream", true)

	h := map[string]string{
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"token":         acc.GetToken(),
		"Authorization": "Bearer " + acc.GetToken(),
		"User-Agent":    uaValue,
		"traceparent":   "00-" + util.UUIDNoDash() + "-" + util.Truncate(util.UUIDNoDash(), 16) + "-01",
		"loomy-version": loomyVersion,
		"invokeorigin":  "user",
		"chatid":        traceID(acc, "chat"),
		"msgid":         traceID(acc, "msg"),
	}
	resp, err := httpx.DoStream(ctx, http.MethodPost, host(acc)+acc.Conf("epChat", epChat), h, body.JSON())
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Loomy 请求失败: "+err.Error())
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if resp.StatusCode == http.StatusOK && strings.Contains(ct, "event-stream") {
		return &channel.Stream{ContentType: "text/event-stream", Body: resp.Body}, nil
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var root map[string]any
		_ = json.Unmarshal(data, &root)
		if code := jx.StrAny(root, "code"); code != "" && code != "000000" {
			return nil, channel.NewError(http.StatusBadGateway, code, util.NonEmpty(jx.Str(root, "desc"), "code="+code))
		}
		return nil, channel.NewError(http.StatusBadGateway, nil, "Loomy 返回非流式内容："+util.Truncate(string(data), 300))
	}
	return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
}

var rateSuffix = regexp.MustCompile(`\s*(?:\(|·)\s*x([0-9]+(?:\.[0-9]+)?)\)?\s*$`)

// Models 模型列表（顶层数组或 {data:[]} 都兼容）。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	resp, data, err := httpx.Do(ctx, http.MethodGet, host(acc)+acc.Conf("epModels", epModels), baseHeaders(acc), nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Loomy 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var items []map[string]any
	var arr []any
	if err := json.Unmarshal(data, &arr); err == nil {
		items = jx.ToMaps(arr)
	} else {
		var root map[string]any
		if err := json.Unmarshal(data, &root); err != nil {
			return nil, channel.NewError(http.StatusBadGateway, nil, "Loomy 模型列表返回非 JSON")
		}
		items = jx.Maps(root, "data")
	}
	out := make([]oai.Model, 0, len(items))
	for _, it := range items {
		id := jx.Str(it, "id")
		typ := jx.Str(it, "type")
		if id == "" || (typ != "" && typ != "chat") {
			continue
		}
		name := jx.Str(it, "name")
		if name == "" {
			name = id
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "loomy"}
		if sm := rateSuffix.FindStringSubmatch(name); sm != nil {
			m.Credits = "x" + sm[1]
			name = strings.TrimSpace(rateSuffix.ReplaceAllString(name, ""))
		}
		m.Name = name
		m.MaxInputTokens = jx.Int(it, "context_length")
		m.MaxOutputTokens = jx.Int(it, "max_output_tokens")
		m.SupportsReasoning = jx.Bool(jx.Map(it["capabilities"]), "reasoning")
		m.SupportsTools = jx.Bool(jx.Map(it["capabilities"]), "function_calling")
		m.SupportsImages = jx.HasStrIn(it, "input_modalities", "image")
		m.IsDefault = jx.Bool(it, "is_default_model")
		out = append(out, m)
	}
	return out, nil
}
