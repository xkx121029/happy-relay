package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"happy-relay/internal/store"
)

// OpenAIAdapter 适配 OpenAI 风格的 /v1 接口，也是绝大多数中转商与自部署服务的通用协议。
type OpenAIAdapter struct{}

func (a *OpenAIAdapter) url(up Upstream, path string) string {
	return strings.TrimRight(up.BaseURL, "/") + path
}

func authHeader(up Upstream) map[string]string {
	if up.APIKey == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + up.APIKey}
}

// buildBody 以原始请求体为基底，套用模型默认参数并替换上游模型名。
// 这样未知字段也能原样透传给上游，兼容各家扩展参数。
//
// messages 以 in.Raw 为准：客户端原始消息里可能带 reasoning_content 等
// 本项目不建模的字段，整体重建会丢掉它们。
// 模型配置的前置提示词由 injectSystemPrompt 同步回写进 in.Raw["messages"]，
// 所以这里不需要额外处理（见 prompt.go 的说明）。
// 若调用方只填了结构化的 in.Messages（程序化调用，Raw 为空），
// 这里兜底把消息序列化成 OpenAI wire 格式，避免上游收到空 messages。
// 包级函数：WorkBuddyAdapter 等协议近似OpenAI 的适配器也复用它。
func buildBody(m store.Model, in *ChatInput) map[string]any {
	body := make(map[string]any, len(in.Raw)+len(in.Options)+2)
	for k, v := range in.Raw {
		body[k] = v
	}
	for k, v := range in.Options {
		body[k] = v
	}
	if _, ok := body["messages"]; !ok && len(in.Messages) > 0 {
		body["messages"] = openAIMessages(in.Messages)
	}
	body["model"] = m.UpstreamName
	// 思考档位翻译：OpenAI 系写 reasoning_effort，智谱/混元这类混合思考模型写开关。
	ApplyReasoningEffort(body, m, in)
	return body
}

// openAIMessages 把归一化消息序列化回 OpenAI chat completions 的 wire 格式。
func openAIMessages(msgs []ChatMessage) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		m := map[string]any{"role": msg.Role}
		switch {
		case hasImagePart(msg.Parts):
			// 多模态消息：content 是分段数组。
			parts := make([]map[string]any, 0, len(msg.Parts))
			for _, p := range msg.Parts {
				if p.Type == "image" {
					url := p.Remote
					if url == "" && len(p.Data) > 0 {
						url = "data:" + p.MIME + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
					}
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
				} else {
					parts = append(parts, map[string]any{"type": "text", "text": p.Text})
				}
			}
			m["content"] = parts
		default:
			m["content"] = msg.Content
		}
		if msg.Name != "" {
			m["name"] = msg.Name
		}
		if msg.ToolCallID != "" {
			m["tool_call_id"] = msg.ToolCallID
		}
		if len(msg.ToolCalls) > 0 {
			tcs := make([]map[string]any, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				tcs = append(tcs, map[string]any{
					"id": tc.ID, "type": "function",
					"function": map[string]any{"name": tc.Name, "arguments": tc.Arguments},
				})
			}
			m["tool_calls"] = tcs
		}
		out = append(out, m)
	}
	return out
}

func hasImagePart(parts []ContentPart) bool {
	for _, p := range parts {
		if p.Type == "image" {
			return true
		}
	}
	return false
}

func (a *OpenAIAdapter) Chat(ctx context.Context, up Upstream, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error) {
	body := buildBody(m, in)
	// in.Stream 只决定解析方式，wire 请求体必须同步带上 stream 标记，
	// 否则上游会返回完整 JSON，调用方误以为自己拿到了流式响应。
	if in.Stream && emit != nil {
		body["stream"] = true
		// 主流 OpenAI 兼容上游默认不在流里返回 usage，必须显式声明；
		// 否则 consumeStream 解析不到 token，调用日志会记成 0 输出。
		// 客户端自己带了 stream_options 时尊重客户端（如 include_usage=false）。
		if _, ok := body["stream_options"]; !ok {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	resp, err := doJSON(ctx, up, "POST", a.url(up, "/chat/completions"), authHeader(up), body)
	if err != nil {
		return nil, err
	}
	if in.Stream && emit != nil {
		return consumeStream(resp, m, in, emit)
	}
	raw, err := decodeJSONBytes(resp)
	if err != nil {
		return nil, err
	}
	if ue := upstreamErrorFromEnvelope(raw); ue != nil {
		return nil, ue
	}
	return parseOpenAIChat(raw, m.Name), nil
}

// consumeStream 逐条读取上游 SSE，把增量回调给上层。
// 上游已是 OpenAI 格式，这里做归一化后转发，未知字段直接丢弃。
// 包级函数：WorkBuddyAdapter（官方上游同为 OpenAI 兼容 SSE）也复用它。
//
// 关键兜底：部分 OpenAI 兼容上游（尤其是套了 CDN / 网关 / 老旧自建服务）即使
// 收到 stream:true 也会忽略它，直接回一个完整的 JSON 对象。此前这里无条件按
// SSE 解析，bufio.Scanner 读到的整行不以 "data:" 开头，被全部丢弃，最终
// out.Content / out.Usage 全空——客户端只收到 role+结束帧（看起来「零输出」），
// 调用日志记 0 token，而上游明明正常回复了。这里先 peek 首行判断实际形态：
// 是 JSON 就走非流式解析，并把整段内容作为一帧 emit，保证客户端和日志都有内容。
func consumeStream(resp *http.Response, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error) {
	defer resp.Body.Close()

	// 用 bufio.Reader 预读一小段判断响应形态，再把 reader 交给 SSE 解析器，
	// 避免预读丢数据。SSE 规范要求每行以 "data:" 开头，所以首字节是 '{'
	// 只可能是完整的 JSON 响应——即上游忽略了 stream:true。
	br := bufio.NewReader(resp.Body)
	head, _ := br.Peek(2048)
	trimmed := strings.TrimLeft(string(head), " \t\r\n")
	if strings.HasPrefix(trimmed, "{") {
		// 上游没按 stream 回：按完整 JSON 解析，并把内容作为一帧下发。
		raw, err := io.ReadAll(io.LimitReader(br, 32*1024*1024))
		if err != nil {
			return nil, err
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		if ue := upstreamErrorFromEnvelope(obj); ue != nil {
			return nil, ue
		}
		out := parseOpenAIChat(obj, m.Name)
		if emit != nil {
			delta := StreamDelta{
				Role:         "assistant",
				Content:      out.Content,
				Reasoning:    out.Reasoning,
				ToolCalls:    out.ToolCalls,
				FinishReason: out.FinishReason,
			}
			if u := out.Usage; u.TotalTokens > 0 {
				delta.Usage = &u
			}
			if err := emit(delta); err != nil {
				return nil, err
			}
		}
		return out, nil
	}

	reader := newSSEReader(br)
	out := &ChatOutput{ID: "chatcmpl-relay", Model: m.Name}
	var content, reasoning strings.Builder
	acc := newToolAccumulator()

	for {
		ev, ok, err := reader.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		// 关键：new-api / 部分网关在「无可用通道、模型名失效、额度耗尽」时，
		// 会用 HTTP 200 + SSE 帧塞一个 error 对象（code=get_channel_failed /
		// model_not_found 等），而不是返回非 2xx。此前这里只认 choices/usage，
		// error 帧因为 has=false 被静默丢弃 → 流被当成空成功 → 客户端空输出、
		// 日志记 200/0 token。这里把它转成标准 UpstreamError，交给上层故障转移
		// 换渠道/熔断/自动禁用，让「时好时坏」收敛到可用渠道。
		if ue := upstreamErrorFromEnvelope(chunk); ue != nil {
			return nil, ue
		}
		if id := asString(chunk["id"]); id != "" {
			out.ID = id
		}
		delta := StreamDelta{}
		has := false
		choices, _ := chunk["choices"].([]any)
		for _, cv := range choices {
			choice, _ := cv.(map[string]any)
			if fr := asString(choice["finish_reason"]); fr != "" {
				delta.FinishReason = fr
				out.FinishReason = fr
				has = true
			}
			d, _ := choice["delta"].(map[string]any)
			if d == nil {
				continue
			}
			if role := asString(d["role"]); role != "" {
				delta.Role = role
				has = true
			}
			if c := contentString(d["content"]); c != "" {
				delta.Content = c
				content.WriteString(c)
				has = true
			}
			if r := firstNonEmpty(asString(d["reasoning_content"]), asString(d["reasoning"])); r != "" {
				delta.Reasoning = r
				reasoning.WriteString(r)
				has = true
			}
			if calls := acc.add(d["tool_calls"]); len(calls) > 0 {
				delta.ToolCalls = calls
				has = true
			}
		}
		if u, ok := chunk["usage"].(map[string]any); ok {
			if parsed := parseUsage(u); parsed != nil {
				delta.Usage = parsed
				out.Usage = *parsed
				has = true
			}
		}
		if has {
			if err := emit(delta); err != nil {
				return nil, err
			}
		}
	}
	out.Content = content.String()
	out.Reasoning = reasoning.String()
	out.ToolCalls = acc.result()
	if out.FinishReason == "" {
		// 上游没给结束原因时按有没有工具调用兜底，否则带工具调用的流会被
		// 标成 stop，严格客户端不会去执行工具。
		if len(out.ToolCalls) > 0 {
			out.FinishReason = "tool_calls"
		} else {
			out.FinishReason = "stop"
		}
	}
	return out, nil
}

// toolAccumulator 处理流式 tool_calls 分片：同 index 的 name/arguments 需要拼接。
//
// 关键点：它同时承担两个互相矛盾的职责，必须分开对待——
//   - 对下（结果聚合）要「累加后的完整 JSON」，给非流式回包和日志用（result）；
//   - 对上（流式下发）只能给「本帧新增的那一段」，因为标准客户端是按
//     arguments += 每帧.arguments 拼接的，发累加快照会被拼成 {{"city"... 这种非法 JSON。
//
// 早期实现两处共用同一个累加值整发，导致所有流式工具调用参数都重复前缀，
// 工具参数解析失败后变成 {}，客户端报 invalid arguments 并死循环重试。
type toolAccumulator struct {
	byIndex map[int]*ToolCall
	order   []int
	// sent 记录每个 index 已经下发给客户端的 arguments 长度，只用于切片取增量。
	// 多个并行调用各自独立计数，互不影响。
	sent map[int]int
	// announced 记录该 index 的 id / name 是否已经随首帧发过，之后不再重复。
	announced map[int]bool
}

func newToolAccumulator() *toolAccumulator {
	return &toolAccumulator{
		byIndex:   map[int]*ToolCall{},
		sent:      map[int]int{},
		announced: map[int]bool{},
	}
}

// add 消费上游一帧里的 tool_calls，返回**只含本帧新增片段**的增量 ToolCall。
// 内部仍然维护完整累加值，供 result() 给非流式回包使用。
func (t *toolAccumulator) add(v any) []ToolCall {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]ToolCall, 0, len(arr))
	for _, it := range arr {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		idx := 0
		if n, ok := obj["index"].(float64); ok {
			idx = int(n)
		}
		cur, exists := t.byIndex[idx]
		if !exists {
			cur = &ToolCall{Index: idx}
			t.byIndex[idx] = cur
			t.order = append(t.order, idx)
		}
		if id := asString(obj["id"]); id != "" {
			cur.ID = id
		}
		if fn, ok := obj["function"].(map[string]any); ok {
			if name := asString(fn["name"]); name != "" {
				cur.Name = name
			}
			switch args := fn["arguments"].(type) {
			case string:
				cur.Arguments += args
			case map[string]any, []any:
				// 少数上游把参数直接给成对象（非标准），只能整段拼进去。
				b, _ := json.Marshal(args)
				cur.Arguments += string(b)
			}
		}
		// 取增量：切片只复制新增部分，代价 O(增量长度)，不会每帧重扫全量。
		prev := t.sent[idx]
		if prev > len(cur.Arguments) {
			prev = len(cur.Arguments) // 防御：上游若回退，不切出负数区间
		}
		piece := cur.Arguments[prev:]
		if piece != "" {
			t.sent[idx] = len(cur.Arguments)
		}
		// id / name 只在首次出现时下发一次，之后不再重复。
		announce := !t.announced[idx] && (cur.ID != "" || cur.Name != "")
		if piece == "" && !announce {
			continue // 本帧对这个调用没有任何新增信息，不产生空帧
		}
		t.announced[idx] = t.announced[idx] || announce
		d := ToolCall{Index: idx, Arguments: piece}
		if announce {
			d.ID, d.Name = cur.ID, cur.Name
		}
		out = append(out, d)
	}
	return out
}

func (t *toolAccumulator) result() []ToolCall {
	if len(t.order) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(t.order))
	for _, idx := range t.order {
		if c, ok := t.byIndex[idx]; ok {
			out = append(out, *c)
		}
	}
	return out
}

// buildImageBody 组装图片生成请求体。
//
// 默认（standard）遵循 OpenAI 标准：response_format 与参考图放请求体顶层。
// 当模型配置 image_mode=extra_body 时（如 Agnes Image 2.1 Flash 明确要求），
// 这两类字段会被合并进 extra_body，避免顶层出现 response_format 导致上游报错。
// 客户端自己传入的 extra_body 字段优先，不会被覆盖。
func buildImageBody(m store.Model, in *ImageInput) map[string]any {
	body := map[string]any{
		"model":  m.UpstreamName,
		"prompt": in.Prompt,
	}
	if in.N > 0 {
		body["n"] = in.N
	}
	if in.Size != "" {
		body["size"] = in.Size
	}

	extra := map[string]any{}
	if raw, ok := in.Options["extra_body"].(map[string]any); ok {
		for k, v := range raw {
			extra[k] = v
		}
	}
	useExtra := m.Config.ImageMode == store.ImageModeExtraBody

	if len(in.Images) > 0 {
		if useExtra {
			if _, exists := extra["image"]; !exists {
				extra["image"] = in.Images
			}
		} else {
			body["image"] = in.Images
		}
	}
	if in.ResponseFormat != "" {
		if useExtra {
			if _, exists := extra["response_format"]; !exists {
				extra["response_format"] = in.ResponseFormat
			}
		} else {
			body["response_format"] = in.ResponseFormat
		}
	}

	// 其余参数原样透传，已显式设置的字段优先。
	for k, v := range in.Options {
		if k == "extra_body" {
			continue
		}
		if _, exists := body[k]; !exists {
			body[k] = v
		}
	}
	if len(extra) > 0 {
		body["extra_body"] = extra
	}
	return body
}

func (a *OpenAIAdapter) Image(ctx context.Context, up Upstream, m store.Model, in *ImageInput) (*ImageOutput, error) {
	body := buildImageBody(m, in)
	resp, err := doJSON(ctx, up, "POST", a.url(up, "/images/generations"), authHeader(up), body)
	if err != nil {
		return nil, err
	}
	raw, err := decodeJSONBytes(resp)
	if err != nil {
		return nil, err
	}
	out := &ImageOutput{}
	if v, ok := raw["created"].(float64); ok {
		out.Created = int64(v)
	}
	items, _ := raw["data"].([]any)
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		item := ImageItem{}
		item.URL, _ = obj["url"].(string)
		item.B64, _ = obj["b64_json"].(string)
		item.Revised, _ = obj["revised_prompt"].(string)
		out.Items = append(out.Items, item)
	}
	if u, ok := raw["usage"].(map[string]any); ok {
		out.Usage = parseUsage(u)
	}
	if len(out.Items) == 0 {
		return nil, &UpstreamError{StatusCode: 200, Message: "上游未返回任何图片数据"}
	}
	return out, nil
}

func (a *OpenAIAdapter) Embedding(ctx context.Context, up Upstream, m store.Model, in *EmbeddingInput) (*EmbeddingOutput, error) {
	body := map[string]any{"model": m.UpstreamName, "input": in.Input}
	resp, err := doJSON(ctx, up, "POST", a.url(up, "/embeddings"), authHeader(up), body)
	if err != nil {
		return nil, err
	}
	raw, err := decodeJSONBytes(resp)
	if err != nil {
		return nil, err
	}
	out := &EmbeddingOutput{}
	items, _ := raw["data"].([]any)
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		arr, _ := obj["embedding"].([]any)
		vec := make([]float32, 0, len(arr))
		for _, v := range arr {
			if f, ok := v.(float64); ok {
				vec = append(vec, float32(f))
			}
		}
		out.Vectors = append(out.Vectors, vec)
	}
	if u, ok := raw["usage"].(map[string]any); ok {
		if parsed := parseUsage(u); parsed != nil {
			out.Usage = *parsed
		}
	}
	return out, nil
}

// ---------- 语音 ----------

// Speech 调用文本转语音接口。上游返回的是音频字节流，
// 这里只做状态码校验就把流交出去，不做解析，避免大音频占内存。
func (a *OpenAIAdapter) Speech(ctx context.Context, up Upstream, m store.Model, in *SpeechInput) (*SpeechOutput, error) {
	body := map[string]any{"model": m.UpstreamName, "input": in.Input}
	if in.Voice != "" {
		body["voice"] = in.Voice
	}
	if in.Format != "" {
		body["response_format"] = in.Format
	}
	if in.Speed > 0 {
		body["speed"] = in.Speed
	}
	for k, v := range in.Options {
		if _, exists := body[k]; !exists {
			body[k] = v
		}
	}
	resp, err := doJSON(ctx, up, "POST", a.url(up, "/audio/speech"), authHeader(up), body)
	if err != nil {
		return nil, err
	}
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" {
		ct = "audio/mpeg"
	}
	return &SpeechOutput{ContentType: ct, Body: resp.Body}, nil
}

// Transcription 调用语音转文字接口。
// 请求以 multipart 重新编码，因此这里要把客户端传来的对外模型名换成本次命中的上游模型名；
// 其余字段原样带上，language、prompt、response_format 等参数不会丢失。
func (a *OpenAIAdapter) Transcription(ctx context.Context, up Upstream, m store.Model, in *TranscriptionInput) (*TranscriptionOutput, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if len(in.FileData) > 0 {
		name := in.FileName
		if name == "" {
			name = "audio.mp3"
		}
		fw, err := mw.CreateFormFile("file", name)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(in.FileData); err != nil {
			return nil, err
		}
	}
	if err := mw.WriteField("model", m.UpstreamName); err != nil {
		return nil, err
	}
	for k, v := range in.Options {
		if k == "model" || k == "file" {
			continue
		}
		s, ok := v.(string)
		if !ok {
			b, _ := json.Marshal(v)
			s = string(b)
		}
		if err := mw.WriteField(k, s); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	resp, err := doRaw(ctx, up, "POST", a.url(up, "/audio/transcriptions"),
		mw.FormDataContentType(), authHeader(up), buf.Bytes())
	if err != nil {
		return nil, err
	}
	raw, err := decodeJSONBytes(resp)
	if err != nil {
		return nil, err
	}
	return &TranscriptionOutput{Text: jsonPathString(raw, "text"), Raw: raw}, nil
}

// ---------- 响应解析 ----------

func parseUsage(u map[string]any) *Usage {
	get := func(k string) int {
		if v, ok := u[k].(float64); ok {
			return int(v)
		}
		return 0
	}
	usage := &Usage{
		PromptTokens:     get("prompt_tokens"),
		CompletionTokens: get("completion_tokens"),
		TotalTokens:      get("total_tokens"),
		// Anthropic 原生 / 透传上游常把缓存字段放在顶层。
		CacheReadTokens:     get("cache_read_input_tokens"),
		CacheCreationTokens: get("cache_creation_input_tokens"),
	}
	// OpenAI 系把缓存命中放到 prompt_tokens_details 里。
	if det, ok := u["prompt_tokens_details"].(map[string]any); ok {
		if v, ok := det["cached_tokens"].(float64); ok && v > 0 {
			usage.CacheReadTokens = int(v)
		}
		if v, ok := det["cache_read_input_tokens"].(float64); ok && v > 0 {
			usage.CacheReadTokens = int(v)
		}
	}
	if usage.CacheReadTokens > 0 && usage.CacheReadTokens <= usage.PromptTokens {
		// OpenAI 的 prompt_tokens 是「含缓存命中」的总输入，计费时要先减出来。
		usage.CacheInPrompt = true
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage
}

// contentString 处理 content 既可能是字符串也可能是分片数组的情况。
func contentString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, p := range t {
			if obj, ok := p.(map[string]any); ok {
				if s, ok := obj["text"].(string); ok {
					b.WriteString(s)
				}
			}
		}
		return b.String()
	}
	return ""
}

// upstreamErrorFromEnvelope 从「HTTP 200 但 body/SSE 帧里带 error 对象」的响应里
// 提取上游错误。new-api 这类多通道网关在通道临时不可用时，不返回非 2xx，
// 而是回 200 + {"error":{...,"code":"get_channel_failed"}}（流式则包在 data: 帧里）。
// 此前解析层只认 choices/usage，把这种 error 帧静默丢弃当成空成功，导致客户端
// 空流、调用日志记 200/0 token。这里把它转成标准 UpstreamError，让故障转移、
// 熔断、自动禁用等既有链路正常接管。
//
// 返回 nil 表示这不是错误响应（无 error 字段、error:null 或无可读内容）。
func upstreamErrorFromEnvelope(obj map[string]any) *UpstreamError {
	if obj == nil {
		return nil
	}
	raw, _ := obj["error"]
	if raw == nil {
		return nil
	}
	var code, message, etype string
	switch e := raw.(type) {
	case map[string]any:
		code = firstNonEmpty(asString(e["code"]), asString(e["type"]))
		message = firstNonEmpty(asString(e["message"]), asString(e["msg"]))
		etype = asString(e["type"])
	case string:
		message = e
	default:
		return nil
	}
	if message == "" && code == "" {
		return nil
	}
	// Body 保留整段原始 JSON：bizCodeFromBody / modelMissingError 依赖它取业务码。
	body, _ := json.Marshal(obj)
	if message == "" {
		message = "上游返回错误：" + code
	}
	if etype != "" && !strings.Contains(strings.ToLower(message), strings.ToLower(etype)) {
		message = "[" + etype + "] " + message
	}
	// StatusCode 用 200：HTTP 层确实成功了，真正的语义在 body 里。
	// DecideRetry 对 200 返回 RetryNext（换渠道），正是我们想要的。
	return &UpstreamError{StatusCode: 200, Body: string(body), Message: message, NonStandard: true}
}

func parseOpenAIChat(raw map[string]any, model string) *ChatOutput {
	out := &ChatOutput{Model: model}
	out.ID, _ = raw["id"].(string)
	if out.ID == "" {
		out.ID = "chatcmpl-relay"
	}
	choices, _ := raw["choices"].([]any)
	if len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		msg, _ := choice["message"].(map[string]any)
		if msg == nil {
			msg, _ = choice["delta"].(map[string]any)
		}
		if msg != nil {
			out.Content = contentString(msg["content"])
			out.Reasoning = firstNonEmpty(
				asString(msg["reasoning_content"]), asString(msg["reasoning"]))
			out.ToolCalls = parseToolCalls(msg["tool_calls"])
		}
		out.FinishReason, _ = choice["finish_reason"].(string)
	}
	if out.FinishReason == "" {
		out.FinishReason = "stop"
	}
	if u, ok := raw["usage"].(map[string]any); ok {
		if parsed := parseUsage(u); parsed != nil {
			out.Usage = *parsed
		}
	}
	if out.Model == "" {
		out.Model, _ = raw["model"].(string)
	}
	return out
}

func parseToolCalls(v any) []ToolCall {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]ToolCall, 0, len(arr))
	for _, it := range arr {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		call := ToolCall{}
		call.ID, _ = obj["id"].(string)
		if fn, ok := obj["function"].(map[string]any); ok {
			call.Name, _ = fn["name"].(string)
			switch args := fn["arguments"].(type) {
			case string:
				call.Arguments = args
			case nil:
			default:
				b, _ := json.Marshal(args)
				call.Arguments = string(b)
			}
		}
		out = append(out, call)
	}
	return out
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
