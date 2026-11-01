package relay

import (
	"encoding/json"
	"log"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"happy-relay/internal/store"
)

// antiban.go — 防风控「主动限速」层。
//
// 之前的风控只有「事后摘出」：账号被上游 11140 封了才从路由里踢掉
// （wbguard.go 的 markRestrictedIfNeeded）。但等到这一步往往已经晚了——
// 同一个出口 IP / 同一个账号的高频、高并发调用模式已经被上游学出来，
// 而且账号之间还会被「连坐」整批封（这正是「又被风控了两个账号」的来由）。
//
// 这一层在事前做四件事：
//   1) 每账号并发上限 + 速率桶：单个 WB 账号不会在短时间内被本服务灌爆
//      （机器式的高频、高并发请求是最直白的封号诱因）。
//   2) 同账号调用节奏间隔（pacing）：两次发向上游之间强制留出随机间隔（默认 100ms
//      + 抖动），打破「枪林弹雨」式的时间规律，让流量看起来更像真人手敲。
//   3) 同源连坐隔离：一旦某个账号被 11140 封掉，立刻把「同出口（同代理 /
//      同前向代理 slug）」的兄弟账号临时隔离，避免上游照着 IP 把整批都封了。
//   4) 自适应降速：账号一旦出现「非配置类」失败（快被风控的前兆），自动把它的
//      速率桶砍半；连续成功后再缓慢恢复。在真被封（11140）之前就提前收敛流量，
//      而不是等封了才摘。
//
// 三类限制默认只针对 WorkBuddy 渠道生效（账号封禁是 WB 上游的现象；
// 别家是 429，走 breaker 熔断，不在这里管）。配置可经环境变量
// RELAY_ANTIBAN(JSON) 运行时调，无需改码重编。
//
// MetaCohortQuarantinedAt 记录「因同源连坐被临时隔离」的时间。它与
// MetaRestrictedAt 是两回事：前者是预防性隔离（到期自动恢复、不代表账号本身
// 被封），后者是账号已确认被上游封禁（需人工换号）。providersFor 会跳过
// 仍在隔离期内的渠道。

const MetaCohortQuarantinedAt = "cohort_quarantined_at"

type antiBanConfig struct {
	Enabled           bool `json:"enabled"`            // 总开关
	AllKinds          bool `json:"all_kinds"`          // 是否对所有渠道类型生效（默认仅 WB）
	MaxConcurrency    int  `json:"max_concurrency"`    // 每账号最大在途并发（<=0 表示不限制）
	RatePerMin        int  `json:"rate_per_min"`       // 每账号每分钟最大请求数（令牌桶；<=0 不限制）
	Burst             int  `json:"burst"`              // 令牌桶突发容量
	MinSpacingMs      int  `json:"min_spacing_ms"`     // 同账号调用最小间隔（毫秒，含随机抖动）；0 = 不强制间隔
	CohortTTLMin      int  `json:"cohort_ttl_min"`     // 同源隔离时长（分钟），到期自动恢复
	SiblingQuarantine bool `json:"sibling_quarantine"` // 是否启用同源连坐隔离

	// 自适应降速：账号连续出现「非配置类」失败时，自动把速率桶砍半（地板 MinRatePerMin），
	// 连续成功 SoftFailThreshold 次后缓慢恢复，避免在真被封（11140）之前还猛打。
	AdaptiveBackoff   bool `json:"adaptive_backoff"`    // 是否启用自适应降速
	SoftFailThreshold int  `json:"soft_fail_threshold"` // 连续软失败几次才降速（默认 3）
	MinRatePerMin     int  `json:"min_rate_per_min"`    // 自适应降速的地板值（默认 2/分钟）

	// 风控预警冷却：账号连续出现「非配置类」失败达到 RiskSoftFails 次，
	// 直接把它从路由里临时摘出 CooldownMin 分钟「休息」——在真被封（11140）之前
	// 就止损，避免上游把它的异常流量学成「该封」的画像。休息结束自动恢复。
	CooldownOnRisk bool `json:"cooldown_on_risk"` // 是否启用预警冷却（默认开）
	RiskSoftFails  int  `json:"risk_soft_fails"`  // 连续软失败几次触发冷却（默认 5，需 > SoftFailThreshold）
	CooldownMin    int  `json:"cooldown_min"`     // 冷却时长（分钟，默认 30）
}

func defaultAntiBanConfig() antiBanConfig {
	return antiBanConfig{
		Enabled:           true,
		AllKinds:          false,
		MaxConcurrency:    3,
		RatePerMin:        20,
		Burst:             5,
		MinSpacingMs:      100, // 默认强制 100ms 节奏间隔 + 同量级抖动，打散机器枪式请求
		CohortTTLMin:      360,
		SiblingQuarantine: true,
		AdaptiveBackoff:   true,
		SoftFailThreshold: 3,
		MinRatePerMin:     2,
		CooldownOnRisk:    true,
		RiskSoftFails:     5,
		CooldownMin:       30,
	}
}

// loadAntiBanEnv 用环境变量 RELAY_ANTIBAN（JSON）覆盖默认配置，便于不改码调参。
func loadAntiBanEnv(base antiBanConfig) antiBanConfig {
	raw := strings.TrimSpace(os.Getenv("RELAY_ANTIBAN"))
	if raw == "" {
		return base
	}
	var override antiBanConfig
	if err := json.Unmarshal([]byte(raw), &override); err != nil {
		log.Printf("WARN: [antiban] RELAY_ANTIBAN 解析失败，使用默认配置：%v", err)
		return base
	}
	return override
}

// rateGuard 按 provider.ID（即单个 WB 账号）维护速率桶与并发槽。
// 全部字段受 mu 保护；并发槽用 sync.Map 按 id 懒加载。
type rateGuard struct {
	cfg antiBanConfig

	mu       sync.Mutex
	tokens   map[int64]float64 // 当前剩余令牌
	refillAt map[int64]time.Time
	sentAt   map[int64]time.Time // 上次实际发向上游的时间（pacing 用）

	// 自适应降速状态：每账号的有效速率、连续软失败数、连续成功数。
	effRate  map[int64]int
	softFails map[int64]int
	consecOK  map[int64]int

	// 风控预警冷却：账号被连续软失败触发后，在此时间戳之前从路由里临时摘出「休息」。
	cooldownUntil map[int64]time.Time

	// 可观测性：限速触发计数（原子），配合节流日志看限速是否在真保护账号。
	throttledRate atomic.Int64
	throttledConc atomic.Int64
	logMu         sync.Mutex
	lastThrottleLog time.Time

	sem sync.Map // int64 -> chan struct{}（容量 = MaxConcurrency）
}

func newRateGuard(cfg antiBanConfig) *rateGuard {
	return &rateGuard{
		cfg:      cfg,
		tokens:   map[int64]float64{},
		refillAt: map[int64]time.Time{},
		sentAt:   map[int64]time.Time{},
		effRate:  map[int64]int{},
		softFails: map[int64]int{},
		consecOK:  map[int64]int{},
		cooldownUntil: map[int64]time.Time{},
	}
}

// configure 热更新配置并清空计数，避免旧阈值残留。
func (g *rateGuard) configure(cfg antiBanConfig) {
	g.mu.Lock()
	g.cfg = cfg
	g.tokens = map[int64]float64{}
	g.refillAt = map[int64]time.Time{}
	g.sentAt = map[int64]time.Time{}
	g.effRate = map[int64]int{}
	g.softFails = map[int64]int{}
	g.consecOK = map[int64]int{}
	g.cooldownUntil = map[int64]time.Time{}
	g.mu.Unlock()
	g.sem = sync.Map{}
}

func (g *rateGuard) semFor(id int64) chan struct{} {
	if g.cfg.MaxConcurrency <= 0 {
		return nil
	}
	if v, ok := g.sem.Load(id); ok {
		return v.(chan struct{})
	}
	ch := make(chan struct{}, g.cfg.MaxConcurrency)
	actual, _ := g.sem.LoadOrStore(id, ch)
	return actual.(chan struct{})
}

// tryAcquire 非阻塞地尝试占用一个账号的「并发槽 + 速率令牌」。
// 两者任一不足都返回 false（不占任何资源），调用方据此 failover 到别的账号。
func (g *rateGuard) tryAcquire(id int64) bool {
	if !g.cfg.Enabled {
		return true
	}
	// 速率桶：按时间回填，不足 1 个令牌直接拒绝。回填速率取「自适应有效速率」。
	rate := g.effectiveRate(id)
	if rate > 0 {
		g.mu.Lock()
		now := time.Now()
		tk, ok := g.tokens[id]
		if !ok {
			tk = float64(g.cfg.Burst)
			g.refillAt[id] = now
		} else {
			elapsed := now.Sub(g.refillAt[id]).Seconds()
			if elapsed > 0 {
				tk += elapsed * float64(rate) / 60.0
				if tk > float64(g.cfg.Burst) {
					tk = float64(g.cfg.Burst)
				}
				g.refillAt[id] = now
			}
		}
		if tk < 1 {
			g.mu.Unlock()
			g.reportThrottle("rate")
			return false
		}
		tk -= 1
		g.tokens[id] = tk
		g.mu.Unlock()
	}
	// 并发槽：非阻塞获取，满了就退令牌并拒绝。
	if ch := g.semFor(id); ch != nil {
		select {
		case ch <- struct{}{}:
		default:
			if rate > 0 {
				g.mu.Lock()
				g.tokens[id]++
				g.mu.Unlock()
			}
			g.reportThrottle("conc")
			return false
		}
	}
	return true
}

// effectiveRate 返回某账号当前生效的速率上限：自适应降速后取 effRate，否则用配置值。
func (g *rateGuard) effectiveRate(id int64) int {
	if g.cfg.RatePerMin <= 0 {
		return 0
	}
	if r, ok := g.effRate[id]; ok && r > 0 {
		return r
	}
	return g.cfg.RatePerMin
}

// noteOutcome 记录某账号一次调用的成败，驱动自适应降速：
//   - 成功：累计连续成功，达阈值后把有效速率缓慢恢复（半步）向配置值靠拢；
//   - 失败（非配置类）：累计连续软失败，达阈值后把有效速率砍半（地板 MinRatePerMin）。
func (g *rateGuard) noteOutcome(id int64, success bool) {
	if !g.cfg.Enabled || !g.cfg.AdaptiveBackoff || g.cfg.RatePerMin <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if success {
		g.softFails[id] = 0
		g.consecOK[id]++
		if g.consecOK[id] >= 10 {
			g.consecOK[id] = 0
			cur := g.effRate[id]
			if cur == 0 {
				cur = g.cfg.RatePerMin
			}
			half := cur + (g.cfg.RatePerMin-cur)/2 + 1 // 半步恢复，避免一下回到满速
			if half > g.cfg.RatePerMin {
				half = g.cfg.RatePerMin
			}
			if half < g.cfg.MinRatePerMin {
				half = g.cfg.MinRatePerMin
			}
			g.effRate[id] = half
		}
		return
	}
	g.consecOK[id] = 0
	g.softFails[id]++
	// 首次触达降速阈值时砍半一次（用 == 而非 >=，避免每次失败都砍）。
	if g.softFails[id] == g.cfg.SoftFailThreshold {
		cur := g.effRate[id]
		if cur == 0 {
			cur = g.cfg.RatePerMin
		}
		half := cur / 2
		if half < g.cfg.MinRatePerMin {
			half = g.cfg.MinRatePerMin
		}
		if half != cur {
			g.effRate[id] = half
			log.Printf("[antiban] 账号(%d) 连续 %d 次非配置类失败，速率 %d→%d/分钟（自适应降速，防封）",
				id, g.cfg.SoftFailThreshold, cur, half)
		}
	}
	// 更高一级：连续软失败达到风控预警阈值，直接把账号从路由里临时摘出「休息」，
	// 在真被封（11140）之前止损，避免上游把它的异常流量固化成「该封」的画像。
	if g.cfg.CooldownOnRisk && g.softFails[id] >= g.cfg.RiskSoftFails {
		g.softFails[id] = 0
		g.cooldownUntil[id] = time.Now().Add(time.Duration(g.cfg.CooldownMin) * time.Minute)
		log.Printf("[antiban] 账号(%d) 连续 %d 次非配置类失败，触发风控预警冷却 %d 分钟（临时摘出路由，到期自动恢复）",
			id, g.cfg.RiskSoftFails, g.cfg.CooldownMin)
	}
}

// inCooldown 判断某账号是否处于「风控预警冷却」期（期内从路由里跳过）。
func (g *rateGuard) inCooldown(id int64) bool {
	if !g.cfg.Enabled || !g.cfg.CooldownOnRisk {
		return false
	}
	g.mu.Lock()
	until, ok := g.cooldownUntil[id]
	g.mu.Unlock()
	if !ok {
		return false
	}
	if time.Now().Before(until) {
		return true
	}
	// 过期了顺手清掉，免得 map 无限增长。
	g.mu.Lock()
	delete(g.cooldownUntil, id)
	g.mu.Unlock()
	return false
}

// reportThrottle 累计限速触发次数，并约每 30s 输出一次摘要，便于看限速是否真在保护账号。
func (g *rateGuard) reportThrottle(kind string) {
	if kind == "rate" {
		g.throttledRate.Add(1)
	} else {
		g.throttledConc.Add(1)
	}
	g.logMu.Lock()
	now := time.Now()
	if now.Sub(g.lastThrottleLog) < 30*time.Second {
		g.logMu.Unlock()
		return
	}
	g.lastThrottleLog = now
	g.logMu.Unlock()
	r := g.throttledRate.Swap(0)
	c := g.throttledConc.Swap(0)
	log.Printf("[antiban] 限速触发（近 30s）：速率桶 %d 次 / 并发槽 %d 次（被限的账号已自动 failover 到兄弟账号）", r, c)
}

// AntiBanSnapshot 返回限速层当前的可观测快照，便于面板/调试。
func (g *rateGuard) AntiBanSnapshot() map[string]any {
	g.mu.Lock()
	eff := make(map[string]int, len(g.effRate))
	for id, r := range g.effRate {
		eff[strconv.FormatInt(id, 10)] = r
	}
	cooling := 0
	for id, until := range g.cooldownUntil {
		if time.Now().Before(until) {
			cooling++
		} else {
			delete(g.cooldownUntil, id)
		}
	}
	g.mu.Unlock()
	return map[string]any{
		"enabled":            g.cfg.Enabled,
		"rate_per_min":       g.cfg.RatePerMin,
		"max_concurrency":    g.cfg.MaxConcurrency,
		"min_spacing_ms":     g.cfg.MinSpacingMs,
		"adaptive_backoff":   g.cfg.AdaptiveBackoff,
		"cooldown_on_risk":   g.cfg.CooldownOnRisk,
		"effective_rate":     eff,
		"cooling_accounts":   cooling,
		"throttled_rate":     g.throttledRate.Load(),
		"throttled_conc":     g.throttledConc.Load(),
	}
}

// release 归还一个并发槽。
func (g *rateGuard) release(id int64) {
	if ch := g.semFor(id); ch != nil {
		select {
		case <-ch:
		default:
		}
	}
}

// pace 在两次同账号调用之间强制留出随机间隔，打破固定周期的可识别规律。
// 账号空闲（距上次超过 floor）时不额外延迟；仅在「连发」时生效。
func (g *rateGuard) pace(id int64) {
	floor := time.Duration(g.cfg.MinSpacingMs) * time.Millisecond
	if floor <= 0 {
		return
	}
	g.mu.Lock()
	earliest := g.sentAt[id].Add(floor)
	g.mu.Unlock()
	now := time.Now()
	wait := earliest.Sub(now)
	if wait < 0 {
		wait = 0
	}
	// 去相关抖动：再叠 0..floor 的随机，避免间隔被上游学成固定周期。
	if floor > 0 {
		wait += time.Duration(rand.Int63n(int64(floor)))
	}
	if wait > 0 {
		time.Sleep(wait)
	}
	g.mu.Lock()
	g.sentAt[id] = time.Now()
	g.mu.Unlock()
}

// antiBanApplies 判断该渠道是否纳入防风控限速（默认仅 WorkBuddy）。
func (e *Engine) antiBanApplies(p store.Provider) bool {
	if e.antiBan == nil || !e.antiBan.cfg.Enabled {
		return false
	}
	if e.antiBan.cfg.AllKinds {
		return true
	}
	return p.Kind == store.KindWorkBuddy
}

// guardAcquire 在选路循环里调用：占用账号的并发/速率额度，成功才能继续打上游。
func (e *Engine) guardAcquire(p store.Provider) bool {
	if !e.antiBanApplies(p) {
		return true
	}
	return e.antiBan.tryAcquire(p.ID)
}

// guardRelease 归还并发槽（在选路循环里用 defer 配对 guardAcquire）。
func (e *Engine) guardRelease(p store.Provider) {
	if !e.antiBanApplies(p) {
		return
	}
	e.antiBan.release(p.ID)
}

// guardPace 在真正发向上游前调用，强制同账号节奏间隔。
func (e *Engine) guardPace(p store.Provider) {
	if !e.antiBanApplies(p) {
		return
	}
	e.antiBan.pace(p.ID)
}

// guardNoteOutcome 把某账号一次调用的成败反馈给限速层，驱动自适应降速。
// 成功在调用成功后记、失败在 markRestrictedIfNeeded 里记（仅非配置类失败）。
func (e *Engine) guardNoteOutcome(p store.Provider, success bool) {
	if !e.antiBanApplies(p) {
		return
	}
	e.antiBan.noteOutcome(p.ID, success)
}

// cohortKey 返回账号的出口「同源性」标识：
//   - 走独立代理（Meta.proxy）→ "proxy:<spec>"
//   - 走前向代理（forward_proxy_id）→ "fp:<id>"
//   - 直连（共享本机 IP）→ ""（空，不隔离，否则整池打挂）
//
// 只有「能区分出独立出口」的账号才做连坐隔离——直连账号大家共用本机 IP，
// 隔离兄弟会把整池一起摘掉，那还不如只做单账号限速。
func cohortKey(p store.Provider) string {
	if px := ProviderProxy(p); px != "" {
		return "proxy:" + px
	}
	if p.ForwardProxyID > 0 {
		return "fp:" + strconv.FormatInt(p.ForwardProxyID, 10)
	}
	return ""
}

// wbCohortQuarantined 判断渠道是否处于「同源连坐隔离期」内（到期自动恢复）。
func (e *Engine) wbCohortQuarantined(p store.Provider) bool {
	if p.Meta == nil {
		return false
	}
	raw := strings.TrimSpace(p.Meta[MetaCohortQuarantinedAt])
	if raw == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	ttl := 24 * time.Hour // 兜底上限，避免配置缺失时永久隔离
	if e.antiBan != nil && e.antiBan.cfg.CohortTTLMin > 0 {
		ttl = time.Duration(e.antiBan.cfg.CohortTTLMin) * time.Minute
	}
	return time.Since(t) < ttl
}

// quarantineSiblings 在账号被 11140 封禁后，把同源出口的兄弟账号临时隔离，
// 阻断上游「照着 IP 把整批都封」的连坐扩散。只在能区分独立出口时生效。
func (e *Engine) quarantineSiblings(banned store.Provider) {
	if e.antiBan == nil || !e.antiBan.cfg.Enabled || !e.antiBan.cfg.SiblingQuarantine {
		return
	}
	if banned.Kind != store.KindWorkBuddy {
		return
	}
	cohort := cohortKey(banned)
	if cohort == "" {
		// 直连账号共享本机出口，隔离兄弟会把整池打挂——这里只靠单账号限速兜底。
		return
	}
	all, err := e.st.ListProviders()
	if err != nil {
		log.Printf("WARN: [antiban] 同源隔离前读取渠道列表失败：%v", err)
		return
	}
	now := time.Now()
	quarantined := 0
	for _, sib := range all {
		if sib.ID == banned.ID || sib.Kind != store.KindWorkBuddy || !sib.Enabled {
			continue
		}
		if cohortKey(sib) != cohort {
			continue
		}
		if WBIsRestricted(sib) {
			continue // 已经确认被封的另算，不在这里重复标记
		}
		if sib.Meta == nil {
			sib.Meta = map[string]string{}
		}
		prev := strings.TrimSpace(sib.Meta[MetaCohortQuarantinedAt])
		if prev != "" {
			if t, e2 := time.Parse(time.RFC3339, prev); e2 == nil && now.Before(t.Add(time.Duration(e.antiBan.cfg.CohortTTLMin)*time.Minute)) {
				continue // 仍在上一轮隔离期，不重复写库
			}
		}
		sib.Meta[MetaCohortQuarantinedAt] = now.Format(time.RFC3339)
		// 隔离不是观察期，不应再排探测。
		delete(sib.Meta, MetaTrialUntil)
		if _, serr := e.st.SaveProvider(sib); serr != nil {
			log.Printf("WARN: [antiban] 同源隔离写入失败（渠道 %s）：%v", sib.Name, serr)
			continue
		}
		quarantined++
	}
	if quarantined > 0 {
		log.Printf("[antiban] 账号「%s」被封，同源出口（%s）的 %d 个兄弟账号已临时隔离 %d 分钟以防整批被封",
			banned.Name, cohort, quarantined, e.antiBan.cfg.CohortTTLMin)
	}
}

// SetAntiBan 热更新防风控配置（运行时可经面板/脚本调用，无需重启）。
func (e *Engine) SetAntiBan(cfg antiBanConfig) {
	if e.antiBan == nil {
		e.antiBan = newRateGuard(cfg)
		return
	}
	e.antiBan.configure(cfg)
}
