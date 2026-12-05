package store

// 本文件收录 magpie 社区插件（@magpie-community/opencode-*-auth）里的
// 「订阅账号」渠道模板，数据提取于 2026-12，来源：
//
//	https://github.com/magpie-community/plugins（npm 上的 12 个 auth 插件）
//
// 与 presets_magpie.go 的区别：
//   - magpie 厂商预设是「填 API Key 即用」的按量接口；
//   - 这里是「买的是订阅、凭据来自官方客户端」的渠道：WorkBuddy 套餐、
//     Cursor、Grok Build、Factory、Kiro 等。多数要 OAuth 令牌或 Cookie，
//     少数（Cursor / Devin / Kiro / Zed / Antigravity）用的是私有 RPC 协议，
//     普通 HTTP 中转接不了，统一标记 Unsupported 并写明原因。
//
// VendorKind 统一为 "subscription"，前端据此单独分组。
func subscriptionPresets() []ProviderPreset {
	return []ProviderPreset{
		// ---------- 可直接用普通 HTTP 接入的订阅 ----------
		{
			ID:         "workbuddy",
			Name:       "WorkBuddy（腾讯 CodeBuddy）",
			Short:      "WorkBuddy",
			VendorKind: "subscription",
			Icon:       "workbuddy",
			Kind:       KindWorkBuddy,
			BaseURL:    "https://copilot.tencent.com",
			Credential: "WorkBuddy 账号：建好渠道后点「官方授权」登录（浏览器授权，令牌自动续期）",
			Note: "国内版（CodeBuddy 套餐）。上游是 <base>/v2/chat/completions，请求 UA 必须是 WorkBuddy/<版本>，否则报 10085；" +
				"令牌存在渠道 Meta 里，不要直接编辑。国际版请选 WorkBuddy AI。",
			SignupURL: "https://www.workbuddy.cn/profile/keys",
			Website:   "https://www.workbuddy.cn",
			Models:    []string{"deepseek-v4.1-flash", "glm-5.3", "kimi-k3", "minimax-m3", "hy3"},
		},
		{
			ID:         "workbuddy-ai",
			Name:       "WorkBuddy AI（国际版）",
			Short:      "WorkBuddy AI",
			VendorKind: "subscription",
			Icon:       "workbuddy",
			Kind:       KindWorkBuddy,
			BaseURL:    "https://www.workbuddy.ai",
			Credential: "WorkBuddy AI 账号：建好渠道后点「官方授权」登录",
			Note: "国际版（realm=global，域名 workbuddy.ai），接口同样是 <base>/v2/chat/completions；国际版没有每日签到活动。" +
				"若授权后入口被写成国内域名，在渠道详情改回 https://www.workbuddy.ai 即可。",
			SignupURL: "https://www.workbuddy.ai/profile/keys",
			Website:   "https://www.workbuddy.ai",
			Models:    []string{"deepseek-v4.1-flash", "glm-5.3", "kimi-k3", "minimax-m3"},
		},
		{
			ID:         "commandcode-plan",
			Name:       "Command Code",
			Short:      "Command Code",
			VendorKind: "subscription",
			Icon:       "commandcode",
			Kind:       KindOpenAI,
			BaseURL:    "https://api.commandcode.ai/provider/v1",
			Headers: map[string]string{
				"Authorization": "Bearer {{key}}",
				"x-api-key":     "{{key}}",
			},
			AnthropicURL: "https://api.commandcode.ai/provider/v1/messages",
			Credential:   "Command Code API Key（commandcode.ai/settings/keys）",
			Note: "Pro / GOAT / Max / Ultra / Teams 走 Provider API：Claude 系模型用 Anthropic Messages 协议，" +
				"其余模型走 chat completions。Go 计划只认 CLI 的 /alpha/generate，暂不支持。",
			SignupURL: "https://commandcode.ai/settings/keys",
			Website:   "https://commandcode.ai",
			LoginMode: "manual",
			CredentialFields: []PresetCredentialField{
				{Key: "key", Label: "Command Code API Key", Placeholder: "commandcode.ai/settings/keys 里创建", Secret: true, Required: true},
			},
			Models: []string{"claude-sonnet-5", "claude-fable-5-1"},
		},
		{
			ID:         "factory",
			Name:       "Factory（Droid）",
			Short:      "Factory",
			VendorKind: "subscription",
			Icon:       "factory",
			Kind:       KindOpenAI,
			BaseURL:    "https://api.factory.ai/api/llm/o/v1",
			Headers: map[string]string{
				"Authorization":    "Bearer {{key}}",
				"X-Factory-Client": "cli",
				"X-Client-Version": "1.24.0",
				"User-Agent":       "factory-cli/1.24.0",
			},
			AnthropicURL: "https://api.factory.ai/api/llm/a/v1",
			Credential:   "Factory API Key（fk-…）或 droid 设备码登录后的 access token",
			Note: "请求必须带 droid 的 UA 与版本头，否则上游回 403。EU 组织把入口换成 api.eu.factory.ai；" +
				"组织头 X-Factory-Org-Id 可选。Claude 模型走 /api/llm/a/v1（Anthropic 协议）。",
			SignupURL: "https://factory.ai",
			Website:   "https://factory.ai",
			LoginMode: "manual",
			CredentialFields: []PresetCredentialField{
				{Key: "key", Label: "Factory API Key（fk-…）", Placeholder: "FACTORY_API_KEY", Secret: true, Required: true},
			},
			Models: []string{"claude-opus-5", "claude-sonnet-5", "gpt-6-sol"},
		},
		{
			ID:         "grok",
			Name:       "Grok（SuperGrok / X Premium+）",
			Short:      "Grok",
			VendorKind: "subscription",
			Icon:       "grok",
			Kind:       KindOpenAI,
			BaseURL:    "https://cli-chat-proxy.grok.com/v1",
			Headers: map[string]string{
				"Authorization":            "Bearer {{key}}",
				"x-grok-client-version":    "1.0.41",
				"x-xai-token-auth":         "xai-grok-cli",
				"x-grok-client-identifier": "grok-shell",
				"x-grok-client-mode":       "headless",
				"User-Agent":               "grok-shell/1.0.41 (windows; x86_64)",
			},
			Credential: "Grok Build CLI 的 OAuth access token（grok login --device-auth 后从 ~/.grok 取），不是 api.x.ai 的按量 Key",
			Note: "走的是 Grok Build CLI 的订阅代理；令牌会过期，过期后重新执行 grok login 再粘贴。" +
				"模型名用 `grok models` 列出的 id（如 grok-4.7）。",
			SignupURL: "https://x.ai/cli",
			Website:   "https://x.ai",
			LoginMode: "manual",
			CredentialFields: []PresetCredentialField{
				{Key: "key", Label: "access_token", Placeholder: "~/.grok 下的 OAuth access token", Secret: true, Required: true},
			},
			Models: []string{"grok-4.7"},
		},
		{
			ID:            "mimo-app",
			Name:          "小米 MiMo",
			Short:         "MiMo",
			VendorKind:    "subscription",
			Icon:          "xiaomi",
			Kind:          KindOpenAI,
			BaseURL:       "https://mimo-server-sgp.xiaomimimo.com/api/route",
			NoVersionPath: true,
			Headers: map[string]string{
				"Cookie":           "{{key}}",
				"X-Mimo-Source":    "mimocode-cli-free",
				"X-Client-Version": "26.929.292248",
				"User-Agent":       "miNative PC/Normal Windows_NT/10.0.26100 SDKV/1.0.0 DEVT/PC DEVS/Windows APP/miaccount_desktop APPV/0.1.0",
			},
			Credential: "小米账号登录 MiMo 后的 Cookie（含 serviceToken / userId / cUserId）",
			Note: "聊天路径是 <base>/chat/completions（已设 no_version_path）。俄区 / 印区分别换成 mimo-server-ru / mimo-server-in；" +
				"Cookie 约一天失效，失效后重新登录再粘。模型 mimo-auto 实际按 mimo-pro 请求。",
			SignupURL: "https://platform.xiaomimimo.com",
			Website:   "https://platform.xiaomimimo.com",
			LoginMode: "manual",
			CredentialFields: []PresetCredentialField{
				{Key: "key", Label: "MiMo Cookie", Placeholder: "serviceToken=…; userId=…; cUserId=…", Secret: true, Required: true},
			},
			Models: []string{"mimo-pro", "mimo-v2.6-pro", "mimo-flash"},
		},
		{
			ID:         "zcode",
			Name:       "ZCode（GLM Coding Plan）",
			Short:      "ZCode",
			VendorKind: "subscription",
			Icon:       "zai",
			Kind:       KindAnthropic,
			BaseURL:    "https://api.z.ai/api/anthropic/v1",
			Credential: "ZCode 的 zcode-api-key（GLM Coding Plan 项目里创建）",
			Note: "国际站 Z.ai 用 api.z.ai；国内 BigModel 用户把入口换成 https://open.bigmodel.cn/api/anthropic/v1，" +
				"并用智谱 Coding Plan 的 Key。ZCode 免费 Start Plan 需要客户端会话签名，暂不支持。",
			SignupURL: "https://zcode.z.ai",
			Website:   "https://zcode.z.ai",
			LoginMode: "manual",
			CredentialFields: []PresetCredentialField{
				{Key: "key", Label: "zcode-api-key", Placeholder: "ZCode 项目里的 API Key", Secret: true, Required: true},
			},
			Models: []string{"glm-5.3", "glm-5.3-flash"},
		},
		{
			ID:                "qoder-global",
			Name:              "Qoder（国际站）",
			Short:             "Qoder 国际",
			VendorKind:        "subscription",
			Icon:              "qoder",
			Kind:              KindOpenAI,
			BaseURL:           "https://api3.qoder.sh",
			Unsupported:       true,
			UnsupportedReason: "国际站 qoder.com 的 COSY 签名与国内站不同，暂无适配；国内站请用现有「Qoder 阿里云」一键登录",
			Credential:        "Qoder 国际站账号（设备码）",
			Website:           "https://qoder.com",
		},

		// ---------- 私有 RPC / 客户端签名，普通 HTTP 中转接不了 ----------
		{
			ID:                "antigravity",
			Name:              "Antigravity（Google）",
			Short:             "Antigravity",
			VendorKind:        "subscription",
			Icon:              "antigravity",
			Kind:              KindOpenAI,
			BaseURL:           "https://cloudcode-pa.googleapis.com",
			Unsupported:       true,
			UnsupportedReason: "Google Code Assist 内部协议（OAuth + 专用头）；官方会封禁这类客户端，社区插件已下架",
			Credential:        "Google 账号（Code Assist 授权）",
			Website:           "https://antigravity.google",
		},
		{
			ID:                "cursor",
			Name:              "Cursor",
			Short:             "Cursor",
			VendorKind:        "subscription",
			Icon:              "cursor",
			Kind:              KindOpenAI,
			BaseURL:           "https://api2.cursor.sh",
			Unsupported:       true,
			UnsupportedReason: "Cursor Agent API 是 HTTP/2 Connect 双向流 + protobuf，普通 HTTP 中转无法转发；需 cursor-agent 反代",
			Credential:        "Cursor access token（cursor-agent login 或 Integrations 的 API Key 换取）",
			Website:           "https://cursor.com",
		},
		{
			ID:                "devin",
			Name:              "Devin",
			Short:             "Devin",
			VendorKind:        "subscription",
			Icon:              "devin",
			Kind:              KindOpenAI,
			BaseURL:           "https://server.codeium.com",
			Unsupported:       true,
			UnsupportedReason: "Devin 走 Connect RPC（protobuf）的 GetChatMessage，不是 HTTP JSON 接口",
			Credential:        "devin CLI 的 session token 或 cog_ API Key",
			Website:           "https://devin.ai",
		},
		{
			ID:                "kiro",
			Name:              "Kiro（AWS）",
			Short:             "Kiro",
			VendorKind:        "subscription",
			Icon:              "kiro",
			Kind:              KindOpenAI,
			BaseURL:           "https://runtime.us-east-1.kiro.dev",
			Unsupported:       true,
			UnsupportedReason: "Kiro / CodeWhisperer 的 generateAssistantResponse 需要 AWS 签名与专用请求体，普通中转接不了",
			Credential:        "Kiro 账号（AWS Builder ID / IAM Identity Center / Google / GitHub）",
			Website:           "https://kiro.dev",
		},
		{
			ID:                "zed",
			Name:              "Zed",
			Short:             "Zed",
			VendorKind:        "subscription",
			Icon:              "zed",
			Kind:              KindOpenAI,
			BaseURL:           "https://cloud.zed.dev",
			Unsupported:       true,
			UnsupportedReason: "cloud.zed.dev 的 /completions 要用 provider_request 包装、并先用 RSA 登录换模型令牌，无法用普通 BaseURL 接入",
			Credential:        "Zed 账号（编辑器内登录）",
			Website:           "https://zed.dev",
		},
	}
}
