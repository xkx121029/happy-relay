package api

import (
	"encoding/json"
	"regexp"
	"strings"

	"happy-relay/internal/relay"
)

// 本文件是「一体式接入流程」的状态机与引导卡（ask）兜底。
//
// 主流程：粘贴 URL → 要秘钥 → probe_upstream 探测 → 勾选模型 → 建渠道 + 建模型。
// 这条链路每一步都依赖模型老老实实给 ask 卡；只要它少写一个字段，
// 用户就卡在「没有下一步可点」的死路上。所以卡片的最终解释权在后端。

// wantSecretRe 判断回复是否在向用户要秘钥（用于补 secret 引导卡）。
var wantSecretRe = regexp.MustCompile(`(?i)(秘钥|密钥|api[\s_-]?key|token)`)

// secretHandoffRe 判断用户这条消息是不是「刚把秘钥交过来」。
// 引导卡的秘钥提交会带上"秘钥："前缀，正是探测前的那个交接点。
var secretHandoffRe = regexp.MustCompile(`^秘钥[:：]\s*\S+`)

// autoAllRe 用户明确说了"全都要/直接接入/不用问我"，此时不该再挡选择卡。
var autoAllRe = regexp.MustCompile(`全部|全都|所有模型|直接(接入|创建|保存)|不用问|自动(接入|创建)`)

// rawAskKind 供日志用：打印模型原始给的 ask.kind（归一化前的值）。
func rawAskKind(a *agentAsk) string {
	if a == nil {
		return ""
	}
	return a.Kind
}

// awaitingChoice 判断本轮是否处于「刚拿到秘钥、还没让用户选模型」的阶段。
// 模型常在这时候自作主张跳过选项卡直接建渠道+存模型，用户失去了选择权；
// 这里按流程强制：必须先出 choice 引导卡，收到用户选择后才允许落库。
func awaitingChoice(history []relay.ChatMessage) bool {
	if len(history) == 0 {
		return false
	}
	last := history[len(history)-1]
	if last.Role != "user" || !secretHandoffRe.MatchString(strings.TrimSpace(last.Content)) {
		return false
	}
	return !autoAllRe.MatchString(last.Content)
}

// historyProbed 判断历史里是否已经发生过 probe_upstream 探测。
// 探测成功意味着「一体式接入流程」已经进入建渠道阶段：此时若模型直接
// 给出最终回复却没调任何写入工具，无论它措辞如何（"已为你接入"、
// "接入完成"……），都属于只说不做，必须回灌催它真正落库。
func historyProbed(history []relay.ChatMessage) bool {
	for _, msg := range history {
		if strings.Contains(msg.Content, "probe_upstream") {
			return true
		}
	}
	return false
}

// repairAsk 给模型的引导卡做三件事：
//  1. 模型说要秘钥却没给卡 → 补一张 secret 卡（粘贴 URL 后的第一道门）；
//  2. 模型说让用户选模型却没给卡，或给了空/对不上的选项 → 用最近一次探测到的
//     模型清单补一张 multi choice 卡（探测结果才是唯一权威来源）；
//  3. 已经带了能用的卡 → 原样返回，不干预。
//
// 返回 nil 表示「不需要挂卡」。
func (s *Server) repairAsk(ask *agentAsk, reply string, probeModels []string, needChoice, probed, wrote bool) *agentAsk {
	// 已经真动过手、并且汇报的是"完成"：这是终局答复，绝不能再挂引导卡
	//（否则用户会看到"接入完成"下面还摆着一个要填秘钥的框）。
	if ask == nil && wrote && doneClaimRe.MatchString(reply) {
		return nil
	}
	// 归一化 kind：模型有时写成 select/choice_list/input 之类，前端只认
	// secret/choice，值不对整张卡就渲染不出来（表现为流程"卡住不动"）。
	if ask != nil {
		switch strings.ToLower(strings.TrimSpace(ask.Kind)) {
		case "secret":
			ask.Kind = "secret"
		case "choice":
			ask.Kind = "choice"
		case "":
			// 缺 kind：按上下文补一个（下面统一处理）
		default:
			if len(probeModels) > 0 {
				ask.Kind = "choice"
			} else {
				ask.Kind = "secret"
			}
		}
	}
	if ask != nil && ask.Kind == "choice" && len(probeModels) > 0 {
		// 选项与探测清单不符时以清单为准：探测结果才是唯一权威来源。
		if !sameOptions(ask.Options, probeModels) {
			ask.Options = probeModels
			ask.Multi = true
			ask.Label = firstNonEmptyStr(ask.Label, "选择要接入的模型")
		}
		return ask
	}
	if ask != nil && ask.Kind == "choice" && len(probeModels) == 0 {
		// 没有探测结果却给出选项卡：这些选项一定是模型凭空编的（用户也还没给秘钥，
		// 根本无从探测）。丢掉它，直接改问秘钥，让流程回到正确的起点。
		return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
	}
	if ask != nil && ask.Kind == "secret" {
		return ask
	}
	// 没有可用的卡：按当前该要什么来补。
	if needChoice && len(probeModels) > 0 {
		return &agentAsk{
			Kind: "choice", Multi: true, Label: "选择要接入的模型",
			Options: probeModels,
		}
	}
	if wantSecretRe.MatchString(reply) {
		return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
	}
	// 兜底：回复没有实质内容（空、只有引号或标点）——实测模型偶尔会回一句
	// `""` 之类的退化内容，用户就卡在"没有下一步可点"的死路上。
	// 只要上下文明显处在接入流程，就给一张能推进的卡。
	if isDegenerateReply(reply) && (len(probeModels) > 0 || needChoice || probed) {
		if len(probeModels) > 0 && needChoice {
			return &agentAsk{Kind: "choice", Multi: true, Label: "选择要接入的模型", Options: probeModels}
		}
		return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
	}
	return nil
}

// isDegenerateReply 判断回复是否没有实质内容：去掉空白、引号、常见标点后几乎为空。
func isDegenerateReply(reply string) bool {
	cleaned := strings.TrimSpace(reply)
	cleaned = strings.Trim(cleaned, "\"'“”「」『』` \t\r\n")
	cleaned = strings.Trim(cleaned, "。.，,、；;：:-—…!！?？")
	return len([]rune(strings.TrimSpace(cleaned))) < 4
}

// sameOptions 判断模型给的选项是否已经覆盖了探测清单（顺序无关、忽略大小写）。
func sameOptions(got, want []string) bool {
	if len(got) == 0 {
		return false
	}
	set := make(map[string]bool, len(got))
	for _, g := range got {
		set[strings.ToLower(strings.TrimSpace(g))] = true
	}
	for _, w := range want {
		if !set[strings.ToLower(strings.TrimSpace(w))] {
			return false
		}
	}
	return true
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// probeModelIDs 从 probe_upstream 的 Detail JSON 里取出模型 id 清单。
func probeModelIDs(detail string) []string {
	if strings.TrimSpace(detail) == "" {
		return nil
	}
	var res probeResult
	if err := json.Unmarshal([]byte(detail), &res); err != nil {
		return nil
	}
	return modelIDsOf(res.Models)
}

// probeModelIDsFromHistory 从历史里的探测结果回捞模型清单：
// 探测发生在上一轮请求时，本轮的 history 仍带着那份工具结果。
func probeModelIDsFromHistory(history []relay.ChatMessage) []string {
	const key = `"models"`
	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		// 工具结果是以 [工具结果] 开头的 user 消息，探测清单就在其中。
		if msg.Role != "user" || !strings.Contains(msg.Content, "[工具结果]") {
			continue
		}
		idx := strings.Index(msg.Content, key)
		if idx < 0 {
			continue
		}
		// 工具结果是一大段 JSON，这里只截出 models 数组本身（括号配平，跳过字符串内的括号）。
		rest := msg.Content[idx+len(key):]
		start := strings.Index(rest, "[")
		if start < 0 {
			continue
		}
		if arr, ok := matchJSONArray(rest[start:]); ok {
			var models []probeModel
			if json.Unmarshal([]byte(arr), &models) == nil && len(models) > 0 {
				return modelIDsOf(models)
			}
		}
	}
	return nil
}

// matchJSONArray 从 s 开头截出一个完整的 JSON 数组字面量。
func matchJSONArray(s string) (string, bool) {
	depth := 0
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' {
				i++
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return s[:i+1], true
			}
		}
	}
	return "", false
}

func modelIDsOf(models []probeModel) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
