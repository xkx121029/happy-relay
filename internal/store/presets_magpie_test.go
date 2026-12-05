package store

import "testing"

// TestMagpiePresetsLoaded 校验从 magpie 搬运的厂商预设是否完整并入 ProviderPresets：
// 总数、ID 唯一、必要字段齐全、分组计数。改动预设数据后跑一次即可发现漏填。
func TestMagpiePresetsLoaded(t *testing.T) {
	all := ProviderPresets()
	if len(all) < 80 {
		t.Fatalf("预设总数 %d，预期 >= 80（12 办公客户端 + 71 magpie）", len(all))
	}
	seen := map[string]bool{}
	var vendor, relay, local, remote, office, subscription int
	for _, p := range all {
		if p.ID == "" {
			t.Fatalf("存在空 ID 的预设：%q", p.Name)
		}
		if seen[p.ID] {
			t.Fatalf("重复的预设 ID：%s", p.ID)
		}
		seen[p.ID] = true
		if p.Name == "" {
			t.Fatalf("预设 %s 缺少 Name", p.ID)
		}
		if p.Kind == "" {
			t.Fatalf("预设 %s 缺少 Kind", p.ID)
		}
		if p.BaseURL == "" && !p.Unsupported {
			t.Fatalf("预设 %s 没有 BaseURL 却没标记 Unsupported", p.ID)
		}
		switch p.VendorKind {
		case "vendor":
			vendor++
		case "relay":
			relay++
		case "local":
			local++
		case "remote":
			remote++
		case "subscription":
			subscription++
		case "":
			office++
		default:
			t.Fatalf("预设 %s 的 VendorKind 非法：%s", p.ID, p.VendorKind)
		}
	}
	t.Logf("合计=%d office=%d vendor=%d relay=%d local=%d remote=%d subscription=%d",
		len(all), office, vendor, relay, local, remote, subscription)
	if vendor < 35 || relay < 20 || local < 4 || subscription < 12 {
		t.Fatalf("分组计数异常：vendor=%d relay=%d local=%d subscription=%d", vendor, relay, local, subscription)
	}
}
