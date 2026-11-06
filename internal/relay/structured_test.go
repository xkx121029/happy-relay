package relay

// structured_test.go — 结构化输出的解析、校验、提取、翻译与降级。
// 全部纯内存，不打外网。

import (
	"encoding/json"
	"strings"
	"testing"
)

func testSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"age":  map[string]any{"type": "integer"},
			"tag":  map[string]any{"type": "string", "enum": []any{"A", "B"}},
		},
		"required":             []any{"name", "age"},
		"additionalProperties": false,
	}
}

func testRF() *ResponseFormat {
	return &ResponseFormat{
		Type: "json_schema", Name: "person", Strict: true, Schema: testSchema(),
		Raw: map[string]any{"type": "json_schema"},
	}
}

// ---------- 解析 ----------

func TestParseResponseFormat(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"json_schema 对象", map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "x", "strict": true, "schema": map[string]any{"type": "object"},
		}}, "json_schema"},
		{"json_object 对象", map[string]any{"type": "json_object"}, "json_object"},
		{"旧式字符串", "json_object", "json_object"},
		{"text", map[string]any{"type": "text"}, ""}, // 不干预
		{"未知类型", map[string]any{"type": "whatever"}, ""},
		{"无 type", map[string]any{}, ""},
		{"非对象", 123.0, ""},
	}
	for _, c := range cases {
		rf := ParseResponseFormat(c.in)
		got := rf.StructuredKind()
		if got != c.want {
			t.Errorf("%s: StructuredKind=%q，期望 %q", c.name, got, c.want)
		}
	}
}

func TestParseChatInputKeepsResponseFormat(t *testing.T) {
	raw := map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "x", "strict": true, "schema": map[string]any{"type": "object"},
		}},
	}
	in := ParseChatInput(raw)
	if in.ResponseFormat == nil || in.ResponseFormat.Type != "json_schema" {
		t.Fatalf("response_format 未建模：%+v", in.ResponseFormat)
	}
	if _, ok := in.Options["response_format"]; !ok {
		t.Fatal("response_format 应保留在 Options 里透传")
	}
	// 旧式字符串要被规范化成对象，避免上游只认对象。
	in2 := ParseChatInput(map[string]any{"model": "m", "response_format": "json_object"})
	if _, ok := in2.Raw["response_format"].(map[string]any); !ok {
		t.Fatalf("字符串写法未规范化成对象：%#v", in2.Raw["response_format"])
	}
}

// ---------- 提取 ----------

func TestExtractJSON(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"纯 JSON", `{"name":"A","age":1}`, `{"age":1,"name":"A"}`},
		{"带围栏", "```json\n{\"name\":\"A\",\"age\":1}\n```", `{"age":1,"name":"A"}`},
		{"前后废话", "好的，结果如下：\n{\"name\":\"A\"}\n希望有帮助", `{"name":"A"}`},
		{"字符串里的括号", `{"name":"a } b { c","age":2}`, `{"age":2,"name":"a } b { c"}`},
		{"数组", `[1,2,3]`, `[1,2,3]`},
		{"非 JSON", "我是一段普通文本", ""},
		{"空串", "", ""},
	}
	for _, c := range cases {
		got, _, ok := extractJSON(c.in)
		if c.want == "" {
			if ok {
				t.Errorf("%s: 不该解析出 JSON，实际 %s", c.name, got)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("%s: got=%q ok=%v，期望 %q", c.name, got, ok, c.want)
		}
	}
}

// ---------- 校验 ----------

func TestNormalizeStructured(t *testing.T) {
	rf := testRF()
	cases := []struct {
		name  string
		in    string
		ok    bool
		match string
	}{
		{"合格", `{"name":"A","age":3,"tag":"A"}`, true, `"name":"A"`},
		{"围栏+废话", "结果：```json\n{\"name\":\"B\",\"age\":4}\n```", true, `"name":"B"`},
		{"缺必填字段", `{"name":"A"}`, false, ""},
		{"多余字段", `{"name":"A","age":1,"oops":true}`, false, ""},
		{"类型错", `{"name":"A","age":"不是数字"}`, false, ""},
		{"enum 不符", `{"name":"A","age":1,"tag":"C"}`, false, ""},
		{"纯文本", "我无法提供个人信息", false, ""},
	}
	for _, c := range cases {
		got, ok := NormalizeStructured(rf, c.in)
		if ok != c.ok {
			t.Errorf("%s: ok=%v，期望 %v（内容 %q）", c.name, ok, c.ok, got)
			continue
		}
		if c.ok && !strings.Contains(got, c.match) {
			t.Errorf("%s: 内容 %q 不含 %q", c.name, got, c.match)
		}
	}
}

func TestNormalizeStructuredNonStrict(t *testing.T) {
	rf := testRF()
	rf.Strict = false
	// 非严格模式放宽 required 与 additionalProperties，但类型/枚举仍校验。
	if _, ok := NormalizeStructured(rf, `{"name":"A"}`); !ok {
		t.Fatal("strict=false 时缺字段应放行")
	}
	if _, ok := NormalizeStructured(rf, `{"name":"A","age":"字符串"}`); ok {
		t.Fatal("strict=false 时类型错误仍应拦截")
	}
}

func TestNormalizeJSONObjectAndText(t *testing.T) {
	obj := &ResponseFormat{Type: "json_object"}
	if _, ok := NormalizeStructured(obj, `[1,2]`); ok {
		t.Fatal("json_object 不接受数组")
	}
	if _, ok := NormalizeStructured(obj, `{"a":1}`); !ok {
		t.Fatal("json_object 应接受对象")
	}
	if got, ok := NormalizeStructured(&ResponseFormat{Type: "text"}, "随便什么文本"); !ok || got != "随便什么文本" {
		t.Fatalf("text 不该干预，实际 got=%q ok=%v", got, ok)
	}
	if got, ok := NormalizeStructured(nil, "随便什么文本"); !ok || got != "随便什么文本" {
		t.Fatalf("无 response_format 不该干预，实际 got=%q ok=%v", got, ok)
	}
}

func TestValidateSchemaNested(t *testing.T) {
	sch := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"items": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "object", "properties": map[string]any{
					"id": map[string]any{"type": "integer"},
				}, "required": []any{"id"}},
			},
		},
		"required": []any{"items"},
	}
	var good, bad any
	_ = json.Unmarshal([]byte(`{"items":[{"id":1},{"id":2}]}`), &good)
	_ = json.Unmarshal([]byte(`{"items":[{"id":"x"}]}`), &bad)
	if err := validateSchema(good, sch, true); err != nil {
		t.Fatalf("嵌套合法对象被误杀：%v", err)
	}
	if err := validateSchema(bad, sch, true); err == nil {
		t.Fatal("嵌套类型错误未拦住")
	}
}

// ---------- Gemini 翻译 ----------

func TestApplyStructuredGemini(t *testing.T) {
	body := map[string]any{}
	rf := testRF()
	ApplyStructuredGemini(body, rf)
	cfg, _ := body["generationConfig"].(map[string]any)
	if cfg == nil || cfg["responseMimeType"] != "application/json" {
		t.Fatalf("未设置 responseMimeType：%#v", body)
	}
	gs, _ := cfg["responseSchema"].(map[string]any)
	if gs == nil || gs["type"] != "OBJECT" {
		t.Fatalf("type 应大写：%#v", gs)
	}
	if _, has := gs["additionalProperties"]; has {
		t.Fatal("Gemini 不认 additionalProperties，必须裁掉")
	}
	props, _ := gs["properties"].(map[string]any)
	age, _ := props["age"].(map[string]any)
	if age["type"] != "INTEGER" {
		t.Fatalf("嵌套 type 未大写：%#v", age)
	}
}

// ---------- 降级 ----------

func TestCloneForStructuredFallback(t *testing.T) {
	rf := testRF()
	raw := map[string]any{
		"model":           "m",
		"stream":          true,
		"stream_options":  map[string]any{"include_usage": true},
		"response_format": map[string]any{"type": "json_schema"},
		"messages": []any{
			map[string]any{"role": "system", "content": "你是助手"},
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	in := ParseChatInput(raw)
	in.ResponseFormat = rf
	cp := in.CloneForStructuredFallback(rf)

	if _, has := cp.Raw["response_format"]; has {
		t.Fatal("Raw 里的 response_format 未剥离")
	}
	if _, has := cp.Options["response_format"]; has {
		t.Fatal("Options 里的 response_format 未剥离")
	}
	if _, has := cp.Raw["stream"]; has {
		t.Fatal("降级重发必须去掉 stream:true，否则上游回 SSE 会解析失败")
	}
	if cp.ResponseFormat != nil {
		t.Fatal("降级副本不该让适配器再加原生结构化字段")
	}
	if !cp.StructuredDegraded {
		t.Fatal("未打降级标记，会无限重发")
	}
	if !strings.Contains(cp.SystemPrompt(), "JSON Schema") {
		t.Fatalf("未注入 schema 提示词：%q", cp.SystemPrompt())
	}
	// 原请求不能被改动（故障转移还要用）。
	if _, has := in.Raw["response_format"]; !has {
		t.Fatal("原请求被污染了")
	}
	if strings.Contains(in.SystemPrompt(), "JSON Schema") {
		t.Fatal("原请求的 system 被污染了")
	}
	// 客户端原本的 system 要保留。
	if !strings.Contains(cp.SystemPrompt(), "你是助手") {
		t.Fatalf("客户端 system 丢失：%q", cp.SystemPrompt())
	}
}

func TestStructuredHint(t *testing.T) {
	if !strings.Contains(testRF().Hint(), "JSON Schema") {
		t.Fatal("json_schema 提示词应包含 schema")
	}
	if !strings.Contains((&ResponseFormat{Type: "json_object"}).Hint(), "JSON object") {
		t.Fatal("json_object 提示词应说明输出对象")
	}
	if (&ResponseFormat{Type: "text"}).Hint() != "" {
		t.Fatal("text 不该有提示词")
	}
}

// ---------- 错误识别 ----------

func TestIsResponseFormatRejected(t *testing.T) {
	yes := []error{
		errOf(`上游返回 400：{"error":{"message":"Unknown parameter: response_format"}}`),
		errOf(`上游返回 400：Unsupported parameter: 'response_format' is not supported`),
		errOf(`上游返回 400：响应格式参数不支持 response_format`),
	}
	for _, e := range yes {
		if !IsResponseFormatRejected(e) {
			t.Errorf("应识别为参数拒绝：%v", e)
		}
	}
	no := []error{
		nil,
		errOf("上游返回 401：Unauthorized"),
		errOf("上游返回 429：rate limit"),
		errOf("connection reset by peer"),
	}
	for _, e := range no {
		if IsResponseFormatRejected(e) {
			t.Errorf("不该识别为参数拒绝：%v", e)
		}
	}
}

type plainErr string

func (e plainErr) Error() string { return string(e) }
func errOf(s string) error       { return plainErr(s) }

func TestNativeSchemaCandidate(t *testing.T) {
	if !NativeSchemaCandidate("openai") || !NativeSchemaCandidate("gemini") {
		t.Fatal("OpenAI / Gemini 应先试原生")
	}
	if NativeSchemaCandidate("anthropic") {
		t.Fatal("Anthropic 本来就不带 response_format，不该白试一次")
	}
}
