package api

import (
	"math"
	"testing"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// TestComputeCostNoCachePrice 没配缓存单价时，成本与旧算法完全一致
// （缓存字段只影响展示，不能偷偷改变历史成本口径）。
func TestComputeCostNoCachePrice(t *testing.T) {
	m := store.Model{Config: store.ModelConfig{PriceIn: 1, PriceOut: 2}}
	u := relay.Usage{
		PromptTokens:     1000,
		CompletionTokens: 500,
		CacheReadTokens:  800, // OpenAI 口径：已含在 prompt 里
		CacheInPrompt:    true,
	}
	got := computeCost(m, u, 0)
	want := 1.0 + 1.0 // 1000/1000*1 + 500/1000*2
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("未配缓存单价时应保持旧口径：got %v want %v", got, want)
	}
}

// TestComputeCostCacheReadOpenAI OpenAI 的 prompt_tokens 含缓存命中：
// 先减出来，再按缓存单价计，不能重复计价。
func TestComputeCostCacheReadOpenAI(t *testing.T) {
	m := store.Model{Config: store.ModelConfig{PriceIn: 4, PriceCacheRead: 0.4}}
	u := relay.Usage{
		PromptTokens:    1000, // 含 800 缓存命中
		CacheReadTokens: 800,
		CacheInPrompt:   true,
	}
	got := computeCost(m, u, 0)
	want := 200.0/1000*4 + 800.0/1000*0.4 // 200 全价 + 800 缓存价
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("got %v want %v", got, want)
	}
}

// TestComputeCostCacheAnthropic Anthropic 的 input_tokens 不含缓存读：
// 不能从 prompt 里再减一次（否则会少算钱）。
func TestComputeCostCacheAnthropic(t *testing.T) {
	m := store.Model{Config: store.ModelConfig{PriceIn: 4, PriceCacheRead: 0.4, PriceCacheWrite: 5}}
	u := relay.Usage{
		PromptTokens:        200, // 仅未缓存部分
		CacheReadTokens:     800,
		CacheCreationTokens: 100,
		CacheInPrompt:       false,
	}
	got := computeCost(m, u, 0)
	want := 200.0/1000*4 + 800.0/1000*0.4 + 100.0/1000*5
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("got %v want %v", got, want)
	}
}

// TestComputeCostImage 图片按张计费不受缓存逻辑影响。
func TestComputeCostImage(t *testing.T) {
	m := store.Model{Config: store.ModelConfig{PriceImage: 0.5}}
	if got := computeCost(m, relay.Usage{}, 3); math.Abs(got-1.5) > 1e-9 {
		t.Errorf("got %v want 1.5", got)
	}
}
