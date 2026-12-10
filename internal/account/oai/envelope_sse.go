package oai

import (
	"encoding/json"
	"io"
	"strings"
)

// TranslateEnvelopeSSE 解开「信封式 SSE」：部分网关（Qoder Cosy 等）把真正的
// OpenAI chunk 序列化成字符串塞进 {headers, body, statusCode} 信封再作为
// data: 事件发出——外层 JSON 没有 choices 字段，聚合层直接解析会全部丢弃
// （2026-12-05 qoder 正文为空事故）。
//
// 行为：
//   - data 内容是信封（有非空 body 字符串）→ 解出 body 原样透传；
//   - 不是信封（已是 OpenAI chunk / [DONE] / 注释）→ 原样透传，天然兼容。
func TranslateEnvelopeSSE(w io.Writer, r io.Reader) error {
	return ScanSSE(r, func(ev SSEEvent) error {
		d := strings.TrimSpace(ev.Data)
		if d == "" {
			return nil
		}
		if d == "[DONE]" {
			return EmitDone(w)
		}
		var envelope struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal([]byte(d), &envelope); err != nil || envelope.Body == "" {
			return EmitRaw(w, []byte(d))
		}
		return EmitRaw(w, []byte(envelope.Body))
	})
}
