package store

import (
	"strings"
	"testing"
)

func TestProviderPresetsShape(t *testing.T) {
	list := ProviderPresets()
	if len(list) == 0 {
		t.Fatal("上游平台模板不应为空")
	}
	seen := map[string]bool{}
	for _, p := range list {
		if p.ID == "" || p.Name == "" || p.Credential == "" {
			t.Fatalf("模板字段不完整：%+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("模板 ID 重复：%s", p.ID)
		}
		seen[p.ID] = true
		switch p.Kind {
		case KindOpenAI, KindAnthropic, KindZhipu, KindGemini, KindAutoClaw, KindAccount, KindWorkBuddy:
		default:
			t.Fatalf("模板 %s 使用了未知渠道类型 %q", p.ID, p.Kind)
		}
		// 未支持的平台不校验请求头（它们需要签名，头表达不了）。
		if p.Unsupported {
			if p.UnsupportedReason == "" {
				t.Fatalf("模板 %s 标记为不支持，但没有说明原因", p.ID)
			}
			continue // 不支持的模板可以没有可用端点，BaseURL 允许为空
		}
		if p.BaseURL == "" {
			t.Fatalf("模板 %s 缺少 BaseURL", p.ID)
		}
		// magpie 导入的标准厂商/中转/本地预设（填 Key 即用或本地服务）不需要伪造客户端标识；
		// 只有办公客户端逆向（KindAccount）才需要静态头，上面已单独处理。
		if p.VendorKind != "" {
			continue
		}
		// 账号类上游的鉴权由 internal/账号渠道的实现负责，不需要静态头。
		if p.Kind == KindAccount {
			if p.AccountChannel == "" {
				t.Fatalf("模板 %s 是 账号类型，但没指定 account_channel", p.ID)
			}
			continue
		}
		if p.ID != "autoclaw" && len(p.Headers) == 0 {
			t.Fatalf("模板 %s 应携带必需请求头（客户端标识）", p.ID)
		}
	}
}

// 账号类预设的 account_channel 必须与 internal/account/channels 里注册的
// Adapter.ID() 完全一致，否则运行时会报「未知上游」。曾出现 qwenoffice/qwen_office
// 不一致导致千问办公渠道完全不可用的事故，这里做回归防护。
func TestAccountPresetChannelMatchesAdapter(t *testing.T) {
	valid := map[string]bool{
		"autoclaw": true, "codearts": true, "dumate": true, "loomy": true,
		"meoo": true, "minimax": true, "officeace": true, "qoder": true,
		"qwen_office": true, "raccoon": true, "trae": true, "xfyun": true,
	}
	for _, p := range ProviderPresets() {
		if p.Kind != KindAccount || p.Unsupported {
			continue
		}
		if !valid[p.AccountChannel] {
			t.Fatalf("预设 %s 的 account_channel=%q 不是已注册的账号上游", p.ID, p.AccountChannel)
		}
	}
}

// 逆向上游的令牌要跟着渠道密钥走，头里必须用 {{key}} 引用，
// 否则轮换密钥时还得手改请求头。
func TestProviderPresetKeyPlaceholder(t *testing.T) {
	want := map[string]bool{}
	for _, p := range ProviderPresets() {
		if !want[p.ID] {
			continue
		}
		auth := p.Headers["Authorization"]
		if !strings.Contains(auth, "{{key}}") {
			t.Fatalf("%s 的 Authorization 应引用 {{key}}，实际 %q", p.ID, auth)
		}
	}
}
