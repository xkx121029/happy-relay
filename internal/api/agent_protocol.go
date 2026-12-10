package api

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
)

// 本文件是 Agent 的「协议层」：把主模型的自由文本输出解析成一条结构化指令，
// 并在模型没守协议/只说不做/谎报完成时给出纠偏文案。
//
// 之所以有这么多兜底：agent 的可靠性不取决于模型多聪明，而取决于协议被破坏时
// 后端能不能自己救回来——解析失败一次，用户看到的就是界面吐了一坨裸 JSON。

// replyPromisesRe 命中「预告式回复」：嘴上说正在/将要调用工具，实际没带 action。
var replyPromisesRe = regexp.MustCompile(`正在(探测|调用|执行|获取|检查)|将(通过|调用|执行|先|立即)|让我(来|先)|我先(调用|探测|查看|确认)|接下来(调用|探测|执行)`)

// askRequiredRe 命中「向用户索要输入但应带 ask 卡」的回复。
// 覆盖「粘贴/提供/填 Key」以及「把 Key 给我」这类更口语的说法。
var askRequiredRe = regexp.MustCompile(`请(您)?(勾选|选择|挑选|粘贴|提供|输入|填写|确认|核对|告知|回复|发|给)|把.{0,6}(秘钥|密钥|key|Key|KEY).{0,4}(给我|发我|贴上|提供)|需要.{0,4}(秘钥|密钥|api[_ ]?key)`)

// failClaimRe 命中「声称写操作失败」的回复（防止模型臆测失败而不实际调用工具）。
var failClaimRe = regexp.MustCompile(`(保存|创建|写入|删除|修改|接入|同步)(模型|渠道|秘钥|设置)?失败`)

// doneClaimRe 命中「声称写操作已完成」的回复（防止口头汇报成功但实际没调写入工具）。
var doneClaimRe = regexp.MustCompile(`(已|已经|成功|完成)(创建|接入|添加|保存|配置|写入)|(创建|接入|添加|保存|配置|写入)(完成|成功|好了?)`)

// agentJSONKeyRe 识别「输出了 JSON 指令的骨架但没解析成功」的畸形回复：
// 裸 {"think":…}、{"action":…}、{"reply":…} 都算。用于触发一次协议纠偏回灌，
// 避免把本该执行的指令原文当作最终答复展示给用户（表现为界面输出裸 JSON）。
var agentJSONKeyRe = regexp.MustCompile(`"(think|action|reply|params|settings|ask)"\s*:`)

// ---------- 上游原生「函数调用 / 工具调用标记」兼容 ----------
//
// 有些模型（实测 DeepSeek V4 系列最明显）在系统提示词里看到工具清单后，会
// 绕过约定的纯 JSON 协议，改用自己训练时见过的函数调用标记：
//
//	<||DSML|| tool_calls>
//	<||DSML|| invoke name="list_models">
//	<||DSML|| parameter name="limit" string="true">20</||DSML|| parameter>
//	</||DSML|| invoke>
//	</||DSML|| tool_calls>
//
// 也可能出现 <|tool_call|>、<function_calls>、<invoke>/<parameter> 等变体。
// 这类输出里没有花括号，extractAgentTurn 会判为「未解析」，于是整段标记被
// 当作最终答复交给前端——用户看到的是「裸的 <||DSML||> 标签」（markdown 渲染
// 还会把尖括号当 HTML 吞掉一部分，看起来更像乱码）。
//
// 处理原则：能认出结构就翻译成等价的 agentTurn 继续执行，用户完全不感知；
// 认不出结构也要把标记清洗掉再回复，绝不让标记本身出现在界面上。
var agentMarkupRe = regexp.MustCompile(`(?i)` + markupTagOpen + markupTagNames)

// markupTagOpen 是标记标签的公共开头：`<`（或 `</`）之后可能带 `|` 与 `DSML` 前缀
// 的任意排列，例如 `<||DSML|| invoke`、`<|/tool_call|>`、`<invoke`。
// 只有标签名命中白名单才会被认作标记，正文里的普通尖括号不受影响。
const markupTagOpen = `<\s*[|/\s]*(?:DSML[|/\s]*)?`

// markupTagNames 是会被当作文档结构标记剥掉的标签名白名单。
// 除了函数调用标记，还收了 ChatML 类控制符（<|im_end|>、<|endoftext|>）——
// 模型偶尔会把它们漏在正文里，显示出来同样是乱码。
//
// 注意 `calls?` 是单独一条：DeepSeek 有时把外层包成 `<||DSML|| calls>`
// （没有 tool_ 前缀），只写 tool_calls 会漏掉，于是兜底清洗后仍残留这对标签。
const markupTagNames = `(?:dsml|tool[_\-\s]?calls?|function[_\-\s]?calls?|calls?|invoke|parameter|im[_\-\s]?(?:end|start)|endoftext|eot[_\-\s]?id)\b`

var (
	// 一个 invoke 块：从开标签到对应的闭标签，允许跨行。
	markupInvokeRe = regexp.MustCompile(`(?is)` + markupTagOpen + `invoke\s+name\s*=\s*"([^"]*)"[^>]*>(.*?)` + markupTagOpen + `invoke\s*>`)
	// invoke 块内的一个参数：<||DSML|| parameter name="k" ...>v</||DSML|| parameter>
	markupParamRe = regexp.MustCompile(`(?is)` + markupTagOpen + `parameter\s+name\s*=\s*"([^"]*)"[^>]*>(.*?)` + markupTagOpen + `parameter\s*>`)
	// 任意形态的标记本身（开/闭标签），用于剥壳。
	markupAnyTagRe = regexp.MustCompile(`(?is)` + markupTagOpen + markupTagNames + `[^>]*>`)
)

// agentReservedFields 是 agentTurn 自身认识的字段名。invoke 的 name 命中它们
// 说明模型是在「用标记表达一个 JSON 对象」，否则 name 就是工具名。
var agentReservedFields = map[string]bool{
	"think": true, "action": true, "reply": true,
	"params": true, "settings": true, "ask": true,
}

// extractAgentMarkupTurn 把上游原生函数调用标记翻译成 agentTurn。
// 返回的 text 是规范 JSON，可直接回灌历史（避免标记继续污染后续轮次）。
//
// 两种子形态要分开处理：
//   - invoke name 是 agentTurn 的字段名（think/action/reply/…）：parameter 就是
//     该对象的顶层字段，例如 <invoke name="think">正文 + <parameter name="action">list_models。
//   - invoke name 是工具名：parameter 是工具入参，应整体落进 params。
func extractAgentMarkupTurn(content string) (agentTurn, string, bool) {
	if !agentMarkupRe.MatchString(content) {
		return agentTurn{}, "", false
	}
	for _, m := range markupInvokeRe.FindAllStringSubmatch(content, -1) {
		name := strings.TrimSpace(m[1])
		body := m[2]
		objectForm := agentReservedFields[name]
		top := map[string]any{}
		nested := map[string]any{}
		for _, pm := range markupParamRe.FindAllStringSubmatch(body, -1) {
			k := strings.TrimSpace(pm[1])
			if k == "" {
				continue
			}
			v := markupParamValue(pm[2])
			if objectForm {
				top[k] = v
			} else {
				nested[k] = v
			}
		}
		// 剥掉标签后剩下的正文：对 think/reply 是内容本身，
		// 对工具名 invoke 是模型给的入参说明。先整体剔除 parameter 块，
		// 否则参数值会混进 think（"要合并成… list_models {}" 这种脏正文）。
		stripped := strings.TrimSpace(markupAnyTagRe.ReplaceAllString(markupParamRe.ReplaceAllString(body, ""), ""))
		switch {
		case objectForm:
			if _, ok := top[name]; !ok && stripped != "" {
				top[name] = strings.TrimSpace(html.UnescapeString(stripped))
			}
		case name != "":
			top["action"] = name
			if len(nested) > 0 {
				top["params"] = nested
			}
			if _, ok := top["think"]; !ok && stripped != "" {
				top["think"] = strings.TrimSpace(html.UnescapeString(stripped))
			}
		}
		if turn, text, ok := agentTurnFromAny(top); ok {
			return turn, text, true
		}
	}
	return agentTurn{}, "", false
}

// markupParamValue 把参数原文字面量还原成合适的 Go 值：20 → 数字、true → 布尔、
// {...} → 对象、其余按字符串。留成字符串会让 paramsLimit 之类的数值校验失效
// （它只认 float64），表现为「模型明明传了 limit 却被按缺省值处理」。
func markupParamValue(raw string) any {
	v := strings.TrimSpace(html.UnescapeString(raw))
	if v == "" {
		return ""
	}
	var decoded any
	if json.Unmarshal([]byte(stripTrailingCommas(sanitizeJSONControlChars(v))), &decoded) == nil {
		return decoded
	}
	return v
}

// agentTurnFromAny 把「字段名 → 值」组装成规范 JSON 并解码。
// params/settings/ask 若是字符串，再尝试解析一层 JSON（标记里的参数值都是文本）。
func agentTurnFromAny(obj map[string]any) (agentTurn, string, bool) {
	for _, k := range []string{"params", "settings", "ask"} {
		s, ok := obj[k].(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(stripTrailingCommas(sanitizeJSONControlChars(s)))
		if s == "" {
			s = "{}"
		}
		var decoded any
		if json.Unmarshal([]byte(s), &decoded) == nil {
			obj[k] = decoded
		} else {
			delete(obj, k)
		}
	}
	if len(obj) == 0 {
		return agentTurn{}, "", false
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return agentTurn{}, "", false
	}
	text := string(b)
	t, ok := decodeAgentTurn(text)
	if !ok {
		return agentTurn{}, "", false
	}
	return t, text, true
}

// stripAgentMarkup 清洗掉所有函数调用标记，只留下可读正文。
// 兜底用：解析不出完整指令时，至少不能把标签原样甩到用户面前。
func stripAgentMarkup(s string) string {
	if !agentMarkupRe.MatchString(s) {
		return strings.TrimSpace(s)
	}
	out := markupAnyTagRe.ReplaceAllString(s, "")
	out = blankLinesRe.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// blankLinesRe 压缩连续空行，避免剥壳后留下大段空白。
var blankLinesRe = regexp.MustCompile(`\n[ \t]*(\n[ \t]*){2,}`)

// isWriteAction 判断是否为会改动数据的写入类工具。
func isWriteAction(a string) bool {
	switch a {
	case "save_provider", "save_model", "save_key", "save_skill", "save_settings", "toggle_provider":
		return true
	}
	return false
}

// replyNudge 判断最终回复是否需要纠偏回灌，返回催促文案（不需要则返回空串）。
// stepsSoFar 是本轮请求已执行的工具步数：声称失败但一步没调，必然是臆测。
// wrote 表示本轮请求是否真正执行过写入类工具：声称「已创建/接入完成」却没动手，同样是臆测。
// inFlow 表示对话确实处在「接入上游」流程里：闲聊中提一句 API key 不该被当成索要信息，
// 否则会触发纠偏、模型下一轮就补一张秘钥卡，用户看到的就是"又在要密钥"。
func replyNudge(turn agentTurn, stepsSoFar int, wrote bool, inFlow bool) string {
	switch {
	case failClaimRe.MatchString(turn.Reply) && stepsSoFar == 0:
		return "你声称操作失败，但本轮还没有调用过任何工具，这是臆测。请立刻实际调用对应工具（输出 action），并根据真实执行结果回复。"
	case doneClaimRe.MatchString(turn.Reply) && !wrote:
		return "你声称已创建/接入/保存完成，但本轮从未执行过任何写入类工具（save_provider/save_model/save_key/save_skill/save_settings），这是臆测。请立刻实际调用对应工具完成操作，再根据真实执行结果回复。"
	case replyPromisesRe.MatchString(turn.Reply):
		return "你的回复只是预告了要调用工具（或正在执行），但没有真正调用。请立刻输出 {\"think\":...,\"action\":\"工具名\",\"params\":{...}} 执行该操作，不要再用 reply 预告。"
	case inFlow && turn.Ask == nil && askRequiredRe.MatchString(turn.Reply):
		return "你在要求用户提供信息或做选择，但没有附带 ask 引导卡。请重新输出 reply 并带上 ask 字段（kind=secret 或 choice，choice 的 options 必须来自上文工具结果里的清单）。"
	}
	return ""
}

// agentProtocolNudge 是「整轮输出没被解析成指令」时回灌的纠偏文案。
// markup=true 表示命中了上游原生函数调用标记，要专门点明这里不是 function calling，
// 否则模型会以为是通道问题、继续用同一种格式重试。
func agentProtocolNudge(markup bool) string {
	if markup {
		return "[系统提示] 你的上一条输出使用了函数调用/工具调用专用标记（如 <||DSML||>、<|tool_call|>、<invoke>/<parameter>），" +
			"本站是纯文本通道，解析不了这类标记，已整段丢弃。这里没有原生 function calling——你只能输出纯 JSON 文本：" +
			"调工具用 {\"think\":\"...\",\"action\":\"工具名\",\"params\":{...}}，最终答复用 {\"think\":\"...\",\"reply\":\"...\"}，" +
			"需要用户给秘钥或做选择时再带 ask。严禁任何尖括号标记、XML 标签、tool_calls 字段或 markdown 代码围栏。请重新输出。"
	}
	return "[系统提示] 你的上一条回复没有遵循 JSON 指令协议（应为 {\"think\":...,\"action\":...} 或 {\"think\":...,\"reply\":...}）。" +
		"需要用户提供信息时必须带 ask 字段（kind=secret 或 choice）。若输出了多段 JSON 对象须合并成一个，" +
		"并去掉对象尾部的多余逗号。请重新输出正确的 JSON 指令。"
}

// sanitizeJSONControlChars 转义 JSON 字符串内部的裸控制字符（\n/\r/\t）。
// 只在「当前位于字符串内」时替换：用未转义的引号切换进出字符串状态，
// 结构位置的换行是合法空白、原样保留。修复模型 think 里带换行导致整条指令解析失败。
func sanitizeJSONControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	inStr, esc := false, false
	for _, r := range s {
		if !inStr {
			if r == '"' {
				inStr = true
			}
			b.WriteRune(r)
			continue
		}
		if esc {
			esc = false
			b.WriteRune(r)
			continue
		}
		switch r {
		case '\\':
			esc = true
			b.WriteRune(r)
		case '"':
			inStr = false
			b.WriteRune(r)
		case '\n':
			b.WriteString("\\n")
		case '\r':
			// 直接丢弃
		case '\t':
			b.WriteString("\\t")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// extractAgentTurn 从主模型输出里解析出一条 agentTurn。
// 除标准的单个 JSON 对象外，还兜底三类实测高频畸形：
//  1. 模型把一条指令拆成多个顶层对象：{"think":…}\n{"action":…}，字段分散在多个对象里；
//  2. 对象尾部带尾随逗号：{"think":"…",}（严格 JSON 非法）；
//  3. 模型改用上游原生的函数调用标记（<||DSML|| invoke …>、<|tool_call|> 等）表达指令。
//
// fast path 保持原行为（首个完整对象 + 控制字符容错），失败才走 slow path 扫描
// 所有顶层对象、逐个清洗后合并字段。返回 text 是回灌给模型的规范 JSON。
func extractAgentTurn(content string) (agentTurn, string, bool) {
	if text := extractJSONObject(content); text != "" {
		if t, ok := decodeAgentTurn(text); ok {
			return t, text, true
		}
		if fixed := sanitizeJSONControlChars(text); fixed != text {
			if t, ok := decodeAgentTurn(fixed); ok {
				return t, fixed, true
			}
		}
	}
	objects := splitTopLevelJSONObjects(content)
	if len(objects) == 0 {
		// 没有任何 JSON 对象时才试标记形态：正常 JSON 指令不该被标记解析抢走。
		return extractAgentMarkupTurn(content)
	}
	merged := map[string]json.RawMessage{}
	for _, obj := range objects {
		clean := stripTrailingCommas(sanitizeJSONControlChars(obj))
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(clean), &fields) != nil {
			continue
		}
		for k, v := range fields {
			merged[k] = v // 后出现覆盖先出现：action/params 通常在后一个对象
		}
	}
	if len(merged) == 0 {
		return extractAgentMarkupTurn(content)
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return extractAgentMarkupTurn(content)
	}
	text := string(b)
	if t, ok := decodeAgentTurn(text); ok {
		return t, text, true
	}
	return extractAgentMarkupTurn(content)
}

func decodeAgentTurn(text string) (agentTurn, bool) {
	var t agentTurn
	if json.Unmarshal([]byte(text), &t) != nil {
		return t, false
	}
	// 上游原生 tool_calls 的 JSON 形态：{"name":"list_models","arguments":{…}}。
	// 不含 action/reply 时按 name+arguments 解释，免得多走一轮纠偏。
	if t.Action == "" && t.Reply == "" {
		var raw map[string]json.RawMessage
		if json.Unmarshal([]byte(text), &raw) == nil {
			var name string
			if n, ok := raw["name"]; ok && json.Unmarshal(n, &name) == nil && name != "" {
				t.Action = name
				for _, k := range []string{"arguments", "parameters", "params"} {
					if v, ok := raw[k]; ok {
						_ = json.Unmarshal(v, &t.Params)
						break
					}
				}
			}
		}
	}
	return t, t.Action != "" || t.Reply != ""
}

// splitTopLevelJSONObjects 按花括号配对从 s 里依次截出所有完整的 {...} 对象，
// 跳过字符串内的括号与转义引号；不要求彼此相邻，中间可有换行/说明文字。
func splitTopLevelJSONObjects(s string) []string {
	var out []string
	depth, inStr, esc, start := 0, false, false, -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					out = append(out, s[start:i+1])
					start = -1
				}
			}
		}
	}
	return out
}

// stripTrailingCommas 删除字符串外、紧邻 } 或 ] 之前的逗号（含其间的空白），
// 修复模型常见的 {"action":"list_models",} 这类尾随逗号非法 JSON。
func stripTrailingCommas(s string) string {
	b := []byte(s)
	out := make([]byte, 0, len(b))
	inStr, esc := false, false
	for _, c := range b {
		if inStr {
			out = append(out, c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '}' || c == ']' {
			k := len(out)
			for k > 0 && (out[k-1] == ' ' || out[k-1] == '\n' || out[k-1] == '\r' || out[k-1] == '\t') {
				k--
			}
			if k > 0 && out[k-1] == ',' {
				out = append(out[:k-1], c)
				continue
			}
		}
		out = append(out, c)
	}
	return string(out)
}
