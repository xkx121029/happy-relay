package store

import (
	"testing"
	"time"
)

// wbactivity_test.go — 活动流水的写入、排序、按账号隔离、裁剪。

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存库失败：%v", err)
	}
	return st
}

// TestWBActivityAddAndList：新写入的排在最前。
func TestWBActivityAddAndList(t *testing.T) {
	st := openTestStore(t)
	base := time.Now()

	for i := 0; i < 3; i++ {
		if err := st.AddWBActivity(WBActivity{
			ProviderID: 1,
			Kind:       WBActHeartbeat,
			OK:         true,
			Model:      "deepseek-v4-flash",
			Prompt:     "下雨是什么",
			Reply:      "水循环",
			LatencyMS:  int64(100 + i),
			At:         base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("写入失败：%v", err)
		}
	}

	list, err := st.ListWBActivity(1, "", 10)
	if err != nil {
		t.Fatalf("查询失败：%v", err)
	}
	if len(list) != 3 {
		t.Fatalf("应返回 3 条，实际 %d", len(list))
	}
	// 倒序：最新的在前
	if list[0].LatencyMS != 102 {
		t.Errorf("应按时间倒序，首条 latency=%d", list[0].LatencyMS)
	}
	if list[0].Prompt != "下雨是什么" || list[0].Reply != "水循环" {
		t.Errorf("提问/回复丢了：%+v", list[0])
	}
	if !list[0].OK {
		t.Error("ok 字段应为 true")
	}
}

// TestWBActivityIsolation：不同账号的流水不能串。
func TestWBActivityIsolation(t *testing.T) {
	st := openTestStore(t)
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActCheckin, OK: true})
	_ = st.AddWBActivity(WBActivity{ProviderID: 2, Kind: WBActCheckin, OK: true})

	a, _ := st.ListWBActivity(1, "", 10)
	b, _ := st.ListWBActivity(2, "", 10)
	all, _ := st.ListWBActivity(0, "", 10)
	if len(a) != 1 || len(b) != 1 || len(all) != 2 {
		t.Fatalf("隔离失败：a=%d b=%d all=%d", len(a), len(b), len(all))
	}
}

// TestWBActivityKindFilter：按类型筛选（活动页的标签）。
func TestWBActivityKindFilter(t *testing.T) {
	st := openTestStore(t)
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActHeartbeat, OK: true})
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActRename, OK: true})
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActHeartbeat, OK: false})

	h, _ := st.ListWBActivity(1, WBActHeartbeat, 10)
	if len(h) != 2 {
		t.Fatalf("按 heartbeat 筛选应得 2 条，实际 %d", len(h))
	}
}

// TestWBActivityTruncatesLongText：超长正文要截断，避免一条流水撑爆表。
func TestWBActivityTruncatesLongText(t *testing.T) {
	st := openTestStore(t)
	long := make([]byte, 2000)
	for i := range long {
		long[i] = 'a'
	}
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActHeartbeat, Prompt: string(long), Reply: string(long)})
	list, _ := st.ListWBActivity(1, "", 1)
	if len(list[0].Prompt) > 500 || len(list[0].Reply) > 500 {
		t.Fatalf("应截断到 500 字符，实际 prompt=%d reply=%d", len(list[0].Prompt), len(list[0].Reply))
	}
}

// TestWBActivityCountSince：今日活动计数（列表页的「今日 N」）。
func TestWBActivityCountSince(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActCheckin, At: now.Add(-48 * time.Hour).Format(time.RFC3339)})
	_ = st.AddWBActivity(WBActivity{ProviderID: 1, Kind: WBActHeartbeat, At: now.Format(time.RFC3339)})

	since := now.Add(-24 * time.Hour).Format(time.RFC3339)
	n, err := st.CountWBActivitySince(1, since)
	if err != nil {
		t.Fatalf("统计失败：%v", err)
	}
	if n != 1 {
		t.Fatalf("24 小时内应只有 1 条，实际 %d", n)
	}
}

// TestTrimWBActivity：每个账号只留最近 N 条，且不影响其它账号。
func TestTrimWBActivity(t *testing.T) {
	st := openTestStore(t)
	base := time.Now()
	for i := 0; i < 10; i++ {
		_ = st.AddWBActivity(WBActivity{
			ProviderID: 1, Kind: WBActHeartbeat, OK: true,
			At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		})
	}
	for i := 0; i < 3; i++ {
		_ = st.AddWBActivity(WBActivity{
			ProviderID: 2, Kind: WBActCheckin, OK: true,
			At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		})
	}

	if err := st.TrimWBActivity(4); err != nil {
		t.Fatalf("裁剪失败：%v", err)
	}
	a, _ := st.ListWBActivity(1, "", 100)
	b, _ := st.ListWBActivity(2, "", 100)
	if len(a) != 4 {
		t.Errorf("账号 1 应剩 4 条，实际 %d", len(a))
	}
	if len(b) != 3 {
		t.Errorf("账号 2 本来就少于上限，不该被裁，实际 %d", len(b))
	}
	// 留下的必须是最新的 4 条
	if a[0].At == "" || a[0].At < a[len(a)-1].At {
		t.Errorf("裁剪后应保留最新的，首尾时间 %q / %q", a[0].At, a[len(a)-1].At)
	}
}

// TestDeleteWBActivity：删号时清干净，不留孤儿行。
func TestDeleteWBActivity(t *testing.T) {
	st := openTestStore(t)
	_ = st.AddWBActivity(WBActivity{ProviderID: 7, Kind: WBActCheckin, OK: true})
	if err := st.DeleteWBActivity(7); err != nil {
		t.Fatalf("删除失败：%v", err)
	}
	list, _ := st.ListWBActivity(7, "", 10)
	if len(list) != 0 {
		t.Fatalf("应清空，实际剩 %d 条", len(list))
	}
}

// TestDeleteProviderCleansActivity：删除渠道时活动流水要跟着走。
func TestDeleteProviderCleansActivity(t *testing.T) {
	st := openTestStore(t)
	p, err := st.SaveProvider(Provider{Name: "wb-x", Kind: KindWorkBuddy, Enabled: true})
	if err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	_ = st.AddWBActivity(WBActivity{ProviderID: p.ID, Kind: WBActHeartbeat, OK: true})
	if err := st.DeleteProvider(p.ID); err != nil {
		t.Fatalf("删渠道失败：%v", err)
	}
	list, _ := st.ListWBActivity(p.ID, "", 10)
	if len(list) != 0 {
		t.Fatalf("删渠道后应无流水，实际 %d 条", len(list))
	}
}
