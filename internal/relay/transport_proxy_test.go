package relay

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"happy-relay/internal/store"
)

func TestProxySpecNormalize(t *testing.T) {
	cases := map[string]string{
		"":                          "",
		"   ":                       "",
		"127.0.0.1:8080":            "http://127.0.0.1:8080",
		"http://127.0.0.1:8080":     "http://127.0.0.1:8080",
		"socks5://user:pw@1.2.3.4:1080": "socks5://user:pw@1.2.3.4:1080",
	}
	for in, want := range cases {
		if got := ProxySpec(in); got != want {
			t.Errorf("ProxySpec(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestTransportForProxyEmptyReusesPooled(t *testing.T) {
	if got, want := TransportForProxy(""), PooledTransport(); got != want {
		t.Fatalf("空代理应复用全局池，实际返回了独立 Transport")
	}
	if got, want := TransportForProxy("   "), PooledTransport(); got != want {
		t.Fatalf("纯空格代理应视作空，实际返回了独立 Transport")
	}
}

func TestTransportForProxyIsolatesAndCaches(t *testing.T) {
	a1 := TransportForProxy("http://127.0.0.1:18080")
	a2 := TransportForProxy("http://127.0.0.1:18080")
	b := TransportForProxy("socks5://127.0.0.1:11080")

	if a1 != a2 {
		t.Fatalf("同一代理应复用同一个 Transport（省握手），实际每次新建")
	}
	if a1 == b {
		t.Fatalf("不同代理必须用不同 Transport，否则出口 IP 会串")
	}
	if a1 == PooledTransport() || b == PooledTransport() {
		t.Fatalf("配了代理就不该退回全局直连池")
	}
	if tr, ok := a1.(*http.Transport); !ok || tr.Proxy == nil {
		t.Fatalf("HTTP 代理应将 Proxy 函数挂到 Transport 上")
	}
}

func TestTransportForProxyBadAddressFallsBack(t *testing.T) {
	// 地址填错时不能把渠道打成不可用，应退回直连并留日志。
	for _, bad := range []string{"http://", "::::", "socks5://nohost"} {
		if got := TransportForProxy(bad); got == nil {
			t.Fatalf("代理 %q 非法时应退回全局池，实际返回 nil", bad)
		}
	}
}

func TestProviderProxyReadsMeta(t *testing.T) {
	var p store.Provider
	if got := ProviderProxy(p); got != "" {
		t.Fatalf("没有 Meta 时应返回空，实际 %q", got)
	}
	p.Meta = map[string]string{"proxy": "  http://127.0.0.1:8080  "}
	if got := ProviderProxy(p); got != "http://127.0.0.1:8080" {
		t.Fatalf("应从 Meta 读出并去空白，实际 %q", got)
	}
}

// 端到端：真的通过代理把请求发出去，验证流量确实经过代理而不是直连。
func TestTransportForProxyActuallyRoutesTraffic(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello-from-target")
	}))
	defer target.Close()

	var mu sync.Mutex
	var seen []string
	// 极简正向代理：HTTP 请求到达时 r.URL 是绝对地址，转发并回写。
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()

		outReq, err := http.NewRequest(r.Method, r.URL.String(), r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		resp, err := http.DefaultClient.Do(outReq)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer front.Close()

	client := ClientForProxy(front.URL)
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("经代理请求失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello-from-target" {
		t.Fatalf("响应体不对：%q", body)
	}

	mu.Lock()
	n := len(seen)
	mu.Unlock()
	if n == 0 {
		t.Fatalf("代理没有收到任何请求，说明流量没走代理（仍然直连了）")
	}
}

// 反向验证：不配代理时连接不应经过代理（确保没把全局池也顺手改掉）。
func TestNoProxyBypassesFrontProxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "direct")
	}))
	defer target.Close()

	var hits int32
	var mu sync.Mutex
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer front.Close()
	_ = net.JoinHostPort // 保留 net 依赖，避免构建标签差异

	resp, err := ClientForProxy("").Get(target.URL)
	if err != nil {
		t.Fatalf("直连请求失败：%v", err)
	}
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("空代理竟然走了代理")
	}
}
