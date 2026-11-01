package relay

import (
	"log"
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

var (
	wbRestrictMu sync.Mutex
	wbRestrictAt = map[int64]time.Time{}
)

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
