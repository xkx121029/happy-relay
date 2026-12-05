package api

// Anthropic Messages / Gemini generateContent 的 HTTP 入口。
// 两个 handler 都只做「协议翻译 + 参数校验」，真正的调用链完全复用 runChat。

import (
	"net/http"
	"strings"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// handleAnthropicMessages 实现 Anthropic 兼容的 POST /v1/messages。
// 鉴权沿用 x-api-key（bearerToken 已支持），Anthropic-Version 头可选。
func (s *Server) handleAnthropicMessages(w http.ResponseWriter, r *http.Request, key store.APIKey) {
	codec := newAnthropicCodec()
	raw, err := decodeMap(r)
	if err != nil {
		codec.Error(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON："+err.Error())
		return
	}
	norm, err := decodeAnthropicInput(raw)
	if err != nil {
		codec.Error(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	copyProtocolExtras(raw, norm)
	if err := s.applySkill(norm); err != nil {
		codec.Error(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	in := relay.ParseChatInput(norm)
	in.AffinityKey = relay.AffinityKeyFromRequest(norm, r.Header)
	if !keyAllowed(key, in.Model) {
		codec.Error(w, http.StatusForbidden, "permission_error", "该 API 秘钥无权调用模型 "+in.Model)
		return
	}
	s.runChat(w, r, key, in, false, codec)
}

// handleGeminiGenerate 实现 Gemini 兼容的 :generateContent / :streamGenerateContent。
// 模型名从 URL 路径取；?key= 由 bearerToken 兜底鉴权。
func (s *Server) handleGeminiGenerate(w http.ResponseWriter, r *http.Request, key store.APIKey) {
	codec := &geminiCodec{}
	raw, err := decodeMap(r)
	if err != nil {
		codec.Error(w, http.StatusBadRequest, "INVALID_ARGUMENT", "请求体不是合法 JSON："+err.Error())
		return
	}
	model := r.PathValue("rest")
	model = strings.TrimSuffix(model, ":streamGenerateContent")
	model = strings.TrimSuffix(model, ":generateContent")
	stream := strings.HasSuffix(r.URL.Path, ":streamGenerateContent") ||
		strings.EqualFold(r.URL.Query().Get("alt"), "sse")
	norm, err := decodeGeminiInput(raw, model)
	if err != nil {
		codec.Error(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	norm["stream"] = stream
	copyProtocolExtras(raw, norm)
	if err := s.applySkill(norm); err != nil {
		codec.Error(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	in := relay.ParseChatInput(norm)
	in.AffinityKey = relay.AffinityKeyFromRequest(norm, r.Header)
	if !keyAllowed(key, in.Model) {
		codec.Error(w, http.StatusForbidden, "PERMISSION_DENIED", "该 API 秘钥无权调用模型 "+in.Model)
		return
	}
	s.runChat(w, r, key, in, false, codec)
}

// copyProtocolExtras 把与协议无关但面板需要的字段（技能等）带到归一化请求体里。
func copyProtocolExtras(src, dst map[string]any) {
	for _, k := range []string{"skill", "skill_params", "reasoning_effort"} {
		if v, ok := src[k]; ok {
			dst[k] = v
		}
	}
}
