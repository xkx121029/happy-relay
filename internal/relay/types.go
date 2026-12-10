// Package relay 实现中转核心：把统一的 v1 请求派发到不同协议的上游。
package relay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// ---------- 统一输入 ----------

// Upstream 是一次具体调用的目标：某个渠道的某个入口地址 + 某个密钥。
type Upstream struct {
	BaseURL  string
	APIKey   string
	Headers  map[string]string
	Provider store.Provider
	// Client 由引擎注入的共享连接池客户端（全部候选复用同一个实例）。
	Client *http.Client
	// Proxy 是该渠道的出口代理（渠道 Meta["proxy"]），空表示走全局直连池。
	// Client 为空时由 client() 据此构造独立出口的连接池；
	// 那些「不带渠道上下文」的调用（刷新令牌 / 查目录 / 探活）也必须带上它，
	// 否则同一个账号会一半请求走代理、一半走本机 IP，比完全不走代理更可疑。
	Proxy string
	// Timeout 是单次调用的总超时（含流式读取），由引擎按渠道超时配置注入；
	// 调用方用它给请求 context 叠加 deadline（共享客户端不能挂 Client.Timeout）。
	Timeout time.Duration
}

// Usage 是统一的用量统计。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// 缓存相关 token（Prompt Caching）：命中缓存的输入不重复计费、也不重复占用上下文。
	CacheReadTokens     int `json:"cache_read_tokens"`
	CacheCreationTokens int `json:"cache_creation_tokens"`
	// CacheInPrompt 声明 PromptTokens 是否已包含 CacheReadTokens。
	// OpenAI 系的 prompt_tokens 含缓存命中（计费时要先减掉再按缓存价算）；
	// Anthropic 的 input_tokens 不含（缓存读是单独字段）。两者口径不同，
	// 不标出来就没法算对成本。
	CacheInPrompt bool `json:"-"`
}

// ContentPart 是对话中的一段内容，已归一化为文本或图片。
type ContentPart struct {
	Type   string // text | image
	Text   string
	MIME   string
	Data   []byte // 图片二进制（data URL 已解码）
	Remote string // 图片远程地址（http(s) URL 原样透传）
}

// ToolCall 表示模型请求调用的工具。
//
// 这个结构有两种用法，字段语义不同，改代码时务必分清：
//   - 完整结果（非流式回包、StreamDelta 聚合后的 ChatOutput.ToolCalls）：
//     Arguments 是参数的完整 JSON 字面量，ID / Name 都有值。
//   - 流式增量帧（StreamDelta.ToolCalls）：Arguments 只是「自上一帧以来新增的那一段」，
//     客户端按 arguments += 每帧.arguments 拼起来才等于完整 JSON；ID / Name 只在
//     首次出现该调用时带一次（重复发会被客户端的字符串拼接规则叠加成
//     get_weatherget_weather）。
type ToolCall struct {
	// Index 是流式增量帧里的调用序号，并行调用靠它区分各自独立拼接。
	// 完整结果按 slice 顺序输出，不使用本字段。
	Index     int
	ID        string
	Name      string
	Arguments string
}

// ChatMessage 是一条归一化后的消息。
type ChatMessage struct {
	Role       string
	Content    string
	Parts      []ContentPart
	ToolCalls  []ToolCall
	ToolCallID string
	Name       string
	Reasoning  string
}

// ChatInput 是解析后的统一对话请求。
type ChatInput struct {
	Model    string
	Stream   bool
	Messages []ChatMessage
	// Options 保存 temperature / top_p / max_tokens / tools 等可选参数，原样透传。
	Options map[string]any
	Raw     map[string]any
	// AffinityKey 是会话亲和键：用于让同一段长对话的连续请求落到同一个上游，
	// 以命中上游的 prompt cache。由 api 层从请求头/请求体提取后填入，
	// 留空表示不做亲和（走原调度策略）。见 affinity.go。
	AffinityKey string
	// ResponseFormat 是客户端要求的输出格式（json_schema / json_object / text）。
	// 解析自 Raw["response_format"]，用于结果校验与降级；见 structured.go。
	ResponseFormat *ResponseFormat
	// StructuredDegraded 标记这份输入已经是「剥离 response_format + 注入提示词」
	// 的降级副本，防止不合格输出触发二次降级、无限重发。
	StructuredDegraded bool
}

// ChatOutput 是统一的对话结果。
type ChatOutput struct {
	ID           string
	Model        string
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
	// UpstreamName 是实际命中的上游模型名（聚合模型的多个上游之一），
	// 由引擎在成功时回填，仅供面板 meta 展示，不参与对外协议。
	UpstreamName string
}

// StreamDelta 是流式过程中的一次增量。
type StreamDelta struct {
	Role         string
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        *Usage
}

// StreamFunc 由上层提供，用于把增量写成 OpenAI 风格的 SSE。
type StreamFunc func(d StreamDelta) error

// UpstreamError 携带上游返回的状态码与响应体，便于上层决定是否切换密钥重试。
type UpstreamError struct {
	StatusCode int
	Body       string
	Message    string
	// RetryAfter 是上游 Retry-After 头换算出的冷却时长（429 限流时通常有）。
	// 0 表示上游没给建议：此时由熔断/密钥冷却按默认时长处理。
	RetryAfter time.Duration
	// NonStandard 标记「HTTP 200 但 body/SSE 帧里带 error 信封」这类非标准错误。
	// 这类错误过去被当成空成功（客户端零输出、日志记 200/0 token），现在转成
	// UpstreamError 后由上层按普通故障转移处理；此标记额外用于触发 Agent 故障自愈
	// （见 AnomalyEvent / Engine.onAnomaly）。普通非 2xx 错误不带此标记。
	NonStandard bool
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "上游返回错误"
}

// ImageInput / ImageOutput 是统一的图片生成请求与结果。
type ImageInput struct {
	Model          string
	Prompt         string
	N              int
	Size           string
	ResponseFormat string // url | b64_json
	// Images 是输入参考图（公共 URL 或 data URI），用于图生图与多图合成。
	Images  []string
	Options map[string]any
}

type ImageOutput struct {
	Created int64       `json:"created"`
	Items   []ImageItem `json:"items"`
	Usage   *Usage      `json:"usage,omitempty"`
	Extra   interface{} `json:"-"`
}

type ImageItem struct {
	URL     string `json:"url,omitempty"`
	B64     string `json:"b64_json,omitempty"`
	Revised string `json:"revised_prompt,omitempty"`
}

// EmbeddingInput 是统一的向量化请求。
type EmbeddingInput struct {
	Model string
	Input []string
}

type EmbeddingOutput struct {
	Vectors [][]float32
	Usage   Usage
}

// SpeechInput 是文本转语音（TTS）的入参。
type SpeechInput struct {
	Model   string
	Input   string
	Voice   string
	Format  string  // response_format：mp3 / wav / opus 等
	Speed   float64 // 语速倍率，0 表示不传
	Options map[string]any
}

// SpeechOutput 是语音合成结果：上游直接返回音频字节流，由调用方负责关闭。
// 音频不解析、不落库，原样透传给客户端。
type SpeechOutput struct {
	ContentType string
	Body        io.ReadCloser
}

// TranscriptionInput 是语音转文字（ASR）的入参。
// 客户端以 multipart/form-data 上传音频，这里把文件与其余文本字段拆开保存，
// 转发时再重新编码，这样既能把 model 换成本次命中的上游模型名，也能保留全部参数。
type TranscriptionInput struct {
	Model    string
	FileName string
	// FileData 是第一个音频文件的原始字节。
	FileData []byte
	// Options 是除 model 与 file 之外的文本字段（language、prompt、response_format 等）。
	Options map[string]any
}

// TranscriptionOutput 是语音识别结果。
type TranscriptionOutput struct {
	Text string
	// Raw 保留上游完整响应：verbose_json 等模式下还带分段、时长等字段。
	Raw map[string]any
}

// ---------- 请求解析 ----------

// ParseChatInput 把 OpenAI 风格的请求体解析成统一输入。
func ParseChatInput(raw map[string]any) *ChatInput {
	in := &ChatInput{Raw: raw, Options: map[string]any{}}
	if v, ok := raw["model"].(string); ok {
		in.Model = v
	}
	if v, ok := raw["stream"].(bool); ok {
		in.Stream = v
	}
	msgs, _ := raw["messages"].([]any)
	for _, mv := range msgs {
		m, ok := mv.(map[string]any)
		if !ok {
			continue
		}
		msg := ChatMessage{}
		msg.Role, _ = m["role"].(string)
		msg.Name, _ = m["name"].(string)
		msg.ToolCallID, _ = m["tool_call_id"].(string)
		if rc, ok := m["reasoning_content"].(string); ok {
			msg.Reasoning = rc
		}
		switch content := m["content"].(type) {
		case string:
			msg.Content = content
			msg.Parts = []ContentPart{{Type: "text", Text: content}}
		case []any:
			for _, pv := range content {
				part, ok := pv.(map[string]any)
				if !ok {
					continue
				}
				switch part["type"] {
				case "text":
					text, _ := part["text"].(string)
					msg.Content += text
					msg.Parts = append(msg.Parts, ContentPart{Type: "text", Text: text})
				case "image_url":
					url := imageURLOf(part)
					if url == "" {
						continue
					}
					msg.Parts = append(msg.Parts, ParseImageURL(url))
				}
			}
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			for _, tv := range tcs {
				tc, ok := tv.(map[string]any)
				if !ok {
					continue
				}
				call := ToolCall{}
				call.ID, _ = tc["id"].(string)
				if fn, ok := tc["function"].(map[string]any); ok {
					call.Name, _ = fn["name"].(string)
					switch args := fn["arguments"].(type) {
					case string:
						call.Arguments = args
					default:
						b, _ := json.Marshal(args)
						call.Arguments = string(b)
					}
				}
				msg.ToolCalls = append(msg.ToolCalls, call)
			}
		}
		in.Messages = append(in.Messages, msg)
	}
	for k, v := range raw {
		switch k {
		case "model", "messages", "stream", "stream_options", "user",
			// 面板调试台专用的「指定上游」字段，不应透传给上游。
			"provider_id", "upstream_name":
			continue
		}
		in.Options[k] = v
	}
	// 结构化输出：建模一份供校验/降级使用。客户端若用了旧式字符串写法
	// （"response_format":"json_object"），顺手规范化成对象再透传，
	// 免得只认对象形态的上游报 400。
	if v, exists := raw["response_format"]; exists {
		if rf := ParseResponseFormat(v); rf != nil {
			in.ResponseFormat = rf
			if _, isObj := v.(map[string]any); !isObj && rf.Raw != nil {
				raw["response_format"] = rf.Raw
				in.Options["response_format"] = rf.Raw
			}
		}
	}
	return in
}

func imageURLOf(part map[string]any) string {
	switch v := part["image_url"].(type) {
	case string:
		return v
	case map[string]any:
		if s, ok := v["url"].(string); ok {
			return s
		}
	}
	return ""
}

var dataURLRe = regexp.MustCompile(`^data:([^;,]+)?(;base64)?,(.*)$`)

// ParseImageURL 把图片地址归一化：data URL 解码成二进制，http(s) 原样保留。
func ParseImageURL(url string) ContentPart {
	part := ContentPart{Type: "image"}
	if m := dataURLRe.FindStringSubmatch(strings.TrimSpace(url)); m != nil {
		part.MIME = m[1]
		if part.MIME == "" {
			part.MIME = "image/png"
		}
		if m[2] == ";base64" {
			if data, err := base64.StdEncoding.DecodeString(m[3]); err == nil {
				part.Data = data
			}
		}
		return part
	}
	part.Remote = url
	return part
}

// SystemPrompt 返回请求中的系统提示（若有）。
func (in *ChatInput) SystemPrompt() string {
	var parts []string
	for _, m := range in.Messages {
		if m.Role == "system" || m.Role == "developer" {
			if m.Content != "" {
				parts = append(parts, m.Content)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// DialogMessages 返回去掉系统提示后的对话消息。
func (in *ChatInput) DialogMessages() []ChatMessage {
	out := make([]ChatMessage, 0, len(in.Messages))
	for _, m := range in.Messages {
		if m.Role == "system" || m.Role == "developer" {
			continue
		}
		out = append(out, m)
	}
	return out
}

// FloatOption 读取浮点型可选参数。
func (in *ChatInput) FloatOption(key string) (float64, bool) {
	v, ok := in.Options[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

// IntOption 读取整型可选参数（兼容浮点与数字字符串）。
func (in *ChatInput) IntOption(key string) (int, bool) {
	v, ok := in.Options[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// withContext 便于适配器统一处理超时上下文。
func withContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
