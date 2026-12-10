package oai

// Anthropic Messages 风格 SSE → OpenAI chunk 流的通用翻译器。
//
// 适用上游：协议是 /messages（Anthropic），SSE 事件为
// message_start / content_block_start / content_block_delta /
// message_delta / message_stop 的账号渠道（minimax、codearts 等）。
// 中继聚合层只认 OpenAI 分片，渠道在 channel.Stream.Translate 里挂本函数。

import (
	"encoding/json"
	"io"
	"strings"

	"happy-relay/internal/account/util"
)

// TranslateAnthropicSSE 把 Anthropic SSE 事件流翻译成 OpenAI chunk 写入 w。
func TranslateAnthropicSSE(w io.Writer, r io.Reader, model string) error {
	id := "chatcmpl-anthropic-" + util.RandHex(6)
	roleSent := false
	var finish any
	// input_tokens 在 message_start，output_tokens 在 message_delta，最后合并输出。
	var promptTokens, completionTokens int

	sendDelta := func(delta map[string]any, fin any) error {
		if !roleSent {
			delta["role"] = "assistant"
			roleSent = true
		}
		return EmitDelta(w, id, model, delta, fin)
	}

	return ScanSSE(r, func(ev SSEEvent) error {
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			return nil
		}
		typ := m["type"]
		if typ == "" {
			typ = ev.Event
		}
		switch typ {
		case "message_start":
			if msg, ok := m["message"].(map[string]any); ok {
				if u, ok := msg["usage"].(map[string]any); ok {
					promptTokens = intOf(u["input_tokens"])
				}
			}
		case "content_block_start":
			idx := intOf(m["index"])
			blk, _ := m["content_block"].(map[string]any)
			if str(blk["type"]) != "tool_use" {
				return nil
			}
			return sendDelta(map[string]any{
				"tool_calls": []any{map[string]any{
					"index": idx, "type": "function",
					"id":   str(blk["id"]),
					"function": map[string]any{
						"name":      str(blk["name"]),
						"arguments": "",
					},
				}},
			}, nil)
		case "content_block_delta":
			idx := intOf(m["index"])
			delta, _ := m["delta"].(map[string]any)
			switch str(delta["type"]) {
			case "text_delta":
				if t := str(delta["text"]); t != "" {
					return sendDelta(map[string]any{"content": t}, nil)
				}
			case "thinking_delta":
				if t := str(delta["thinking"]); t != "" {
					return sendDelta(map[string]any{"reasoning_content": t}, nil)
				}
			case "input_json_delta":
				if pj := str(delta["partial_json"]); pj != "" {
					return sendDelta(map[string]any{
						"tool_calls": []any{map[string]any{
							"index":    idx,
							"function": map[string]any{"arguments": pj},
						}},
					}, nil)
				}
			}
		case "message_delta":
			d := map[string]any{}
			if delta, ok := m["delta"].(map[string]any); ok {
				if fr := anthropicFinish(str(delta["stop_reason"])); fr != "" {
					finish = fr
				}
			}
			if u, ok := m["usage"].(map[string]any); ok {
				completionTokens = intOf(u["output_tokens"])
			}
			if err := sendDelta(d, finish); err != nil {
				return err
			}
			if promptTokens+completionTokens > 0 {
				return EmitUsage(w, id, model, Usage{
					PromptTokens:     promptTokens,
					CompletionTokens: completionTokens,
					TotalTokens:      promptTokens + completionTokens,
				})
			}
			return nil
		case "error":
			msg := str(m["message"])
			if msg == "" {
				b, _ := json.Marshal(m)
				msg = string(b)
			}
			return Emit(w, map[string]any{
				"error": map[string]any{
					"message": msg,
					"type":    "upstream_error",
				},
			})
		}
		return nil
	})
}

// anthropicFinish 把 Anthropic stop_reason 映射成 OpenAI finish_reason。
func anthropicFinish(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		if reason != "" {
			return "stop"
		}
		return ""
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func intOf(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}
