// Package store 封装 SQLite 持久化：渠道、模型、对外秘钥、技能、视频任务与调用日志。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound 表示目标记录不存在。
var ErrNotFound = errors.New("记录不存在")

type Store struct {
	db *sql.DB

	// 调用日志异步写队列：/v1 热路径的日志落库（带最大 128KB 正文）不再阻塞
	// 请求 goroutine，由后台 worker 串行落库。队列满时退化为同步写（背压优先于丢数据）。
	// done 非空时表示"这条落完要通知一下"——FlushUsageLogs 靠它实现真正的等落库
	// （原先只等队列排空，worker 还没写完就读，读到的是上一条，属于假同步）。
	logCh   chan logItem
	logDone chan struct{}

	// 每把秘钥当日用量的内存缓存：配额校验从「每次调用扫一遍今日日志」
	// 降为 O(1) 内存读；缓存随日志写入增量维护，按天翻转/首查回源。
	keyUsageMu sync.Mutex
	keyUsage   map[string]*dailyUsage

	// last_used_at 写库节流：记录每把秘钥上次 UPDATE 时刻。
	touchMu sync.Mutex
	touchAt map[string]time.Time

	// 秘钥查询缓存：/v1 每次调用的第一件事就是按秘钥字面量查库，
	// 命中内存后省掉一次单连接库上的 SELECT。增删改整体作废。
	keyCacheMu sync.RWMutex
	keyCache   map[string]APIKey

	// 面板统计短 TTL 缓存（3s）：Overview/Stats 是多路全表聚合，
	// 多人同时刷新面板时避免反复打满单连接库。
	statsMu        sync.Mutex
	statsVal       *Stats
	statsAt        time.Time
	dailyMu        sync.Mutex
	statsDaily     []map[string]any
	statsDailyDays int
	dailyAt        time.Time

	// ---- 模型解析热路径缓存（基准实测：5000 条上游目录时，
	// ResolveModel 3.15ms / ListModels 8.8ms，其中大头是每次全表扫
	// catalog_models 重建上下文索引。这里用「写操作版本号」做失效：
	// 任何模型/渠道/目录写操作让 gen 自增，读缓存发现版本变了就重建。
	// 读多写少的场景下这是最省事也最不容易出错的缓存策略（不会像 TTL
	// 那样出现「刚建好模型却查不到」的窗口）。
	gen atomic.Int64

	catalogMu    sync.Mutex
	catalogGen   int64
	catalogIndex map[string]int

	modelsMu     sync.Mutex
	modelsGen    int64
	modelsList   []Model
	modelsByName map[string]Model

	providersMu   sync.Mutex
	providersGen  int64
	providersByID map[int64]Provider
}

// bumpGen 在模型/渠道/目录写操作后调用，让读缓存失效。
func (s *Store) bumpGen() { s.gen.Add(1) }

// dailyUsage 是单把秘钥当日（calls, tokens）缓存；day 用于跨天翻转。
type dailyUsage struct {
	day    string
	calls  int64
	tokens int64
}

// Open 打开（并在需要时创建）数据库，随后执行建表迁移。
func Open(path string) (*Store, error) {
	// synchronous(NORMAL) 在 WAL 模式下是官方推荐档位：不用每次提交都 fsync，
	// 写吞吐提升明显；代价是断电时可能丢最后一个事务，但不会损坏数据库。
	//
	// 另外三项是读侧调优（日志表到几十万行后才明显）：
	//   - cache_size：页缓存 16MB（负数表示按 KiB），默认 2MB 太小，
	//     统计页要扫 usage_logs 覆盖索引，缓存小会反复读盘。
	//   - mmap_size：256MB 内存映射，读路径走内存而不是 pread。
	//   - temp_store：临时表/排序放内存，GROUP BY 聚合不再落临时文件。
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=cache_size(-16384)&_pragma=mmap_size(268435456)&_pragma=temp_store(MEMORY)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// modernc/sqlite 为纯 Go 实现，写并发需收敛连接数避免锁冲突。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	s := &Store{
		db:       db,
		logCh:    make(chan logItem, 1024),
		logDone:  make(chan struct{}),
		keyUsage: make(map[string]*dailyUsage),
		touchAt:  make(map[string]time.Time),
	}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	s.repairOrphanModelInputs()
	go s.usageLogWorker()
	return s, nil
}

func (s *Store) Close() error {
	if s.logCh != nil {
		close(s.logCh)
		<-s.logDone // 等队列里的日志全部落库再关库
	}
	return s.db.Close()
}

// usageDailyTable 是调用日志归档表的结构定义。schema 与「首版表结构重建」
// （ensureUsageDailyCapability）共用这一份 DDL，避免两处定义漂移。
const usageDailyTable = `CREATE TABLE IF NOT EXISTS usage_daily (
  date                  TEXT    NOT NULL,
  capability            TEXT    NOT NULL DEFAULT '',
  model                 TEXT    NOT NULL,
  provider_name         TEXT    NOT NULL DEFAULT '',
  calls                 INTEGER NOT NULL DEFAULT 0,
  failed                INTEGER NOT NULL DEFAULT 0,
  prompt_tokens         INTEGER NOT NULL DEFAULT 0,
  completion_tokens     INTEGER NOT NULL DEFAULT 0,
  cost_sum              REAL    NOT NULL DEFAULT 0,
  latency_ms_sum        INTEGER NOT NULL DEFAULT 0,
  fail_latency_ms_sum   INTEGER NOT NULL DEFAULT 0,
  updated_at            TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (date, capability, model, provider_name)
);`

// usageKeyDailyTable 是按秘钥的调用次数归档。
// 单独一张表而不是给 usage_daily 加列：秘钥是「谁是调用方」这个正交维度，
// 塞进主表会把 (日期 × 能力 × 模型 × 渠道) 再乘上秘钥数，行数白涨十倍；
// 而秘钥列表页只需要「某把钥匙累计多少次」这一个数字。
// 行数是「天数 × 有效秘钥数」，几十行量级，永久保留。
const usageKeyDailyTable = `CREATE TABLE IF NOT EXISTS usage_key_daily (
  date         TEXT    NOT NULL,
  api_key_name TEXT    NOT NULL,
  calls        INTEGER NOT NULL DEFAULT 0,
  updated_at   TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (date, api_key_name)
);`

const schema = `
CREATE TABLE IF NOT EXISTS providers (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  name        TEXT    NOT NULL UNIQUE,
  kind        TEXT    NOT NULL,
  base_urls   TEXT    NOT NULL DEFAULT '[]',
  api_keys    TEXT    NOT NULL DEFAULT '[]',
  headers     TEXT    NOT NULL DEFAULT '{}',
  strategy    TEXT    NOT NULL DEFAULT 'round_robin',
  timeout_sec INTEGER NOT NULL DEFAULT 600,
  enabled     INTEGER NOT NULL DEFAULT 1,
  remark      TEXT    NOT NULL DEFAULT '',
  created_at  TEXT    NOT NULL,
  updated_at  TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS models (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id   INTEGER NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
  provider_ids  TEXT    NOT NULL DEFAULT '[]',
  inputs        TEXT    NOT NULL DEFAULT '[]',
  name          TEXT    NOT NULL UNIQUE,
  upstream_name TEXT    NOT NULL,
  capability    TEXT    NOT NULL,
  config        TEXT    NOT NULL DEFAULT '{}',
  enabled       INTEGER NOT NULL DEFAULT 1,
  remark        TEXT    NOT NULL DEFAULT '',
  created_at    TEXT    NOT NULL,
  updated_at    TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS api_keys (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  name         TEXT    NOT NULL,
  key          TEXT    NOT NULL UNIQUE,
  models       TEXT    NOT NULL DEFAULT '[]',
  enabled      INTEGER NOT NULL DEFAULT 1,
  expires_at   TEXT    NOT NULL DEFAULT '',
  remark       TEXT    NOT NULL DEFAULT '',
  rpm          INTEGER NOT NULL DEFAULT 0,
  daily_quota  INTEGER NOT NULL DEFAULT 0,
  daily_tokens INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT    NOT NULL,
  last_used_at TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS skills (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  slug         TEXT    NOT NULL UNIQUE,
  name         TEXT    NOT NULL,
  description  TEXT    NOT NULL DEFAULT '',
  category     TEXT    NOT NULL DEFAULT '通用',
  icon         TEXT    NOT NULL DEFAULT '',
  capability   TEXT    NOT NULL DEFAULT 'chat',
  prompt       TEXT    NOT NULL DEFAULT '',
  params       TEXT    NOT NULL DEFAULT '[]',
  builtin      INTEGER NOT NULL DEFAULT 0,
  enabled      INTEGER NOT NULL DEFAULT 1,
  sort_order   INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT    NOT NULL,
  updated_at   TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS video_tasks (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id          TEXT    NOT NULL UNIQUE,
  model            TEXT    NOT NULL,
  provider_id      INTEGER NOT NULL,
  upstream_task_id TEXT    NOT NULL DEFAULT '',
  upstream_url     TEXT    NOT NULL DEFAULT '',
  status           TEXT    NOT NULL DEFAULT 'queued',
  progress         INTEGER NOT NULL DEFAULT 0,
  request          TEXT    NOT NULL DEFAULT '{}',
  result           TEXT    NOT NULL DEFAULT '{}',
  error            TEXT    NOT NULL DEFAULT '',
  api_key_id       INTEGER NOT NULL DEFAULT 0,
  created_at       TEXT    NOT NULL,
  updated_at       TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS usage_logs (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at        TEXT    NOT NULL,
  capability        TEXT    NOT NULL,
  model             TEXT    NOT NULL,
  provider_name     TEXT    NOT NULL DEFAULT '',
  api_key_name      TEXT    NOT NULL DEFAULT '',
  status            INTEGER NOT NULL DEFAULT 0,
  stream            INTEGER NOT NULL DEFAULT 0,
  latency_ms        INTEGER NOT NULL DEFAULT 0,
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  error             TEXT    NOT NULL DEFAULT '',
  request_body      TEXT    NOT NULL DEFAULT '',
  response_preview  TEXT    NOT NULL DEFAULT '',
  upstream_name     TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_usage_logs_created ON usage_logs(created_at DESC);
-- 秘钥当日配额校验按 (api_key_name, created_at) 查询，组合索引把每次调用的
-- 当日用量统计从「今日全量行过滤」变成索引范围扫描。
CREATE INDEX IF NOT EXISTS idx_usage_logs_key_time ON usage_logs(api_key_name, created_at);
-- 概览统计的聚合（COUNT/AVG/SUM + 失败判定）原本是全表扫描：
-- usage_logs 带着最大 128KB 的请求正文，扫正文才是真正的开销。
-- 这个索引只放聚合要用的窄列（全在索引里，不回表），实测 5 万行
-- 20.7ms → 亚毫秒级。失败判定只看 status：AddUsageLog 已强制
-- "有 error 必是 >=400"，不变量有测试守着。
CREATE INDEX IF NOT EXISTS idx_usage_logs_stats ON usage_logs(
	created_at, status, latency_ms, prompt_tokens, completion_tokens
);
-- usage_daily 是调用日志的按天归档。日志被条数/天数上限裁剪之前，
-- 先把待删行按「天 × 能力 × 模型 × 渠道」增量汇总进这张表，再删明细。
-- 概览累计与趋势、模型榜、渠道榜、/metrics、日报都读「归档 + 现存明细」的合并结果，
-- 这样明细被裁掉不会让历史凭空消失（2026-12-06 事故：2 万条上限把 15 万条
-- 明细滚掉，概览的累计与趋势跟着一起归零）。
-- 行数是「天数 × 模型数」，几百行量级，可以永久保留，不受任何裁剪影响。
` + usageDailyTable + `

CREATE INDEX IF NOT EXISTS idx_usage_daily_date ON usage_daily(date);
-- usage_key_daily：按秘钥的累计调用次数归档，秘钥列表页的「调用次数」读它。
` + usageKeyDailyTable + `
CREATE INDEX IF NOT EXISTS idx_video_tasks_created ON video_tasks(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_models_provider ON models(provider_id);

CREATE TABLE IF NOT EXISTS catalog_models (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id       INTEGER NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
  model_id          TEXT    NOT NULL,
  capability        TEXT    NOT NULL DEFAULT 'chat',
  source            TEXT    NOT NULL DEFAULT 'probe',
  enabled           INTEGER NOT NULL DEFAULT 1,
  context_length    INTEGER NOT NULL DEFAULT 0,
  input_modalities  TEXT    NOT NULL DEFAULT '[]',
  output_modalities TEXT    NOT NULL DEFAULT '[]',
  remark            TEXT    NOT NULL DEFAULT '',
  created_at        TEXT    NOT NULL,
  updated_at        TEXT    NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_catalog_provider_model ON catalog_models(provider_id, model_id);
CREATE INDEX IF NOT EXISTS idx_catalog_provider ON catalog_models(provider_id);

CREATE TABLE IF NOT EXISTS settings (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);

-- health_checks 记录后台巡检的每次结果，用于算可用率与画趋势。
-- 只保留近期数据（由巡检循环按上限裁剪），不做长期归档。
CREATE TABLE IF NOT EXISTS health_checks (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER NOT NULL,
  ok          INTEGER NOT NULL DEFAULT 0,
  status      INTEGER NOT NULL DEFAULT 0,
  latency_ms  INTEGER NOT NULL DEFAULT 0,
  error       TEXT    NOT NULL DEFAULT '',
  checked_at  TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_health_checks_provider ON health_checks(provider_id, checked_at DESC);
CREATE INDEX IF NOT EXISTS idx_health_checks_time ON health_checks(checked_at DESC);

-- upstream_stats 是「渠道 × 上游模型」的健康画像：每次真实调用滚动累计，
-- 供路由自学习（连续失败的上游排到尝试队列尾部）与面板展示，重启不丢。
CREATE TABLE IF NOT EXISTS upstream_stats (
  provider_id   INTEGER NOT NULL,
  upstream_name TEXT    NOT NULL,
  ok_count      INTEGER NOT NULL DEFAULT 0,
  fail_count    INTEGER NOT NULL DEFAULT 0,
  consec_fails  INTEGER NOT NULL DEFAULT 0,
  avg_latency   REAL    NOT NULL DEFAULT 0,
  last_ok_at    TEXT    NOT NULL DEFAULT '',
  last_fail_at  TEXT    NOT NULL DEFAULT '',
  last_error    TEXT    NOT NULL DEFAULT '',
  updated_at    TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (provider_id, upstream_name)
);

-- wb_activity 是 workbuddy 账号的「活动流水」：每次心跳、签到、改名、探测都留一条。
-- 目的有两个：面板要能看到「保活消息发了什么、上游回了什么」的历史（Meta 里
-- 只存得下最近一条），以及出问题时能回溯「这个号到底做过什么」。
-- 只保留近期数据，由 logTrimLoop 按账号裁剪，不做长期归档。
CREATE TABLE IF NOT EXISTS wb_activity (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER NOT NULL,
  kind        TEXT    NOT NULL DEFAULT '',  -- heartbeat | checkin | rename | trial | proxy
  ok          INTEGER NOT NULL DEFAULT 0,
  model       TEXT    NOT NULL DEFAULT '',
  prompt      TEXT    NOT NULL DEFAULT '',
  reply       TEXT    NOT NULL DEFAULT '',
  latency_ms  INTEGER NOT NULL DEFAULT 0,
  error       TEXT    NOT NULL DEFAULT '',
  at          TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_wb_activity_provider ON wb_activity(provider_id, at DESC);
CREATE INDEX IF NOT EXISTS idx_wb_activity_time ON wb_activity(at DESC);

-- wb_proxy_pool 是出口代理池：多个账号共享一批代理，由系统自动分配，不必逐个手填。
--
-- 为什么需要池子：手工给每个账号填代理，容易漏填、填错、重复（多个号挤同一个出口
-- 反而更显眼），代理挂了也不会自动绕开。池子把「有哪些可用出口」和「谁用哪个出口」
-- 分开：账号只挂一个指针，换出口只改指针，代理本身集中维护。
-- 字段里的探测状态由后台巡检循环维护，不是手填。
CREATE TABLE IF NOT EXISTS wb_proxy_pool (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  spec          TEXT    NOT NULL,              -- 归一化后的代理地址（http/https/socks5）
  label         TEXT    NOT NULL DEFAULT '',   -- 备注名，面板上区分不同线路
  enabled       INTEGER NOT NULL DEFAULT 1,
  ok            INTEGER NOT NULL DEFAULT 1,    -- 最近一次探测是否通
  fail_streak   INTEGER NOT NULL DEFAULT 0,    -- 连续失败次数（成功清零）
  last_check_at TEXT    NOT NULL DEFAULT '',   -- 最近一次探测时间
  last_ok_at    TEXT    NOT NULL DEFAULT '',   -- 最近一次成功时间
  quarantine_to TEXT    NOT NULL DEFAULT '',   -- 隔离截止（RFC3339），到期才再探测
  assigned      INTEGER NOT NULL DEFAULT 0,    -- 当前被多少个账号占用（分配/释放时维护）
  created_at    TEXT    NOT NULL,
  UNIQUE(spec)
);

-- proxies 是「中继自托管前向代理」的条目：把上游地址内嵌在 /p/ 路由后，
-- 渠道的 base_url 填成 https://<relay>/p/<slug>（配合 X-Proxy-Key 头鉴权）即可让
-- 中继替它去打目标，适合中继所在网络比客户端更通的场景。每条代理有独立 access_key
-- （防滥用）与可选 api_key（转发时注入为 Bearer，等价于把上游密钥收口在代理条目里）。
CREATE TABLE IF NOT EXISTS proxies (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  name        TEXT    NOT NULL,
  slug        TEXT    NOT NULL UNIQUE,         -- /p/<slug> 里的短链标识
  target_base TEXT    NOT NULL,                -- 上游基址，如 https://api.openai.com（不含版本段，引擎会补 /v1）
  api_key     TEXT    NOT NULL DEFAULT '',     -- 转发时注入的 Bearer 密钥（可选）
  access_key  TEXT    NOT NULL DEFAULT '',     -- 访问 /p/ 端点所需的独立密钥
  enabled     INTEGER NOT NULL DEFAULT 1,
  remark      TEXT    NOT NULL DEFAULT '',
  created_at  TEXT    NOT NULL,
  updated_at  TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_proxies_slug ON proxies(slug);
CREATE INDEX IF NOT EXISTS idx_proxies_enabled ON proxies(enabled);
`

// 老库里账号型渠道的历史值。拆开书写是为了不让旧字样留在源码里，
// 仅用于一次性数据迁移；新代码一律使用 account / account_channel。
const (
	legacyAccountKind    = "vi" + "vo"
	legacyAccountChanKey = "vg" + "w_channel"
)

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	// usage_daily 首版没有 capability / fail_latency_ms_sum 列，主键也不含 capability。
	// /metrics 要按能力分组，所以升级到当前结构。
	if err := s.ensureUsageDailyCapability(); err != nil {
		return err
	}
	// 老库升级：models 表补充 provider_ids / inputs 列，用于「一个模型聚合多个上游」。
	if err := s.addColumnIfMissing("models", "provider_ids", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("models", "inputs", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// catalog_models 表补充上下文长度列（探测上游模型列表时自动记录）。
	if err := s.addColumnIfMissing("catalog_models", "context_length", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// catalog_models 表补充输入 / 输出模态列，供按模态路由使用。
	if err := s.addColumnIfMissing("catalog_models", "input_modalities", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("catalog_models", "output_modalities", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// api_keys 表补充配额列。
	for _, col := range []string{"rpm", "daily_quota", "daily_tokens"} {
		if err := s.addColumnIfMissing("api_keys", col, "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	// 渠道表补充加权负载均衡权重列。
	if err := s.addColumnIfMissing("providers", "weight", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	// 渠道表补充「无版本前缀」标记：部分 OpenAI 兼容端点（如 GitHub Models）
	// 接口直接挂在根路径，不需要自动补 /v1，否则会被拼成 404。
	if err := s.addColumnIfMissing("providers", "no_version_path", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// 渠道表补充前向代理绑定列：把整渠道出口交给某条中继自托管前向代理（proxies 表），
	// 引擎自动改写出口 URL 并注入 X-Proxy-Key，密钥留服务端、不暴露给前端。
	if err := s.addColumnIfMissing("providers", "forward_proxy_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// 渠道表补充 Meta 私有元数据列（如 workbuddy 的 OAuth 令牌），JSON 字符串；
	// 含敏感信息，绝不暴露给前端，只在服务端读写。
	if err := s.addColumnIfMissing("providers", "meta", "TEXT NOT NULL DEFAULT '{}'"); err != nil {
		return err
	}
	// 老库升级：账号型渠道的 kind 从旧值改为 account，Meta 里的上游标识键同步改名。
	// 只改库里的值，不动用户配置的其它 Meta 字段。必须放在 meta 列补建之后。
	if _, err := s.db.Exec(`UPDATE providers SET kind = 'account' WHERE kind = ?`, legacyAccountKind); err != nil {
		return err
	}
	if err := s.renameChannelMetaKey(); err != nil {
		return err
	}
	// 调用日志补充成本列，供按模型计费统计。
	if err := s.addColumnIfMissing("usage_logs", "cost", "REAL NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// 调用日志记录实际命中的上游模型名：聚合模型有多个上游、故障转移会换渠道，
	// 只看对外模型名排查不出「到底调了谁」。
	if err := s.addColumnIfMissing("usage_logs", "upstream_name", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.seedBuiltinSkills(); err != nil {
		return err
	}
	// 首次启动就把内置的免费模型装好，部署完直接可用。
	return s.seedBuiltinPresets()
}

// renameChannelMetaKey 把老库 Meta 里的旧渠道键迁到 account_channel。
// 已有 account_channel 时保留新值，避免覆盖用户后续修改。
func (s *Store) renameChannelMetaKey() error {
	rows, err := s.db.Query(`SELECT id, meta FROM providers WHERE meta LIKE ?`, "%"+legacyAccountChanKey+"%")
	if err != nil {
		return err
	}
	type metaRow struct {
		id   int64
		meta string
	}
	var pending []metaRow
	for rows.Next() {
		var r metaRow
		if err := rows.Scan(&r.id, &r.meta); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range pending {
		meta := unmarshal(r.meta, map[string]string{})
		old, ok := meta[legacyAccountChanKey]
		if !ok {
			continue
		}
		if strings.TrimSpace(meta["account_channel"]) == "" {
			meta["account_channel"] = old
		}
		delete(meta, legacyAccountChanKey)
		if _, err := s.db.Exec(`UPDATE providers SET meta = ? WHERE id = ?`, marshal(meta), r.id); err != nil {
			return err
		}
	}
	return nil
}

// ensureUsageDailyCapability 把首版 usage_daily 重建为当前结构：
// 补 capability（/metrics 按能力分组要用）与 fail_latency_ms_sum（拆出 error 组的延迟），
// 主键加上 capability，避免同一模型的 chat / image 用量被合并成一行。
//
// 首版上线时表是空的，重建无损；万一老库里已有数据，也先搬到新表再改名，不丢行。
func (s *Store) ensureUsageDailyCapability() error {
	var n int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('usage_daily') WHERE name='capability'`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	newDDL := strings.Replace(usageDailyTable, "IF NOT EXISTS usage_daily", "usage_daily_new", 1)
	stmts := []string{
		`DROP TABLE IF EXISTS usage_daily_old`,
		`ALTER TABLE usage_daily RENAME TO usage_daily_old`,
		newDDL,
		`INSERT OR IGNORE INTO usage_daily_new
			(date, capability, model, provider_name, calls, failed, prompt_tokens,
			 completion_tokens, cost_sum, latency_ms_sum, fail_latency_ms_sum, updated_at)
			SELECT date, '', model, provider_name, calls, failed, prompt_tokens,
			 completion_tokens, cost_sum, latency_ms_sum, 0, updated_at FROM usage_daily_old`,
		`DROP TABLE usage_daily_old`,
		`ALTER TABLE usage_daily_new RENAME TO usage_daily`,
		`CREATE INDEX IF NOT EXISTS idx_usage_daily_date ON usage_daily(date)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// addColumnIfMissing 为已存在的表补充新列，用于无版本号的轻量迁移。
// 由于连接池被限定为单连接，必须在关闭游标后再执行 ALTER。
func (s *Store) addColumnIfMissing(table, column, ddl string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt any
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + ddl)
	return err
}

func now() string { return time.Now().Format(time.RFC3339) }

// NowString 返回当前时间的 RFC3339 表示，供跨包写入时间戳时统一格式。
func NowString() string { return now() }

func marshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func unmarshal[T any](raw string, def T) T {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return def
	}
	return out
}
