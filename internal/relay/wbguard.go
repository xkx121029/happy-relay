package relay

import (
	"log"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// wbguard.go — 运行中的账号被封（403 code=11140）时自动摘出路由。
//
// 之前只在「观察期满探测」时判断账号是否被封，那意味着一个跑到一半被封的号
// 会继续留在路由里，每轮调用都先撞一次 403 再 failover，既拖延迟又污染画像。
// 这里在失败路径上补一道即时判定：一旦上游说「账号存在异常行为」，
// 立刻把该渠道标记受限并落库，后续请求由 providersFor 直接跳过。
//
// 写库是有代价的，所以按渠道做 10 分钟节流；而且只在真的判定为账号受限时才写，
// 正常情况下这条路径永远不会触发。

const wbRestrictThrottle = 10 * time.Minute

// 4028 渠道风控的自动锁定：Meta 标记 + 惰性到期恢复。
//
// 为什么不动 Enabled：渠道保持启用，wbtokenrenew 才会继续 12 小时换发令牌——
// 停用渠道会被续期跳过，锁 3 天下来 refresh token 可能被官方轮换回收，得不偿失。
// 锁定只是让 providersFor 跳过它，到期读 Meta 时自然放行，无需后台任务解锁。
const (
	MetaAutoLockUntil  = "wb_auto_lock_until"  // RFC3339，锁定到期时间
	MetaAutoLockReason = "wb_auto_lock_reason" // 上游给的可读原因

	WBAutoLockDuration = 3 * 24 * time.Hour
)

var (
	wbRestrictMu sync.Mutex
	wbRestrictAt = map[int64]time.Time{}
)

// WBAutoLocked 判断渠道是否处于 4028 自动锁定期内（到期惰性恢复）。
func WBAutoLocked(p store.Provider) bool {
	if p.Meta == nil {
		return false
	}
	raw := strings.TrimSpace(p.Meta[MetaAutoLockUntil])
	if raw == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false // 排期写坏了不拦流量，宁可放行也别把渠道冤枉死
	}
	return time.Now().Before(t)
}

// markRestrictedIfNeeded 检查这次失败是否「账号被上游限制」，是则写库标记。
// 只对 workbuddy 渠道生效——别家的 403 语义不同，不能套用。
func (e *Engine) markRestrictedIfNeeded(p store.Provider, err error) {
	if err == nil || p.ID == 0 {
		return
	}
	if p.Kind != store.KindWorkBuddy {
		return
	}
	// 非配置类失败（不含 11128/11101，那类改代码能修、不该惩罚账号）计入账号的
	// 「软失败」，触发自适应降速——在真被封（11140）之前就提前收敛流量。
	if err != nil && !WBChannelConfigError(err) {
		e.guardNoteOutcome(p, false)
	}
	// 4028 渠道风控：间歇性窗口拒绝（实测停手后自动解除），锁 3 天让窗口过去。
	// 与 11140 互斥处理：4028 锁定到期自动恢复，11140 永久标记等人工换号。
	if WBChannelUnapproved(err) {
		e.markProviderAutoLock(p, err)
		return
	}
	if !WBAccountRestricted(err) {
		return
	}

	wbRestrictMu.Lock()
	if t, ok := wbRestrictAt[p.ID]; ok && time.Since(t) < wbRestrictThrottle {
		wbRestrictMu.Unlock()
		return
	}
	wbRestrictAt[p.ID] = time.Now()
	wbRestrictMu.Unlock()

	fresh, gerr := e.st.GetProvider(p.ID)
	if gerr != nil {
		return
	}
	if fresh.Meta == nil {
		fresh.Meta = map[string]string{}
	}
	if fresh.Meta[MetaRestrictedAt] != "" {
		return // 已经标记过，不重复写
	}
	readable := WBErrReadable(err)
	if readable == "" {
		readable = err.Error()
	}
	fresh.Meta[MetaRestrictedAt] = time.Now().Format(time.RFC3339)
	fresh.Meta[MetaRestrictedReason] = readable
	// 已被封就不必再等观察期了。
	delete(fresh.Meta, MetaTrialUntil)
	if _, serr := e.st.SaveProvider(fresh); serr != nil {
		log.Printf("WARN: [workbuddy] 渠道「%s」受限状态落库失败：%v", fresh.Name, serr)
		return
	}
	log.Printf("[workbuddy] 渠道「%s」返回账号受限（11140），已自动摘出路由：%s", fresh.Name, readable)
	// 同源连坐隔离：这个号被封，同出口的兄弟号很可能也被上游盯上，
	// 立刻把整组临时隔离，阻断「一个一个被封」的扩散。
	e.quarantineSiblings(fresh)
}

// markProviderAutoLock 把渠道锁进 4028 自动锁定（幂等：已有未过期锁不重复写）。
// 重读最新渠道再改 Meta，避免覆盖期间其它任务写回的令牌/配置。
func (e *Engine) markProviderAutoLock(p store.Provider, err error) {
	fresh, gerr := e.st.GetProvider(p.ID)
	if gerr != nil {
		return
	}
	if WBAutoLocked(fresh) {
		return // 已在锁定期内，不重复写
	}
	if fresh.Meta == nil {
		fresh.Meta = map[string]string{}
	}
	readable := WBErrReadable(err)
	if readable == "" {
		readable = err.Error()
	}
	until := time.Now().Add(WBAutoLockDuration)
	fresh.Meta[MetaAutoLockUntil] = until.Format(time.RFC3339)
	fresh.Meta[MetaAutoLockReason] = readable
	if _, serr := e.st.SaveProvider(fresh); serr != nil {
		log.Printf("WARN: [workbuddy] 渠道「%s」4028 自动锁定落库失败：%v", fresh.Name, serr)
		return
	}
	log.Printf("[workbuddy] 渠道「%s」命中渠道风控（4028），自动锁定 3 天至 %s（到期自动恢复，令牌照常续期）：%s",
		fresh.Name, until.Format("2006-01-02 15:04"), readable)
}
