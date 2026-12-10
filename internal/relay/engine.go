package relay

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"happy-relay/internal/store"
)

// ErrUnsupported 表示当前渠道类型不支持该能力。
var ErrUnsupported = errors.New("该渠道不支持此能力")

// Adapter 是某一类上游协议的适配器。
type Adapter interface {
	Chat(ctx context.Context, up Upstream, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error)
	Image(ctx context.Context, up Upstream, m store.Model, in *ImageInput) (*ImageOutput, error)
	Embedding(ctx context.Context, up Upstream, m store.Model, in *EmbeddingInput) (*EmbeddingOutput, error)
	Speech(ctx context.Context, up Upstream, m store.Model, in *SpeechInput) (*SpeechOutput, error)
	Transcription(ctx context.Context, up Upstream, m store.Model, in *TranscriptionInput) (*TranscriptionOutput, error)
}

// Engine 负责解析模型、挑选渠道与入口、调用适配器并做故障转移。
type Engine struct {
	st           *store.Store
	client       *http.Client
	mu           sync.Mutex
	rr           map[int64]int // 渠道内轮询游标（按渠道 ID）
	rrModel      map[int64]int // 跨渠道轮询游标（按模型 ID）
	adapters     map[string]Adapter
	breaker      *breakerGuard // 渠道级熔断
	modelBreaker *modelBreaker // 模型级熔断（按 渠道+上游模型，屏蔽坏上游）
	// keys 是密钥级冷却（同渠道内坏 key 沉底，见 keyguard.go）。
	keys  *keyGuard
	stats *statGuard // 上游健康画像（持久化，路由自学习）

	// autoDisable 是「渠道自动禁用」开关（确定性坏掉的渠道摘出路由，见 autodisable.go）。
	autoDisable atomic.Bool
	// onAutoDisable 由 api 层注入：渠道刚被自动禁用时推送告警。
	onAutoDisable func(p store.Provider, kind, reason string)
	// onAnomaly 由 api 层注入：渠道出现「非标准错误」等值得 Agent 介入的异常时回调。
	// 只做只读通知，relay 照常故障转移、不等结果；nil 表示未启用（默认）。
	onAnomaly func(AnomalyEvent)
	// timeoutSec 是全局兜底超时（秒）。初始来自 RELAY_TIMEOUT，之后可由面板
	// 设置页热更新（SetDefaultTimeout）；渠道未单独配置 TimeoutSec 时生效。
	// 用原子值存秒数：读路径在每个请求上，不值得为它加锁。
	timeoutSec atomic.Int64

	// failoverMax 是「一次调用最多尝试多少个渠道」的全局上限，0 表示不限（默认）。
	// 面板设置保存后热更新（SetFailoverMaxProviders）；模型级 config 可覆盖它。
	// 与 timeoutSec 同理用原子值，读路径无锁。
	failoverMax atomic.Int64

	// balMu 保护再平衡配置。配置由 api 层在设置保存后写入（热更新），
	// 读路径在每次选路时取快照，避免为一次读取去抢锁。
	balMu   sync.RWMutex
	balMode string
	balBad  int
	balStat map[int64]BalanceStat

	// wbCredits 保存各 workbuddy 渠道的剩余积分（providerID → remain），
	// 由 api 层定期查询官方余额接口后注入（SetWorkBuddyCredits）。
	// 纯 workbuddy 模型选路时按余额做加权轮转：流量近似按剩余积分比例分摊，
	// 耗尽的账号沉底，避免总是打满同一个账号。atomic.Value 整体换新 map，
	// 读侧零锁；api 层每次注入都构造全新 map，不与读侧共享可变状态。
	wbCredits atomic.Value

	// rrWb 是纯 workbuddy 模型余额加权轮转的全局游标（e.mu 保护）。
	// 跨模型共用一个游标即可：比例分配不依赖逐模型精确轮转。
	rrWb int

	// affinity 保存「会话 → 上游」的亲和关系，让同一段长对话的连续请求
	// 尽量落到同一个上游，以命中上游的 prompt cache、省下重复输出的 token。
	// 见 affinity.go。
	affinity *affinityTable

	// UsableFilter 是可选的渠道可用性判定（由 api 层注入）：
	// 返回 false 的渠道在选路时直接跳过——典型场景是没配密钥、
	// 连通巡检也没通过过的内置渠道，调用它们注定 401，只会浪费
	// 故障转移的一次尝试。为 nil 时不做过滤（保持旧行为）。
	UsableFilter func(store.Provider) bool

	// publicURL 是中继对外可访问地址（RELAY_PUBLIC_URL）。「绑定前向代理」的渠道
	// 出口会被改写成 https://<publicURL>/p/<slug>，并 server-side 注入 X-Proxy-Key，
	// 访问密钥只存于 proxies 表、不暴露给前端。为空时该改写被跳过（绑定等效失效），
	// 由设置页把 PublicURL 配好后再生效。
	publicURL string

	// antiBan 是防风控主动限速层：每账号并发/速率/节奏 + 同源连坐隔离。
	// 见 antiban.go。
	antiBan *rateGuard

	// schemaUnsupported 缓存「这个 (渠道, 上游) 不原生支持 response_format」的结论，
	// 命中后结构化输出请求直接走降级路径，省掉注定失败的一次完整调用。
	// key = "<providerID>|<upstreamName>"，value = time.Time，1 小时后过期重探。
	schemaUnsupported sync.Map
}

func NewEngine(st *store.Store, breakerFails, breakerCoolSec, timeoutSec int) *Engine {
	dt := time.Duration(timeoutSec) * time.Second
	if dt <= 0 {
		dt = 10 * time.Minute
	}
	e := &Engine{
		st:           st,
		client:       &http.Client{Transport: PooledTransport()},
		rr:           map[int64]int{},
		rrModel:      map[int64]int{},
		breaker:      newBreakerGuard(breakerFails, breakerCoolSec),
		modelBreaker: newModelBreaker(breakerCoolSec * 10),
		keys:         newKeyGuard(),
		stats:        newStatGuard(st),
		affinity:     newAffinityTable(),
		antiBan:      newRateGuard(loadAntiBanEnv(defaultAntiBanConfig())),
	}
	e.timeoutSec.Store(int64(dt / time.Second))
	// 自动禁用默认开启：密钥失效/额度耗尽的渠道继续留在路由里只是白撞。
	// 面板设置可关闭（关掉后只保留熔断的临时冷却）。
	e.autoDisable.Store(true)
	e.adapters = map[string]Adapter{
		store.KindOpenAI:    &OpenAIAdapter{},
		store.KindZhipu:     &OpenAIAdapter{}, // 智谱 GLM 与 OpenAI 协议一致，仅端点与默认模型名不同
		store.KindGemini:    &GeminiAdapter{},
		store.KindAnthropic: &AnthropicAdapter{},
		store.KindTemplate:  &TemplateAdapter{},
		// WorkBuddy 官方渠道：网页 CLI 授权拿令牌后直连官方 /v2/chat/completions，
		// 请求体翻译与官方指纹头都在 WorkBuddyAdapter 里；令牌刷新后经 st 回写渠道 Meta。
		store.KindWorkBuddy: &WorkBuddyAdapter{st: st},
		// 账号类办公客户端的 12 家上游：签名 / Cookie / AK-SK 各异的实现统一在
		// internal/account 里（移植自 网关实现），这里只做协议桥接。
		store.KindAccount: &AccountAdapter{st: st, reg: newAccountRegistry()},
		// 老的 autoclaw 渠道也走同一套实现（account 的 autoclaw 与其等价且更完整）。
		store.KindAutoClaw: &AccountAdapter{st: st, reg: newAccountRegistry()},
	}
	return e
}

// SetBalance 更新负载再平衡配置。mode 为空视为关闭；
// stats 可以为 nil（此时只剩按模式降级排序）。由 api 层在设置保存与巡检结束后调用。
func (e *Engine) SetBalance(mode string, badPercent int, stats map[int64]BalanceStat) {
	e.balMu.Lock()
	defer e.balMu.Unlock()
	e.balMode = mode
	e.balBad = badPercent
	e.balStat = stats
}

// balance 返回当前再平衡配置的快照。返回的 map 只读，调用方不得修改。
func (e *Engine) balance() (string, int, map[int64]BalanceStat) {
	e.balMu.RLock()
	defer e.balMu.RUnlock()
	return e.balMode, e.balBad, e.balStat
}

// SetWorkBuddyCredits 注入各 workbuddy 渠道的剩余积分（providerID → remain）。
// 由 api 层在积分查询后调用；nil 视为清空。
func (e *Engine) SetWorkBuddyCredits(m map[int64]int64) {
	if m == nil {
		m = map[int64]int64{}
	}
	e.wbCredits.Store(m)
}

// SetPublicURL 注入中继对外地址，供「绑定前向代理」的渠道改写出口使用。
func (e *Engine) SetPublicURL(u string) {
	e.publicURL = strings.TrimRight(strings.TrimSpace(u), "/")
}

// forwardProxyEgress 拼出「渠道经前向代理出网」的入口地址。
// 优先用对外 PublicURL（请求经公网反向代理回到本服务的 /p/ 处理器）；
// 未配置时返回空串，调用方据此跳过改写（绑定等效失效，避免造出坏 URL）。
func (e *Engine) forwardProxyEgress(slug string) string {
	if e.publicURL == "" {
		return ""
	}
	return e.publicURL + "/p/" + slug
}

// workBuddyCredits 返回当前积分快照（只读，整体换新不可变）。未注入时返回 nil。
func (e *Engine) workBuddyCredits() map[int64]int64 {
	if v, ok := e.wbCredits.Load().(map[int64]int64); ok {
		return v
	}
	return nil
}

// preferRichWorkBuddy 纯 workbuddy 下游的余额感知选号：只有当模型的全部目标
// 都是 workbuddy 渠道（且多于一个）时才介入——混合渠道的顺序语义仍由用户
// 配置的调度策略决定，这里不插手。
//
// 旧版是「按余额降序整体重排」：最富的号永远排第一，round_robin 被架空，
// 实际变成打满一个号再换下一个。现改为按余额**加权轮转**：
//   - 有余额的账号按剩余积分映射到 1..10 档权重做轮转展开，流量近似按
//     余额比例分摊（余额差 10 倍的账号流量也约差 10 倍）；
//   - 余额耗尽（<=0）的账号沉底，只在有余额的号全部失败后才兜底尝试，
//     不再排在前排硬吃 429；
//   - 余额快照缺失或全部耗尽时不干预，维持原顺序交给熔断/画像兜底。
func (e *Engine) preferRichWorkBuddy(ts []Target) []Target {
	if len(ts) <= 1 {
		return ts
	}
	for _, t := range ts {
		if t.Provider.Kind != store.KindWorkBuddy {
			return ts
		}
	}
	credits := e.workBuddyCredits()
	if len(credits) == 0 {
		return ts
	}
	// 分组：有余额的参与加权轮转，耗尽的沉底（各自保持原相对顺序）。
	rich := make([]Target, 0, len(ts))
	empty := make([]Target, 0)
	maxRemain := int64(0)
	for _, t := range ts {
		if c := credits[t.Provider.ID]; c > 0 {
			rich = append(rich, t)
			if c > maxRemain {
				maxRemain = c
			}
		} else {
			empty = append(empty, t)
		}
	}
	if len(rich) == 0 {
		return ts
	}
	if len(rich) > 1 && maxRemain > 0 {
		// 余额 → 1..10 档权重：保持相对比例，又不会把展开列表撑爆。
		expanded := make([]Target, 0, len(rich)*2)
		for _, t := range rich {
			w := int(credits[t.Provider.ID] * 10 / maxRemain)
			if w < 1 {
				w = 1
			}
			for i := 0; i < w; i++ {
				expanded = append(expanded, t)
			}
		}
		// 加权轮转：起点随请求递增，多账号按余额比例轮流领跑。
		e.mu.Lock()
		start := e.rrWb % len(expanded)
		e.rrWb++
		e.mu.Unlock()
		expanded = append(expanded[start:], expanded[:start]...)
		// 去重保序：每个目标保留首次出现，得到本轮的优先顺序。
		seen := make(map[int64]bool, len(rich))
		dedup := rich[:0]
		for _, t := range expanded {
			if !seen[t.Provider.ID] {
				seen[t.Provider.ID] = true
				dedup = append(dedup, t)
			}
		}
		rich = dedup
	}
	return append(rich, empty...)
}

// DefaultBaseURL 返回各协议在未填写入口地址时的官方默认地址。
func DefaultBaseURL(kind string) string {
	switch kind {
	case store.KindOpenAI:
		return "https://api.openai.com/v1"
	case store.KindZhipu:
		return "https://open.bigmodel.cn/api/paas/v4"
	case store.KindGemini:
		return "https://generativelanguage.googleapis.com/v1beta"
	case store.KindAnthropic:
		return "https://api.anthropic.com/v1"
	case store.KindWorkBuddy:
		// 官方上游按 realm 决定（cn → copilot.tencent.com / global → workbuddy.ai），
		// 登录成功后由 api 层写入渠道 BaseURLs；此处不给默认值，
		// 避免未授权渠道拿默认地址空打一趟 401。
		return ""
	case store.KindAutoClaw:
		return AutoClawDefaultBase
	case store.KindAccount:
		// 占位地址：账号类上游各自有默认 host，由 internal/账号渠道的实现决定，
		// 这里只要给候选生成器一个非空值即可（真实 host 见 channel 内部与 Meta）。
		return "https://account.internal"
	}
	return ""
}

// normalizeBase 去掉末尾斜杠，并在需要时补上版本前缀。
// noVersionPath 为真时表示上游接口直接挂在根路径下（例如 GitHub Models：
// models.inference.ai.azure.com/chat/completions），不再强补 /v1，
// 否则会被拼成 .../v1/chat/completions 而 404。
func normalizeBase(raw string, kind string, noVersionPath bool) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return ""
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}
	// 部分 OpenAI 兼容端点没有版本前缀，标记后不再强补。
	if noVersionPath {
		return base
	}
	known := HasVersionPath(base)
	// 用户常只填到域名，这里按协议补齐默认路径。
	// workbuddy 不补 /v1：官方 base 无版本段，chat 路径自带 /v2 前缀，
	// 补了反而拼成 /v1/v2/chat/completions。
	if kind == store.KindOpenAI && !known {
		base += "/v1"
	}
	// AutoGLM 的 base 已经带反代前缀（/autoclaw-proxy/proxy/autoclaw），
	// 但模型路径还要 /v1/chat/completions，所以同样补一段。
	if kind == store.KindAutoClaw && !known {
		base += "/v1"
	}
	// 智谱的接口挂在 /api/paas/v4 下，只填域名时补全。
	if kind == store.KindZhipu && !known {
		base += "/api/paas/v4"
	}
	return base
}

// HasVersionPath 判断地址路径里是否已经包含 API 版本段，例如 /v1、/v4、/v1beta。
// 命中时不再自动追加 /v1，否则会把 .../api/paas/v4 拼成 .../api/paas/v4/v1。
func HasVersionPath(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	i := strings.Index(lower, "://")
	if i < 0 {
		return false
	}
	rest := lower[i+3:]
	j := strings.IndexByte(rest, '/')
	if j < 0 {
		return false
	}
	for _, seg := range strings.Split(rest[j:], "/") {
		// 形如 v1 / v2 / v4 / v1beta：v 之后必须以数字开头，其余只允许字母数字。
		if len(seg) < 2 || seg[0] != 'v' || seg[1] < '0' || seg[1] > '9' {
			continue
		}
		ok := true
		for _, r := range seg[2:] {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				continue
			}
			ok = false
			break
		}
		if ok {
			return true
		}
	}
	return false
}

// candidates 生成该渠道下 "(入口地址, 密钥)" 的候选调用列表，按渠道策略排序。
func (e *Engine) candidates(p store.Provider) []Upstream {
	bases := make([]string, 0, len(p.BaseURLs)+1)
	def := DefaultBaseURL(p.Kind)
	if len(p.BaseURLs) == 0 && def != "" {
		bases = append(bases, def)
	}
	for _, b := range p.BaseURLs {
		if nb := normalizeBase(b, p.Kind, p.NoVersionPath); nb != "" {
			bases = append(bases, nb)
		}
	}
	// 前向代理绑定：整渠道出口统一改写成中继的 /p/<slug>，并 server-side 注入
	// X-Proxy-Key（访问密钥只存于 proxies 表，绝不下发前端）。绑定失效（代理不存在/
	// 已禁用/PublicURL 未配）时跳过改写，渠道继续走自己的 base_urls。
	proxyKey := ""
	if p.ForwardProxyID > 0 {
		if fp, err := e.st.GetRelayProxy(p.ForwardProxyID); err == nil && fp.Enabled && fp.Slug != "" {
			if egress := e.forwardProxyEgress(fp.Slug); egress != "" {
				bases = []string{egress}
				proxyKey = fp.AccessKey
			}
		}
	}
	keys := p.APIKeys
	if len(keys) == 0 {
		keys = []string{""}
	}
	out := make([]Upstream, 0, len(bases)*len(keys))
	timeout := time.Duration(e.timeoutSec.Load()) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	for _, b := range bases {
		// 自引用防护：渠道地址指向本服务自身时必须跳过，否则调用会绕回自己
		// 形成递归调用（表现为一批请求挂到超时才结束）。
		if isSelfBaseURL(b) {
			continue
		}
		for _, k := range keys {
			var hdrs map[string]string
			if len(p.Headers) > 0 || proxyKey != "" {
				hdrs = make(map[string]string, len(p.Headers)+1)
				for hk, hv := range p.Headers {
					hdrs[hk] = hv
				}
				// 注入前向代理访问密钥（复制 map，绝不改动渠道原 Headers）。
				if proxyKey != "" {
					hdrs["X-Proxy-Key"] = proxyKey
				}
			}
			out = append(out, Upstream{BaseURL: b, APIKey: k, Headers: hdrs, Provider: p, Client: e.clientFor(p), Timeout: timeout})
		}
	}
	if len(out) == 0 {
		return nil
	}
	switch p.Strategy {
	case "random":
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	case "failover":
		// 保持填写顺序，始终优先第一个入口
	default: // round_robin | weighted（渠道内候选权重相同，按轮询处理）
		e.mu.Lock()
		start := e.rr[p.ID] % len(out)
		e.rr[p.ID]++
		e.mu.Unlock()
		out = append(out[start:], out[:start]...)
	}
	// 密钥级健康：冷却中的密钥（401/额度耗尽/限流中）沉到末尾，
	// 让健康密钥先上；全冷却时仍逐个尝试，不破坏故障转移语义。
	return splitByKeyHealth(e.keys, p.ID, out)
}

// clientFor 返回该渠道应使用的连接池客户端。超时不再挂在 Client 上
// （那会绑定整个客户端、无法共享），而是随 Upstream.Timeout 走 request context。
//
// 渠道在 Meta 里配了 proxy 时返回独立出口的客户端（按代理地址分桶缓存），
// 否则复用进程级共享连接池。这样同一台机器上的多个账号可以各自走不同出口 IP。
func (e *Engine) clientFor(p store.Provider) *http.Client {
	if proxy := ProviderProxy(p); proxy != "" {
		return ClientForProxy(proxy)
	}
	return e.client
}

// selfAddrs 保存本服务可能的监听地址（host:port），用于识别自引用渠道。
var selfAddrs atomic.Value // []string

// SetSelfAddrs 登记本服务的监听地址；由 main 在启动时调用。
func SetSelfAddrs(addr string) {
	host, port := splitHostPort(addr)
	if host == "" || port == "" {
		return
	}
	selfAddrs.Store([]string{net.JoinHostPort(host, port), net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("localhost", port)})
}

// splitHostPort 兼容 ":9000"（host 为空，等价 0.0.0.0）这种写法。
func splitHostPort(addr string) (host, port string) {
	if strings.HasPrefix(addr, ":") {
		return "0.0.0.0", strings.TrimPrefix(addr, ":")
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		return "", ""
	}
	return h, p
}

// isSelfBaseURL 判断渠道入口是否指向本服务自身。
func isSelfBaseURL(base string) bool {
	list, _ := selfAddrs.Load().([]string)
	if len(list) == 0 {
		return false
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	// 前向代理 /p/ 路由是「把请求转发到另一个外部上游」，不构成自递归调用
	// （普通自引用是指向本服务的 /v1/*、/api/* 才会无限套娃），因此放行。
	if strings.HasPrefix(u.Path, "/p/") {
		return false
	}
	hp := strings.ToLower(u.Host)
	if hp == "" {
		return false
	}
	for _, self := range list {
		if hp == self {
			return true
		}
	}
	return false
}

// callCtx 给单次上游调用叠加全局兜底超时，语义与旧的 http.Client.Timeout 一致
// （覆盖整个请求-响应周期，含流式读取），但随 ctx 传播、允许共享客户端连接池。
func callCtx(ctx context.Context, up Upstream) (context.Context, context.CancelFunc) {
	if d := up.Timeout; d > 0 {
		return context.WithTimeout(withContext(ctx), d)
	}
	return withContext(ctx), func() {}
}

// SetDefaultTimeout 热更新全局兜底超时（秒）。由 api 层在面板设置保存后调用，
// 无需重启即可对「未单独配置超时的渠道」生效。
func (e *Engine) SetDefaultTimeout(sec int) {
	if sec <= 0 {
		sec = 600 // 与 NewEngine 的兜底一致：10 分钟
	}
	e.timeoutSec.Store(int64(sec))
}

// SetFailoverMaxProviders 热更新全局「最多尝试渠道数」上限。0 表示不限（默认），
// 负数按 0 处理。模型级 config.FailoverMaxProviders 若 >0 会覆盖这个全局值。
func (e *Engine) SetFailoverMaxProviders(n int) {
	if n < 0 {
		n = 0
	}
	e.failoverMax.Store(int64(n))
}

// failoverLimit 返回本次调用实际生效的渠道尝试上限：模型级优先，其次全局；0 表示不限。
func (e *Engine) failoverLimit(m store.Model) int {
	if n := m.Config.FailoverMaxProviders; n > 0 {
		return n
	}
	return int(e.failoverMax.Load())
}

// Resolve 按对外模型名解析出模型与首个渠道（兼容旧调用方）。
func (e *Engine) Resolve(name string) (store.Model, store.Provider, error) {
	m, ps, err := e.ResolveAll(name)
	if err != nil {
		return store.Model{}, store.Provider{}, err
	}
	return m, ps[0], nil
}

// ResolveAll 按对外模型名解析出模型及其绑定的全部可用渠道（保持绑定顺序）。
func (e *Engine) ResolveAll(name string) (store.Model, []store.Provider, error) {
	m, err := e.st.ResolveModel(name)
	if err != nil {
		return store.Model{}, nil, err
	}
	ps, err := e.providersFor(m)
	if err != nil {
		return store.Model{}, nil, err
	}
	return m, ps, nil
}

// providersFor 加载模型绑定的渠道，跳过已删除、已停用、观察期未满或已被标记受限的项。
func (e *Engine) providersFor(m store.Model) ([]store.Provider, error) {
	ids := m.AllProviderIDs()
	out := make([]store.Provider, 0, len(ids))
	var disabled, trialing, restricted []string
	for _, id := range ids {
		p, err := e.st.GetProvider(id)
		if err != nil {
			continue
		}
		if !p.Enabled {
			disabled = append(disabled, p.Name)
			continue
		}
		// 新账号观察期：还没做过上线探测，先进来会把 403 当成正常失败，
		// 既拉高延迟又污染 upstream_stats。
		if WBInTrial(p) {
			trialing = append(trialing, p.Name)
			continue
		}
		// 已被判定账号受限（上游 11140）：重试无意义，直接摘出路由。
		if WBIsRestricted(p) {
			restricted = append(restricted, p.Name)
			continue
		}
		// 4028 渠道风控自动锁定：锁定期内不接流量（到期惰性恢复，渠道保持启用、令牌照常续期）。
		if WBAutoLocked(p) {
			restricted = append(restricted, p.Name+"（4028 风控锁定中）")
			continue
		}
		// 自动禁用：凭据失效 / 额度耗尽等确定性故障，在修好前不参与路由。
		// 巡检探通或面板「恢复」会自动解除，不会永久卡死。
		if AutoDisabled(p) {
			restricted = append(restricted, p.Name+"（已自动禁用，待恢复）")
			continue
		}
		// 同源连坐隔离：账号本身没被封，但同源出口有兄弟被封，先隔离观察，
		// 避免上游照着出口 IP 把整批都封了。隔离期到后自动恢复。
		if e.wbCohortQuarantined(p) {
			restricted = append(restricted, p.Name+"（同源连坐隔离中）")
			continue
		}
		// 风控预警冷却：账号连续软失败被临时摘出「休息」，避免上游把它固化成「该封」的画像。
		if e.antiBan != nil && e.antiBan.inCooldown(p.ID) {
			restricted = append(restricted, p.Name+"（风控预警冷却中）")
			continue
		}
		if e.UsableFilter != nil && !e.UsableFilter(p) {
			// 渠道启用但「不可能调通」（如内置渠道未配密钥），与停用同等对待。
			disabled = append(disabled, p.Name+"（未配置密钥或连通测试未通过）")
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		var reasons []string
		if len(disabled) > 0 {
			reasons = append(reasons, "已停用："+strings.Join(disabled, "、"))
		}
		if len(trialing) > 0 {
			reasons = append(reasons, "观察期未满："+strings.Join(trialing, "、"))
		}
		if len(restricted) > 0 {
			reasons = append(reasons, "账号已被上游限制："+strings.Join(restricted, "、"))
		}
		if len(reasons) > 0 {
			return nil, errors.New("该模型绑定的渠道均不可用（" + strings.Join(reasons, "；") + "）")
		}
		return nil, errors.New("该模型未绑定任何可用渠道，请在「模型」里选择渠道")
	}
	return out, nil
}

// orderProviders 按模型的跨渠道调度策略调整尝试顺序：
// failover（默认）按绑定顺序；round_robin 依次轮转；random 随机打乱。
func (e *Engine) orderProviders(m store.Model, ps []store.Provider) []store.Provider {
	out := append([]store.Provider(nil), ps...)
	if len(out) <= 1 {
		return out
	}
	switch m.Config.RouteStrategy {
	case "random":
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	case "round_robin":
		e.mu.Lock()
		start := e.rrModel[m.ID] % len(out)
		e.rrModel[m.ID]++
		e.mu.Unlock()
		out = append(out[start:], out[:start]...)
	default: // failover
	}
	return out
}

// Target 是一次调用的目标：某个渠道下的某个具体上游模型。
// 一个对外模型可以在同一个渠道里挂多个上游模型，运行时按配置顺序逐个尝试。
type Target struct {
	Provider     store.Provider
	UpstreamName string
	// Weight 是绑定输入上的手动调度权重（ModelInput.Weight），
	// 参与再平衡的有效延迟折算；0 视为 1。
	Weight float64
}

// expandTargets 把模型的输入列表展开成调用目标。
// 同一个渠道可以挂多个上游模型，因此这里以「输入」为主序；
// needInputs 非空时只保留输入模态匹配的目标，例如带图的请求只走视觉模型。
// 纯文本请求额外做「成本优先」稳定排序：多模态聚合模型里，纯文本流量
// 先走纯文本上游（更便宜更快），多模态上游只做兜底——带图/音频请求不受影响。
func (e *Engine) expandTargets(m store.Model, ps []store.Provider, needInputs []string) []Target {
	byID := make(map[int64]store.Provider, len(ps))
	for _, p := range ps {
		byID[p.ID] = p
	}
	all := make([]Target, 0, len(m.Inputs))
	matched := make([]Target, 0, len(m.Inputs))
	for _, in := range m.AllInputs() {
		p, ok := byID[in.ProviderID]
		if !ok {
			continue // 渠道已删除或已停用
		}
		t := Target{Provider: p, UpstreamName: in.UpstreamName, Weight: in.Weight}
		all = append(all, t)
		if inputModalitiesMatch(in, m.Capability, needInputs) {
			matched = append(matched, t)
		}
	}
	if len(needInputs) == 0 {
		return all
	}
	matched = preferTextOnlyTargets(m, matched, needInputs)
	return matched
}

// preferTextOnlyTargets 在纯文本请求时，把「只会吃纯文本」的上游稳定地排到
// 多模态上游前面。每组内部仍保持配置顺序，failover 语义不变：
// 文本上游全挂了，请求依然会落到多模态上游兜底。
func preferTextOnlyTargets(m store.Model, ts []Target, need []string) []Target {
	if len(ts) <= 1 || len(need) != 1 || need[0] != store.ModalityText {
		return ts
	}
	textOnly := make([]Target, 0, len(ts))
	multi := make([]Target, 0, len(ts))
	for _, t := range ts {
		found := false
		for _, in := range m.AllInputs() {
			if in.ProviderID == t.Provider.ID && in.UpstreamName == t.UpstreamName {
				supported, _ := in.Modalities(m.Capability)
				found = len(supported) == 1 && supported[0] == store.ModalityText
				break
			}
		}
		if found {
			textOnly = append(textOnly, t)
		} else {
			multi = append(multi, t)
		}
	}
	if len(textOnly) == 0 || len(multi) == 0 {
		return ts
	}
	return append(textOnly, multi...)
}

// inputModalitiesMatch 判断某个上游输入能否处理本次请求的输入模态。
func inputModalitiesMatch(in store.ModelInput, capability string, need []string) bool {
	if len(need) == 0 {
		return true
	}
	supported, _ := in.Modalities(capability)
	for _, want := range need {
		found := false
		for _, has := range supported {
			if has == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// orderTargets 先按调度策略排序，再按再平衡策略重排，然后按画像把
// 「最近连续失败」的上游稳定地排到队尾（自学习），最后剔除熔断中的渠道；
// 若全部处于熔断状态则忽略熔断，避免出现完全不可用的死局。
//
// 亲和（会话粘性）放在最后：它只是把上次用过的上游提到队首，
// 熔断过滤之后如果那个上游已不可用，就跳过亲和（不改顺序）。
func (e *Engine) orderTargets(m store.Model, ts []Target, aff *affinityEntry) []Target {
	ordered := e.orderTargetList(m, ts)
	// 纯 workbuddy 下游：余额高的账号优先接流量（多账号自然均衡），
	// 再走再平衡与画像降权——两者都能在此基础上继续调整顺序。
	ordered = e.preferRichWorkBuddy(ordered)
	// 再平衡放在熔断过滤之前：健康的渠道先排到前面，再剔除正在冷却的，顺序才符合预期。
	mode, bad, stats := e.balance()
	ordered = rebalanceTargets(ordered, mode, stats, float64(bad))
	// 画像降权：连续失败 >= 3 的上游让路给健康的，但只是排尾不剔除，
	// 与渠道级熔断（硬切断）形成两级容错。
	ordered = e.stats.deprioritize(ordered)
	if filtered := e.filterOpenTargets(ordered); len(filtered) > 0 {
		ordered = filtered
	}
	// 模型级熔断：剔除处于冷却中的「渠道+上游模型」目标，避免反复打挂的坏模型。
	// 若全部被屏蔽则原样返回，避免出现完全不可用的死局。
	if filtered := e.modelBreaker.filter(ordered); len(filtered) > 0 {
		ordered = filtered
	}
	// 亲和放在最后：目标若已被熔断剔除，这里自然找不到，不会强行回退到它。
	return applyAffinity(ordered, aff)
}

// orderTargetList 按模型的调度策略调整目标顺序：
// failover（默认）保持配置顺序；round_robin 依次轮转；random 随机打乱；
// weighted 按各渠道权重展开后轮转，权重高的渠道被选中概率更大。
func (e *Engine) orderTargetList(m store.Model, ts []Target) []Target {
	out := append([]Target(nil), ts...)
	if len(out) <= 1 {
		return out
	}
	switch m.Config.RouteStrategy {
	case "random":
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	case "round_robin":
		e.mu.Lock()
		start := e.rrModel[m.ID] % len(out)
		e.rrModel[m.ID]++
		e.mu.Unlock()
		out = append(out[start:], out[:start]...)
	case "weighted":
		out = expandWeightedTargets(out)
		e.mu.Lock()
		start := e.rrModel[m.ID] % len(out)
		e.rrModel[m.ID]++
		e.mu.Unlock()
		out = append(out[start:], out[:start]...)
	default: // failover
	}
	return out
}

// expandWeightedTargets 按渠道权重把目标重复展开；权重 <=0 视为 1。
// 展开后与 round_robin 配合，即可实现按权重的近似加权调度。
func expandWeightedTargets(ts []Target) []Target {
	total := 0
	for _, t := range ts {
		w := t.Provider.Weight
		if w <= 0 {
			w = 1
		}
		total += w
	}
	out := make([]Target, 0, total)
	for _, t := range ts {
		w := t.Provider.Weight
		if w <= 0 {
			w = 1
		}
		for i := 0; i < w; i++ {
			out = append(out, t)
		}
	}
	return out
}

// filterOpenTargets 过滤掉处于熔断冷却中的渠道所对应的目标。
func (e *Engine) filterOpenTargets(ts []Target) []Target {
	if !e.breaker.enabled() {
		return ts
	}
	out := make([]Target, 0, len(ts))
	for _, t := range ts {
		if e.breaker.allow(t.Provider.ID) {
			out = append(out, t)
		}
	}
	return out
}

// ChatInputModalities 返回一次对话请求实际用到的输入模态。
// 只要任意一条消息带了图片，就必须交给支持读图的上游处理。
func ChatInputModalities(in *ChatInput) []string {
	mods := []string{store.ModalityText}
	if in == nil {
		return mods
	}
	for _, msg := range in.Messages {
		for _, part := range msg.Parts {
			if part.Type == "image" {
				return append(mods, store.ModalityImage)
			}
		}
	}
	return mods
}

// adapterFor 按当前渠道类型选择适配器；视频能力固定走模板适配器。
func (e *Engine) adapterFor(kind, capability string) (Adapter, error) {
	if capability == store.CapChat || capability == store.CapImage || capability == store.CapEmbedding ||
		capability == store.CapSpeech || capability == store.CapTranscription {
		if kind == store.KindTemplate {
			return e.adapters[store.KindTemplate], nil
		}
		a, ok := e.adapters[kind]
		if !ok {
			return nil, errors.New("未知的渠道类型：" + kind)
		}
		return a, nil
	}
	if capability == store.CapVideo {
		return e.adapters[store.KindTemplate], nil
	}
	return nil, ErrUnsupported
}

// reportClientFault 记录一次「请求本身不合法」的失败。
//
// 关键点：不计渠道健康度。此前 400/422 会被当成渠道失败累加连续失败数，
// 几个客户端发错参数就能把一条健康渠道的熔断打开——那是客户端的锅。
// 这里只留一行日志，便于排查「为什么这次没有故障转移」。
func (e *Engine) reportClientFault(p store.Provider, upstream string, err error) {
	log.Printf("[relay] 渠道「%s」/ 上游 %s 判定请求不合法，停止故障转移：%v", p.Name, upstream, err)
}

// Chat 执行一次对话调用：先在渠道内切换入口/密钥，再跨渠道切换。
// 一旦流式内容已经开始下发，则立即停止切换，避免客户端收到重复内容。
// 错误按 DecideRetry 分类：请求本身不合法（400/422）就地收敛，不烧整池渠道。
func (e *Engine) Chat(ctx context.Context, m store.Model, ps []store.Provider, in *ChatInput, emit StreamFunc) (*ChatOutput, store.Provider, error) {
	mergeDefaults(m, in)
	injectSystemPrompt(m.Config.SystemPrompt, in)
	var lastErr error
	var lastProvider store.Provider
	// 收集所有渠道的失败，全部试完（或达到上限）后统一汇总透传。
	col := newAttemptCollector(e.failoverLimit(m))
	targets := e.expandTargets(m, ps, ChatInputModalities(in))
	if len(targets) == 0 {
		return nil, store.Provider{},
			errors.New("该模型没有能处理本次输入模态的上游，请为它添加支持图片输入的模型")
	}
	// 会话亲和：同一段长对话的连续请求尽量落到同一个上游，命中上游的 prompt cache。
	// 只调整首选顺序，失败照样往下切换。
	affKey := affinityKeyFor(in, nil)
	aff := e.affinity.get(affKey, m.ID)
	for _, t := range e.orderTargets(m, targets, aff) {
		// 已达渠道尝试上限：不再发起新渠道，直接用已收集的错误汇总。
		if col.reachedLimit() {
			break
		}
		p := t.Provider
		lastProvider = p
		a, err := e.adapterFor(p.Kind, store.CapChat)
		if err != nil {
			lastErr = err
			e.breaker.report(p.ID, err)
			e.stats.report(p.ID, t.UpstreamName, false, 0, err.Error())
			continue
		}
		if !e.guardAcquire(p) {
			// 同账号并发/速率已到上限：不计健康度，直接 failover 到下一个账号。
			lastProvider = p
			lastErr = errors.New("账号并发/速率超限，已临时跳过（防风控限速）")
			continue
		}
		defer e.guardRelease(p)
		e.guardPace(p)
		cands := e.candidates(p)
		if len(cands) == 0 {
			lastErr = errors.New("渠道「" + p.Name + "」未配置任何入口地址")
			e.breaker.report(p.ID, lastErr)
			e.stats.report(p.ID, t.UpstreamName, false, 0, lastErr.Error())
			continue
		}
		// 同一个渠道里可能挂了多个上游模型，这里用当前目标自己的上游名。
		mu := m
		mu.UpstreamName = t.UpstreamName
		var providerErr error
		attemptStart := time.Now()
		for _, up := range cands {
			emitted := false
			rf := in.ResponseFormat
			structured := rf != nil && rf.StructuredKind() != ""
			schemaKey := fmt.Sprintf("%d|%s", p.ID, t.UpstreamName)

			// 结构化输出：先决定按原生发，还是直接走降级。协议本身不会把
			// response_format 发给上游、或已探明该上游不支持时，首发就降级，
			// 省掉一次注定失败的完整调用。
			callIn := in
			if structured && !in.StructuredDegraded &&
				(!NativeSchemaCandidate(p.Kind) || IsSchemaUnsupported(&e.schemaUnsupported, schemaKey)) {
				callIn = in.CloneForStructuredFallback(rf)
			}

			var wrapped StreamFunc
			var buf *structuredBuffer
			if emit != nil {
				if structured {
					// 结构化输出全文校验前不下发任何增量：一旦发了就没法降级重发。
					buf = &structuredBuffer{}
				}
				wrapped = func(d StreamDelta) error {
					if buf != nil {
						buf.add(d)
						return nil
					}
					emitted = true
					return emit(d)
				}
			}
			cctx, cancel := callCtx(ctx, up)
			out, err := a.Chat(cctx, up, mu, callIn, wrapped)
			cancel()

			// 上游明确不认 response_format：就地剥离参数重发，别换渠道——
			// 换过去大概率还是不认，白耗一个账号。
			if err != nil && structured && !callIn.StructuredDegraded && IsResponseFormatRejected(err) {
				e.schemaUnsupported.Store(schemaKey, time.Now())
				retryIn := in.CloneForStructuredFallback(rf)
				rctx, rcancel := callCtx(ctx, up)
				out, err = a.Chat(rctx, up, mu, retryIn, nil)
				rcancel()
				if err == nil {
					callIn = retryIn
				}
			}

			if err == nil {
				if structured {
					fixed, ok := NormalizeStructured(rf, out.Content)
					if !ok && !callIn.StructuredDegraded {
						// 上游静默忽略了 response_format（不报错、直接吐自然语言）：
						// 结果校验是唯一能发现它的手段。降级重发一次再校验。
						e.schemaUnsupported.Store(schemaKey, time.Now())
						retryIn := in.CloneForStructuredFallback(rf)
						rctx, rcancel := callCtx(ctx, up)
						dOut, dErr := a.Chat(rctx, up, mu, retryIn, nil)
						rcancel()
						if dErr == nil {
							if fixed2, ok2 := NormalizeStructured(rf, dOut.Content); ok2 {
								dOut.Content = fixed2
								out, fixed, ok = dOut, fixed2, true
							}
						}
					}
					if ok {
						out.Content = fixed
					} else {
						// 降级也失败：尽力而为，原样返回，不硬失败（客户端至少还有内容）。
						log.Printf("WARN: [structured] 上游 %s 未能产出符合 response_format 的输出，已原样返回", t.UpstreamName)
					}
					if buf != nil {
						if rerr := buf.replay(out, emit); rerr != nil {
							return nil, up.Provider, rerr
						}
						emitted = true
					}
				}
				e.breaker.report(p.ID, nil)
				e.guardNoteOutcome(p, true)
				e.keys.report(p.ID, up.APIKey, nil)
				e.stats.report(p.ID, t.UpstreamName, true, time.Since(attemptStart).Milliseconds(), "")
				out.UpstreamName = t.UpstreamName // 回填实际命中的上游，供调试台展示路由结果
				// 记下这次用上的上游，下一轮同会话优先选它。
				e.affinity.put(affKey, m.ID, p.ID, t.UpstreamName)
				return out, up.Provider, nil
			}
			providerErr = err
			lastErr = err
			// 非标准错误（如 HTTP 200 里的 SSE error 帧）通知 Agent 故障自愈。
			// 只读旁路，不影响本次故障转移；api 层会按渠道防抖去重。
			e.notifyAnomaly(p, m.Name, t.UpstreamName, err)
			// 密钥级健康：401/额度耗尽/限流中的密钥单独冷却，不牵连同渠道其他密钥。
			e.keys.report(p.ID, up.APIKey, err)
			if emitted {
				// 流式内容已下发，换渠道会让客户端收到重复内容——只能就地报错。
				return nil, up.Provider, err
			}
			if ctx != nil && ctx.Err() != nil {
				return nil, up.Provider, err
			}
			// 400/422 请求不合法同样记一条，然后照常换渠道（本次策略：遍历所有渠道
			// 后再报错）。不计渠道健康度的既有语义仍保留在 reportClientFault 里。
			if DecideRetry(err) == RetryStop {
				e.reportClientFault(p, t.UpstreamName, err)
			}
		}
		// 本渠道所有入口/密钥都失败：记入汇总，继续下一个渠道。
		col.add(p, t.UpstreamName, providerErr)
		e.breaker.report(p.ID, providerErr)
		// 上游判定账号受限（11140）时立刻摘出路由：重试只会继续撞 403。
		e.markRestrictedIfNeeded(p, providerErr)
		// 确定性坏掉（凭据失效/额度耗尽）的渠道直接摘出路由，等巡检或人工恢复。
		e.markAutoDisabledIfNeeded(p, providerErr)
		// 模型级熔断：若该 (渠道, 上游) 报了「模型不可用」硬错误（5xx/11102/传输层），
		// 在冷却期内跳过它，让故障转移去打其他上游；非硬错误不计数。
		e.reportModelBreak(p, t.UpstreamName, providerErr)
		e.stats.report(p.ID, t.UpstreamName, false, time.Since(attemptStart).Milliseconds(), errText(providerErr))
	}
	return nil, lastProvider, col.wrap(lastErr)
}

// ChatTarget 对模型指定的单个上游（按渠道 ID 匹配）发起一次最小 chat 调用。
// 专供面板「指定上游测试」：跳过调度与故障转移，不碰熔断与画像（探针不该
// 影响路由健康度），同一渠道的多个入口逐个尝试直到成功。
// providerID 不在模型绑定的上游里时报错，不兜底到其他渠道。
func (e *Engine) ChatTarget(ctx context.Context, m store.Model, ps []store.Provider, providerID int64, in *ChatInput) (*ChatOutput, store.Provider, error) {
	mergeDefaults(m, in)
	injectSystemPrompt(m.Config.SystemPrompt, in)
	var target Target
	found := false
	for _, t := range e.expandTargets(m, ps, ChatInputModalities(in)) {
		if t.Provider.ID == providerID {
			target = t
			found = true
			break
		}
	}
	if !found {
		return nil, store.Provider{}, errors.New("该模型未绑定此上游渠道")
	}
	p := target.Provider
	a, err := e.adapterFor(p.Kind, store.CapChat)
	if err != nil {
		return nil, p, err
	}
	cands := e.candidates(p)
	if len(cands) == 0 {
		return nil, p, errors.New("渠道「" + p.Name + "」未配置任何入口地址")
	}
	mu := m
	mu.UpstreamName = target.UpstreamName
	var lastErr error
	for _, up := range cands {
		cctx, cancel := callCtx(ctx, up)
		out, err := a.Chat(cctx, up, mu, in, nil)
		cancel()
		if err == nil {
			out.UpstreamName = target.UpstreamName
			return out, up.Provider, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("测试请求失败")
	}
	return nil, p, lastErr
}

// Image 执行一次图片生成调用，失败时在渠道与入口之间自动切换。
func (e *Engine) Image(ctx context.Context, m store.Model, ps []store.Provider, in *ImageInput) (*ImageOutput, store.Provider, error) {
	mergeImageDefaults(m, in)
	// 带参考图时要求上游支持图片输入（图生图 / 多图合成）。
	need := []string{store.ModalityText}
	if len(in.Images) > 0 {
		need = append(need, store.ModalityImage)
	}
	targets := e.expandTargets(m, ps, need)
	if len(targets) == 0 {
		return nil, store.Provider{},
			errors.New("该模型没有能处理本次输入的上游，请为它添加支持参考图输入的模型")
	}
	var lastErr error
	var lastProvider store.Provider
	col := newAttemptCollector(e.failoverLimit(m))
	// 图片生成没有「多轮对话上下文」的概念，不做会话亲和。
	for _, t := range e.orderTargets(m, targets, nil) {
		if col.reachedLimit() {
			break
		}
		p := t.Provider
		lastProvider = p
		a, err := e.adapterFor(p.Kind, store.CapImage)
		if err != nil {
			lastErr = err
			e.breaker.report(p.ID, err)
			e.stats.report(p.ID, t.UpstreamName, false, 0, err.Error())
			continue
		}
		if !e.guardAcquire(p) {
			// 同账号并发/速率已到上限：不计健康度，直接 failover 到下一个账号。
			lastProvider = p
			lastErr = errors.New("账号并发/速率超限，已临时跳过（防风控限速）")
			continue
		}
		defer e.guardRelease(p)
		e.guardPace(p)
		cands := e.candidates(p)
		if len(cands) == 0 {
			lastErr = errors.New("渠道「" + p.Name + "」未配置任何入口地址")
			e.breaker.report(p.ID, lastErr)
			e.stats.report(p.ID, t.UpstreamName, false, 0, lastErr.Error())
			continue
		}
		mu := m
		mu.UpstreamName = t.UpstreamName
		var providerErr error
		attemptStart := time.Now()
		for _, up := range cands {
			cctx, cancel := callCtx(ctx, up)
			out, err := a.Image(cctx, up, mu, in)
			cancel()
			if err == nil {
				e.breaker.report(p.ID, nil)
				e.guardNoteOutcome(p, true)
				e.keys.report(p.ID, up.APIKey, nil)
				e.stats.report(p.ID, t.UpstreamName, true, time.Since(attemptStart).Milliseconds(), "")
				return out, up.Provider, nil
			}
			providerErr = err
			lastErr = err
			e.keys.report(p.ID, up.APIKey, err)
			if ctx != nil && ctx.Err() != nil {
				return nil, up.Provider, err
			}
			if DecideRetry(err) == RetryStop {
				e.reportClientFault(p, t.UpstreamName, err)
			}
		}
		col.add(p, t.UpstreamName, providerErr)
		e.breaker.report(p.ID, providerErr)
		// 上游判定账号受限（11140）时立刻摘出路由：重试只会继续撞 403。
		e.markRestrictedIfNeeded(p, providerErr)
		// 确定性坏掉（凭据失效/额度耗尽）的渠道直接摘出路由，等巡检或人工恢复。
		e.markAutoDisabledIfNeeded(p, providerErr)
		// 模型级熔断：若该 (渠道, 上游) 报了「模型不可用」硬错误（5xx/11102/传输层），
		// 在冷却期内跳过它，让故障转移去打其他上游；非硬错误不计数。
		e.reportModelBreak(p, t.UpstreamName, providerErr)
		e.stats.report(p.ID, t.UpstreamName, false, time.Since(attemptStart).Milliseconds(), errText(providerErr))
	}
	return nil, lastProvider, col.wrap(lastErr)
}

// Embedding 执行一次向量化调用，失败时在渠道与入口之间自动切换。
func (e *Engine) Embedding(ctx context.Context, m store.Model, ps []store.Provider, in *EmbeddingInput) (*EmbeddingOutput, store.Provider, error) {
	var lastErr error
	var lastProvider store.Provider
	col := newAttemptCollector(e.failoverLimit(m))
	for _, t := range e.orderTargets(m, e.expandTargets(m, ps, nil), nil) {
		if col.reachedLimit() {
			break
		}
		p := t.Provider
		lastProvider = p
		a, err := e.adapterFor(p.Kind, store.CapEmbedding)
		if err != nil {
			lastErr = err
			e.breaker.report(p.ID, err)
			e.stats.report(p.ID, t.UpstreamName, false, 0, err.Error())
			continue
		}
		if !e.guardAcquire(p) {
			// 同账号并发/速率已到上限：不计健康度，直接 failover 到下一个账号。
			lastProvider = p
			lastErr = errors.New("账号并发/速率超限，已临时跳过（防风控限速）")
			continue
		}
		defer e.guardRelease(p)
		e.guardPace(p)
		cands := e.candidates(p)
		if len(cands) == 0 {
			lastErr = errors.New("渠道「" + p.Name + "」未配置任何入口地址")
			e.breaker.report(p.ID, lastErr)
			e.stats.report(p.ID, t.UpstreamName, false, 0, lastErr.Error())
			continue
		}
		mu := m
		mu.UpstreamName = t.UpstreamName
		var providerErr error
		attemptStart := time.Now()
		for _, up := range cands {
			cctx, cancel := callCtx(ctx, up)
			out, err := a.Embedding(cctx, up, mu, in)
			cancel()
			if err == nil {
				e.breaker.report(p.ID, nil)
				e.guardNoteOutcome(p, true)
				e.keys.report(p.ID, up.APIKey, nil)
				e.stats.report(p.ID, t.UpstreamName, true, time.Since(attemptStart).Milliseconds(), "")
				return out, up.Provider, nil
			}
			providerErr = err
			lastErr = err
			e.keys.report(p.ID, up.APIKey, err)
			if ctx != nil && ctx.Err() != nil {
				return nil, up.Provider, err
			}
			if DecideRetry(err) == RetryStop {
				e.reportClientFault(p, t.UpstreamName, err)
			}
		}
		col.add(p, t.UpstreamName, providerErr)
		e.breaker.report(p.ID, providerErr)
		// 上游判定账号受限（11140）时立刻摘出路由：重试只会继续撞 403。
		e.markRestrictedIfNeeded(p, providerErr)
		// 确定性坏掉（凭据失效/额度耗尽）的渠道直接摘出路由，等巡检或人工恢复。
		e.markAutoDisabledIfNeeded(p, providerErr)
		// 模型级熔断：若该 (渠道, 上游) 报了「模型不可用」硬错误（5xx/11102/传输层），
		// 在冷却期内跳过它，让故障转移去打其他上游；非硬错误不计数。
		e.reportModelBreak(p, t.UpstreamName, providerErr)
		e.stats.report(p.ID, t.UpstreamName, false, time.Since(attemptStart).Milliseconds(), errText(providerErr))
	}
	return nil, lastProvider, col.wrap(lastErr)
}

// runAudio 是语音类能力的通用故障转移循环：渠道 → 入口 → 密钥逐层尝试，并复用渠道级熔断。
func runAudio[T any](e *Engine, ctx context.Context, m store.Model, ps []store.Provider, capability string,
	call func(ctx context.Context, a Adapter, up Upstream, mu store.Model) (T, error)) (T, store.Provider, error) {
	var zero T
	var lastErr error
	var lastProvider store.Provider
	col := newAttemptCollector(e.failoverLimit(m))
	for _, t := range e.orderTargets(m, e.expandTargets(m, ps, nil), nil) {
		if col.reachedLimit() {
			break
		}
		p := t.Provider
		lastProvider = p
		a, err := e.adapterFor(p.Kind, capability)
		if err != nil {
			lastErr = err
			e.breaker.report(p.ID, err)
			e.stats.report(p.ID, t.UpstreamName, false, 0, err.Error())
			continue
		}
		if !e.guardAcquire(p) {
			// 同账号并发/速率已到上限：不计健康度，直接 failover 到下一个账号。
			lastProvider = p
			lastErr = errors.New("账号并发/速率超限，已临时跳过（防风控限速）")
			continue
		}
		defer e.guardRelease(p)
		e.guardPace(p)
		cands := e.candidates(p)
		if len(cands) == 0 {
			lastErr = errors.New("渠道「" + p.Name + "」未配置任何入口地址")
			e.breaker.report(p.ID, lastErr)
			e.stats.report(p.ID, t.UpstreamName, false, 0, lastErr.Error())
			continue
		}
		mu := m
		mu.UpstreamName = t.UpstreamName
		var providerErr error
		attemptStart := time.Now()
		for _, up := range cands {
			cctx, cancel := callCtx(ctx, up)
			out, err := call(cctx, a, up, mu)
			cancel()
			if err == nil {
				e.breaker.report(p.ID, nil)
				e.guardNoteOutcome(p, true)
				e.keys.report(p.ID, up.APIKey, nil)
				e.stats.report(p.ID, t.UpstreamName, true, time.Since(attemptStart).Milliseconds(), "")
				return out, up.Provider, nil
			}
			providerErr = err
			lastErr = err
			e.keys.report(p.ID, up.APIKey, err)
			if ctx != nil && ctx.Err() != nil {
				return zero, up.Provider, err
			}
			if DecideRetry(err) == RetryStop {
				e.reportClientFault(p, t.UpstreamName, err)
			}
		}
		col.add(p, t.UpstreamName, providerErr)
		e.breaker.report(p.ID, providerErr)
		// 上游判定账号受限（11140）时立刻摘出路由：重试只会继续撞 403。
		e.markRestrictedIfNeeded(p, providerErr)
		// 确定性坏掉（凭据失效/额度耗尽）的渠道直接摘出路由，等巡检或人工恢复。
		e.markAutoDisabledIfNeeded(p, providerErr)
		// 模型级熔断：若该 (渠道, 上游) 报了「模型不可用」硬错误（5xx/11102/传输层），
		// 在冷却期内跳过它，让故障转移去打其他上游；非硬错误不计数。
		e.reportModelBreak(p, t.UpstreamName, providerErr)
		e.stats.report(p.ID, t.UpstreamName, false, time.Since(attemptStart).Milliseconds(), errText(providerErr))
	}
	return zero, lastProvider, col.wrap(lastErr)
}

// Speech 执行一次语音合成调用，失败时在渠道与入口之间自动切换。
// 返回的音频流由调用方负责关闭。
func (e *Engine) Speech(ctx context.Context, m store.Model, ps []store.Provider, in *SpeechInput) (*SpeechOutput, store.Provider, error) {
	mergeSpeechDefaults(m, in)
	return runAudio(e, ctx, m, ps, store.CapSpeech,
		func(c context.Context, a Adapter, up Upstream, mu store.Model) (*SpeechOutput, error) {
			return a.Speech(c, up, mu, in)
		})
}

// Transcription 执行一次语音识别调用，失败时在渠道与入口之间自动切换。
func (e *Engine) Transcription(ctx context.Context, m store.Model, ps []store.Provider, in *TranscriptionInput) (*TranscriptionOutput, store.Provider, error) {
	return runAudio(e, ctx, m, ps, store.CapTranscription,
		func(c context.Context, a Adapter, up Upstream, mu store.Model) (*TranscriptionOutput, error) {
			return a.Transcription(c, up, mu, in)
		})
}

// mergeDefaults 把模型配置里的默认参数补进请求（不覆盖用户显式传入的值）。
func mergeDefaults(m store.Model, in *ChatInput) {
	for k, v := range m.Config.Defaults {
		if _, exists := in.Options[k]; !exists {
			in.Options[k] = v
		}
	}
}

func mergeImageDefaults(m store.Model, in *ImageInput) {
	if in.Options == nil {
		in.Options = map[string]any{}
	}
	for k, v := range m.Config.Defaults {
		if _, exists := in.Options[k]; !exists {
			in.Options[k] = v
		}
	}
	if in.Size == "" {
		if s, ok := in.Options["size"].(string); ok {
			in.Size = s
		}
	}
	if in.N == 0 {
		if n, ok := in.Options["n"].(float64); ok {
			in.N = int(n)
		}
	}
}

// mergeSpeechDefaults 把模型默认参数补进语音请求：
// 音色、语速、音频格式这类参数很适合配在模型上，调用方就不用每次传。
func mergeSpeechDefaults(m store.Model, in *SpeechInput) {
	if in.Options == nil {
		in.Options = map[string]any{}
	}
	for k, v := range m.Config.Defaults {
		if _, exists := in.Options[k]; !exists {
			in.Options[k] = v
		}
	}
	if in.Voice == "" {
		if s, ok := in.Options["voice"].(string); ok {
			in.Voice = s
		}
	}
	if in.Format == "" {
		if s, ok := in.Options["response_format"].(string); ok {
			in.Format = s
		}
	}
}

// HTTPClient 暴露底层客户端，供连通性测试等场景使用。
func (e *Engine) HTTPClient(p store.Provider) *http.Client { return e.clientFor(p) }

// Upstreams 暴露候选列表，供面板做连通性测试。
func (e *Engine) Upstreams(p store.Provider) []Upstream { return e.candidates(p) }
