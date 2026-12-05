package api

import (
	"encoding/json"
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

// isWriteAction 判断是否为会改动数据的写入类工具。
func isWriteAction(a string) bool {
	switch a {
	case "save_provider", "save_model", "save_key", "save_skill", "save_settings":
		return true
	}
	return false
}

// replyNudge 判断最终回复是否需要纠偏回灌，返回催促文案（不需要则返回空串）。
// stepsSoFar 是本轮请求已执行的工具步数：声称失败但一步没调，必然是臆测。
// wrote 表示本轮请求是否真正执行过写入类工具：声称「已创建/接入完成」却没动手，同样是臆测。
func replyNudge(turn agentTurn, stepsSoFar int, wrote bool) string {
	switch {
	case failClaimRe.MatchString(turn.Reply) && stepsSoFar == 0:
		return "你声称操作失败，但本轮还没有调用过任何工具，这是臆测。请立刻实际调用对应工具（输出 action），并根据真实执行结果回复。"
	case doneClaimRe.MatchString(turn.Reply) && !wrote:
		return "你声称已创建/接入/保存完成，但本轮从未执行过任何写入类工具（save_provider/save_model/save_key/save_skill/save_settings），这是臆测。请立刻实际调用对应工具完成操作，再根据真实执行结果回复。"
	case replyPromisesRe.MatchString(turn.Reply):
		return "你的回复只是预告了要调用工具（或正在执行），但没有真正调用。请立刻输出 {\"think\":...,\"action\":\"工具名\",\"params\":{...}} 执行该操作，不要再用 reply 预告。"
	case turn.Ask == nil && askRequiredRe.MatchString(turn.Reply):
		return "你在要求用户提供信息或做选择，但没有附带 ask 引导卡。请重新输出 reply 并带上 ask 字段（kind=secret 或 choice，choice 的 options 必须来自上文工具结果里的清单）。"
	}
	return ""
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
// 除标准的单个 JSON 对象外，还兜底两类实测高频畸形：
//  1. 模型把一条指令拆成多个顶层对象：{"think":…}\n{"action":…}，字段分散在多个对象里；
//  2. 对象尾部带尾随逗号：{"think":"…",}（严格 JSON 非法）。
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
		return agentTurn{}, "", false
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
		return agentTurn{}, "", false
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return agentTurn{}, "", false
	}
	text := string(b)
	if t, ok := decodeAgentTurn(text); ok {
		return t, text, true
	}
	return agentTurn{}, "", false
}

func decodeAgentTurn(text string) (agentTurn, bool) {
	var t agentTurn
	if json.Unmarshal([]byte(text), &t) != nil {
		return t, false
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
