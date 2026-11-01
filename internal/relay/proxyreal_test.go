package relay

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// proxyreal_test.go — 证明「代理」不是摆设：请求真的从代理出去了。
//
// 做法是在进程内起一个最小 SOCKS5 服务端，只做它该做的事（握手 + 替客户端拨目标），
// 然后让被测请求带着它的地址发出去。只要这里记录到了 CONNECT 的目标主机，
// 就说明流量确实经过了代理，而不是被 Transport 静默忽略。

// fakeSocks5 是一个只够测试用的 SOCKS5 服务端：支持无认证，记录每个 CONNECT 目标。
type fakeSocks5 struct {
	ln net.Listener

	mu       sync.Mutex
	targets  []string
	closedCh chan struct{}
}

// startFakeSocks5 在随机端口上启动 SOCKS5 服务端，返回地址与记录器。
func startFakeSocks5(t *testing.T) (*fakeSocks5, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起 SOCKS5 监听失败：%v", err)
	}
	f := &fakeSocks5{ln: ln, closedCh: make(chan struct{})}
	go f.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		close(f.closedCh)
	})
	return f, ln.Addr().String()
}

func (f *fakeSocks5) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeSocks5) record(target string) {
	f.mu.Lock()
	f.targets = append(f.targets, target)
	f.mu.Unlock()
}

// seen 返回记录到的目标列表。
func (f *fakeSocks5) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.targets))
	copy(out, f.targets)
	return out
}

func (f *fakeSocks5) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))

	// 1) 版本协商：客户端发 VER NMETHODS METHODS
	head := make([]byte, 2)
	if _, err := io.ReadFull(c, head); err != nil {
		return
	}
	if head[0] != 0x05 {
		return
	}
	n := int(head[1])
	methods := make([]byte, n)
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	// 回「无需认证」
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	// 2) 请求：VER CMD RSV ATYP DST.ADDR DST.PORT
	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil {
		return
	}
	if req[1] != 0x01 { // 只支持 CONNECT
		c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var host string
	switch req[3] {
	case 0x01: // IPv4
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 0x03: // 域名
		lb := make([]byte, 1)
		if _, err := io.ReadFull(c, lb); err != nil {
			return
		}
		d := make([]byte, lb[0])
		if _, err := io.ReadFull(c, d); err != nil {
			return
		}
		host = string(d)
	case 0x04: // IPv6
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(c, pb); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(pb)
	target := net.JoinHostPort(host, strings.TrimSpace(itoa(int(port))))

	// 替客户端去连真实目标，然后双向搬运数据。
	up, err := net.DialTimeout("tcp", target, 10*time.Second)
	if err != nil {
		c.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	f.record(target) // 记的就是「客户端经由本代理要访问的目标」
	if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ---------- 真实验证：请求确实经过代理 ----------

// srvTarget 从 httptest 地址里取出 host:port，用于和 SOCKS5 记录比对。
func srvTarget(srvURL string) string {
	return strings.TrimPrefix(strings.TrimPrefix(srvURL, "http://"), "https://")
}

func TestDoJSONGoesThroughProxy(t *testing.T) {
	f, addr := startFakeSocks5(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	up := Upstream{BaseURL: srv.URL, Proxy: "socks5://" + addr}
	resp, err := doJSON(context.Background(), up, http.MethodGet, srv.URL+"/ping", nil, nil)
	if err != nil {
		t.Fatalf("经代理的请求应成功，实际：%v", err)
	}
	defer resp.Body.Close()

	seen := f.seen()
	if len(seen) != 1 {
		t.Fatalf("代理应记录 1 个 CONNECT 目标，实际 %d：%v", len(seen), seen)
	}
	if seen[0] != srvTarget(srv.URL) {
		t.Fatalf("代理记录的目标应是 %s，实际 %s", srvTarget(srv.URL), seen[0])
	}
}

// TestDoJSONDirectWhenNoProxy：不配代理时不该白绕一趟本地 SOCKS5，
// 也不能因为加了 Proxy 字段就改变原有直连行为。
func TestDoJSONDirectWhenNoProxy(t *testing.T) {
	f, addr := startFakeSocks5(t)
	_ = addr
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	up := Upstream{BaseURL: srv.URL} // 不配代理
	resp, err := doJSON(context.Background(), up, http.MethodGet, srv.URL+"/ping", nil, nil)
	if err != nil {
		t.Fatalf("直连请求应成功，实际：%v", err)
	}
	resp.Body.Close()
	if n := len(f.seen()); n != 0 {
		t.Fatalf("未配代理时不该有流量经过代理，实际记录了 %d 条", n)
	}
}

// TestClientUsesProxyTransport：Upstream.Proxy 生效时，client() 必须返回
// 走该代理的客户端——否则「刷新令牌 / 拉目录」会悄悄退回本机 IP。
func TestClientUsesProxyTransport(t *testing.T) {
	f, addr := startFakeSocks5(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hi")
	}))
	defer srv.Close()

	up := Upstream{BaseURL: srv.URL, Proxy: "socks5://" + addr}
	resp, err := up.client().Get(srv.URL + "/x")
	if err != nil {
		t.Fatalf("经代理的 GET 应成功，实际：%v", err)
	}
	resp.Body.Close()
	if n := len(f.seen()); n != 1 {
		t.Fatalf("client() 应走代理（记录 1 条），实际 %d 条：%v", n, f.seen())
	}
}

// TestProxyClientCached：同一代理复用同一个 Client，避免每个请求新建连接池。
func TestProxyClientCached(t *testing.T) {
	_, addr := startFakeSocks5(t)
	a := ClientForProxy("socks5://" + addr)
	b := ClientForProxy("socks5://" + addr)
	if a != b {
		t.Fatal("同一代理应复用同一个 http.Client")
	}
}
