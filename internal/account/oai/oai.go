// Package oai 定义 OpenAI 兼容层的数据结构与请求封装。
// 渠道适配器统一接收 *oai.Request（原始 JSON 的可变视图），
// 这样既能原样透传未知字段，也能按各渠道需要改写字段。
package oai

import (
	"encoding/json"
	"fmt"

	"happy-relay/internal/account/util"
)

// Request 是 chat/completions 请求体的可变视图。
type Request struct {
	Raw map[string]any
}

// Parse 解析请求体。
func Parse(b []byte) (*Request, error) {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("请求体不是合法 JSON: %w", err)
	}
	return &Request{Raw: m}, nil
}

// New 用已有 map 构造。
func New(m map[string]any) *Request { return &Request{Raw: m} }

// Clone 深拷贝（避免改动调用方的请求体）。
func (r *Request) Clone() *Request {
	b, _ := json.Marshal(r.Raw)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return &Request{Raw: m}
}

// JSON 序列化。
func (r *Request) JSON() []byte {
	b, _ := util.MarshalNoEscape(r.Raw)
	return b
}

// String 序列化后的字符串。
func (r *Request) String() string { return string(r.JSON()) }

// Get 读取任意字段。
func (r *Request) Get(k string) any {
	if r == nil || r.Raw == nil {
		return nil
	}
	return r.Raw[k]
}

// Has 判断字段是否存在。
func (r *Request) Has(k string) bool {
	if r == nil || r.Raw == nil {
		return false
	}
	_, ok := r.Raw[k]
	return ok
}

// Set 写入字段。
func (r *Request) Set(k string, v any) { r.Raw[k] = v }

// Delete 删除字段。
func (r *Request) Delete(keys ...string) {
	for _, k := range keys {
		delete(r.Raw, k)
	}
}

// Str 取字符串字段。
func (r *Request) Str(k, def string) string {
	v, ok := r.Raw[k]
	if !ok || v == nil {
		return def
	}
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return fmt.Sprintf("%v", t)
	case bool:
		return fmt.Sprintf("%v", t)
	default:
		return def
	}
}

// Int 取整数字段（兼容 JSON number / 字符串）。
func (r *Request) Int(k string, def int) int {
	v, ok := r.Raw[k]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i)
		}
	case string:
		var i int
		if _, err := fmt.Sscanf(t, "%d", &i); err == nil {
			return i
		}
	}
	return def
}

// Float 取浮点字段。
func (r *Request) Float(k string, def float64) float64 {
	v, ok := r.Raw[k]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	}
	return def
}

// Bool 取布尔字段。
func (r *Request) Bool(k string, def bool) bool {
	v, ok := r.Raw[k]
	if !ok {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

// Messages 取消息数组。
func (r *Request) Messages() []map[string]any {
	v, ok := r.Raw["messages"]
	if !ok {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// Model 取模型名。
func (r *Request) Model() string { return r.Str("model", "") }

// Model 是 /v1/models 返回的模型元数据。
type Model struct {
	ID                string   `json:"id"`
	Object            string   `json:"object,omitempty"`
	Name              string   `json:"name,omitempty"`
	OwnedBy           string   `json:"owned_by,omitempty"`
	Description       string   `json:"description,omitempty"`
	Credits           string   `json:"credits,omitempty"`
	MaxInputTokens    int      `json:"max_input_tokens,omitempty"`
	MaxOutputTokens   int      `json:"max_output_tokens,omitempty"`
	SupportsTools     bool     `json:"supports_tools,omitempty"`
	SupportsImages    bool     `json:"supports_images,omitempty"`
	SupportsReasoning bool     `json:"supports_reasoning,omitempty"`
	SupportsVideo     bool     `json:"supports_video,omitempty"`
	IsDefault         bool     `json:"is_default,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	Function          string   `json:"function,omitempty"` // trae 的场景名
}

// ModelList 是 OpenAI /v1/models 响应。
type ModelList struct {
	Object string  `json:"object"`
	Data   []Model `json:"data"`
}

// NewModelList 包装渠道模型列表。
func NewModelList(models []Model) ModelList {
	if models == nil {
		models = []Model{}
	}
	for i := range models {
		if models[i].ID == "" {
			continue
		}
	}
	return ModelList{Object: "list", Data: models}
}

// Usage 是 token 用量（深度对齐上游返回）。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ErrorBody 是 OpenAI 风格错误响应。
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail 错误详情。
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code,omitempty"`
}
