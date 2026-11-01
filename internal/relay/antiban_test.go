package relay

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"happy-relay/internal/store"
)

func TestRateGuardBurst(t *testing.T) {
	g := newRateGuard(antiBanConfig{
		Enabled:        true,
		MaxConcurrency: 100, // 让并发不成为瓶颈，只测速率桶
		RatePerMin:     3,
		Burst:          2,
	})
	id := int64(42)
	if !g.tryAcquire(id) || !g.tryAcquire(id) {
		t.Fatal("前两个请求应成功（在突发容量内）")
	}
	if g.tryAcquire(id) {
		t.Fatal("突发容量(2)用尽后应立即拒绝，而不是放行")
	}
}

func TestRateGuardConcurrencyCap(t *testing.T) {
	g := newRateGuard(antiBanConfig{
		Enabled:        true,
		MaxConcurrency: 2,
		RatePerMin:     1_000_000, // 速率不限制，只测并发
		Burst:          1_000_000,
	})
	id := int64(7)
	var maxInFlight int64
	var cur int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !g.tryAcquire(id) {
				return
			}
			now := atomic.AddInt64(&cur, 1)
			for {
				m := atomic.LoadInt64(&maxInFlight)
				if now <= m || atomic.CompareAndSwapInt64(&maxInFlight, m, now) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt64(&cur, -1)
			g.release(id)
		}()
	}
	wg.Wait()
	if atomic.LoadInt64(&maxInFlight) > 2 {
		t.Fatalf("在途并发超过上限：max=%d，期望 <=2", maxInFlight)
	}
}

func TestRateGuardDisabled(t *testing.T) {
	g := newRateGuard(antiBanConfig{Enabled: false})
	if !g.tryAcquire(1) {
		t.Fatal("禁用时 tryAcquire 应永远放行")
	}
}

func TestCohortKey(t *testing.T) {
	withProxy := store.Provider{
		Kind: store.KindWorkBuddy,
		Meta: map[string]string{"proxy": "socks5://1.2.3.4:1080"},
	}
	if got := cohortKey(withProxy); got != "proxy:socks5://1.2.3.4:1080" {
		t.Fatalf("代理同源键错误：%q", got)
	}
	withFP := store.Provider{Kind: store.KindWorkBuddy, ForwardProxyID: 9}
	if got := cohortKey(withFP); got != "fp:9" {
		t.Fatalf("前向代理同源键错误：%q", got)
	}
	direct := store.Provider{Kind: store.KindWorkBuddy}
	if got := cohortKey(direct); got != "" {
		t.Fatalf("直连账号不应有同源键（否则会误隔离整池）：%q", got)
	}
}

func TestWbCohortQuarantined(t *testing.T) {
	e := &Engine{antiBan: newRateGuard(antiBanConfig{CohortTTLMin: 360})}
	now := time.Now().Format(time.RFC3339)
	recent := store.Provider{Meta: map[string]string{MetaCohortQuarantinedAt: now}}
	if !e.wbCohortQuarantined(recent) {
		t.Fatal("刚被隔离的渠道应判定为隔离中")
	}
	expired := store.Provider{Meta: map[string]string{
		MetaCohortQuarantinedAt: time.Now().Add(-400 * time.Minute).Format(time.RFC3339),
	}}
	if e.wbCohortQuarantined(expired) {
		t.Fatal("超过隔离时长的渠道应自动恢复")
	}
	clean := store.Provider{Meta: map[string]string{}}
	if e.wbCohortQuarantined(clean) {
		t.Fatal("无隔离标记的渠道不应被判隔离")
	}
}

func TestEffectiveRateDefault(t *testing.T) {
	g := newRateGuard(antiBanConfig{Enabled: true, RatePerMin: 20})
	if got := g.effectiveRate(1); got != 20 {
		t.Fatalf("无自适应覆盖时应回退到配置速率：got %d", got)
	}
}

func TestRateGuardAdaptiveBackoff(t *testing.T) {
	g := newRateGuard(antiBanConfig{
		Enabled: true, AdaptiveBackoff: true, RatePerMin: 20,
		SoftFailThreshold: 1, MinRatePerMin: 2,
	})
	id := int64(99)
	if g.effectiveRate(id) != 20 {
		t.Fatal("初始有效速率应等于配置速率")
	}
	// 一次软失败即触发降速（阈值=1），20→10。
	g.noteOutcome(id, false)
	if g.effectiveRate(id) != 10 {
		t.Fatalf("软失败后应降速到 10，实际 %d", g.effectiveRate(id))
	}
	// 连续 10 次成功应缓慢恢复一步：10 + (20-10)/2 + 1 = 16。
	for i := 0; i < 10; i++ {
		g.noteOutcome(id, true)
	}
	if g.effectiveRate(id) != 16 {
		t.Fatalf("连续成功后应恢复到 16，实际 %d", g.effectiveRate(id))
	}
}

func TestPaceEnforcesSpacing(t *testing.T) {
	g := newRateGuard(antiBanConfig{Enabled: true, MinSpacingMs: 100})
	id := int64(3)
	g.pace(id) // 首次调用设定基准时间
	start := time.Now()
	g.pace(id) // 紧接其后的第二次应被强制间隔至少 ~100ms
	elapsed := time.Since(start)
	if elapsed < 80*time.Millisecond {
		t.Fatalf("pace 未强制最小间隔：仅 %v", elapsed)
	}
}

func TestRiskCooldownPullsAccount(t *testing.T) {
	g := newRateGuard(antiBanConfig{
		Enabled: true, AdaptiveBackoff: true, RatePerMin: 20,
		SoftFailThreshold: 3, MinRatePerMin: 2,
		CooldownOnRisk: true, RiskSoftFails: 5, CooldownMin: 30,
	})
	id := int64(7)
	for i := 0; i < 5; i++ {
		g.noteOutcome(id, false)
	}
	if !g.inCooldown(id) {
		t.Fatal("连续 5 次软失败应触发风控预警冷却并被临时摘出")
	}
	// 冷却期内视为不可用；过期（这里用 31 分钟后的视角不可直接测，改测阈值以下不触发）
	g2 := newRateGuard(antiBanConfig{
		Enabled: true, AdaptiveBackoff: true, RatePerMin: 20,
		SoftFailThreshold: 3, CooldownOnRisk: true, RiskSoftFails: 5, CooldownMin: 30,
	})
	for i := 0; i < 4; i++ {
		g2.noteOutcome(id, false)
	}
	if g2.inCooldown(id) {
		t.Fatal("未达 RiskSoftFails 阈值不应触发冷却")
	}
}
