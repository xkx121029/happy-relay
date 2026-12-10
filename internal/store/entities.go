package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// ---------- 渠道（上游） ----------

// 渠道类型：决定使用哪个协议适配器。
const (
	KindOpenAI    = "openai"    // OpenAI 兼容（/v1/chat/completions 等）
	KindZhipu     = "zhipu"     // 智谱 GLM（/api/paas/v4，协议与 OpenAI 一致）
	KindGemini    = "gemini"    // Google Gemini 原生 generateContent
	KindAnthropic = "anthropic" // Anthropic Claude 原生 Messages
	KindTemplate  = "template"  // 模板驱动，可接任意 HTTP 上游
	// KindWorkBuddy 是 WorkBuddy / CodeBuddy 多账号反代渠道：协议与 OpenAI 兼容
	// （上游通常由 workbuddy2api 之类的网关把多个账号聚合成单一 /v1 接口），
	// 因此直接复用 OpenAIAdapter；「多账号」由上游网关聚合，或在本项目里把多个
	// workbuddy2api 入口作为同一渠道的多个 BaseURL（配合策略做负载均衡/故障转移）。
	KindWorkBuddy = "workbuddy"
	// KindTrae 是 TRAE / TraeWork 的纯签到账号：不进路由、不反代调用，
	// 只负责每日自动签到领积分（token/device_id 由用户手动粘贴，
	// 中转站跑在 NAS 上读不到桌面 app 的本地登录态）。
	KindTrae = "trae"
	// KindAutoClaw 是智谱 AutoGLM 客户端的账号型反代渠道：手机号 + 短信验证码登录，
	// 令牌（access/refresh）存渠道 Meta，由本站代管续期后直连客户端反代端点。
	// 协议与 OpenAI 兼容，签名头由 relay.AutoClawAdapter 注入。
	KindAutoClaw = "autoclaw"
	// KindAccount 是「账号类办公客户端 12 家上游」的统一入口，具体走哪家由
	// Meta["account_channel"] 决定（autoclaw / dumate / raccoon / codearts / qoder …）。
	KindAccount = "account"
)

// Provider 是一个上游服务商，可挂多个入口地址与多个密钥。
type Provider struct {
	ID            int64             `json:"id"`
	Name          string            `json:"name"`
	Kind          string            `json:"kind"`
	BaseURLs      []string          `json:"base_urls"`
	APIKeys       []string          `json:"api_keys"`
	Headers       map[string]string `json:"headers"`
	Strategy      string            `json:"strategy"` // round_robin | random | failover | weighted
	TimeoutSec    int               `json:"timeout_sec"`
	Weight        int               `json:"weight"` // 加权负载均衡权重，<=0 视为 1
	Enabled       bool              `json:"enabled"`
	Remark        string            `json:"remark"`
	NoVersionPath bool              `json:"no_version_path"`
	// ModelsPath 是模型目录的相对路径（如 /api/web/llm/v2/model_catalog）。
	// 留空表示按协议默认（<base>/models）。很多逆向出来的上游目录不在 /v1/models，
	// 靠这个字段指过去，探测才能拉到真实模型列表。
	// 实现上存进 Meta["models_path"]，不单独建列（改表要迁移，这里没必要）。
	ModelsPath string `json:"models_path,omitempty"`
	// AccountChannel 是 kind=account 时走哪家上游（autoclaw / dumate / qoder …）。
	// 与 ModelsPath 一样存进 Meta["account_channel"]，不单独建列。
	AccountChannel string `json:"account_channel,omitempty"`
	// ForwardProxyID 把本渠道绑定到一条「中继自托管前向代理」（proxies 表）。
	// 绑定后引擎自动把出口改写成 https://<中继>/p/<slug> 并注入 X-Proxy-Key，
	// 密钥留服务端、不暴露给前端。0 表示不绑定。
	ForwardProxyID int64  `json:"forward_proxy_id,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`

	ModelCount int `json:"model_count,omitempty"`

	// Meta 是渠道的私有元数据（如 workbuddy 的 OAuth 令牌），含敏感信息，
	// 绝不序列化到前端 JSON（json:"-"），只在服务端读写。
	Meta map[string]string `json:"-"`

	// WBAuth 是派生给前端的 workbuddy 授权状态（不含令牌），由 scanProvider 填充。
	WBAuth *WBAccountInfo `json:"wb_auth,omitempty"`

	// AutoBan 是派生给前端的「自动禁用」摘要（凭据失效/额度耗尽），
	// 由 scanProvider 从 Meta 派生；nil 表示未被自动禁用。
	AutoBan *AutoBanInfo `json:"auto_ban,omitempty"`
}

// AutoBanInfo 是渠道自动禁用的对外摘要，不含任何密钥或上游原文。
type AutoBanInfo struct {
	Since  string `json:"since"`  // RFC3339，自动禁用时间
	Reason string `json:"reason"` // 人话原因
	Kind   string `json:"kind"`   // auth（凭据失效）| quota（额度耗尽）
}

// WBAccountInfo 是 workbuddy 渠道派生给面板展示的授权摘要（不含任何令牌）。
type WBAccountInfo struct {
	Authorized bool   `json:"authorized"`           // 是否已拿到 access_token
	LoggingIn  bool   `json:"logging_in,omitempty"` // 是否有等待轮询的登录 state
	Realm      string `json:"realm,omitempty"`      // cn | global
	Nickname   string `json:"nickname,omitempty"`
	UID        string `json:"uid,omitempty"`
	Domain     string `json:"domain,omitempty"`
	// LastCheckin 是最近一次每日签到成功的日期（YYYY-MM-DD，北京时区），空 = 从未签到。
	LastCheckin string `json:"last_checkin,omitempty"`

	// TrialUntil 是观察期截止时间（RFC3339）；InTrial 为 true 时该渠道不参与生产路由。
	TrialUntil string `json:"trial_until,omitempty"`
	InTrial    bool   `json:"in_trial,omitempty"`
	// RestrictedAt / RestrictedReason 表示上游已判定该账号受限（403 code=11140），
	// 渠道启用但会被路由摘出，等人工换号或清除标记。
	RestrictedAt     string `json:"restricted_at,omitempty"`
	RestrictedReason string `json:"restricted_reason,omitempty"`
	// VerifiedAt 是最近一次上线探测通过的时间。
	VerifiedAt string `json:"verified_at,omitempty"`
	// AuthInvalid 表示上游已判定 refresh token 作废（invalid_grant: revoked）：
	// 本地凭据再怎么刷也救不回来，只能重新走网页 CLI 授权。面板必须显著标出来，
	// 否则号会一直挂在路由里静默失败。
	AuthInvalid       bool   `json:"auth_invalid,omitempty"`
	AuthInvalidAt     string `json:"auth_invalid_at,omitempty"`
	AuthInvalidReason string `json:"auth_invalid_reason,omitempty"`
	// Proxy 是该渠道的出口代理（脱敏展示，只回显主机与端口之外的部分不暴露口令）。
	Proxy string `json:"proxy,omitempty"`
}

func (s *Store) ListProviders() ([]Provider, error) {
	// 渠道表整体读一次，顺手把快照喂给 GetProvider 的缓存：
	// 面板刷新一次后，后续 /v1 调用都能命中内存。
	rows, err := s.db.Query(`SELECT id,name,kind,base_urls,api_keys,headers,strategy,
		timeout_sec,enabled,remark,weight,no_version_path,forward_proxy_id,meta,created_at,updated_at,0 FROM providers ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	out := []Provider{}
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Provider, len(out))
	for _, p := range out {
		byID[p.ID] = p
	}
	s.storeProvidersSnapshot(byID)
	counts, err := s.providerModelCounts()
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].ModelCount = counts[out[i].ID]
	}
	return out, nil
}

// providerModelCounts 统计每个渠道被多少个模型引用（含多渠道绑定的模型）。
func (s *Store) providerModelCounts() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT provider_id,provider_ids FROM models`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[int64]int{}
	for rows.Next() {
		var primary int64
		var raw string
		if err := rows.Scan(&primary, &raw); err != nil {
			return nil, err
		}
		ids := cleanIDs(unmarshal(raw, []int64{}))
		if len(ids) == 0 && primary > 0 {
			ids = []int64{primary}
		}
		for _, id := range ids {
			counts[id]++
		}
	}
	return counts, rows.Err()
}

func (s *Store) GetProvider(id int64) (Provider, error) {
	// 渠道缓存：一次 /v1 调用里 ResolveAll 会对每个上游调一次本函数，
	// 命中内存比走单连接库便宜一个数量级。
	// 只认"这一条我确实缓存过"——缺席不等于不存在，miss 仍要查库。
	if p, ok := s.lookupProvider(id); ok {
		return p, nil
	}
	row := s.db.QueryRow(`SELECT id,name,kind,base_urls,api_keys,headers,strategy,timeout_sec,
		enabled,remark,weight,no_version_path,forward_proxy_id,meta,created_at,updated_at,0 FROM providers WHERE id=?`, id)
	p, err := scanProvider(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Provider{}, ErrNotFound
	}
	if err == nil {
		// 顺手回填：ResolveAll 会连续问好几个渠道，第二个开始就命中内存。
		// 注意这只是局部命中，不算完整快照（providersComplete 仍为 false），
		// 否则查不到的其他渠道会被误判成"不存在"。
		s.cacheProvider(p)
	}
	return p, err
}

// lookupProvider 按 id 查渠道缓存；版本号不匹配或未缓存时返回 ok=false。
func (s *Store) lookupProvider(id int64) (Provider, bool) {
	gen := s.gen.Load()
	s.providersMu.Lock()
	defer s.providersMu.Unlock()
	if s.providersGen != gen || s.providersByID == nil {
		return Provider{}, false
	}
	p, hit := s.providersByID[id]
	return p, hit
}

// cacheProvider 回填单个渠道到缓存。版本号已变的场合直接丢弃，避免缓存旧值。
func (s *Store) cacheProvider(p Provider) {
	gen := s.gen.Load()
	s.providersMu.Lock()
	defer s.providersMu.Unlock()
	if s.providersGen != gen || s.providersByID == nil {
		if s.gen.Load() != gen {
			return
		}
		s.providersByID = make(map[int64]Provider, 8)
		s.providersGen = gen
	}
	s.providersByID[p.ID] = p
}

// storeProvidersSnapshot 落完整渠道快照（来自 ListProviders 的全表读）。
func (s *Store) storeProvidersSnapshot(byID map[int64]Provider) {
	gen := s.gen.Load()
	s.providersMu.Lock()
	defer s.providersMu.Unlock()
	if s.gen.Load() != gen {
		return
	}
	s.providersByID = byID
	s.providersGen = gen
}

type scanner interface {
	Scan(dest ...any) error
}

func scanProvider(sc scanner) (Provider, error) {
	var p Provider
	var baseURLs, apiKeys, headers, meta string
	var enabled, noVersionPath int
	if err := sc.Scan(&p.ID, &p.Name, &p.Kind, &baseURLs, &apiKeys, &headers, &p.Strategy,
		&p.TimeoutSec, &enabled, &p.Remark, &p.Weight, &noVersionPath, &p.ForwardProxyID, &meta, &p.CreatedAt, &p.UpdatedAt, &p.ModelCount); err != nil {
		return Provider{}, err
	}
	p.BaseURLs = unmarshal(baseURLs, []string{})
	p.APIKeys = unmarshal(apiKeys, []string{})
	p.Headers = unmarshal(headers, map[string]string{})
	p.Enabled = enabled == 1
	p.NoVersionPath = noVersionPath == 1
	if meta != "" {
		p.Meta = unmarshal(meta, map[string]string{})
	}
	// 模型目录路径存在 Meta 里（见 Provider.ModelsPath 注释）。
	if p.Meta != nil {
		p.ModelsPath = p.Meta["models_path"]
		p.AccountChannel = p.Meta["account_channel"]
	}
	p.WBAuth = deriveWBAuth(p.Meta)
	p.AutoBan = deriveAutoBan(p.Meta)
	return p, nil
}

// deriveAutoBan 从渠道 Meta 派生自动禁用摘要。
// 与 WBAuth 一样走派生而非持久字段：Meta 里已有事实，前端只需要一个稳定形状。
func deriveAutoBan(meta map[string]string) *AutoBanInfo {
	if len(meta) == 0 {
		return nil
	}
	since := strings.TrimSpace(meta["auto_disabled_at"])
	if since == "" {
		return nil
	}
	return &AutoBanInfo{
		Since:  since,
		Reason: meta["auto_disabled_reason"],
		Kind:   meta["auto_disabled_kind"],
	}
}

// deriveWBAuth 从渠道 Meta 派生给前端的授权摘要（不含任何令牌）。
// Meta 为空（如普通渠道）时返回 nil，前端不会渲染授权卡片。
func deriveWBAuth(meta map[string]string) *WBAccountInfo {
	if len(meta) == 0 {
		return nil
	}
	info := &WBAccountInfo{
		Realm:    meta["realm"],
		Nickname: meta["nickname"],
		UID:      meta["uid"],
		Domain:   meta["domain"],
	}
	info.Authorized = meta["access_token"] != ""
	info.LoggingIn = meta["login_state"] != ""
	info.LastCheckin = meta["last_checkin"]
	// 观察期 / 受限 / 出口代理：新导入的账号先隔离观察再入池，
	// 被上游封禁的账号摘出路由，两者都要能一眼在面板看到。
	info.TrialUntil = meta["trial_until"]
	info.RestrictedAt = meta["restricted_at"]
	info.RestrictedReason = meta["restricted_reason"]
	info.VerifiedAt = meta["verified_at"]
	info.AuthInvalid = meta["auth_invalid"] == "1"
	info.AuthInvalidAt = meta["auth_invalid_at"]
	info.AuthInvalidReason = meta["auth_invalid_reason"]
	info.Proxy = maskProxy(meta["proxy"])
	if until := strings.TrimSpace(meta["trial_until"]); until != "" {
		if t, err := time.Parse(time.RFC3339, until); err == nil {
			info.InTrial = time.Now().Before(t)
		}
	}
	return info
}

// maskProxy 把代理地址里的口令打码，前端展示不回显明文。
// "http://u:p@host:port" → "http://u:****@host:port"。
func maskProxy(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	rest := s
	scheme := ""
	if i := strings.Index(s, "://"); i >= 0 {
		scheme = s[:i+3]
		rest = s[i+3:]
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return s
	}
	cred := rest[:at]
	if c := strings.Index(cred, ":"); c >= 0 {
		cred = cred[:c] + ":****"
	} else {
		cred += ":****"
	}
	return scheme + cred + rest[at:]
}

func (s *Store) SaveProvider(p Provider) (Provider, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return p, errors.New("渠道名称不能为空")
	}
	if p.Kind == "" {
		p.Kind = KindOpenAI
	}
	p.BaseURLs = cleanList(p.BaseURLs)
	p.APIKeys = cleanList(p.APIKeys)
	if p.Strategy == "" {
		p.Strategy = "round_robin"
	}
	if p.TimeoutSec <= 0 {
		p.TimeoutSec = 600
	}
	if p.Weight <= 0 {
		p.Weight = 1
	}
	if p.Headers == nil {
		p.Headers = map[string]string{}
	}
	// 注意：这里**不能**把 nil 的 Meta 顺手填成空 map。
	// 下面的更新分支靠「Meta 是否为 nil」判断该不该继承库里已有的私有元数据
	// （workbuddy 的 access_token 等）；提前填空会让那段守卫变成死代码，
	// 结果是面板随便保存一次渠道就把授权抹掉。新建分支里单独补空 map。
	ts := now()
	if p.ID == 0 {
		if p.Meta == nil {
			p.Meta = map[string]string{}
		}
		// 模型目录路径落进 Meta（前端只认顶层 models_path 字段）。
		if strings.TrimSpace(p.ModelsPath) != "" {
			p.Meta["models_path"] = strings.TrimSpace(p.ModelsPath)
		}
		if strings.TrimSpace(p.AccountChannel) != "" {
			p.Meta["account_channel"] = strings.TrimSpace(p.AccountChannel)
		}
		res, err := s.db.Exec(`INSERT INTO providers
			(name,kind,base_urls,api_keys,headers,strategy,timeout_sec,weight,enabled,remark,no_version_path,forward_proxy_id,meta,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Kind, marshal(p.BaseURLs), marshal(p.APIKeys), marshal(p.Headers),
			p.Strategy, p.TimeoutSec, p.Weight, boolInt(p.Enabled), p.Remark, boolInt(p.NoVersionPath), p.ForwardProxyID, marshal(p.Meta), ts, ts)
		if err != nil {
			return p, err
		}
		p.ID, _ = res.LastInsertId()
		p.CreatedAt, p.UpdatedAt = ts, ts
		s.bumpGen() // 写操作后让模型/目录读缓存失效
		return p, nil
	}
	// Meta 的保存契约：前端回写的渠道对象不含 Meta（json:"-"，反序列化后恒为 nil），
	// 此时保留库里已有的私有元数据（workbuddy OAuth 令牌等）——否则面板随便保存
	// 一次就会把授权清掉。显式传非 nil 的 Meta（含空 map）视为「整体替换」，
	// wb-auth-logout 借此清空授权。
	if p.Meta == nil {
		if existing, err := s.GetProvider(p.ID); err == nil && existing.Meta != nil {
			p.Meta = existing.Meta
		}
	}
	if p.Meta == nil {
		p.Meta = map[string]string{}
	}
	// 模型目录路径：空串表示清掉，回退到协议默认。
	if v := strings.TrimSpace(p.ModelsPath); v != "" {
		p.Meta["models_path"] = v
	} else {
		delete(p.Meta, "models_path")
	}
	if v := strings.TrimSpace(p.AccountChannel); v != "" {
		p.Meta["account_channel"] = v
	} else if p.Kind != KindAccount {
		delete(p.Meta, "account_channel")
	}
	_, err := s.db.Exec(`UPDATE providers SET name=?,kind=?,base_urls=?,api_keys=?,headers=?,
		strategy=?,timeout_sec=?,weight=?,enabled=?,remark=?,no_version_path=?,forward_proxy_id=?,meta=?,updated_at=? WHERE id=?`,
		p.Name, p.Kind, marshal(p.BaseURLs), marshal(p.APIKeys), marshal(p.Headers),
		p.Strategy, p.TimeoutSec, p.Weight, boolInt(p.Enabled), p.Remark, boolInt(p.NoVersionPath), p.ForwardProxyID, marshal(p.Meta), ts, p.ID)
	if err != nil {
		return p, err
	}
	p.UpdatedAt = ts
	s.bumpGen() // 写操作后让模型/目录读缓存失效
	return p, nil
}

func (s *Store) DeleteProvider(id int64) error {
	// 多渠道绑定时，先把该渠道从模型的绑定列表里摘除，
	// 只有「仅绑定该渠道」的模型才会被外键级联删除。
	if err := s.detachProviderFromModels(id); err != nil {
		return err
	}
	// 代理池占用必须在删行之前读：删完就查不到这个渠道指向哪条代理了。
	poolProxyID, _ := s.proxyPoolIDOf(id)
	res, err := s.db.Exec(`DELETE FROM providers WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// 活动流水是裸表（没有外键级联），手动清掉，避免删号后留下孤儿行。
	_ = s.DeleteWBActivity(id)
	// 释放它在代理池里的占用：不释放的话，池子里这条代理的「已分配」计数会一直虚高，
	// 自动分配时会被当成热门代理而排到最后，白白浪费好线路。
	if poolProxyID > 0 {
		_ = s.BumpProxyAssigned(poolProxyID, -1)
	}
	s.bumpGen() // 写操作后让模型/目录读缓存失效
	return nil
}

// detachProviderFromModels 把指定渠道从所有模型的绑定列表中移除：
//   - inputs（权威字段，渠道+上游名细粒度）：删掉该渠道的每个输入项；
//   - provider_ids / provider_id（冗余字段）：同步摘除；
//   - 若模型仅绑定该渠道 → 保持原样，交给 provider_id 外键级联删除（整行消失）。
//
// 历史教训：inputs 之前不清理，删渠道后路由仍会往死上游打（对外表现就是
// 「模型在但上游是幽灵」，每次调用撞墙一次才故障转移）。
func (s *Store) detachProviderFromModels(id int64) error {
	rows, err := s.db.Query(`SELECT id,provider_id,provider_ids,inputs,upstream_name FROM models`)
	if err != nil {
		return err
	}
	type bound struct {
		id           int64
		primary      int64
		ids          []int64
		inputs       []ModelInput
		upstreamName string
	}
	var items []bound
	for rows.Next() {
		var modelID, primary int64
		var raw, rawInputs, upstreamName string
		if err := rows.Scan(&modelID, &primary, &raw, &rawInputs, &upstreamName); err != nil {
			rows.Close()
			return err
		}
		ids := cleanIDs(unmarshal(raw, []int64{}))
		if len(ids) == 0 && primary > 0 {
			ids = []int64{primary}
		}
		items = append(items, bound{id: modelID, primary: primary, ids: ids,
			inputs: unmarshal(rawInputs, []ModelInput{}), upstreamName: upstreamName})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, it := range items {
		remain := make([]int64, 0, len(it.ids))
		for _, v := range it.ids {
			if v != id {
				remain = append(remain, v)
			}
		}
		if len(remain) == len(it.ids) || len(remain) == 0 {
			continue // 没绑该渠道 / 仅绑该渠道（级联删除）
		}
		remainInputs := make([]ModelInput, 0, len(it.inputs))
		for _, in := range it.inputs {
			if in.ProviderID != id {
				remainInputs = append(remainInputs, in)
			}
		}
		// inputs 意外清空时按剩余渠道推导（与 AllInputs 的推导规则一致）。
		if len(remainInputs) == 0 {
			for _, v := range remain {
				remainInputs = append(remainInputs, ModelInput{ProviderID: v, UpstreamName: it.upstreamName})
			}
		}
		if _, err := s.db.Exec(`UPDATE models SET provider_id=?,provider_ids=?,inputs=? WHERE id=?`,
			remain[0], marshal(remain), marshal(remainInputs), it.id); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 对外模型 ----------

// 能力类型。
const (
	CapChat      = "chat"
	CapImage     = "image"
	CapVideo     = "video"
	CapEmbedding = "embedding"
	// CapSpeech 是文本转语音（语音合成），CapTranscription 是语音转文字（语音识别）。
	// 两者方向相反，实际上游通常由不同模型承担，因此拆成两种能力分别配置与路由。
	CapSpeech        = "speech"
	CapTranscription = "transcription"
)

// TemplateSpec 描述如何把统一的 v1 请求翻译成一次上游 HTTP 调用。
// 用于视频任务与自定义上游，占位符形如 {{prompt}}、{{model}}，取值路径支持 a.b[0].c。
type TemplateSpec struct {
	Method string `json:"method,omitempty"` // POST / GET，默认 POST
	// Path 相对 base_url；若以 http(s):// 开头则视为绝对地址直接使用，
	// 便于对接「创建在 /v1 下、查询在根路径」的上游（如 Agnes 的 /agnesapi）。
	Path     string            `json:"path,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"` // 额外请求头
	Body     map[string]any    `json:"body,omitempty"`    // 请求体模板
	Query    map[string]string `json:"query,omitempty"`   // URL 查询参数模板
	Response ResponseMap       `json:"response,omitempty"`
	// OmitEmpty 为真时，渲染后剔除请求体中值为空串、空数组或 null 的字段。
	// 用于「不同模式只允许传对应参数、传了空值会报错」的上游。
	OmitEmpty bool `json:"omit_empty,omitempty"`
}

// ResponseMap 描述从上游响应 JSON 中取值的方式。
type ResponseMap struct {
	TaskID   string `json:"task_id,omitempty"`
	Status   string `json:"status,omitempty"`
	Progress string `json:"progress,omitempty"`
	VideoURL string `json:"video_url,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Content  string `json:"content,omitempty"`
	Error    string `json:"error,omitempty"`
	// 状态归一化：把上游状态值映射到 queued/running/succeeded/failed
	StatusMap map[string]string `json:"status_map,omitempty"`
	// 未命中 StatusMap 时的兜底判定
	SuccessValue string `json:"success_value,omitempty"`
	PendingValue string `json:"pending_value,omitempty"`
	FailedValue  string `json:"failed_value,omitempty"`
}

// ModelConfig 是模型的适配参数。
type ModelConfig struct {
	SystemPrompt string         `json:"system_prompt,omitempty"`
	Defaults     map[string]any `json:"defaults,omitempty"` // 合并进上游请求体的默认参数
	// RouteStrategy 决定一个对外模型绑定多个渠道时的调度方式：
	// failover（默认，按绑定顺序逐个尝试）| round_robin | random
	RouteStrategy string `json:"route_strategy,omitempty"`
	// FailoverMaxProviders 是「一次调用最多尝试多少个渠道」的模型级上限。
	// 0 表示用全局设置（settings 的 failover_max_providers，默认 0 不限）。
	// 超过上限后不再尝试后续渠道，直接把已试过的渠道错误汇总返回。
	FailoverMaxProviders int `json:"failover_max_providers,omitempty"`
	// Tier 是模型档位，供 auto 自动路由按任务难度挑选：light | standard | pro。
	// 留空时按上游模型名启发式推断。
	Tier string `json:"tier,omitempty"`
	// Intelligence 是「智力分」：由主模型对模型做标准化测评后给出的 0-100 综合分，
	// 0 表示未测评。auto 路由在同档位内优先把任务派给高分模型。
	Intelligence int `json:"intelligence,omitempty"`
	// BenchmarkedAt 是最近一次智力测评时间（RFC3339），供面板展示时效。
	BenchmarkedAt string `json:"benchmarked_at,omitempty"`
	// ImageMode 决定图片请求体的组装方式：
	// standard（默认，OpenAI 标准：response_format 与参考图放顶层）
	// extra_body（Agnes Image 2.1 Flash 等要求把 response_format / image 放进 extra_body）
	ImageMode string `json:"image_mode,omitempty"`
	// ContextLength 是模型的上下文窗口（token）。留空（0）时回退到模型库探测值，
	// 仍取不到则按上游模型名启发式推断；用于调用前的容量校验与 auto 路由。
	ContextLength int `json:"context_length,omitempty"`

	// ---------- 思考等级 ----------
	// 默认全部留空，表示按渠道类型与上游模型名自动识别（见 relay/reasoning.go）。
	// ReasoningDisabled 为真时显式声明该模型不支持思考，识别结果被强制覆盖。
	ReasoningDisabled bool `json:"reasoning_disabled,omitempty"`
	// ReasoningLevels 手动指定支持的规范档位（off/minimal/low/medium/high），
	// 用于自动识别不准、或自建上游的档位与公开模型不一致的情况。
	ReasoningLevels []string `json:"reasoning_levels,omitempty"`
	// ReasoningDialect 手动指定上游方言：
	// reasoning_effort | thinking_toggle | anthropic_thinking | gemini_thinking。
	ReasoningDialect string `json:"reasoning_dialect,omitempty"`
	// ReasoningDefault 是该模型的默认思考档位：客户端没指定时用它。
	ReasoningDefault string `json:"reasoning_default,omitempty"`
	// ReasoningAlwaysOn 声明该模型的思考关不掉：上游不认任何关闭参数，只能如实上报。
	//
	// 为什么需要它：思考能力实际上取决于「上游账号」而不是模型名——同一个
	// deepseek-v4.1-flash 走两个 WorkBuddy 渠道，一个传 off 就真不思考，另一个
	// 不传参数也照样思考。识别只能看名字+协议，分不开这两种账号，只能靠这里手工纠正。
	// 置真时不会向上游注入任何思考参数（避免送进去一个被拒的值）。
	ReasoningAlwaysOn bool `json:"reasoning_always_on,omitempty"`

	// 以下仅在渠道类型为 template，或能力为 video 时生效
	Chat       *TemplateSpec `json:"chat,omitempty"`
	Image      *TemplateSpec `json:"image,omitempty"`
	Video      *TemplateSpec `json:"video,omitempty"`
	VideoQuery *TemplateSpec `json:"video_query,omitempty"`

	// 限速（仅对对外模型生效，0 表示不限制）。
	RPM int `json:"rpm,omitempty"` // 每分钟请求上限
	TPM int `json:"tpm,omitempty"` // 每分钟 token 上限（按实际消耗累加）

	// 单价（计费用，单位：元 / 美元均可，自行统一；0 表示不计费）。
	PriceIn    float64 `json:"price_in,omitempty"`    // 每 1K 输入 token 价格
	PriceOut   float64 `json:"price_out,omitempty"`   // 每 1K 输出 token 价格
	PriceImage float64 `json:"price_image,omitempty"` // 每张生成图片价格
	// PriceCacheRead / PriceCacheWrite 是缓存命中 / 缓存写入的输入单价（每 1K）。
	// 留空（0）时不计这部分，成本与旧版完全一致；填了才按缓存价格结算。
	// 为什么要分开：开启 prompt caching 后，命中缓存的输入通常只有正常价的 10%，
	// 全按 PriceIn 算会把成本虚高好几倍，排行榜也失真。
	PriceCacheRead  float64 `json:"price_cache_read,omitempty"`
	PriceCacheWrite float64 `json:"price_cache_write,omitempty"`
}

// 模型档位：auto 自动模型会按任务难度在对应档位里挑选。
const (
	TierLight    = "light"
	TierStandard = "standard"
	TierPro      = "pro"
)

// 图片请求体组装模式。
const (
	// ImageModeStandard 是默认值：遵循 OpenAI 标准，response_format 与参考图放请求体顶层。
	ImageModeStandard = "standard"
	// ImageModeExtraBody 把 response_format 与参考图合并进 extra_body，
	// 用于 Agnes Image 2.1 Flash 这类明确禁止顶层 response_format 的上游。
	ImageModeExtraBody = "extra_body"
)

// ModelInput 是模型的一个上游输入：某渠道下的某个具体上游模型。
// 一个对外模型可以配置多个输入，按顺序尝试，失败自动切换。
// 同一个渠道也可以挂多个不同的上游模型（例如同为智谱平台下的
// glm-4.7-flash 与 glm-4.6v-flash），运行时按输入模态自动择一。
type ModelInput struct {
	ProviderID   int64  `json:"provider_id"`
	UpstreamName string `json:"upstream_name"`
	// Weight 是智能调度（再平衡）的手动权重：有效延迟 = 平均延迟 ÷ 权重。
	// >1 提高被智能优选选中的概率，<1 惩罚（比如太快太稳但想省着用的号）。
	// 0 / 1 都视为默认，不影响排序；只作用于 prefer_healthy / prefer_fast 的
	// 延迟比较，不改变 failover 主备语义与劣质渠道沉底规则。
	Weight float64 `json:"weight,omitempty"`
	// InputModalities / OutputModalities 描述该上游模型接受的输入与产出的输出模态，
	// 如 ["text","image"] / ["text"]。留空时按上游模型名与能力自动推断。
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
}

// 模态：描述模型能接受的输入与能产出的输出。
const (
	ModalityText  = "text"
	ModalityImage = "image"
	ModalityVideo = "video"
	ModalityFile  = "file"
	ModalityAudio = "audio"
)

// visionModelKeywords 命中表示模型具备视觉能力（能读图）。
var visionModelKeywords = []string{
	"4v", "4.6v", "4.1v", "-vl", "vl-", "vision", "llava", "pixtral",
	"internvl", "moondream", "minicpm-v", "qwen-vl", "gemini", "gpt-4o",
	"gpt-4.1", "gpt-4-turbo", "gpt-4v", "claude-3", "claude-4", "step-1v",
}

// videoInputKeywords 命中表示模型还能直接理解视频输入。
var videoInputKeywords = []string{"4.6v", "4.1v", "video", "gemini-1.5", "gemini-2"}

// fileInputKeywords 命中表示模型能解析文档类输入。
var fileInputKeywords = []string{"4.6v", "4.1v", "file", "document", "pdf"}

// GuessModalities 按上游模型名与能力推断输入输出模态。
// 名称特征优先（如 -v / 4.6v 表示能读图甚至读视频），取不到时回退到能力对应的默认组合。
func GuessModalities(name, capability string) ([]string, []string) {
	n := strings.ToLower(strings.TrimSpace(name))
	text := []string{ModalityText}

	switch capability {
	case CapImage:
		return text, []string{ModalityImage}
	case CapVideo:
		// 视频模型普遍支持以一张图作为首帧。
		return []string{ModalityText, ModalityImage}, []string{ModalityVideo}
	case CapEmbedding:
		return text, text
	case CapSpeech:
		// 语音合成：吃文本，吐音频。
		return text, []string{ModalityAudio}
	case CapTranscription:
		// 语音识别：吃音频，吐文本。
		return []string{ModalityAudio}, text
	}

	inputs := []string{ModalityText}
	if containsAny(n, visionModelKeywords) {
		inputs = append(inputs, ModalityImage)
		if containsAny(n, videoInputKeywords) {
			inputs = append(inputs, ModalityVideo)
		}
		if containsAny(n, fileInputKeywords) {
			inputs = append(inputs, ModalityFile)
		}
	}
	return inputs, text
}

// containsAny 判断字符串是否命中任一关键词。
func containsAny(s string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// CleanModalities 清洗模态列表：去空白、转小写、去重，保持原顺序。
func CleanModalities(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		m := strings.ToLower(strings.TrimSpace(v))
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// Model 是对外暴露的一个模型名，可聚合多个渠道与上游模型。
// Inputs 为输入列表（有序，首个为默认）；ProviderIDs / ProviderID 为冗余字段，
// 由 Inputs 推导，用于兼容旧数据与维持外键约束。
type Model struct {
	ID           int64        `json:"id"`
	ProviderID   int64        `json:"provider_id"`
	ProviderIDs  []int64      `json:"provider_ids"`
	Inputs       []ModelInput `json:"inputs"`
	ProviderName string       `json:"provider_name,omitempty"`
	ProviderKind string       `json:"provider_kind,omitempty"`
	Name         string       `json:"name"`
	UpstreamName string       `json:"upstream_name"`
	Capability   string       `json:"capability"`
	Config       ModelConfig  `json:"config"`
	// CatalogContextLength 是模型库里探测到的上游上下文长度，只读，作为生效值的回退。
	CatalogContextLength int    `json:"catalog_context_length,omitempty"`
	Enabled              bool   `json:"enabled"`
	Remark               string `json:"remark"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`

	// Reasoning 是「思考等级」识别结果的只读快照（relay.ReasoningSpec），
	// 由 api 层在返回列表时填入，不落库。识别规则需要用到渠道类型，
	// 而 store 不能反向依赖 relay，所以只能在这里留一个不透明槽位。
	Reasoning any `json:"reasoning,omitempty"`
}

// AllInputs 返回模型配置的全部上游输入（有序去重）。
// 旧数据没有 inputs，用 provider_ids 与统一的 upstream_name 推导。
func (m Model) AllInputs() []ModelInput {
	out := make([]ModelInput, 0, len(m.Inputs))
	seen := map[inputKey]bool{}
	for _, in := range m.Inputs {
		if in.ProviderID <= 0 {
			continue
		}
		name := strings.TrimSpace(in.UpstreamName)
		if name == "" {
			name = m.UpstreamName
		}
		// 同一个渠道可以挂多个上游模型，因此按「渠道 + 上游名」去重。
		k := inputKey{providerID: in.ProviderID, upstream: name}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, ModelInput{
			ProviderID:       in.ProviderID,
			UpstreamName:     name,
			Weight:           in.Weight,
			InputModalities:  CleanModalities(in.InputModalities),
			OutputModalities: CleanModalities(in.OutputModalities),
		})
	}
	if len(out) == 0 {
		for _, id := range m.AllProviderIDs() {
			out = append(out, ModelInput{ProviderID: id, UpstreamName: m.UpstreamName})
		}
	}
	return out
}

// inputKey 是输入项的去重键：同一渠道 + 同一上游模型视为同一条。
type inputKey struct {
	providerID int64
	upstream   string
}

// InputModalities 返回模型全部输入能接受的模态并集。
func (m Model) InputModalities() []string {
	out := []string{}
	for _, in := range m.AllInputs() {
		ins, _ := in.Modalities(m.Capability)
		out = append(out, ins...)
	}
	if len(out) == 0 {
		ins, _ := GuessModalities(m.UpstreamName, m.Capability)
		return ins
	}
	return CleanModalities(out)
}

// OutputModalities 返回模型可能产出的输出模态并集。
func (m Model) OutputModalities() []string {
	out := []string{}
	for _, in := range m.AllInputs() {
		_, outs := in.Modalities(m.Capability)
		out = append(out, outs...)
	}
	if len(out) == 0 {
		_, outs := GuessModalities(m.UpstreamName, m.Capability)
		return outs
	}
	return CleanModalities(out)
}

// Modalities 返回单个输入项的输入与输出模态：显式声明优先，否则按名称与能力推断。
func (in ModelInput) Modalities(capability string) ([]string, []string) {
	inputs := CleanModalities(in.InputModalities)
	outputs := CleanModalities(in.OutputModalities)
	if len(inputs) == 0 || len(outputs) == 0 {
		gi, go_ := GuessModalities(in.UpstreamName, capability)
		if len(inputs) == 0 {
			inputs = gi
		}
		if len(outputs) == 0 {
			outputs = go_
		}
	}
	return inputs, outputs
}

// AllProviderIDs 返回模型绑定的全部渠道 ID（有序去重）。旧数据只有 provider_id 时回退到单渠道。
func (m Model) AllProviderIDs() []int64 {
	ids := cleanIDs(m.ProviderIDs)
	if len(ids) == 0 && m.ProviderID > 0 {
		ids = []int64{m.ProviderID}
	}
	return ids
}

// UpstreamNameFor 返回指定渠道对应的上游模型名，找不到时回退到默认值。
func (m Model) UpstreamNameFor(providerID int64) string {
	for _, in := range m.AllInputs() {
		if in.ProviderID == providerID {
			return in.UpstreamName
		}
	}
	return m.UpstreamName
}

// EffectiveTier 返回模型档位：优先取配置值，否则按上游模型名启发式推断。
func (m Model) EffectiveTier() string {
	switch m.Config.Tier {
	case TierLight, TierStandard, TierPro:
		return m.Config.Tier
	}
	// 顶层 UpstreamName 只是首个输入的冗余备份，未必是真正的上游模型名，
	// 多渠道绑定时以实际输入为准。
	if ins := m.AllInputs(); len(ins) > 0 && ins[0].UpstreamName != "" {
		return GuessTier(ins[0].UpstreamName)
	}
	return GuessTier(m.UpstreamName)
}

// GuessTier 按模型名里的常见标记推断档位，供 auto 路由与面板默认值使用。
func GuessTier(name string) string {
	n := strings.ToLower(name)
	for _, kw := range []string{"mini", "small", "flash", "lite", "nano", "tiny", "8b", "7b", "haiku", "air"} {
		if strings.Contains(n, kw) {
			return TierLight
		}
	}
	for _, kw := range []string{"pro", "max", "ultra", "opus", "large", "70b", "72b", "405b", "sonnet", "reasoner", "thinking"} {
		if strings.Contains(n, kw) {
			return TierPro
		}
	}
	return TierStandard
}

// EffectiveContextLength 返回模型可用的上下文窗口（token），0 表示未知。
// 优先级：模型显式配置 > 模型库探测值 > 按上游模型名启发式推断。
// 聚合多上游时，探测与推断都取全部输入里的最小值（按最差情况校验容量）。
func (m Model) EffectiveContextLength() int {
	if m.Config.ContextLength > 0 {
		return m.Config.ContextLength
	}
	if m.CatalogContextLength > 0 {
		return m.CatalogContextLength
	}
	// 与 EffectiveTier 同理：以实际绑定的上游模型名为准，
	// 否则多渠道绑定时会拿着对外模型名去推断，永远命中不了规则表。
	// 聚合模型取最小值：请求可能落到任何一个上游，容量按短板校验。
	min := 0
	for _, in := range m.AllInputs() {
		if n := GuessContextLength(in.UpstreamName); n > 0 {
			if min == 0 || n < min {
				min = n
			}
		}
	}
	if min > 0 {
		return min
	}
	return GuessContextLength(m.UpstreamName)
}

// contextLengthRules 按模型名特征给出常见上下文窗口，作为探测不到时的兜底。
// 取值刻意偏保守：宁可提前提示用户，也不要让上游返回难以理解的报错。
var contextLengthRules = []struct {
	keywords []string
	length   int
}{
	{[]string{"gemini-2", "gemini-1.5", "gemini-exp"}, 1048576},
	{[]string{"glm-4.7", "glm-4.6", "claude", "o1-", "o3-", "o4-"}, 200000},
	{[]string{"gpt-4.1", "gpt-4o", "gpt-4-turbo", "chatgpt-4o"}, 128000},
	{[]string{"qwen3", "qwen2.5", "qwen2", "qwen-max", "yi-"}, 131072},
	{[]string{"glm-4", "kimi", "moonshot", "command-r", "llama-3", "llama3"}, 131072},
	{[]string{"deepseek", "mistral", "mixtral"}, 65536},
	{[]string{"gpt-3.5"}, 16385},
	{[]string{"gpt-4"}, 8192},
}

// GuessContextLength 按模型名推断上下文窗口，识别不出时返回 0（未知）。
func GuessContextLength(name string) int {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return 0
	}
	for _, rule := range contextLengthRules {
		for _, kw := range rule.keywords {
			if strings.Contains(n, kw) {
				return rule.length
			}
		}
	}
	return 0
}

const modelSelect = `SELECT m.id,m.provider_id,COALESCE(p.name,''),COALESCE(p.kind,''),m.name,
	m.upstream_name,m.capability,m.config,m.enabled,m.remark,m.created_at,m.updated_at,m.provider_ids,m.inputs
	FROM models m LEFT JOIN providers p ON p.id=m.provider_id`

func (s *Store) ListModels() ([]Model, error) {
	// 走缓存：模型列表在一次 /v1 调用链里会被反复读（ListModels → 按名字查 →
	// 可用性过滤），而它自身是「全表 + 逐行 JSON 反序列化」，是这条链上最贵的一步。
	// 缓存由写操作版本号失效，不存在 TTL 那种「刚改完还读到旧值」的窗口。
	if list, byName, ok := s.modelsSnapshot(); ok {
		_ = byName
		return list, nil
	}
	rows, err := s.db.Query(modelSelect + ` ORDER BY m.id DESC`)
	if err != nil {
		return nil, err
	}
	out := []Model{}
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	err = rows.Err()
	// 连接池限定为单连接，必须先关闭游标再发起下一次查询。
	rows.Close()
	if err != nil {
		return nil, err
	}
	// 用模型库里探测到的上下文长度补全未显式声明的模型。
	index := s.catalogContextIndex()
	for i := range out {
		fillCatalogContext(&out[i], index)
	}
	s.storeModelsSnapshot(out, index)
	return out, nil
}

// modelsSnapshot 返回缓存的模型列表；版本号不匹配或尚未建立时返回 ok=false。
func (s *Store) modelsSnapshot() ([]Model, map[string]Model, bool) {
	gen := s.gen.Load()
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	if s.modelsList == nil || s.modelsGen != gen {
		return nil, nil, false
	}
	return s.modelsList, s.modelsByName, true
}

// storeModelsSnapshot 落缓存。调用方需已用 catalogIndex 补全上下文。
// 若期间发生过写操作则丢弃这份结果，避免把旧数据当成新的缓存起来。
func (s *Store) storeModelsSnapshot(list []Model, index map[string]int) {
	gen := s.gen.Load()
	byName := make(map[string]Model, len(list))
	for i := range list {
		fillCatalogContext(&list[i], index)
		byName[list[i].Name] = list[i]
	}
	s.modelsMu.Lock()
	if s.gen.Load() == gen {
		s.modelsList = list
		s.modelsByName = byName
		s.modelsGen = gen
	}
	s.modelsMu.Unlock()
}

func (s *Store) GetModel(id int64) (Model, error) {
	m, err := scanModel(s.db.QueryRow(modelSelect+` WHERE m.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Model{}, ErrNotFound
	}
	if err != nil {
		return Model{}, err
	}
	fillCatalogContext(&m, s.catalogContextIndex())
	return m, nil
}

// GetModelByName 按对外模型名精确查找。
// 名称在库里是唯一约束，创建前用它做一次预检，
// 好过把 SQLite 的 UNIQUE 约束错误直接抛给用户。
func (s *Store) GetModelByName(name string) (Model, error) {
	m, err := scanModel(s.db.QueryRow(modelSelect+` WHERE m.name=?`, strings.TrimSpace(name)))
	if errors.Is(err, sql.ErrNoRows) {
		return Model{}, ErrNotFound
	}
	if err != nil {
		return Model{}, err
	}
	fillCatalogContext(&m, s.catalogContextIndex())
	return m, nil
}

// ResolveModel 按对外模型名解析出可用模型（含渠道信息）。
func (s *Store) ResolveModel(name string) (Model, error) {
	// 命中模型列表缓存时直接给，省掉一次库查询 + JSON 反序列化。
	// 找不到也直接返回 ErrNotFound：写操作会让版本号失效，不会出现
	// 「刚建好的模型查不到」。
	if _, byName, ok := s.modelsSnapshot(); ok {
		if m, hit := byName[name]; hit {
			if !m.Enabled {
				return Model{}, ErrNotFound
			}
			return m, nil
		}
		return Model{}, ErrNotFound
	}
	m, err := scanModel(s.db.QueryRow(modelSelect+` WHERE m.name=? AND m.enabled=1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Model{}, ErrNotFound
	}
	if err != nil {
		return Model{}, err
	}
	fillCatalogContext(&m, s.catalogContextIndex())
	return m, nil
}

func scanModel(sc scanner) (Model, error) {
	var m Model
	var cfg, providerIDs, inputs string
	var enabled int
	if err := sc.Scan(&m.ID, &m.ProviderID, &m.ProviderName, &m.ProviderKind, &m.Name,
		&m.UpstreamName, &m.Capability, &cfg, &enabled, &m.Remark, &m.CreatedAt, &m.UpdatedAt,
		&providerIDs, &inputs); err != nil {
		return Model{}, err
	}
	m.Config = unmarshal(cfg, ModelConfig{})
	m.ProviderIDs = cleanIDs(unmarshal(providerIDs, []int64{}))
	m.Inputs = cleanInputs(unmarshal(inputs, []ModelInput{}))
	m.Enabled = enabled == 1
	return m, nil
}

// cleanInputs 去掉无效项并按「渠道 + 上游模型名」去重，保持顺序。
// 注意这里不能只按渠道去重：同一个渠道下允许挂多个不同的上游模型。
func cleanInputs(in []ModelInput) []ModelInput {
	out := make([]ModelInput, 0, len(in))
	seen := map[inputKey]bool{}
	for _, v := range in {
		if v.ProviderID <= 0 {
			continue
		}
		upstream := strings.TrimSpace(v.UpstreamName)
		k := inputKey{providerID: v.ProviderID, upstream: upstream}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, ModelInput{
			ProviderID:       v.ProviderID,
			UpstreamName:     upstream,
			Weight:           v.Weight,
			InputModalities:  CleanModalities(v.InputModalities),
			OutputModalities: CleanModalities(v.OutputModalities),
		})
	}
	return out
}

func (s *Store) SaveModel(m Model) (Model, error) {
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return m, errors.New("模型名称不能为空")
	}
	if m.UpstreamName == "" {
		m.UpstreamName = m.Name
	}
	switch m.Capability {
	case CapChat, CapImage, CapVideo, CapEmbedding, CapSpeech, CapTranscription:
	default:
		m.Capability = CapChat
	}
	inputs := m.AllInputs()
	if len(inputs) == 0 {
		return m, errors.New("请至少选择一个上游")
	}
	for _, in := range inputs {
		if _, err := s.GetProvider(in.ProviderID); err != nil {
			return m, errors.New("绑定的渠道不存在，请重新选择")
		}
	}
	ids := make([]int64, 0, len(inputs))
	for _, in := range inputs {
		ids = append(ids, in.ProviderID)
	}
	m.Inputs = inputs
	m.ProviderIDs = ids
	// provider_id 冗余保存首个渠道，维持外键约束并兼容旧数据。
	m.ProviderID = ids[0]
	if strings.TrimSpace(m.UpstreamName) == "" {
		m.UpstreamName = inputs[0].UpstreamName
	}
	ts := now()
	if m.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO models
			(provider_id,provider_ids,inputs,name,upstream_name,capability,config,enabled,remark,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			m.ProviderID, marshal(m.ProviderIDs), marshal(m.Inputs), m.Name, m.UpstreamName,
			m.Capability, marshal(m.Config), boolInt(m.Enabled), m.Remark, ts, ts)
		if err != nil {
			return m, err
		}
		m.ID, _ = res.LastInsertId()
		m.CreatedAt, m.UpdatedAt = ts, ts
	} else {
		if _, err := s.db.Exec(`UPDATE models SET provider_id=?,provider_ids=?,inputs=?,name=?,upstream_name=?,
			capability=?,config=?,enabled=?,remark=?,updated_at=? WHERE id=?`,
			m.ProviderID, marshal(m.ProviderIDs), marshal(m.Inputs), m.Name, m.UpstreamName,
			m.Capability, marshal(m.Config), boolInt(m.Enabled), m.Remark, ts, m.ID); err != nil {
			return m, err
		}
		m.UpdatedAt = ts
	}
	s.bumpGen() // 写操作后让模型/目录读缓存失效
	return s.GetModel(m.ID)
}

func (s *Store) DeleteModel(id int64) error {
	res, err := s.db.Exec(`DELETE FROM models WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.bumpGen() // 写操作后让模型/目录读缓存失效
	return nil
}

// ---------- 对外秘钥 ----------

type APIKey struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Key        string   `json:"key"`
	Models     []string `json:"models"` // 允许的对外模型名，空表示全部
	Enabled    bool     `json:"enabled"`
	ExpiresAt  string   `json:"expires_at"`
	Remark     string   `json:"remark"`
	CreatedAt  string   `json:"created_at"`
	LastUsedAt string   `json:"last_used_at"`

	// 配额，0 表示不限制
	RPM         int `json:"rpm"`          // 每分钟请求上限
	DailyQuota  int `json:"daily_quota"`  // 每日请求上限
	DailyTokens int `json:"daily_tokens"` // 每日 token 上限

	Calls int64 `json:"calls,omitempty"`
}

func (s *Store) ListAPIKeys() ([]APIKey, error) {
	rows, err := s.db.Query(`SELECT k.id,k.name,k.key,k.models,k.enabled,k.expires_at,k.remark,
		k.created_at,k.last_used_at,k.rpm,k.daily_quota,k.daily_tokens,
		(SELECT COUNT(*) FROM usage_logs l WHERE l.api_key_name=k.name)
		+ COALESCE((SELECT SUM(calls) FROM usage_key_daily u WHERE u.api_key_name=k.name),0)
		FROM api_keys k ORDER BY k.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		var models string
		var enabled int
		if err := rows.Scan(&k.ID, &k.Name, &k.Key, &models, &enabled, &k.ExpiresAt,
			&k.Remark, &k.CreatedAt, &k.LastUsedAt, &k.RPM, &k.DailyQuota, &k.DailyTokens,
			&k.Calls); err != nil {
			return nil, err
		}
		k.Models = unmarshal(models, []string{})
		k.Enabled = enabled == 1
		out = append(out, k)
	}
	return out, rows.Err()
}

// FindAPIKey 按明文秘钥查询可用秘钥。
func (s *Store) FindAPIKey(key string) (APIKey, error) {
	// 热路径缓存：/v1 每次调用都要查这把秘钥，内存命中省掉一次单连接库上的
	// SELECT。秘钥的增删改都会整体作废缓存（操作频率极低，无一致性压力）。
	s.keyCacheMu.RLock()
	if k, ok := s.keyCache[key]; ok {
		s.keyCacheMu.RUnlock()
		return k, nil
	}
	s.keyCacheMu.RUnlock()
	k, err := s.scanAPIKey(s.db.QueryRow(`SELECT id,name,key,models,enabled,expires_at,remark,created_at,last_used_at,
		rpm,daily_quota,daily_tokens,0 FROM api_keys WHERE key=?`, key))
	if err != nil {
		return APIKey{}, err
	}
	s.keyCacheMu.Lock()
	if s.keyCache == nil {
		s.keyCache = make(map[string]APIKey)
	}
	s.keyCache[key] = k
	s.keyCacheMu.Unlock()
	return k, nil
}

// invalidateKeyCache 整体作废秘钥缓存（SaveAPIKey / DeleteAPIKey 后调用）。
func (s *Store) invalidateKeyCache() {
	s.keyCacheMu.Lock()
	s.keyCache = make(map[string]APIKey)
	s.keyCacheMu.Unlock()
}

// FindAPIKeyByID 按主键查询秘钥。
func (s *Store) FindAPIKeyByID(id int64) (APIKey, error) {
	return s.scanAPIKey(s.db.QueryRow(`SELECT id,name,key,models,enabled,expires_at,remark,created_at,last_used_at,
		rpm,daily_quota,daily_tokens,0 FROM api_keys WHERE id=?`, id))
}

func (s *Store) scanAPIKey(row *sql.Row) (APIKey, error) {
	var k APIKey
	var models string
	var enabled int
	err := row.Scan(&k.ID, &k.Name, &k.Key, &models, &enabled, &k.ExpiresAt, &k.Remark,
		&k.CreatedAt, &k.LastUsedAt, &k.RPM, &k.DailyQuota, &k.DailyTokens, &k.Calls)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, err
	}
	k.Models = unmarshal(models, []string{})
	k.Enabled = enabled == 1
	return k, nil
}

func (s *Store) SaveAPIKey(k APIKey) (APIKey, error) {
	k.Name = strings.TrimSpace(k.Name)
	if k.Name == "" {
		return k, errors.New("秘钥名称不能为空")
	}
	if k.ID == 0 && k.Key == "" {
		k.Key = GenerateKey()
	}
	ts := now()
	if k.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO api_keys
			(name,key,models,enabled,expires_at,remark,rpm,daily_quota,daily_tokens,created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			k.Name, k.Key, marshal(cleanList(k.Models)), boolInt(k.Enabled), k.ExpiresAt, k.Remark,
			k.RPM, k.DailyQuota, k.DailyTokens, ts)
		if err != nil {
			return k, err
		}
		k.ID, _ = res.LastInsertId()
		k.CreatedAt = ts
		s.invalidateKeyCache()
		return k, nil
	}
	_, err := s.db.Exec(`UPDATE api_keys SET name=?,models=?,enabled=?,expires_at=?,remark=?,
		rpm=?,daily_quota=?,daily_tokens=? WHERE id=?`,
		k.Name, marshal(cleanList(k.Models)), boolInt(k.Enabled), k.ExpiresAt, k.Remark,
		k.RPM, k.DailyQuota, k.DailyTokens, k.ID)
	if err != nil {
		return k, err
	}
	s.invalidateKeyCache()
	return s.FindAPIKey(k.Key)
}

func (s *Store) DeleteAPIKey(id int64) error {
	res, err := s.db.Exec(`DELETE FROM api_keys WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.invalidateKeyCache()
	return nil
}

// TouchAPIKey 更新秘钥最近使用时间。节流：同一把秘钥 30 秒内不重复写库——
// last_used_at 只需要分钟级展示精度，没必要每次调用都打一次写事务。
func (s *Store) TouchAPIKey(key string) {
	ts := time.Now()
	s.touchMu.Lock()
	if last, ok := s.touchAt[key]; ok && ts.Sub(last) < 30*time.Second {
		s.touchMu.Unlock()
		return
	}
	s.touchAt[key] = ts
	s.touchMu.Unlock()
	_, _ = s.db.Exec(`UPDATE api_keys SET last_used_at=? WHERE key=?`, ts.Format(time.RFC3339), key)
}

// GenerateKey 生成 sk- 前缀的随机秘钥。
func GenerateKey() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "sk-" + fmt.Sprint(now())
	}
	return "sk-" + hex.EncodeToString(buf)
}

// ---------- 工具 ----------

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func cleanList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// cleanIDs 去重并剔除非正数，保持原有顺序。
func cleanIDs(in []int64) []int64 {
	out := make([]int64, 0, len(in))
	seen := map[int64]bool{}
	for _, v := range in {
		if v > 0 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// repairOrphanModelInputs 清理 inputs 里指向已删除渠道的残留项（自愈修复）。
// detachProviderFromModels 修复前删除的渠道会在 inputs 里留下「幽灵上游」，
// 路由每次都先撞一次墙才故障转移。开库时跑一遍，模型量级小，幂等无害。
func (s *Store) repairOrphanModelInputs() {
	rows, err := s.db.Query(`SELECT m.id, m.provider_id, m.provider_ids, m.inputs, m.upstream_name
		FROM models m
		LEFT JOIN providers p ON p.id = m.provider_id
		WHERE p.id IS NULL OR m.inputs LIKE '%"provider_id"%'
		LIMIT 4096`)
	if err != nil {
		log.Printf("WARN: [store] 孤儿模型输入自愈查询失败：%v", err)
		return
	}
	type item struct {
		id           int64
		primary      int64
		ids          []int64
		inputs       []ModelInput
		upstreamName string
	}
	var items []item
	for rows.Next() {
		var modelID, primary int64
		var raw, rawInputs, upstreamName string
		if err := rows.Scan(&modelID, &primary, &raw, &rawInputs, &upstreamName); err != nil {
			break
		}
		items = append(items, item{id: modelID, primary: primary,
			ids:    cleanIDs(unmarshal(raw, []int64{})),
			inputs: unmarshal(rawInputs, []ModelInput{}), upstreamName: upstreamName})
	}
	rows.Close()

	exists := func(id int64) bool {
		var one int
		_ = s.db.QueryRow(`SELECT 1 FROM providers WHERE id=?`, id).Scan(&one)
		return one == 1
	}
	changed := 0
	for _, it := range items {
		alive := make([]ModelInput, 0, len(it.inputs))
		dirty := false
		for _, in := range it.inputs {
			if exists(in.ProviderID) {
				alive = append(alive, in)
			} else {
				dirty = true
			}
		}
		// 主渠道也要是活的：主渠道没了但还有其它活上游 → 改写主渠道；否则整行删掉（模型已不可用）。
		if !exists(it.primary) {
			dirty = true
			if len(alive) > 0 {
				if _, err := s.db.Exec(`UPDATE models SET provider_id=?,provider_ids=?,inputs=? WHERE id=?`,
					alive[0].ProviderID, marshal([]int64{alive[0].ProviderID}), marshal(alive), it.id); err != nil {
					log.Printf("WARN: [store] 模型 %d 主渠道修复失败：%v", it.id, err)
					continue
				}
				log.Printf("[store] 模型 %d（%s）主渠道已删除，改写为 %d", it.id, it.upstreamName, alive[0].ProviderID)
				changed++
			} else {
				if _, err := s.db.Exec(`DELETE FROM models WHERE id=?`, it.id); err != nil {
					log.Printf("WARN: [store] 模型 %d 删除失败：%v", it.id, err)
					continue
				}
				log.Printf("[store] 模型 %d（%s）所有上游均已删除，已移除", it.id, it.upstreamName)
				changed++
			}
			continue
		}
		if !dirty {
			continue
		}
		ids := make([]int64, 0, len(alive))
		for _, in := range alive {
			ids = append(ids, in.ProviderID)
		}
		if _, err := s.db.Exec(`UPDATE models SET inputs=? WHERE id=?`, marshal(alive), it.id); err != nil {
			log.Printf("WARN: [store] 模型 %d 孤儿输入清理失败：%v", it.id, err)
			continue
		}
		log.Printf("[store] 模型 %d（%s）清理了 %d 个幽灵上游", it.id, it.upstreamName, len(it.inputs)-len(alive))
		changed++
	}
	if changed > 0 {
		s.bumpGen()
		log.Printf("[store] 孤儿模型输入自愈完成，修复 %d 个模型", changed)
	}
}
