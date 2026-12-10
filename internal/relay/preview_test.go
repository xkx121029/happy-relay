package relay

// 路由预览（RoutePreview）的测试：干跑选路管线，不依赖上游网络。

import (
	"strings"
	"testing"

	"happy-relay/internal/store"
)

func previewStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存 store 失败：%v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestRoutePreviewOrderAndExclusion 绑定 3 个渠道（其中 1 个停用）：
// 预演应按 failover 保持绑定序、停用渠道进排除清单且不出现在目标里。
func TestRoutePreviewOrderAndExclusion(t *testing.T) {
	st := previewStore(t)
	p1, err := st.SaveProvider(store.Provider{Name: "A", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := st.SaveProvider(store.Provider{Name: "B", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	p3, err := st.SaveProvider(store.Provider{Name: "C-停用", Kind: store.KindOpenAI, Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.SaveModel(store.Model{
		Name:       "m1",
		Capability: store.CapChat,
		ProviderID: p1.ID,
		ProviderIDs: []int64{p1.ID, p2.ID, p3.ID},
		Inputs: []store.ModelInput{
			{ProviderID: p1.ID, UpstreamName: "a"},
			{ProviderID: p2.ID, UpstreamName: "b"},
			{ProviderID: p3.ID, UpstreamName: "c"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st, 3, 60, 30)
	pv := eng.RoutePreview(m)

	if pv.Strategy != "failover" || pv.BalanceMode != "off" {
		t.Fatalf("策略/再平衡回显不对：%q / %q", pv.Strategy, pv.BalanceMode)
	}
	if len(pv.Targets) != 2 {
		t.Fatalf("目标数应为 2（停用渠道与幽灵渠道被排除），实际 %d", len(pv.Targets))
	}
	if pv.Targets[0].ProviderID != p1.ID || pv.Targets[0].FinalRank != 1 || !pv.Targets[0].Tried {
		t.Fatalf("failover 应保持绑定序，首位 %+v", pv.Targets[0])
	}
	if pv.Targets[1].ProviderID != p2.ID || pv.Targets[1].FinalRank != 2 {
		t.Fatalf("第二目标不对：%+v", pv.Targets[1])
	}
	if pv.Targets[0].ConfigRank != 1 || pv.Targets[1].ConfigRank != 2 {
		t.Fatalf("配置序回显不对：%d / %d", pv.Targets[0].ConfigRank, pv.Targets[1].ConfigRank)
	}
	// 排除清单：停用的渠道 C。
	if len(pv.Excluded) != 1 {
		t.Fatalf("排除清单应为 1 条，实际 %d：%+v", len(pv.Excluded), pv.Excluded)
	}
}

// TestRoutePreviewMarksBreakerBlocked 渠道熔断中的目标应被剔除并标注原因，
// 而不是从预演结果里消失。
func TestRoutePreviewMarksBreakerBlocked(t *testing.T) {
	st := previewStore(t)
	p1, err := st.SaveProvider(store.Provider{Name: "A", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := st.SaveProvider(store.Provider{Name: "B", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.SaveModel(store.Model{
		Name:        "m2",
		Capability:  store.CapChat,
		ProviderID:  p1.ID,
		ProviderIDs: []int64{p1.ID, p2.ID},
		Inputs: []store.ModelInput{
			{ProviderID: p1.ID, UpstreamName: "a"},
			{ProviderID: p2.ID, UpstreamName: "b"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st, 1, 600, 30) // 1 次失败即熔断，冷却 600s
	eng.breaker.report(p1.ID, &UpstreamError{StatusCode: 500, Message: "boom"})

	pv := eng.RoutePreview(m)
	if len(pv.Targets) != 2 {
		t.Fatalf("被熔断的目标也要出现在预演里，实际 %d", len(pv.Targets))
	}
	first := pv.Targets[0]
	if first.ProviderID != p2.ID || first.FinalRank != 1 {
		t.Fatalf("熔断渠道应被跳过，首位应是 B：%+v", first)
	}
	second := pv.Targets[1]
	if second.ProviderID != p1.ID || second.Tried {
		t.Fatalf("熔断目标不应接流量：%+v", second)
	}
	if second.Blocked == "" || !strings.Contains(second.Blocked, "渠道熔断") {
		t.Fatalf("熔断目标缺原因标注：%q", second.Blocked)
	}
}

// TestRoutePreviewDemotedFlag 连续失败 ≥3 的上游应标 Demoted（排尾不剔除）。
func TestRoutePreviewDemotedFlag(t *testing.T) {
	st := previewStore(t)
	p1, err := st.SaveProvider(store.Provider{Name: "A", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := st.SaveProvider(store.Provider{Name: "B", Kind: store.KindOpenAI, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.SaveModel(store.Model{
		Name:        "m3",
		Capability:  store.CapChat,
		ProviderID:  p1.ID,
		ProviderIDs: []int64{p1.ID, p2.ID},
		Inputs: []store.ModelInput{
			{ProviderID: p1.ID, UpstreamName: "a"},
			{ProviderID: p2.ID, UpstreamName: "b"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st, 0, 0, 30) // 关熔断，只看画像降权
	for i := 0; i < 3; i++ {
		eng.stats.report(p1.ID, "a", false, 100, "boom")
	}

	pv := eng.RoutePreview(m)
	var a, b *RoutePreviewTarget
	for i := range pv.Targets {
		switch pv.Targets[i].ProviderID {
		case p1.ID:
			a = &pv.Targets[i]
		case p2.ID:
			b = &pv.Targets[i]
		}
	}
	if a == nil || b == nil {
		t.Fatalf("目标缺失：%+v", pv.Targets)
	}
	if !a.Demoted {
		t.Fatalf("连续失败 ≥3 的上游应标 Demoted：%+v", a)
	}
	if a.FinalRank <= b.FinalRank {
		t.Fatalf("降权目标应排在健康目标之后：%d vs %d", a.FinalRank, b.FinalRank)
	}
	if !a.Tried {
		t.Fatal("画像降权只排尾不剔除，Tried 应为 true")
	}
	if a.ConsecFails != 3 {
		t.Fatalf("画像回显不对：consec=%d", a.ConsecFails)
	}
}
