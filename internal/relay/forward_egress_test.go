package relay

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestForwardRewrite(t *testing.T) {
	cases := []struct {
		base, target, want string
	}{
		{"https://relay.example.com", "https://copilot.tencent.com/v1/chat/completions",
			"https://relay.example.com/p/https://copilot.tencent.com/v1/chat/completions"},
		{"https://relay.example.com", "http://a.b/c?x=1",
			"https://relay.example.com/p/http://a.b/c?x=1"},
		{"http://127.0.0.1:9999", "https://h/p",
			"http://127.0.0.1:9999/p/https://h/p"},
	}
	for _, c := range cases {
		if got := forwardRewrite(c.base, c.target); got != c.want {
			t.Errorf("forwardRewrite(%q,%q) = %q, want %q", c.base, c.target, got, c.want)
		}
	}
}

func TestForwardBase(t *testing.T) {
	cases := []struct {
		spec, want string
	}{
		{"fwd://relay.example.com", "https://relay.example.com"},
		{"fwd+http://relay.example.com:8080", "http://relay.example.com:8080"},
		{"fwd+https://relay.example.com", "https://relay.example.com"},
	}
	for _, c := range cases {
		if got := ForwardBase(c.spec); got != c.want {
			t.Errorf("ForwardBase(%q) = %q, want %q", c.spec, got, c.want)
		}
	}
}

func TestForwardTransportRoutesThroughRelay(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.URL.RawQuery != "" {
			gotPath += "?" + r.URL.RawQuery
		}
		// 确保中继会原样透传鉴权头到真实上游。
		if r.Header.Get("Authorization") == "" {
			t.Errorf("中继未透传 Authorization 头")
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	// 用 fwd+http 走测试服务器的明文端口。
	spec := "fwd+http://" + u.Host
	cli := &http.Client{Transport: TransportForProxy(spec), Timeout: 5 * time.Second}

	req, _ := http.NewRequest(http.MethodGet, "https://copilot.tencent.com/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer SECRET_TOKEN")
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	want := "/p/https://copilot.tencent.com/v1/chat/completions"
	if gotPath != want {
		t.Errorf("中继收到的路径 = %q，期望 %q", gotPath, want)
	}
}

func TestValidateProxySpecAcceptsFwd(t *testing.T) {
	if err := ValidateProxySpec("fwd://relay.example.com"); err != nil {
		t.Errorf("fwd:// 应通过校验，但报：%v", err)
	}
	if err := ValidateProxySpec("fwd+http://relay.example.com:8080"); err != nil {
		t.Errorf("fwd+http:// 应通过校验，但报：%v", err)
	}
}
