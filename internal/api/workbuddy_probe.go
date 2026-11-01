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
	return probeUpstream(ctx, probeClient, p.Kind, baseURL, key, p.NoVersionPath)
}

// wbProbeModelsToJSON 把探测到的模型清单转成 JSON（给 agent 回灌用）。
func wbProbeModelsToJSON(models []probeModel) string {
	b, err := json.Marshal(models)
	if err != nil {
		return "[]"
	}
	return string(b)
}
