package relay

// ---------- 前置提示词（模型配置的 system_prompt）----------
//
// 背景：面板上给模型配了「前置提示词」后，用户发现不生效。
// 根因在组包阶段把注入丢掉了：
//
//	engine 注入到 in.Messages（结构化消息）
//	    ↓
//	buildBody 组包：body 来自 in.Raw（客户端原始 JSON）
//	    ↓
//	if body["messages"] 不存在才用 in.Messages —— 而 /v1/chat/completions
//	的请求体必然带 messages，于是 in.Messages 里的注入被静默丢弃。
//
// 结果：system_prompt 只在 Anthropic / Gemini / template 渠道生效，
// 在 OpenAI 兼容（占绝大多数场景）上完全失效。
//
// 修复：injectSystemPrompt 把注入结果**同步回写**到 in.Raw["messages"]，
// 于是两条组包路径（OpenAI 走 Raw、Anthropic/Gemini 走 in.Messages）都能拿到。
//
// 语义约定（会影响既有用户，故写明）：
//   - 「前置」= 放在对话最前面。客户端自带 system 消息时，
//     模型配置的提示词排在客户端 system **之前**，两者合并成一条 system。
//     之前的实现是「客户端有 system 就整条忽略模型配置」，等于二选一，
//     用户永远只能用上一个——这正是「配了不生效」的另一半原因。
//   - 原本有多条 system 时合并成一条。

import (
	"strings"
)

// isSystemRole 判断角色是否属于系统提示类。
// OpenAI 新协议用 developer 取代 system，Anthropic 用 system。
func isSystemRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system", "developer":
		return true
	}
	return false
}

// injectSystemPrompt 把模型配置的 system_prompt 注入到会话最前面。
//
// 客户端已有的 system 内容与模型配置提示词合并成一条 system（模型配置在前），
// 其余消息顺序与内容不变。合并结果同时写回 in.Messages 与 in.Raw["messages"]，
// 保证 OpenAI 兼容渠道（以 Raw 组包）也能带上。
//
// 幂等：重复调用不会叠加（比对 Raw 里已有的 system 内容）。
func injectSystemPrompt(sp string, in *ChatInput) {
	sp = strings.TrimSpace(sp)
	if sp == "" || in == nil {
		return
	}

	merged := mergeSystemPrompts(sp, systemContentsOf(in.Messages))
	if in.Raw != nil && rawHasSystemWith(in.Raw, merged) {
		// 已经注入过了，别叠加（重试 / 多上游切换会重复调用）。
		return
	}

	in.Messages = replaceSystemMessages(in.Messages, merged)
	syncRawSystem(in, merged)
}

// mergeSystemPrompts 把模型配置提示词与客户端 system 拼成一条。
// 模型配置在前（它是「前置提示词」），客户端 system 在后。
func mergeSystemPrompts(modelSP string, clientSys []string) string {
	parts := make([]string, 0, len(clientSys)+1)
	if modelSP != "" {
		parts = append(parts, modelSP)
	}
	for _, c := range clientSys {
		if c = strings.TrimSpace(c); c != "" {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, "\n\n")
}

// systemContentsOf 取出消息序列里所有系统提示的内容。
func systemContentsOf(msgs []ChatMessage) []string {
	var out []string
	for _, m := range msgs {
		if isSystemRole(m.Role) && strings.TrimSpace(m.Content) != "" {
			out = append(out, m.Content)
		}
	}
	return out
}

// replaceSystemMessages 把消息序列里的系统提示合并成一条，放在第一条 system 的位置。
// 没有 system 时在序列最前面补一条。
func replaceSystemMessages(msgs []ChatMessage, merged string) []ChatMessage {
	out := make([]ChatMessage, 0, len(msgs)+1)
	written := false
	for _, m := range msgs {
		if isSystemRole(m.Role) {
			if written {
				// 多条 system：合并成一条，后面的丢弃。
				continue
			}
			written = true
			cp := m
			cp.Role = "system"
			cp.Content = merged
			out = append(out, cp)
			continue
		}
		out = append(out, m)
	}
	if !written {
		out = append([]ChatMessage{{Role: "system", Content: merged}}, out...)
	}
	return out
}

// syncRawSystem 把合并后的 system 写回 in.Raw["messages"]。
//
// 这是 OpenAI 兼容渠道能生效的关键：那些适配器以 Raw 为基底组包
// （见 openai.go 的 buildBody），不回写的话注入会被客户端原始 messages 覆盖。
//
// 用 Raw 里原有的 map 就地改而不是整体序列化 in.Messages，是为了保住
// 客户端原样透传的字段（reasoning_content、name 等）。
func syncRawSystem(in *ChatInput, merged string) {
	if in == nil || in.Raw == nil {
		return
	}
	rawMsgs, ok := in.Raw["messages"].([]any)
	if !ok {
		// Raw 里本来就没有 messages（如程序化调用：agent、面板调试台），
		// 那条路径由 buildBody 的 in.Messages 兜底，无需同步。
		return
	}

	newRaw := make([]any, 0, len(rawMsgs)+1)
	written := false
	for _, mv := range rawMsgs {
		m, ok := mv.(map[string]any)
		if !ok {
			newRaw = append(newRaw, mv)
			continue
		}
		role, _ := m["role"].(string)
		if !isSystemRole(role) {
			newRaw = append(newRaw, mv)
			continue
		}
		if written {
			continue // 多条 system 合并成一条
		}
		written = true
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["role"] = "system"
		cp["content"] = merged
		newRaw = append(newRaw, cp)
	}
	if !written {
		newRaw = append([]any{map[string]any{"role": "system", "content": merged}}, newRaw...)
	}
	in.Raw["messages"] = newRaw
}

// rawHasSystemWith 判断 Raw 里的 system 消息是否已经包含目标内容。
func rawHasSystemWith(raw map[string]any, want string) bool {
	msgs, _ := raw["messages"].([]any)
	for _, mv := range msgs {
		m, ok := mv.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if !isSystemRole(role) {
			continue
		}
		content, _ := m["content"].(string)
		if content == want {
			return true
		}
	}
	return false
}
