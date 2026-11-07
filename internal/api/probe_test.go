package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestProbeUpstreamLatency 验证 probeUpstream 的延迟字段确实被填充：
// 之前因为「无名返回值 + defer 写局部副本」，调用方拿到的 latency 永远是 0。
// 这个 bug 在巡检功能上线前一直没暴露，因为连通性测试页面根本没展示延迟。
// 用本地 httptest 服务，不依赖外网，确定性高。
func TestProbeUpstreamLatency(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 15 * time.Second}
	r := probeUpstream(context.Background(), client, "openai", srv.URL, "sk-bogus", false)
	if r.Latency <= 0 {
		t.Fatalf("延迟未被记录：got %d，期望 > 0", r.Latency)
	}
	if !r.OK {
		t.Fatalf("本应探测成功，却得到 ok=%v，status=%d", r.OK, r.Status)
	}
	t.Logf("延迟记录正常：%dms", r.Latency)
}

// TestPickModalities 上游条目自带官方模态标注时优先用真实值：
// OpenRouter 的 architecture.input_modalities、顶层字段、老式 modality 字符串都要认。
func TestPickModalities(t *testing.T) {
	cases := []struct {
		name    string
		obj     map[string]any
		wantIn  []string
		wantOut []string
	}{
		{"OpenRouter architecture 标注", map[string]any{
			"architecture": map[string]any{
				"input_modalities":  []any{"text", "image", "file"},
				"output_modalities": []any{"text"},
			},
		}, []string{"text", "image", "file"}, []string{"text"}},
		{"顶层数组字段", map[string]any{
			"input_modalities": []any{"text", "audio"},
		}, []string{"text", "audio"}, nil},
		{"modality 字符串", map[string]any{
			"modality": "text+image->text",
		}, []string{"text", "image"}, []string{"text"}},
		{"未知模态被丢弃后回退", map[string]any{
			"input_modalities": []any{"wat", 42},
		}, nil, nil},
		{"别名归一", map[string]any{
			"input_modalities": []any{"TEXT", "pdf", "vision"},
		}, []string{"text", "file", "image"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in, out := pickModalities(c.obj)
			if !equalStrings(in, c.wantIn) {
				t.Fatalf("输入模态 = %v，期望 %v", in, c.wantIn)
			}
			if !equalStrings(out, c.wantOut) {
				t.Fatalf("输出模态 = %v，期望 %v", out, c.wantOut)
			}
		})
	}
}

// TestExtractModelsUsesModalityAnnotations 探测结果必须带上官方标注的模态，
// 无标注的模型回退按名字推断（至少是 text）。
func TestExtractModelsUsesModalityAnnotations(t *testing.T) {
	raw := map[string]any{"data": []any{
		map[string]any{"id": "or/vision", "architecture": map[string]any{
			"input_modalities": []any{"text", "image"},
		}},
		map[string]any{"id": "or/audio", "input_modalities": []any{"text", "audio"}},
		map[string]any{"id": "no-annotation"},
	}}
	models := extractModels(raw, "openai")
	byID := map[string]probeModel{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if got := byID["or/vision"].InputModalities; !equalStrings(got, []string{"text", "image"}) {
		t.Fatalf("architecture 标注未生效：%v", got)
	}
	if got := byID["or/audio"].InputModalities; !equalStrings(got, []string{"text", "audio"}) {
		t.Fatalf("顶层标注未生效：%v", got)
	}
	// 名字里没有视觉关键词 → 名字推断兜底为纯文本。
	if got := byID["no-annotation"].InputModalities; !equalStrings(got, []string{"text"}) {
		t.Fatalf("无标注应回退名字推断：%v", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
