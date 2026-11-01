package relay

import (
	"context"
	"errors"
	"testing"

	"happy-relay/internal/store"
)

func mkTarget(id int64, upstream string) Target {
	return Target{Provider: store.Provider{ID: id}, UpstreamName: upstream}
}

// 一个被模型级熔断视为「硬错误」应标记为不可用；其余种类不应计数。
func TestIsModelBreakingError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"5xx backend exception (WB -101 的 HTTP 500)", &UpstreamError{StatusCode: 500, Message: "system exception"}, true},
		{"WB 11102 模型被封", &UpstreamError{StatusCode: 400, Body: `{"code":11102,"msg":"model disabled"}`}, true},
		{"401 auth not breaking", &UpstreamError{StatusCode: 401, Message: "unauthorized"}, false},
		{"429 rate limit not breaking", &UpstreamError{StatusCode: 429, Message: "too many requests"}, false},
		{"403 WB 11140 account restricted (channel-level)", &UpstreamError{StatusCode: 403, Body: `{"code":11140,"msg":"account restricted"}`}, false},
		{"400 WB 11101 param invalid (channel-config)", &UpstreamError{StatusCode: 400, Body: `{"code":11101,"msg":"request illegal"}`}, false},
		{"400 WB 11128 request illegal (channel-config)", &UpstreamError{StatusCode: 400, Body: `{"code":11128,"msg":"request illegal"}`}, false},
		{"transport connection refused", errors.New("dial tcp 1.2.3.4:443: connection refused"), true},
		{"transport no such host", errors.New("dial tcp: lookup api.x: no such host"), true},
		{"transport i/o timeout", errors.New("net/http: TLS handshake timeout: i/o timeout"), true},
		{"transport connection reset", errors.New("read tcp: connection reset by peer"), true},
		{"context deadline exceeded", context.DeadlineExceeded, true},
		{"random 400 business error", &UpstreamError{StatusCode: 400, Message: "bad request"}, false},
		{"random plain error", errors.New("something weird happened"), false},
	}
	for _, c := range cases {
		if got := isModelBreakingError(c.err); got != c.want {
			t.Errorf("%s: isModelBreakingError = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestModelBreakerMarkBlockedReset(t *testing.T) {
	g := newModelBreaker(0) // 走默认 600s 冷却
	if g.blocked(14, "model-a") {
		t.Fatal("fresh target should not be blocked")
	}
	g.mark(14, "model-a", "test err")
	if !g.blocked(14, "model-a") {
		t.Fatal("marked target should be blocked")
	}
	// 不同渠道/模型不受影响
	if g.blocked(14, "model-b") {
		t.Fatal("sibling model should not be blocked")
	}
	if g.blocked(15, "model-a") {
		t.Fatal("sibling provider should not be blocked")
	}
	// 清该渠道全部模型
	g.reset(14, "")
	if g.blocked(14, "model-a") {
		t.Fatal("reset(provider, '') should clear all of that provider's models")
	}
	// 清全部
	g.mark(15, "model-x", "test err")
	g.reset(0, "")
	if g.blocked(15, "model-x") {
		t.Fatal("reset(0, '') should clear everything")
	}
}

func TestModelBreakerFilter(t *testing.T) {
	g := newModelBreaker(600)
	ts := []Target{mkTarget(14, "a"), mkTarget(14, "b"), mkTarget(15, "a")}
	g.mark(14, "b", "boom")
	out := g.filter(ts)
	if len(out) != 2 {
		t.Fatalf("filter should drop 1, got %d", len(out))
	}
	for _, t2 := range out {
		if t2.Provider.ID == 14 && t2.UpstreamName == "b" {
			t.Fatal("blocked target leaked through filter")
		}
	}
}

// 全部被屏蔽时原样返回，避免「全坏」死局。
func TestModelBreakerFilterFallback(t *testing.T) {
	g := newModelBreaker(600)
	ts := []Target{mkTarget(14, "a"), mkTarget(14, "b")}
	g.mark(14, "a", "boom")
	g.mark(14, "b", "boom")
	out := g.filter(ts)
	if len(out) != len(ts) {
		t.Fatalf("fallback should return all targets, got %d", len(out))
	}
}

// reportModelBreak 只对硬错误计数：一个 5xx 错误应真正标记熔断，
// 而一个 11140 账号受限错误不应被误判为「模型不可用」。
func TestReportModelBreakOnlyOnHardError(t *testing.T) {
	e := &Engine{modelBreaker: newModelBreaker(600)}
	p := store.Provider{ID: 26}

	e.reportModelBreak(p, "wb-c0be0a67", &UpstreamError{StatusCode: 500, Message: "system exception"})
	if !e.modelBreaker.blocked(26, "wb-c0be0a67") {
		t.Fatal("5xx should trip model breaker")
	}

	e.modelBreaker.reset(26, "")
	e.reportModelBreak(p, "wb-c0be0a67", &UpstreamError{StatusCode: 403, Body: `{"code":11140,"msg":"account restricted"}`})
	if e.modelBreaker.blocked(26, "wb-c0be0a67") {
		t.Fatal("11140 (account restricted) must NOT trip model breaker")
	}
}
