package relay

import (
	"testing"

	"happy-relay/internal/store"
)

// 本文件覆盖「思考等级」的识别规则与三方方言注入。

func TestDetectReasoningFamilies(t *testing.T) {
	cases := []struct {
		name      string
		kind      string
		supported bool
		dialect   string
		levels    []string
		alwaysOn  bool
	}{
		// 原生推理模型：恒开、不可调。
		{"deepseek-r1-0528", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		{"deepseek-ai/DeepSeek-R1", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		{"deepseek-reasoner", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		{"qwq-32b", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		{"kimi-k2-thinking", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		// OpenAI 系列。
		{"o3-mini", store.KindOpenAI, true, DialectEffort, []string{ReasoningLow, ReasoningMedium, ReasoningHigh}, false},
		{"gpt-5.1", store.KindOpenAI, true, DialectEffort, []string{ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh}, false},
		{"openai/gpt-oss-20b", store.KindOpenAI, true, DialectEffort, []string{ReasoningLow, ReasoningMedium, ReasoningHigh}, false},
		// 混合思考（只有开关）。
		{"glm-4.6", store.KindOpenAI, true, DialectToggle, []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, false},
		{"glm-4.6v", store.KindOpenAI, true, DialectToggle, nil, false},
		{"glm-5.3", store.KindOpenAI, true, DialectToggle, nil, false},
		// 实测本站混元/WorkBuddy 渠道思考恒开、开关参数不生效。
		{"hy3", store.KindOpenAI, true, DialectToggle, []string{ReasoningHigh}, true},
		{"hunyuan-2.0-instruct", store.KindOpenAI, true, DialectToggle, []string{ReasoningHigh}, true},
		// 名字带 thinking：内建思考，按恒开处理。
		{"glm-4.1v-thinking-flash", store.KindOpenAI, true, DialectEffort, []string{ReasoningHigh}, true},
		// DeepSeek 的非推理版本认 reasoning_effort。
		{"deepseek-v4.1-flash", store.KindOpenAI, true, DialectEffort,
			[]string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, false},
		{"deepseek-v3-0324", store.KindOpenAI, true, DialectEffort, nil, false},
		// 协议自带 budget。
		{"claude-sonnet-4-5", store.KindAnthropic, true, DialectAnthropic, nil, false},
		{"gemini-2.5-flash", store.KindGemini, true, DialectGemini, nil, false},
		// 认不出的普通模型：不臆造能力。
		{"agnes-3.0-flash", store.KindOpenAI, false, "", []string{}, false},
		{"step-5-preview", store.KindOpenAI, false, "", []string{}, false},
		{"minimax-m3", store.KindOpenAI, false, "", []string{}, false},
	}
	for _, c := range cases {
		spec := detectReasoning(c.kind, c.name)
		if spec.Supported != c.supported {
			t.Errorf("%s：supported 期望 %v，实际 %v", c.name, c.supported, spec.Supported)
			continue
		}
		if !c.supported {
			continue
		}
		if spec.Dialect != c.dialect {
			t.Errorf("%s：dialect 期望 %s，实际 %s", c.name, c.dialect, spec.Dialect)
		}
		if c.levels != nil && len(spec.Levels) != len(c.levels) {
			t.Errorf("%s：levels 期望 %v，实际 %v", c.name, c.levels, spec.Levels)
		}
		if spec.AlwaysOn != c.alwaysOn {
			t.Errorf("%s：always_on 期望 %v，实际 %v", c.name, c.alwaysOn, spec.AlwaysOn)
		}
		// 默认档位必须落在支持集里，否则客户端按默认值发会被判非法。
		if spec.Default != "" && !spec.Allows(spec.Default) {
			t.Errorf("%s：默认档位 %q 不在支持集 %v 内", c.name, spec.Default, spec.Levels)
		}
	}
}

// 同名上游在不同渠道下能力可能不同，识别必须同时看名字和渠道类型。
func TestReasoningDependsOnProviderKind(t *testing.T) {
	// WorkBuddy 实测认 reasoning_effort：deepseek 系保持可调。
	wb := detectReasoning(store.KindWorkBuddy, "deepseek-v4.1-flash")
	if !wb.Supported || wb.AlwaysOn {
		t.Fatalf("WorkBuddy 的 deepseek-v4.1-flash 应可调档（reasoning_effort 已验证有效），实际 %+v", wb)
	}
	if wb.Dialect != DialectEffort {
		t.Fatalf("期望 %s 方言，实际 %s", DialectEffort, wb.Dialect)
	}

	// WorkBuddy 上开关型方言（GLM 等）未验证且实际恒开，上报恒开、不注入。
	if spec := detectReasoning(store.KindWorkBuddy, "glm-4.6"); !spec.Supported || !spec.AlwaysOn {
		t.Fatalf("WorkBuddy 的 glm-4.6 应报恒开，实际 %+v", spec)
	}
	// 同样的名字在普通渠道里是开关型、可调。
	if spec := detectReasoning(store.KindOpenAI, "glm-4.6"); spec.AlwaysOn {
		t.Fatalf("普通渠道的 glm-4.6 不该报恒开，实际 %+v", spec)
	}

	// WorkBuddy 渠道里名字认不出思考能力的模型（如 kimi-k2.5、minimax-m3）
	// 必须报「不支持」，不能因为渠道属性就一律标恒开——那会让几十个普通模型
	// 都显示成「会思考」。
	for _, name := range []string{"kimi-k2.5", "minimax-m3", "fast-model"} {
		if spec := detectReasoning(store.KindWorkBuddy, name); spec.Supported {
			t.Errorf("WorkBuddy 的 %s 不该被判为支持思考，实际 %+v", name, spec)
		}
	}
	// 反过来，WorkBuddy 上确实内建思考的模型仍要如实上报恒开。
	if spec := detectReasoning(store.KindWorkBuddy, "kimi-k2-thinking"); !spec.Supported || !spec.AlwaysOn {
		t.Errorf("WorkBuddy 的 kimi-k2-thinking 应报恒开，实际 %+v", spec)
	}
}

// 协议必须压过名称规则：Anthropic 渠道里的上游名不可能用 reasoning_effort。
func TestDialectBoundByKind(t *testing.T) {
	m := store.Model{ProviderKind: store.KindAnthropic, Name: "x", UpstreamName: "gpt-5"}
	// 名称命中 GPT-5 规则（effort），但渠道是 Anthropic，方言必须被纠正。
	m.Config.ReasoningLevels = []string{ReasoningLow, ReasoningHigh}
	if spec := ReasoningOf(m); spec.Dialect != DialectAnthropic {
		t.Fatalf("Anthropic 渠道的方言必须被强制为 %s，实际 %s", DialectAnthropic, spec.Dialect)
	}
}

func TestParseReasoningRequest(t *testing.T) {
	cases := []struct {
		label    string
		opts     map[string]any
		wantLvl  string
		wantBudg int
	}{
		{"标准字段", map[string]any{"reasoning_effort": "high"}, ReasoningHigh, 0},
		{"别名 max", map[string]any{"reasoning_effort": "max"}, ReasoningHigh, 0},
		{"关闭 none", map[string]any{"reasoning_effort": "none"}, ReasoningOff, 0},
		{"reasoning 对象", map[string]any{"reasoning": map[string]any{"effort": "low"}}, ReasoningLow, 0},
		{"reasoning 简写", map[string]any{"reasoning": "medium"}, ReasoningMedium, 0},
		{"thinking 关闭", map[string]any{"thinking": map[string]any{"type": "disabled"}}, ReasoningOff, 0},
		{"thinking 开启无档位", map[string]any{"thinking": map[string]any{"type": "enabled"}}, "", 0},
		{"thinking 预算", map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": float64(4000)}}, "", 4000},
		{"thinking_budget", map[string]any{"thinking_budget": float64(8000)}, "", 8000},
		{"enable_thinking false", map[string]any{"enable_thinking": false}, ReasoningOff, 0},
		{"没有任何设置", map[string]any{}, "", 0},
	}
	for _, c := range cases {
		got := ParseReasoningRequest(c.opts)
		if got.Level != c.wantLvl {
			t.Errorf("%s：level 期望 %q，实际 %q", c.label, c.wantLvl, got.Level)
		}
		if got.Budget != c.wantBudg {
			t.Errorf("%s：budget 期望 %d，实际 %d", c.label, c.wantBudg, got.Budget)
		}
	}
}

func TestApplyReasoningEffort(t *testing.T) {
	// GPT-5：写 reasoning_effort，并且不再保留客户端的 reasoning 对象。
	m := store.Model{ProviderKind: store.KindOpenAI, Name: "gpt-5", UpstreamName: "gpt-5"}
	in := &ChatInput{Options: map[string]any{
		"reasoning_effort": "xhigh",
		"reasoning":        map[string]any{"effort": "xhigh"},
	}}
	body := map[string]any{"model": "gpt-5"}
	ApplyReasoningEffort(body, m, in)
	if body["reasoning_effort"] != "high" {
		t.Fatalf("期望归一为 high，实际 %v", body["reasoning_effort"])
	}
	if _, ok := body["reasoning"]; ok {
		t.Fatalf("翻译后不应再透传 reasoning 对象")
	}

	// GLM-4.6：只有开关，写 thinking.type，并清掉 reasoning_effort。
	glm := store.Model{ProviderKind: store.KindOpenAI, Name: "glm-4.6", UpstreamName: "glm-4.6"}
	body2 := map[string]any{"reasoning_effort": "high"}
	ApplyReasoningEffort(body2, glm, &ChatInput{Options: map[string]any{"reasoning_effort": "high"}})
	if _, ok := body2["reasoning_effort"]; ok {
		t.Fatalf("开关型方言不应保留 reasoning_effort")
	}
	th, _ := body2["thinking"].(map[string]any)
	if th == nil || th["type"] != "enabled" {
		t.Fatalf("期望 thinking.type=enabled，实际 %v", body2["thinking"])
	}
	// 关闭档位 → disabled。
	body3 := map[string]any{}
	ApplyReasoningEffort(body3, glm, &ChatInput{Options: map[string]any{"reasoning_effort": "off"}})
	th3, _ := body3["thinking"].(map[string]any)
	if th3 == nil || th3["type"] != "disabled" {
		t.Fatalf("off 期望 thinking.type=disabled，实际 %v", body3["thinking"])
	}

	// 认不出的模型：一个字段都不许动（保持原生透传）。
	unknown := store.Model{ProviderKind: store.KindOpenAI, Name: "agnes-3.0-flash", UpstreamName: "agnes-3.0-flash"}
	body4 := map[string]any{"reasoning_effort": "high"}
	ApplyReasoningEffort(body4, unknown, &ChatInput{Options: map[string]any{"reasoning_effort": "high"}})
	if body4["reasoning_effort"] != "high" {
		t.Fatalf("未知模型应保持客户端原值透传，实际 %v", body4)
	}

	// 原生推理模型：不改写。
	r1 := store.Model{ProviderKind: store.KindOpenAI, Name: "deepseek-r1", UpstreamName: "deepseek-r1"}
	body5 := map[string]any{}
	ApplyReasoningEffort(body5, r1, &ChatInput{Options: map[string]any{"reasoning_effort": "low"}})
	if len(body5) != 0 {
		t.Fatalf("原生推理模型不应注入任何参数，实际 %v", body5)
	}
}

func TestApplyReasoningAnthropic(t *testing.T) {
	m := store.Model{ProviderKind: store.KindAnthropic, Name: "claude-sonnet-4-5", UpstreamName: "claude-sonnet-4-5"}
	body := map[string]any{"max_tokens": 8192, "temperature": 0.3, "top_p": 0.9}
	ApplyReasoningAnthropic(body, m, &ChatInput{Options: map[string]any{"reasoning_effort": "high"}}, 8192)
	th, _ := body["thinking"].(map[string]any)
	if th == nil || th["type"] != "enabled" {
		t.Fatalf("期望开启 thinking，实际 %v", body["thinking"])
	}
	// high=32768 必须被收口到 max_tokens 之下。
	budget, _ := th["budget_tokens"].(int)
	if budget <= 0 || budget >= 8192 {
		t.Fatalf("budget_tokens 必须 >0 且 < max_tokens，实际 %d", budget)
	}
	// 开启 thinking 时 temperature 只能不传或为 1。
	if _, ok := body["temperature"]; ok {
		t.Fatalf("开启 thinking 后不应保留 temperature=0.3")
	}
	if _, ok := body["top_p"]; ok {
		t.Fatalf("开启 thinking 后不应保留 top_p")
	}

	// 客户端明确关闭 → disabled。
	body2 := map[string]any{"max_tokens": 4096}
	ApplyReasoningAnthropic(body2, m, &ChatInput{Options: map[string]any{"reasoning_effort": "off"}}, 4096)
	th2, _ := body2["thinking"].(map[string]any)
	if th2 == nil || th2["type"] != "disabled" {
		t.Fatalf("off 期望 thinking.type=disabled，实际 %v", body2["thinking"])
	}

	// max_tokens 太小装不下预算：宁可不开启，也不能让请求 400。
	body3 := map[string]any{"max_tokens": 1024}
	ApplyReasoningAnthropic(body3, m, &ChatInput{Options: map[string]any{"reasoning_effort": "high"}}, 1024)
	if _, ok := body3["thinking"]; ok {
		t.Fatalf("预算收不进 max_tokens 时不应注入 thinking，实际 %v", body3["thinking"])
	}
}

func TestApplyReasoningGemini(t *testing.T) {
	m := store.Model{ProviderKind: store.KindGemini, Name: "gemini-2.5-flash", UpstreamName: "gemini-2.5-flash"}
	body := map[string]any{}
	ApplyReasoningGemini(body, m, &ChatInput{Options: map[string]any{"reasoning_effort": "medium"}})
	cfg, _ := body["generationConfig"].(map[string]any)
	if cfg == nil {
		t.Fatalf("期望写入 generationConfig，实际 %v", body)
	}
	tc, _ := cfg["thinkingConfig"].(map[string]any)
	if tc == nil {
		t.Fatalf("期望写入 thinkingConfig，实际 %v", cfg)
	}
	if tc["thinkingBudget"] != 8192 {
		t.Fatalf("medium 期望 8192，实际 %v", tc["thinkingBudget"])
	}
	if tc["includeThoughts"] != true {
		t.Fatalf("开启思考时应要求回传思考内容")
	}

	// 2.5-pro 无法关闭思考，off 时不能注入 0。
	pro := store.Model{ProviderKind: store.KindGemini, Name: "gemini-2.5-pro", UpstreamName: "gemini-2.5-pro"}
	body2 := map[string]any{}
	ApplyReasoningGemini(body2, pro, &ChatInput{Options: map[string]any{"reasoning_effort": "off"}})
	if cfg2, ok := body2["generationConfig"].(map[string]any); ok {
		if _, has := cfg2["thinkingConfig"]; has {
			t.Fatalf("pro 模型不应注入 thinkingBudget=0，实际 %v", cfg2)
		}
	}

	// 客户端直接给预算时以客户端为准。
	body3 := map[string]any{}
	ApplyReasoningGemini(body3, m, &ChatInput{Options: map[string]any{"thinking_budget": float64(1200)}})
	cfg3, _ := body3["generationConfig"].(map[string]any)
	tc3, _ := cfg3["thinkingConfig"].(map[string]any)
	if tc3 == nil || tc3["thinkingBudget"] != 1200 {
		t.Fatalf("期望沿用客户端预算 1200，实际 %v", tc3)
	}
}

// 面板配置的默认档位在客户端没指定时生效，并且非法档位会被收敛。
func TestEffectiveReasoningFromConfig(t *testing.T) {
	m := store.Model{ProviderKind: store.KindOpenAI, Name: "glm-4.6", UpstreamName: "glm-4.6"}
	m.Config.ReasoningDefault = "high"
	spec := ReasoningOf(m)
	level, _ := EffectiveReasoning(spec, ReasoningRequest{}, m.Config)
	if level != ReasoningHigh {
		t.Fatalf("期望采用面板默认档位 high，实际 %q", level)
	}

	// 客户端显式档位优先于面板默认。
	level2, _ := EffectiveReasoning(spec, ReasoningRequest{Level: ReasoningOff}, m.Config)
	if level2 != ReasoningOff {
		t.Fatalf("客户端 off 应覆盖面板默认，实际 %q", level2)
	}

	// 不支持集里的档位被收敛到最近的合法档位，而不是直接报错。
	o3 := store.Model{ProviderKind: store.KindOpenAI, Name: "o3-mini", UpstreamName: "o3-mini"}
	level3, _ := EffectiveReasoning(ReasoningOf(o3), ReasoningRequest{Level: ReasoningOff}, store.ModelConfig{})
	if level3 != ReasoningLow {
		t.Fatalf("o 系列不支持 off，应收敛到 low，实际 %q", level3)
	}
}

// TestReasoningAlwaysOnOverride 锁定「同模型名、不同上游账号、思考关不掉」的修正路径。
//
// 真实场景：本站 wb-u 与 deepseek-v4.1-flash 上游名都是 deepseek-v4.1-flash，
// 但走两个 WorkBuddy 渠道——前者不传参数也照样思考，后者默认就不思考。
// 识别只能看名字+协议，分不开这两种账号，所以必须允许面板声明「恒开」。
func TestReasoningAlwaysOnOverride(t *testing.T) {
	m := store.Model{ProviderKind: store.KindWorkBuddy, Name: "wb-u", UpstreamName: "deepseek-v4.1-flash"}
	// 未覆盖时会被识别成可调档（off 可用）——这正是误报的来源。
	if spec := ReasoningOf(m); !spec.Allows(ReasoningOff) {
		t.Fatalf("前置条件：自动识别应当误报 off 可用，实际 %v", spec.Levels)
	}

	m.Config.ReasoningAlwaysOn = true
	spec := ReasoningOf(m)
	if !spec.AlwaysOn {
		t.Fatalf("声明恒开后 AlwaysOn 应为真")
	}
	if spec.Allows(ReasoningOff) {
		t.Fatalf("恒开模型不得再承诺 off 档，实际 %v", spec.Levels)
	}
	if len(spec.Levels) == 0 || spec.Default == "" {
		t.Fatalf("恒开模型仍要有可展示的档位，实际 levels=%v default=%q", spec.Levels, spec.Default)
	}
	if spec.Default == ReasoningOff {
		t.Fatalf("默认档位不能落在已删除的 off 上")
	}

	// 恒开 + reasoning_effort 方言：不发任何参数，避免送进去一个上游可能拒绝的值。
	body := map[string]any{"model": "deepseek-v4.1-flash"}
	ApplyReasoningEffort(body, m, &ChatInput{Options: map[string]any{"reasoning_effort": "off"}})
	if len(body) != 1 {
		t.Fatalf("恒开模型不应注入思考参数，实际 %v", body)
	}

	// 只声明恒开、不给档位时：保留自动识别出的档位，仅去掉 off。
	// 语义上「恒开」纠正的是「关不掉」，不是「档位无效」——真要收紧档位，
	// 同时填 reasoning_levels 即可。
	only := store.Model{ProviderKind: store.KindWorkBuddy, Name: "wb-x", UpstreamName: "deepseek-v4.1-flash"}
	only.Config.ReasoningAlwaysOn = true
	got := ReasoningOf(only)
	if got.Allows(ReasoningOff) {
		t.Fatalf("恒开不得保留 off，实际 %v", got.Levels)
	}
	if !got.Allows(ReasoningHigh) {
		t.Fatalf("恒开应保留其余档位，实际 %v", got.Levels)
	}
	if got.Default == ReasoningOff {
		t.Fatalf("默认档位不能落在已删除的 off 上，实际 %q", got.Default)
	}
}

func TestLowerReasoningLevel(t *testing.T) {
	three := ReasoningSpec{
		Supported: true, Dialect: DialectEffort,
		Levels: []string{ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningMedium,
	}
	cases := []struct{ in, want, note string }{
		{ReasoningHigh, ReasoningMedium, "high 降到 medium"},
		{ReasoningMedium, ReasoningLow, "medium 降到 low"},
		{ReasoningLow, "", "low 已经到底"},
		{ReasoningOff, "", "off 不在支持集且比 low 还低"},
		{"", "", "空档位"},
		{" nonsense ", "", "无法识别的档位"},
	}
	for _, c := range cases {
		if got := LowerReasoningLevel(three, c.in); got != c.want {
			t.Errorf("%s：LowerReasoningLevel(%q) = %q，期望 %q", c.note, c.in, got, c.want)
		}
	}

	// 恒开模型只有一档，没有降档空间——调用方据此跳过重试。
	alwaysOn := ReasoningSpec{Supported: true, AlwaysOn: true, Levels: []string{ReasoningHigh}, Default: ReasoningHigh}
	if got := LowerReasoningLevel(alwaysOn, ReasoningHigh); got != "" {
		t.Errorf("恒开模型不该有降档空间，实际 %q", got)
	}
	// 不支持的模型同样没有。
	if got := LowerReasoningLevel(UnsupportedReasoning(), ReasoningHigh); got != "" {
		t.Errorf("不支持的模型不该有降档，实际 %q", got)
	}
	// 支持集里跳过中间档时，应落到「严格更低」的最高档，而不是乱跳。
	sparse := ReasoningSpec{Supported: true, Levels: []string{ReasoningMinimal, ReasoningHigh}, Default: ReasoningHigh}
	if got := LowerReasoningLevel(sparse, ReasoningHigh); got != ReasoningMinimal {
		t.Errorf("稀疏支持集应从 high 降到 minimal，实际 %q", got)
	}
}
