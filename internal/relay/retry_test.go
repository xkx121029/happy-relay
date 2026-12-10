package relay

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// TestDecideRetry 覆盖「该不该继续故障转移」的分类：
// 请求本身不合法就收敛，渠道/限流/网络类继续换。
func TestDecideRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want RetryDecision
	}{
		{"nil", nil, RetryStop},
		{"client canceled", context.Canceled, RetryStop},
		{"400 invalid params", &UpstreamError{StatusCode: 400, Message: "invalid temperature"}, RetryStop},
		{"422 validation", &UpstreamError{StatusCode: 422, Message: "bad field"}, RetryStop},
		{"400 model missing", &UpstreamError{StatusCode: 400, Message: "The model `x` does not exist"}, RetryNext},
		{"400 中文模型不存在", &UpstreamError{StatusCode: 400, Message: "模型不存在"}, RetryNext},
		{"401 auth", &UpstreamError{StatusCode: 401}, RetryNext},
		{"403 forbidden", &UpstreamError{StatusCode: 403}, RetryNext},
		{"404 not found", &UpstreamError{StatusCode: 404}, RetryNext},
		{"413 too large", &UpstreamError{StatusCode: 413}, RetryNext},
		{"429 rate", &UpstreamError{StatusCode: 429}, RetryNext},
		{"500 server", &UpstreamError{StatusCode: 500}, RetryNext},
		{"network nil status", &UpstreamError{}, RetryNext},
		{"local error keeps failover", errors.New("令牌刷新失败"), RetryNext},
	}
	for _, c := range cases {
		if got := DecideRetry(c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// TestIsAuthFailure 区分「密钥/账号本身失效」与「权限/内容类 403」：
// 只有前者才该自动禁用渠道。
func TestIsAuthFailure(t *testing.T) {
	if !IsAuthFailure(&UpstreamError{StatusCode: 401, Body: `{"error":"unauthorized"}`}) {
		t.Error("401 应判定为鉴权失效")
	}
	if !IsAuthFailure(&UpstreamError{StatusCode: 403, Body: `{"error":{"message":"Invalid API key"}}`}) {
		t.Error("403 + Invalid API key 应判定为鉴权失效")
	}
	if IsAuthFailure(&UpstreamError{StatusCode: 403, Body: `{"error":"model not allowed for this account"}`}) {
		t.Error("模型无权限的 403 不应自动禁用（换渠道能救）")
	}
	if IsAuthFailure(&UpstreamError{StatusCode: 400, Body: `invalid api key`}) {
		t.Error("400 不参与自动禁用")
	}
}

// TestIsQuotaExhausted 覆盖额度耗尽的各种文案。
func TestIsQuotaExhausted(t *testing.T) {
	yes := []string{
		`{"error":{"code":"insufficient_quota"}}`,
		`You exceeded your current quota, please check your plan`,
		`余额不足，请充值`,
	}
	for _, body := range yes {
		if !IsQuotaExhausted(&UpstreamError{StatusCode: 429, Body: body}) {
			t.Errorf("应识别为额度耗尽：%s", body)
		}
	}
	if IsQuotaExhausted(&UpstreamError{StatusCode: 429, Body: `rate limit exceeded, retry later`}) {
		t.Error("普通限流不应当成额度耗尽")
	}
}

// TestClientStatusFor 上游 401 不能原样透传（会让客户端以为自己的密钥坏了）。
func TestClientStatusFor(t *testing.T) {
	cases := map[int]int{
		429: http.StatusTooManyRequests,
		400: http.StatusBadRequest,
		422: http.StatusUnprocessableEntity,
		413: http.StatusRequestEntityTooLarge,
		401: http.StatusBadGateway,
		403: http.StatusBadGateway,
		500: http.StatusBadGateway,
	}
	for in, want := range cases {
		if got := ClientStatusFor(&UpstreamError{StatusCode: in}); got != want {
			t.Errorf("上游 %d → 客户端 %d，期望 %d", in, got, want)
		}
	}
	if got := ClientStatusFor(errors.New("本地错误")); got != http.StatusBadGateway {
		t.Errorf("非上游错误应 502，得到 %d", got)
	}
}

// TestParseRetryAfter 解析秒数与 HTTP 日期两种写法。
func TestParseRetryAfter(t *testing.T) {
	if d := parseRetryAfter("30"); d != 30*time.Second {
		t.Errorf("秒数解析失败：%v", d)
	}
	if d := parseRetryAfter("99999"); d != 10*time.Minute {
		t.Errorf("离谱值应封顶 10 分钟，得到 %v", d)
	}
	if d := parseRetryAfter(""); d != 0 {
		t.Errorf("空串应为 0，得到 %v", d)
	}
	if d := parseRetryAfter("not-a-date"); d != 0 {
		t.Errorf("非法值应为 0，得到 %v", d)
	}
	future := time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat)
	if d := parseRetryAfter(future); d <= 0 || d > 21*time.Second {
		t.Errorf("HTTP 日期解析异常：%v", d)
	}
}

// TestKeyGuardCooldownAuthFailure 鉴权失败让该密钥进入冷却，其他密钥不受影响。
func TestKeyGuardCooldownAuthFailure(t *testing.T) {
	g := newKeyGuard()
	now := time.Now()
	g.now = func() time.Time { return now }

	if !g.allow(1, "sk-dead") || !g.allow(1, "sk-alive") {
		t.Fatal("初始都应可用")
	}
	g.report(1, "sk-dead", &UpstreamError{StatusCode: 401, Body: "invalid api key"})

	if g.allow(1, "sk-dead") {
		t.Error("鉴权失败的密钥应处于冷却")
	}
	if !g.allow(1, "sk-alive") {
		t.Error("同渠道其他密钥不应被牵连")
	}
	// 指纹不泄露明文
	if fp := KeyFingerprint("sk-dead"); len(fp) != 8 {
		t.Errorf("指纹长度应为 8，得到 %q", fp)
	}
	// 冷却到期后惰性恢复
	now = now.Add(keyCoolAuthFail*2 + time.Second)
	if !g.allow(1, "sk-dead") {
		t.Error("冷却到期后应恢复可用")
	}
}

// TestKeyGuardIgnoresServerError 5xx 属于渠道问题，不该把密钥关进冷却。
func TestKeyGuardIgnoresServerError(t *testing.T) {
	g := newKeyGuard()
	g.report(7, "sk-1", &UpstreamError{StatusCode: 503})
	if !g.allow(7, "sk-1") {
		t.Error("5xx 不应触发密钥冷却")
	}
}

// TestKeyGuardSuccessResets 成功调用立即清除该密钥的失败画像。
func TestKeyGuardSuccessResets(t *testing.T) {
	g := newKeyGuard()
	g.report(2, "sk-1", &UpstreamError{StatusCode: 401})
	if g.allow(2, "sk-1") {
		t.Fatal("应先进入冷却")
	}
	g.report(2, "sk-1", nil)
	if !g.allow(2, "sk-1") {
		t.Error("成功后应立刻恢复")
	}
}

// TestKeyGuardRetryAfter 429 的冷却时长跟随上游 Retry-After。
func TestKeyGuardRetryAfter(t *testing.T) {
	g := newKeyGuard()
	now := time.Now()
	g.now = func() time.Time { return now }
	g.report(3, "sk-1", &UpstreamError{StatusCode: 429, RetryAfter: 5 * time.Second})
	if g.allow(3, "sk-1") {
		t.Fatal("429 应进入冷却")
	}
	now = now.Add(6 * time.Second)
	if !g.allow(3, "sk-1") {
		t.Error("超过 Retry-After 后应恢复")
	}
}

// TestSplitByKeyHealth 冷却中的密钥沉底但不剔除，健康密钥保持相对顺序。
func TestSplitByKeyHealth(t *testing.T) {
	g := newKeyGuard()
	g.report(9, "k2", &UpstreamError{StatusCode: 401})
	ups := []Upstream{
		{APIKey: "k1"},
		{APIKey: "k2"},
		{APIKey: "k3"},
	}
	got := splitByKeyHealth(g, 9, ups)
	if len(got) != 3 {
		t.Fatalf("不能丢候选，得到 %d 个", len(got))
	}
	if got[0].APIKey != "k1" || got[1].APIKey != "k3" || got[2].APIKey != "k2" {
		t.Errorf("期望健康密钥在前、冷却密钥沉底，得到 %v %v %v",
			got[0].APIKey, got[1].APIKey, got[2].APIKey)
	}
}
