package api

import (
	"strings"
	"testing"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/store"
)

// TestPresetLoginMatchesRegistry 保证预设与平台登录模块注册表一致：
//
//   - 每个 KindAccount / KindAutoClaw 预设的渠道必须在注册表里有 LoginSpec
//     （新接平台漏写 channels/<name>/login.go 在这里直接红）；
//   - 预设的 login_mode 必须等于注册表的 mode（单一事实源是注册表）；
//   - browser 型平台的 spec 必须带 StartURL + Hosts 白名单；
//   - 注册了 LoginFlow 的平台，mode 必须是 sms / device（browser 型不走 flow）。
//
// 跑在本包是因为 api 同时依赖 store 与 relay（渠道包由 relay 导入触发 init）。
func TestPresetLoginMatchesRegistry(t *testing.T) {
	for _, p := range store.ProviderPresets() {
		if p.Kind != store.KindAccount && p.Kind != store.KindAutoClaw {
			continue
		}
		ch := p.AccountChannel
		if ch == "" && p.Kind == store.KindAutoClaw {
			ch = "autoclaw"
		}
		if ch == "" {
			continue
		}
		spec, ok := channel.LookupLogin(ch)
		if !ok {
			t.Errorf("预设 %q 的渠道 %q 没有注册 LoginSpec（缺 channels/%s/login.go？）", p.ID, ch, ch)
			continue
		}
		if spec.Mode != p.LoginMode {
			t.Errorf("预设 %q login_mode=%q 与注册表 mode=%q 不一致（渠道 %s）", p.ID, p.LoginMode, spec.Mode, ch)
		}
		if spec.Mode == channel.LoginModeBrowser && (spec.StartURL == "" || len(spec.Hosts) == 0) {
			t.Errorf("browser 型平台 %s 缺 StartURL 或 Hosts 白名单", ch)
		}
		if spec.Mode == channel.LoginModeManual {
			t.Errorf("渠道 %s 注册为 manual 却被预设启用站内登录（预设 %q）", ch, p.ID)
		}
	}
	for _, spec := range channel.LoginSpecs() {
		if spec.Mode != channel.LoginModeSMS && spec.Mode != channel.LoginModeDevice {
			continue
		}
		if _, ok := channel.LookupLoginFlow(spec.Channel); !ok && spec.Channel != "autoclaw" {
			// autoclaw 走专属短信流程（/autoclaw/send-code），不是通用 LoginFlow。
			t.Errorf("渠道 %s mode=%s 却没有注册 LoginFlow 实现", spec.Channel, spec.Mode)
		}
	}
}

// TestBrowserSpecHostsAreHTTPS 确保所有 browser 型平台的白名单都是官方域名
// （https 可达），避免把代理端口开到内网或调试域名上。
func TestBrowserSpecHostsAreOfficial(t *testing.T) {
	for _, spec := range channel.LoginSpecs() {
		if spec.Mode != channel.LoginModeBrowser {
			continue
		}
		if !strings.HasPrefix(spec.StartURL, "https://") {
			t.Errorf("平台 %s 的 StartURL 必须 https：%s", spec.Channel, spec.StartURL)
		}
		for _, h := range spec.Hosts {
			if h == "" || strings.Contains(h, "localhost") || strings.Contains(h, "127.0.0.1") {
				t.Errorf("平台 %s 白名单含非法 host：%q", spec.Channel, h)
			}
		}
	}
}
