package relay

import (
	"context"
	"io"
	"strings"
	"testing"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/store"
)

// fakeStreamChannel 是只回一段固定 SSE 的假账号渠道，用于回归测试。
type fakeStreamChannel struct{}

func (fakeStreamChannel) ID() string           { return "fakestream" }
func (fakeStreamChannel) DefaultModel() string { return "fake-model" }

func (fakeStreamChannel) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	return nil, nil
}

func (fakeStreamChannel) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	sse := "data: " + `{"choices":[{"delta":{"role":"assistant","content":"hello"}}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	return &channel.Stream{ContentType: "text/event-stream", Body: io.NopCloser(strings.NewReader(sse))}, nil
}

func newFakeAccountAdapter() *AccountAdapter {
	r := channel.NewRegistry()
	r.Register(fakeStreamChannel{})
	return &AccountAdapter{st: nil, reg: r}
}

func accountChatInput() (Upstream, store.Model, *ChatInput) {
	up := Upstream{Provider: store.Provider{
		ID:   1,
		Meta: map[string]string{AccountMetaChannel: "fakestream"},
	}}
	m := store.Model{Name: "fake", UpstreamName: "fake-model"}
	in := &ChatInput{Model: "fake", Stream: false, Raw: map[string]any{"messages": []any{}}}
	return up, m, in
}

// 回归：客户端非流式请求（emit == nil）时不得 panic（2026-12-05 线上事故），
// 聚合逻辑应返回完整响应。
func TestAccountChatNilEmitNoPanic(t *testing.T) {
	ad := newFakeAccountAdapter()
	up, m, in := accountChatInput()
	out, err := ad.Chat(context.Background(), up, m, in, nil)
	if err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}
	if out == nil {
		t.Fatal("输出为空")
	}
	if out.Content != "hello" {
		t.Fatalf("聚合内容 = %q, 期望 %q", out.Content, "hello")
	}
	if out.FinishReason != "stop" {
		t.Fatalf("FinishReason = %q, 期望 stop", out.FinishReason)
	}
}

// 流式路径（emit != nil）照常逐段下发。
func TestAccountChatStreamEmit(t *testing.T) {
	ad := newFakeAccountAdapter()
	up, m, in := accountChatInput()
	var got []string
	out, err := ad.Chat(context.Background(), up, m, in, func(d StreamDelta) error {
		if d.Content != "" {
			got = append(got, d.Content)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}
	if out == nil || out.Content != "hello" {
		t.Fatalf("聚合内容 = %+v, 期望 hello", out)
	}
	if len(got) != 1 || got[0] != "hello" {
		t.Fatalf("emit 收到 %v, 期望 [hello]", got)
	}
}
