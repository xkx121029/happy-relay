package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/config"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

func TestDecodeAnthropicInput(t *testing.T) {
	raw := map[string]any{
		"model": "some-model", "max_tokens": float64(128), "temperature": float64(0.3),
		"system": "你是助手",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "看这张图"},
				map[string]any{"type": "image", "source": map[string]any{
					"type": "base64", "media_type": "image/png", "data": "AAAA",
				}},
			}},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "tu1", "name": "get_weather", "input": map[string]any{"city": "深圳"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "晴 28 度"},
			}},
		},
		"tools": []any{map[string]any{
			"name": "get_weather", "description": "查天气",
			"input_schema": map[string]any{"type": "object"},
		}},
	}
	norm, err := decodeAnthropicInput(raw)
	if err != nil {
		t.Fatalf("decodeAnthropicInput: %v", err)
	}
	in := relay.ParseChatInput(norm)
	if in.Model != "some-model" || len(in.Messages) != 4 {
		t.Fatalf("模型或消息数不对：model=%s msgs=%d", in.Model, len(in.Messages))
	}
	if in.Messages[0].Role != "system" || in.Messages[0].Content != "你是助手" {
		t.Fatalf("system 消息翻译错误：%+v", in.Messages[0])
	}
	if len(in.Messages[1].Parts) != 2 || in.Messages[1].Parts[1].Type != "image" {
		t.Fatalf("图片块翻译错误：%+v", in.Messages[1].Parts)
	}
	if len(in.Messages[2].ToolCalls) != 1 || in.Messages[2].ToolCalls[0].Name != "get_weather" {
		t.Fatalf("tool_use 翻译错误：%+v", in.Messages[2].ToolCalls)
	}
	if in.Messages[3].Role != "tool" || in.Messages[3].Content != "晴 28 度" {
		t.Fatalf("tool_result 翻译错误：%+v", in.Messages[3])
	}
	tools, _ := norm["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools 应转换 1 条，实际 %d", len(tools))
	}
}

func TestDecodeGeminiInput(t *testing.T) {
	raw := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "简洁回答"}}},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "深圳天气"}}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{
					"name": "get_weather", "args": map[string]any{"city": "深圳"},
				}},
			}},
		},
		"generationConfig": map[string]any{
			"temperature": float64(0.2), "maxOutputTokens": float64(256),
			"responseMimeType": "application/json",
		},
	}
	norm, err := decodeGeminiInput(raw, "gemini-test")
	if err != nil {
		t.Fatalf("decodeGeminiInput: %v", err)
	}
	in := relay.ParseChatInput(norm)
	if in.Model != "gemini-test" || len(in.Messages) != 3 {
		t.Fatalf("模型或消息数不对：model=%s msgs=%d", in.Model, len(in.Messages))
	}
	if in.Messages[0].Content != "简洁回答" || in.Messages[1].Content != "深圳天气" {
		t.Fatalf("system/user 翻译错误：%+v", in.Messages)
	}
	if len(in.Messages[2].ToolCalls) != 1 || in.Messages[2].ToolCalls[0].Name != "get_weather" {
		t.Fatalf("functionCall 翻译错误：%+v", in.Messages[2].ToolCalls)
	}
	if _, ok := norm["response_format"]; !ok {
		t.Fatal("responseMimeType=application/json 应转成 response_format")
	}
}

func TestProtocolResponses(t *testing.T) {
	out := &relay.ChatOutput{
		ID: "msg-1", Content: "你好", Reasoning: "想一想",
		FinishReason: "stop", Usage: relay.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		ToolCalls: []relay.ToolCall{{ID: "tc1", Name: "fn", Arguments: `{"a":1}`}},
	}
	anthropic := newAnthropicCodec().Response(out, "m", "m", nil, false)
	blocks, _ := anthropic["content"].([]any)
	if len(blocks) != 3 || anthropic["stop_reason"] != "end_turn" {
		t.Fatalf("Anthropic 响应形状不对：%#v", anthropic)
	}
	gemini := (&geminiCodec{}).Response(out, "m", "m", nil, false)
	cands, _ := gemini["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("Gemini 响应形状不对：%#v", gemini)
	}
	openai := (openAICodec{}).Response(out, "m", "m", nil, false)
	if openai["object"] != "chat.completion" {
		t.Fatalf("OpenAI 响应形状不对：%#v", openai)
	}
}

func TestAnthropicStreamEvents(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newSSEWriter(rec)
	c := newAnthropicCodec()
	c.StreamStart(sse, "msg-1", "m")
	_ = c.StreamChunk(sse, relay.StreamDelta{Content: "你好"}, "msg-1", "m", false)
	_ = c.StreamUsage(sse, "msg-1", "m", relay.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5})
	_ = c.StreamEnd(sse, "msg-1", "m", "stop")
	c.StreamDone(sse)
	body := rec.Body.String()
	for _, event := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: message_delta", "event: message_stop"} {
		if !strings.Contains(body, event) {
			t.Fatalf("缺少流式事件 %s，实际：%s", event, body)
		}
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatal("Anthropic 流不应出现 OpenAI 的 [DONE]")
	}
}

func TestProtocolRoutesReachable(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveAPIKey(store.APIKey{Name: "test", Key: "sk-test", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	s := New(&config.Config{}, st, relay.NewEngine(st, 3, 60, 30), nil)
	for _, path := range []string{
		"/v1/messages",
		"/v1beta/models/gemini-test:generateContent",
		"/v1beta/models/gemini-test:streamGenerateContent",
	} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString("{bad json"))
		req.Header.Set("Authorization", "Bearer sk-test")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应返回协议错误 400，实际 %d：%s", path, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s 返回体不是 JSON：%s", path, rec.Body.String())
		}
		if _, ok := payload["error"]; !ok {
			t.Fatalf("%s 错误体缺少 error 字段：%s", path, rec.Body.String())
		}
	}
}
