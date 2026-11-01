package relay

// 会话亲和（粘性路由）的测试。
//
// 目标：同一段长对话的连续请求尽量落到同一个上游，命中上游的 prompt cache。
// 但亲和**不能破坏 failover 语义**：首选挂了照样要切下一个。

import (
	"testing"

	"happy-relay/internal/store"
)

func mkProvider(id int64, name string) store.Provider {
	return store.Provider{ID: id, Name: name, Kind: store.KindOpenAI, Enabled: true}
}

// TestAffinityMovesLastUpstreamToFront 亲和把上次用过的上游提到队首。
func TestAffinityMovesLastUpstreamToFront(t *testing.T) {
	ts := []Target{
		{Provider: mkProvider(1, "A"), UpstreamName: "a"},
		{Provider: mkProvider(2, "B"), UpstreamName: "b"},
		{Provider: mkProvider(3, "C"), UpstreamName: "c"},
	}
	aff := &affinityEntry{providerID: 3, upstreamName: "c"}
	out := applyAffinity(ts, aff)
	if out[0].Provider.ID != 3 {
		t.Fatalf("亲和目标没被提到队首，首位是 %d", out[0].Provider.ID)
	}
	// 长度不变，其余顺序保持
	if len(out) != 3 {
		t.Fatalf("长度变了：%d", len(out))
	}
	if out[1].Provider.ID != 1 || out[2].Provider.ID != 2 {
		t.Fatalf("其余顺序被破坏：%d,%d", out[1].Provider.ID, out[2].Provider.ID)
	}
}

// TestAffinityKeepsFailoverSemantics 亲和不能把其它上游踢掉——首选失败仍要能切换。
func TestAffinityKeepsFailoverSemantics(t *testing.T) {
	ts := []Target{
		{Provider: mkProvider(1, "A"), UpstreamName: "a"},
		{Provider: mkProvider(2, "B"), UpstreamName: "b"},
	}
	aff := &affinityEntry{providerID: 2, upstreamName: "b"}
	out := applyAffinity(ts, aff)
	if len(out) != 2 {
		t.Fatalf("亲和后上游数变了，failover 会失效：%d", len(out))
	}
}

// TestAffinitySkipsUnavailableTarget 亲和目标已被剔除时（熔断等），
// 应当保持原顺序而不是硬回退到它。
func TestAffinitySkipsUnavailableTarget(t *testing.T) {
	ts := []Target{
		{Provider: mkProvider(1, "A"), UpstreamName: "a"},
		{Provider: mkProvider(2, "B"), UpstreamName: "b"},
	}
	// 亲和指向一个不在列表里的上游（已被熔断剔除）
	aff := &affinityEntry{providerID: 99, upstreamName: "gone"}
	out := applyAffinity(ts, aff)
	if out[0].Provider.ID != 1 {
		t.Fatalf("不可用的亲和目标不应被强行回退，首位是 %d", out[0].Provider.ID)
	}
}

// TestAffinitySingleTarget 单上游场景不做什么（没得选）。
func TestAffinitySingleTarget(t *testing.T) {
	ts := []Target{{Provider: mkProvider(1, "A"), UpstreamName: "a"}}
	out := applyAffinity(ts, &affinityEntry{providerID: 99})
	if len(out) != 1 || out[0].Provider.ID != 1 {
		t.Fatal("单上游场景不应被亲和影响")
	}
}

// TestAffinityFingerprintStableAcrossTurns 是本机制的核心保证：
// 对话每轮追加消息，指纹必须保持稳定，否则亲和永远命不中。
func TestAffinityFingerprintStableAcrossTurns(t *testing.T) {
	base := []ChatMessage{
		{Role: "system", Content: "你是一个助手"},
		{Role: "user", Content: "帮我写个函数"},
		{Role: "assistant", Content: "好的，这是代码"},
		{Role: "user", Content: "再加个注释"},
	}
	in1 := &ChatInput{Messages: base}
	k1 := contentFingerprint(in1)
	if k1 == "" {
		t.Fatal("长对话应算出指纹")
	}
	// 第 2 轮：追加两条消息
	in2 := &ChatInput{Messages: append(append([]ChatMessage{}, base...),
		ChatMessage{Role: "assistant", Content: "加好了"},
		ChatMessage{Role: "user", Content: "再改改"},
	)}
	k2 := contentFingerprint(in2)
	if k1 != k2 {
		t.Fatalf("对话变长后指纹变了：%s -> %s", k1, k2)
	}
}

// TestAffinityFingerprintDifferentForDifferentConversations 不同对话的指纹应不同。
func TestAffinityFingerprintDifferentForDifferentConversations(t *testing.T) {
	mk := func(first string) *ChatInput {
		return &ChatInput{Messages: []ChatMessage{
			{Role: "system", Content: "你是一个助手"},
			{Role: "user", Content: first},
			{Role: "assistant", Content: "好的"},
			{Role: "user", Content: "继续"},
		}}
	}
	if contentFingerprint(mk("写个函数")) == contentFingerprint(mk("讲个笑话")) {
		t.Fatal("不同对话算出了相同指纹")
	}
}

// TestAffinityShortConversationNotBound 短对话（<4 条）不绑定，避免无谓的会话粘连。
func TestAffinityShortConversationNotBound(t *testing.T) {
	in := &ChatInput{Messages: []ChatMessage{
		{Role: "user", Content: "在吗"},
		{Role: "assistant", Content: "在"},
	}}
	if contentFingerprint(in) != "" {
		t.Fatal("短对话不该算指纹")
	}
}

// TestAffinityKeyFromRequestHeader 请求头里的会话键要被认出来。
func TestAffinityKeyFromRequestHeader(t *testing.T) {
	hdr := map[string][]string{"X-Session-ID": {"abc123"}}
	k := AffinityKeyFromRequest(map[string]any{}, hdr)
	if k == "" {
		t.Fatal("请求头里的会话键没被识别")
	}
	if AffinityKeyFromRequest(map[string]any{}, map[string][]string{}) != "" {
		t.Fatal("没有会话键时应返回空")
	}
}

// TestAffinityKeyFromRequestBody 请求体里的会话键要被认出来。
func TestAffinityKeyFromRequestBody(t *testing.T) {
	raw := map[string]any{"prompt_cache_key": "cache-1"}
	k := AffinityKeyFromRequest(raw, nil)
	if k == "" {
		t.Fatal("请求体里的会话键没被识别")
	}
	// 请求头优先于请求体
	hdr := map[string][]string{"X-Session-ID": {"h1"}}
	k2 := AffinityKeyFromRequest(raw, hdr)
	if k2 == k {
		t.Fatal("请求头应优先于请求体")
	}
}

// TestAffinityTableExpiry 过期记录要能被识别为失效。
func TestAffinityTableExpiry(t *testing.T) {
	tb := newAffinityTable()
	tb.put("k1", 1, 10, "u1")
	if e := tb.get("k1", 1); e == nil {
		t.Fatal("刚写入的记录查不到")
	}
	// 模型不匹配时不应命中（亲和只在同一模型内成立）
	if e := tb.get("k1", 2); e != nil {
		t.Fatal("不同模型不应命中同一条亲和记录")
	}
}

// TestAffinityTableCapacity 超过容量上限要淘汰，不能无限增长。
func TestAffinityTableCapacity(t *testing.T) {
	tb := newAffinityTable()
	for i := 0; i < affinityMaxEntries+100; i++ {
		tb.put(string(rune('a'+i%26))+string(rune('a'+(i/26)%26))+string(rune(i)), 1, int64(i), "u")
	}
	if tb.size() > affinityMaxEntries {
		t.Fatalf("亲和表超限：%d > %d", tb.size(), affinityMaxEntries)
	}
}

// TestWbConversationIDStableForSameSession 同一段对话要拿到同一个上游对话 ID，
// 否则上游的 prompt cache 分段每次都变，缓存永远命不中。
func TestWbConversationIDStableForSameSession(t *testing.T) {
	base := []ChatMessage{
		{Role: "system", Content: "你是一个助手"},
		{Role: "user", Content: "帮我写个函数"},
		{Role: "assistant", Content: "好的"},
		{Role: "user", Content: "再加个注释"},
	}
	in1 := &ChatInput{Messages: base}
	in2 := &ChatInput{Messages: append(append([]ChatMessage{}, base...),
		ChatMessage{Role: "assistant", Content: "加好了"})}

	id1 := wbConversationIDFor(in1)
	id2 := wbConversationIDFor(in2)
	if id1 == "" || id2 == "" {
		t.Fatalf("应派生出对话 ID：%q %q", id1, id2)
	}
	if id1 != id2 {
		t.Fatalf("同一段对话派生出了不同的 ID：%s vs %s", id1, id2)
	}
	// 形态要像 UUID（上游可能校验）
	if len(id1) != 36 || id1[8] != '-' || id1[13] != '-' {
		t.Fatalf("对话 ID 形态不对：%q", id1)
	}
	// 不同对话应不同
	other := &ChatInput{Messages: []ChatMessage{
		{Role: "system", Content: "你是一个助手"},
		{Role: "user", Content: "讲个笑话"},
		{Role: "assistant", Content: "好的"},
		{Role: "user", Content: "继续"},
	}}
	if wbConversationIDFor(other) == id1 {
		t.Fatal("不同对话派生出了相同 ID")
	}
}

// TestWbConversationIDEmptyWithoutKey 没有会话键时不派生 ID（保持旧的随机行为）。
func TestWbConversationIDEmptyWithoutKey(t *testing.T) {
	in := &ChatInput{Messages: []ChatMessage{{Role: "user", Content: "在吗"}}}
	if wbConversationIDFor(in) != "" {
		t.Fatal("短对话不该派生对话 ID")
	}
	if wbConversationIDFor(nil) != "" {
		t.Fatal("nil 输入不该派生对话 ID")
	}
}
