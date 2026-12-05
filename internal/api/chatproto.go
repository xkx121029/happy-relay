package api

// 对外多协议适配层：把 Anthropic Messages / Gemini generateContent 的请求翻译成
// 引擎内部的统一 ChatInput，再把统一输出写回各自协议。
//
// 设计要点：
//   - 协议适配只做「形状转换」，模型解析、熔断、限流、缓存、日志等全部复用 runChat。
//   - 每个请求持有独立的 codec 实例，因为流式状态（已开的 content block、累计用量）
//     是有状态的；绝不能把 codec 做成全局单例。
//   - OpenAI 是默认协议，保持原有字节级行为不变。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"happy-relay/internal/relay"
)

// chatCodec 是一种对外对话协议的编解码器。
type chatCodec interface {
	// Name 用于缓存键前缀，避免同一请求在 OpenAI/Anthropic/Gemini 之间串包。
	Name() string
	// Error 按协议格式写错误响应。extra 用来附加结构化细节（上游状态码、
	// 上游业务码、原始 body 等），不传就是一条纯消息。
	Error(w http.ResponseWriter, status int, kind, msg string, extra ...map[string]any)
	// Response 构造非流式响应体；withMeta 时携带调试台需要的上游信息。
	Response(out *relay.ChatOutput, usedModel, requested string, difficulty *relay.Difficulty, withMeta bool) map[string]any

	// StreamStart 写流式响应头（以及协议要求的首帧）。
	StreamStart(sse *sseWriter, id, model string)
	// StreamPrelude 抢发帧：OpenAI 用它先发 assistant role，另外两家忽略。
	StreamPrelude(sse *sseWriter, id, model string)
	// StreamChunk 写一条增量；needRole 只在 OpenAI 首个内容帧为真。
	StreamChunk(sse *sseWriter, d relay.StreamDelta, id, model string, needRole bool) error
	// StreamUsage 写用量；Anthropic 把它攒到 message_delta 里。
	StreamUsage(sse *sseWriter, id, model string, u relay.Usage) error
	// StreamEnd 写结束标记（finish_reason / stop_reason）。
	StreamEnd(sse *sseWriter, id, model, finishReason string) error
	// StreamError 在流内写错误。
	StreamError(sse *sseWriter, msg string) error
	// StreamDone 收尾：OpenAI 写 [DONE]，另外两家通常在 StreamEnd 里已结束。
	StreamDone(sse *sseWriter)
}

// chatCacheKey 给缓存键加协议前缀，避免同一请求在三种协议之间串包。
func chatCacheKey(codec chatCodec, model string, raw map[string]any) string {
	return cacheKey(codec.Name()+"|"+model, raw)
}

// ---------- OpenAI（默认，行为与原实现一致） ----------

type openAICodec struct{}

func (openAICodec) Name() string { return "openai" }
func (openAICodec) Error(w http.ResponseWriter, status int, kind, msg string, extra ...map[string]any) {
	writeErr(w, status, kind, msg, extra...)
}

func (openAICodec) Response(out *relay.ChatOutput, usedModel, requested string, difficulty *relay.Difficulty, withMeta bool) map[string]any {
	message := map[string]any{"role": "assistant", "content": out.Content}
	if out.Reasoning != "" {
		message["reasoning_content"] = out.Reasoning
	}
	if len(out.ToolCalls) > 0 {
		message["tool_calls"] = toolCallsJSON(out.ToolCalls)
	}
	resp := map[string]any{
		"id":      out.ID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   usedModel,
		"choices": []any{map[string]any{
			"index": 0, "message": message, "finish_reason": out.FinishReason,
		}},
	}
	if out.Usage.TotalTokens > 0 {
		resp["usage"] = usageMap(out.Usage)
	}
	if withMeta {
		if requested != usedModel {
			resp["requested"] = requested
		}
		if difficulty != nil {
			resp["difficulty"] = map[string]any{
				"score": difficulty.Score, "tier": difficulty.Tier, "reason": difficulty.Reason,
			}
		}
	}
	return resp
}

func (openAICodec) StreamStart(sse *sseWriter, _, _ string) { sse.start() }

func (openAICodec) StreamPrelude(sse *sseWriter, id, model string) {
	_ = sse.send(map[string]any{
		"id": id, "object": "chat.completion.chunk", "model": model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}},
	})
}

func (openAICodec) StreamChunk(sse *sseWriter, d relay.StreamDelta, id, model string, needRole bool) error {
	chunk := map[string]any{
		"id": id, "object": "chat.completion.chunk", "model": model,
	}
	delta := map[string]any{}
	if needRole {
		role := d.Role
		if role == "" {
			role = "assistant"
		}
		delta["role"] = role
	}
	if d.Content != "" {
		delta["content"] = d.Content
	}
	if d.Reasoning != "" {
		delta["reasoning_content"] = d.Reasoning
	}
	if len(d.ToolCalls) > 0 {
		delta["tool_calls"] = toolCallChunks(d.ToolCalls)
	}
	// finish_reason 统一由 StreamEnd 在收尾帧里写，避免各协议重复/提前发结束标记。
	chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
	if d.Usage != nil {
		chunk["usage"] = usageMap(*d.Usage)
	}
	if len(delta) == 0 && d.FinishReason == "" {
		return nil
	}
	return sse.send(chunk)
}

func (openAICodec) StreamUsage(sse *sseWriter, id, model string, u relay.Usage) error {
	if u.TotalTokens == 0 {
		return nil
	}
	return sse.send(map[string]any{
		"id": id, "object": "chat.completion.chunk", "model": model,
		"choices": []any{}, "usage": usageMap(u),
	})
}

func (openAICodec) StreamEnd(sse *sseWriter, id, model, fr string) error {
	return sse.send(map[string]any{
		"id": id, "object": "chat.completion.chunk", "model": model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": fr}},
	})
}

func (openAICodec) StreamError(sse *sseWriter, msg string) error {
	return sse.send(map[string]any{"error": map[string]any{"message": msg, "type": "upstream_error"}})
}

func (openAICodec) StreamDone(sse *sseWriter) { sse.done() }

// ---------- Anthropic Messages ----------

type anthropicCodec struct {
	started    bool
	id         string
	model      string
	openType   string
	openIndex  int
	toolBlocks map[int]int
	blockCount int
	usage      relay.Usage
	stopReason string
}

func newAnthropicCodec() *anthropicCodec {
	return &anthropicCodec{toolBlocks: map[int]int{}}
}

func (*anthropicCodec) Name() string { return "anthropic" }

func (*anthropicCodec) Error(w http.ResponseWriter, status int, kind, msg string, extra ...map[string]any) {
	inner := map[string]any{
		"type":    anthropicErrorType(kind, status),
		"message": msg,
	}
	if id := requestIDOf(w); id != "" {
		inner["request_id"] = id
	}
	mergeExtra(inner, extra)
	writeJSON(w, status, map[string]any{"type": "error", "error": inner})
}

func anthropicErrorType(kind string, status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "authentication_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusBadRequest:
		return "invalid_request_error"
	default:
		return "api_error"
	}
}

func anthropicStopReason(fr string) string {
	switch fr {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "stop", "":
		return "end_turn"
	default:
		return fr
	}
}

func jsonObject(s string) any {
	s = strings.TrimSpace(s)
	if s == "" {
		return map[string]any{}
	}
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		return v
	}
	return map[string]any{}
}

func (c *anthropicCodec) Response(out *relay.ChatOutput, usedModel, requested string, _ *relay.Difficulty, withMeta bool) map[string]any {
	blocks := make([]any, 0, 2+len(out.ToolCalls))
	if out.Reasoning != "" {
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": out.Reasoning})
	}
	if out.Content != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": out.Content})
	}
	for _, tc := range out.ToolCalls {
		blocks = append(blocks, map[string]any{
			"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": jsonObject(tc.Arguments),
		})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	resp := map[string]any{
		"id": out.ID, "type": "message", "role": "assistant", "model": usedModel,
		"content": blocks, "stop_reason": anthropicStopReason(out.FinishReason),
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  out.Usage.PromptTokens,
			"output_tokens": out.Usage.CompletionTokens,
		},
	}
	if withMeta && requested != usedModel {
		resp["requested"] = requested
	}
	return resp
}

func (c *anthropicCodec) StreamStart(sse *sseWriter, id, model string) {
	sse.start()
	c.started, c.id, c.model = true, id, model
	_ = sse.sendEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": id, "type": "message", "role": "assistant", "content": []any{}, "model": model,
			"stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
}

func (*anthropicCodec) StreamPrelude(*sseWriter, string, string) {}

func (c *anthropicCodec) openBlock(sse *sseWriter, typ string, extra map[string]any) int {
	if c.openType == typ {
		return c.openIndex
	}
	if c.openType != "" {
		_ = sse.sendEvent("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": c.openIndex,
		})
	}
	idx := c.blockCount
	c.blockCount++
	block := map[string]any{"type": typ}
	for k, v := range extra {
		block[k] = v
	}
	_ = sse.sendEvent("content_block_start", map[string]any{
		"type": "content_block_start", "index": idx, "content_block": block,
	})
	c.openType, c.openIndex = typ, idx
	return idx
}

func (c *anthropicCodec) StreamChunk(sse *sseWriter, d relay.StreamDelta, _, _ string, _ bool) error {
	if d.Reasoning != "" {
		c.openBlock(sse, "thinking", map[string]any{"thinking": ""})
		_ = sse.sendEvent("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": c.openIndex,
			"delta": map[string]any{"type": "thinking_delta", "thinking": d.Reasoning},
		})
	}
	if d.Content != "" {
		c.openBlock(sse, "text", map[string]any{"text": ""})
		_ = sse.sendEvent("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": c.openIndex,
			"delta": map[string]any{"type": "text_delta", "text": d.Content},
		})
	}
	for _, tc := range d.ToolCalls {
		idx, ok := c.toolBlocks[tc.Index]
		if !ok {
			idx = c.openBlock(sse, "tool_use", map[string]any{
				"id": tc.ID, "name": tc.Name, "input": map[string]any{},
			})
			c.toolBlocks[tc.Index] = idx
		}
		if tc.Arguments != "" {
			_ = sse.sendEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": idx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": tc.Arguments},
			})
		}
	}
	if d.FinishReason != "" {
		c.stopReason = anthropicStopReason(d.FinishReason)
	}
	return nil
}

func (c *anthropicCodec) StreamUsage(_ *sseWriter, _, _ string, u relay.Usage) error {
	c.usage = u
	return nil
}

func (c *anthropicCodec) StreamEnd(sse *sseWriter, _, _, fr string) error {
	if c.openType != "" {
		_ = sse.sendEvent("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": c.openIndex,
		})
		c.openType = ""
	}
	reason := c.stopReason
	if reason == "" {
		reason = anthropicStopReason(fr)
	}
	if len(c.toolBlocks) > 0 {
		reason = "tool_use"
	}
	_ = sse.sendEvent("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{"stop_reason": reason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": c.usage.CompletionTokens},
	})
	return sse.sendEvent("message_stop", map[string]any{"type": "message_stop"})
}

func (c *anthropicCodec) StreamError(sse *sseWriter, msg string) error {
	_ = sse.sendEvent("error", map[string]any{
		"type": "error", "error": map[string]any{"type": "api_error", "message": msg},
	})
	return sse.sendEvent("message_stop", map[string]any{"type": "message_stop"})
}

func (*anthropicCodec) StreamDone(*sseWriter) {}

// ---------- Gemini generateContent ----------

type geminiCodec struct{ usage relay.Usage }

func (*geminiCodec) Name() string { return "gemini" }

func (*geminiCodec) Error(w http.ResponseWriter, status int, _, msg string, extra ...map[string]any) {
	inner := map[string]any{"code": status, "message": msg, "status": http.StatusText(status)}
	if id := requestIDOf(w); id != "" {
		inner["request_id"] = id
	}
	mergeExtra(inner, extra)
	writeJSON(w, status, map[string]any{"error": inner})
}

func geminiFinishReason(fr string) string {
	switch fr {
	case "length":
		return "MAX_TOKENS"
	case "tool_calls":
		return "STOP"
	case "content_filter":
		return "SAFETY"
	case "stop", "":
		return "STOP"
	default:
		return strings.ToUpper(fr)
	}
}

func (c *geminiCodec) Response(out *relay.ChatOutput, usedModel, _ string, _ *relay.Difficulty, withMeta bool) map[string]any {
	parts := make([]any, 0, 2+len(out.ToolCalls))
	if out.Reasoning != "" {
		parts = append(parts, map[string]any{"text": out.Reasoning, "thought": true})
	}
	if out.Content != "" {
		parts = append(parts, map[string]any{"text": out.Content})
	}
	for _, tc := range out.ToolCalls {
		parts = append(parts, map[string]any{
			"functionCall": map[string]any{"name": tc.Name, "args": jsonObject(tc.Arguments)},
		})
	}
	resp := map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": parts},
			"finishReason": geminiFinishReason(out.FinishReason), "index": 0,
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":     out.Usage.PromptTokens,
			"candidatesTokenCount": out.Usage.CompletionTokens,
			"totalTokenCount":      out.Usage.TotalTokens,
		},
	}
	if usedModel != "" {
		resp["modelVersion"] = usedModel
	}
	if withMeta {
		resp["responseId"] = out.ID
	}
	return resp
}

func (*geminiCodec) StreamStart(sse *sseWriter, _, _ string) { sse.start() }
func (*geminiCodec) StreamPrelude(*sseWriter, string, string) {}

func (*geminiCodec) StreamChunk(sse *sseWriter, d relay.StreamDelta, _, _ string, _ bool) error {
	parts := make([]any, 0, 2+len(d.ToolCalls))
	if d.Reasoning != "" {
		parts = append(parts, map[string]any{"text": d.Reasoning, "thought": true})
	}
	if d.Content != "" {
		parts = append(parts, map[string]any{"text": d.Content})
	}
	for _, tc := range d.ToolCalls {
		parts = append(parts, map[string]any{
			"functionCall": map[string]any{"name": tc.Name, "args": jsonObject(tc.Arguments)},
		})
	}
	if len(parts) == 0 && d.FinishReason == "" {
		return nil
	}
	return sse.send(map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": parts}, "index": 0,
		}},
	})
}

func (c *geminiCodec) StreamUsage(_ *sseWriter, _, _ string, u relay.Usage) error {
	c.usage = u
	return nil
}

func (c *geminiCodec) StreamEnd(sse *sseWriter, _, _, fr string) error {
	return sse.send(map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{}},
			"finishReason": geminiFinishReason(fr), "index": 0,
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":     c.usage.PromptTokens,
			"candidatesTokenCount": c.usage.CompletionTokens,
			"totalTokenCount":      c.usage.TotalTokens,
		},
	})
}

func (*geminiCodec) StreamError(sse *sseWriter, msg string) error {
	return sse.send(map[string]any{
		"error": map[string]any{"code": 502, "message": msg, "status": "INTERNAL"},
	})
}

func (*geminiCodec) StreamDone(*sseWriter) {}

// ---------- 请求体翻译 ----------

// decodeAnthropicInput 把 Anthropic Messages 请求翻译成 OpenAI 兼容的 raw map。
func decodeAnthropicInput(raw map[string]any) (map[string]any, error) {
	out := map[string]any{}
	model, _ := raw["model"].(string)
	if model == "" {
		return nil, fmt.Errorf("缺少必填字段 model")
	}
	out["model"] = model
	if v, ok := raw["stream"].(bool); ok {
		out["stream"] = v
	}

	msgs := make([]any, 0, 4)
	if sys, ok := raw["system"]; ok {
		text := ""
		switch v := sys.(type) {
		case string:
			text = v
		case []any:
			for _, b := range v {
				if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
					s, _ := bm["text"].(string)
					text += s + "\n"
				}
			}
		}
		if text = strings.TrimRight(text, "\n"); text != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": text})
		}
	}

	items, _ := raw["messages"].([]any)
	if len(items) == 0 {
		return nil, fmt.Errorf("缺少必填字段 messages")
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if role == "assistant" {
			role = "assistant"
		} else {
			role = "user"
		}
		content := ""
		parts := make([]any, 0, 2)
		toolCalls := make([]any, 0, 2)
		blocks, _ := m["content"].([]any)
		if s, ok := m["content"].(string); ok {
			content = s
			blocks = []any{map[string]any{"type": "text", "text": s}}
		}
		for _, b := range blocks {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			switch bm["type"] {
			case "text":
				s, _ := bm["text"].(string)
				content += s
				parts = append(parts, map[string]any{"type": "text", "text": s})
			case "image":
				src, _ := bm["source"].(map[string]any)
				if src["type"] == "base64" {
					media, _ := src["media_type"].(string)
					data, _ := src["data"].(string)
					parts = append(parts, map[string]any{
						"type": "image_url", "image_url": map[string]any{
							"url": fmt.Sprintf("data:%s;base64,%s", media, data),
						},
					})
				} else if url, ok := src["url"].(string); ok {
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
				}
			case "tool_use":
				id, _ := bm["id"].(string)
				name, _ := bm["name"].(string)
				args, _ := json.Marshal(bm["input"])
				toolCalls = append(toolCalls, map[string]any{
					"id": id, "type": "function",
					"function": map[string]any{"name": name, "arguments": string(args)},
				})
			case "tool_result":
				id, _ := bm["tool_use_id"].(string)
				txt, _ := bm["content"].(string)
				if txt == "" {
					b, _ := json.Marshal(bm["content"])
					txt = string(b)
				}
				msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": id, "content": txt})
			}
		}
		if content != "" || len(parts) > 0 || len(toolCalls) > 0 {
			msg := map[string]any{"role": role, "content": content}
			if len(parts) > 1 || (len(parts) == 1 && parts[0].(map[string]any)["type"] != "text") {
				msg["content"] = parts
			}
			if len(toolCalls) > 0 {
				msg["tool_calls"] = toolCalls
			}
			msgs = append(msgs, msg)
		}
	}
	out["messages"] = msgs

	for src, dst := range map[string]string{
		"max_tokens": "max_tokens", "temperature": "temperature", "top_p": "top_p",
		"top_k": "top_k", "metadata": "user",
	} {
		if v, ok := raw[src]; ok {
			out[dst] = v
		}
	}
	if v, ok := raw["stop_sequences"]; ok {
		out["stop"] = v
	}
	if tools, ok := raw["tools"].([]any); ok {
		converted := make([]any, 0, len(tools))
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			converted = append(converted, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": tm["name"], "description": tm["description"], "parameters": tm["input_schema"],
				},
			})
		}
		out["tools"] = converted
	}
	return out, nil
}

// decodeGeminiInput 把 Gemini generateContent 请求翻译成 OpenAI 兼容的 raw map。
func decodeGeminiInput(raw map[string]any, model string) (map[string]any, error) {
	if model == "" {
		model, _ = raw["model"].(string)
	}
	if model == "" {
		return nil, fmt.Errorf("缺少必填字段 model（请在 URL 路径里指定）")
	}
	out := map[string]any{"model": model}
	msgs := make([]any, 0, 4)
	if si, ok := raw["systemInstruction"].(map[string]any); ok {
		if text := geminiPartsText(si["parts"]); text != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": text})
		}
	}
	contents, _ := raw["contents"].([]any)
	if len(contents) == 0 {
		return nil, fmt.Errorf("缺少必填字段 contents")
	}
	for _, item := range contents {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := cm["role"].(string)
		if role == "model" {
			role = "assistant"
		} else if role != "assistant" && role != "system" {
			role = "user"
		}
		parts, _ := cm["parts"].([]any)
		content := ""
		normParts := make([]any, 0, 2)
		toolCalls := make([]any, 0, 2)
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			switch {
			case pm["text"] != nil:
				s, _ := pm["text"].(string)
				content += s
				normParts = append(normParts, map[string]any{"type": "text", "text": s})
			case pm["inlineData"] != nil:
				d, _ := pm["inlineData"].(map[string]any)
				media, _ := d["mimeType"].(string)
				data, _ := d["data"].(string)
				normParts = append(normParts, map[string]any{
					"type": "image_url", "image_url": map[string]any{
						"url": fmt.Sprintf("data:%s;base64,%s", media, data),
					},
				})
			case pm["fileData"] != nil:
				d, _ := pm["fileData"].(map[string]any)
				url, _ := d["fileUri"].(string)
				normParts = append(normParts, map[string]any{
					"type": "image_url", "image_url": map[string]any{"url": url},
				})
			case pm["functionCall"] != nil:
				fc, _ := pm["functionCall"].(map[string]any)
				args, _ := json.Marshal(fc["args"])
				toolCalls = append(toolCalls, map[string]any{
					"id": "call_" + shortID(), "type": "function",
					"function": map[string]any{
						"name": fc["name"], "arguments": string(args),
					},
				})
			case pm["functionResponse"] != nil:
				fr, _ := pm["functionResponse"].(map[string]any)
				b, _ := json.Marshal(fr["response"])
				msgs = append(msgs, map[string]any{
					"role": "tool", "tool_call_id": "", "content": string(b), "name": fr["name"],
				})
			}
		}
		if content != "" || len(normParts) > 0 || len(toolCalls) > 0 {
			msg := map[string]any{"role": role, "content": content}
			if len(normParts) > 1 || (len(normParts) == 1 && normParts[0].(map[string]any)["type"] != "text") {
				msg["content"] = normParts
			}
			if len(toolCalls) > 0 {
				msg["tool_calls"] = toolCalls
			}
			msgs = append(msgs, msg)
		}
	}
	out["messages"] = msgs

	if gc, ok := raw["generationConfig"].(map[string]any); ok {
		for src, dst := range map[string]string{
			"temperature": "temperature", "topP": "top_p", "topK": "top_k",
			"maxOutputTokens": "max_tokens", "candidateCount": "n",
		} {
			if v, ok := gc[src]; ok {
				out[dst] = v
			}
		}
		if v, ok := gc["stopSequences"]; ok {
			out["stop"] = v
		}
		if v, ok := gc["responseMimeType"].(string); ok && strings.Contains(v, "json") {
			out["response_format"] = map[string]any{"type": "json_object"}
		}
	}
	if tools, ok := raw["tools"].([]any); ok {
		converted := make([]any, 0, len(tools))
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			decls, _ := tm["functionDeclarations"].([]any)
			for _, d := range decls {
				dm, ok := d.(map[string]any)
				if !ok {
					continue
				}
				converted = append(converted, map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": dm["name"], "description": dm["description"], "parameters": dm["parameters"],
					},
				})
			}
		}
		if len(converted) > 0 {
			out["tools"] = converted
		}
	}
	return out, nil
}

func geminiPartsText(v any) string {
	parts, _ := v.([]any)
	var b strings.Builder
	for _, p := range parts {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := pm["text"].(string); ok {
			b.WriteString(s)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
