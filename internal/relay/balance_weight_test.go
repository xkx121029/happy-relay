package relay

import (
	"testing"

	"happy-relay/internal/store"
)

// mkT 构造一个最小 Target（只参与再平衡排序，不碰数据库）。
func mkT(id int64, name string, weight float64) Target {
	return Target{Provider: store.Provider{ID: id, Name: name}, UpstreamName: name, Weight: weight}
}

// TestRebalanceWeight 手动权重必须按「有效延迟 = 延迟 ÷ 权重」参与智能优选排序：
//   - 延迟最快的渠道权重压到 0.2 后应让位给延迟居中的默认权重渠道；
//   - 高权重（3）能把延迟较慢的渠道提到延迟较快但低权重（0.5）的渠道前面；
//   - 权重只影响同优先级内的延迟比较，无样本兜底档与劣质档语义不变。
func TestRebalanceWeight(t *testing.T) {
	ts := []Target{
		mkT(1, "fast-low", 0.2),  // 延迟 1000，权重 0.2 → 有效 5000
		mkT(2, "mid-default", 0), // 延迟 3000，无权重 → 有效 3000
		mkT(3, "slow-high", 3),   // 延迟 8000，权重 3 → 有效 ~2667
		mkT(4, "mid-damp", 0.5),  // 延迟 3000，权重 0.5 → 有效 6000
	}
	stats := map[int64]BalanceStat{
		1: {ProviderID: 1, Total: 100, OK: 100, Uptime: 100, AvgLatency: 1000},
		2: {ProviderID: 2, Total: 100, OK: 100, Uptime: 100, AvgLatency: 3000},
		3: {ProviderID: 3, Total: 100, OK: 100, Uptime: 100, AvgLatency: 8000},
		4: {ProviderID: 4, Total: 100, OK: 100, Uptime: 100, AvgLatency: 3000},
	}
	got := rebalanceTargets(ts, BalancePreferHealthy, stats, 90)
	want := []string{"slow-high", "mid-default", "fast-low", "mid-damp"}
	if len(got) != len(want) {
		t.Fatalf("长度不一致：%d", len(got))
	}
	for i, g := range got {
		if g.UpstreamName != want[i] {
			t.Fatalf("第 %d 位应为 %s，实际 %s", i+1, want[i], g.UpstreamName)
		}
	}

	// prefer_fast 同样吃权重。
	got = rebalanceTargets(ts, BalancePreferFast, stats, 90)
	if got[0].UpstreamName != "slow-high" || got[len(got)-1].UpstreamName != "mid-damp" {
		t.Fatalf("prefer_fast 权重折算不对：%v", tgtNames(got))
	}

	// 权重不该把无样本渠道顶到有数据的渠道前面。
	noSample := []Target{mkT(10, "new-hot", 10), mkT(2, "mid-default", 0)}
	ns := map[int64]BalanceStat{2: stats[2]}
	got = rebalanceTargets(noSample, BalancePreferHealthy, ns, 90)
	if got[0].UpstreamName != "mid-default" {
		t.Fatalf("无样本渠道不该被权重顶到最前：%v", tgtNames(got))
	}

	// off 模式完全尊重配置顺序，权重不介入。
	got = rebalanceTargets(ts, BalanceOff, stats, 90)
	if got[0].UpstreamName != "fast-low" {
		t.Fatalf("off 模式应保持原序：%v", tgtNames(got))
	}
}

func tgtNames(ts []Target) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.UpstreamName)
	}
	return out
}
