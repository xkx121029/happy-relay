package relay

import (
	"net/http"
	"testing"

	"happy-relay/internal/store"
)

// 只有带 NonStandard 标记的 UpstreamError 才产生异常事件。
// 普通 401/429/5xx 由既有熔断/自动禁用处理，不惊动 Agent。
func TestAnomalyFromErrorOnlyNonStandard(t *testing.T) {
	p := store.Provider{ID: 7, Name: "krisphyn"}

	nonStd := &UpstreamError{StatusCode: 200, Body: `{"error":{"code":"get_channel_failed"}}`, NonStandard: true}
	ev := anomalyFromError(p, "deepseek", "deepseek-1017", nonStd)
	if ev == nil {
		t.Fatal("NonStandard error should produce anomaly event")
	}
	if ev.ProviderID != 7 || ev.ProviderName != "krisphyn" || ev.Code != "get_channel_failed" {
		t.Fatalf("bad event: %+v", ev)
	}
	if ev.Kind != AnomalyNonStandard {
		t.Fatalf("kind = %s, want non_standard", ev.Kind)
	}

	// 普通 429 不应触发。
	normal := &UpstreamError{StatusCode: http.StatusTooManyRequests, Body: `{"error":{"code":"rate_limit"}}`}
	if ev := anomalyFromError(p, "m", "u", normal); ev != nil {
		t.Fatalf("ordinary 429 should not produce anomaly: %+v", ev)
	}

	// 非 UpstreamError 也不触发。
	if ev := anomalyFromError(p, "m", "u", errPlain("boom")); ev != nil {
		t.Fatalf("plain error should not produce anomaly: %+v", ev)
	}
}

type errPlain string

func (e errPlain) Error() string { return string(e) }
