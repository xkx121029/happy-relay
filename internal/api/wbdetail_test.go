package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbdetail_test.go — 账号详情页的数据聚合与代理设置。

// wbDetailFixture 造一个字段齐全的账号，用于断言详情响应。
func wbDetailFixture(t *testing.T) (*Server, store.Provider) {
	t.Helper()
	s := newTestServer(t)
	p := newHBProvider(t, s, "wb-detail", map[string]string{
		"nickname":               "林予安",
		"nickname_prev":          "974****3",
		"nickname_auto":          "1",
		relay.MetaRenamedAt:      time.Now().Add(-3 * time.Hour).Format(time.RFC3339),
		"uid":                    "uid-abc-123",
		"domain":                 "www.codebuddy.cn",
		"enterprise_id":          "",
		"expires_at":             "1795002431",
		"refresh_token":          "ref-tok",
		"proxy":                  "socks5://user:secret@1.2.3.4:1080",
		relay.MetaAddMethod:      "credential",
		relay.MetaTrialUntil:     time.Now().Add(48 * time.Hour).Format(time.RFC3339),
		relay.MetaTrialDays:      "3",
		relay.MetaHeartbeatNext:  time.Now().Add(2 * time.Hour).Format(time.RFC3339),
		relay.MetaHeartbeatLast:  time.Now().Add(-22 * time.Hour).Format(time.RFC3339),
		relay.MetaHeartbeatReply: "下雨是水循环",
		relay.MetaHeartbeatOK:    "5",
		relay.MetaHeartbeatFail:  "1",
	})
	_ = s.st.AddWBActivity(store.WBActivity{
		ProviderID: p.ID, Kind: store.WBActHeartbeat, OK: true,
		Model: "deepseek-v4-flash", Prompt: "下雨是什么", Reply: "水循环",
		LatencyMS: 1200, At: time.Now().Format(time.RFC3339),
	})
	return s, p
}

func callWBDetail(t *testing.T, s *Server, id int64) (int, wbAccountDetail) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/workbuddy/accounts/x", nil)
	req.SetPathValue("id", strconv.FormatInt(id, 10))
	w := httptest.NewRecorder()
	s.handleWBAccountDetail(w, req)
	var out wbAccountDetail
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w.Code, out
}

// TestWBDetailAggregates：一个响应里要把上游、代理、保活、改名、模型、流水都给全。
func TestWBDetailAggregates(t *testing.T) {
	s, p := wbDetailFixture(t)
	code, d := callWBDetail(t, s, p.ID)
	if code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d", code)
	}

	// 上游
	if !strings.Contains(d.Upstream.ChatURL, "/v2/chat/completions") {
		t.Errorf("对话入口不对：%q", d.Upstream.ChatURL)
	}
	if d.Upstream.Origin != "https://www.codebuddy.cn" {
		t.Errorf("来源域不对：%q", d.Upstream.Origin)
	}
	if d.Upstream.UID != "uid-abc-123" {
		t.Errorf("uid 不对：%q", d.Upstream.UID)
	}
	if d.Upstream.AddMethod != "凭据文件" {
		t.Errorf("添加方法应显示中文「凭据文件」，实际 %q", d.Upstream.AddMethod)
	}
	if !d.Upstream.HasRefresh {
		t.Error("应识别出有刷新令牌")
	}
	if d.Upstream.TokenExpireAt != 1795002431 {
		t.Errorf("令牌到期时间不对：%d", d.Upstream.TokenExpireAt)
	}

	// 代理：开着、口令打码、host 明示
	if !d.Proxy.On {
		t.Error("代理应为开启状态")
	}
	if strings.Contains(d.Proxy.Masked, "secret") {
		t.Errorf("代理口令不能下发：%q", d.Proxy.Masked)
	}
	if d.Proxy.Host != "1.2.3.4:1080" {
		t.Errorf("代理地址不对：%q", d.Proxy.Host)
	}
	if d.Proxy.Scheme != "socks5" {
		t.Errorf("代理协议不对：%q", d.Proxy.Scheme)
	}

	// 保活
	if !d.Heartbeat.On || d.Heartbeat.OK != 5 || d.Heartbeat.Fail != 1 {
		t.Errorf("保活统计不对：%+v", d.Heartbeat)
	}
	if d.Heartbeat.LastReply != "下雨是水循环" {
		t.Errorf("最近回复不对：%q", d.Heartbeat.LastReply)
	}

	// 改名
	if d.Rename.Current != "林予安" || d.Rename.Prev != "974****3" || !d.Rename.Auto {
		t.Errorf("改名状态不对：%+v", d.Rename)
	}

	// 阶段与观察期
	if d.Account.Stage != "trial" {
		t.Errorf("应处于观察期，实际 %q", d.Account.Stage)
	}
	if d.Account.TrialDaysLeft <= 0 {
		t.Errorf("剩余天数应大于 0，实际 %d", d.Account.TrialDaysLeft)
	}

	// 模型库（fixture 里导入过两个）
	if len(d.Models) != 2 {
		t.Errorf("应返回 2 个模型，实际 %d", len(d.Models))
	}

	// 活动流水
	if len(d.Activity) != 1 {
		t.Fatalf("应返回 1 条流水，实际 %d", len(d.Activity))
	}
	if d.Activity[0].Prompt != "下雨是什么" || d.Activity[0].Reply != "水循环" {
		t.Errorf("流水里的提问/回复不对：%+v", d.Activity[0])
	}
}

// TestWBDetailRejectsNonWB：非 workbuddy 渠道明确拒绝，而不是返回半空的档案。
func TestWBDetailRejectsNonWB(t *testing.T) {
	s := newTestServer(t)
	p, _ := s.st.SaveProvider(store.Provider{Name: "oai", Kind: "openai", Enabled: true})
	code, _ := callWBDetail(t, s, p.ID)
	if code != http.StatusBadRequest {
		t.Fatalf("应返回 400，实际 %d", code)
	}
}

// TestWBDetailNotFound：不存在的 ID 返回 404。
func TestWBDetailNotFound(t *testing.T) {
	s := newTestServer(t)
	code, _ := callWBDetail(t, s, 999999)
	if code != http.StatusNotFound {
		t.Fatalf("应返回 404，实际 %d", code)
	}
}

// TestWBDetailNoProxy：没配代理时 on=false、host 为空（面板据此显示「直连」）。
func TestWBDetailNoProxy(t *testing.T) {
	s := newTestServer(t)
	p := newHBProvider(t, s, "wb-noproxy", nil)
	_, d := callWBDetail(t, s, p.ID)
	if d.Proxy.On || d.Proxy.Host != "" {
		t.Fatalf("未配代理时不该有地址：%+v", d.Proxy)
	}
	if d.Proxy.Scheme != "direct" {
		t.Errorf("未配代理时协议应为 direct，实际 %q", d.Proxy.Scheme)
	}
}

// ---------- 代理设置 ----------

func callWBProxy(t *testing.T, s *Server, id int64, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
	req.SetPathValue("id", strconv.FormatInt(id, 10))
	w := httptest.NewRecorder()
	s.handleWBProxy(w, req)
	var out map[string]any
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w.Code, out
}

// TestWBProxySetAndClear：写入 → 落库 → 清除，全程不碰令牌。
func TestWBProxySetAndClear(t *testing.T) {
	s, p := wbDetailFixture(t)

	code, _ := callWBProxy(t, s, p.ID, `{"proxy":"http://10.0.0.9:8080"}`)
	if code != http.StatusOK {
		t.Fatalf("保存代理应返回 200，实际 %d", code)
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "http://10.0.0.9:8080" {
		t.Errorf("代理未落库：%q", fresh.Meta["proxy"])
	}
	// 关键回归：其它 Meta 必须原样保留（历史事故：保存把令牌写成 ****）
	if fresh.Meta["access_token"] != "tok" {
		t.Errorf("令牌被改动了：%q", fresh.Meta["access_token"])
	}
	if fresh.Meta["refresh_token"] != "ref-tok" {
		t.Errorf("刷新令牌被改动了：%q", fresh.Meta["refresh_token"])
	}

	code, _ = callWBProxy(t, s, p.ID, `{"clear":true}`)
	if code != http.StatusOK {
		t.Fatalf("清除代理应返回 200，实际 %d", code)
	}
	fresh2, _ := s.st.GetProvider(p.ID)
	if fresh2.Meta["proxy"] != "" {
		t.Errorf("代理应被清空，实际 %q", fresh2.Meta["proxy"])
	}
	if fresh2.Meta["access_token"] != "tok" {
		t.Error("清除代理时令牌丢了")
	}
}

// TestWBProxyRejectsBadSpec：格式不对要拦住，并且不落库。
func TestWBProxyRejectsBadSpec(t *testing.T) {
	s, p := wbDetailFixture(t)
	bad := []string{
		`{"proxy":"ftp://1.2.3.4:21"}`,
		`{"proxy":"http://"}`,
		`{"proxy":"http://1.2.3.4"}`,
		`{"proxy":"http://1.2.3.4:99999"}`,
	}
	for _, body := range bad {
		code, _ := callWBProxy(t, s, p.ID, body)
		if code != http.StatusBadRequest {
			t.Errorf("%s 应被拒绝，实际 %d", body, code)
		}
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "socks5://user:secret@1.2.3.4:1080" {
		t.Errorf("非法输入不该改动已有代理，实际 %q", fresh.Meta["proxy"])
	}
}

// TestWBProxyEmptyBodyNoOp：既没给 proxy 也没说 clear，必须拒绝——
// 否则一次误调用就会把线上出口配置悄悄抹掉。
func TestWBProxyEmptyBodyNoOp(t *testing.T) {
	s, p := wbDetailFixture(t) // 夹具里已配 socks5://user:secret@1.2.3.4:1080
	for _, body := range []string{``, `{}`, `{"proxy":"  "}`} {
		code, _ := callWBProxy(t, s, p.ID, body)
		if code != http.StatusBadRequest {
			t.Errorf("空请求 %q 应返回 400，实际 %d", body, code)
		}
	}
	fresh, _ := s.st.GetProvider(p.ID)
	if fresh.Meta["proxy"] != "socks5://user:secret@1.2.3.4:1080" {
		t.Errorf("空请求不该动已有代理，实际 %q", fresh.Meta["proxy"])
	}
}

// TestWBProxyLogsActivity：换出口要留痕，日后才能回答「什么时候换的」。
func TestWBProxyLogsActivity(t *testing.T) {
	s, p := wbDetailFixture(t)
	_, _ = callWBProxy(t, s, p.ID, `{"proxy":"http://10.0.0.9:8080"}`)

	list, err := s.st.ListWBActivity(p.ID, store.WBActProxy, 10)
	if err != nil {
		t.Fatalf("查流水失败：%v", err)
	}
	if len(list) != 1 {
		t.Fatalf("应记 1 条代理流水，实际 %d", len(list))
	}
	if strings.Contains(list[0].Reply, "secret") {
		t.Errorf("流水里不能出现明文口令：%q", list[0].Reply)
	}
	if !strings.Contains(list[0].Reply, "10.0.0.9:8080") {
		t.Errorf("流水应记录新地址，实际 %q", list[0].Reply)
	}
}

// TestWBActivityEndpoint：活动接口支持类型筛选与条数限制。
func TestWBActivityEndpoint(t *testing.T) {
	s, p := wbDetailFixture(t)
	_ = s.st.AddWBActivity(store.WBActivity{ProviderID: p.ID, Kind: store.WBActCheckin, OK: true})

	get := func(q string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodGet, "/x"+q, nil)
		req.SetPathValue("id", strconv.FormatInt(p.ID, 10))
		w := httptest.NewRecorder()
		s.handleWBActivity(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, out := get("")
	if code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d", code)
	}
	if n, _ := out["count"].(float64); int(n) != 2 {
		t.Errorf("应返回 2 条，实际 %v", out["count"])
	}

	_, out = get("?kind=checkin")
	if n, _ := out["count"].(float64); int(n) != 1 {
		t.Errorf("按 checkin 筛选应得 1 条，实际 %v", out["count"])
	}

	_, out = get("?limit=1")
	if n, _ := out["count"].(float64); int(n) != 1 {
		t.Errorf("limit=1 应只回 1 条，实际 %v", out["count"])
	}
}

// TestWBHeartbeatLogsPromptAndReply：心跳必须把「问了什么、答了什么」写进流水。
// 这是活动页唯一的信息来源——Meta 里只存得下同一条回复。
func TestWBHeartbeatLogsPromptAndReply(t *testing.T) {
	s, p := wbDetailFixture(t)
	s.wbHeartbeat = func(ctx context.Context, pp store.Provider) (relay.WBHeartbeatResult, error) {
		return relay.WBHeartbeatResult{
			Model: "hy3", Prompt: "今天天气怎么样", Reply: "晴转多云", LatencyMS: 800,
		}, nil
	}
	if _, err := s.wbSendHeartbeat(context.Background(), p); err != nil {
		t.Fatalf("心跳失败：%v", err)
	}
	list, _ := s.st.ListWBActivity(p.ID, store.WBActHeartbeat, 10)
	if len(list) == 0 {
		t.Fatal("未写入心跳流水")
	}
	latest := list[0]
	if latest.Prompt != "今天天气怎么样" || latest.Reply != "晴转多云" {
		t.Fatalf("问答没记全：%+v", latest)
	}
}
