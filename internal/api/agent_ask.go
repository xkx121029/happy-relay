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

// demandSecretRe 判断回复是否在「向用户索要」秘钥。
//
// 旧版是 (秘钥|密钥|api key|token) 裸匹配：回复里只要出现这些词就补一张
// 秘钥输入框。实测后果很糟——模型解释「这个服务需要 API key」、回答
// 「秘钥怎么配」、叙述「我没有你的 token」，界面都会莫名弹出输入框，
// 用户以为流程卡在了要秘钥这一步，反复填也推进不下去。
// 现在必须同时出现「祈使/询问」语式，且排除否定语境。
var demandSecretRe = regexp.MustCompile(`(?i)` +
	`(?:把|将|粘贴|提供|输入|填写|发送|发我|给我|告诉我|补充|补上)[^。！？!?\n]{0,24}(?:秘钥|密钥|api[\s_-]?key|sk-)` +
	`|(?:秘钥|密钥|api[\s_-]?key)[^。！？!?\n]{0,12}(?:是|在哪|多少|发一下|提供一下|给我|是什么|呢)` +
	`|(?:请|麻烦)[^。！？!?\n]{0,14}(?:秘钥|密钥|api[\s_-]?key|sk-)`)

// noSecretNeededRe 否定语境：提到这些词但明确表示不需要，此时绝不能补卡。
var noSecretNeededRe = regexp.MustCompile(`(?i)(?:不需要|无需|不用|不必|已经有|已有|不需要再|无需再)[^。！？!?\n]{0,14}(?:秘钥|密钥|api[\s_-]?key|token)`)

// wantsSecret 判断回复是否真的在索要秘钥（而不是仅仅提到这个词）。
func wantsSecret(reply string) bool {
	if noSecretNeededRe.MatchString(reply) {
		return false
	}
	return demandSecretRe.MatchString(reply)
}

// upstreamURLRe 识别对话里出现过的上游地址。
var upstreamURLRe = regexp.MustCompile(`(?i)https?://[^\s"'）)，。]+`)

// inUpstreamFlow 判断对话是否处在「接入某个上游服务」这件事上。
//
// 给「凭一句回复就补 secret 卡」加这道门槛：闲聊里提到 API key 不该弹输入框。
// 判据是历史里出现过上游地址、或用户刚交过秘钥（说明流程进行中）。
func inUpstreamFlow(history []relay.ChatMessage) bool {
	for _, m := range history {
		if secretHandoffRe.MatchString(strings.TrimSpace(m.Content)) {
			return true
		}
		if upstreamURLRe.MatchString(m.Content) {
			return true
		}
	}
	return false
}

// allLookLikeModelIDs 粗判一组选项是不是「上游模型 id 清单」。
//
// 用途：没探测过上游时，模型给出选择卡有两种可能——
//   - 编造的模型清单（用户勾了也建不出来，必须改成要秘钥）；
//   - 正常业务询问（「选方案 1 还是方案 2」），必须原样保留。
//
// 模型 id 基本是 ASCII + 版本号/供应商前缀（gpt-4o、deepseek-chat、glm-4.7、
// qwen2.5:7b），业务选项基本是中文短句。按这个差异区分，避免把正常的选择卡
// 误改成秘钥框（这正是「总是弹出秘钥输入框」的直接原因）。
func allLookLikeModelIDs(opts []string) bool {
	if len(opts) == 0 {
		return false
	}
	for _, o := range opts {
		if !looksLikeModelID(o) {
			return false
		}
	}
	return true
}

func looksLikeModelID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > 80 {
		return false
	}
	lower := strings.ToLower(s)
	// 含空白的基本是自然语言选项（"Option A: merge in place"），不是模型 id。
	if strings.ContainsAny(lower, " \t") {
		return false
	}
	if strings.ContainsAny(lower, "-:/@") {
		return true
	}
	letters := 0
	for _, c := range lower {
		if c >= 0x4e00 && c <= 0x9fff {
			return false // 含中文：是业务选项，不是模型 id
		}
		if c >= 'a' && c <= 'z' {
			letters++
		}
	}
	return letters >= 2
}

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
//
// 重要边界：模型自己给出的 choice 卡，只有在「选项明显是编造的模型清单」时才会
// 被改掉。业务性质的询问（选方案 A/B、要不要继续）必须原样保留——早期版本
// 无条件把「没探测过的 choice 卡」改成 secret 卡，导致用户问「选哪个方案」
// 也会弹出秘钥输入框。
func (s *Server) repairAsk(ask *agentAsk, reply string, probeModels []string, needChoice, probed, wrote bool, history []relay.ChatMessage) *agentAsk {
	// 已经真动过手、并且汇报的是"完成"：这是终局答复，绝不能再挂引导卡
	//（否则用户会看到"接入完成"下面还摆着一个要填秘钥的框）。
	if wrote && doneClaimRe.MatchString(reply) {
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
			if len(ask.Options) > 0 {
				ask.Kind = "choice"
			} else {
				ask.Kind = "secret"
			}
		default:
			if len(probeModels) > 0 || len(ask.Options) > 0 {
				ask.Kind = "choice"
			} else {
				ask.Kind = "secret"
			}
		}
	}

	// ---------- 模型给了选择卡 ----------
	if ask != nil && ask.Kind == "choice" {
		// 有探测清单且流程已到选模型这一步：以清单为准。
		if len(probeModels) > 0 && (needChoice || probed) {
			if !sameOptions(ask.Options, probeModels) {
				ask.Options = probeModels
				ask.Multi = true
				ask.Label = firstNonEmptyStr(ask.Label, "选择要接入的模型")
			}
			return ask
		}
		// 没探测过：只有「选项全都是模型 id 形状」才认定是编造，改问秘钥。
		if len(probeModels) == 0 && allLookLikeModelIDs(ask.Options) {
			return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
		}
		// 业务询问（选方案、要不要继续）→ 原样保留。
		if len(ask.Options) > 0 {
			return ask
		}
		// 有卡但没选项：退化成按上下文补一张能用的。
		if len(probeModels) > 0 {
			ask.Options = probeModels
			ask.Multi = true
			ask.Label = firstNonEmptyStr(ask.Label, "选择要接入的模型")
			return ask
		}
		return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
	}

	// ---------- 模型给了秘钥卡 ----------
	if ask != nil && ask.Kind == "secret" {
		return ask
	}

	// ---------- 模型没给卡：按当前该要什么来补 ----------
	if needChoice && len(probeModels) > 0 {
		return &agentAsk{
			Kind: "choice", Multi: true, Label: "选择要接入的模型",
			Options: probeModels,
		}
	}
	// 凭一句回复补秘钥卡：既要真的在索要，又要确实处在接入流程里。
	// 少了后半条，闲聊里提一句 token 就会弹输入框。
	if wantsSecret(reply) && inUpstreamFlow(history) {
		return &agentAsk{Kind: "secret", Label: "粘贴该服务的 API 秘钥", Placeholder: "sk-…"}
	}
	// 兜底：回复没有实质内容（空、只有引号或标点）——实测模型偶尔会回一句
	// `""` 之类的退化内容，用户就卡在"没有下一步可点"的死路上。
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
