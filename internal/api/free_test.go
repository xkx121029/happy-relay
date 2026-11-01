package api

import "testing"

func TestDetectFreeModel(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		obj     map[string]any
		wantFree bool
		wantDaily int
		wantReason string
	}{
		{
			name:      "openrouter free suffix",
			id:        "deepseek/deepseek-r1:free",
			obj:       map[string]any{},
			wantFree:  true,
			wantDaily: 200,
			wantReason: "模型名以 :free 结尾（OpenRouter 约定，每日 200 次免费）",
		},
		{
			name:      "uppercase FREE suffix",
			id:        "Meta-Llama/Llama-3.3-70B-Instruct:FREE",
			obj:       map[string]any{},
			wantFree:  true,
			wantDaily: 200,
			wantReason: "模型名以 :free 结尾（OpenRouter 约定，每日 200 次免费）",
		},
		{
			name:   "pricing zero string",
			id:     "openai/gpt-3.5-turbo",
			obj:    map[string]any{"pricing": map[string]any{"prompt": "0", "completion": "0"}},
			wantFree: true,
			wantDaily: 0,
			wantReason: "上游 pricing.prompt/completion 均为 0（免费）",
		},
		{
			name:   "pricing zero trailing zeros",
			id:     "x/y",
			obj:    map[string]any{"pricing": map[string]any{"prompt": "0.0000", "completion": "0.0"}},
			wantFree: true,
			wantDaily: 0,
			wantReason: "上游 pricing.prompt/completion 均为 0（免费）",
		},
		{
			name:   "pricing nonzero",
			id:     "openai/gpt-4o",
			obj:    map[string]any{"pricing": map[string]any{"prompt": "0.000005", "completion": "0.000015"}},
			wantFree: false,
			wantDaily: 0,
			wantReason: "",
		},
		{
			name:   "no pricing no suffix",
			id:     "anthropic/claude-3-5-sonnet",
			obj:    map[string]any{"context_length": 200000},
			wantFree: false,
			wantDaily: 0,
			wantReason: "",
		},
		{
			name:   "pricing missing completion",
			id:     "x/y",
			obj:    map[string]any{"pricing": map[string]any{"prompt": "0"}},
			wantFree: false,
			wantDaily: 0,
			wantReason: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			free, daily, reason := detectFreeModel(c.id, c.obj)
			if free != c.wantFree {
				t.Fatalf("free: got %v want %v", free, c.wantFree)
			}
			if daily != c.wantDaily {
				t.Fatalf("daily: got %d want %d", daily, c.wantDaily)
			}
			if reason != c.wantReason {
				t.Fatalf("reason: got %q want %q", reason, c.wantReason)
			}
		})
	}
}

func TestIsZeroPrice(t *testing.T) {
	ok := []any{"0", "0.0", "0.0000", "0.", float64(0), int(0), "  0  "}
	for _, v := range ok {
		if !isZeroPrice(v) {
			t.Fatalf("expected %v to be zero price", v)
		}
	}
	notOK := []any{"0.5", "10", "0.000005", float64(0.5), int(1), "", "abc"}
	for _, v := range notOK {
		if isZeroPrice(v) {
			t.Fatalf("expected %v to NOT be zero price", v)
		}
	}
}
