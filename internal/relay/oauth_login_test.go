package relay

import (
	"net/url"
	"strings"
	"testing"
)

// 华为 IAM（officeace 果办 / codearts 码道）的授权端点认字面量
// "SHA-256"，标准 RFC 的 "S256" 会报 IAM.0007。
// 解包实证：RunnableC0100.java:337（officeace）、C0763.java:1990（codearts）。
func TestOfficeaceAuthorizeURLUsesSHA256Literal(t *testing.T) {
	raw := officeaceAuthorizeURL("test-challenge", "test-state")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("授权 URL 解析失败：%v", raw)
	}
	// 外层是 login.html?service=<authorize>
	svc := u.Query().Get("service")
	if svc == "" {
		t.Fatalf("授权 URL 缺少 service 参数：%s", raw)
	}
	au, err := url.Parse(svc)
	if err != nil {
		t.Fatalf("service 参数解析失败：%s", svc)
	}
	got := au.Query().Get("code_challenge_method")
	if got != "SHA-256" {
		t.Errorf("code_challenge_method = %q，华为 IAM 只认字面量 %q", got, "SHA-256")
	}
	if c := au.Query().Get("code_challenge"); c != "test-challenge" {
		t.Errorf("code_challenge = %q，应为传入的 challenge", c)
	}
	if !strings.HasPrefix(au.Query().Get("redirect_uri"), officeaceHost) {
		t.Errorf("redirect_uri = %q，应指向 %s 回调", au.Query().Get("redirect_uri"), officeaceHost)
	}
}
