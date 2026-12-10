package relay

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// ---------- 路由预览（干跑选路管线，面板「模型状态」用） ----------
//
// 与真实请求走同一条选路管线，但不发起任何上游调用、不改任何状态：
//   1. providersFor 过滤（停用 / 观察期 / 受限 / 风控冷却 / 连坐隔离 / 无密钥）
//   2. expandTargets 展开（渠道 × 上游模型，按绑定序）
//   3. 策略排序 → WB 余额加权 → 再平衡 → 画像降权 → 渠道级熔断过滤 → 模型级熔断过滤
//
// 唯一的副作用是轮询游标 +1（round_robin / weighted / WB 加权轮转的起点），
// 影响仅是下一次真实请求的轮转起点后移一位，可忽略。
// 会话亲和依赖具体请求的会话键，预演没有输入，故不做（前端有说明）。

// RoutePreviewTarget 是优选排序结果里的一条目标。
type RoutePreviewTarget struct {
	ProviderID   int64  `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	ProviderKind string `json:"provider_kind"`
	UpstreamName string `json:"upstream_name"`
	// ConfigRank 是模型绑定列表里的顺序（1 起）；FinalRank 是管线算出的实际尝试顺序。
	ConfigRank int `json:"config_rank"`
	FinalRank  int `json:"final_rank"`
	// Tried 表示该目标当前会真正接流量（通过两级熔断过滤）。
	Tried bool `json:"tried"`
	// Blocked 是被屏蔽的原因（渠道熔断 / 模型级熔断），空串 = 未屏蔽。
	Blocked string `json:"blocked,omitempty"`
	// Demoted 表示画像降权（连续失败 ≥3 且近 10 分钟仍在失败）：排尾但不剔除。
	Demoted bool `json:"demoted,omitempty"`
	// Sunk 表示纯 WB 模型里余额耗尽沉底的目标。
	Sunk     bool  `json:"sunk,omitempty"`
	WBCredit int64 `json:"wb_credit,omitempty"`
	// Weight 是绑定输入上的手动调度权重（1 = 未配置，不显示）。
	Weight float64 `json:"weight,omitempty"`

	// 画像数据（内存实时值，与路由自学习同一份口径）。
	OKCount      int64   `json:"ok_count"`
	FailCount    int64   `json:"fail_count"`
	SuccessRate  float64 `json:"success_rate"`
	ConsecFails  int     `json:"consec_fails"`
	AvgLatencyMS float64 `json:"avg_latency_ms"`
	LastOKAt     string  `json:"last_ok_at,omitempty"`
	LastFailAt   string  `json:"last_fail_at,omitempty"`
	LastError    string  `json:"last_error,omitempty"`
}

// RoutePreviewExcluded 是被可用性过滤挡在门外的绑定渠道及原因。
type RoutePreviewExcluded struct {
	ProviderID   int64  `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Reason       string `json:"reason"`
}

// RoutePreview 是一次路由干跑的完整结果。
type RoutePreview struct {
	ModelID   int64  `json:"model_id"`
	ModelName string `json:"model_name"`
	Strategy  string `json:"strategy"`
	// BalanceMode 是当前生效的再平衡模式（off / prefer_fast / prefer_healthy）。
	BalanceMode string                 `json:"balance_mode"`
	Targets     []RoutePreviewTarget   `json:"targets"`
	Excluded    []RoutePreviewExcluded `json:"excluded,omitempty"`
	// ExcludedNote 是全部绑定渠道都不可用时的汇总原因（providersFor 的原文）。
	ExcludedNote string `json:"excluded_note,omitempty"`

	// allBreakerRelease 是「全部渠道都在熔断、按原序放行」的兜底标记（不序列化）。
	allBreakerRelease bool
}

func routeTargetKey(providerID int64, upstream string) string {
	return strconv.FormatInt(providerID, 10) + "\x00" + upstream
}

// providerExcludedReason 与 providersFor 同口径地判断单个渠道为何被排除；可用时返回空串。
func (e *Engine) providerExcludedReason(p store.Provider) string {
	if !p.Enabled {
		return "已停用"
	}
	if WBInTrial(p) {
		return "上线观察期未满"
	}
	if WBIsRestricted(p) {
		return "账号已被上游限制（11140）"
	}
	if WBAutoLocked(p) {
		return "4028 风控锁定中"
	}
	if AutoDisabled(p) {
		if _, reason, _ := AutoDisabledSince(p); reason != "" {
			return "已自动禁用：" + reason
		}
		return "已自动禁用（待恢复）"
	}
	if e.wbCohortQuarantined(p) {
		return "同源连坐隔离中"
	}
	if e.antiBan != nil && e.antiBan.inCooldown(p.ID) {
		return "风控预警冷却中"
	}
	if e.UsableFilter != nil && !e.UsableFilter(p) {
		return "未配置密钥或连通测试未通过"
	}
	return ""
}

// demotedNow 与 statGuard.deprioritize 同口径：连续失败 ≥3 且最近仍在失败。
func demotedNow(v UpstreamStatView) bool {
	if v.ConsecFails < statDeprioritizeFails {
		return false
	}
	if strings.TrimSpace(v.LastFailAt) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, v.LastFailAt)
	if err != nil {
		return false
	}
	return time.Since(t) < statDeprioritizeFor
}

// RoutePreview 干跑指定模型的选路管线，返回实际会采用的尝试顺序与各目标画像。
func (e *Engine) RoutePreview(m store.Model) *RoutePreview {
	out := &RoutePreview{
		ModelID:   m.ID,
		ModelName: m.Name,
		Strategy:  m.Config.RouteStrategy,
	}
	if out.Strategy == "" {
		out.Strategy = "failover"
	}

	// 1) 逐绑定渠道归类可用性（含排除原因），与 providersFor 同口径。
	var excluded []RoutePreviewExcluded
	for _, id := range m.AllProviderIDs() {
		p, err := e.st.GetProvider(id)
		if err != nil {
			excluded = append(excluded, RoutePreviewExcluded{ProviderID: id, Reason: "渠道不存在或已删除"})
			continue
		}
		if r := e.providerExcludedReason(p); r != "" {
			excluded = append(excluded, RoutePreviewExcluded{ProviderID: p.ID, ProviderName: p.Name, Reason: r})
		}
	}
	ps, err := e.providersFor(m)
	if err != nil {
		out.ExcludedNote = err.Error()
	}

	// 2) 展开 + 配置序。
	confRank := map[string]int{}
	for i, in := range m.AllInputs() {
		confRank[routeTargetKey(in.ProviderID, in.UpstreamName)] = i + 1
	}
	ts := e.expandTargets(m, ps, nil)

	// 3) 干跑排序管线（与 orderTargets 相同的层次，仅无亲和）。
	ordered := e.orderTargetList(m, ts)
	ordered = e.preferRichWorkBuddy(ordered)
	mode, bad, bstats := e.balance()
	out.BalanceMode = mode
	if out.BalanceMode == "" {
		out.BalanceMode = BalanceOff
	}
	ordered = rebalanceTargets(ordered, mode, bstats, float64(bad))
	ordered = e.stats.deprioritize(ordered)
	if filtered := e.filterOpenTargets(ordered); len(filtered) > 0 {
		ordered = filtered
	} else if len(ordered) > 0 {
		// 全部渠道都在熔断：真实路由会按原序放行（避免死局），预演同样放行并标注。
		out.allBreakerRelease = true
	}
	// 模型级熔断：filter 内部已带「全屏蔽则放行」的兜底，无需重复处理。
	ordered = e.modelBreaker.filter(ordered)

	finalRank := map[string]int{}
	for i, t := range ordered {
		finalRank[routeTargetKey(t.Provider.ID, t.UpstreamName)] = i + 1
	}
	triedSet := map[string]bool{}
	for _, t := range ordered {
		triedSet[routeTargetKey(t.Provider.ID, t.UpstreamName)] = true
	}

	// 模型级熔断快照：key → 剩余秒数 + 错误。
	type mbInfo struct {
		remain  int
		lastErr string
	}
	mb := map[string]mbInfo{}
	for _, b := range e.modelBreaker.snapshot() {
		mb[routeTargetKey(b.ProviderID, b.Upstream)] = mbInfo{remain: b.RemainSec, lastErr: b.LastError}
	}

	credits := e.workBuddyCredits()
	targets := make([]RoutePreviewTarget, 0, len(ts))
	// 先按最终顺序列出会接流量的目标，再补上被两级熔断剔除的（标注原因，便于排查）。
	seen := map[string]bool{}
	appendTarget := func(t Target, dropped bool) {
		key := routeTargetKey(t.Provider.ID, t.UpstreamName)
		if seen[key] {
			return
		}
		seen[key] = true
		tgt := RoutePreviewTarget{
			ProviderID:   t.Provider.ID,
			ProviderName: t.Provider.Name,
			ProviderKind: t.Provider.Kind,
			UpstreamName: t.UpstreamName,
			ConfigRank:   confRank[key],
			FinalRank:    finalRank[key],
			Tried:        !dropped,
			Weight:       t.Weight,
		}
		if open, _, remain, _ := e.breaker.snapshot(t.Provider.ID); open {
			tgt.Blocked = fmt.Sprintf("渠道熔断（剩余 %ds）", remain)
			if dropped {
				tgt.Blocked += " · 已从尝试队列剔除"
			} else if out.allBreakerRelease {
				tgt.Blocked += " · 全部被屏蔽，按原序放行"
			}
		}
		if b, ok := mb[key]; ok {
			if tgt.Blocked != "" {
				tgt.Blocked += "；"
			}
			if dropped {
				tgt.Blocked += fmt.Sprintf("模型级熔断（剩余 %ds）", b.remain)
				if b.lastErr != "" {
					tgt.Blocked += "：" + b.lastErr
				}
			} else {
				tgt.Blocked += fmt.Sprintf("模型级熔断（剩余 %ds）· 全屏蔽放行", b.remain)
			}
		}
		if t.Provider.Kind == store.KindWorkBuddy && credits != nil {
			if c, ok := credits[t.Provider.ID]; ok {
				tgt.WBCredit = c
				tgt.Sunk = c <= 0
			}
		}
		if v, ok := e.stats.snapshot(t.Provider.ID, t.UpstreamName); ok {
			tgt.OKCount = v.OKCount
			tgt.FailCount = v.FailCount
			tgt.ConsecFails = v.ConsecFails
			tgt.AvgLatencyMS = v.AvgLatencyMS
			tgt.LastOKAt = v.LastOKAt
			tgt.LastFailAt = v.LastFailAt
			tgt.LastError = v.LastError
			if total := v.OKCount + v.FailCount; total > 0 {
				tgt.SuccessRate = float64(v.OKCount) / float64(total) * 100
			}
			tgt.Demoted = demotedNow(v)
		}
		targets = append(targets, tgt)
	}
	for _, t := range ordered {
		appendTarget(t, false)
	}
	for _, t := range ts {
		if !triedSet[routeTargetKey(t.Provider.ID, t.UpstreamName)] {
			appendTarget(t, true)
		}
	}
	out.Targets = targets

	sort.SliceStable(excluded, func(i, j int) bool { return excluded[i].ProviderID < excluded[j].ProviderID })
	out.Excluded = excluded
	return out
}
