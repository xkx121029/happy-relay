package relay

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// modelBreaker 在「渠道 + 上游模型」粒度上做熔断：某个 (provider, upstreamModel)
// 一旦被判定不可用，就在冷却期内跳过该目标，让故障转移去打其他上游，
// 避免反复打挂的坏模型拖累整体（典型如 WorkBuddy 后端偶发 -101 系统异常）。
//
// 与渠道级 breaker 的区别：
//   - 粒度到模型：绑了 5 个上游的模型，坏掉 1 个只屏蔽那 1 个，其余照常服务；
//   - 只认「后端/网络」类硬错误（见 isModelBreakingError），不计限流(429)与
//     鉴权(401/403)，也不计账号受限(11140，那是账号级、由渠道熔断处理)——
//     否则会把瞬时抖动或配置问题误判成模型不可用，反而把健康模型也屏蔽了。
type modelBreaker struct {
	mu       sync.Mutex
	items    map[string]*breaker
	cooldown time.Duration
}

func newModelBreaker(cooldownSec int) *modelBreaker {
	if cooldownSec <= 0 {
		cooldownSec = 600 // 默认 10 分钟冷却
	}
	return &modelBreaker{
		items:    map[string]*breaker{},
		cooldown: time.Duration(cooldownSec) * time.Second,
	}
}

func modelBreakerKey(providerID int64, upstream string) string {
	return strconv.FormatInt(providerID, 10) + "\x00" + upstream
}

// blocked 判断该 (渠道, 上游) 当前是否处于冷却中。
func (g *modelBreaker) blocked(providerID int64, upstream string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.items[modelBreakerKey(providerID, upstream)]
	if b == nil || b.openTill.IsZero() {
		return false
	}
	return time.Now().Before(b.openTill)
}

// mark 记一次硬失败并立即进入冷却（阈值即 1：第一次确认坏就屏蔽，靠冷却自动恢复）。
// lastErr 记录触发熔断的错误摘要，供面板/接口展示排查。
func (g *modelBreaker) mark(providerID int64, upstream, lastErr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := modelBreakerKey(providerID, upstream)
	b := g.items[k]
	if b == nil {
		b = &breaker{}
		g.items[k] = b
	}
	b.fails++
	b.openTill = time.Now().Add(g.cooldown)
	if lastErr != "" {
		b.lastErr = lastErr
	}
}

// reset 清除熔断状态：upstream 为空时清该渠道的全部模型，providerID<=0 时清全部。
func (g *modelBreaker) reset(providerID int64, upstream string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if providerID <= 0 {
		g.items = map[string]*breaker{}
		return
	}
	if upstream == "" {
		prefix := strconv.FormatInt(providerID, 10) + "\x00"
		for k := range g.items {
			if strings.HasPrefix(k, prefix) {
				delete(g.items, k)
			}
		}
		return
	}
	delete(g.items, modelBreakerKey(providerID, upstream))
}

// filter 过滤掉处于冷却中的目标；若全部被过滤则原样返回，避免「全坏」死局。
func (g *modelBreaker) filter(ts []Target) []Target {
	out := make([]Target, 0, len(ts))
	for _, t := range ts {
		if !g.blocked(t.Provider.ID, t.UpstreamName) {
			out = append(out, t)
		}
	}
	// 全部被屏蔽时原样返回：否则路由会因没有可选目标而直接失败，
	// 而此时熔断只是「先避一避」，不该造成整体不可用。
	if len(out) == 0 && len(ts) > 0 {
		return ts
	}
	return out
}

// reportModelBreak 在 (渠道, 上游) 上记一次失败：仅当错误属于「模型不可用」硬错误时
// 才触发模型级熔断，避免限流/鉴权/账号受限这类非模型问题误伤。
func (e *Engine) reportModelBreak(p store.Provider, upstream string, err error) {
	if isModelBreakingError(err) {
		e.modelBreaker.mark(p.ID, upstream, errText(err))
	}
}

// ModelBlockView 是某个 (渠道, 上游模型) 当前被模型级熔断屏蔽的视图，供面板/接口展示。
type ModelBlockView struct {
	ProviderID int64  `json:"provider_id"`
	Upstream   string `json:"upstream"`
	RemainSec  int    `json:"remain_sec"`
	LastError  string `json:"last_error,omitempty"`
}

// ModelHealth 返回当前所有处于冷却中的 (渠道, 上游模型)，按剩余冷却秒数升序。
func (e *Engine) ModelHealth() []ModelBlockView {
	return e.modelBreaker.snapshot()
}

// snapshot 汇总当前所有仍处于冷却期的目标。
func (g *modelBreaker) snapshot() []ModelBlockView {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]ModelBlockView, 0, len(g.items))
	now := time.Now()
	for k, b := range g.items {
		if b == nil || b.openTill.IsZero() || !now.Before(b.openTill) {
			continue
		}
		idx := strings.IndexByte(k, 0)
		if idx < 0 {
			continue
		}
		pid, err := strconv.ParseInt(k[:idx], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, ModelBlockView{
			ProviderID: pid,
			Upstream:   k[idx+1:],
			RemainSec:  int(time.Until(b.openTill).Seconds()) + 1,
			LastError:  b.lastErr,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RemainSec < out[j].RemainSec })
	return out
}

// isModelBreakingError 判断错误是否意味着「这个 (渠道, 上游模型) 当前不可用」，
// 应当触发模型级熔断：
//   - 上游 5xx（后端系统异常，如 WB -101 的 HTTP 500）
//   - WB 业务码 11102（模型被封/不可用）
//   - 网络/传输层错误（连不上、超时、DNS 失败）——中继根本打不到上游
//
// 明确不计：401/403 鉴权、429 限流、4xx 参数错误、11140 账号受限（账号级由渠道熔断处理）、
// 11101/11128 请求构造错误（属可修的渠道问题，不应惩罚单个模型）。
func isModelBreakingError(err error) bool {
	if err == nil {
		return false
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		if ue.StatusCode >= 500 {
			return true
		}
		if WBUpstreamCode(ue) == 11102 {
			return true
		}
		return false
	}
	// 非 UpstreamError：多为传输层错误（连接被拒、超时、DNS、TLS）。
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{
		"connection refused", "no such host", "timeout", "i/o timeout",
		"connection reset", "eof", "tls", "dial tcp",
		"network is unreachable", "no route to host", "context deadline",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}
