package api

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"happy-relay/internal/config"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// newTestServer 用内存 store + 无网络引擎构造最小 Server，专门测不依赖上游的纯逻辑。
func newTestServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存 store 失败：%v", err)
	}
	eng := relay.NewEngine(st, 3, 60, 30)
	return &Server{st: st, eng: eng, cfg: &config.Config{}}
}

// TestApplyAgentSettings 验证协议合一的核心：声明式 settings 字典能热生效到 store。
func TestApplyAgentSettings(t *testing.T) {
	s := newTestServer(t)

	step := s.applyAgentSettings(map[string]any{"probe_interval": float64(90), "compact": "off"})
	if !step.OK {
		t.Fatalf("applyAgentSettings 失败：%s", step.Error)
	}
	if step.Action != "save_settings" {
		t.Fatalf("期望 action=save_settings，实际 %q", step.Action)
	}
	if got := s.st.GetSetting("probe_interval", ""); got != "90" {
		t.Fatalf("probe_interval 未生效，got %q", got)
	}
	if got := s.st.GetSetting("compact", ""); got != "off" {
		t.Fatalf("compact 未生效，got %q", got)
	}
}

// TestApplyAgentSettingsEmpty 空 settings 应标记失败，不静默跳过。
func TestApplyAgentSettingsEmpty(t *testing.T) {
	s := newTestServer(t)
	step := s.applyAgentSettings(map[string]any{})
	if step.OK {
		t.Fatalf("空 settings 不应成功")
	}
}

// TestAgentTurnSettingsParsed 验证模型返回的 JSON 里 settings 字段可被正确反序列化，
// 这是「协议合一」能被后端消费的前提。
func TestAgentTurnSettingsParsed(t *testing.T) {
	var turn agentTurn
	raw := `{"reply":"已改好","settings":{"probe_interval":90,"compact":"off"}}`
	if err := json.Unmarshal([]byte(raw), &turn); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if turn.Reply != "已改好" {
		t.Fatalf("reply 解析错误：%q", turn.Reply)
	}
	if len(turn.Settings) != 2 {
		t.Fatalf("settings 长度应为 2，实际 %d", len(turn.Settings))
	}
	if v, _ := turn.Settings["probe_interval"].(float64); v != 90 {
		t.Fatalf("probe_interval 应为 90，实际 %v", turn.Settings["probe_interval"])
	}
}

// TestAgentStepDetailCarriesFullJSON 验证工具步骤的 Detail 字段携带未截断的完整 JSON，
// summary 仍保留带前缀的截断预览——前端「详情」展开依赖该字段。
func TestAgentStepDetailCarriesFullJSON(t *testing.T) {
	s := newTestServer(t)
	prov, err := s.st.SaveProvider(store.Provider{Name: "p-test", Kind: "openai", BaseURLs: []string{"https://example.invalid/v1"}, Enabled: true})
	if err != nil {
		t.Fatalf("保存测试渠道失败：%v", err)
	}
	if _, err := s.st.SaveModel(store.Model{
		Name:       "m1",
		Capability: "text",
		Enabled:    true,
		Inputs:     []store.ModelInput{{ProviderID: prov.ID, UpstreamName: "up-1"}},
	}); err != nil {
		t.Fatalf("保存测试模型失败：%v", err)
	}
	step := s.agentExec("list_models", nil)
	if !step.OK {
		t.Fatalf("list_models 失败：%s", step.Error)
	}
	if step.Detail == "" {
		t.Fatal("Detail 不应为空（前端需要完整 JSON）")
	}
	all, err := s.st.ListModels()
	if err != nil {
		t.Fatalf("ListModels 失败：%v", err)
	}
	full, _ := json.Marshal(all)
	if step.Detail != string(full) {
		t.Fatalf("Detail 应为未截断的完整 JSON：got %q want %q", step.Detail, string(full))
	}
	if !json.Valid([]byte(step.Detail)) {
		t.Fatal("Detail 不是合法 JSON")
	}
	if !strings.HasPrefix(step.Summary, "共 ") {
		t.Fatalf("Summary 应保留人类可读预览，实际 %q", step.Summary)
	}
}

// TestCompactAgentHistory 裁剪保留 system 头与最近若干条，并追加裁剪说明；短历史原样返回。
func TestCompactAgentHistory(t *testing.T) {
	short := []relay.ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "hi"}}
	if got := compactAgentHistory(short, 12); len(got) != 2 {
		t.Fatalf("短历史不应裁剪：got %d 条", len(got))
	}
	hist := []relay.ChatMessage{{Role: "system", Content: "sys"}}
	for i := 0; i < 40; i++ {
		hist = append(hist, relay.ChatMessage{Role: "user", Content: fmt.Sprintf("m%d", i)})
	}
	got := compactAgentHistory(hist, 12)
	if got[0].Content != "sys" {
		t.Fatal("裁剪后必须保留 system 首条")
	}
	if len(got) != 14 { // 1 + 12 + 1 说明
		t.Fatalf("裁剪后应为 14 条：got %d", len(got))
	}
	if !strings.Contains(got[len(got)-1].Content, "已裁剪") {
		t.Fatal("末尾应附裁剪说明")
	}
	if got[1].Content != "m28" {
		t.Fatalf("最近 12 条应为 m28..m39，首条 %q", got[1].Content)
	}
}

// TestCtxOverflowRe 上下文长度类错误识别（各家措辞）。
func TestCtxOverflowRe(t *testing.T) {
	hits := []string{
		"This model's maximum context length is 8192 tokens",
		"context_length_exceeded",
		"prompt is too long: 200000 tokens > 8192 maximum",
		"输入的上下文长度超出限制",
		"请求体过长",
	}
	for _, s := range hits {
		if !ctxOverflowRe.MatchString(s) {
			t.Fatalf("应命中上下文超限：%q", s)
		}
	}
	misses := []string{"connection refused", "401 unauthorized", "rate limit exceeded"}
	for _, s := range misses {
		if ctxOverflowRe.MatchString(s) {
			t.Fatalf("不应命中上下文超限：%q", s)
		}
	}
}

// TestSanitizeJSONControlChars 字符串内的裸换行/Tab 被转义，结构空白原样保留。
func TestSanitizeJSONControlChars(t *testing.T) {
	bad := "{\n  \"think\": \"第一行\n第二行\t制表\",\n  \"action\": \"list_models\"\n}"
	fixed := sanitizeJSONControlChars(bad)
	var turn agentTurn
	if err := json.Unmarshal([]byte(fixed), &turn); err != nil {
		t.Fatalf("消毒后应可解析：%v", err)
	}
	if turn.Action != "list_models" {
		t.Fatalf("action 应保留：%q", turn.Action)
	}
	if !strings.Contains(turn.Think, "第二行") {
		t.Fatalf("think 内容应完整：%q", turn.Think)
	}
}

// TestReplyNudge 预告式回复与漏 ask 卡的纠偏判定。
func TestReplyNudge(t *testing.T) {
	if n := replyNudge(agentTurn{Reply: "已收到密钥，正在探测该上游服务的模型清单。"}, 0, false, true); n == "" {
		t.Fatal("预告式回复应触发纠偏")
	}
	if n := replyNudge(agentTurn{Reply: "请勾选要接入的模型。"}, 0, false, true); n == "" {
		t.Fatal("要求选择但无 ask 应触发纠偏")
	}
	if n := replyNudge(agentTurn{Reply: "接入完成，共创建 2 个模型。", Ask: &agentAsk{Kind: "choice"}}, 3, true, true); n != "" {
		t.Fatal("正常完成回复不应纠偏")
	}
	if n := replyNudge(agentTurn{Reply: "请勾选要接入的模型。", Ask: &agentAsk{Kind: "choice", Options: []string{"a"}}}, 0, false, true); n != "" {
		t.Fatal("已带 ask 卡的选择请求不应纠偏")
	}
}

// TestReplyNudgeDoneClaim 声称创建/接入完成但没调过写入工具应触发纠偏；动过手则放行。
func TestReplyNudgeDoneClaim(t *testing.T) {
	if n := replyNudge(agentTurn{Reply: "接入完成，渠道与模型都已创建。"}, 3, false, true); n == "" {
		t.Fatal("声称完成但零写入工具应触发纠偏")
	}
	if n := replyNudge(agentTurn{Reply: "渠道「X」已创建。"}, 1, true, true); n != "" {
		t.Fatal("已实际写入的完成汇报不应纠偏")
	}
}

// TestReplyNudgeFailClaim 声称保存失败但零工具调用应触发纠偏；有工具轨迹则放行。
func TestReplyNudgeFailClaim(t *testing.T) {
	if n := replyNudge(agentTurn{Reply: "模型保存失败（GLM-4.7-Flash）：模型库中尚未包含。"}, 0, false, true); n == "" {
		t.Fatal("零工具调用却声称失败应触发纠偏")
	}
	if n := replyNudge(agentTurn{Reply: "模型保存失败：名称重复。"}, 2, false, true); n != "" {
		t.Fatal("已有工具轨迹的失败汇报不应纠偏")
	}
}

// TestRepairAsk 引导卡兜底：模型不给卡时按上下文补卡，给了错的选项时以探测清单为准。
func TestRepairAsk(t *testing.T) {
	s := &Server{}
	// 接入流程中的历史：用户给过上游地址。
	flow := []relay.ChatMessage{{Role: "user", Content: "帮我接入 https://api.example.com/v1"}}
	// 无关的闲聊历史：只是提到过 API key，没有任何接入意图。
	chat := []relay.ChatMessage{{Role: "user", Content: "API key 一般怎么配比较好？"}}

	// 1. 索要秘钥但没给卡 → 补 secret 卡
	if a := s.repairAsk(nil, "请把该服务的 API 秘钥粘贴给我", nil, false, false, false, flow); a == nil || a.Kind != "secret" {
		t.Fatalf("索要秘钥时应补 secret 卡，实际 %+v", a)
	}
	// 1b. 只是提到秘钥、且不在接入流程里 → 不补卡（这正是"总是弹秘钥框"的根因）
	for _, r := range []string{
		"这个服务需要 API key 才能调用，你可以在它后台生成。",
		"我这边看不到你的 token，需要你自己在设置里配置。",
		"密钥保存在 Meta 里，不会下发到前端。",
	} {
		if a := s.repairAsk(nil, r, nil, false, false, false, chat); a != nil {
			t.Fatalf("闲聊提到秘钥不应补卡，reply=%q 实际 %+v", r, a)
		}
	}
	// 1c. 否定语境即便在接入流程里也不该补卡
	if a := s.repairAsk(nil, "这个渠道不需要秘钥，直接保存即可。", nil, false, false, false, flow); a != nil {
		t.Fatalf("明确说不需要秘钥时不应补卡，实际 %+v", a)
	}
	// 2. 刚交完秘钥、探测有清单、模型让用户选却没给卡 → 补 multi choice 卡
	models := []string{"gpt-4o", "gpt-4o-mini"}
	if a := s.repairAsk(nil, "探测成功，请选择要接入的模型", models, true, true, false, flow); a == nil || a.Kind != "choice" || !a.Multi || len(a.Options) != 2 {
		t.Fatalf("应补 multi choice 卡，实际 %+v", a)
	}
	// 3. 模型给了选项但与探测清单不符 → 以清单为准纠正
	bad := &agentAsk{Kind: "choice", Options: []string{"凭空捏造的模型"}}
	a := s.repairAsk(bad, "", models, true, true, false, flow)
	if a == nil || len(a.Options) != 2 || a.Options[0] != "gpt-4o" {
		t.Fatalf("选项应被探测清单纠正，实际 %+v", a)
	}
	// 4. 已有可用卡 → 原样保留，不干预
	good := &agentAsk{Kind: "choice", Options: models}
	if a := s.repairAsk(good, "", models, true, true, false, flow); a != good {
		t.Fatal("已正确的卡不应被改动")
	}
	// 5. 无关回复 → 不补卡
	if a := s.repairAsk(nil, "已全部完成", nil, false, true, false, flow); a != nil {
		t.Fatalf("无关回复不应补卡，实际 %+v", a)
	}
	// 6. 退化回复（空/只有引号）且处于接入流程 → 补卡，别把用户卡死
	if a := s.repairAsk(nil, `""`, nil, false, true, false, flow); a == nil || a.Kind != "secret" {
		t.Fatalf("退化回复应补 secret 卡，实际 %+v", a)
	}
	if a := s.repairAsk(nil, "。", models, true, true, false, flow); a == nil || a.Kind != "choice" {
		t.Fatalf("退化回复 + 已有清单应补 choice 卡，实际 %+v", a)
	}
	// 7. 非标准 kind 归一化：模型写 select/input 时也要能渲染
	for _, raw := range []string{"select", "choice_list", "input", "多选"} {
		q := &agentAsk{Kind: raw, Options: []string{"x"}}
		if a := s.repairAsk(q, "", nil, false, false, false, flow); a == nil || (a.Kind != "secret" && a.Kind != "choice") {
			t.Fatalf("kind=%s 应被归一化，实际 %+v", raw, a)
		}
	}
	// 8. 没有探测清单却给「模型清单形状」的选项 → 一定是编造的，改成要秘钥
	fake := &agentAsk{Kind: "choice", Multi: true, Options: []string{"deepseek-chat", "glm-4.7"}}
	if a := s.repairAsk(fake, "请勾选模型", nil, false, false, false, flow); a == nil || a.Kind != "secret" {
		t.Fatalf("无探测清单的模型选项卡应改为秘钥卡，实际 %+v", a)
	}
	// 8b. 业务性质的选择卡（选方案、要不要继续）必须原样保留：
	// 早期版本会把它无条件改成秘钥卡，表现为「一直在要 API 密钥」。
	biz := &agentAsk{Kind: "choice", Label: "怎么处理这些重复模型？", Options: []string{
		"方案1：只做同模型聚合，不新建",
		"方案2：每个上游各建一个，再聚合",
	}}
	if a := s.repairAsk(biz, "你想怎么处理？", nil, false, false, false, flow); a != biz {
		t.Fatalf("业务选择卡不应被改成秘钥卡，实际 %+v", a)
	}
	// 8c. 同上的英文形态（A/B 选项）
	bizEN := &agentAsk{Kind: "choice", Options: []string{"Option A: merge in place", "Option B: create new"}}
	if a := s.repairAsk(bizEN, "which one?", nil, false, false, false, flow); a != bizEN {
		t.Fatalf("英文业务选项不应被改动，实际 %+v", a)
	}
	// 9. 已经动过手且汇报完成 → 终局答复，不该再挂引导卡
	if a := s.repairAsk(nil, "✅ 接入完成！", models, false, true, true, flow); a != nil {
		t.Fatalf("完成汇报后不应补卡，实际 %+v", a)
	}
}

// TestProbeModelIDsFromHistory 能从历史工具结果里回捞探测到的模型清单。
func TestProbeModelIDsFromHistory(t *testing.T) {
	detail, _ := json.Marshal(probeResult{Models: []probeModel{
		{ID: "gpt-4o", Capability: "chat"},
		{ID: "gpt-4o", Capability: "chat"},
		{ID: "gpt-4o-mini", Capability: "chat"},
	}})
	history := []relay.ChatMessage{
		{Role: "user", Content: `我要接入 ` + "https://api.example.com/v1"},
		{Role: "assistant", Content: `{"action":"probe_upstream","params":{"base_url":"https://api.example.com/v1","api_key":"sk-x"}}`},
		{Role: "user", Content: `[工具结果] {"ok":true,"result":` + string(detail) + `,"error":""}`},
	}
	got := probeModelIDsFromHistory(history)
	if len(got) != 2 || got[0] != "gpt-4o" || got[1] != "gpt-4o-mini" {
		t.Fatalf("应回捞去重后的 2 个模型，实际 %v", got)
	}
}

// TestAgentResultTextKeepsJSONValid 截断后结果必须仍是合法 JSON。
//
// 原实现按字符硬砍，数组在中途被截断 → 语法错误 →
// 模型看到的是解析不了的半截数据，只能瞎猜。这正是「输出被截断」的根因。
func TestAgentResultTextKeepsJSONValid(t *testing.T) {
	// 造一个足够长的 JSON 数组
	// 条数与内容都要够大，确保原始 JSON 明显超过 agentResultDefaultRunes
	items := make([]map[string]any, 0, 400)
	for i := 0; i < 400; i++ {
		items = append(items, map[string]any{
			"id": i, "model": "some-model-name",
			"content": strings.Repeat("这是一段比较长的日志内容，用来撑大体积。", 20),
		})
	}
	b, _ := json.Marshal(items)
	step := agentStep{Detail: string(b), Summary: "300 条"}

	out := agentResultText(step, agentResultDefaultRunes)
	var arr []map[string]any
	if err := json.Unmarshal([]byte(out), &arr); err != nil {
		t.Fatalf("截断后的结果不是合法 JSON：%v（前 200 字：%s）", err, truncateStr(out, 200))
	}
	// 应保住了不少条目
	if len(arr) < 10 {
		t.Fatalf("截断后只剩 %d 条，太少了", len(arr))
	}
	// 最后一条应是截断说明
	last := arr[len(arr)-1]
	if last["_truncated"] != true {
		t.Fatalf("最后一条应是截断说明，实际：%v", last)
	}
	if last["_total"] != float64(400) {
		t.Fatalf("应告知总量 400，实际 %v", last["_total"])
	}
}

// TestAgentResultTextShortNotTruncated 短结果原样返回，不加任何东西。
func TestAgentResultTextShortNotTruncated(t *testing.T) {
	step := agentStep{Detail: `[{"a":1}]`, Summary: "s"}
	if got := agentResultText(step, agentResultDefaultRunes); got != `[{"a":1}]` {
		t.Fatalf("短结果被改动了：%q", got)
	}
}

// TestAgentResultTextNonArrayFallback 不是 JSON 数组时退回字符截断，但仍要说明。
func TestAgentResultTextNonArrayFallback(t *testing.T) {
	long := strings.Repeat("很长的文本", 20000)
	step := agentStep{Detail: long, Summary: "s"}
	out := agentResultText(step, agentResultDefaultRunes)
	if len([]rune(out)) > agentResultDefaultRunes+200 {
		t.Fatalf("非数组结果没被截断：%d", len([]rune(out)))
	}
	if !strings.Contains(out, "截断") {
		t.Fatal("截断后应说明被截断了")
	}
}

// TestExtractAgentTurnSplitObjects 复现线上 bug：模型把指令拆成两段并带尾随逗号，
// 裸 {"think":…,} + {"action":…} 曾被当成最终答复展示给用户。必须合并解析成一条指令。
func TestExtractAgentTurnSplitObjects(t *testing.T) {
	raw := "{\"think\":\"工具结果尚未回灌，重新拉取对外模型清单以确认需要扩上游的模型及其现有 inputs\",}\n" +
		`{"action":"list_models","params":{}}`
	turn, text, ok := extractAgentTurn(raw)
	if !ok {
		t.Fatalf("拆成两段的指令应能被解析，raw=%s", raw)
	}
	if turn.Action != "list_models" {
		t.Fatalf("action 应为 list_models，实际 %q（text=%s）", turn.Action, text)
	}
	if !strings.Contains(turn.Think, "工具结果尚未回灌") {
		t.Fatalf("think 应被合并保留，实际 %q", turn.Think)
	}
	if !json.Valid([]byte(text)) {
		t.Fatalf("回灌的 text 必须是合法 JSON：%s", text)
	}
	var round agentTurn
	if err := json.Unmarshal([]byte(text), &round); err != nil || round.Action != "list_models" {
		t.Fatalf("回灌 text 二次解析失败：err=%v text=%s", err, text)
	}
}

// TestExtractAgentTurnTrailingComma 单个对象带尾随逗号仍可执行。
func TestExtractAgentTurnTrailingComma(t *testing.T) {
	raw := `{"think":"先看看","action":"list_models","params":{},}`
	turn, _, ok := extractAgentTurn(raw)
	if !ok || turn.Action != "list_models" {
		t.Fatalf("尾随逗号对象应可解析，ok=%v turn=%+v", ok, turn)
	}
}

// TestExtractAgentTurnNormal 标准单对象走快路径：字段齐全、text 原样返回。
func TestExtractAgentTurnNormal(t *testing.T) {
	raw := `{"think":"ok","reply":"已完成","settings":{"compact":"off"}}`
	turn, text, ok := extractAgentTurn(raw)
	if !ok || turn.Reply != "已完成" || len(turn.Settings) != 1 {
		t.Fatalf("标准对象解析异常：ok=%v turn=%+v", ok, turn)
	}
	if text != raw {
		t.Fatalf("快路径 text 应原样返回：got %q", text)
	}
}

// TestExtractAgentTurnGarbage 非 JSON 输出不应被误判为指令。
func TestExtractAgentTurnGarbage(t *testing.T) {
	for _, raw := range []string{"", "你好，我来帮你", "[1,2,3]"} {
		if _, _, ok := extractAgentTurn(raw); ok {
			t.Fatalf("非指令内容不应解析成功：%q", raw)
		}
	}
}

// TestStripTrailingCommas 只删字符串外的结构逗号，字符串内的逗号原样保留。
func TestStripTrailingCommas(t *testing.T) {
	got := stripTrailingCommas(`{"think":"a,b,}","params":{"x":1,},}`)
	var v map[string]any
	if err := json.Unmarshal([]byte(got), &v); err != nil {
		t.Fatalf("清洗后应是合法 JSON：%v, got=%s", err, got)
	}
	if v["think"] != "a,b,}" {
		t.Fatalf("字符串内逗号不应被删：%v", v["think"])
	}
}

// TestAgentJSONKeyRe 裸 JSON 骨架命中，普通中文回复不误伤。
func TestAgentJSONKeyRe(t *testing.T) {
	for _, s := range []string{`{"think":"…"}`, `{"action":"list_models","params":{}}`, `{"reply":"hi"}`} {
		if !agentJSONKeyRe.MatchString(s) {
			t.Fatalf("应命中裸 JSON 骨架：%s", s)
		}
	}
	for _, s := range []string{"已为你创建模型", "请提供 API Key", "连接超时"} {
		if agentJSONKeyRe.MatchString(s) {
			t.Fatalf("普通回复不应命中：%s", s)
		}
	}
}

// TestParamsLimitCaps 上限封顶要生效，模型不能一次拖走几千条。
func TestParamsLimitCaps(t *testing.T) {
	if got := paramsLimit(map[string]any{}, 50); got != 50 {
		t.Fatalf("缺省值应为 50，实际 %d", got)
	}
	if got := paramsLimit(map[string]any{"limit": float64(10)}, 50); got != 10 {
		t.Fatalf("显式小值应保留，实际 %d", got)
	}
	if got := paramsLimit(map[string]any{"limit": float64(99999)}, 50); got != agentListLimitCap {
		t.Fatalf("超限应截到 %d，实际 %d", agentListLimitCap, got)
	}
	if got := paramsLimit(map[string]any{"limit": float64(-5)}, 50); got != 50 {
		t.Fatalf("负数应回落到缺省值，实际 %d", got)
	}
}

// TestRedactParams 凭据字段必须脱敏后再下发，且不能改动原始参数（工具还要用）。
func TestRedactParams(t *testing.T) {
	in := map[string]any{
		"base_url": "https://api.example.com/v1",
		"api_key":  "sk-live-1234567890",
		"api_keys": []any{"sk-a", "sk-b"},
		"inputs":   []any{map[string]any{"provider_id": float64(3), "secret": "s3cr3t"}},
	}
	out := redactParams(in)

	if out["api_key"] != redactedMarker {
		t.Fatalf("api_key 应被脱敏，实际 %v", out["api_key"])
	}
	if out["api_keys"] != redactedMarker {
		t.Fatalf("api_keys 应被脱敏，实际 %v", out["api_keys"])
	}
	// 非敏感字段原样保留
	if out["base_url"] != "https://api.example.com/v1" {
		t.Fatalf("base_url 不应被改，实际 %v", out["base_url"])
	}
	// 嵌套层同样脱敏
	ins, _ := out["inputs"].([]any)
	if len(ins) != 1 {
		t.Fatalf("inputs 结构应保留，实际 %v", out["inputs"])
	}
	nested, _ := ins[0].(map[string]any)
	if nested["secret"] != redactedMarker {
		t.Fatalf("嵌套 secret 应被脱敏，实际 %v", nested["secret"])
	}
	if nested["provider_id"] != float64(3) {
		t.Fatalf("嵌套非敏感字段不应被改，实际 %v", nested["provider_id"])
	}
	// 原始参数必须完好：agentExec 还在用它落库
	if in["api_key"] != "sk-live-1234567890" {
		t.Fatalf("原始参数被污染：%v", in["api_key"])
	}
	if origin, _ := in["inputs"].([]any)[0].(map[string]any); origin["secret"] != "s3cr3t" {
		t.Fatalf("嵌套原始参数被污染：%v", origin["secret"])
	}
	// 空凭据不糊占位符，避免前端显示「已脱敏」但其实没填
	empty := redactParams(map[string]any{"api_key": "", "api_keys": []any{}})
	if empty["api_key"] != "" {
		t.Fatalf("空秘钥应保持空，实际 %v", empty["api_key"])
	}
	if arr, ok := empty["api_keys"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("空列表应保持空，实际 %v", empty["api_keys"])
	}
}

// TestAgentRoundBudgets 工具调用轮数不设上限，但要守住其余三道收敛条件。
func TestAgentRoundBudgets(t *testing.T) {
	// 纠偏仍要限额：模型反复不守协议时不值得无限催促。
	if agentMaxNudgeRounds < 2 {
		t.Fatalf("纠偏轮至少留 2 次（协议 + 流程各一次），实际 %d", agentMaxNudgeRounds)
	}
	// 时间预算是最后的兜底，小到十分钟以内会频繁打断长任务。
	if agentTotalBudget < 10*time.Minute {
		t.Fatalf("总预算 %v 偏小，长任务会被中途打断", agentTotalBudget)
	}
	// 无进展阈值：太小会误杀慢任务，太大会让卡死状态白烧很多轮。
	if agentStuckRounds < 3 || agentStuckRounds > 10 {
		t.Fatalf("无进展阈值 %d 不合理（合理区间 3~10）", agentStuckRounds)
	}
}

// TestAgentPromptCoversAllTools 保证「执行层实现了什么」与「提示词告诉了模型什么」不脱节。
//
// 这个漂移长期看几乎必然发生：新增工具时改 agent_tools.go 的 switch 是一步到位，
// 但很容易忘了在 agent_prompt.go 的清单里补一行——结果是模型永远不知道这个工具存在，
// 用户提需求时它只能回答「我做不到」。反过来，清单里还写着已经删掉的工具则会诱导
// 模型反复调用一个不存在的动作。所以两边都必须对齐。
func TestAgentPromptCoversAllTools(t *testing.T) {
	toolsSrc, err := os.ReadFile("agent_tools.go")
	if err != nil {
		t.Fatalf("读取 agent_tools.go 失败：%v", err)
	}
	promptSrc, err := os.ReadFile("agent_prompt.go")
	if err != nil {
		t.Fatalf("读取 agent_prompt.go 失败：%v", err)
	}
	prompt := string(promptSrc)

	// 只认 switch 顶层的 case "xxx": 分支，那才是真正能执行的动作。
	re := regexp.MustCompile(`(?m)^\tcase "([a-z_]+)":`)
	names := re.FindAllStringSubmatch(string(toolsSrc), -1)
	if len(names) < 20 {
		t.Fatalf("只解析出 %d 个工具，解析规则可能失效了", len(names))
	}
	for _, m := range names {
		name := m[1]
		// 提示词里的清单行格式是「- 工具名   {参数}」。
		if !regexp.MustCompile(`(?m)^- ` + name + `\s`).MatchString(prompt) {
			t.Errorf("工具 %q 已在 agentExec 实现，但提示词清单里没有它的签名", name)
		}
	}

	// 标题里写死的数量也要跟实现对齐，否则模型会以为清单不全而漏用工具。
	if m := regexp.MustCompile(`工具清单（共 (\d+) 个）`).FindStringSubmatch(prompt); m == nil {
		t.Error("提示词里找不到「工具清单（共 N 个）」标题")
	} else if fmt.Sprint(len(names)) != m[1] {
		t.Errorf("提示词写共 %s 个工具，实际实现 %d 个", m[1], len(names))
	}

	// confirm 协议与 ask 卡是两条最容易被改坏的行为契约，顺带守住。
	if !strings.Contains(prompt, "confirm:true") {
		t.Error("提示词里丢了 confirm:true 的不可逆操作确认协议")
	}
	if !strings.Contains(prompt, "kind 只能是 secret 或 choice") {
		t.Error("提示词里丢了 ask 卡 kind 的取值约束")
	}
}

// TestExtractAgentTurnDSML 复现线上事故：主模型（DeepSeek V4）绕过纯 JSON 协议，
// 改用上游原生的 DSML 函数调用标记，结果整段 <||DSML|| …> 被当作最终答复渲染给用户。
// 必须翻译成等价指令继续执行，用户不应看到任何标签。
func TestExtractAgentTurnDSML(t *testing.T) {
	raw := "<||DSML|| tool_calls>\n" +
		"<||DSML|| invoke name=\"think\" string=\"true\">要合并成多上游 failover 模型，必须先拿到每个模型的精确 inputs（provider_id + upstream_name），才能构造 save_model 参数\n" +
		"<||DSML|| parameter name=\"action\" string=\"true\">list_models</||DSML|| parameter>\n" +
		"<||DSML|| parameter name=\"params\" string=\"true\">{}</||DSML|| parameter>\n" +
		"</||DSML|| invoke>\n" +
		"</||DSML|| tool_calls>"
	turn, text, ok := extractAgentTurn(raw)
	if !ok {
		t.Fatalf("DSML 标记应被解析成指令，raw=%s", raw)
	}
	if turn.Action != "list_models" {
		t.Fatalf("action 应为 list_models，实际 %q（text=%s）", turn.Action, text)
	}
	if !strings.Contains(turn.Think, "failover") {
		t.Fatalf("think 应被保留，实际 %q", turn.Think)
	}
	if strings.Contains(turn.Think, "list_models") || strings.Contains(turn.Think, "{}") {
		t.Fatalf("think 不应混入 parameter 的值，实际 %q", turn.Think)
	}
	if !json.Valid([]byte(text)) {
		t.Fatalf("回灌的 text 必须是合法 JSON：%s", text)
	}
	if strings.Contains(text, "DSML") || strings.Contains(text, "<|") {
		t.Fatalf("规范化后的 text 不能残留标记：%s", text)
	}
}

// TestExtractAgentTurnFunctionCall 标准函数调用形态：invoke 名就是工具名，parameter 是入参。
func TestExtractAgentTurnFunctionCall(t *testing.T) {
	raw := "<||DSML|| tool_calls>\n" +
		"<||DSML|| invoke name=\"probe_upstream\">\n" +
		"<||DSML|| parameter name=\"base_url\" string=\"true\">https://api.example.com</||DSML|| parameter>\n" +
		"<||DSML|| parameter name=\"api_key\" string=\"true\">sk-abc</||DSML|| parameter>\n" +
		"</||DSML|| invoke>\n" +
		"</||DSML|| tool_calls>"
	turn, _, ok := extractAgentTurn(raw)
	if !ok || turn.Action != "probe_upstream" {
		t.Fatalf("函数调用标记应解析成 probe_upstream，ok=%v turn=%+v", ok, turn)
	}
	if turn.Params["base_url"] != "https://api.example.com" || turn.Params["api_key"] != "sk-abc" {
		t.Fatalf("参数未正确映射：%+v", turn.Params)
	}
}

// TestExtractAgentTurnXMLVariant 不带 DSML 前缀的裸 XML 变体同样要能吃。
func TestExtractAgentTurnXMLVariant(t *testing.T) {
	raw := `<function_calls><invoke name="list_providers"><parameter name="x">1</parameter></invoke></function_calls>`
	turn, _, ok := extractAgentTurn(raw)
	if !ok || turn.Action != "list_providers" {
		t.Fatalf("裸 XML 变体应被解析，ok=%v turn=%+v", ok, turn)
	}
	if v, _ := turn.Params["x"].(float64); v != 1 {
		t.Fatalf("参数 x 应按数字解析为 1，实际 %#v", turn.Params)
	}
}

// TestStripAgentMarkup 兜底清洗：解析不出完整指令时，绝不能把标签原样甩给用户。
func TestStripAgentMarkup(t *testing.T) {
	raw := "<||DSML|| invoke name=\"think\" string=\"true\">先查一下现有模型\n</||DSML|| invoke>\n<||DSML|| tool_calls></||DSML|| tool_calls>"
	got := stripAgentMarkup(raw)
	if strings.Contains(got, "<|") || strings.Contains(got, "DSML") {
		t.Fatalf("标记未被清洗：%q", got)
	}
	if !strings.Contains(got, "先查一下现有模型") {
		t.Fatalf("正文应保留：%q", got)
	}
}

// TestAgentMarkupNotFalsePositive 普通中文回复里出现尖括号不该被当成标记。
func TestAgentMarkupNotFalsePositive(t *testing.T) {
	for _, s := range []string{
		"你好，我来帮你看看模型列表",
		"if (a < b) { return }",
		"<div>这是 HTML 示例</div>",
	} {
		if agentMarkupRe.MatchString(s) {
			t.Fatalf("不应误判为函数调用标记：%q", s)
		}
	}
}

// TestStripAgentMarkupChatML 模型偶尔漏出的 ChatML 控制符也要清掉，否则界面同样显示乱码。
func TestStripAgentMarkupChatML(t *testing.T) {
	got := stripAgentMarkup("模型清单如下：\n<|im_end|>")
	if strings.Contains(got, "im_end") || strings.Contains(got, "<|") {
		t.Fatalf("ChatML 控制符未被清洗：%q", got)
	}
	if !strings.Contains(got, "模型清单如下") {
		t.Fatalf("正文应保留：%q", got)
	}
}

// TestStripAgentMarkupBareCalls 线上第二次事故的外层形态：DeepSeek 把整段包成
// `<||DSML|| calls>`（不是 tool_calls）。只认 tool_calls 会漏掉这对标签，
// 兜底清洗后用户仍会看到 <||DSML|| calls>。
func TestStripAgentMarkupBareCalls(t *testing.T) {
	raw := "<||DSML|| calls>\n<||DSML|| invoke name=\"think\">先跑一次计划</||DSML|| invoke>\n</||DSML|| calls>"
	if !agentMarkupRe.MatchString(raw) {
		t.Fatal("裸 calls 包裹应被识别为标记")
	}
	got := stripAgentMarkup(raw)
	if strings.Contains(got, "<|") || strings.Contains(got, "DSML") {
		t.Fatalf("外层 calls 标签未被清洗：%q", got)
	}
	if !strings.Contains(got, "先跑一次计划") {
		t.Fatalf("正文应保留：%q", got)
	}
}

// TestReplyNudgeIgnoresChatAboutKeys 闲聊里提到 API key 不该被当成「向用户索要信息」而纠偏。
// 一旦纠偏，模型下一轮就会补一张秘钥卡，用户看到的就是「又在要密钥」。
func TestReplyNudgeIgnoresChatAboutKeys(t *testing.T) {
	if n := replyNudge(agentTurn{Reply: "这个服务需要 API key 才能调用，你可以在它后台生成。"}, 0, false, false); n != "" {
		t.Fatalf("闲聊提到 API key 不应触发纠偏，实际 %q", n)
	}
	if n := replyNudge(agentTurn{Reply: "请选择你想要的方案。"}, 0, false, false); n != "" {
		t.Fatalf("流程外的询问不应触发纠偏，实际 %q", n)
	}
	// 接入流程内同样的话仍要纠偏：模型确实该给卡。
	if n := replyNudge(agentTurn{Reply: "请选择要接入的模型。"}, 0, false, true); n == "" {
		t.Fatal("接入流程内索要信息应纠偏")
	}
}
