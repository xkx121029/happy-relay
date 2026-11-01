package relay

import (
	"regexp"
	"strconv"
	"strings"

	"happy-relay/internal/store"
)

// 本文件实现「思考等级」的识别与跨协议翻译。
//
// 背景：不同上游对「让模型想多久」的表达方式完全不同——
// OpenAI 系是 reasoning_effort（低/中/高档），Anthropic 是 thinking.budget_tokens
// （token 预算），Gemini 是 thinkingConfig.thinkingBudget，而智谱/混元的混合思考模型
// 只有一个开关（thinking.type = enabled/disabled）。
//
// 这里定义一个与上游无关的规范档位阶梯，把各家的表达统一成它；识别出目标上游属于
// 哪种方言后，再把档位翻译回该方言的真实参数。对外只暴露规范档位，客户端不需要知道
// 上游是谁。

// 规范档位。顺序即强弱，off 表示关闭思考。
const (
	ReasoningOff     = "off"
	ReasoningMinimal = "minimal"
	ReasoningLow     = "low"
	ReasoningMedium  = "medium"
	ReasoningHigh    = "high"
)

// ReasoningLadder 是规范档位阶梯（由弱到强）。
var ReasoningLadder = []string{ReasoningOff, ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh}

// 上游方言：决定档位翻译成什么形状的请求参数。
const (
	// DialectEffort 直接写 reasoning_effort: "<level>"，OpenAI o 系列 / GPT-5 / gpt-oss
	// 以及大多数 OpenAI 兼容中转都用这个。
	DialectEffort = "reasoning_effort"
	// DialectToggle 写 thinking: {"type": "enabled"|"disabled"}，只有开关没有档位，
	// 智谱 GLM-4.5+ 与腾讯混元 3/4 用这个。
	DialectToggle = "thinking_toggle"
	// DialectAnthropic 写 thinking: {"type":"enabled","budget_tokens":N}。
	DialectAnthropic = "anthropic_thinking"
	// DialectGemini 写 generationConfig.thinkingConfig.thinkingBudget。
	DialectGemini = "gemini_thinking"
)

// 档位精度：levels 表示上游真的能区分档位，toggle 表示上游只有开关，
// 中间档位会被降级成「开」。客户端据此决定要不要给用户展示细粒度选项。
const (
	GranularityLevels = "levels"
	GranularityToggle = "toggle"
)

// ReasoningSpec 描述一个模型对思考等级的支持情况。
type ReasoningSpec struct {
	Supported bool     `json:"supported"`
	Dialect   string   `json:"dialect,omitempty"`
	Levels    []string `json:"levels"`
	Default   string   `json:"default,omitempty"`
	// Granularity 是档位精度：levels | toggle。
	Granularity string `json:"granularity,omitempty"`
	// AlwaysOn 表示这是原生推理模型：思考恒开，既关不掉也调不了档。
	AlwaysOn bool `json:"always_on,omitempty"`
	// Source 是识别依据，面板上用来解释「为什么判定它支持思考」。
	Source string `json:"source,omitempty"`
}

// UnsupportedReasoning 是不支持思考时的空规格。
func UnsupportedReasoning() ReasoningSpec {
	return ReasoningSpec{Supported: false, Levels: []string{}}
}

// 档位归一：把各家别名映射到规范档位，认不出返回空串。
func normalizeReasoningLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ReasoningOff, "none", "disabled", "disable", "false", "no":
		return ReasoningOff
	case ReasoningMinimal, "min", "lowest", "tiny":
		return ReasoningMinimal
	case ReasoningLow, "l", "light":
		return ReasoningLow
	case ReasoningMedium, "mid", "middle", "normal", "default", "auto", "m":
		return ReasoningMedium
	case ReasoningHigh, "max", "maximum", "highest", "h", "xhigh", "extra-high", "heavy":
		return ReasoningHigh
	}
	return ""
}

// reasoningLevelRank 返回档位强弱序号，未知返回 -1。
func reasoningLevelRank(level string) int {
	for i, l := range ReasoningLadder {
		if l == level {
			return i
		}
	}
	return -1
}

// Allows 判断该模型是否接受这个档位。
func (s ReasoningSpec) Allows(level string) bool {
	if !s.Supported {
		return false
	}
	level = normalizeReasoningLevel(level)
	if level == "" {
		return false
	}
	for _, l := range s.Levels {
		if l == level {
			return true
		}
	}
	return false
}

// withoutLevel 返回去掉指定档位后的新切片，原切片不动。
func withoutLevel(levels []string, drop string) []string {
	out := make([]string, 0, len(levels))
	for _, l := range levels {
		if l != drop {
			out = append(out, l)
		}
	}
	return out
}

// reasoningRules 按上游模型名的家族特征识别思考能力，顺序即优先级。
//
// 规则来自实测（2026-10 在本站各渠道逐个试过参数反应），只收录确认可行的家族：
// 拿不准的一律留空，交给客户端的原生参数透传——凭空注入一个上游不认的参数
// 虽然多半被忽略，却会让客户端误以为档位生效了。
var reasoningRules = []struct {
	re   *regexp.Regexp
	spec ReasoningSpec
}{
	// 原生推理模型：思考恒开，没有开关也没有档位。
	{
		regexp.MustCompile(`(?i)(^|[/:._-])(deepseek-r1|deepseek-reasoner|qwq|kimi-k2-thinking|magistral)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningHigh}, Default: ReasoningHigh,
			Granularity: GranularityToggle, AlwaysOn: true,
			Source: "原生推理模型，思考恒开",
		},
	},
	// 名称里带 thinking / reasoning 的模型同样内建思考：
	// 例如 glm-4.1v-thinking-flash。这类模型实测对开关参数无反应，
	// 与其注入一个无效参数，不如如实告诉客户端「调不了」。
	{
		regexp.MustCompile(`(?i)thinking|reasoning`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningHigh}, Default: ReasoningHigh,
			Granularity: GranularityToggle, AlwaysOn: true,
			Source: "名称含 thinking/reasoning，思考内建",
		},
	},
	// OpenAI o 系列：可选低/中/高档，但关不掉。
	{
		regexp.MustCompile(`(?i)(^|[/:._-])o[134](-|$|\.)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningMedium,
			Granularity: GranularityLevels, Source: "OpenAI o 系列",
		},
	},
	// GPT-5 起支持 minimal 起步的四档。
	{
		regexp.MustCompile(`(?i)gpt-5`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningMedium,
			Granularity: GranularityLevels, Source: "GPT-5 系列",
		},
	},
	// gpt-oss 开放模型（NVIDIA NIM 等）支持三档。
	{
		regexp.MustCompile(`(?i)gpt-oss`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningMedium,
			Granularity: GranularityLevels, Source: "gpt-oss 系列",
		},
	},
	// DeepSeek V3/V4 的非推理版本：默认不思考，但认 reasoning_effort
	// （实测 low 能让它开始思考）。r1/reasoner 已被上面的规则拦走。
	{
		regexp.MustCompile(`(?i)deepseek-(v\d|chat|code|coder)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectEffort,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityLevels, Source: "DeepSeek V3/V4 认 reasoning_effort",
		},
	},
	// 智谱 GLM-4.5 及以上是混合思考模型，只有开关。
	// v 后缀（glm-4.6v）同样是混合思考。
	{
		regexp.MustCompile(`(?i)^(glm-)?(glm-)?(4\.5|4\.6|4\.7|5)([.\-v:]|$)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectToggle,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityToggle, Source: "智谱 GLM-4.5+ 混合思考",
		},
	},
	// 腾讯混元：实测本站 hy3 渠道的 thinking 开关被忽略、思考恒开，
	// 所以按恒开上报，不承诺可调。换官方端点并且确认可用时，可在面板手动覆盖。
	{
		regexp.MustCompile(`(?i)^(hy[3-9]|hunyuan)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectToggle,
			Levels: []string{ReasoningHigh}, Default: ReasoningHigh,
			Granularity: GranularityToggle, AlwaysOn: true,
			Source: "混元实测思考恒开，开关参数不生效",
		},
	},
	// Claude 3.7 起支持 extended thinking（token 预算）。
	{
		regexp.MustCompile(`(?i)claude`),
		ReasoningSpec{
			Supported: true, Dialect: DialectAnthropic,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityLevels, Source: "Claude extended thinking",
		},
	},
	// Gemini 2.5 起支持 thinkingBudget。
	{
		regexp.MustCompile(`(?i)gemini-(2\.5|3)`),
		ReasoningSpec{
			Supported: true, Dialect: DialectGemini,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityLevels, Source: "Gemini thinkingBudget",
		},
	},
}

// detectReasoning 按渠道类型与上游模型名识别思考能力。
//
// 两件事要分开判断：
//  1. 这个模型会不会思考 —— 由上游模型名决定（名称规则）；
//  2. 思考能不能调、怎么调 —— 由渠道类型决定。
//
// WorkBuddy 的结论来自实测（本站 11 个 wb 渠道各打了 3 次）：
//   - reasoning_effort 有效：deepseek-v4.1-flash 默认不思考，传 high 就开始思考；
//     传 off 会被上游拒绝（说明 off 不是合法取值，必须靠「删掉参数」表达关闭）；
//   - thinking 开关未验证，且这批模型的思考实际上恒开，所以对开关型方言
//     不做注入，直接如实上报「恒开」，避免注入一个可能被拒的参数。
func detectReasoning(kind, upstreamModel string) ReasoningSpec {
	name := strings.TrimSpace(upstreamModel)
	spec := detectReasoningByName(name)

	if kind == store.KindWorkBuddy {
		// 名字认不出会不会思考的模型，绝不臆造：这些渠道里同一批模型
		// 既有推理模型也有普通模型，一律标恒开会误导客户端。
		if !spec.Supported {
			return UnsupportedReasoning()
		}
		if spec.Dialect == DialectEffort {
			// reasoning_effort 已验证可用，保持可调。
			return spec
		}
		return ReasoningSpec{
			Supported: true, Dialect: spec.Dialect,
			Levels: []string{ReasoningHigh}, Default: ReasoningHigh,
			Granularity: GranularityToggle, AlwaysOn: true,
			Source: "WorkBuddy 官方流该族模型思考恒开，开关参数不可控",
		}
	}

	if spec.Supported {
		return spec
	}
	// 名称认不出时按协议兜底：Anthropic / Gemini 的对话模型普遍支持思考，
	// OpenAI 兼容层则什么都不能假定（同一协议下既有推理模型也有普通模型）。
	switch kind {
	case store.KindAnthropic:
		return ReasoningSpec{
			Supported: true, Dialect: DialectAnthropic,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityLevels, Source: "Anthropic 协议默认支持 thinking",
		}
	case store.KindGemini:
		return ReasoningSpec{
			Supported: true, Dialect: DialectGemini,
			Levels: []string{ReasoningOff, ReasoningLow, ReasoningMedium, ReasoningHigh}, Default: ReasoningOff,
			Granularity: GranularityLevels, Source: "Gemini 协议默认支持 thinkingBudget",
		}
	}
	return UnsupportedReasoning()
}

// detectReasoningByName 只看模型名判断家族，不看渠道类型。
func detectReasoningByName(name string) ReasoningSpec {
	if strings.TrimSpace(name) == "" {
		return UnsupportedReasoning()
	}
	for _, rule := range reasoningRules {
		if rule.re.MatchString(name) {
			return rule.spec
		}
	}
	return UnsupportedReasoning()
}

// 方言与渠道类型的强制绑定：协议决定了参数形状，不允许被名称规则改错。
func dialectFor(kind, detected string) string {
	switch kind {
	case store.KindAnthropic:
		return DialectAnthropic
	case store.KindGemini:
		return DialectGemini
	}
	return detected
}

// ReasoningOf 返回某个对外模型的思考能力。
// 识别顺序：渠道配置里的手动覆盖 → 名称/协议启发式。
func ReasoningOf(m store.Model) ReasoningSpec {
	spec := detectReasoning(m.ProviderKind, firstNonEmpty(m.UpstreamName, m.Name))

	// 面板上的手动覆盖优先：允许显式声明档位、方言与是否支持。
	if cfg := m.Config; len(cfg.ReasoningLevels) > 0 || cfg.ReasoningDialect != "" || cfg.ReasoningDisabled || cfg.ReasoningAlwaysOn {
		if cfg.ReasoningDisabled {
			return ReasoningSpec{Supported: false, Levels: []string{}, Source: "面板已关闭"}
		}
		levels := make([]string, 0, len(cfg.ReasoningLevels))
		for _, l := range cfg.ReasoningLevels {
			if v := normalizeReasoningLevel(l); v != "" {
				levels = append(levels, v)
			}
		}
		if len(levels) == 0 {
			levels = spec.Levels
		}
		spec.Supported = true
		spec.Levels = levels
		spec.Source = "面板手动配置"
		if cfg.ReasoningAlwaysOn {
			// 恒开：去掉 off，否则等于向客户端承诺一个做不到的档位。
			spec.AlwaysOn = true
			if kept := withoutLevel(spec.Levels, ReasoningOff); len(kept) > 0 {
				spec.Levels = kept
			} else {
				spec.Levels = []string{ReasoningHigh}
			}
		}
		if d := strings.TrimSpace(cfg.ReasoningDialect); d != "" {
			spec.Dialect = d
		}
		if def := normalizeReasoningLevel(cfg.ReasoningDefault); def != "" {
			spec.Default = def
		}
	}
	spec.Dialect = dialectFor(m.ProviderKind, spec.Dialect)
	if spec.Supported && spec.Default == "" {
		spec.Default = spec.Levels[0]
	}
	// 默认档位必须落在支持集里，否则客户端照着默认值发会被判非法。
	if spec.Default != "" && !spec.Allows(spec.Default) {
		spec.Default = spec.Levels[0]
	}
	return spec
}

// ReasoningRequest 是客户端在请求里表达的思考设置。
type ReasoningRequest struct {
	// Level 是归一后的规范档位，空表示客户端没有指定。
	Level string
	// Budget 是客户端直接给的 token 预算（Anthropic/Gemini 风格），0 表示没给。
	Budget int
}

// Expr 判断请求里是否带了思考设置。
func (r ReasoningRequest) Expr() bool { return r.Level != "" || r.Budget > 0 }

// ParseReasoningRequest 从请求体里解析客户端想要的思考档位，兼容多种写法：
//
//	reasoning_effort: "high"                      OpenAI Chat Completions
//	reasoning: {"effort": "high"}                 OpenAI Responses / OpenRouter
//	reasoning: "high"                             简写
//	thinking: {"type":"enabled","budget_tokens":N} Anthropic 原生
//	thinking: {"type":"disabled"}                 关闭
//	thinking_budget: N                            部分兼容层
//	enable_thinking: false                        阿里/部分兼容层
//
// 优先级：显式档位 > thinking 对象 > 预算 > 开关。
func ParseReasoningRequest(opts map[string]any) ReasoningRequest {
	var out ReasoningRequest
	if v, ok := opts["reasoning_effort"]; ok {
		if s, ok := v.(string); ok {
			out.Level = normalizeReasoningLevel(s)
		}
	}
	if out.Level == "" {
		switch raw := opts["reasoning"].(type) {
		case string:
			out.Level = normalizeReasoningLevel(raw)
		case map[string]any:
			if s, ok := raw["effort"].(string); ok {
				out.Level = normalizeReasoningLevel(s)
			}
			if b := toTokenCount(raw["max_tokens"]); b > 0 && out.Budget == 0 {
				out.Budget = b
			}
			if enabled, ok := raw["enabled"].(bool); ok && !enabled {
				out.Level = ReasoningOff
			}
		}
	}
	if raw, ok := opts["thinking"].(map[string]any); ok {
		if s, ok := raw["type"].(string); ok && out.Level == "" {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "disabled", "disable", "off", "none":
				out.Level = ReasoningOff
			case "enabled", "enable", "on", "auto":
				// 只说了开，没说档位：交给模型默认档位决定。
				out.Level = ""
			}
		}
		if b := toTokenCount(raw["budget_tokens"]); b > 0 && out.Budget == 0 {
			out.Budget = b
		}
		if b := toTokenCount(raw["budget"]); b > 0 && out.Budget == 0 {
			out.Budget = b
		}
	}
	if b := toTokenCount(opts["thinking_budget"]); b > 0 && out.Budget == 0 {
		out.Budget = b
	}
	if out.Level == "" {
		if v, ok := opts["enable_thinking"].(bool); ok && !v {
			out.Level = ReasoningOff
		}
	}
	return out
}

// EffectiveReasoning 决定本次请求最终生效的档位与预算。
// 优先级：客户端显式档位 > 模型配置的默认档位 > 识别出的默认档位。
func EffectiveReasoning(spec ReasoningSpec, req ReasoningRequest, cfg store.ModelConfig) (level string, budget int) {
	if !spec.Supported {
		return "", 0
	}
	if req.Budget > 0 && req.Level == "" {
		// 客户端只给了预算没给档位：按预算大小反推一个档位，保证日志与口径统一。
		return levelFromBudget(req.Budget), req.Budget
	}
	level = req.Level
	if level == "" {
		if def := normalizeReasoningLevel(cfg.ReasoningDefault); def != "" && spec.Allows(def) {
			level = def
		} else {
			level = spec.Default
		}
	}
	// 客户端给了支持集之外的档位时收敛到最近的合法档位，而不是直接报错——
	// 同一个秘钥可能在调多个模型，硬失败会让客户端整体不可用。
	level = clampLevel(spec, level)
	return level, req.Budget
}

// LowerReasoningLevel 返回比 level 低一档、且 spec 支持的档位；已经到底时返回空串。
//
// 用途：思考过程把 max_tokens 吃光、正文空手而归时，降一档思考重试，把预算还给正文。
// always_on 的模型 Levels 通常只有 high 一档，这里自然返回空串——那种模型关不掉思考，
// 重试也白搭，调用方据此跳过即可。
func LowerReasoningLevel(spec ReasoningSpec, level string) string {
	if !spec.Supported || len(spec.Levels) == 0 {
		return ""
	}
	want := reasoningLevelRank(level)
	if want < 0 {
		return ""
	}
	best, bestRank := "", -1
	for _, l := range spec.Levels {
		r := reasoningLevelRank(l)
		if r >= 0 && r < want && r > bestRank {
			best, bestRank = l, r
		}
	}
	return best
}

// clampLevel 把档位收敛到该模型支持的集合里。
func clampLevel(spec ReasoningSpec, level string) string {
	if level == "" {
		return spec.Default
	}
	if spec.Allows(level) {
		return level
	}
	if len(spec.Levels) == 0 {
		return ""
	}
	want := reasoningLevelRank(level)
	best, bestDiff := spec.Levels[0], 1<<30
	for _, l := range spec.Levels {
		diff := reasoningLevelRank(l) - want
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			best, bestDiff = l, diff
		}
	}
	return best
}

// levelFromBudget 把 token 预算折成规范档位，仅用于客户端只给预算的场景。
func levelFromBudget(budget int) string {
	switch {
	case budget <= 0:
		return ReasoningOff
	case budget < 2048:
		return ReasoningMinimal
	case budget < 8192:
		return ReasoningLow
	case budget < 24576:
		return ReasoningMedium
	}
	return ReasoningHigh
}

// anthropicThinkingBudget 把档位换成 Anthropic 的 budget_tokens。
// Anthropic 要求 1024 <= budget < max_tokens，所以必须按 max_tokens 收口，
// 收不下就干脆不注入（保持上游默认关闭），避免整条请求 400。
func anthropicThinkingBudget(level string, budget, maxTokens int) int {
	if level == ReasoningOff {
		return 0
	}
	if budget <= 0 {
		switch level {
		case ReasoningMinimal:
			budget = 1024
		case ReasoningLow:
			budget = 2048
		case ReasoningMedium:
			budget = 8192
		case ReasoningHigh:
			budget = 32768
		default:
			budget = 4096
		}
	}
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	limit := maxTokens - 256 // 留出正文空间，预算必须严格小于 max_tokens
	if limit < 1024 {
		return 0
	}
	if budget > limit {
		budget = limit
	}
	if budget < 1024 {
		budget = 1024
	}
	return budget
}

// geminiThinkingBudget 把档位换成 Gemini 的 thinkingBudget（token）。
// 返回 -2 表示不要注入（例如 2.5-pro 不支持关闭思考）。
func geminiThinkingBudget(level string, budget int, modelName string) int {
	if level == ReasoningOff {
		// Gemini 2.5 Pro 无法关闭思考，注入 0 会被上游拒绝。
		if strings.Contains(strings.ToLower(modelName), "pro") {
			return -2
		}
		return 0
	}
	if budget > 0 {
		return budget
	}
	switch level {
	case ReasoningMinimal:
		return 512
	case ReasoningLow:
		return 2048
	case ReasoningMedium:
		return 8192
	case ReasoningHigh:
		return 24576
	}
	return 0
}

// toTokenCount 把可能是数字、浮点或数字字符串的取值转成正整数 token 数。
func toTokenCount(v any) int {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int(n)
		}
	case int:
		if n > 0 {
			return n
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil && f > 0 {
			return int(f)
		}
	}
	return 0
}

// ---------- 方言注入 ----------

// toggleType 把档位折成开关型方言的 type 取值。
func toggleType(level string) string {
	if level == ReasoningOff {
		return "disabled"
	}
	return "enabled"
}

// effortValue 把档位折成 reasoning_effort 的取值。
func effortValue(level string) string {
	switch level {
	case ReasoningMinimal:
		return "minimal"
	case ReasoningLow:
		return "low"
	case ReasoningHigh:
		return "high"
	}
	return "medium"
}

// ApplyReasoningEffort 处理 OpenAI 兼容渠道的思考参数。
//
// 两种方言：
//   - reasoning_effort：OpenAI o 系列 / GPT-5 / gpt-oss，直接写档位；
//   - thinking 开关：智谱 GLM-4.5+、腾讯混元这类混合思考模型，只能开或关。
func ApplyReasoningEffort(body map[string]any, m store.Model, in *ChatInput) {
	spec := ReasoningOf(m)
	if !spec.Supported || spec.AlwaysOn {
		// 原生推理模型（r1 / qwq / thinking 系列）改档位没有意义，
		// 保持客户端原样透传，不动它的参数。
		return
	}
	level, _ := EffectiveReasoning(spec, ParseReasoningRequest(in.Options), m.Config)
	if level == "" {
		return
	}
	// 已经翻译过就不再让客户端原始字段透传，避免同一个意图被两种参数同时表达。
	delete(body, "reasoning")
	if spec.Dialect == DialectToggle {
		delete(body, "reasoning_effort")
		body["thinking"] = map[string]any{"type": toggleType(level)}
		return
	}
	delete(body, "thinking")
	if level == ReasoningOff {
		// OpenAI 没有「关闭」这个取值，去掉参数即回到上游默认。
		delete(body, "reasoning_effort")
		return
	}
	body["reasoning_effort"] = effortValue(level)
}

// ApplyReasoningAnthropic 把档位写成 Anthropic 的 extended thinking。
//
// 注意 Anthropic 的两条硬约束：budget_tokens 必须 >= 1024 且严格小于 max_tokens；
// 开启 thinking 时 temperature 只能不传或为 1，否则整个请求 400。
func ApplyReasoningAnthropic(body map[string]any, m store.Model, in *ChatInput, maxTokens int) {
	spec := ReasoningOf(m)
	if !spec.Supported || spec.AlwaysOn {
		return
	}
	req := ParseReasoningRequest(in.Options)
	level, budget := EffectiveReasoning(spec, req, m.Config)
	if level == "" {
		return
	}
	if level == ReasoningOff {
		// Claude 默认就不思考，客户端没明确要求时不必发 disabled。
		if req.Level == ReasoningOff {
			body["thinking"] = map[string]any{"type": "disabled"}
		}
		return
	}
	tokens := anthropicThinkingBudget(level, budget, maxTokens)
	if tokens <= 0 {
		// 预算收不进 max_tokens 的窗口，宁可不开启也不要让整条请求失败。
		return
	}
	body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": tokens}
	// thinking 开启时 temperature 只能是 1，客户端传了别的值会让上游直接报错。
	if t, ok := body["temperature"]; ok {
		if f, isNum := t.(float64); !isNum || f != 1 {
			delete(body, "temperature")
		}
	}
	delete(body, "top_p")
}

// ApplyReasoningGemini 把档位写成 Gemini 的 thinkingConfig。
func ApplyReasoningGemini(body map[string]any, m store.Model, in *ChatInput) {
	spec := ReasoningOf(m)
	if !spec.Supported || spec.AlwaysOn {
		return
	}
	level, budget := EffectiveReasoning(spec, ParseReasoningRequest(in.Options), m.Config)
	if level == "" {
		return
	}
	tokens := geminiThinkingBudget(level, budget, firstNonEmpty(m.UpstreamName, m.Name))
	if tokens < 0 {
		// 例如 Gemini 2.5 Pro 无法关闭思考，此时不注入，交给上游默认。
		return
	}
	cfg, _ := body["generationConfig"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
		body["generationConfig"] = cfg
	}
	thinking := map[string]any{"thinkingBudget": tokens}
	if level != ReasoningOff {
		thinking["includeThoughts"] = true
	}
	cfg["thinkingConfig"] = thinking
}
