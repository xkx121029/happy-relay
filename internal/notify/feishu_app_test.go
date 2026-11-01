package notify

import "testing"

// TestNewFeishuAppArgs 必填参数缺失时通道视为未配置。
func TestNewFeishuAppArgs(t *testing.T) {
	if NewFeishuApp("", "s", "oc") != nil {
		t.Fatal("缺 AppID 应返回 nil")
	}
	if NewFeishuApp("cli", "", "oc") != nil {
		t.Fatal("缺 Secret 应返回 nil")
	}
	if NewFeishuApp("cli", "s", "") != nil {
		t.Fatal("缺 ChatID 应返回 nil")
	}
	if NewFeishuApp("cli", "s", "oc_x") == nil {
		t.Fatal("参数齐全不应返回 nil")
	}
}

// TestFeishuCardStyle 告警类标题用红色头部，普通用蓝色；带 URL 时附打开面板按钮。
func TestFeishuCardStyle(t *testing.T) {
	card := feishuCard(Message{Title: "【Happy Relay】渠道持续不可用", Lines: []string{"· p1 失败率 80%"}}, "")
	header := card["header"].(map[string]any)
	if header["template"] != "red" {
		t.Fatalf("告警标题应为红色头部，实际 %v", header["template"])
	}
	if len(card["elements"].([]map[string]any)) != 1 {
		t.Fatal("无 URL 不应有按钮")
	}

	card2 := feishuCard(Message{Title: "【Happy Relay】昨日用量日报", Lines: []string{"调用总数：10"}, URL: "http://127.0.0.1:8799"}, "")
	header2 := card2["header"].(map[string]any)
	if header2["template"] != "blue" {
		t.Fatalf("普通标题应为蓝色头部，实际 %v", header2["template"])
	}
	if len(card2["elements"].([]map[string]any)) != 2 {
		t.Fatal("带 URL 应附按钮元素")
	}
}

// TestFeishuCardSections 分节渲染：▎ 行转成分隔线+加粗标题，空行被忽略。
func TestFeishuCardSections(t *testing.T) {
	card := feishuCard(Message{
		Title: "日报",
		Lines: []string{
			"统计窗口：昨日",
			"",
			"▎模型用量 Top",
			"1. deepseek — 120 次",
			"▎渠道表现",
			"· wb小开心 — ✅ 已签",
		},
		Level: "info",
	}, "")
	els := card["elements"].([]map[string]any)
	// 期望：div(统计窗口) hr div(Top) div(渠道) —— hr 出现 2 次
	hrCount := 0
	for _, e := range els {
		if e["tag"] == "hr" {
			hrCount++
		}
	}
	if hrCount != 2 {
		t.Fatalf("want 2 hr, got %d: %+v", hrCount, els)
	}
	first := els[0]["text"].(map[string]any)["content"].(string)
	if first != "**统计窗口**：昨日" {
		t.Fatalf("unexpected first div: %q", first)
	}
	if card["header"].(map[string]any)["template"] != "blue" {
		t.Fatal("info level should be blue")
	}
	if _, ok := card["config"]; !ok {
		t.Fatal("card config missing")
	}
}

// TestFeishuCardTemplateColors Level 显式指定与关键词兜底都要生效。
func TestFeishuCardTemplateColors(t *testing.T) {
	cases := []struct {
		msg  Message
		want string
	}{
		{Message{Title: "x", Level: "ok"}, "green"},
		{Message{Title: "x", Level: "warn"}, "orange"},
		{Message{Title: "x", Level: "error"}, "red"},
		{Message{Title: "推送失败"}, "red"},       // 关键词兜底
		{Message{Title: "💰 WB 积分预警"}, "orange"}, // 关键词兜底
		{Message{Title: "✅ 熔断恢复"}, "green"},    // 关键词兜底
		{Message{Title: "随便啥"}, "blue"},
	}
	for _, c := range cases {
		if got := cardTemplate(c.msg); got != c.want {
			t.Errorf("cardTemplate(%q, level=%q) = %s want %s", c.msg.Title, c.msg.Level, got, c.want)
		}
	}
}

// TestMdBoldKey 主语加粗：短键值对加粗，长句子和 URL 不动。
func TestMdBoldKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"· wb小开心 — ✅ 已签", "· **wb小开心** — ✅ 已签"},
		{"1. deepseek — 120 次", "1. **deepseek** — 120 次"},
		{"调用总数：1234", "**调用总数**：1234"},
		{"这是一句很长很长很长很长很长很长很长很很长很长的说明文字没有分隔", "这是一句很长很长很长很长很长很长很长很很长很长的说明文字没有分隔"},
	}
	for _, c := range cases {
		if got := mdBoldKey(c.in); got != c.want {
			t.Errorf("mdBoldKey(%q) = %q want %q", c.in, got, c.want)
		}
	}
}

// TestStatGrid 两列网格：偶数成对、奇数补位、空名过滤、空列表不出元素。
func TestStatGrid(t *testing.T) {
	if els := statGrid(nil); els != nil {
		t.Fatal("nil stats should render nothing")
	}
	els := statGrid([]Stat{
		{Name: "调用总数", Value: "120"},
		{Name: "失败率", Value: "0.8%（1 次）"},
		{Name: "WB 签到", Value: "✅ 2 / ❌ 1"},
	})
	if len(els) != 2 {
		t.Fatalf("want 2 rows, got %d", len(els))
	}
	row1 := els[0]["columns"].([]map[string]any)
	row2 := els[1]["columns"].([]map[string]any)
	if len(row1) != 2 || len(row2) != 1 {
		t.Fatalf("unexpected column layout: %d + %d", len(row1), len(row2))
	}
	// 底色现在在 column 上：未指定 Color 的瓦片默认 grey
	if row1[0]["background_style"] != "grey" {
		t.Fatalf("column background should default to grey, got %v", row1[0]["background_style"])
	}
	// 指定 Color 的瓦片用指定色
	els3 := statGrid([]Stat{{Name: "失败率", Value: "6%", Color: "red"}})
	col := els3[0]["columns"].([]map[string]any)[0]
	if col["background_style"] != "red" {
		t.Fatalf("colored tile should be red, got %v", col["background_style"])
	}
	// 空名过滤
	if els2 := statGrid([]Stat{{Name: "  ", Value: "x"}}); els2 != nil {
		t.Fatal("blank-name stats should be dropped")
	}
}

// TestFeishuCardV2 结构验证：schema 2.0、图表组件、直挂按钮、灰色脚注。
func TestFeishuCardV2(t *testing.T) {
	card := feishuCardV2(Message{
		Title: "日报",
		Lines: []string{"▎模型用量 Top", "1. deepseek — 120 次"},
		Stats: []Stat{{Name: "调用总数", Value: "120", Color: "blue"}, {Name: "失败率", Value: "0.8%", Color: "red"}},
		Trend: &Trend{Title: "近 7 天调用量", Points: []TrendPoint{
			{Name: "10-25", Value: 100}, {Name: "10-26", Value: 200},
		}},
		URL:   "https://model.iepose.cn",
		Level: "info",
	}, "开心中转站")
	if card["schema"] != "2.0" {
		t.Fatal("schema must be 2.0")
	}
	if card["body"] == nil {
		t.Fatal("2.0 card must have body")
	}
	els := card["body"].(map[string]any)["elements"].([]map[string]any)
	hasChart, hasBtn, hasFoot := false, false, false
	for _, e := range els {
		switch e["tag"] {
		case "chart":
			hasChart = true
		case "button":
			hasBtn = true
			if _, ok := e["url"]; !ok {
				t.Fatal("2.0 button must carry url directly")
			}
		case "markdown":
			if c, ok := e["content"].(string); ok && containsStr(c, "开心中转站") {
				hasFoot = true
			}
		case "action":
			t.Fatal("2.0 card must NOT use action container")
		case "note":
			t.Fatal("2.0 card must NOT use note element")
		}
	}
	if !hasChart {
		t.Fatal("Trend should render a chart element")
	}
	if !hasBtn {
		t.Fatal("URL should render a direct button")
	}
	if !hasFoot {
		t.Fatal("FootNote should render as grey markdown")
	}
	if card["header"].(map[string]any)["template"] != "blue" {
		t.Fatal("info level should be blue")
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
