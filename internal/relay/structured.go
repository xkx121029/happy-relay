package relay

// structured.go — response_format（结构化输出）的统一建模、翻译与兜底。
//
// 背景：OpenAI 系上游「能不能按 json_schema 输出」完全看上游心情——有的做
// constrained decoding（真按 schema 生成），有的直接忽略这个字段继续吐自然语言，
// 有的干脆 400。中继的对外契约不能跟着上游漂：客户端要 json_schema，就得拿到
// 符合 schema 的 JSON。
//
// 策略是「结果校验驱动降级」，不硬编码模型能力表：
//  1. 先按原生方式发（OpenAI 系透传、Gemini 翻成 responseSchema）；
//  2. 拿到结果后在中继层校验：能不能解析成 JSON、合不合 schema；
//  3. 不合格 → 判定该上游不支持，剥离 response_format + 注入 schema 提示词
//     在同一上游重发一次，再校验。原生支持的路径零额外开销。
//
// 这么做的原因是「静默忽略」型上游不会报错，只能从结果里发现；而硬编码模型名单
// 既维护不动、又跟不上上游改版。

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// ResponseFormat 是对外 OpenAI 语义的 response_format。
//
//	{"type":"json_schema","json_schema":{"name":"...","strict":true,"schema":{...}}}
//	{"type":"json_object"}  /  {"type":"text"}
//
// Raw 保存客户端原始值，用于原样透传给上游（不能因为内部建模就丢字段）。
type ResponseFormat struct {
	Type   string
	Name   string
	Strict bool
	Schema map[string]any
	Raw    any
}

// StructuredKind 返回需要中继保证输出格式的种类：json_schema / json_object / ""。
// text 或无法识别的形态返回空串，表示完全不干预（保持旧行为）。
func (rf *ResponseFormat) StructuredKind() string {
	if rf == nil {
		return ""
	}
	switch rf.Type {
	case "json_schema", "json_object":
		return rf.Type
	default:
		return ""
	}
}

// ParseResponseFormat 从客户端请求体里解析 response_format。
// 兼容对象与旧式字符串（"json_object"）；无法识别时返回 nil，调用方保持原样透传。
func ParseResponseFormat(v any) *ResponseFormat {
	if v == nil {
		return nil
	}
	var obj map[string]any
	switch x := v.(type) {
	case map[string]any:
		obj = x
	case string:
		obj = map[string]any{"type": x}
		v = obj // 字符串写法统一成对象再透传，避免上游只认对象
	default:
		return nil
	}
	typ, _ := obj["type"].(string)
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ == "" {
		return nil
	}
	rf := &ResponseFormat{Type: typ, Raw: v}
	if js, ok := obj["json_schema"].(map[string]any); ok {
		rf.Name, _ = js["name"].(string)
		rf.Strict, _ = js["strict"].(bool)
		if sch, ok := js["schema"].(map[string]any); ok {
			rf.Schema = sch
		}
	}
	// 也兼容把 schema 直接放在顶层的非标准写法。
	if rf.Schema == nil {
		if sch, ok := obj["schema"].(map[string]any); ok {
			rf.Schema = sch
		}
	}
	return rf
}

// Hint 生成降级路径注入到 system 的指令。
// 降级时上游不看 response_format，只能靠提示词把 schema 说清楚。
func (rf *ResponseFormat) Hint() string {
	switch rf.StructuredKind() {
	case "json_object":
		return "You must respond with exactly one valid JSON object and nothing else. " +
			"No markdown code fences, no explanation, no text before or after the JSON."
	case "json_schema":
		b, err := json.Marshal(rf.Schema)
		if err != nil {
			b = []byte(`{"type":"object"}`)
		}
		return "You must respond with exactly one valid JSON object that strictly conforms to the JSON Schema below.\n" +
			"Rules: output ONLY the JSON object — no markdown code fences, no explanation, no leading or trailing text.\n" +
			"Include every property listed in required. Do not add properties that are not declared in the schema.\n" +
			"Follow declared types and enum values exactly.\n" +
			"JSON Schema:\n" + string(b)
	}
	return ""
}

// ---------- 结果校验 ----------

// NormalizeStructured 校验内容是否符合 response_format，成功时返回紧凑化的 JSON 文本。
// 返回的 bool 表示「合格」：false 时调用方应走降级重发。
func NormalizeStructured(rf *ResponseFormat, content string) (string, bool) {
	kind := rf.StructuredKind()
	if kind == "" {
		return content, true
	}
	compact, parsed, ok := extractJSON(content)
	if !ok {
		return "", false
	}
	if kind == "json_object" {
		if _, ok := parsed.(map[string]any); !ok {
			return "", false // 要求 JSON 对象，数组/标量不算
		}
		return compact, true
	}
	if len(rf.Schema) == 0 {
		// json_schema 没给 schema：退化为 json_object 的要求。
		if _, ok := parsed.(map[string]any); !ok {
			return "", false
		}
		return compact, true
	}
	if err := validateSchema(parsed, rf.Schema, rf.Strict); err != nil {
		return "", false
	}
	return compact, true
}

// extractJSON 从模型输出里抠出第一个完整的 JSON 值，返回紧凑文本与解析结果。
// 常见噪声：```json 围栏、前后解释文字、多个 JSON 块。用括号配对扫描而不是
// 简单找首尾大括号，避免字符串里的 } 把边界截断。
func extractJSON(s string) (string, any, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil, false
	}
	try := func(candidate string) (string, any, bool) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return "", nil, false
		}
		var v any
		if err := json.Unmarshal([]byte(candidate), &v); err != nil {
			return "", nil, false
		}
		b, err := json.Marshal(v)
		if err != nil {
			return "", nil, false
		}
		return string(b), v, true
	}
	// 优先整体（原生 constrained decoding 的输出通常就是纯 JSON）。
	if c, v, ok := try(s); ok {
		return c, v, true
	}
	// 去掉 markdown 代码围栏后再试。
	unfenced := stripCodeFences(s)
	if unfenced != s {
		if c, v, ok := try(unfenced); ok {
			return c, v, true
		}
	}
	// 最后从每个 { / [ 起点切出平衡子串逐个尝试。
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		span := balancedJSONSpan(s, i)
		if span == "" {
			continue
		}
		if c, v, ok := try(span); ok {
			return c, v, true
		}
	}
	return "", nil, false
}

func stripCodeFences(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	}
	if end := strings.LastIndex(s, "```"); end >= 0 {
		s = s[:end]
	}
	return strings.TrimSpace(s)
}

// balancedJSONSpan 从 start（指向 { 或 [）扫到配对的闭合括号，正确跳过字符串内的括号。
func balancedJSONSpan(s string, start int) string {
	open := s[start]
	var close byte
	switch open {
	case '{':
		close = '}'
	case '[':
		close = ']'
	default:
		return ""
	}
	depth, inStr, escaped := 0, false, false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return ""
}

// validateSchema 校验 JSON Schema 的常用子集：type / properties / required /
// additionalProperties / enum / const / items。递归处理嵌套 object 与 array。
//
// 这不是完整 JSON Schema 实现（不处理 $ref、oneOf、pattern 等）；遇到无法识别的
// 关键字直接放行，宁可漏判也不要把合法输出误杀。strict=false 时放宽 required
// 与 additionalProperties，只校验类型/枚举，符合 OpenAI 对非严格模式的语义。
func validateSchema(v any, sch map[string]any, strict bool) error {
	if len(sch) == 0 {
		return nil
	}
	if _, hasRef := sch["$ref"]; hasRef {
		return nil // 引用不解析，放行
	}
	if types := schemaTypes(sch["type"]); len(types) > 0 && !matchSchemaType(v, types) {
		return fmt.Errorf("类型不匹配，期望 %s", strings.Join(types, "/"))
	}
	if c, ok := sch["const"]; ok {
		a, _ := json.Marshal(v)
		b, _ := json.Marshal(c)
		if string(a) != string(b) {
			return fmt.Errorf("值不等于 const")
		}
	}
	if enums, ok := sch["enum"].([]any); ok && len(enums) > 0 {
		a, _ := json.Marshal(v)
		hit := false
		for _, e := range enums {
			b, _ := json.Marshal(e)
			if string(a) == string(b) {
				hit = true
				break
			}
		}
		if !hit {
			return fmt.Errorf("值不在 enum 里")
		}
	}
	switch vv := v.(type) {
	case map[string]any:
		props, _ := sch["properties"].(map[string]any)
		if strict {
			if req, ok := sch["required"].([]any); ok {
				for _, r := range req {
					key, _ := r.(string)
					if key == "" {
						continue
					}
					if _, exists := vv[key]; !exists {
						return fmt.Errorf("缺少必填字段 %s", key)
					}
				}
			}
			if add, ok := sch["additionalProperties"].(bool); ok && !add {
				for k := range vv {
					if _, declared := props[k]; !declared {
						return fmt.Errorf("出现未声明字段 %s", k)
					}
				}
			}
		}
		for k, sub := range props {
			sm, ok := sub.(map[string]any)
			if !ok {
				continue
			}
			if val, exists := vv[k]; exists {
				if err := validateSchema(val, sm, strict); err != nil {
					return fmt.Errorf("%s: %w", k, err)
				}
			}
		}
	case []any:
		if items, ok := sch["items"].(map[string]any); ok {
			for i, item := range vv {
				if err := validateSchema(item, items, strict); err != nil {
					return fmt.Errorf("[%d]: %w", i, err)
				}
			}
		}
	}
	return nil
}

func schemaTypes(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{strings.ToLower(t)}
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, strings.ToLower(s))
			}
		}
		return out
	}
	return nil
}

func matchSchemaType(v any, types []string) bool {
	for _, t := range types {
		switch t {
		case "object":
			if _, ok := v.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		case "number":
			switch v.(type) {
			case float64, json.Number:
				return true
			}
		case "integer":
			switch n := v.(type) {
			case float64:
				if n == float64(int64(n)) {
					return true
				}
			case json.Number:
				if _, err := n.Int64(); err == nil {
					return true
				}
			}
		}
	}
	return false
}

// ---------- 请求体翻译 ----------

// ApplyStructuredGemini 把 response_format 翻成 Gemini 原生结构化输出字段。
// Gemini 用 generationConfig.responseMimeType + responseSchema，且 schema 只接受
// 自己的子集（type 大写、不认 additionalProperties/$schema 等），必须裁剪。
func ApplyStructuredGemini(body map[string]any, rf *ResponseFormat) {
	kind := rf.StructuredKind()
	if kind == "" {
		return
	}
	cfg, _ := body["generationConfig"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
		body["generationConfig"] = cfg
	}
	cfg["responseMimeType"] = "application/json"
	if kind == "json_schema" && len(rf.Schema) > 0 {
		cfg["responseSchema"] = geminiSchema(rf.Schema)
	}
}

var geminiSchemaKeys = map[string]bool{
	"type": true, "description": true, "properties": true, "required": true,
	"items": true, "enum": true, "nullable": true, "format": true,
	"minimum": true, "maximum": true, "minItems": true, "maxItems": true,
	"propertyOrdering": true, "anyOf": true,
}

// geminiSchema 递归裁剪 JSON Schema：只留 Gemini 认识的关键字，并把 type 大写。
func geminiSchema(sch map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range sch {
		if !geminiSchemaKeys[k] {
			continue
		}
		switch k {
		case "type":
			if t, ok := v.(string); ok {
				out[k] = strings.ToUpper(t)
			}
		case "properties":
			if props, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(props))
				for name, sub := range props {
					if sm, ok := sub.(map[string]any); ok {
						cp[name] = geminiSchema(sm)
					} else {
						cp[name] = sub
					}
				}
				out[k] = cp
			}
		case "items":
			if sm, ok := v.(map[string]any); ok {
				out[k] = geminiSchema(sm)
			} else {
				out[k] = v
			}
		case "anyOf":
			if arr, ok := v.([]any); ok {
				cp := make([]any, 0, len(arr))
				for _, x := range arr {
					if sm, ok := x.(map[string]any); ok {
						cp = append(cp, geminiSchema(sm))
					} else {
						cp = append(cp, x)
					}
				}
				out[k] = cp
			}
		default:
			out[k] = v
		}
	}
	return out
}

// ---------- 降级 ----------

// CloneForStructuredFallback 复制一份请求用于降级重发：
//   - 从 Raw/Options 里删掉 response_format（上游不认，留着可能直接 400）；
//   - 把 schema 提示词注入 system（同时同步回 Raw["messages"]，OpenAI 系以 Raw 组包）；
//   - 打上 StructuredDegraded 标记，禁止二次降级造成无限重试。
//
// 深拷贝 Raw 是必须的：syncRawSystem 会原地改 messages 里的 map，改到原请求会
// 污染后续故障转移到别的上游的重试。
func (in *ChatInput) CloneForStructuredFallback(rf *ResponseFormat) *ChatInput {
	cp := *in
	cp.Raw = cloneRawMap(in.Raw)
	cp.Options = cloneRawMap(in.Options)
	delete(cp.Raw, "response_format")
	delete(cp.Options, "response_format")
	cp.Messages = append([]ChatMessage(nil), in.Messages...)
	cp.StructuredDegraded = true
	// 降级副本不再让适配器加任何原生结构化字段（Gemini 的 responseSchema 等）：
	// 这条路径只靠提示词。校验仍由 engine 用原始 in.ResponseFormat 做。
	cp.ResponseFormat = nil
	// 降级重发一律按非流式拿完整结果：客户端请求体里若带了 stream:true，
	// OpenAI 系适配器会把它铺进 body，导致上游回 SSE 而聚合解析失败。
	// 删掉 Raw/Options 两处（buildBody 先铺 Raw 再用 Options 覆盖，漏一处都不行）。
	delete(cp.Raw, "stream")
	delete(cp.Options, "stream")
	delete(cp.Raw, "stream_options")
	delete(cp.Options, "stream_options")
	cp.Stream = false
	if hint := rf.Hint(); hint != "" {
		injectSystemPrompt(hint, &cp)
	}
	return &cp
}

func cloneRawMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// NativeSchemaCandidate 判断这个协议值不值得先按原生结构化输出试一次。
// Anthropic / 模板类适配器本来就不会把 response_format 发给上游，试了也是白发，
// 直接走降级提示词，省一次完整调用。
func NativeSchemaCandidate(kind string) bool {
	switch kind {
	case store.KindOpenAI, store.KindZhipu, store.KindGemini, store.KindWorkBuddy:
		return true
	}
	return false
}

// IsSchemaUnsupported 读取「该上游不原生支持 json_schema」的缓存标记，1 小时后过期。
// 过期是为了上游改版后能自动重新探测，不把降级固化成永久状态。
func IsSchemaUnsupported(m *sync.Map, key string) bool {
	v, ok := m.Load(key)
	if !ok {
		return false
	}
	at, ok := v.(time.Time)
	if !ok || time.Since(at) > time.Hour {
		m.Delete(key)
		return false
	}
	return true
}

// ---------- 流式缓冲 ----------

// structuredBuffer 把流式增量先扣在中继里，等全文校验通过后再一次性回放。
//
// 为什么不能边收边发：一旦把不符合 schema 的 token 发给客户端，就没法再降级重发
// 或替换成规范化 JSON 了。结构化输出的客户端（SDK parse / 解析器）本来就要等完整
// JSON，实时性没有意义，正确性优先。
type structuredBuffer struct {
	deltas []StreamDelta
}

func (b *structuredBuffer) add(d StreamDelta) { b.deltas = append(b.deltas, d) }

// replay 按 OpenAI SSE 语义回放：先保留 reasoning 增量，再发一帧完整 content，
// 最后补 finish_reason 与 usage。
func (b *structuredBuffer) replay(out *ChatOutput, emit StreamFunc) error {
	if emit == nil {
		return nil
	}
	for _, d := range b.deltas {
		if d.Content == "" && d.ToolCalls == nil && d.Reasoning != "" {
			if err := emit(StreamDelta{Reasoning: d.Reasoning}); err != nil {
				return err
			}
		}
	}
	if out.Content != "" {
		if err := emit(StreamDelta{Role: "assistant", Content: out.Content}); err != nil {
			return err
		}
	}
	finish := out.FinishReason
	if finish == "" {
		finish = "stop"
	}
	u := out.Usage
	return emit(StreamDelta{FinishReason: finish, Usage: &u})
}

// IsResponseFormatRejected 判断上游错误是不是「不认识 response_format / json_schema」。
// 这类错误不该触发故障转移（换渠道也还是不认），应该就地剥离参数重发。
func IsResponseFormatRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "response_format") && !strings.Contains(msg, "json_schema") {
		return false
	}
	markers := []string{
		"not support", "unsupported", "unknown", "unrecognized", "invalid",
		"unexpected", "not allowed", "not permitted", "not recognized", "400", "参数",
	}
	for _, m := range markers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}
