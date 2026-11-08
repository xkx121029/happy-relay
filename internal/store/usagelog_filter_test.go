package store

import "testing"

// 结构化过滤：密钥 / 模型精确匹配 + 屏蔽密钥排除。
func TestListUsageLogsFilter(t *testing.T) {
	s := newLogTestStore(t)
	for _, l := range []UsageLog{
		{Model: "hy4", APIKeyName: "app", Status: 200},
		{Model: "hy4", APIKeyName: "agent", Status: 200},
		{Model: "glm-5.3", APIKeyName: "app", Status: 200},
		{Model: "nim-fast", APIKeyName: "playground", Status: 200},
	} {
		s.AddUsageLog(l)
	}
	s.FlushUsageLogs()

	// 密钥精确匹配：模糊搜索会命中「app」也匹配「playground」之类，这里必须整词相等。
	got, err := s.ListUsageLogs(100, 0, "", "", UsageLogFilter{KeyName: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("按密钥 app 应有 2 条，实际 %d", len(got))
	}
	for _, l := range got {
		if l.APIKeyName != "app" {
			t.Fatalf("密钥过滤泄漏：%q", l.APIKeyName)
		}
	}

	// 模型精确匹配。
	got, err = s.ListUsageLogs(100, 0, "", "", UsageLogFilter{Model: "glm-5.3"})
	if err != nil || len(got) != 1 || got[0].Model != "glm-5.3" {
		t.Fatalf("按模型过滤异常：%v err=%v", got, err)
	}

	// 屏蔽密钥：排除 agent 后剩 3 条，且不含 agent。
	got, err = s.ListUsageLogs(100, 0, "", "", UsageLogFilter{ExcludeKeys: []string{"agent"}})
	if err != nil || len(got) != 3 {
		t.Fatalf("排除 agent 后应 3 条，实际 %d err=%v", len(got), err)
	}
	for _, l := range got {
		if l.APIKeyName == "agent" {
			t.Fatal("被屏蔽的密钥仍出现在结果里")
		}
	}

	// 组合：密钥 + 模型 + 屏蔽一起生效。
	got, err = s.ListUsageLogs(100, 0, "", "", UsageLogFilter{
		KeyName: "app", Model: "hy4", ExcludeKeys: []string{"agent", "playground"},
	})
	if err != nil || len(got) != 1 || got[0].APIKeyName != "app" || got[0].Model != "hy4" {
		t.Fatalf("组合过滤异常：n=%d err=%v", len(got), err)
	}

	// 屏蔽排除与游标分页叠加：排除后剩余记录仍能按 id 游标继续翻。
	first, err := s.ListUsageLogs(1, 0, "", "", UsageLogFilter{ExcludeKeys: []string{"agent"}})
	if err != nil || len(first) != 1 {
		t.Fatalf("第一页异常：%v err=%v", first, err)
	}
	rest, err := s.ListUsageLogs(100, first[0].ID, "", "", UsageLogFilter{ExcludeKeys: []string{"agent"}})
	if err != nil || len(rest) != 2 {
		t.Fatalf("游标翻页应剩 2 条，实际 %d err=%v", len(rest), err)
	}
}
