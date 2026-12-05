package store

import "testing"

// TestSubscriptionPresets 校验订阅渠道模板（presets_subs.go）：
// 每条都是 magpie 社区插件里的一个订阅，注册齐全且关键端点 / 鉴权头没写错。
func TestSubscriptionPresets(t *testing.T) {
	all := ProviderPresets()
	byID := map[string]ProviderPreset{}
	for _, p := range all {
		byID[p.ID] = p
	}

	// 可直连的订阅：必须给出 BaseURL、Kind 正确。
	supported := map[string]struct {
		kind    string
		baseURL string
	}{
		"workbuddy":        {KindWorkBuddy, "https://copilot.tencent.com"},
		"workbuddy-ai":     {KindWorkBuddy, "https://www.workbuddy.ai"},
		"commandcode-plan": {KindOpenAI, "https://api.commandcode.ai/provider/v1"},
		"factory":          {KindOpenAI, "https://api.factory.ai/api/llm/o/v1"},
		"grok":             {KindOpenAI, "https://cli-chat-proxy.grok.com/v1"},
		"mimo-app":         {KindOpenAI, "https://mimo-server-sgp.xiaomimimo.com/api/route"},
		"zcode":            {KindAnthropic, "https://api.z.ai/api/anthropic/v1"},
	}
	for id, want := range supported {
		p, ok := byID[id]
		if !ok {
			t.Fatalf("缺少订阅预设 %s", id)
		}
		if p.VendorKind != "subscription" {
			t.Fatalf("%s 的 VendorKind = %q，应为 subscription", id, p.VendorKind)
		}
		if p.Unsupported {
			t.Fatalf("%s 标注了 Unsupported，但它应该能直连", id)
		}
		if p.Kind != want.kind {
			t.Fatalf("%s 的 Kind = %q，应为 %q", id, p.Kind, want.kind)
		}
		if p.BaseURL != want.baseURL {
			t.Fatalf("%s 的 BaseURL = %q，应为 %q", id, p.BaseURL, want.baseURL)
		}
		if p.Credential == "" {
			t.Fatalf("%s 缺少凭据说明", id)
		}
	}

	// 需要私有 RPC / 客户端签名的订阅：必须标记 Unsupported 并写明原因。
	unsupported := []string{"qoder-global", "antigravity", "cursor", "devin", "kiro", "zed"}
	for _, id := range unsupported {
		p, ok := byID[id]
		if !ok {
			t.Fatalf("缺少订阅预设 %s", id)
		}
		if !p.Unsupported {
			t.Fatalf("%s 应标记 Unsupported（需要专属协议）", id)
		}
		if p.UnsupportedReason == "" {
			t.Fatalf("%s 标了 Unsupported 却没写原因", id)
		}
	}

	// 几个容易写错的鉴权细节，单独钉住。
	if h := byID["commandcode-plan"].Headers; h["x-api-key"] != "{{key}}" || h["Authorization"] != "Bearer {{key}}" {
		t.Fatalf("commandcode-plan 的鉴权头不对：%#v", h)
	}
	if byID["zcode"].Kind == KindAnthropic && byID["zcode"].BaseURL[len(byID["zcode"].BaseURL)-3:] != "/v1" {
		t.Fatalf("zcode 的 Anthropic 入口必须以 /v1 结尾，实际 %q", byID["zcode"].BaseURL)
	}
	if !byID["mimo-app"].NoVersionPath {
		t.Fatalf("mimo-app 的聊天路径自带 /api/route，必须标记 NoVersionPath")
	}
	if byID["grok"].Headers["x-xai-token-auth"] != "xai-grok-cli" {
		t.Fatalf("grok 缺少 Grok Build 的身份头 x-xai-token-auth")
	}
}
