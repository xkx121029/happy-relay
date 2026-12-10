package relay

import (
	"log"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// ---------- 渠道级「自动禁用」 ----------
//
// 参考 New API 的 DisableChannel / ShouldDisableChannel：某些失败不是「抖一下」，
// 而是「这条渠道在修好之前都不会成功」——密钥失效、账号被停用、额度耗尽。
// 这类渠道留在路由里只会把每个请求都拖去撞一次墙：多一个上游往返、多一笔失败画像，
// 还把「最近失败率」拉得没法看。
//
// 熔断（breaker.go）解决的是「短时间内抖」：冷却几分钟再放行试探。
// 自动禁用解决的是「确定性坏掉」：一直摘出去，直到巡检探通或人工恢复。
//
// 与 WorkBuddy 的两套既有标记互不干扰：
//   - restricted_at  = 上游封号（11140），永久，等换号
//   - 4028 锁定      = 渠道风控窗口，定时自动解除
// 本机制只作用于「通用渠道」，WB 的错误在 markRestrictedIfNeeded 里已有更细的处理。

const (
	// MetaAutoDisabledAt 是自动禁用时间（RFC3339），空 = 未禁用。
	MetaAutoDisabledAt = "auto_disabled_at"
	// MetaAutoDisabledReason 是给面板看的人话原因。
	MetaAutoDisabledReason = "auto_disabled_reason"
	// MetaAutoDisabledKind 是原因分类：auth（凭据失效）| quota（额度耗尽）。
	MetaAutoDisabledKind = "auto_disabled_kind"
)

// autoDisableThrottle 限制同一渠道的自动禁用写库频率：
// 一个渠道可能同时有几十个在途请求都失败，没必要每个都去读改写一次 Meta。
const autoDisableThrottle = 2 * time.Minute

var (
	autoBanMu sync.Mutex
	autoBanAt = map[int64]time.Time{}
)

// AutoDisableReason 判断这次失败是否属于「确定性坏掉、应把渠道摘出路由」。
// 返回空 kind 表示不该禁用。
func AutoDisableReason(err error) (kind, reason string) {
	if err == nil {
		return "", ""
	}
	switch {
	case IsQuotaExhausted(err):
		return "quota", "额度/余额耗尽：" + clampReason(err.Error())
	case IsAuthFailure(err):
		return "auth", "凭据失效：" + clampReason(err.Error())
	}
	return "", ""
}

// AutoDisabled 判断渠道当前是否被自动禁用。
func AutoDisabled(p store.Provider) bool {
	if p.Meta == nil {
		return false
	}
	return strings.TrimSpace(p.Meta[MetaAutoDisabledAt]) != ""
}

// AutoDisabledSince 返回自动禁用时间与原因（未禁用时为空）。
func AutoDisabledSince(p store.Provider) (since, reason, kind string) {
	if !AutoDisabled(p) {
		return "", "", ""
	}
	return p.Meta[MetaAutoDisabledAt], p.Meta[MetaAutoDisabledReason], p.Meta[MetaAutoDisabledKind]
}

// clampReason 把原因压成一行短句，避免把整段上游 body 写进 Meta。
func clampReason(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	const limit = 160
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}

// SetAutoDisableEnabled 控制自动禁用是否生效（面板可关）。
func (e *Engine) SetAutoDisableEnabled(on bool) {
	e.autoDisable.Store(on)
}

// AutoDisableEnabled 返回当前开关状态。
func (e *Engine) AutoDisableEnabled() bool {
	return e.autoDisable.Load()
}

// SetAutoDisableHook 注入「渠道被自动禁用」的回调（api 层用它推送告警）。
func (e *Engine) SetAutoDisableHook(fn func(p store.Provider, kind, reason string)) {
	e.onAutoDisable = fn
}

// markAutoDisabledIfNeeded 在渠道最终失败后判断是否需要自动禁用。
// 只读改写一次 Meta：重读最新渠道再改，避免覆盖期间其它任务写回的令牌/配置。
func (e *Engine) markAutoDisabledIfNeeded(p store.Provider, err error) {
	if err == nil || p.ID == 0 || !e.AutoDisableEnabled() {
		return
	}
	// WorkBuddy 有自己的封号/风控锁机制，别用通用规则重复处理。
	if p.Kind == store.KindWorkBuddy {
		return
	}
	kind, reason := AutoDisableReason(err)
	if kind == "" {
		return
	}

	autoBanMu.Lock()
	if t, ok := autoBanAt[p.ID]; ok && time.Since(t) < autoDisableThrottle {
		autoBanMu.Unlock()
		return
	}
	autoBanAt[p.ID] = time.Now()
	autoBanMu.Unlock()

	fresh, gerr := e.st.GetProvider(p.ID)
	if gerr != nil {
		return
	}
	if AutoDisabled(fresh) {
		return // 已经禁用过，不重复写
	}
	if fresh.Meta == nil {
		fresh.Meta = map[string]string{}
	}
	fresh.Meta[MetaAutoDisabledAt] = time.Now().Format(time.RFC3339)
	fresh.Meta[MetaAutoDisabledReason] = reason
	fresh.Meta[MetaAutoDisabledKind] = kind
	if _, serr := e.st.SaveProvider(fresh); serr != nil {
		log.Printf("WARN: [relay] 渠道「%s」自动禁用落库失败：%v", fresh.Name, serr)
		return
	}
	log.Printf("[relay] 渠道「%s」已自动禁用（%s）：%s", fresh.Name, kind, reason)
	if e.onAutoDisable != nil {
		e.onAutoDisable(fresh, kind, reason)
	}
}

// ClearAutoDisabled 解除自动禁用标记（巡检探通 / 人工恢复 / 保存新凭据时调用）。
// 返回是否真的清掉了标记，方便调用方决定要不要打日志。
func (e *Engine) ClearAutoDisabled(providerID int64) (bool, error) {
	if providerID <= 0 {
		return false, nil
	}
	fresh, err := e.st.GetProvider(providerID)
	if err != nil {
		return false, err
	}
	if !AutoDisabled(fresh) {
		return false, nil
	}
	delete(fresh.Meta, MetaAutoDisabledAt)
	delete(fresh.Meta, MetaAutoDisabledReason)
	delete(fresh.Meta, MetaAutoDisabledKind)
	if _, err := e.st.SaveProvider(fresh); err != nil {
		return false, err
	}
	autoBanMu.Lock()
	delete(autoBanAt, providerID)
	autoBanMu.Unlock()
	log.Printf("[relay] 渠道「%s」自动禁用已解除，重新参与路由", fresh.Name)
	return true, nil
}

// AutoDisableView 是给面板的自动禁用摘要（不含任何密钥）。
type AutoDisableView struct {
	Since  string `json:"since"`
	Reason string `json:"reason"`
	Kind   string `json:"kind"`
}
