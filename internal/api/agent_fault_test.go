package api

import (
	"strings"
	"testing"
	"time"

	"happy-relay/internal/relay"
)

// 同一渠道在 cooldown 内只受理一次自愈，避免抖动时反复惊动 Agent。
func TestFaultSchedulerAdmitDebounce(t *testing.T) {
	f := &agentFaultScheduler{lastRun: map[int64]time.Time{}}
	if !f.admit(77) {
		t.Fatal("first admit should pass")
	}
	if f.admit(77) {
		t.Fatal("second admit within cooldown should be blocked")
	}
	if !f.admit(78) {
		t.Fatal("different provider should pass")
	}
	// 手动把 77 的上次时间往前挪超过 cooldown，应重新受理。
	f.mu.Lock()
	f.lastRun[77] = time.Now().Add(-agentFaultDefaultCooldown - time.Second)
	f.mu.Unlock()
	if !f.admit(77) {
		t.Fatal("admit after cooldown should pass")
	}
}

// 故障处理任务提示词必须包含关键安全约束：只停用、不删、不改秘钥。
func TestFaultHealTaskPromptSafety(t *testing.T) {
	ev := newTestAnomalyEvent()
	p := faultHealTaskPrompt(ev)
	for _, want := range []string{"toggle_provider", "model_not_found", "不要重复停用"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	// 绝不能提示用 save_provider 半截参数停用（会覆盖秘钥）。
	if strings.Contains(p, "save_provider 带该渠道") {
		t.Fatal("prompt should not suggest save_provider for disable")
	}
}

func newTestAnomalyEvent() relay.AnomalyEvent {
	return relay.AnomalyEvent{
		ProviderID:   77,
		ProviderName: "krisphyn",
		Model:        "deepseek-v4.1-flash",
		Upstream:     "deepseek-v4.1-flash-1017",
		Kind:         relay.AnomalyNonStandard,
		Code:         "get_channel_failed",
		Message:      "No available channel",
		At:           time.Now(),
	}
}
