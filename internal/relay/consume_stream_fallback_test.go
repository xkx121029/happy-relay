package relay

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"happy-relay/internal/store"
)

// 回归：部分 OpenAI 兼容上游忽略 stream:true，直接回完整 JSON。
// 之前的 consumeStream 无条件按 SSE 解析，把整个 JSON 当普通文本行丢掉，
// 导致客户端零输出、调用日志记 0 token，而上游明明有回复。
func TestConsumeStreamFallbackPlainJSON(t *testing.T) {
	body := `{"id":"chatcmpl-x","object":"chat.completion","model":"up-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"你好，这是完整回复"},` +
		`"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	var emitted []StreamDelta
	out, err := consumeStream(resp, store.Model{Name: "m"}, &ChatInput{}, func(d StreamDelta) error {
		emitted = append(emitted, d)
		return nil
	})
	if err != nil {
		t.Fatalf("consumeStream: %v", err)
	}
	if out.Content != "你好，这是完整回复" {
		t.Fatalf("content = %q, want full reply", out.Content)
	}
	if out.Usage.CompletionTokens != 7 {
		t.Fatalf("completion tokens = %d, want 7", out.Usage.CompletionTokens)
	}
	if len(emitted) != 1 || emitted[0].Content != out.Content {
		t.Fatalf("emitted = %+v, want one frame with full content", emitted)
	}
}

// 正常 SSE 不能被兜底逻辑误伤：仍走逐帧增量。
func TestConsumeStreamNormalSSEUnaffected(t *testing.T) {
	body := "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"你\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"好\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5},\"choices\":[]}\n\n" +
		"data: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	var contentFrames int
	out, err := consumeStream(resp, store.Model{Name: "m"}, &ChatInput{}, func(d StreamDelta) error {
		if d.Content != "" {
			contentFrames++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("consumeStream: %v", err)
	}
	if out.Content != "你好" {
		t.Fatalf("content = %q, want 你好", out.Content)
	}
	if contentFrames != 2 {
		t.Fatalf("content frames = %d, want 2 (per-delta passthrough)", contentFrames)
	}
	if out.Usage.CompletionTokens != 2 {
		t.Fatalf("completion tokens = %d, want 2", out.Usage.CompletionTokens)
	}
}

// 回归：new-api 网关「HTTP 200 + SSE error 帧」必须转成 UpstreamError，
// 不能当空成功（否则客户端零输出、日志记 200/0 token，且不触发故障转移）。
// 实测样本：api.krisphyn.cc 通道临时不可用时回
// data: {"error":{"message":"No available channel","type":"new_api_error","code":"get_channel_failed"}}
func TestConsumeStreamSSEErrorFrame(t *testing.T) {
	body := "data: {\"error\":{\"message\":\"No available channel\",\"type\":\"new_api_error\",\"code\":\"get_channel_failed\"}}\n\n" +
		"data: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	emitted := 0
	out, err := consumeStream(resp, store.Model{Name: "m"}, &ChatInput{}, func(d StreamDelta) error {
		emitted++
		return nil
	})
	if err == nil {
		t.Fatalf("consumeStream returned no error for SSE error frame; out=%+v", out)
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("error = %T %v, want *UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", ue.StatusCode)
	}
	// 业务码要能被 bizCodeFromBody 取到（驱动汇总与故障转移判定）。
	if code := bizCodeFromBody(ue.Body); code != "get_channel_failed" {
		t.Fatalf("bizCode = %q, want get_channel_failed", code)
	}
	if emitted != 0 {
		t.Fatalf("emitted %d frames, want 0 (error must not emit content)", emitted)
	}
	// 200 错误应换渠道继续，不能就地收敛。
	if d := DecideRetry(err); d != RetryNext {
		t.Fatalf("DecideRetry = %v, want RetryNext", d)
	}
}

// 模型名失效类 error（model_not_found）也算「该上游没有这个模型」，应换渠道。
func TestConsumeStreamSSEModelNotFound(t *testing.T) {
	body := "data: {\"error\":{\"message\":\"model not found\",\"type\":\"new_api_error\",\"code\":\"model_not_found\"}}\n\n" +
		"data: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	_, err := consumeStream(resp, store.Model{Name: "m"}, &ChatInput{}, nil)
	if err == nil {
		t.Fatal("want error for model_not_found frame")
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || !modelMissingError(ue) {
		t.Fatalf("error = %v, want model-missing UpstreamError", err)
	}
}

// 正常响应里若带 error:null，不能被误判成错误。
func TestUpstreamErrorEnvelopeIgnoresNull(t *testing.T) {
	if ue := upstreamErrorFromEnvelope(map[string]any{"error": nil, "choices": []any{}}); ue != nil {
		t.Fatalf("error:null misdetected as error: %+v", ue)
	}
	if ue := upstreamErrorFromEnvelope(map[string]any{"choices": []any{}}); ue != nil {
		t.Fatalf("missing error misdetected as error: %+v", ue)
	}
}
