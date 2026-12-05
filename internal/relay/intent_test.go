package relay

import (
	"testing"

	"happy-relay/internal/store"
)

func TestIntentConfigRoundTrip(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	cfg := IntentConfig{
		Enabled: true, JudgeModel: AutoModelName, DefaultModel: AutoModelName,
		Rules: []IntentRule{
			{Name: "写代码", Description: "代码重构与调试", Model: "", Tier: store.TierPro},
			{Name: "闲聊", Description: "简短问答", Model: AutoModelName},
		},
		Prompt: "只输出规则名", MaxChars: 500,
	}
	if err := SaveIntentConfig(st, cfg); err != nil {
		t.Fatalf("保存配置失败：%v", err)
	}
	got := LoadIntentConfig(st)
	if !got.Enabled || got.JudgeModel != AutoModelName || len(got.Rules) != 2 {
		t.Fatalf("配置回读不一致：%+v", got)
	}
	if got.Rules[0].Tier != store.TierPro || got.MaxChars != 500 {
		t.Fatalf("规则或截取长度丢失：%+v", got)
	}
}

func TestIntentConfigRejectsRecursiveJudge(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultIntentConfig()
	cfg.JudgeModel = IntentModelName
	if err := SaveIntentConfig(st, cfg); err == nil {
		t.Fatal("判定模型填 intent 应报错，避免递归")
	}
}

func TestFindIntentRuleAndLatestUserText(t *testing.T) {
	rules := []IntentRule{{Name: "写 代码", Model: "m1"}}
	if got := findIntentRule(rules, "写代码"); got == nil || got.Model != "m1" {
		t.Fatalf("规则名匹配应忽略空白：%+v", got)
	}
	if got := findIntentRule(rules, "闲聊"); got != nil {
		t.Fatal("不相关输出不应命中规则")
	}
	in := &ChatInput{Messages: []ChatMessage{
		{Role: "system", Content: "系统提示"},
		{Role: "assistant", Content: "上一轮回答"},
		{Role: "user", Content: "帮我写个快速排序"},
	}}
	if got := latestUserText(in, 5); got != "帮我写个快…" {
		t.Fatalf("最新消息截断不对：%q", got)
	}
}
