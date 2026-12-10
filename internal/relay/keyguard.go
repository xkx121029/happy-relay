package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"
)

// ---------- 渠道内「密钥级」健康 ----------
//
// 一个渠道常挂多把密钥（同厂商的多个 key、多个账号换出来的 key）。
// 其中一把密钥失效（401/失效 key）或额度耗尽时，此前每次请求都会先撞它一次
// 才轮到下一把：既是固定的额外 RTT，也让上游多记一笔失败。
//
// 渠道级熔断解决不了这个问题——它会把整条渠道（含健康密钥）一起切断。
// 这里按 (渠道, 密钥指纹) 维护一把软冷却：命中的密钥在当前请求里排到末尾，
// 冷却期内后续请求直接跳到健康密钥；一旦它重新成功就立刻恢复。
//
// 密钥不落明文进内存索引：只存 sha256 前 8 字节，日志/快照都只展示指纹前缀。

const (
	// keyCoolAuthFail 是鉴权类失败（密钥无效/过期）的冷却时长。
	// 这类问题不会自己好，冷却长一点，等人工换钥或渠道自动禁用兜底。
	keyCoolAuthFail = 30 * time.Minute
	// keyCoolRateLimit 是限流类（429）的默认冷却时长；上游给了 Retry-After 就用它的。
	keyCoolRateLimit = 60 * time.Second
	// keyCoolQuota 是额度耗尽的冷却时长：充值前都不会恢复，给足时间。
	keyCoolQuota = 6 * time.Hour
)

type keyRef struct {
	providerID int64
	fp         string // 密钥指纹（sha256 前 8 字节的十六进制）
}

type keyState struct {
	fails    int
	coolTill time.Time
	lastErr  string
	kind     string // auth | quota | rate
}

// keyGuard 维护密钥级冷却表。
type keyGuard struct {
	mu    sync.Mutex
	items map[keyRef]*keyState
	// now 可在测试里替换，避免真的等冷却。
	now func() time.Time
}

func newKeyGuard() *keyGuard {
	return &keyGuard{items: map[keyRef]*keyState{}, now: time.Now}
}

// KeyFingerprint 返回密钥的短指纹，用于索引与展示，不泄露明文。
func KeyFingerprint(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:4])
}

// allow 判断该密钥当前是否可用；冷却到期的直接放行（惰性恢复）。
func (g *keyGuard) allow(providerID int64, key string) bool {
	if g == nil || key == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.items[keyRef{providerID, KeyFingerprint(key)}]
	if st == nil || st.coolTill.IsZero() {
		return true
	}
	if g.now().After(st.coolTill) {
		// 冷却到期：清掉记录，重新给一次机会（失败会再次进入冷却）。
		delete(g.items, keyRef{providerID, KeyFingerprint(key)})
		return true
	}
	return false
}

// report 记录一次密钥级的调用结果。成功即清除该密钥的失败画像。
//
// 只有「密钥相关」的错误进入冷却：鉴权失败、额度耗尽、限流（可按 Retry-After）。
// 5xx/传输层属于渠道或上游服务的问题，换密钥没用，交给渠道熔断处理。
func (g *keyGuard) report(providerID int64, key string, err error) {
	if g == nil || key == "" {
		return
	}
	ref := keyRef{providerID, KeyFingerprint(key)}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		delete(g.items, ref)
		return
	}
	var cool time.Duration
	var kind string
	switch {
	case IsQuotaExhausted(err):
		cool, kind = keyCoolQuota, "quota"
	case IsAuthFailure(err):
		cool, kind = keyCoolAuthFail, "auth"
	default:
		var ue *UpstreamError
		if errors.As(err, &ue) && ue.StatusCode == http.StatusTooManyRequests {
			cool, kind = keyCoolRateLimit, "rate"
			if ra := RetryAfterOf(err); ra > 0 {
				cool = ra
			}
		}
	}
	if cool <= 0 {
		return
	}
	st := g.items[ref]
	if st == nil {
		st = &keyState{}
		g.items[ref] = st
	}
	st.fails++
	st.kind = kind
	st.lastErr = err.Error()
	// 冷却时长随连续失败次数轻微放大（最多 4 倍），避免反复撞同一把死钥。
	st.coolTill = g.now().Add(cool * time.Duration(min(st.fails, 4)))
	log.Printf("[relay] 渠道 #%d 的密钥 %s…（%s）进入冷却：%v（第 %d 次）",
		providerID, ref.fp, kind, cool, st.fails)
}

// KeyBlockView 是密钥级冷却的可视化快照。
type KeyBlockView struct {
	ProviderID  int64  `json:"provider_id"`
	Fingerprint string `json:"fingerprint"`
	Fails       int    `json:"fails"`
	Kind        string `json:"kind"`
	RemainSec   int    `json:"remain_sec"`
	LastError   string `json:"last_error,omitempty"`
}

// snapshot 汇总当前仍处于冷却期的密钥。
func (g *keyGuard) snapshot() []KeyBlockView {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	out := make([]KeyBlockView, 0, len(g.items))
	for ref, st := range g.items {
		if st.coolTill.IsZero() || !now.Before(st.coolTill) {
			continue
		}
		out = append(out, KeyBlockView{
			ProviderID:  ref.providerID,
			Fingerprint: ref.fp,
			Fails:       st.fails,
			Kind:        st.kind,
			RemainSec:   int(time.Until(st.coolTill).Seconds()) + 1,
			LastError:   st.lastErr,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RemainSec < out[j].RemainSec })
	return out
}

// reset 清除密钥级冷却：id <= 0 时清全部（对应面板「恢复渠道」）。
func (g *keyGuard) reset(providerID int64) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if providerID <= 0 {
		g.items = map[keyRef]*keyState{}
		return
	}
	for ref := range g.items {
		if ref.providerID == providerID {
			delete(g.items, ref)
		}
	}
}

// splitByKeyHealth 把候选按「密钥是否冷却中」稳定分区：
// 健康密钥保持原有顺序（策略轮转/故障转移语义不变），冷却中的沉到末尾。
// 不直接剔除——所有密钥都冷却时仍要有最后一个能试，故障转移不能空转。
func splitByKeyHealth(g *keyGuard, providerID int64, ups []Upstream) []Upstream {
	if g == nil || len(ups) < 2 {
		return ups
	}
	healthy := make([]Upstream, 0, len(ups))
	cooled := make([]Upstream, 0, len(ups))
	for _, up := range ups {
		if g.allow(providerID, up.APIKey) {
			healthy = append(healthy, up)
		} else {
			cooled = append(cooled, up)
		}
	}
	if len(cooled) == 0 {
		return ups
	}
	return append(healthy, cooled...)
}
