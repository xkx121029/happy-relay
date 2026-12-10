package store

import (
	"path/filepath"
	"testing"
	"time"
)

// TestTrimUsageLogsBefore 验证调用日志按天清理：
// 早于 cutoff 的记录被删除，新记录保留；空 cutoff 不做任何事。
func TestTrimUsageLogsBefore(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "trim.db"))
	if err != nil {
		t.Fatalf("打开数据库失败：%v", err)
	}
	defer s.Close()

	add := func(createdAt, model string) {
		s.AddUsageLog(UsageLog{CreatedAt: createdAt, Capability: "chat", Model: model, Status: 200})
	}
	old := time.Now().AddDate(0, 0, -10).Format(time.RFC3339)
	recent := time.Now().Add(-time.Hour).Format(time.RFC3339)
	add(old, "old-model-a")
	add(old, "old-model-b")
	add(recent, "new-model")

	// 清理 5 天前的记录。
	cutoff := time.Now().AddDate(0, 0, -5).Format(time.RFC3339)
	s.TrimUsageLogsBefore(cutoff)

	logs, err := s.ListUsageLogs(100, 0, "", "", UsageLogFilter{})
	if err != nil {
		t.Fatalf("读取日志失败：%v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("按天清理后应剩 1 条，实际 %d 条", len(logs))
	}
	if logs[0].Model != "new-model" {
		t.Fatalf("留下的应是新日志，实际模型 %s", logs[0].Model)
	}

	// 空 cutoff 是无害调用。
	s.TrimUsageLogsBefore("")
}

// TestUsageArchiveKeepsHistory 验证裁剪不会让概览的历史凭空消失：
// 待删明细先按「天 × 模型 × 渠道」汇总进 usage_daily，概览的累计 / 趋势 / 榜单
// 读到的是「归档 + 现存明细」的合并结果。
func TestUsageArchiveKeepsHistory(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatalf("打开数据库失败：%v", err)
	}
	defer s.Close()

	day1 := time.Now().AddDate(0, 0, -3).Format(time.RFC3339)
	day2 := time.Now().AddDate(0, 0, -2).Format(time.RFC3339)
	fresh := time.Now().Add(-time.Minute).Format(time.RFC3339)
	add := func(at, capability, model, provider, keyName string, pt, ct int) {
		s.AddUsageLog(UsageLog{
			CreatedAt: at, Capability: capability, Model: model, ProviderName: provider,
			APIKeyName: keyName, Status: 200, LatencyMS: 100, PromptTokens: pt, CompletionTokens: ct,
		})
	}
	add(day1, "chat", "m1", "p1", "k-alpha", 10, 1)
	add(day1, "chat", "m1", "p1", "k-alpha", 20, 2)
	// 同一天、同模型、同渠道但能力不同：归档必须拆成两行，不能合并。
	add(day1, "image", "m1", "p1", "k-alpha", 5, 0)
	add(day2, "chat", "m2", "p2", "k-beta", 30, 3)
	add(fresh, "chat", "m3", "p3", "k-alpha", 40, 4)

	// 只留最新 1 条：前四条必须被归档，而不是直接消失。
	s.TrimUsageLogs(1)

	var rows, calls, tokens, lat int64
	if err := s.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(calls),0),
		COALESCE(SUM(prompt_tokens),0),COALESCE(SUM(latency_ms_sum),0) FROM usage_daily`).
		Scan(&rows, &calls, &tokens, &lat); err != nil {
		t.Fatalf("读取归档表失败：%v", err)
	}
	// 3 行 = day1 的 chat / day1 的 image / day2 的 chat。
	if rows != 3 || calls != 4 || tokens != 65 || lat != 400 {
		t.Fatalf("归档不符：rows=%d calls=%d prompt=%d latency=%d（期望 3/4/65/400）",
			rows, calls, tokens, lat)
	}

	// 概览的累计仍应看到全部 5 次调用。
	st, err := s.Stats()
	if err != nil {
		t.Fatalf("读取统计失败：%v", err)
	}
	if st.TotalCalls != 5 {
		t.Fatalf("累计调用应为 5（归档 4 + 明细 1），实际 %d", st.TotalCalls)
	}
	if st.PromptTokens != 105 {
		t.Fatalf("累计 prompt token 应为 105，实际 %d", st.PromptTokens)
	}

	// 趋势图应有 3 天（day1 的 2 条来自归档）。
	daily, err := s.DailyCalls(7)
	if err != nil {
		t.Fatalf("读取趋势失败：%v", err)
	}
	if len(daily) != 3 {
		t.Fatalf("趋势应有 3 天，实际 %d：%v", len(daily), daily)
	}

	// 榜单同样合并：m1 在归档里、m3 在明细里，两个都要在。
	byModel, err := s.ModelStats(7)
	if err != nil {
		t.Fatalf("读取模型榜失败：%v", err)
	}
	seen := map[string]int64{}
	for _, m := range byModel {
		seen[m.Model] = m.Calls
	}
	if seen["m1"] != 3 || seen["m2"] != 1 || seen["m3"] != 1 {
		t.Fatalf("模型榜不符：%v", seen)
	}
	byProv, err := s.ProviderStats(7)
	if err != nil {
		t.Fatalf("读取渠道榜失败：%v", err)
	}
	if len(byProv) != 3 {
		t.Fatalf("渠道榜应有 3 个渠道，实际 %d：%v", len(byProv), byProv)
	}

	// /metrics 口径：按「能力 × 模型 × 状态」分组，chat/m1 与 image/m1 必须分开。
	metrics, err := s.MetricRows()
	if err != nil {
		t.Fatalf("读取指标失败：%v", err)
	}
	got := map[string]int64{}
	for _, m := range metrics {
		got[m.Capability+"|"+m.Model+"|"+m.Status] = m.Calls
	}
	if got["chat|m1|ok"] != 2 || got["image|m1|ok"] != 1 ||
		got["chat|m2|ok"] != 1 || got["chat|m3|ok"] != 1 {
		t.Fatalf("指标口径不符：%v", got)
	}

	// 日报口径：DailyUsage 同样合并归档与明细，三天都要在。
	usage, err := s.DailyUsage(7)
	if err != nil {
		t.Fatalf("读取日报用量失败：%v", err)
	}
	if len(usage) != 3 {
		t.Fatalf("日报用量应有 3 天，实际 %d：%v", len(usage), usage)
	}

	// 秘钥维度归档：k-alpha 在 day1 有 3 次、day2 是 k-beta 的 1 次。
	var keyRows, keyCalls int64
	if err := s.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(calls),0) FROM usage_key_daily`).
		Scan(&keyRows, &keyCalls); err != nil {
		t.Fatalf("读取秘钥归档失败：%v", err)
	}
	if keyRows != 2 || keyCalls != 4 {
		t.Fatalf("秘钥归档不符：rows=%d calls=%d（期望 2/4）", keyRows, keyCalls)
	}

	// 秘钥列表页的「累计调用次数」必须也是「归档 + 明细」：
	// k-alpha 3（归档）+ 1（明细）= 4，k-beta 1，从未用过的 k-gamma 为 0。
	for _, row := range [][2]string{
		{"k-alpha", "sk-alpha"}, {"k-beta", "sk-beta"}, {"k-gamma", "sk-gamma"},
	} {
		if _, err := s.db.Exec(`INSERT INTO api_keys(name,key,created_at) VALUES(?,?,?)`,
			row[0], row[1], day1); err != nil {
			t.Fatalf("插入秘钥失败：%v", err)
		}
	}
	keys, err := s.ListAPIKeys()
	if err != nil {
		t.Fatalf("读取秘钥列表失败：%v", err)
	}
	perKey := map[string]int64{}
	for _, k := range keys {
		perKey[k.Name] = k.Calls
	}
	if perKey["k-alpha"] != 4 || perKey["k-beta"] != 1 || perKey["k-gamma"] != 0 {
		t.Fatalf("秘钥累计调用不符：%v", perKey)
	}

	// 渠道今日调用数同样合并归档：p1 的 3 次全在归档里，不能显示 0。
	callsSince, err := s.ProviderCallsSince(time.Now().AddDate(0, 0, -7).Format(time.RFC3339))
	if err != nil {
		t.Fatalf("读取渠道调用数失败：%v", err)
	}
	if callsSince["p1"] != 3 || callsSince["p2"] != 1 || callsSince["p3"] != 1 {
		t.Fatalf("渠道调用数不符：%v", callsSince)
	}

	// 再裁一次不应重复累加（明细只剩 1 条，没有可归档的部分）。
	s.TrimUsageLogs(1)
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(calls),0) FROM usage_daily`).Scan(&calls); err != nil {
		t.Fatalf("复查归档失败：%v", err)
	}
	if calls != 4 {
		t.Fatalf("重复裁剪后归档调用数应仍为 4，实际 %d", calls)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(calls),0) FROM usage_key_daily`).Scan(&keyCalls); err != nil {
		t.Fatalf("复查秘钥归档失败：%v", err)
	}
	if keyCalls != 4 {
		t.Fatalf("重复裁剪后秘钥归档调用数应仍为 4，实际 %d", keyCalls)
	}
}

// TestUsageDailyMigration 验证首版 usage_daily（无 capability 列、主键不含能力）
// 能被升级成当前结构，且已有行不丢。
func TestUsageDailyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mig.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败：%v", err)
	}
	// 手工退回首版结构：没有 capability / fail_latency_ms_sum，主键是 (date,model,provider)。
	for _, q := range []string{
		`DROP TABLE usage_daily`,
		`CREATE TABLE usage_daily (
			date TEXT NOT NULL, model TEXT NOT NULL, provider_name TEXT NOT NULL DEFAULT '',
			calls INTEGER NOT NULL DEFAULT 0, failed INTEGER NOT NULL DEFAULT 0,
			prompt_tokens INTEGER NOT NULL DEFAULT 0, completion_tokens INTEGER NOT NULL DEFAULT 0,
			cost_sum REAL NOT NULL DEFAULT 0, latency_ms_sum INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (date, model, provider_name))`,
		`INSERT INTO usage_daily VALUES ('2026-12-01','m-old','p-old',5,1,100,20,0,500,'')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("构造首版结构失败：%v", err)
		}
	}
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("升级打开失败：%v", err)
	}
	defer s2.Close()

	var capability string
	var rows, calls, failLat int64
	if err := s2.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('usage_daily') WHERE name='capability'`).
		Scan(&rows); err != nil {
		t.Fatalf("读取表结构失败：%v", err)
	}
	if rows != 1 {
		t.Fatal("升级后应有 capability 列")
	}
	if err := s2.db.QueryRow(`SELECT capability, calls, fail_latency_ms_sum FROM usage_daily`).
		Scan(&capability, &calls, &failLat); err != nil {
		t.Fatalf("迁移后数据读取失败：%v", err)
	}
	if capability != "" || calls != 5 || failLat != 0 {
		t.Fatalf("迁移后数据不符：capability=%q calls=%d failLat=%d（期望 \"\"/5/0）",
			capability, calls, failLat)
	}
}
