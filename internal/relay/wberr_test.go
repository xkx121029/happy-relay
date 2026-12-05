package relay

import (
	"errors"
	"net/http"
	"testing"
)

// 这些样本直接来自线上真实响应，改判据前先让它们跑通。
const (
	bodyRestricted = `{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been restricted due to unusual activity","zh":"账号存在异常行为，已被限制使用"}}`
	bodyIllegal    = `{"code":11128,"msg":"request illegal"}`
	bodyNotFound   = `{"msg":"model [deepseek-r1-0528] service info not found"}`
	bodyUnapproved = `{"code":4028,"msg":"Illegal API invocation from an unapproved channel"}`
)

func upErr(status int, body string) error {
	return &UpstreamError{StatusCode: status, Body: body, Message: "上游返回 " + body}
}

func TestWBUpstreamCode(t *testing.T) {
	if got := WBUpstreamCode(upErr(http.StatusForbidden, bodyRestricted)); got != WBErrAccountRestricted {
		t.Fatalf("11140 应解析为账号受限，实际 %d", got)
	}
	if got := WBUpstreamCode(upErr(http.StatusBadRequest, bodyIllegal)); got != WBErrRequestIllegal {
		t.Fatalf("11128 应解析为请求非法，实际 %d", got)
	}
	// 没有 code 字段的错误不能瞎猜成 0 之外的码。
	if got := WBUpstreamCode(upErr(http.StatusBadRequest, bodyNotFound)); got != 0 {
		t.Fatalf("无 code 字段应返回 0，实际 %d", got)
	}
	// code 是字符串形态时也要认。
	if got := WBUpstreamCode(upErr(http.StatusForbidden, `{"code":"11140"}`)); got != WBErrAccountRestricted {
		t.Fatalf("字符串 code 应同样解析，实际 %d", got)
	}
	if got := WBUpstreamCode(errors.New("dial tcp: connection refused")); got != 0 {
		t.Fatalf("网络错误应返回 0，实际 %d", got)
	}
	if got := WBUpstreamCode(nil); got != 0 {
		t.Fatalf("nil 应返回 0，实际 %d", got)
	}
}

func TestWBAccountRestricted(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"11140 封号", upErr(http.StatusForbidden, bodyRestricted), true},
		{"只有中文文案没 code", upErr(http.StatusForbidden, `{"displayMsg":{"zh":"账号存在异常行为，已被限制使用"}}`), true},
		{"英文文案", upErr(http.StatusForbidden, `{"displayMsg":{"en":"Your account has been restricted due to unusual activity"}}`), true},
		{"11128 不是封号", upErr(http.StatusBadRequest, bodyIllegal), false},
		{"模型不存在不是封号", upErr(http.StatusBadRequest, bodyNotFound), false},
		{"网络错误不是封号", errors.New("timeout"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := WBAccountRestricted(c.err); got != c.want {
			t.Errorf("%s：期望 %v，实际 %v", c.name, c.want, got)
		}
	}
}

func TestWBChannelConfigError(t *testing.T) {
	if !WBChannelConfigError(upErr(http.StatusBadRequest, bodyIllegal)) {
		t.Fatalf("11128 应判为渠道配置问题（可修、不该惩罚账号）")
	}
	if !WBChannelConfigError(upErr(http.StatusBadRequest, `{"code":11101}`)) {
		t.Fatalf("11101 应判为渠道配置问题")
	}
	if WBChannelConfigError(upErr(http.StatusForbidden, bodyRestricted)) {
		t.Fatalf("11140 是账号问题，不能当渠道配置问题")
	}
	if WBChannelConfigError(errors.New("eof")) {
		t.Fatalf("网络错误不是渠道配置问题")
	}
}

// TestWBChannelUnapproved：4028 渠道风控的判定。线上真实形态是嵌套信封
// （{"error":{"data":{"code":4028,...}}}），顶层解析拿不到 code，必须靠文案兜底。
func TestWBChannelUnapproved(t *testing.T) {
	if !WBChannelUnapproved(upErr(http.StatusBadRequest, bodyUnapproved)) {
		t.Fatal("4028 应判为渠道风控")
	}
	// 嵌套信封：顶层解析不出 code，靠 err.Error() 里的文案兜底。
	nested := &UpstreamError{
		StatusCode: http.StatusBadRequest,
		Body:       `{"error":{"data":{"code":4028,"msg":"Illegal API invocation from an unapproved channel"},"requestId":"x"}}`,
		Message:    "上游返回 400：Illegal API invocation from an unapproved channel",
	}
	if !WBChannelUnapproved(nested) {
		t.Fatal("嵌套信封也应按文案兜底命中")
	}
	// 只有纯文案、没有 body 的形态（客户端转述）也要认。
	if !WBChannelUnapproved(errors.New("上游返回 400：Illegal API invocation from an unapproved channel (4028)")) {
		t.Fatal("纯文案也应命中")
	}
	for _, e := range []error{
		upErr(http.StatusForbidden, bodyRestricted),
		upErr(http.StatusBadRequest, bodyIllegal),
		upErr(http.StatusBadRequest, bodyNotFound),
		errors.New("dial tcp: connection refused"),
		nil,
	} {
		if WBChannelUnapproved(e) {
			t.Errorf("%v 不该被判为 4028 渠道风控", e)
		}
	}
}

func TestWBErrReadablePrefersChinese(t *testing.T) {
	if got := WBErrReadable(upErr(http.StatusForbidden, bodyRestricted)); got != "账号存在异常行为，已被限制使用" {
		t.Fatalf("应优先取中文文案，实际 %q", got)
	}
	if got := WBErrReadable(upErr(http.StatusBadRequest, bodyIllegal)); got != "request illegal" {
		t.Fatalf("没有 displayMsg 时应退回 msg，实际 %q", got)
	}
	if got := WBErrReadable(errors.New("boom")); got != "" {
		t.Fatalf("非上游错误应返回空串，实际 %q", got)
	}
}

// TestWBCheckinUnavailable：国际版「签到活动未开启」要被认出来，
// 否则每 30 分钟重试一次、永远失败，纯噪音。
func TestWBCheckinUnavailable(t *testing.T) {
	body := `{"code":10001,"msg":"签到活动未开启或已过期","requestId":"x"}`
	if !WBCheckinUnavailable(upErr(http.StatusBadRequest, body)) {
		t.Fatal("10001 应判为「该上游没有签到活动」")
	}
	// 只有文案、没有 code 时也要按关键字认出来。
	if !WBCheckinUnavailable(errors.New("签到活动未开启或已过期")) {
		t.Fatal("按文案也应能识别")
	}
	// 反过来：真正的故障（令牌失效/网络/被限制）绝不能被当成「没有签到活动」，
	// 那样会把一个还能救的账号永久跳过签到。
	for _, e := range []error{
		upErr(http.StatusForbidden, bodyRestricted),
		upErr(http.StatusBadRequest, bodyIllegal),
		errors.New("dial tcp: connection refused"),
		errors.New("上游返回 401 unauthorized"),
		nil,
	} {
		if WBCheckinUnavailable(e) {
			t.Errorf("%v 不该被判为「没有签到活动」", e)
		}
	}
}