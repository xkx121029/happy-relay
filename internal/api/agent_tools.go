package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 本文件是 Agent 的「执行层」：工具分发（agentExec）+ 参数工具 + 凭据脱敏。
// 权限模型：直接调 store 层，与面板用户完全一致；不可逆操作由 confirmOK 把关。

// sensitiveParamRe 命中参数里可能承载凭据的键名。
var sensitiveParamRe = regexp.MustCompile(`(?i)(api[_-]?key|secret|token|password|passwd|authorization|credential)`)

// redactedMarker 是脱敏后写入步骤参数的占位符。
const redactedMarker = "••••••（已脱敏）"

// redactParams 深拷贝工具参数并把凭据类字段替换为占位符。
//
// 为什么必须做：agentStep.Params 会随 SSE 事件下发到浏览器，并随对话历史写进
// localStorage。probe_upstream / save_provider 的参数里就是用户刚粘贴的明文秘钥——
// 不脱敏等于把 sk- 明文长期留在前端存储里，任何一次 XSS 或共享电脑都能拿到。
func redactParams(params map[string]any) map[string]any {
	out, ok := redactValue(params, 0).(map[string]any)
	if !ok {
		return params
	}
	return out
}

func redactValue(v any, depth int) any {
	if depth > 6 {
		return "…"
	}
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if sensitiveParamRe.MatchString(k) {
				if isEmptyParam(val) {
					out[k] = val
				} else {
					out[k] = redactedMarker
				}
				continue
			}
			out[k] = redactValue(val, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redactValue(val, depth+1)
		}
		return out
	case []string:
		out := make([]string, len(t))
		copy(out, t)
		return out
	default:
		return v
	}
}

// isEmptyParam 判断凭据字段是否本来就是空的（空的保留原样，别糊一个占位符上去）。
func isEmptyParam(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []any:
		return len(t) == 0
	case []string:
		return len(t) == 0
	}
	return false
}

// mapToStruct 把工具参数 map 转成目标结构体（等价 decodeBody 的反序列化路径）。
func mapToStruct(params map[string]any, target any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, target)
}

// paramsString 取字符串参数。
func paramsString(params map[string]any, key string) string {
	v, _ := params[key].(string)
	return strings.TrimSpace(v)
}

// paramsInt 取数字参数（容忍字符串数字）。
func paramsInt(params map[string]any, key string) int64 {
	switch v := params[key].(type) {
	case float64:
		return int64(v)
	case string:
		var n int64
		fmt.Sscanf(strings.TrimSpace(v), "%d", &n)
		return n
	}
	return 0
}

// agentListLimitCap 是列表类工具一次最多返回的条数。
//
// 原来只有下限没有上限，模型可以传 limit: 5000，
// 一次就把几万条日志灌进上下文——既烧 token 又把关键信息淹没。
const agentListLimitCap = 200

// paramsLimit 读取列表工具的 limit 参数：缺省用 def，超出上限按上限截断。
func paramsLimit(params map[string]any, def int64) int64 {
	limit := paramsInt(params, "limit")
	if limit <= 0 {
		limit = def
	}
	if limit > agentListLimitCap {
		limit = agentListLimitCap
	}
	return limit
}

func paramsBool(params map[string]any, key string) bool {
	v, _ := params[key].(bool)
	return v
}

// agentFullAccess 是否开启「最大权限」：删除/清空类操作免 confirm 直接执行。
func (s *Server) agentFullAccess() bool {
	return s.st.GetSetting(SettingAgentFullAccess, "off") == "on"
}

// confirmOK 判定不可逆操作是否放行：显式 confirm=true，或已开启最大权限。
func (s *Server) confirmOK(params map[string]any) bool {
	return paramsBool(params, "confirm") || s.agentFullAccess()
}

// savedProviderIDRe 从 save_provider 的成功摘要里抠出新建渠道的 id。
var savedProviderIDRe = regexp.MustCompile(`已保存渠道 #(\d+)`)

// normalizeProviderIDs 归一化 save_model 参数里的渠道 id：
// 模型常把 id 写成字符串（"26"），这里直接纠正为数字；
// 同时返回无效/缺失的 id 列表（0 表示没填），供错误提示回灌。
func (s *Server) normalizeProviderIDs(params map[string]any) []int64 {
	list, _ := params["inputs"].([]any)
	bad := []int64{}
	for _, it := range list {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if sv, isStr := obj["provider_id"].(string); isStr {
			if n, err := strconv.ParseInt(strings.TrimSpace(sv), 10, 64); err == nil {
				obj["provider_id"] = float64(n)
			}
		}
		id, _ := obj["provider_id"].(float64)
		switch {
		case id <= 0:
			bad = append(bad, 0)
		default:
			if _, err := s.st.GetProvider(int64(id)); err != nil {
				bad = append(bad, int64(id))
			}
		}
	}
	return bad
}

// providerIDList 列出当前可用的渠道 id 与名字，最多 30 条，
// 让模型在绑定失败时能直接拿到正确的 id 去重试。
func (s *Server) providerIDList() string {
	list, err := s.st.ListProviders()
	if err != nil {
		return "（读取失败：" + err.Error() + "）"
	}
	parts := make([]string, 0, len(list))
	for i, p := range list {
		if i >= 30 {
			parts = append(parts, "…")
			break
		}
		parts = append(parts, fmt.Sprintf("%d=%s", p.ID, p.Name))
	}
	if len(parts) == 0 {
		return "（一个渠道都没有）"
	}
	return strings.Join(parts, "、")
}

// repairProviderIDs 把 save_model 参数里明显不存在的 provider_id 纠正为
// 本轮刚创建的渠道 id。模型拿到的是 save_provider 的文本摘要，填 id 极易
// 出错（沿用旧 id、写成字符串、凭空数字）；与其反复报错让它重试，不如
// 直接按「刚建好的那个渠道」纠正——一体式接入流程的语义就是这么唯一。
func repairProviderIDs(params map[string]any, providerID int64) {
	if providerID <= 0 {
		return
	}
	list, _ := params["inputs"].([]any)
	for _, it := range list {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		bad := true
		switch v := obj["provider_id"].(type) {
		case float64:
			bad = v != float64(providerID)
		case string:
			bad = true
		default:
			bad = true
		}
		if bad {
			obj["provider_id"] = float64(providerID)
		}
	}
	if len(list) == 0 {
		// 干脆没给 inputs：补一条指向新渠道的上游，省得它再试错。
		params["inputs"] = []any{map[string]any{"provider_id": float64(providerID)}}
	}
}

// agentExec 工具分发与执行。与面板 handler 走同一套 store 方法 = 与用户相同权限。
func (s *Server) agentExec(action string, params map[string]any) agentStep {
	step := agentStep{Action: action, Params: params, OK: true}
	fail := func(format string, args ...any) agentStep {
		step.OK = false
		step.Error = fmt.Sprintf(format, args...)
		return step
	}

	switch action {
	case "list_models":
		list, err := s.st.ListModels()
		if err != nil {
			return fail("读取模型失败：%v", err)
		}
		step.Summary = fmt.Sprintf("共 %d 个模型", len(list))
		step.Params = nil
		b, _ := json.Marshal(list)
		step.Detail = string(b)
		step.Summary += "：" + truncateStr(string(b), 3000)

	case "save_model":
		// 先归一化并校验 inputs 里的渠道 id：模型常把 id 写成字符串，
		// 或干脆填一个不存在的 id。报错时把可用渠道列出来，它下一轮能自纠。
		if bad := s.normalizeProviderIDs(params); len(bad) > 0 {
			return fail("绑定的渠道 id 不存在或未填：%v。当前可用渠道：%s", bad, s.providerIDList())
		}
		var m store.Model
		if err := mapToStruct(params, &m); err != nil {
			return fail("参数不合法：%v", err)
		}
		if m.ID == 0 && m.Name == "" {
			return fail("缺少模型名 name")
		}
		if !paramsBool(params, "enabled_set") && params["enabled"] == nil {
			m.Enabled = true
		}
		// 接入幂等：同名模型已存在时不新建（会撞 UNIQUE(name)），而是把新渠道
		// 并入它的上游列表——多一路故障转移，原有配置原样保留。
		if m.ID == 0 {
			if existing, err := s.st.GetModelByName(m.Name); err == nil && existing.ID > 0 {
				merged := append([]store.ModelInput{}, existing.Inputs...)
				merged = append(merged, m.Inputs...)
				existing.Inputs = merged
				m = existing
			}
		}
		saved, err := s.st.SaveModel(m)
		if err != nil {
			return fail("保存模型失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已保存模型「%s」（%s，%d 个上游，启用=%v）", saved.Name, saved.Capability, len(saved.Inputs), saved.Enabled)

	case "delete_model":
		id := paramsInt(params, "id")
		if id <= 0 {
			return fail("缺少模型 id")
		}
		if !s.confirmOK(params) {
			return fail("删除模型「id=%d」是不可逆操作，已拒绝执行——请先向用户说明并征得同意后，携带 confirm:true 重试", id)
		}
		if err := s.st.DeleteModel(id); err != nil {
			return fail("删除失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已删除模型 #%d", id)

	case "list_providers":
		list, err := s.st.ListProviders()
		if err != nil {
			return fail("读取渠道失败：%v", err)
		}
		type provView struct {
			ID       int64    `json:"id"`
			Name     string   `json:"name"`
			Kind     string   `json:"kind"`
			Enabled  bool     `json:"enabled"`
			BaseURLs []string `json:"base_urls"`
			Keys     int      `json:"api_key_count"`
			// WorkBuddy 渠道没有密钥，是否可用取决于官方授权状态，
			// 不带这个字段 agent 就只能瞎猜「为什么这个渠道调不通」。
			Authorized bool   `json:"authorized,omitempty"`
			Account    string `json:"account,omitempty"`
		}
		out := make([]provView, 0, len(list))
		for _, p := range list {
			v := provView{p.ID, p.Name, p.Kind, p.Enabled, p.BaseURLs, len(p.APIKeys), false, ""}
			if p.Kind == store.KindWorkBuddy {
				v.Authorized = strings.TrimSpace(p.Meta["access_token"]) != ""
				v.Account = p.Meta["nickname"]
				if v.Account == "" {
					v.Account = p.Meta["uid"]
				}
			}
			out = append(out, v)
		}
		b, _ := json.Marshal(out)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("共 %d 个渠道：%s", len(list), truncateStr(string(b), 2500))

	case "save_provider":
		var p store.Provider
		if err := mapToStruct(params, &p); err != nil {
			return fail("参数不合法：%v", err)
		}
		if p.Name == "" {
			return fail("缺少渠道名 name")
		}
		saved, err := s.st.SaveProvider(p)
		if err != nil {
			return fail("保存渠道失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已保存渠道 #%d「%s」（%s，启用=%v）", saved.ID, saved.Name, saved.Kind, saved.Enabled)

	case "list_catalog":
		providerID := paramsInt(params, "provider_id")
		list, err := s.st.ListCatalogModels(providerID, "")
		if err != nil {
			return fail("读取模型库失败：%v", err)
		}
		b, _ := json.Marshal(list)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("共 %d 条：%s", len(list), truncateStr(string(b), 3000))

	case "get_settings":
		all, err := s.st.AllSettings()
		if err != nil {
			return fail("读取设置失败：%v", err)
		}
		b, _ := json.Marshal(all)
		step.Detail = string(b)
		step.Summary = truncateStr(string(b), 2500)

	case "save_settings":
		return s.applyAgentSettings(params)

	case "list_keys":
		list, err := s.st.ListAPIKeys()
		if err != nil {
			return fail("读取秘钥失败：%v", err)
		}
		type keyView struct {
			ID      int64    `json:"id"`
			Name    string   `json:"name"`
			Models  []string `json:"models"`
			Enabled bool     `json:"enabled"`
		}
		out := make([]keyView, 0, len(list))
		for _, k := range list {
			out = append(out, keyView{k.ID, k.Name, k.Models, k.Enabled})
		}
		b, _ := json.Marshal(out)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("共 %d 把秘钥：%s", len(list), truncateStr(string(b), 1500))

	case "save_key":
		var k store.APIKey
		if err := mapToStruct(params, &k); err != nil {
			return fail("参数不合法：%v", err)
		}
		if k.Name == "" {
			return fail("缺少秘钥名 name")
		}
		saved, err := s.st.SaveAPIKey(k)
		if err != nil {
			return fail("保存秘钥失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已保存秘钥 #%d「%s」", saved.ID, saved.Name)

	case "delete_key":
		id := paramsInt(params, "id")
		if id <= 0 {
			return fail("缺少秘钥 id")
		}
		if !s.confirmOK(params) {
			return fail("删除秘钥是不可逆操作，已拒绝执行——请先向用户说明并征得同意后，携带 confirm:true 重试")
		}
		if err := s.st.DeleteAPIKey(id); err != nil {
			return fail("删除失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已删除秘钥 #%d", id)

	case "list_skills":
		list, err := s.st.ListSkills()
		if err != nil {
			return fail("读取技能失败：%v", err)
		}
		b, _ := json.Marshal(list)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("共 %d 个技能：%s", len(list), truncateStr(string(b), 2000))

	case "save_skill":
		var sk store.Skill
		if err := mapToStruct(params, &sk); err != nil {
			return fail("参数不合法：%v", err)
		}
		if sk.Name == "" {
			return fail("缺少技能名 name")
		}
		saved, err := s.st.SaveSkill(sk)
		if err != nil {
			return fail("保存技能失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已保存技能「%s」（%s）", saved.Name, saved.Capability)

	case "delete_skill":
		id := paramsInt(params, "id")
		if id <= 0 {
			return fail("缺少技能 id")
		}
		if !s.confirmOK(params) {
			return fail("删除技能是不可逆操作，已拒绝执行——请先向用户说明并征得同意后，携带 confirm:true 重试")
		}
		if err := s.st.DeleteSkill(id); err != nil {
			return fail("删除失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已删除技能 #%d", id)

	case "auto_aggregate":
		plan, err := s.autoAggregatePlan()
		if err != nil {
			return fail("生成聚合计划失败：%v", err)
		}
		if !paramsBool(params, "apply") {
			b, _ := json.Marshal(plan)
			step.Detail = string(b)
			step.Summary = fmt.Sprintf("计划：%d 项补声明、%d 个新建（未应用）：%s",
				len(plan.Declares), len(plan.Creates), truncateStr(string(b), 1500))
			return step
		}
		keys := make([]string, 0, len(plan.Declares)+len(plan.Creates))
		for _, d := range plan.Declares {
			keys = append(keys, d.Key)
		}
		for _, c := range plan.Creates {
			keys = append(keys, c.Key)
		}
		applied, err := s.autoAggregateApply(plan, keys)
		if err != nil {
			return fail("应用聚合失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已应用 %d 项聚合配置", applied)

	case "list_logs":
		limit := paramsLimit(params, 50)
		list, err := s.st.ListUsageLogs(int(limit), 0, "", "", store.UsageLogFilter{})
		if err != nil {
			return fail("读取日志失败：%v", err)
		}
		b, _ := json.Marshal(list)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("最近 %d 条日志：%s", len(list), truncateStr(string(b), 2500))

	case "upstream_stats":
		rows, err := s.upstreamStatRows()
		if err != nil {
			return fail("读取画像失败：%v", err)
		}
		b, _ := json.Marshal(rows)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("共 %d 条画像：%s", len(rows), truncateStr(string(b), 2000))

	case "clear_logs":
		if !s.confirmOK(params) {
			return fail("清空调用日志是不可逆操作，已拒绝执行——请先向用户说明并征得同意后，携带 confirm:true 重试")
		}
		if err := s.st.ClearUsageLogs(); err != nil {
			return fail("清空失败：%v", err)
		}
		step.Summary = "已清空全部调用日志"

	// ---------- 最大权限扩展工具：任务 / 渠道探测 / 巡检 / 自省 / 通知 / 飞书 / 备份 ----------

	case "list_tasks":
		limit := paramsLimit(params, 20)
		list, err := s.st.ListVideoTasks(int(limit))
		if err != nil {
			return fail("读取任务失败：%v", err)
		}
		out := make([]map[string]any, 0, len(list))
		for _, t := range list {
			out = append(out, s.taskResponse(t))
		}
		b, _ := json.Marshal(out)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("最近 %d 个视频任务：%s", len(list), truncateStr(string(b), 2000))

	case "delete_task":
		tid := strings.TrimSpace(fmt.Sprint(params["task_id"]))
		if tid == "" || tid == "<nil>" {
			return fail("缺少任务 task_id（可先用 list_tasks 查询）")
		}
		task, err := s.st.GetVideoTaskByTaskID(tid)
		if err != nil {
			return fail("任务不存在：%s", tid)
		}
		if !s.confirmOK(params) {
			return fail("删除任务「%s」是不可逆操作，已拒绝执行——请先向用户说明并征得同意后，携带 confirm:true 重试", tid)
		}
		if err := s.st.DeleteVideoTask(task.ID); err != nil {
			return fail("删除失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已删除视频任务「%s」", tid)

	case "test_provider":
		id := paramsInt(params, "id")
		if id <= 0 {
			return fail("缺少渠道 id（可先用 list_providers 查询）")
		}
		p, err := s.st.GetProvider(id)
		if err != nil {
			return fail("渠道不存在：#%d", id)
		}
		urls := p.BaseURLs
		if len(urls) == 0 {
			if def := relay.DefaultBaseURL(p.Kind); def != "" {
				urls = []string{def}
			}
		}
		if len(urls) == 0 {
			return fail("渠道「%s」没有可探测的入口地址", p.Name)
		}
		key := ""
		if len(p.APIKeys) > 0 {
			key = p.APIKeys[0]
		}
		pctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		results := make([]probeResult, 0, len(urls))
		for _, raw := range urls {
			// 用渠道级探测：WorkBuddy 的令牌与 realm 在渠道 Meta 里，
			// 通用探测拿不到，探测必然失败。
			results = append(results, s.probeProviderUpstream(pctx, p, raw, key))
		}
		b, _ := json.Marshal(results)
		step.Detail = string(b)
		okN := 0
		for _, r := range results {
			if r.OK {
				okN++
			}
		}
		step.Summary = fmt.Sprintf("渠道「%s」探测完成：%d/%d 个入口连通", p.Name, okN, len(results))

	case "probe_upstream":
		// 引导式接入的核心工具：用用户给的地址+秘钥直接探测 OpenAI 兼容上游，
		// 返回规范化后的入口与可用模型清单（含能力推断），供后续 save_provider/save_model。
		baseURL := paramsString(params, "base_url")
		apiKey := paramsString(params, "api_key")
		kind := paramsString(params, "kind")
		if baseURL == "" {
			return fail("缺少 base_url（用户消息里提取的接入地址）")
		}
		if kind == "" {
			kind = store.KindOpenAI
		}
		pctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		result := probeUpstream(pctx, probeClient, kind, baseURL, apiKey, false)
		if !result.OK {
			return fail("探测失败（HTTP %d）：%s", result.Status, result.Detail)
		}
		b, _ := json.Marshal(result)
		step.Detail = string(b)
		// 秘钥不出现在结果里；规范化地址放进 summary 供模型直接引用
		step.Summary = fmt.Sprintf("探测成功：%s，%d ms，发现 %d 个模型", result.URL, result.Latency, len(result.Models))

	case "reset_provider":
		id := paramsInt(params, "id")
		if id < 0 {
			return fail("参数不合法：id 应为渠道 id（0 表示全部）")
		}
		s.eng.ResetHealth(id)
		if id == 0 {
			step.Summary = "已复位全部渠道熔断状态"
		} else {
			step.Summary = fmt.Sprintf("已复位渠道 #%d 熔断状态", id)
		}

	case "toggle_provider":
		// 只改 enabled 的安全启停工具：从库里读回完整渠道对象，仅翻转一个字段再存。
		// 故障自愈场景专用——绝不能让模型用 save_provider 传半截参数覆盖掉 api_keys
		// 等真实配置（历史上出过脱敏占位串覆写真实秘钥的事故）。
		id := paramsInt(params, "id")
		enabled, ok := params["enabled"].(bool)
		if id <= 0 || !ok {
			return fail("参数不合法：需要 id（渠道号）与 enabled（true/false 布尔值）")
		}
		p, err := s.st.GetProvider(id)
		if err != nil {
			return fail("渠道不存在：#%d", id)
		}
		if p.Enabled == enabled {
			step.Summary = fmt.Sprintf("渠道 #%d「%s」本来已是 %v，无需改动", id, p.Name, enabled)
			break
		}
		p.Enabled = enabled
		saved, err := s.st.SaveProvider(p)
		if err != nil {
			return fail("保存渠道失败：%v", err)
		}
		verb := "停用"
		if enabled {
			verb = "启用"
		}
		step.Summary = fmt.Sprintf("已%s渠道 #%d「%s」（其余配置原样保留）", verb, saved.ID, saved.Name)

	case "list_health":
		id := paramsInt(params, "provider_id")
		limit := paramsLimit(params, 30)
		checks, err := s.st.RecentHealthChecks(id, int(limit))
		if err != nil {
			return fail("读取巡检记录失败：%v", err)
		}
		b, _ := json.Marshal(checks)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("最近 %d 条巡检记录：%s", len(checks), truncateStr(string(b), 2000))

	case "self_check":
		res := s.RunSelfCheck()
		b, _ := json.Marshal(res)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("自检完成：%d 个问题、%d 个提醒（共 %d 项检查）", res.Error, res.Warn, res.OK+res.Warn+res.Error)

	case "wb_auth_start":
		// WorkBuddy 官方渠道授权第一步：生成授权链接（用户去浏览器登录）。
		id := paramsInt(params, "id")
		p, err := s.st.GetProvider(id)
		if err != nil {
			return fail("渠道不存在：#%d", id)
		}
		if p.Kind != store.KindWorkBuddy {
			return fail("渠道「%s」不是 WorkBuddy 类型，只有 kind=workbuddy 才需要官方授权", p.Name)
		}
		realm := relay.WBResolveRealm(paramsString(params, "realm"), "")
		// 授权服务在公网：给个上限，别让 agent 卡在一个永不返回的请求上。
		pctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		st, err := s.wbAuthStart(pctx, p, realm)
		if err != nil {
			return fail("获取授权链接失败：%v", err)
		}
		step.Detail = st.AuthURL
		step.Summary = "请在浏览器打开以下链接完成 WorkBuddy 官方登录（授权码有效期很短，请尽快完成）：" + st.AuthURL

	case "wb_auth_poll":
		// 第二步：轮询授权结果，拿到令牌后自动写入渠道。
		id := paramsInt(params, "id")
		p, err := s.st.GetProvider(id)
		if err != nil {
			return fail("渠道不存在：#%d", id)
		}
		if p.Kind != store.KindWorkBuddy {
			return fail("渠道「%s」不是 WorkBuddy 类型", p.Name)
		}
		pctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := s.wbAuthPoll(pctx, p)
		if err != nil {
			return fail("授权校验失败：%v", err)
		}
		if res.Pending {
			step.Summary = "还在等待授权确认，请用户先在浏览器完成登录，然后再调一次 wb_auth_poll"
			return step
		}
		step.Summary = fmt.Sprintf("WorkBuddy 官方授权成功（账号 %s），令牌已写入渠道", res.Account)
		if res.Imported > 0 {
			step.Summary += fmt.Sprintf("，%d 个官方模型已进模型库（未自动创建对外模型）", res.Imported)
		}

	case "wb_import_models":
		// 第三步：把官方模型目录导入模型库。
		id := paramsInt(params, "id")
		p, err := s.st.GetProvider(id)
		if err != nil {
			return fail("渠道不存在：%d", id)
		}
		if p.Kind != store.KindWorkBuddy {
			return fail("渠道「%s」不是 WorkBuddy 类型", p.Name)
		}
		if p.Meta["access_token"] == "" {
			return fail("该渠道还没完成官方授权，先调 wb_auth_start / wb_auth_poll")
		}
		realm := relay.WBResolveRealm(p.Meta["realm"], p.Meta["domain"])
		ictx, icancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer icancel()
		imported, err := s.wbImportModelsCtx(ictx, p, realm)
		if err != nil {
			return fail("导入官方模型失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已从 WorkBuddy 官方导入 %d 个模型到模型库（如需对外，去「模型」页用快速建模一键生成）", imported)

	case "test_notify":
		ok, channels, err := s.SendTestNotification(context.Background())
		if err != nil {
			return fail("发送测试通知失败：%v", err)
		}
		if ok == 0 {
			return fail("所有通道都推送失败（%s），请检查告警配置，详情见服务端日志", strings.Join(channels, "、"))
		}
		step.Summary = fmt.Sprintf("测试通知已发送到 %d 个通道（%s）", ok, strings.Join(channels, "、"))

	case "feishu_status":
		wsConnected, wsErr := s.feishuWSStatus()
		st := map[string]any{
			"enabled":        s.st.GetSetting(SettingBridgeEnabled, "") == "on",
			"transport":      s.st.GetSetting(SettingBridgeTransport, SettingBridgeTransportWS),
			"credentials_ok": strings.TrimSpace(s.st.GetSetting(SettingBridgeAppID, "")) != "" && s.st.GetSetting(SettingBridgeAppSecret, "") != "",
			"ws_connected":   wsConnected,
			"ws_last_error":  wsErr,
			"mode":           s.st.GetSetting(SettingBridgeMode, "chat"),
			"agent_ready":    s.st.GetSetting(SettingSystemModel, "") != "",
			"chat_ready":     s.st.GetSetting(SettingBridgeModel, "") != "",
			"notify_chat_id": strings.TrimSpace(s.st.GetSetting(SettingNotifyFeishuChatID, "")),
			"alert_enabled":  s.st.GetSetting(SettingAlertEnabled, "") == "on",
			"report_enabled": s.st.GetSetting(SettingReportEnabled, "") == "on",
		}
		b, _ := json.Marshal(st)
		step.Detail = string(b)
		step.Summary = fmt.Sprintf("飞书整合：启用=%v 接入=%s 长连接=%v 模式=%s", st["enabled"], st["transport"], wsConnected, st["mode"])

	case "export_backup":
		backup, err := s.st.ExportAll()
		if err != nil {
			return fail("导出失败：%v", err)
		}
		b, _ := json.MarshalIndent(backup, "", "  ")
		name := "backup-agent-" + time.Now().Format("20060102-150405") + ".json"
		path := filepath.Join(s.cfg.DataDir, name)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return fail("写入备份文件失败：%v", err)
		}
		step.Summary = fmt.Sprintf("已导出全量配置备份到数据目录：%s（%d 字节）", name, len(b))

	default:
		return fail("未知工具：%s", action)
	}
	return step
}

// applyAgentSettings 把声明式 settings 字典热生效到 store。
// 协议合一：模型可在最终 reply 的 settings 字段里直接声明要改的设置项，
// 后端在此一次性写入并触发 reloadOptions / refreshBalance，与对话同时完成。
// 同一个实现也供 save_settings 工具复用，保证两条路径行为一致。
func (s *Server) applyAgentSettings(settings map[string]any) agentStep {
	step := agentStep{Action: "save_settings", Params: settings, OK: true}
	if len(settings) == 0 {
		step.OK = false
		step.Error = "没有要修改的设置项"
		return step
	}
	payload := make(map[string]string, len(settings))
	for k, v := range settings {
		switch t := v.(type) {
		case string:
			payload[k] = t
		case bool, float64:
			payload[k] = fmt.Sprint(t)
		default:
			b, _ := json.Marshal(t)
			payload[k] = string(b)
		}
	}
	for k, v := range payload {
		if err := s.st.SetSetting(k, v); err != nil {
			step.OK = false
			step.Error = fmt.Sprintf("保存设置 %s 失败：%v", k, err)
			return step
		}
	}
	s.reloadOptions()
	s.refreshBalance()
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	step.Summary = "已修改并热生效：" + strings.Join(keys, ", ")
	return step
}
