package store

import (
	"strconv"
	"testing"
	"time"
)

// wbpool_test.go — 代理池的去重、健康态、隔离退避、按负载排序。

// TestProxyPoolAddDedup：同一地址重复添加只留一条，并告知「已存在」。
func TestProxyPoolAddDedup(t *testing.T) {
	st := openTestStore(t)
	id1, created, err := st.AddProxy("socks5://1.2.3.4:1080", "A")
	if err != nil || !created {
		t.Fatalf("首次添加应成功：created=%v err=%v", created, err)
	}
	id2, created2, err := st.AddProxy("socks5://1.2.3.4:1080", "A")
	if err != nil {
		t.Fatalf("重复添加不该报错：%v", err)
	}
	if created2 || id2 != id1 {
		t.Fatalf("重复添加应返回同一 ID 且 created=false，实际 id=%d created=%v", id2, created2)
	}
	list, _ := st.ListProxies()
	if len(list) != 1 {
		t.Fatalf("池子里应只有 1 条，实际 %d", len(list))
	}
}

// TestProxyPoolAvailableSortedByLoad：健康且未隔离的才可分配，且占用少的排前面。
func TestProxyPoolAvailableSortedByLoad(t *testing.T) {
	st := openTestStore(t)
	a, _, _ := st.AddProxy("socks5://a:1080", "")
	b, _, _ := st.AddProxy("socks5://b:1080", "")
	c, _, _ := st.AddProxy("socks5://c:1080", "")

	// a 被占用 2 个账号，b 占用 1 个，c 空闲 → 顺序应为 c, b, a
	_ = st.BumpProxyAssigned(a, 2)
	_ = st.BumpProxyAssigned(b, 1)

	got, err := st.AvailableProxies()
	if err != nil {
		t.Fatalf("查询可用代理失败：%v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应返回 3 个可用代理，实际 %d", len(got))
	}
	if got[0].ID != c || got[1].ID != b || got[2].ID != a {
		t.Fatalf("应按占用升序排列（c,b,a），实际 %d,%d,%d", got[0].ID, got[1].ID, got[2].ID)
	}

	// b 探测失败 → 进隔离，立刻退出可分配集合
	if err := st.MarkProxyResult(b, false, time.Now()); err != nil {
		t.Fatalf("标记失败出错：%v", err)
	}
	got2, _ := st.AvailableProxies()
	if len(got2) != 2 {
		t.Fatalf("隔离后应只剩 2 个可分配，实际 %d", len(got2))
	}
	for _, e := range got2 {
		if e.ID == b {
			t.Fatal("被隔离的代理不该出现在可分配列表里")
		}
	}
}

// TestProxyPoolQuarantineBackoff：连续失败时隔离期按指数变长，且计数正确累加。
func TestProxyPoolQuarantineBackoff(t *testing.T) {
	st := openTestStore(t)
	id, _, _ := st.AddProxy("socks5://d:1080", "")

	base := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	_ = st.MarkProxyResult(id, false, base)
	e1, _ := st.GetProxy(id)
	if e1.OK || e1.FailStreak != 1 {
		t.Fatalf("第一次失败：ok=%v streak=%d", e1.OK, e1.FailStreak)
	}
	if q1, err := time.Parse(time.RFC3339, e1.QuarantineTo); err != nil || !q1.Equal(base.Add(10*time.Minute)) {
		t.Fatalf("第一次失败应隔离 10 分钟（5<<0），实际 %q", e1.QuarantineTo)
	}

	_ = st.MarkProxyResult(id, false, base)
	e2, _ := st.GetProxy(id)
	if q2, err := time.Parse(time.RFC3339, e2.QuarantineTo); err != nil || !q2.Equal(base.Add(20*time.Minute)) {
		t.Fatalf("第二次失败应隔离 20 分钟，实际 %q", e2.QuarantineTo)
	}

	// 成功一次：清零 + 解除隔离
	_ = st.MarkProxyResult(id, true, base.Add(30*time.Minute))
	e3, _ := st.GetProxy(id)
	if !e3.OK || e3.FailStreak != 0 || e3.QuarantineTo != "" {
		t.Fatalf("成功后应清零并解除隔离，实际 %+v", e3)
	}
	if e3.LastOKAt == "" {
		t.Error("成功应记录 last_ok_at")
	}
}

// TestProxyPoolQuarantineCapped：隔离期封顶 5*2^6 分钟（约 5.3 小时），不会无限拉长。
func TestProxyPoolQuarantineCapped(t *testing.T) {
	st := openTestStore(t)
	id, _, _ := st.AddProxy("socks5://e:1080", "")
	base := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		_ = st.MarkProxyResult(id, false, base)
	}
	e, _ := st.GetProxy(id)
	want := base.Add(5 * time.Minute * 64) // 5 分钟 × 2^6，封顶 5 小时 20 分
	if q, err := time.Parse(time.RFC3339, e.QuarantineTo); err != nil || !q.Equal(want) {
		t.Fatalf("隔离期应封顶在 %v，实际 %q", want, e.QuarantineTo)
	}
	if e.FailStreak != 10 {
		t.Fatalf("失败计数应如实累加到 10，实际 %d", e.FailStreak)
	}
}

// TestProxyPoolDisableExitsAvailable：停用后不再参与分配。
func TestProxyPoolDisableExitsAvailable(t *testing.T) {
	st := openTestStore(t)
	id, _, _ := st.AddProxy("socks5://f:1080", "")
	if err := st.SetProxyEnabled(id, false); err != nil {
		t.Fatalf("停用失败：%v", err)
	}
	got, _ := st.AvailableProxies()
	if len(got) != 0 {
		t.Fatalf("停用后不该出现在可分配列表，实际 %d", len(got))
	}
	// 重新启用即可恢复
	_ = st.SetProxyEnabled(id, true)
	got2, _ := st.AvailableProxies()
	if len(got2) != 1 {
		t.Fatalf("重新启用后应恢复可分配，实际 %d", len(got2))
	}
}

// TestProxyPoolDelete：删掉就没了。
func TestProxyPoolDelete(t *testing.T) {
	st := openTestStore(t)
	id, _, _ := st.AddProxy("socks5://g:1080", "")
	if err := st.DeleteProxy(id); err != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if _, err := st.GetProxy(id); err == nil {
		t.Fatal("删除后不应还能查到")
	}
}

// TestProxyPoolReleasedOnProviderDelete：删号要释放池内占用，
// 否则这条代理会被永久当成「很忙」，自动分配时再也排不到它。
func TestProxyPoolReleasedOnProviderDelete(t *testing.T) {
	st := openTestStore(t)
	id, _, _ := st.AddProxy("socks5://h:1080", "")
	if err := st.BumpProxyAssigned(id, 1); err != nil {
		t.Fatalf("占用 +1 失败：%v", err)
	}
	if _, err := st.SaveProvider(Provider{
		Name: "wb-del", Kind: KindWorkBuddy, BaseURLs: []string{"https://x"},
		Enabled: true,
		Meta:    map[string]string{"access_token": "t", "proxy_pool_id": strconv.FormatInt(id, 10)},
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	var pid int64
	_ = st.db.QueryRow(`SELECT id FROM providers WHERE name='wb-del'`).Scan(&pid)

	if err := st.DeleteProvider(pid); err != nil {
		t.Fatalf("删除渠道失败：%v", err)
	}
	e, _ := st.GetProxy(id)
	if e.Assigned != 0 {
		t.Fatalf("删号后占用应归零，实际 %d", e.Assigned)
	}
}
