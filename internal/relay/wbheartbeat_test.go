package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/store"
)

// 心跳出站必须满足的四个硬约束：网页端 UA、首条 system、stream:true、
// 带 Bearer。任何一条破了都会被上游拒（11128/11101）或露馅成非网页端。
func TestWBHeartbeatRequestShape(t *testing.T) {
	var gotUA string
	var gotBody map[string]any
	var gotAuth string
	var seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"我在"}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"，你说"}}]}`+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	acc := wbAccount{Realm: "cn", UID: "u-1", AccessToken: "tok-x", Domain: "www.codebuddy.cn"}
	res, err := wbHeartbeatAt(context.Background(), srv.URL, acc, "deepseek-v4-flash", "你好")
	if err != nil {
		t.Fatalf("心跳失败：%v", err)
	}
	if seenPath != wbChatPath {
		t.Fatalf("路径应为 %s，实际 %s", wbChatPath, seenPath)
	}
	if !strings.Contains(gotUA, "Mozilla/5.0") {
		t.Fatalf("应以网页端 UA 发出，实际 %q", gotUA)
	}
	if strings.Contains(gotUA, "WorkBuddy/") {
		t.Fatalf("心跳不该带 CLI 三段式 UA，实际 %q", gotUA)
	}
	if gotAuth != "Bearer tok-x" {
		t.Fatalf("应带 Bearer，实际 %q", gotAuth)
	}
	if gotBody["stream"] != true {
		t.Fatalf("上游强制流式，stream 必须为 true，实际 %v", gotBody["stream"])
	}
	if gotBody["model"] != "deepseek-v4-flash" {
		t.Fatalf("模型名没传对：%v", gotBody["model"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("应是 system+user 两条，实际 %d", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("首条必须是 system（否则 11128），实际 %v", first["role"])
	}
	if res.Reply != "我在，你说" {
		t.Fatalf("应聚合出正文，实际 %q", res.Reply)
	}
}

// 上游回 11140 时要把结构化错误透出去，交给上层判定「账号受限」。
func TestWBHeartbeatSurfacesRestricted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, bodyRestricted)
	}))
	defer srv.Close()

	acc := wbAccount{Realm: "cn", UID: "u-2", AccessToken: "tok"}
	_, err := wbHeartbeatAt(context.Background(), srv.URL, acc, "hy3", "在吗")
	if err == nil {
		t.Fatalf("403 应该报错")
	}
	if !WBAccountRestricted(err) {
		t.Fatalf("应被识别为账号受限，实际 err=%v", err)
	}
	if WBErrReadable(err) != "账号存在异常行为，已被限制使用" {
		t.Fatalf("应取到中文文案，实际 %q", WBErrReadable(err))
	}
}

// 只有 [DONE]、没有正文的响应要当失败，否则面板会显示「心跳成功」但其实是空壳。
func TestWBHeartbeatRejectsEmptyReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	acc := wbAccount{Realm: "cn", UID: "u-3", AccessToken: "tok"}
	if _, err := wbHeartbeatAt(context.Background(), srv.URL, acc, "hy3", "在吗"); err == nil {
		t.Fatalf("没有正文应报错")
	}
}

func TestWBHeartbeatRequiresTokenAndPrompt(t *testing.T) {
	if _, err := wbHeartbeatAt(context.Background(), "http://x", wbAccount{Realm: "cn"}, "m", "hi"); err == nil {
		t.Fatalf("没令牌应报错")
	}
	if _, err := wbHeartbeatAt(context.Background(), "http://x", wbAccount{Realm: "cn", AccessToken: "t"}, "m", "  "); err == nil {
		t.Fatalf("空内容应报错")
	}
}

func TestWBHeartbeatDue(t *testing.T) {
	mk := func(meta map[string]string) store.Provider {
		return store.Provider{Name: "x", Kind: store.KindWorkBuddy, Meta: meta}
	}
	if WBHeartbeatDue(mk(nil)) {
		t.Fatalf("没有 Meta 不该到期")
	}
	if WBHeartbeatDue(mk(map[string]string{})) {
		t.Fatalf("没排期不该到期（等自动排期）")
	}
	if WBHeartbeatDue(mk(map[string]string{
		MetaHeartbeatNext: time.Now().Add(time.Hour).Format(time.RFC3339),
	})) {
		t.Fatalf("未到时间不该到期")
	}
	if !WBHeartbeatDue(mk(map[string]string{
		MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
	})) {
		t.Fatalf("已过时间应到期")
	}
	if WBHeartbeatDue(mk(map[string]string{
		MetaHeartbeatNext: time.Now().Add(-time.Minute).Format(time.RFC3339),
		MetaHeartbeatOff:  "1",
	})) {
		t.Fatalf("显式关闭后不该到期")
	}
	if !WBHeartbeatDue(mk(map[string]string{MetaHeartbeatNext: "不是时间"})) {
		t.Fatalf("排期写坏应视为到期以便自动重排")
	}
}
