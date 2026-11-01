package relay

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/store"
)

func newRelayTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存 store 失败：%v", err)
	}
	return st
}

func restrictedErr() error {
	return upErr(http.StatusForbidden, bodyRestricted)
}

// 运行中遇到 11140：立刻写库标记受限，且路由马上跳过该渠道。
func TestMarkRestrictedIfNeededWritesAndSkipsRouting(t *testing.T) {
	st := newRelayTestStore(t)
	p, err := st.SaveProvider(store.Provider{
		Name: "wb-live", Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://copilot.tencent.com"}, Enabled: true,
		Meta: map[string]string{"access_token": "tok", "realm": "cn"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	e := NewEngine(st, 3, 60, 30)

	e.markRestrictedIfNeeded(p, restrictedErr())

	got, _ := st.GetProvider(p.ID)
	if !WBIsRestricted(got) {
		t.Fatalf("11140 应把渠道标记为受限，Meta=%v", got.Meta)
	}
	if got.Meta[MetaRestrictedReason] != "账号存在异常行为，已被限制使用" {
		t.Fatalf("受限原因应落中文文案，实际 %q", got.Meta[MetaRestrictedReason])
	}

	// 绑了这个渠道的模型应该被路由跳过，并给出可读原因。
	m, err := st.SaveModel(store.Model{
		Name: "wbtest-model", UpstreamName: "hy3", ProviderIDs: []int64{p.ID},
	})
	if err != nil {
		t.Fatalf("建模型失败：%v", err)
	}
	if _, err := e.providersFor(m); err == nil {
		t.Fatalf("受限渠道不该再参与路由")
	} else if !strings.Contains(err.Error(), "限制") {
		t.Fatalf("错误信息应说明是账号被限制，实际：%v", err)
	}
}

// 节流：同一渠道 10 分钟内不重复写库（避免热路径反复落盘）。
func TestMarkRestrictedThrottled(t *testing.T) {
	st := newRelayTestStore(t)
	p, err := st.SaveProvider(store.Provider{
		Name: "wb-throttle", Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://x"}, Enabled: true,
		Meta: map[string]string{"access_token": "tok"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	e := NewEngine(st, 3, 60, 30)
	e.markRestrictedIfNeeded(p, restrictedErr())

	// 手动清掉标记，模拟「10 分钟内又失败一次」；节流应拦住第二次写库。
	got, _ := st.GetProvider(p.ID)
	delete(got.Meta, MetaRestrictedAt)
	delete(got.Meta, MetaRestrictedReason)
	if _, err := st.SaveProvider(got); err != nil {
		t.Fatalf("清标记失败：%v", err)
	}
	e.markRestrictedIfNeeded(p, restrictedErr())
	again, _ := st.GetProvider(p.ID)
	if WBIsRestricted(again) {
		t.Fatalf("10 分钟内不该重复写库（节流失效）")
	}
}

// 非 workbuddy 渠道的 403 语义不同，不能被这套判据误伤。
func TestMarkRestrictedIgnoresNonWB(t *testing.T) {
	st := newRelayTestStore(t)
	p, err := st.SaveProvider(store.Provider{
		Name: "openai-x", Kind: store.KindOpenAI,
		BaseURLs: []string{"https://api.example.com"}, Enabled: true,
		Meta: map[string]string{"note": "手上有个 key"},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	e := NewEngine(st, 3, 60, 30)
	e.markRestrictedIfNeeded(p, restrictedErr())
	got, _ := st.GetProvider(p.ID)
	if WBIsRestricted(got) {
		t.Fatalf("普通渠道不该被 workbuddy 的封号判据标记")
	}
}

// 观察期内的渠道不参与路由，且错误信息要说明原因（而不是含糊的「没有可用上游」）。
func TestProvidersForSkipsTrial(t *testing.T) {
	st := newRelayTestStore(t)
	p, err := st.SaveProvider(store.Provider{
		Name: "wb-trial", Kind: store.KindWorkBuddy,
		BaseURLs: []string{"https://x"}, Enabled: true,
		Meta: map[string]string{
			"access_token":  "tok",
			MetaTrialUntil: time.Now().Add(24 * time.Hour).Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	m, err := st.SaveModel(store.Model{
		Name: "trial-model", UpstreamName: "hy3", ProviderIDs: []int64{p.ID},
	})
	if err != nil {
		t.Fatalf("建模型失败：%v", err)
	}
	e := NewEngine(st, 3, 60, 30)
	if _, err := e.providersFor(m); err == nil {
		t.Fatalf("观察期渠道不该参与路由")
	} else if !strings.Contains(err.Error(), "观察期") {
		t.Fatalf("错误信息应说明观察期未满，实际：%v", err)
	}

	// 观察期满后应能正常取出。
	got, _ := st.GetProvider(p.ID)
	got.Meta[MetaTrialUntil] = time.Now().Add(-time.Minute).Format(time.RFC3339)
	if _, err := st.SaveProvider(got); err != nil {
		t.Fatalf("改观察期失败：%v", err)
	}
	list, err := e.providersFor(m)
	if err != nil || len(list) != 1 {
		t.Fatalf("观察期满应可路由，err=%v len=%d", err, len(list))
	}
}
