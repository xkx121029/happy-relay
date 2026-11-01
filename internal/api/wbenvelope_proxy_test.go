package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wbenvelope_proxy_test.go — 锁死「带 Bearer 的信封调用必须走账号代理」。
//
// 曾经这里固定用 probeClient（全局直连）：聊天走代理、拉目录走本机 IP，
// 同一个账号两个出口，比完全不走代理更可疑。回归判据很简单——
// 指定一个连不上的代理，请求就必须失败；不指定，就必须成功。

// TestWBEnvelopeCallHonorsProxy：代理不可达时信封调用必须失败（证明它真的用了代理）。
func TestWBEnvelopeCallHonorsProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()

	// 1) 不配代理：正常拿到 data
	if _, _, err := wbEnvelopeCall(context.Background(), http.MethodGet, srv.URL,
		map[string]string{"Authorization": "Bearer tok"}, nil, ""); err != nil {
		t.Fatalf("不配代理时应成功，实际：%v", err)
	}

	// 2) 指定一个黑洞代理：必须失败，不能静默退回直连
	_, _, err := wbEnvelopeCall(context.Background(), http.MethodGet, srv.URL,
		map[string]string{"Authorization": "Bearer tok"}, nil, "socks5://127.0.0.1:1")
	if err == nil {
		t.Fatal("代理不可达时信封调用应失败（否则说明它没用代理，悄悄走了直连）")
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") && !strings.Contains(strings.ToLower(err.Error()), "proxy") &&
		!strings.Contains(err.Error(), "connect") {
		t.Logf("错误信息：%v", err)
	}
}
