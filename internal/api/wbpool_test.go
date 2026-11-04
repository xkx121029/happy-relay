package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbpool_test.go — 代理池的自动分配、故障切换、空池兜底。
//
// 全部用内存库，不打外网：这些用例验的是「策略」——挑哪个、何时换、
// 池子空了怎么办；代理本身通不通由 relay 的探测负责。

// wbPoolAccount 建一个已授权的 workbuddy 渠道。
func wbPoolAccount(t *testing.T, s *Server, name string, meta map[string]string) store.Provider {
	t.Helper()
	if meta == nil {
		meta = map[string]string{}
	}
	meta["access_token"] = "tok-" + name
	p, err := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true, Meta: meta,
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	return p
}

// TestWBAssignPicksLeastLoaded：自动分配挑占用最少的健康代理。
func TestWBAssignPicksLeastLoaded(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	b, _, _ := s.st.AddProxy("socks5://b:1080", "")
	_ = s.st.BumpProxyAssigned(a, 3) // a 已经扛了 3 个号

	p := wbPoolAccount(t, s, "wb-new", nil)
	spec, poolID, ok := s.wbAssignProxy(p)
	if !ok {
		t.Fatal("池子里有可用代理时应分配成功")
	}
	if spec != "socks5://b:1080" {
		t.Fatalf("应挑占用少的 b，实际 %s", spec)
	}
	if poolID != b {
		t.Fatalf("应返回 b 的 ID %d，实际 %d", b, poolID)
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != spec || fresh.Meta["proxy_pool_id"] == "" {
		t.Fatalf("Meta 里应记下代理与池条目，实际 %+v", fresh.Meta)
	}
	if e, _ := s.st.GetProxy(b); e.Assigned != 1 {
		t.Fatalf("b 的占用计数应变成 1，实际 %d", e.Assigned)
	}
}

// TestWBAssignKeepsExisting：已有可用代理的账号不被强行换出口
//（频繁更换出口本身就是异常特征）。
func TestWBAssignKeepsExisting(t *testing.T) {
	s := newTestServer(t)
	_, _, _ = s.st.AddProxy("socks5://a:1080", "")
	_, _, _ = s.st.AddProxy("socks5://b:1080", "")
	p := wbPoolAccount(t, s, "wb-old", map[string]string{"proxy": "socks5://a:1080"})

	spec, _, ok := s.wbAssignProxy(p)
	if ok || spec != "" {
		t.Fatalf("已有可用代理时不该重新分配，实际 spec=%q ok=%v", spec, ok)
	}
}

// TestWBAssignEmptyPoolDirect：池子空着就老实直连，不硬造代理。
func TestWBAssignEmptyPoolDirect(t *testing.T) {
	s := newTestServer(t)
	p := wbPoolAccount(t, s, "wb-solo", nil)
	if _, _, ok := s.wbAssignProxy(p); ok {
		t.Fatal("空池时应返回 false（保持直连）")
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "" {
		t.Fatalf("空池时不该写出代理地址，实际 %q", fresh.Meta["proxy"])
	}
}

// TestWBAssignRespectsMaxAccountsPerProxy：单代理达到上限后，新账号改投别的出口；
// 所有候选都满时返回 false（保持直连/旧代理），而不是硬塞回去。
func TestWBAssignRespectsMaxAccountsPerProxy(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	b, _, _ := s.st.AddProxy("socks5://b:1080", "")
	_ = s.st.BumpProxyAssigned(a, 1) // a 已达上限（cap=1）
	s.wbProxyMaxAccounts = 1

	// 第一个新号只能去 b（a 满了）
	p1 := wbPoolAccount(t, s, "wb-c1", nil)
	spec1, id1, ok1 := s.wbAssignProxy(p1)
	if !ok1 || spec1 != "socks5://b:1080" {
		t.Fatalf("a 已满时应分给 b，实际 spec=%q ok=%v", spec1, ok1)
	}
	if id1 != b {
		t.Fatalf("应返回 b 的 ID %d，实际 %d", b, id1)
	}

	// 第二个新号：a、b 都满了 → 无处可去，返回 false（保持直连）
	p2 := wbPoolAccount(t, s, "wb-c2", nil)
	if _, _, ok2 := s.wbAssignProxy(p2); ok2 {
		t.Fatal("两个代理都达上限时不应再分配，应返回 false（保持直连）")
	}
	f2, _ := s.st.GetProvider(p2.ID)
	if f2.Meta["proxy"] != "" {
		t.Fatalf("分配失败时不该写出代理，实际 %q", f2.Meta["proxy"])
	}
}

// TestWBAssignMaxZeroMeansUnlimited：cap=0（默认）时回到旧行为，挑占用最少的代理。
func TestWBAssignMaxZeroMeansUnlimited(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	s.st.AddProxy("socks5://b:1080", "")
	_ = s.st.BumpProxyAssigned(a, 5) // a 占用很高
	s.wbProxyMaxAccounts = 0          // 不设上限

	p := wbPoolAccount(t, s, "wb-free", nil)
	spec, _, ok := s.wbAssignProxy(p)
	if !ok || spec != "socks5://b:1080" {
		t.Fatalf("cap=0 应挑占用最少的 b，实际 spec=%q ok=%v", spec, ok)
	}
}

// TestWBNoteProxyFailureQuarantinesAndMoves：代理打不通 → 隔离 + 换出口 + 留流水。
func TestWBNoteProxyFailureQuarantinesAndMoves(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "线路A")
	b, _, _ := s.st.AddProxy("socks5://b:1080", "线路B")
	_ = s.st.BumpProxyAssigned(a, 1)

	p := wbPoolAccount(t, s, "wb-move", map[string]string{
		"proxy":         "socks5://a:1080",
		"proxy_pool_id": fmt.Sprintf("%d", a),
	})

	// 真实世界里的代理错误长这样（Go http.Transport 的 CONNECT 失败）
	s.wbNoteProxyFailure(p, fmt.Errorf(`Post "https://x/v2/chat": proxyconnect tcp: i/o timeout`))

	ea, _ := s.st.GetProxy(a)
	if ea.OK || ea.QuarantineTo == "" {
		t.Fatalf("失败的代理应被隔离，实际 %+v", ea)
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "socks5://b:1080" {
		t.Fatalf("账号应迁到 b，实际 %q", fresh.Meta["proxy"])
	}
	if fresh.Meta["proxy_pool_id"] != fmt.Sprintf("%d", b) {
		t.Fatalf("池条目指针应指向 b，实际 %q", fresh.Meta["proxy_pool_id"])
	}
	acts, _ := s.st.ListWBActivity(p.ID, store.WBActProxy, 10)
	if len(acts) == 0 {
		t.Fatal("换出口必须留流水")
	}
	if !strings.Contains(acts[0].Reply, "a:1080") || !strings.Contains(acts[0].Reply, "b:1080") {
		t.Fatalf("流水应写清原出口与新出口，实际 %q", acts[0].Reply)
	}
	if strings.Contains(acts[0].Reply, "tok-") {
		t.Error("流水里不该出现令牌")
	}
}

// TestWBNoteProxyFailureIgnoresNormalErrors：账号被限（403）不是代理的问题，
// 不能因此隔离代理、乱换出口。
func TestWBNoteProxyFailureIgnoresNormalErrors(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	p := wbPoolAccount(t, s, "wb-403", map[string]string{
		"proxy": "socks5://a:1080", "proxy_pool_id": fmt.Sprintf("%d", a),
	})
	s.wbNoteProxyFailure(p, &relay.UpstreamError{
		StatusCode: http.StatusForbidden,
		Body:       `{"code":11140,"msg":"request illegal"}`,
		Message:    "账号存在异常行为，已被限制使用",
	})
	ea, _ := s.st.GetProxy(a)
	if !ea.OK {
		t.Fatal("403 与代理无关，不该隔离代理")
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "socks5://a:1080" {
		t.Fatalf("403 时不该换出口，实际 %q", fresh.Meta["proxy"])
	}
}

// TestWBProxyReconcileMigratesDeadProxy：巡检把「用的代理已经死了」的账号迁走，
// 但不动用户手工填的代理（自动与替人做主的界线）。
func TestWBProxyReconcileMigratesDeadProxy(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	_, _, _ = s.st.AddProxy("socks5://b:1080", "")
	_ = s.st.MarkProxyResult(a, false, time.Now()) // a 挂了
	_ = s.st.BumpProxyAssigned(a, 1)

	auto := wbPoolAccount(t, s, "wb-auto", map[string]string{
		"proxy": "socks5://a:1080", "proxy_pool_id": fmt.Sprintf("%d", a),
	})
	manual := wbPoolAccount(t, s, "wb-manual", map[string]string{
		"proxy": "socks5://a:1080", // 手工填的：没有 pool id
	})

	s.wbProxyReconcile()

	fa, _ := s.st.GetProvider(auto.ID)
	if fa.Meta["proxy"] != "socks5://b:1080" {
		t.Fatalf("系统分配的账号应被迁到 b，实际 %q", fa.Meta["proxy"])
	}
	fm, _ := s.st.GetProvider(manual.ID)
	if fm.Meta["proxy"] != "socks5://a:1080" {
		t.Fatalf("手工填的代理不该被系统改掉，实际 %q", fm.Meta["proxy"])
	}
}

// TestWBProxyReconcileNoCandidateKeepsOld：没有备胎时不换，总比裸奔好。
func TestWBProxyReconcileNoCandidateKeepsOld(t *testing.T) {
	s := newTestServer(t)
	a, _, _ := s.st.AddProxy("socks5://a:1080", "")
	_ = s.st.MarkProxyResult(a, false, time.Now())
	_ = s.st.BumpProxyAssigned(a, 1)
	p := wbPoolAccount(t, s, "wb-only", map[string]string{
		"proxy": "socks5://a:1080", "proxy_pool_id": fmt.Sprintf("%d", a),
	})
	s.wbProxyReconcile()
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "socks5://a:1080" {
		t.Fatalf("没有备胎时应保留原代理，实际 %q", fresh.Meta["proxy"])
	}
}

// TestWBProxyPoolHandler：HTTP 层的批量添加 / 去重 / 拒绝非法地址。
func TestWBProxyPoolHandler(t *testing.T) {
	s := newTestServer(t)

	post := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.handleWBProxyPool(w, req)
		var out map[string]any
		if w.Body.Len() > 0 {
			_ = json.Unmarshal(w.Body.Bytes(), &out)
		}
		return w.Code, out
	}

	// 粘贴一整段：注释、空行、Windows 换行都要能吃掉
	code, out := post(`{"specs":"# 我的线路\r\nsocks5://1.1.1.1:1080\r\n\r\nhttp://2.2.2.2:8080\r\nsocks5://1.1.1.1:1080\r\n"}`)
	if code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d：%v", code, out)
	}
	if out["added"] != float64(2) || out["duplicated"] != float64(1) {
		t.Fatalf("应新增 2、重复 1，实际 added=%v duplicated=%v", out["added"], out["duplicated"])
	}

	// 非法协议必须被拒，并且不能落库
	code2, _ := post(`{"spec":"ftp://1.2.3.4:21"}`)
	if code2 != http.StatusBadRequest {
		t.Fatalf("非法协议应被拒，实际 %d", code2)
	}
	list, _ := s.st.ListProxies()
	if len(list) != 2 {
		t.Fatalf("池子里应只有 2 条合法代理，实际 %d", len(list))
	}

	// GET 应带上可用数量
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := httptest.NewRecorder()
	s.handleWBProxyPool(w, req)
	var got map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got["available"] != float64(2) {
		t.Fatalf("两个新加的代理默认可用于分配，实际 available=%v", got["available"])
	}
}

// TestWBShouldPickProxy：只有「没有代理」且未强制直连的号才从池子里挑。
// 老号已有代理时一律不碰——那个代理可能是手工指定的；proxy_mode=direct 也表示不要自动分配。
func TestWBShouldPickProxy(t *testing.T) {
	cases := []struct {
		meta map[string]string
		want bool
	}{
		{nil, true},                                           // 没有代理：挑
		{map[string]string{"proxy": "socks5://x:1080"}, false}, // 已有代理：不碰
		{map[string]string{"proxy": "   "}, true},               // 空白串视同没有
		{map[string]string{"proxy_mode": "direct"}, false},     // 强制直连：不挑
		{map[string]string{"proxy": "", "proxy_mode": "direct"}, false}, // 强制直连即便空也不挑
	}
	for _, c := range cases {
		p := store.Provider{Meta: c.meta}
		if got := wbShouldPickProxy(p); got != c.want {
			t.Errorf("wbShouldPickProxy(%v) = %v，期望 %v", c.meta, got, c.want)
		}
	}
}

// TestWBAssignRespectsForcedDirect：proxy_mode=direct 的渠道，即便池子健康也绝不自动分配代理，
// 显式分配与巡检 reconcile 都不会给它塞代理（用户要的就是「这条号死活不走代理」）。
func TestWBAssignRespectsForcedDirect(t *testing.T) {
	s := newTestServer(t)
	_, _, _ = s.st.AddProxy("socks5://a:1080", "") // 健康可用的池内代理
	p := wbPoolAccount(t, s, "wb-direct", map[string]string{"proxy_mode": "direct"})

	// 1) 显式分配应被拒绝，且不写入任何代理/Meta。
	spec, poolID, ok := s.wbAssignProxy(p)
	if ok || spec != "" || poolID != 0 {
		t.Fatalf("强制直连渠道不应被分配到代理，实际 spec=%q poolID=%d ok=%v", spec, poolID, ok)
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "" || fresh.Meta["proxy_pool_id"] != "" {
		t.Fatalf("强制直连渠道不应写入代理/Meta，实际 %+v", fresh.Meta)
	}

	// 2) 巡检 reconcile 后依然不应出现代理。
	s.wbProxyReconcile()
	fresh, _ = s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "" || fresh.Meta["proxy_pool_id"] != "" {
		t.Fatalf("reconcile 后强制直连渠道仍不应有代理，实际 %+v", fresh.Meta)
	}
}
