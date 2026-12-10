package relay

import (
	"testing"

	"happy-relay/internal/store"
)

// TestAutoDisableReason 只有「确定性坏掉」的失败才摘渠道：
// 鉴权失效与额度耗尽；限流/5xx 交给熔断。
func TestAutoDisableReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"401", &UpstreamError{StatusCode: 401}, "auth"},
		{"403 invalid key", &UpstreamError{StatusCode: 403, Body: "Invalid API key"}, "auth"},
		{"quota", &UpstreamError{StatusCode: 429, Body: `{"code":"insufficient_quota"}`}, "quota"},
		{"402 payment", &UpstreamError{StatusCode: 402}, "quota"},
		{"429 plain rate limit", &UpstreamError{StatusCode: 429, Body: "rate limit"}, ""},
		{"500", &UpstreamError{StatusCode: 500}, ""},
		{"403 model not allowed", &UpstreamError{StatusCode: 403, Body: "model not allowed"}, ""},
		{"nil", nil, ""},
	}
	for _, c := range cases {
		kind, reason := AutoDisableReason(c.err)
		if kind != c.want {
			t.Errorf("%s: got kind %q want %q", c.name, kind, c.want)
		}
		if c.want != "" && reason == "" {
			t.Errorf("%s: 命中的原因不该为空", c.name)
		}
	}
}

// TestAutoDisabled 只认 Meta 里的标记，不因别的字段误判。
func TestAutoDisabled(t *testing.T) {
	if AutoDisabled(store.Provider{}) {
		t.Error("无 Meta 不应判为禁用")
	}
	p := store.Provider{Meta: map[string]string{"auto_disabled_at": "2026-12-07T12:00:00Z"}}
	if !AutoDisabled(p) {
		t.Error("有标记应判为禁用")
	}
	since, reason, kind := AutoDisabledSince(p)
	if since == "" {
		t.Error("应返回禁用时间")
	}
	if reason != "" || kind != "" {
		t.Log("原因可以为空（老数据），不强制")
	}
}
