package relay

// ---------- 会话亲和（粘性路由）----------
//
// 目的：一轮带上下文的长对话，后续请求尽量落到**同一个上游**，
// 让上游的 prompt cache 能命中，省下重复输出的 token。
//
// 为什么需要：现有多上游调度策略（round_robin / random / weighted）
// 是「每次请求重新掷骰子」的语义——同一个会话的第 1 轮和第 2 轮
// 可能打到不同上游，上游侧的前缀缓存就全部失效，每轮都要重新输出全量上下文。
//
// 选路优先级（越高越优先）：
//  1. 客户端显式指定的会话键（请求头 / 请求体）
//  2. 请求内容算出的指纹（同一段对话的续问会算出同一个指纹）
//  3. 没有会话键 → 不做亲和，走原策略
//
// 关键约束：
//   - 只在**多上游**场景生效。单上游没得选。
//   - 亲和只把上次用过的上游「提到队首」，不改变其余顺序，
//     所以失败切换（failover）语义完全保留：首选挂了照样切下一个。
//   - 亲和目标不可用（熔断/被剔除）时自动跳过，不强行回退到它。
//   - 指纹只取「消息内容 + 角色」的哈希，**不含密钥、不含个人信息**，
//     且只在本进程内存里用，不落库。

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// 亲和会话键的请求头。按优先级从高到低。
// 前两个是 OpenAI / Anthropic 生态里用于标识一次会话的常见头。
var affinityHeaderNames = []string{
	"X-Session-ID",
	"X-Conversation-ID",
	"X-Conversation-Key",
	"X-Affinity-Key",
	"X-Prompt-Cache-Key",
}

// 请求体里可能带会话键的字段名。
var affinityBodyKeys = []string{
	"prompt_cache_key",
	"conversation_id",
	"session_id",
	"affinity_key",
}

// affinityTTL 是一个亲和关系的最长有效期。
// 超过这个时间没再用就忘掉，避免 map 无限增长，也避免几天前的对话
// 突然又被绑回某个上游。
const affinityTTL = 2 * time.Hour

// affinityMaxEntries 是亲和表的最大条目数。
// 超了按「最久未使用」淘汰，防止长期运行内存缓慢增长。
const affinityMaxEntries = 4096

// affinityEntry 是一条亲和记录。
type affinityEntry struct {
	// key 是会话键（客户端给的或算出来的指纹）。
	key string
	// modelID 是模型 ID：亲和只在同一个模型内成立。
	modelID int64
	// providerID 是上次用上的渠道。
	providerID int64
	// upstreamName 是上次用上的上游模型名。
	// 同一个渠道下可能挂多个上游模型，光记渠道不够精确。
	upstreamName string
	// lastUsed 是最后使用时间，用于 TTL 淘汰。
	lastUsed time.Time
}

// affinityTable 保存会话到上游的亲和关系。
type affinityTable struct {
	mu      sync.Mutex
	entries map[string]*affinityEntry
	// order 记录 key 的访问顺序（最久未用在前），用于容量淘汰。
	// 用切片而非链表：访问量不大，简单实现即可。
	order []string
}

func newAffinityTable() *affinityTable {
	return &affinityTable{entries: make(map[string]*affinityEntry)}
}

// get 查一条亲和记录；过期或不存在返回 nil。
func (t *affinityTable) get(key string, modelID int64) *affinityEntry {
	if t == nil || key == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		return nil
	}
	if time.Since(e.lastUsed) > affinityTTL {
		t.removeLocked(key)
		return nil
	}
	if e.modelID != modelID {
		return nil
	}
	e.lastUsed = time.Now()
	return e
}

// put 记录一条亲和关系。
func (t *affinityTable) put(key string, modelID, providerID int64, upstreamName string) {
	if t == nil || key == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[key]; ok {
		e.providerID = providerID
		e.upstreamName = upstreamName
		e.modelID = modelID
		e.lastUsed = time.Now()
		return
	}
	t.entries[key] = &affinityEntry{
		key: key, modelID: modelID,
		providerID: providerID, upstreamName: upstreamName,
		lastUsed: time.Now(),
	}
	t.order = append(t.order, key)
	t.evictLocked()
}

// removeLocked 删掉一条记录并从 order 里移除。调用方必须已持锁。
func (t *affinityTable) removeLocked(key string) {
	delete(t.entries, key)
	for i, k := range t.order {
		if k == key {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
}

// evictLocked 在超过容量上限时淘汰最久未用的记录。调用方必须已持锁。
func (t *affinityTable) evictLocked() {
	for len(t.entries) > affinityMaxEntries && len(t.order) > 0 {
		oldest := t.order[0]
		t.order = t.order[1:]
		delete(t.entries, oldest)
	}
}

// size 返回当前条目数（测试用）。
func (t *affinityTable) size() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// AffinityKeyFromRequest 从 HTTP 请求里提取会话亲和键（api 层入口）。
//
// 客户端显式给了会话键（请求头或请求体字段）就用它；
// 否则留空，由引擎按对话内容算指纹（见 affinityKeyFor）。
// 这里刻意不算指纹——指纹需要归一化后的消息列表，而 api 层此时还没解析。
func AffinityKeyFromRequest(raw map[string]any, headers map[string][]string) string {
	if len(headers) > 0 {
		hdr := make(map[string]string, len(headers))
		for k, v := range headers {
			if len(v) > 0 {
				hdr[k] = v[0]
			}
		}
		for _, h := range affinityHeaderNames {
			if v := strings.TrimSpace(hdr[h]); v != "" {
				return "h:" + h + ":" + v
			}
		}
	}
	if raw != nil {
		for _, k := range affinityBodyKeys {
			if v, ok := raw[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return "b:" + k + ":" + strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

// affinityKeyFor 从请求里提取会话键。
//
// 优先用客户端显式给的（请求头 → 请求体字段），没有就用内容指纹。
// 内容指纹取「前若干条消息的角色 + 内容」的哈希：
// 同一段对话的续问，前缀消息完全一致，因此指纹一致；
// 不同对话的指纹几乎不可能碰撞（sha256）。
//
// 只在对话够长时才用指纹：短对话（一问一答）本来也没什么缓存可命中，
// 反而会增加无谓的绑定。
func affinityKeyFor(in *ChatInput, headers map[string]string) string {
	if in == nil {
		return ""
	}
	// 客户端已经指定了会话键（api 层填好的），直接用。
	if in.AffinityKey != "" {
		return in.AffinityKey
	}
	// 1) 请求头
	for _, h := range affinityHeaderNames {
		if v := strings.TrimSpace(headers[h]); v != "" {
			return "h:" + h + ":" + v
		}
	}
	// 2) 请求体字段
	if in.Raw != nil {
		for _, k := range affinityBodyKeys {
			if v, ok := in.Raw[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return "b:" + k + ":" + strings.TrimSpace(s)
				}
			}
		}
	}
	// 3) 内容指纹（仅长对话）
	return contentFingerprint(in)
}

// contentFingerprint 用消息内容算会话指纹。
//
// 只在消息数达到阈值时返回非空——太短的对话不值得绑定。
//
// 关键：哈希**固定条数**的头部消息（fingerprintHeadMessages 条），
// 且**不包含消息总数**。
//
// 为什么不能哈希「前 N 条（不足则全部）」：那样对话从 4 条长到 6 条时，
// 参与哈希的消息数变了，键就变了——亲和恰好在最需要缓存的长对话上永远命不中。
// 固定条数则天然稳定：对话再长，头部那几条也不变。
//
// 为什么只取固定的头部而不是全部：全部消息每轮都在变，键也每轮都在变。
// 头部是「这段对话的起点」，用它做身份标识最稳定。
//
// 代价：开头相同的不同对话会撞键（都绑到同一个上游）。
// 这只是负载分布上的轻微倾斜，不影响正确性；而键不稳定是致命的。
// 客户端显式提供会话键（X-Session-ID / prompt_cache_key）时不会有这个问题。
func contentFingerprint(in *ChatInput) string {
	const minMessagesForFingerprint = 4
	if len(in.Messages) < minMessagesForFingerprint {
		return ""
	}
	// 固定条数：system + 第一轮用户输入，通常已经能唯一标识一段对话。
	const fingerprintHeadMessages = 2
	sum := sha256.New()
	for i := 0; i < fingerprintHeadMessages && i < len(in.Messages); i++ {
		m := in.Messages[i]
		sum.Write([]byte(m.Role))
		sum.Write([]byte{0})
		sum.Write([]byte(m.Content))
		sum.Write([]byte{0})
	}
	return "f:" + hex.EncodeToString(sum.Sum(nil)[:16])
}

// applyAffinity 把上次用过的上游提到队首。
//
// 只调整顺序，不删元素：首选失败时仍会依次尝试后面的上游，
// failover 语义完整保留。
//
// 找不到匹配的亲和目标时原样返回。
func applyAffinity(ordered []Target, e *affinityEntry) []Target {
	if e == nil || len(ordered) <= 1 {
		return ordered
	}
	idx := -1
	for i, t := range ordered {
		if t.Provider.ID == e.providerID && t.UpstreamName == e.upstreamName {
			idx = i
			break
		}
	}
	if idx <= 0 {
		// idx == 0 本来就在队首；idx < 0 说明目标已不可用（被熔断剔除等），跳过亲和。
		return ordered
	}
	out := make([]Target, 0, len(ordered))
	out = append(out, ordered[idx])
	out = append(out, ordered[:idx]...)
	out = append(out, ordered[idx+1:]...)
	return out
}

// affinityTargetsOf 从亲和表里查这个模型的上次上游。
func (e *Engine) affinityTargetsOf(m store.Model, ts []Target, key string) *affinityEntry {
	if key == "" || len(ts) <= 1 {
		return nil
	}
	return e.affinity.get(key, m.ID)
}

// recordAffinity 记下这次实际用上的上游，供下一轮复用。
func (e *Engine) recordAffinity(key string, m store.Model, t Target) {
	if key == "" {
		return
	}
	e.affinity.put(key, m.ID, t.Provider.ID, t.UpstreamName)
}

// affinityKeys 返回当前亲和表的所有键（调试用）。
func (e *Engine) affinityKeys() []string {
	if e.affinity == nil {
		return nil
	}
	e.affinity.mu.Lock()
	defer e.affinity.mu.Unlock()
	out := make([]string, 0, len(e.affinity.entries))
	for k := range e.affinity.entries {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
