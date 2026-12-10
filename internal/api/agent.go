package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
)

// ---------- 主 AI Agent：站内 OpenClaw ----------
//
// 主模型以「与用户相同的管理权限」执行工具：建模型、改渠道、改任意设置项、
// 管秘钥与技能……后端在一个请求里跑工具循环（AI 出 JSON 指令 → 执行 → 结果回灌 →
// 继续），最后返回给用户的既有最终答复也有每一步执行轨迹。
// 不可逆操作（删除/清空）要求 AI 先征得用户确认（params.confirm=true），双层保险。
//
// 代码按职责分文件，本文件只保留「协议类型 + HTTP 入口 + 循环调度」：
//   agent_prompt.go    系统提示词（行为契约）
//   agent_loop.go      单轮调用的自愈/预算/结果截断
//   agent_protocol.go  JSON 指令解析与纠偏文案
//   agent_ask.go       引导卡（ask）兜底与接入流程状态机
//   agent_tools.go     工具执行与落库、凭据脱敏

type agentMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type agentRequest struct {
	Messages []agentMessage `json:"messages"`
	Stream   bool           `json:"stream"`
}

// agentStep 是一次工具执行的轨迹，前端逐条展示。
type agentStep struct {
	Action  string         `json:"action"`
	Params  map[string]any `json:"params,omitempty"`
	OK      bool           `json:"ok"`
	Summary string         `json:"summary,omitempty"`
	Error   string         `json:"error,omitempty"`
	Detail  string         `json:"detail,omitempty"` // 完整原始结果，前端可展开查看（summary 已截断）
}

// agentAsk 是最终回复附带的交互引导卡：前端渲染成秘钥输入框/可点选的选项卡。
// 用户点选或提交后作为一条普通用户消息继续对话——流程与闲聊交织，互不阻塞。
type agentAsk struct {
	Kind        string   `json:"kind"`                  // secret=秘钥输入框 choice=选项卡
	Label       string   `json:"label,omitempty"`       // 引导文案（一句话说清要用户提供什么）
	Options     []string `json:"options,omitempty"`     // kind=choice 的候选项
	Multi       bool     `json:"multi,omitempty"`       // choice 是否允许多选
	Placeholder string   `json:"placeholder,omitempty"` // 输入框占位文案
}

type agentResponse struct {
	Reply       string      `json:"reply"`
	Steps       []agentStep `json:"steps"`
	SystemModel string      `json:"system_model"`
	LatencyMS   int64       `json:"latency_ms"`
	Ask         *agentAsk   `json:"ask,omitempty"` // 需要用户下一步输入时附带引导卡
}

type agentTurn struct {
	Think    string         `json:"think"`
	Action   string         `json:"action"`
	Params   map[string]any `json:"params"`
	Reply    string         `json:"reply"`
	Settings map[string]any `json:"settings"`
	Ask      *agentAsk      `json:"ask"`
}

// 循环收敛条件：不再限制工具调用轮数。
//
// 之前是「工具 8 轮 + 纠偏 3 轮」的硬上限，批量任务（一次建十几个模型、
// 清理一批渠道）经常做到一半就被截断，用户得反复发「继续」。
// 现在工具轮不设上限，靠下面三道真实约束收敛，都比轮数更贴近「该不该停」：
//   - ctx 取消：用户点停止立即生效；
//   - agentTotalBudget：整次请求的时间上限（慢模型也不会挂几十分钟）；
//   - agentStuckRounds：连续若干轮调用同一工具且参数、结果完全一致 → 判定无进展。
//
// 纠偏轮仍单独限额：模型反复不守协议时不值得无限催。
const (
	agentMaxNudgeRounds = 3
	agentTotalBudget    = 30 * time.Minute // 只在极端情况下兜底，正常任务远用不到
	agentStuckRounds    = 5                // 连续 N 轮完全相同的调用视为卡死
)

// handleAgentChat 主 AI 的工具循环入口。前端传完整对话历史，后端无状态。
func (s *Server) handleAgentChat(w http.ResponseWriter, r *http.Request) {
	var req agentRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if len(req.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "对话内容为空")
		return
	}
	systemModel := s.st.GetSetting(SettingSystemModel, "")
	if systemModel == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"尚未指定系统级 AI，请先在「设置 → 通用 → 系统级 AI 模型」里选择一个文本模型")
		return
	}
	// 不在这里预检主模型可用性：上游临时挂掉时 agentChatSelfHeal 会自动
	// 裁剪上下文/切换备用模型，比入口直接 502 体验好得多。

	history := make([]relay.ChatMessage, 0, len(req.Messages)+2)
	history = append(history, relay.ChatMessage{Role: "system", Content: agentSystemPrompt(s.agentFullAccess())})
	for _, msg := range req.Messages {
		role := msg.Role
		if role != "user" && role != "assistant" {
			role = "user"
		}
		if strings.TrimSpace(msg.Content) == "" {
			continue
		}
		history = append(history, relay.ChatMessage{Role: role, Content: msg.Content})
	}

	// 流式：每完成一步工具就实时推一个 step 事件，最终回复单独推 reply 事件。
	// 一轮工具最坏要 90s，中间没有任何字节写出，中间段反代/浏览器会主动断流；
	// 因此起一个心跳协程定期写 SSE 注释行，保持连接活跃。
	var sse *sseWriter
	stopBeat := func() {}
	if req.Stream {
		sse = newSSEWriter(w)
		sse.start()
		stopBeat = startSSEHeartbeat(sse, 15*time.Second)
	}
	defer stopBeat()

	finish := func(payload map[string]any) {
		stopBeat()
		if sse == nil {
			return
		}
		if payload != nil {
			_ = sse.send(payload)
		}
		sse.done()
	}

	emitFn := func(step agentStep) {
		if sse != nil {
			_ = sse.send(map[string]any{"type": "step", "step": step})
		}
	}
	resp, loopErr := s.agentCore(r.Context(), systemModel, history, emitFn)
	if loopErr != nil {
		if sse != nil {
			finish(map[string]any{"type": "error", "message": loopErr.Error()})
			return
		}
		// 非流式：把失败原因当最终答复返回，调用方能看到具体错误。
		writeJSON(w, http.StatusOK, &agentResponse{
			SystemModel: systemModel,
			Steps:       []agentStep{},
			Reply:       loopErr.Error(),
		})
		return
	}
	if sse != nil {
		finish(map[string]any{
			"type":         "reply",
			"reply":        resp.Reply,
			"ask":          resp.Ask,
			"system_model": systemModel,
			"latency_ms":   resp.LatencyMS,
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// agentCore 跑完整的 agent 工具循环：主模型出 JSON 指令 → 执行 → 结果回灌 → 继续。
// emitFn 在每步完成后回调（可为 nil），供流式推送；resp 里始终累计完整步骤。
// 返回 error 仅表示循环中途调用系统级 AI 失败（上游报错/限流等），此时没有可用答复。
// handleAgentChat（面板）与飞书桥（bridge_feishu.go）共用本实现，保证行为一致。
func (s *Server) agentCore(ctx context.Context, systemModel string, history []relay.ChatMessage, emitFn func(agentStep)) (*agentResponse, error) {
	resp := agentResponse{SystemModel: systemModel, Steps: []agentStep{}}
	start := time.Now()
	emitStep := func(step agentStep) {
		// 参数里可能带用户刚粘贴的秘钥：脱敏后再回传前端。否则明文会随 SSE
		// 事件下发，并最终写进浏览器 localStorage（见 agent_tools.go:redactParams）。
		if len(step.Params) > 0 {
			step.Params = redactParams(step.Params)
		}
		resp.Steps = append(resp.Steps, step)
		if emitFn != nil {
			emitFn(step)
		}
	}
	// 解析主模型上下文窗口：工具结果上限与输出 max_tokens 都按它自适应。
	resultCap := agentResultDefaultRunes
	if mSys, _, rerr := s.eng.ResolveAll(systemModel); rerr == nil {
		resultCap = agentResultCap(mSys)
	}

	reply := ""
	stopNote := ""
	wroteTool := false      // 本轮请求是否真正执行过写入类工具（防「口头汇报成功但没动手」）
	doneNudged := false     // 「声称成功」类纠偏只回灌一次，避免与只读任务的真实陈述死磕
	protocolNudged := false // 「未守 JSON 协议」补救只试一次，仍失败就按原文回复避免死循环
	markupNudged := false   // 「输出上游函数调用标记」单独给一次纠偏额度（与文案类协议破坏不同性质）
	probed := historyProbed(history)
	needChoice := awaitingChoice(history)
	installNudged := false // 接入流程「探测后未落库」纠偏只催一次
	lastProviderID := int64(0)
	lastProbeModels := probeModelIDsFromHistory(history)
	deadline := start.Add(agentTotalBudget)
	toolRounds, nudgeRounds := 0, 0
	canNudge := func() bool { return nudgeRounds < agentMaxNudgeRounds }
	// 无进展检测：同一动作 + 同一参数 + 同一结果连续出现，说明模型在原地打转
	//（典型是反复 list_models 却始终拿同一份数据、或反复重试一个必然失败的工具）。
	lastSig := ""
	stuckRounds := 0

	for round := 0; ; round++ {
		// 请求级止损：客户端断开或整体超时后不再发新的一轮，直接汇报已有结果。
		if ctx != nil && ctx.Err() != nil {
			stopNote = "请求已中断"
			break
		}
		if time.Now().After(deadline) {
			stopNote = fmt.Sprintf("本次请求已超过 %d 分钟上限", int(agentTotalBudget.Minutes()))
			break
		}
		// 轮数不再设限，历史会越滚越长：主动在超阈值时裁剪一次，
		// 避免每轮都先撞上下文溢出、再靠自愈重试兜底（白烧一次调用）。
		growLimit := agentHistoryKeep * 3
		if len(history) > growLimit {
			before := len(history)
			history = compactAgentHistory(history, agentHistoryKeep)
			log.Printf("[agent] round %d compacted history %d -> %d", round, before, len(history))
		}

		out, usedModel, callErr := s.agentChatSelfHeal(ctx, systemModel, history, emitStep)
		if callErr != nil {
			return nil, fmt.Errorf("系统级 AI 调用失败（含备用模型接力仍失败）：%w", callErr)
		}
		_ = usedModel
		turn, text, parsed := extractAgentTurn(out.Content)
		if !parsed {
			// 不守协议：把（剥壳后的）原文当最终回复，避免死循环。但首轮就
			// 「纯文本索要信息/预告工具」、或输出上游原生的函数调用标记
			// （<||DSML|| invoke …>、<|tool_call|> 等）是典型的格式破坏，
			// 回灌一次催促改用 JSON 指令再试；仍不守协议则按清洗后的正文回复。
			raw := strings.TrimSpace(out.Content)
			hasMarkup := agentMarkupRe.MatchString(raw)
			// 关键：绝不能把标记原样下发。前端 markdown 会把尖括号当 HTML
			// 吞掉一部分，用户看到的就是一坨残缺的 <||DSML||> 标签。
			reply = stripAgentMarkup(raw)
			tripProtocol := askRequiredRe.MatchString(reply) || replyPromisesRe.MatchString(reply) ||
				doneClaimRe.MatchString(reply) || agentJSONKeyRe.MatchString(reply)
			if canNudge() && ((hasMarkup && !markupNudged) || (tripProtocol && !protocolNudged)) {
				if hasMarkup && !markupNudged {
					markupNudged = true
				} else {
					protocolNudged = true
				}
				nudgeRounds++
				// 回灌剥壳后的正文而不是原始标记：让模型看见"自己的话"，
				// 但不要把坏格式再示范一遍给它（否则它会照着学）。
				ctxText := reply
				if ctxText == "" {
					ctxText = "(上一轮只输出了标记，没有正文)"
				}
				history = append(history, relay.ChatMessage{Role: "assistant", Content: ctxText})
				history = append(history, relay.ChatMessage{Role: "user", Content: agentProtocolNudge(hasMarkup)})
				continue
			}
			if reply == "" {
				// 剥壳后一个字都不剩：整轮只有标记没有正文，如实说明而不是给空白气泡。
				reply = "模型这一轮只输出了工具调用标记、没有给出可用内容，已丢弃。" +
					"请换个说法再发一次；若反复出现，可在「设置 → 系统级 AI」里换一个更守输出格式的模型。"
			}
			break
		}
		// 协议合一：最终回复可携带 settings，一次性完成「对话 + 热生效设置」。
		if len(turn.Settings) > 0 {
			emitStep(s.applyAgentSettings(turn.Settings))
		}

		if turn.Reply != "" && turn.Action == "" {
			// 兜底纠偏：模型偶尔「只说不做」（预告要调工具却不带 action）、
			// 要求用户选择却忘了带 ask 卡、或「声称创建/接入完成」却没调过写入
			// 工具。这类回复不发给用户，回灌系统催促让它在下一轮真正执行——
			// 流程不中断，用户无感。
			if canNudge() {
				nudge := replyNudge(turn, len(resp.Steps), wroteTool, inUpstreamFlow(history))
				if nudge != "" && doneClaimRe.MatchString(turn.Reply) {
					if doneNudged {
						nudge = "" // 同类纠偏只催一次，放行避免消耗轮次
					}
					doneNudged = true
				}
				// 结构性兜底：上文已探测成功，本轮却一个写入工具都没调就收尾——
				// 不管措辞如何，接入流程就是没落库，催它把渠道/模型真正建出来。
				if nudge == "" && probed && !wroteTool && !installNudged {
					nudge = "你上文已经完成上游探测，但本轮没有调用任何写入工具，接入流程并未真正落库。" +
						"如果用户已给出秘钥或选好了模型，必须输出 action=save_provider 建立渠道（用 probe 返回的规范化地址与用户给的秘钥），" +
						"再用 save_model 绑定所选模型，然后才汇报完成；如果用户只是要探测结果、不需要建渠道，直接汇报即可。"
					installNudged = true
				}
				if nudge != "" {
					nudgeRounds++
					history = append(history, relay.ChatMessage{Role: "assistant", Content: text})
					history = append(history, relay.ChatMessage{Role: "user", Content: "[系统提示] " + nudge + "\n请立即重新输出正确的 JSON 指令。"})
					continue
				}
			}
			reply = turn.Reply
			resp.Ask = turn.Ask // 引导卡随最终答复下发给前端
			// 引导卡兜底：模型只说要秘钥/要选择却没给 ask 时，按上下文自己补一张。
			// 这是「粘贴 URL → 填秘钥 → 勾模型」这条主流程能否走通的关键——
			// 不能因为模型少写一个字段就把用户卡死在半路。
			if fixed := s.repairAsk(turn.Ask, turn.Reply, lastProbeModels, needChoice, probed, wroteTool, history); fixed != nil {
				resp.Ask = fixed
			}
			// 最终回复留痕：排查「模型说了什么却没做/卡在哪」时最需要的就是这段。
			askInfo := "nil"
			if resp.Ask != nil {
				askInfo = fmt.Sprintf("kind=%s options=%d multi=%v", resp.Ask.Kind, len(resp.Ask.Options), resp.Ask.Multi)
			}
			log.Printf("[agent] final reply ask=[%s] rawAsk=%q reply=%.160s", askInfo, rawAskKind(turn.Ask), turn.Reply)
			break
		}

		// 流程硬约束：刚收到秘钥这一轮不许直接建渠道/存模型，先把模型清单
		// 做成 choice 引导卡交给用户勾选。模型自己跳过这一步等于剥夺用户选择权。
		if needChoice && (turn.Action == "save_provider" || turn.Action == "save_model") {
			blocked := agentStep{
				Action: turn.Action, Params: turn.Params, OK: false,
				Error: "用户刚提供秘钥，本轮禁止直接落库：请先把探测到的模型做成 choice 引导卡（多选）让用户勾选，" +
					"等用户提交选择后再调用 save_provider / save_model。",
			}
			log.Printf("[agent] round %d blocked action=%s (等待用户选择模型)", round, turn.Action)
			emitStep(blocked)
			// 纠偏额度用完：不再跟模型空转，直接把探测到的清单做成选择卡交给用户，
			// 让流程能往下走（否则用户看到的是「转圈后什么也没发生」）。
			if !canNudge() && len(lastProbeModels) > 0 {
				reply = "已探测到以下可用模型，请先勾选要接入的模型，我再按你的选择建渠道。"
				resp.Ask = &agentAsk{Kind: "choice", Multi: true, Label: "选择要接入的模型", Options: lastProbeModels}
				break
			}
			nudgeRounds++
			history = append(history, relay.ChatMessage{Role: "assistant", Content: text})
			history = append(history, relay.ChatMessage{
				Role:    "user",
				Content: "[工具结果] " + blocked.Error + "\n请改为输出带 ask（kind=choice, multi=true）的 reply，options 用 probe 返回的模型清单。",
			})
			continue
		}

		toolRounds++

		// 先纠正参数再执行：模型接着调 save_model 时常把 provider_id 填错
		// （旧 id、字符串、拍脑袋的数字），一律纠正成它刚建好的那个渠道。
		if turn.Action == "save_model" && lastProviderID > 0 {
			repairProviderIDs(turn.Params, lastProviderID)
		}

		step := s.agentExec(turn.Action, turn.Params)
		if isWriteAction(turn.Action) && step.OK {
			wroteTool = true
		}
		// 记住本轮刚建好的渠道 id，供后续 save_model 绑定使用。
		if turn.Action == "save_provider" && step.OK {
			if m := savedProviderIDRe.FindStringSubmatch(step.Summary); len(m) == 2 {
				if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
					lastProviderID = id
				}
			}
		}
		// 探测成功的模型清单是后续「让用户勾选」的唯一权威来源：
		// 既用于纠正模型编造的选项，也用于模型没给卡时兜底补卡。
		if turn.Action == "probe_upstream" && step.OK {
			if ids := probeModelIDs(step.Detail); len(ids) > 0 {
				lastProbeModels = ids
			}
		}
		log.Printf("[agent] round %d action=%s ok=%v err=%q", round, turn.Action, step.OK, step.Error)
		emitStep(step)

		// 轮数不设上限后，唯一需要防的是「原地打转」：模型反复用完全相同的
		// 参数调同一个工具、拿到完全相同的结果，却还在继续。这种情况不是
		// 任务长，而是它卡住了——继续跑只会把时间和上下文烧完。
		paramsJSON, _ := json.Marshal(turn.Params)
		sig := turn.Action + "|" + string(paramsJSON) + "|" +
			strconv.FormatBool(step.OK) + "|" + truncateStr(step.Error, 120)
		if sig == lastSig && lastSig != "" {
			stuckRounds++
		} else {
			stuckRounds = 0
			lastSig = sig
		}
		if stuckRounds >= agentStuckRounds {
			reply = fmt.Sprintf("连续 %d 次调用「%s」且参数与结果完全一致，判断为没有进展，已停下避免空转。"+
				"已完成的操作见上方时间线；如果确实还需要继续，请补充更具体的信息（比如目标名称）再发一次。", stuckRounds+1, turn.Action)
			break
		}

		// 工具结果回灌：assistant 的指令 + user 角色的结果标注。
		// 回灌完整结果（agentResultText，优先 Detail 全量 JSON），此前只回
		// 截断版 Summary（1.5k~3k 字符），列表类工具的结果模型永远看不全，
		// 导致它基于残缺数据继续决策或反复重查。
		history = append(history, relay.ChatMessage{Role: "assistant", Content: text})
		resultJSON, _ := json.Marshal(map[string]any{
			"ok":      step.OK,
			"summary": step.Summary,
			"result":  agentResultText(step, resultCap),
			"error":   step.Error,
		})
		history = append(history, relay.ChatMessage{
			Role:    "user",
			Content: "[工具结果] " + string(resultJSON) + "\n请继续：任务未完成就调用下一个工具，已完成就输出 reply。",
		})
	}

	resp.LatencyMS = time.Since(start).Milliseconds()
	if reply == "" {
		// 兜底文案要能自解释：停在哪、做了多少、怎么接着做。
		done := fmt.Sprintf("已执行 %d 步工具调用", len(resp.Steps))
		reason := "但没有给出最终答复"
		if stopNote != "" {
			reason = "因" + stopNote + "提前结束"
		}
		reply = done + "，" + reason + "。已完成的操作见上方时间线；需要继续请再发一条「继续」。"
	}
	resp.Reply = reply
	return &resp, nil
}
