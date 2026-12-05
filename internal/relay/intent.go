package relay

// 意图路由：用一个小模型读每轮的新消息，从配置的规则里挑一个对外模型。
//
// 与 auto 的关系：auto 按「输入长度/关键词」猜档位，意图路由按「这句话想干什么」选模型。
// 意图路由选出的目标仍可以是 auto，此时再由 auto 做一轮档位选择，两者可以叠加。
//
// 失败策略一律是安全回退：判定模型报错、输出不认识、目标模型不可用 → 回退到默认模型，
// 绝不因为路由层的问题让用户的请求失败。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// IntentModelName 是内置的意图路由模型名。
const IntentModelName = "intent"

// IntentSettingKey 是配置在 settings 表里的键（值为 IntentConfig 的 JSON）。
const IntentSettingKey = "intent_router_config"

const (
	intentDefaultPrompt = `你是一个模型路由器。根据用户最后一句话，从候选规则里选出最匹配的一条，只输出这条规则的名字，不要解释、不要加标点。如果没有任何规则匹配，输出 default。`
	intentDefaultChars  = 1200
	intentMaxRules      = 24
)

// IntentRule 是一条「意图 → 模型」映射。
// Model 可以是具体对外模型名、auto，或留空并用 Tier 指定档位（此时经 auto 选该档模型）。
type IntentRule struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Model       string `json:"model"`
	Tier        string `json:"tier,omitempty"`
}

// IntentConfig 是意图路由的持久化配置。
type IntentConfig struct {
	Enabled      bool         `json:"enabled"`
	JudgeModel   string       `json:"judge_model"`
	DefaultModel string       `json:"default_model"`
	Rules        []IntentRule `json:"rules"`
	Prompt       string       `json:"prompt"`
	MaxChars     int          `json:"max_chars"`
}

// DefaultIntentConfig 返回开箱即用的默认配置（默认关闭，需面板显式启用）。
func DefaultIntentConfig() IntentConfig {
	return IntentConfig{
		Enabled:      false,
		JudgeModel:   AutoModelName,
		DefaultModel: AutoModelName,
		Rules:        []IntentRule{},
		Prompt:       intentDefaultPrompt,
		MaxChars:     intentDefaultChars,
	}
}

// LoadIntentConfig 读取配置；空库/坏 JSON 都回落到默认配置，不让面板 500。
func LoadIntentConfig(st *store.Store) IntentConfig {
	cfg := DefaultIntentConfig()
	if st == nil {
		return cfg
	}
	raw := strings.TrimSpace(st.GetSetting(IntentSettingKey, ""))
	if raw == "" || raw == "null" {
		return cfg
	}
	var saved IntentConfig
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return cfg
	}
	if saved.JudgeModel != "" {
		cfg.JudgeModel = saved.JudgeModel
	}
	if saved.DefaultModel != "" {
		cfg.DefaultModel = saved.DefaultModel
	}
	if strings.TrimSpace(saved.Prompt) != "" {
		cfg.Prompt = saved.Prompt
	}
	if saved.MaxChars > 0 {
		cfg.MaxChars = saved.MaxChars
	}
	cfg.Enabled = saved.Enabled
	if saved.Rules != nil {
		cfg.Rules = saved.Rules
	}
	return cfg
}

// SaveIntentConfig 校验并保存配置。
func SaveIntentConfig(st *store.Store, cfg IntentConfig) error {
	if len(cfg.Rules) > intentMaxRules {
		return fmt.Errorf("规则最多 %d 条", intentMaxRules)
	}
	seen := map[string]bool{}
	validTargets := map[string]bool{}
	models, err := st.ListModels()
	if err != nil {
		return err
	}
	for _, m := range models {
		validTargets[strings.ToLower(m.Name)] = m.Capability == store.CapChat
	}
	validTargets[strings.ToLower(AutoModelName)] = true

	validate := func(name, target string) error {
		t := strings.TrimSpace(target)
		if t == "" {
			return fmt.Errorf("%s 不能为空", name)
		}
		if lower := strings.ToLower(t); lower == IntentModelName {
			return fmt.Errorf("%s 不能是 intent 本身，会形成递归", name)
		}
		if !validTargets[strings.ToLower(t)] {
			return fmt.Errorf("%s「%s」不存在或不是对话模型", name, t)
		}
		return nil
	}
	if err := validate("判定模型", cfg.JudgeModel); err != nil {
		return err
	}
	if err := validate("默认模型", cfg.DefaultModel); err != nil {
		return err
	}
	for _, r := range cfg.Rules {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			return errors.New("规则名不能为空")
		}
		if seen[strings.ToLower(name)] {
			return fmt.Errorf("规则名重复：%s", name)
		}
		seen[strings.ToLower(name)] = true
		if strings.TrimSpace(r.Model) != "" {
			if err := validate("规则「"+name+"」的目标模型", r.Model); err != nil {
				return err
			}
		} else if r.Tier != store.TierLight && r.Tier != store.TierStandard && r.Tier != store.TierPro {
			return fmt.Errorf("规则「%s」必须填写目标模型或档位（light/standard/pro）", name)
		}
	}
	if cfg.MaxChars <= 0 {
		cfg.MaxChars = intentDefaultChars
	}
	if cfg.MaxChars > 8000 {
		cfg.MaxChars = 8000
	}
	if strings.TrimSpace(cfg.Prompt) == "" {
		cfg.Prompt = intentDefaultPrompt
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return st.SetSetting(IntentSettingKey, string(b))
}

// IntentDecision 是一次意图判定的结果。
type IntentDecision struct {
	Model      string `json:"model"`
	Rule       string `json:"rule"`
	Reason     string `json:"reason"`
	JudgeModel string `json:"judge_model"`
	JudgeUsage Usage  `json:"judge_usage"`
}

// ResolveIntent 用判定模型为新消息选一个目标模型。
func (e *Engine) ResolveIntent(ctx context.Context, in *ChatInput) (IntentDecision, error) {
	decision := IntentDecision{}
	if in == nil {
		return decision, errors.New("空请求")
	}
	cfg := LoadIntentConfig(e.st)
	if !cfg.Enabled {
		return decision, errors.New("意图路由未启用（面板「设置 → 意图路由」打开）")
	}

	newMessage := latestUserText(in, cfg.MaxChars)
	if newMessage == "" {
		return decision, errors.New("没有可判定的用户消息")
	}

	// 候选清单：规则名 + 用途描述 + 目标。判定模型只需回一个名字。
	var b strings.Builder
	b.WriteString("候选规则：\n")
	for _, r := range cfg.Rules {
		target := strings.TrimSpace(r.Model)
		if target == "" {
			target = "auto/" + r.Tier
		}
		fmt.Fprintf(&b, "- %s：%s（目标 %s）\n", r.Name, r.Description, target)
	}
	b.WriteString("- default：不匹配上面任何规则\n")
	fmt.Fprintf(&b, "\n用户最后一句话：\n%s", newMessage)

	judgeIn := &ChatInput{
		Model: cfg.JudgeModel,
		Raw:   map[string]any{"model": cfg.JudgeModel},
		Options: map[string]any{
			"temperature": 0,
			"max_tokens":  64,
		},
		Messages: []ChatMessage{
			{Role: "system", Content: cfg.Prompt},
			{Role: "user", Content: b.String()},
		},
	}

	judgeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	var out *ChatOutput
	var err error
	if cfg.JudgeModel == AutoModelName {
		out, _, _, _, err = e.ChatAuto(judgeCtx, judgeIn, nil, nil)
	} else {
		var m store.Model
		var ps []store.Provider
		m, ps, err = e.ResolveAll(cfg.JudgeModel)
		if err == nil {
			out, _, err = e.Chat(judgeCtx, m, ps, judgeIn, nil)
		}
	}
	if err != nil {
		// 判定失败按默认模型回退，并把原因写进决策供调试台查看。
		decision.Model = cfg.DefaultModel
		decision.Rule = "default"
		decision.Reason = "判定模型失败，回退默认：" + err.Error()
		decision.JudgeModel = cfg.JudgeModel
		return decision, nil
	}
	decision.JudgeModel = cfg.JudgeModel
	decision.JudgeUsage = out.Usage

	answer := strings.TrimSpace(out.Content)
	answer = strings.Trim(answer, "`\"' \n\r\t")
	// 有些模型会回一整句「我选择 xxx」，取最后一段像规则名的内容。
	if strings.Contains(answer, "\n") {
		lines := strings.Split(answer, "\n")
		answer = strings.TrimSpace(lines[len(lines)-1])
	}
	answer = strings.Trim(answer, "`\"' \n\r\t")

	rule := findIntentRule(cfg.Rules, answer)
	if rule != nil {
		target := strings.TrimSpace(rule.Model)
		if target == "" {
			target = pickTierModel(e, in, rule.Tier)
		}
		decision.Model = target
		decision.Rule = rule.Name
		decision.Reason = "命中规则「" + rule.Name + "」"
		return decision, nil
	}
	// 判定模型也可能直接回一个模型名/档位。
	if _, ok := validModelTarget(e.st, answer); ok {
		decision.Model = answer
		decision.Rule = "direct"
		decision.Reason = "判定模型直接指定模型 " + answer
		return decision, nil
	}
	if answer == store.TierLight || answer == store.TierStandard || answer == store.TierPro {
		decision.Model = pickTierModel(e, in, answer)
		decision.Rule = "tier"
		decision.Reason = "判定模型指定档位 " + answer
		return decision, nil
	}

	decision.Model = cfg.DefaultModel
	decision.Rule = "default"
	decision.Reason = "未匹配规则，回退默认模型"
	return decision, nil
}

// findIntentRule 按规则名匹配判定结果（不区分大小写、忽略空白）。
func findIntentRule(rules []IntentRule, answer string) *IntentRule {
	norm := strings.ToLower(strings.Join(strings.Fields(answer), ""))
	for i := range rules {
		if norm == strings.ToLower(strings.Join(strings.Fields(rules[i].Name), "")) {
			return &rules[i]
		}
	}
	return nil
}

// validModelTarget 判断字符串是否是可用对话模型（含 auto）。
func validModelTarget(st *store.Store, name string) (store.Model, bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, IntentModelName) {
		return store.Model{}, false
	}
	if strings.EqualFold(name, AutoModelName) {
		return store.Model{}, true
	}
	m, err := st.GetModelByName(name)
	if err != nil || m.Capability != store.CapChat || !m.Enabled {
		return store.Model{}, false
	}
	return m, true
}

// pickTierModel 在 auto 候选里挑指定档位的第一个模型；找不到就退回第一个候选。
func pickTierModel(e *Engine, in *ChatInput, tier string) string {
	cs, _, err := e.PickAutoCandidates(in)
	if err != nil || len(cs) == 0 {
		return AutoModelName
	}
	for _, c := range cs {
		if c.Model.EffectiveTier() == tier {
			return c.Model.Name
		}
	}
	return cs[0].Model.Name
}

// latestUserText 取最后一条用户消息（跳过工具回执），并截断到指定字符数。
func latestUserText(in *ChatInput, maxChars int) string {
	if maxChars <= 0 {
		maxChars = intentDefaultChars
	}
	for i := len(in.Messages) - 1; i >= 0; i-- {
		m := in.Messages[i]
		if m.Role != "user" {
			continue
		}
		text := strings.TrimSpace(m.Content)
		if text == "" {
			var b strings.Builder
			for _, p := range m.Parts {
				if p.Type == "text" {
					b.WriteString(p.Text)
				}
			}
			text = strings.TrimSpace(b.String())
		}
		if text == "" {
			continue
		}
		r := []rune(text)
		if len(r) > maxChars {
			text = string(r[:maxChars]) + "…"
		}
		return text
	}
	return ""
}
