package api

// WorkBuddy 渠道的探测支持。
//
// 为什么单独写：WorkBuddy 的令牌不在 APIKeys 里（存在渠道 Meta 的
// access_token），realm（cn / global）也在 Meta 里。
// 而通用的 probeUpstream(ctx, client, kind, baseURL, key, ...) 只拿到一个 key，
// 拿不到 realm —— 用它探测 WorkBuddy 必然失败：
//  1. 端点不对：官方模型目录在 /console/enterprises/personal/models
//     （global 是 /v2/...），不是 <base>/v1/models；
//  2. 鉴权不对：探测只读 APIKeys，WorkBuddy 那里是空的。
// 结果就是「agent 探测 WorkBuddy 渠道永远失败」，用户看到的是渠道不可用。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbProbeProvider 探测一个 WorkBuddy 渠道：拉官方模型目录并推断能力。
//
// 复用 wbFetchModels（与面板「官方授权后拉模型」走的是同一条路径），
// 保证探测结果与实际导入的模型一致。
func wbProbeProvider(ctx context.Context, p store.Provider) probeResult {
	out := probeResult{URL: p.Name}
	start := time.Now()
	defer func() { out.Latency = time.Since(start).Milliseconds() }()

	token := strings.TrimSpace(p.Meta["access_token"])
	if token == "" {
		out.Detail = "WorkBuddy 渠道未授权：请先在渠道页点「官方授权」完成登录"
		return out
	}
	realm := relay.WBResolveRealm(p.Meta["realm"], p.Meta["domain"])
	uid := strings.TrimSpace(p.Meta["uid"])
	proxy := strings.TrimSpace(p.Meta["proxy"])

	models, err := wbFetchModels(ctx, realm, uid, token, proxy)
	if err != nil {
		out.Detail = "拉取官方模型目录失败：" + err.Error()
		return out
	}
	out.OK = true
	out.Status = http.StatusOK
	out.Detail = "官方授权正常，可用模型 " + strconv.Itoa(len(models)) + " 个"

	for _, m := range models {
		if m.Disabled {
			continue
		}
		pm := probeModel{ID: m.ID, Capability: store.CapChat}
		if m.MaxOutputTokens > 0 {
			pm.Hint = "最大输出 " + strconv.FormatInt(m.MaxOutputTokens, 10) + " tokens"
		}
		if m.MaxInputTokens > 0 {
			pm.ContextLength = int(m.MaxInputTokens)
		}
		// 支持图片输入的模型要标出来，否则建模型时不会允许带图。
		if m.SupportsImages {
			pm.InputModalities = []string{store.ModalityText, store.ModalityImage}
		}
		out.Models = append(out.Models, pm)
	}
	return out
}

// probeProviderUpstream 探测一个渠道（按渠道对象，而非裸地址+密钥）。
//
// 与 probeUpstream 的区别：能拿到渠道的 Meta，
// 因此 WorkBuddy 这类「令牌存在 Meta 里」的渠道也能正确探测。
func (s *Server) probeProviderUpstream(ctx context.Context, p store.Provider, baseURL, key string) probeResult {
	if p.Kind == store.KindWorkBuddy {
		return wbProbeProvider(ctx, p)
	}
	// AutoGLM 的模型目录同样不在 /v1/models，且在 Meta 里有令牌。
	if p.Kind == store.KindAutoClaw {
		return acProbeProvider(ctx, p)
	}
	// 账号类上游的模型目录由各自的渠道实现负责。
	if p.Kind == store.KindAccount {
		return accountProbeProvider(ctx, p)
	}
	// 渠道自定义了模型目录路径（逆向类上游常见），优先用它。
	if strings.TrimSpace(p.ModelsPath) != "" {
		return probeByModelsPath(ctx, p, baseURL, key)
	}
	return probeUpstream(ctx, probeClient, p.Kind, baseURL, key, p.NoVersionPath)
}

// probeByModelsPath 用渠道自定义的模型目录路径探测。
//
// 很多上游（小浣熊的 /api/web/llm/v2/model_catalog、MiniMax 的 /mavis/api/v1/models、
// 讯飞的 /bot/models/configs）目录不在 /v1/models，靠 ModelsPath 指过去。
func probeByModelsPath(ctx context.Context, p store.Provider, baseURL, key string) probeResult {
	out := probeResult{URL: baseURL}
	start := time.Now()
	defer func() { out.Latency = time.Since(start).Milliseconds() }()

	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = strings.TrimRight(relay.DefaultBaseURL(p.Kind), "/")
	}
	if base == "" {
		out.Detail = "未填写入口地址"
		return out
	}
	if !strings.HasPrefix(base, "http") {
		base = "https://" + base
	}
	path := strings.TrimSpace(p.ModelsPath)
	url := base + "/" + strings.TrimLeft(path, "/")
	if strings.HasPrefix(path, "http") {
		url = path
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		out.Detail = err.Error()
		return out
	}
	// 鉴权头按协议来，和真实调用保持一致。
	switch p.Kind {
	case store.KindAnthropic:
		if key != "" {
			req.Header.Set("x-api-key", key)
			req.Header.Set("Authorization", "Bearer "+key)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	case store.KindGemini:
		if key != "" {
			req.Header.Set("x-goog-api-key", key)
		}
	default:
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	// 渠道自定义头（客户端标识等）必须带上，否则上游会拒。
	for k, v := range p.Headers {
		req.Header.Set(k, relay.RenderHeaderValue(v, key))
	}
	req.Header.Set("Accept", "application/json")

	resp, err := probeClient.Do(req)
	if err != nil {
		out.Detail = "连接失败：" + err.Error()
		return out
	}
	defer resp.Body.Close()
	out.Status = resp.StatusCode
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Detail = fmt.Sprintf("HTTP %d：%s", resp.StatusCode, truncateStr(string(body), 300))
		return out
	}
	out.OK = true
	out.Detail = "连通正常"
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		out.Models = extractModels(parsed, p.Kind)
	}
	if len(out.Models) > 0 {
		out.Detail = fmt.Sprintf("连通正常，发现 %d 个可用模型", len(out.Models))
	} else {
		// 很多上游「未登录」也回 HTTP 200，只是 body 里带错误码，
		// 这时不能报「连通正常」让人以为配好了，要把原始响应摊出来。
		out.Detail = "接口可达但没解析到模型：" + truncateStr(string(body), 200)
	}
	return out
}

// acProbeProvider 探测 AutoGLM 渠道：GET autoclaw-model-config，解析模型目录。
func acProbeProvider(ctx context.Context, p store.Provider) probeResult {
	out := probeResult{}
	start := time.Now()
	defer func() { out.Latency = time.Since(start).Milliseconds() }()

	token := strings.TrimSpace(p.Meta[relay.MetaACAccessToken])
	if token == "" {
		// 没令牌时先用 refresh_token 换一次，避免面板显示「未登录」但其实能救。
		if rt := strings.TrimSpace(p.Meta[relay.MetaACRefreshToken]); rt != "" {
			if tk, err := relay.AutoClawRefresh(ctx, rt, p.Meta[relay.MetaACDeviceID]); err == nil && tk.AccessToken != "" {
				token = tk.AccessToken
			}
		}
	}
	if token == "" {
		out.Detail = "该渠道尚未登录，请先在渠道详情里用手机号 + 验证码完成授权"
		return out
	}
	models, err := relay.AutoClawFetchModels(ctx, token)
	if err != nil {
		out.Detail = err.Error()
		return out
	}
	out.OK = true
	out.Status = http.StatusOK
	now := time.Now()
	for _, m := range models {
		// 上游按可用区间投放模型，未到 from 的先不展示。
		if !m.AvailableFrom.IsZero() && now.Before(m.AvailableFrom) {
			continue
		}
		pm := probeModel{
			ID:               m.ID,
			Capability:       store.CapChat,
			ContextLength:    m.ContextLength,
			OutputModalities: []string{store.ModalityText},
		}
		pm.InputModalities = []string{store.ModalityText}
		if m.SupportsImage {
			pm.InputModalities = append(pm.InputModalities, store.ModalityImage)
		}
		var hints []string
		if m.CreditFactor > 0 && m.CreditFactor != 1 {
			hints = append(hints, fmt.Sprintf("倍率 x%s", strconv.FormatFloat(m.CreditFactor, 'f', -1, 64)))
		}
		if m.Reasoning {
			hints = append(hints, "支持思考")
		}
		if m.Tooltip != "" {
			hints = append(hints, m.Tooltip)
		}
		pm.Hint = strings.Join(hints, " · ")
		out.Models = append(out.Models, pm)
	}
	return out
}

// wbProbeModelsToJSON 把探测到的模型清单转成 JSON（给 agent 回灌用）。
func wbProbeModelsToJSON(models []probeModel) string {
	b, err := json.Marshal(models)
	if err != nil {
		return "[]"
	}
	return string(b)
}


// accountProbeProvider 探测 账号类上游：直接调 internal/account 里对应渠道的模型列表。
func accountProbeProvider(ctx context.Context, p store.Provider) probeResult {
	out := probeResult{}
	start := time.Now()
	defer func() { out.Latency = time.Since(start).Milliseconds() }()

	list, err := relay.AccountModels(ctx, p)
	if err != nil {
		out.Detail = err.Error()
		return out
	}
	out.OK = true
	out.Status = http.StatusOK
	for _, m := range list {
		pm := probeModel{ID: m.ID, Capability: store.CapChat, ContextLength: m.MaxInput}
		if pm.ID == "" {
			continue
		}
		if m.Credits != "" {
			pm.Hint = "倍率 " + m.Credits
		}
		out.Models = append(out.Models, pm)
	}
	if len(out.Models) > 0 {
		out.Detail = fmt.Sprintf("连通正常，发现 %d 个可用模型", len(out.Models))
	}
	return out
}
