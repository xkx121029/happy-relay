// 与后端 internal/api 面板接口一一对应的类型与调用封装。

import type { AgentStreamHandlers } from './agent/types'

/** 意图路由：一条「意图 → 模型」规则 */
export interface IntentRule {
  name: string
  description: string
  model: string
  tier?: string
}

/** 意图路由配置 */
export interface IntentConfig {
  enabled: boolean
  judge_model: string
  default_model: string
  rules: IntentRule[]
  prompt: string
  max_chars: number
}

/** 意图路由可选模型清单 */
export interface IntentOption {
  name: string
  tier?: string
  capability: string
  builtin: boolean
  enabled?: boolean
}

/** workbuddy 渠道派生的授权摘要（不含任何令牌） */
export interface WBAuthInfo {
  authorized: boolean
  /** 有等待中的登录 state（已拿授权链接，还没 poll 到令牌） */
  logging_in?: boolean
  realm?: string
  nickname?: string
  uid?: string
  domain?: string
  /** 最近一次每日签到成功的日期（YYYY-MM-DD，北京时区），空 = 从未签到 */
  last_checkin?: string
  /** 观察期截止时间（RFC3339）；in_trial 为 true 时该渠道不参与生产路由 */
  trial_until?: string
  in_trial?: boolean
  /** 上游已判定该账号受限（403 code=11140），渠道启用但会被路由摘出 */
  restricted_at?: string
  restricted_reason?: string
  /** 最近一次上线探测通过的时间 */
  verified_at?: string
  /** 上游已作废 refresh token（invalid_grant: revoked），自动续期已停止，只能重新授权 */
  auth_invalid?: boolean
  auth_invalid_at?: string
  auth_invalid_reason?: string
  /** 出口代理（口令已打码） */
  proxy?: string
}

/** 「账号养成进展」的单个账号快照（概览页用） */
/** TRAE 签到账号（token 已打码） */
export interface TraeAccount {
  id: number
  name: string
  remark: string
  token_mask: string
  device_id: string
  req_source: number
  req_source_label: string
  enabled: boolean
  checked_today: boolean
  last_checkin: string
  checkin_ok: number
  credits: number
  credits_at: string
  /** 该账号没有签到活动，已永久跳过 */
  checkin_off: boolean
  checkin_off_why: string
  /** 登录态已过期（业务码 1001），当天暂停，需更新 token */
  token_dead: boolean
  created_at: string
  // ---------- 官方授权流账号特有 ----------
  /** realm：cn / global（空 = 手动添加的老账号） */
  realm: string
  /** 授权回传的 TRAE 账号昵称 */
  account_name: string
  /** TRAE 账号 UID */
  uid: string
  /** token 过期时间（RFC3339；空 = 手动号，不知道） */
  expires_at: string
  /** 有 refresh token = 授权流账号，token 临期自动续期 */
  has_refresh: boolean
  /** 累计续期成功次数 */
  renew_ok: number
  /** 积分包明细快照（宽松解析，可能为空数组） */
  credit_packs: { name: string; credits: number; total: number; expire: string }[]
  /** 剩余积分不足预警线（1000），该去官网充值了 */
  low_credits: boolean
}

/** TRAE 在售商品（官网实时，¥ 计价；kind=subscription 订阅 / credits 积分包） */
export interface TraeProduct {
  id: string
  name: string
  price: string
  currency: number
  kind: 'subscription' | 'credits'
  type: number
  period?: string
  credits?: number
}

export interface WbAccountStage {
  provider_id: number
  name: string
  nickname?: string
  uid?: string
  realm: 'cn' | 'global'
  /** unauthorized 未授权 | restricted 已受限 | autolock 4028 风控锁定 | disabled 已停用 | trial 观察期 | active 在池 */
  stage: string
  enabled: boolean
  trial_until?: string
  trial_days_left: number
  trial_total_days: number
  /** 0~1，已走过观察期的比例 */
  trial_progress: number
  verified_at?: string
  restricted_at?: string
  restricted_reason?: string
  /** 4028 渠道风控自动锁定：到期自动恢复，渠道保持启用、令牌照常续期 */
  auto_lock_until?: string
  auto_lock_reason?: string
  last_checkin?: string
  checkin_today: boolean
  /** 上游本来没有签到活动（如国际版），已永久跳过自动签到 */
  checkin_off: boolean
  checkin_off_why?: string
  /** 出口代理来自代理池的条目 ID（空 = 手工指定） */
  proxy_pool_id?: string
  heartbeat_on: boolean
  heartbeat_last?: string
  heartbeat_next?: string
  /** 上游最近一次回复摘要 */
  heartbeat_reply?: string
  heartbeat_ok: number
  heartbeat_fail: number
  /** 改名前昵称（如手机号打码 974****3） */
  nickname_prev?: string
  /** 当前昵称是否由本系统生成 */
  nickname_auto: boolean
  renamed_at?: string
  /** 已排期、尚未执行的改名时间 */
  rename_next?: string
  rename_on: boolean
  rename_off: boolean
  rename_err?: string
  proxy?: string
  credits_remain: number
  credits_size: number
  credits_ok: boolean
  /** 派猫猫旅行：traveling 在途 | claimed 归来已领 | limit 今日领满 | error 异常 */
  travel_on: boolean
  travel_state?: string
  travel_last_msg?: string
  travel_last_at?: string
  /** 最近一次到账积分 */
  travel_credit?: string
  /** 累计领取次数 */
  travel_total: number
  /** 在途时预计到达（Unix 秒） */
  travel_arrive_at?: number
  travel_location?: string
  /** 成长计划：小猫与任务领取进展 */
  growth_buddy_name?: string
  growth_buddy_rarity?: string
  growth_claimed: number
  growth_last_msg?: string
  growth_off: boolean
  growth_off_why?: string
  /** 上游没有该活动 → 已永久跳过 */
  travel_off: boolean
  travel_off_why?: string
  /** 今天被路由调用过几次 */
  calls_today: number
}

/** wb-auth-poll 的响应：pending 还没登录完；ok 授权完成 */
export interface WBAuthPollResult {
  status: 'pending' | 'ok'
  detail?: string
  account?: { nickname?: string; uid?: string; realm?: string; domain?: string }
  imported?: number
  import_error?: string
}

/** workbuddy 凭据文件导入的结果（只含派生摘要，不含任何令牌） */
export interface WBCredImportResult {
  status: string
  created: boolean
  provider_id: number
  name: string
  /** 批量导入时回显的原始文件名 */
  file?: string
  /** 新建渠道才有：这个号什么时候改名 / 开始活跃（单位：分钟/小时） */
  schedule?: { rename_in_min: number; active_in_min: number; trial_in_hour: number }
  account: {
    nickname?: string
    uid?: string
    enterprise_id?: string
    realm?: string
    domain?: string
    expires_at?: number
  }
  imported: number
  warning?: string
  credits?: { remain: number; used: number; size: number; packs: number }
}

/** 批量导入的单条结果 */
export interface WBCredBatchItem {
  file: string
  ok: boolean
  error?: string
  result?: WBCredImportResult
}

/** 批量导入的汇总 */
export interface WBCredBatchResult {
  status: string
  total: number
  created: number
  updated: number
  failed: number
  items: WBCredBatchItem[]
}

/** 账号详情里的单条模型 */
export interface WbDetailModel {
  id: number
  model_id: string
  capability: string
  enabled: boolean
  source: string
  context_length: number
  remark: string
}

/** 账号活动流水的一条（心跳/签到/改名/探测/代理） */
export interface WbActivity {
  id: number
  provider_id: number
  /** heartbeat | checkin | rename | trial | proxy */
  kind: string
  ok: boolean
  model?: string
  /** 发出去的内容（心跳才有） */
  prompt?: string
  /** 上游回复摘要 */
  reply?: string
  latency_ms?: number
  error?: string
  at: string
}

/** 账号完整档案（详情页一次性拿全） */
export interface WbAccountDetail {
  account: WbAccountStage
  upstream: {
    kind: string
    name: string
    remark: string
    base_urls: string[]
    chat_url: string
    origin: string
    realm: string
    domain: string
    uid: string
    enterprise_id: string
    authorized: boolean
    /** 凭据文件 / 网页授权 / 手动添加 */
    add_method: string
    token_expire_at: number
    has_refresh: boolean
  }
  proxy: { on: boolean; masked: string; host: string; scheme: string; mode?: string }
  heartbeat: {
    on: boolean
    next?: string
    last?: string
    last_reply?: string
    ok: number
    fail: number
    interval_min: number
  }
  rename: {
    current?: string
    prev?: string
    auto: boolean
    renamed_at?: string
    next?: string
    on: boolean
    off: boolean
    err?: string
  }
  models: WbDetailModel[]
  credits?: WBCreditEntry
  stats: {
    calls_today: number
    activity_today: number
    heartbeat_ok: number
    heartbeat_fail: number
  }
  activity: WbActivity[]
}

/** 出口探测结果 */
export interface WbEgressProbe {
  ok: boolean
  status: number
  latency_ms: number
  /** direct / socks5 / http */
  via: string
  egress_ip?: string
  error?: string
}

/** 代理池里的一条出口线路 */
export interface WbProxyEntry {
  id: number
  /** 归一化代理地址（口令已在展示层打码前由后端脱敏输出） */
  spec: string
  label: string
  enabled: boolean
  /** 最近一次探测是否通 */
  ok: boolean
  fail_streak: number
  last_check_at?: string
  last_ok_at?: string
  /** 隔离截止时间（RFC3339）；探测失败的冷静期，到期才再试 */
  quarantine_to?: string
  /** 当前被多少个账号占用 */
  assigned: number
  created_at: string
}

/** 一次探活的结果 */
export interface WbProxyProbeResult {
  id: number
  spec: string
  label: string
  ok: boolean
  latency_ms: number
  error?: string
}

/** workbuddy 单个渠道的积分快照 */
export interface WBCreditEntry {
  provider_id: number
  name: string
  nickname?: string
  /** cn | global */
  realm: string
  remain: number
  used: number
  size: number
  packages: number
  ok: boolean
  error?: string
  checked_at: string
}

/** workbuddy 积分汇总：国内版 / 国际版两个总统计 + 明细 */
export interface WBCreditsReport {
  realms: Record<
    'cn' | 'global',
    { remain: number; used: number; size: number; accounts: number; ok: number }
  >
  accounts: WBCreditEntry[]
  checked_at?: string
}

export interface Provider {
  id: number
  name: string
  kind: string
  base_urls: string[]
  api_keys: string[]
  headers: Record<string, string>
  strategy: string
  timeout_sec: number
  enabled: boolean
  remark: string
  /** 上游接口直接挂在根路径、没有 /v1 版本前缀（如 GitHub Models） */
  no_version_path?: boolean
  /** 模型目录的相对路径（如 /api/web/llm/v2/model_catalog）；留空按协议默认 <base>/models */
  models_path?: string
  /** kind=account 时走哪家上游（autoclaw / dumate / qoder …） */
  account_channel?: string
  /** 绑定的前向代理 id（proxies 表）；>0 时整渠道出口走中继 /p/<slug>，访问密钥由服务端注入，前端不感知 */
  forward_proxy_id?: number
  created_at: string
  updated_at: string
  model_count?: number
  /** workbuddy 渠道的官方授权状态（服务端从私有 Meta 派生，不含令牌） */
  wb_auth?: WBAuthInfo
  /** 渠道被自动禁用（凭据失效/额度耗尽）时的摘要；undefined 表示正常 */
  auto_ban?: AutoBanInfo
}

/** 渠道自动禁用摘要（服务端派生，不含任何密钥） */
export interface AutoBanInfo {
  since: string
  reason: string
  /** auth（凭据失效）| quota（额度耗尽） */
  kind: string
}

export interface ResponseMap {
  task_id?: string
  status?: string
  progress?: string
  video_url?: string
  image_url?: string
  content?: string
  error?: string
  status_map?: Record<string, string>
  success_value?: string
  pending_value?: string
  failed_value?: string
}

export interface TemplateSpec {
  method?: string
  path?: string
  headers?: Record<string, string>
  body?: Record<string, any>
  query?: Record<string, string>
  response?: ResponseMap
}

export interface ModelConfig {
  system_prompt?: string
  defaults?: Record<string, any>
  /** 绑定多个渠道时的调度方式：failover（默认）| round_robin | random */
  route_strategy?: string
  /** 一次调用最多尝试多少个渠道，0/缺省=跟随全局设置（默认不限） */
  failover_max_providers?: number
  /** 模型档位，供 auto 自动按任务难度挑选：light | standard | pro */
  tier?: string
  /** 智力分：主模型测评给出的 0-100 综合分，0/缺省表示未测评；auto 同档位内优先选高分 */
  intelligence?: number
  /** 最近一次智力测评时间（RFC3339） */
  benchmarked_at?: string
  /** 图片请求体组装模式：standard（默认）| extra_body（Agnes 等要求放进 extra_body） */
  image_mode?: string
  /** 上下文窗口（token）。留空时回退到模型库探测值，再按上游模型名推断 */
  context_length?: number
  /** 显式声明该模型不支持思考，覆盖自动识别结果 */
  reasoning_disabled?: boolean
  /** 手动指定支持的思考档位（off|minimal|low|medium|high），留空按上游模型名自动识别 */
  reasoning_levels?: string[]
  /** 手动指定上游方言：reasoning_effort|thinking_toggle|anthropic_thinking|gemini_thinking */
  reasoning_dialect?: string
  /** 默认思考档位：客户端没指定时生效 */
  reasoning_default?: string
  /** 声明思考关不掉：对外不提供 off 档，也不向上游注入思考参数 */
  reasoning_always_on?: boolean
  /** 限速（仅对对外模型生效，0 表示不限制）。 */
  rpm?: number
  /** 每分钟 token 上限（按实际消耗累加），0 表示不限制。 */
  tpm?: number
  /** 每 1K 输入 token 价格。 */
  price_in?: number
  /** 每 1K 输出 token 价格。 */
  price_out?: number
  /** 每张生成图片价格。 */
  price_image?: number
  /** 缓存命中 token 单价（每 1K）。0 / 留空 = 不计这部分，成本口径与旧版一致。 */
  price_cache_read?: number
  /** 缓存写入 token 单价（每 1K）。0 / 留空 = 不计这部分。 */
  price_cache_write?: number
  chat?: TemplateSpec | null
  image?: TemplateSpec | null
  video?: TemplateSpec | null
  video_query?: TemplateSpec | null
}

/** 一个上游输入：某渠道下的某个具体上游模型 */
export interface ModelInput {
  provider_id: number
  upstream_name: string
  /** 智能调度手动权重：有效延迟=均延迟÷权重，>1 更受优选青睐，<1 惩罚；留空=1 */
  weight?: number
  /** 支持的输入模态，如 ["text","image"]；留空自动推断 */
  input_modalities?: string[]
  /** 产出的输出模态，如 ["text"]；留空自动推断 */
  output_modalities?: string[]
}

/** WorkBuddy 聚合建模：可选渠道 */
export interface WBAggProviderOpt {
  id: number
  name: string
  enabled: boolean
  authorized: boolean
}
/** WorkBuddy 聚合建模：可选上游模型（model_id 已按渠道归组） */
export interface WBAggModelOpt {
  model_id: string
  capability: string
  /** 有多少个 WorkBuddy 渠道的模型库里有它 */
  providers: number
}
export interface WBAggOptions {
  providers: WBAggProviderOpt[]
  models: WBAggModelOpt[]
}
/** apply=false 时返回的计划：本次会新增哪些「渠道 × 上游模型」组合 */
export interface WBAggPlan {
  name: string
  exists: boolean
  providers: WBAggProviderOpt[]
  upstream_names: string[]
  inputs: ModelInput[]
  existing_count: number
  total_count: number
}
export interface WBAggResult {
  ok: boolean
  created: boolean
  added: number
  model: Model
}

/** 内置模型预设：选好渠道即开箱可用 */
/** 免费模型实时识别结果 */
export interface FreeModelView {
  provider_id: number
  provider_name: string
  provider_kind: string
  model_id: string
  capability: string
  context_length?: number
  daily_limit?: number
  free_reason: string
}

export interface FreeScanReport {
  scanned: number
  free_count: number
  providers: {
    provider: { id: number; name: string; kind: string }
    ok: boolean
    error?: string
    models: FreeModelView[]
  }[]
  free_models: FreeModelView[]
}

export interface FreeImportReport {
  provider: { id: number; name: string }
  free_count: number
  created_count: number
  existed_count: number
  created: string[]
  existed: string[]
  failed: string[]
}

export interface ModelPreset {
  id: string
  name: string
  /** 需要绑定哪种渠道类型 */
  provider_kind: string
  provider_name: string
  upstream_name: string
  capability: string
  context_length?: number
  input_modalities: string[]
  output_modalities: string[]
  free: boolean
  description: string
  default_params?: Record<string, any>
  video?: boolean
  /** 该平台的内置入口地址（OpenAI 兼容类平台自带，无需手填） */
  provider_base_url?: string
  /** 申请该平台 API Key 的地址 */
  signup_url?: string
  /** 开通前置条件提示（实名认证、绑阿里云账号等） */
  provider_note?: string
  /** 上游接口无 /v1 版本前缀（如 GitHub Models），创建渠道时需要带上 */
  no_version_path?: boolean
  /** 开通该平台是否需要实名认证（大陆平台普遍要求，海外平台基本免实名） */
  realname_required?: boolean
}

/**
 * 思考等级能力：服务端按「渠道类型 + 上游模型名」识别，客户端据此决定
 * 要不要给用户展示思考强度选项。不支持时该字段整个不出现。
 */
export interface ReasoningSpec {
  supported: boolean
  /** 上游方言，仅用于排障展示 */
  dialect?: string
  /** 支持的规范档位（off|minimal|low|medium|high），按强弱排序 */
  levels: string[]
  /** 默认档位 */
  default?: string
  /** levels=真的能分档；toggle=只有开关，中间档位会被降级成「开」 */
  granularity?: 'levels' | 'toggle'
  /** 原生推理模型：思考恒开，关不掉也调不了档 */
  always_on?: boolean
  /** 识别依据，面板用来解释判定来源 */
  source?: string
}

export interface Model {
  id: number
  provider_id: number
  /** 绑定的渠道列表（有序，首个为默认），失败时按策略自动切换 */
  provider_ids: number[]
  /** 上游输入列表：每个输入是一个「渠道 + 上游模型」组合 */
  inputs: ModelInput[]
  provider_name?: string
  provider_kind?: string
  name: string
  upstream_name: string
  capability: string
  config: ModelConfig
  /** 模型库中探测到的上下文长度，只读回退值 */
  catalog_context_length?: number
  /** 思考等级能力，由服务端按渠道类型 + 上游模型名识别；不支持时不返回该字段 */
  reasoning?: ReasoningSpec
  enabled: boolean
  /** 当前是否可用（至少绑定一个可调通的渠道）；?all=1 时附带 */
  usable?: boolean
  remark: string
  created_at: string
  updated_at: string
}

/** 模型库条目：渠道探测到或手工登记的上游模型，仅作配置候选，不直接对外 */
export interface CatalogModel {
  id: number
  provider_id: number
  provider_name?: string
  provider_kind?: string
  model_id: string
  capability: string
  source: string
  enabled: boolean
  remark: string
  created_at: string
  updated_at: string
  /** 探测到的上下文窗口（token），0 或缺失表示未知 */
  context_length?: number
  /** 上游模型的输入/输出模态，如 ["text","image"] / ["text"] */
  input_modalities?: string[]
  output_modalities?: string[]
  /** 被多少个对外模型引用 */
  used_by?: number
}

export interface APIKey {
  id: number
  name: string
  key: string
  models: string[]
  enabled: boolean
  expires_at: string
  remark: string
  created_at: string
  last_used_at: string
  /** 配额，0 表示不限制 */
  rpm: number
  daily_quota: number
  daily_tokens: number
  calls?: number
}

/** 渠道健康状态（引擎熔断） */
export interface ProviderHealth {
  provider_id: number
  open: boolean
  fails: number
  remain_sec: number
  last_error?: string
}

export interface ModelStat {
  model: string
  calls: number
  failed: number
  tokens: number
  avg_latency_ms: number
}

export interface ProviderStat {
  provider: string
  calls: number
  failed: number
  avg_latency_ms: number
}

export interface ModelDayPoint {
  date: string
  model: string
  calls: number
  failed: number
  tokens: number
}

export interface StatsReport {
  days: number
  by_model: ModelStat[]
  by_provider: ProviderStat[]
  by_day: { date: string; total: number; failed: number }[]
  /** 按「模型 × 日」展开的调用时序，只含调用量最高的若干个模型 */
  model_daily?: ModelDayPoint[]
}

export interface SkillParam {
  key: string
  label: string
  type: string
  default?: string
  options?: string[]
  placeholder?: string
}

export interface Skill {
  id: number
  slug: string
  name: string
  description: string
  category: string
  icon: string
  capability: string
  prompt: string
  params: SkillParam[]
  builtin: boolean
  enabled: boolean
  sort_order: number
  created_at: string
  updated_at: string
}

/** 自动聚合计划：给已有上游补模态声明 */
export interface AggDeclareItem {
  key: string
  model_id: number
  model_name: string
  provider_id: number
  provider_name: string
  upstream_name: string
  modalities: string[]
}

/** 自动聚合计划：新建聚合模型（视觉主上游 + 纯文本故障转移） */
export interface AggCreateItem {
  key: string
  name: string
  provider_id: number
  provider_name: string
  upstream_name: string
  modalities: string[]
  failovers: string[]
}

/** 模型状态面板：路由预览里的一条目标（干跑真实选路管线的结果） */
export interface RoutePreviewTarget {
  provider_id: number
  provider_name: string
  provider_kind: string
  upstream_name: string
  config_rank: number
  final_rank: number
  tried: boolean
  blocked?: string
  demoted?: boolean
  sunk?: boolean
  wb_credit?: number
  /** 手动调度权重（1 = 未配置） */
  weight?: number
  ok_count: number
  fail_count: number
  success_rate: number
  consec_fails: number
  avg_latency_ms: number
  last_ok_at?: string
  last_fail_at?: string
  last_error?: string
}

/** 被可用性过滤挡在门外的绑定渠道及原因 */
export interface RoutePreviewExcluded {
  provider_id: number
  provider_name: string
  reason: string
}

/** 模型路由预览：智能优选排序结果 + 各目标画像 */
export interface RoutePreview {
  model_id: number
  model_name: string
  strategy: string
  balance_mode: string
  targets: RoutePreviewTarget[]
  excluded?: RoutePreviewExcluded[]
  excluded_note?: string
}

/** 上游健康画像：渠道 × 上游 的累计调用统计（持久化 + 内存合并） */
export interface UpstreamStat {
  provider_id: number
  provider_name?: string
  provider_kind?: string
  upstream_name: string
  ok_count: number
  fail_count: number
  consec_fails: number
  avg_latency_ms: number
  success_rate?: number
  last_ok_at?: string
  last_fail_at?: string
  last_error?: string
  updated_at?: string
}

/** AI 建模：主 AI 产出的模型草案（store.Model 形状，可直接保存） */
export interface AIModelDraft {
  name: string
  upstream_name: string
  capability: string
  remark: string
  enabled: boolean
  inputs: ModelInput[]
  config: { route_strategy?: string; [k: string]: any }
}

/** AI 建模响应 */
export interface AICreateResponse {
  reply: string
  models: AIModelDraft[]
  warnings: string[]
  system_model: string
  latency_ms: number
  usage?: { prompt_tokens: number; completion_tokens: number }
}

export interface UsageLog {
  id: number
  created_at: string
  capability: string
  model: string
  provider_name: string
  api_key_name: string
  status: number
  stream: boolean
  latency_ms: number
  prompt_tokens: number
  completion_tokens: number
  cost?: number
  error: string
  request_body?: string
  response_preview?: string
  upstream_name?: string
}

export interface VideoTask {
  id: string
  object: string
  model: string
  /** 实际命中的上游渠道（面板调试台返回） */
  provider?: string
  status: string
  progress: number
  created_at: string
  updated_at: string
  video_url?: string
  image_url?: string
  error?: { message: string; type: string }
}

export interface Stats {
  providers: number
  models: number
  keys: number
  skills: number
  today_calls: number
  total_calls: number
  success_rate: number
  avg_latency_ms: number
  prompt_tokens: number
  completion_tokens: number
  failed_calls: number
  today_tokens: number
  avg_daily_tokens: number
}

export interface OptionItem {
  value: string
  label: string
  hint?: string
  endpoint?: string
}

export interface VideoPreset {
  name: string
  description: string
  capability: string
  video?: TemplateSpec
  video_query?: TemplateSpec
}

/** 服务端运行参数：面板里改完即刻生效，无需重启。 */
export interface RuntimeOptions {
  max_log_rows: number
  log_body: boolean
  /** 单条日志请求/响应体的记录上限（KB），超出截断 */
  log_body_limit_kb: number
  stream_smooth: boolean
  stream_rate: number
  heartbeat_sec: number
  /** 流式抢发时补写的 SSE 注释填充量（KB），0 关闭。专治不理会 X-Accel-Buffering 的缓冲型反代 */
  stream_pad_kb: number
  /** 长输出保障：非流式请求里思考吃满 max_tokens 致正文为空时，降一档思考重试一次 */
  reasoning_fallback: boolean
  video_poll_sec: number
  cache_ttl: number
  alert_enabled: boolean
  alert_min_fails: number

  /** 全局上游请求兜底超时（秒），渠道未单独配置时生效 */
  request_timeout_sec: number
  /** 一次调用最多尝试多少个渠道，0 表示不限（遍历所有渠道后再汇总报错） */
  failover_max_providers: number
  /** 调用日志按天保留天数，0 表示不按天清理 */
  log_retention_days: number

  // ---- 无人值守：健康巡检 ----
  health_enabled: boolean
  health_interval: number
  health_recover: boolean
  health_keep: number
  health_timeout: number

  // ---- 无人值守：日报与预警 ----
  report_enabled: boolean
  report_hour: number
  report_fail_rate: number
  report_key_days: number

  // ---- 无人值守：自动备份 ----
  backup_auto_enabled: boolean
  backup_auto_hour: number
  backup_auto_keep: number

  // ---- 无人值守：WorkBuddy 模型库自动更新 ----
  wb_catalog_auto: boolean
  /** 刷新间隔（小时，1-168） */
  wb_catalog_interval_h: number

  // ---- 无人值守：负载再平衡 ----
  /** off | prefer_fast | prefer_healthy */
  balance_mode: string
  balance_bad: number

  // ---- 通知：邮件 ----
  email_enabled: boolean
  email_host: string
  email_port: number
  email_user: string
  email_from: string
  email_to: string
  email_insecure: boolean
  /** 库里是否已存 SMTP 密码（密码本身不回传） */
  has_email_pass: boolean

  /** 面板对外地址，用于通知里回链 */
  public_url: string
}

/** 自检项的严重程度。 */
export type CheckLevel = 'ok' | 'warn' | 'error'

export interface CheckItem {
  id: string
  level: CheckLevel
  title: string
  detail?: string
  hint?: string
  related?: string[]
}

export interface SelfCheck {
  checked_at: string
  ok_count: number
  warn_count: number
  error_count: number
  items: CheckItem[]
}

/** 一条渠道巡检记录。 */
export interface HealthCheck {
  id: number
  provider_id: number
  ok: boolean
  status: number
  latency_ms: number
  error?: string
  checked_at: string
}

/** 某渠道的可用率摘要。 */
export interface ProviderUptime {
  provider_id: number
  total: number
  ok_count: number
  /** 可用率百分比；无样本时为 -1 */
  uptime: number
  avg_latency_ms: number
  last_ok: boolean
  last_at?: string
  last_error?: string
  consecutive_fails: number
}

export interface RuntimeInfo {
  /** 当前生效值 */
  values: RuntimeOptions
  /** 环境变量等启动配置提供的默认值 */
  defaults: RuntimeOptions
}

/** 首次进入面板时的引导状态：内置免费渠道、模型与 API Key 情况。 */
export interface SetupStatus {
  seeded: boolean
  provider_id: number
  provider_name: string
  provider_kind: string
  models: string[]
  /** 内置渠道还没有 API Key，需要用户填写 */
  needs_key: boolean
  signup_url: string
  /** 已启用的访问秘钥数量，为 0 时引导顺手创建一个 */
  access_keys: number
}

export interface Meta {
  kinds: OptionItem[]
  capabilities: OptionItem[]
  strategies: OptionItem[]
  video_presets: VideoPreset[]
  settings: Record<string, string>
  runtime?: RuntimeInfo
  /** 内置的免费模型预设 */
  model_presets?: ModelPreset[]
  /** 上游平台模板：一键填入入口地址与必需请求头 */
  provider_presets?: ProviderPreset[]
}

/** 上游平台模板（逆向 / 聚合类上游的真实端点与客户端标识头） */
export interface ProviderPreset {
  id: string
  name: string
  kind: string
  base_url: string
  headers?: Record<string, string>
  no_version_path?: boolean
  /** 该平台要填什么凭据 */
  credential: string
  models?: string[]
  models_path?: string
  /** 账号类上游标识（kind=account 时使用） */
  account_channel?: string
  note?: string
  signup_url?: string
  /** 当前接不了（需要请求签名或自定义协议） */
  unsupported?: boolean
  unsupported_reason?: string
  /** 站内登录方式：sms 短信 / device 设备码 / browser 网页内授权 / manual 粘贴凭据 */
  login_mode?: 'sms' | 'device' | 'browser' | 'manual'
  /** manual 模式下要粘贴的凭据字段 */
  credential_fields?: PresetCredentialField[]

  // ---- magpie 导入的厂商预设专用 ----
  /** 厂商来源分类：vendor 官方 / relay 聚合 / local 本地 / remote 远程 / subscription 订阅账号（办公客户端类留空） */
  vendor_kind?: 'vendor' | 'relay' | 'local' | 'remote' | 'subscription' | ''
  /** 图标标识（claude-color / openai …） */
  icon?: string
  /** 添加面板短名 */
  short?: string
  /** 原生 Anthropic Messages 端点（同厂商亦支持 Claude 协议时） */
  anthropic_url?: string
  /** OpenAI Responses API 端点 */
  responses_url?: string
  /** 厂商官网 */
  website?: string
  /** 本地服务无需密钥 */
  no_key?: boolean
}

export interface PresetCredentialField {
  key: string
  label: string
  placeholder?: string
  secret?: boolean
  required?: boolean
}

/** 账号类渠道登录态（不含令牌） */
export interface AccountState {
  provider_id: number
  name: string
  enabled: boolean
  channel: string
  logged_in: boolean
  can_refresh: boolean
  user_id?: string
  user_name?: string
  expires_at?: string
  expiring_soon?: boolean
  need_relogin?: boolean
  token_len?: number
  // ---- 每日签到 ----
  checkin_supported?: boolean
  checkin_today?: boolean
  last_checkin?: string
  checkin_ok?: number
  checkin_off?: boolean
  checkin_off_why?: string
  checkin_points?: number
  checkin_detail?: string
}

/** 签到中心的一行：WorkBuddy / TRAE / 账号渠道三类共用同一形状 */
export interface CheckinItem {
  provider_id: number
  kind: string
  /** 平台 ID：workbuddy / trae / 渠道 ID（loomy、minimax…） */
  platform: string
  name: string
  account?: string
  enabled: boolean
  logged_in: boolean
  supported: boolean
  today: boolean
  last?: string
  ok_count: number
  points?: number
  credits?: number
  off: boolean
  off_why?: string
  detail?: string
  auto_off: boolean
  status: 'pending' | 'done' | 'off' | 'unlogged' | 'disabled' | 'unsupported'
  blocked?: string
}

/** 签到中心聚合视图 */
export interface CheckinOverview {
  today: string
  auto_off: boolean
  items: CheckinItem[]
  summary: Record<string, number>
}

/** 一键登录 start 返回：短信模式给提示，设备码模式给授权链接 */
export interface AccountLoginStart {
  channel: string
  mode: 'sms' | 'device'
  hint: string
  auth_url?: string
  user_code?: string
  interval?: number
  expires_in?: number
}

/** 网页内授权 start 返回：同源代理登录页地址（可 iframe 内嵌） */
export interface BrowserLoginStart {
  token: string
  channel: string
  name: string
  proxy_url: string
  start_url: string
  hint: string
  interval: number
}

/** AutoGLM 账号渠道的登录态（不含令牌） */
export interface AutoClawState {
  provider_id: number
  name: string
  enabled: boolean
  logged_in: boolean
  phone?: string
  user_name?: string
  user_id?: string
  expires_at?: string
  /** 访问令牌 30 分钟内到期 */
  expiring_soon?: boolean
  /** 只能重新收验证码登录 */
  need_relogin?: boolean
  // ---- 每日签到 ----
  checkin_supported?: boolean
  checkin_today?: boolean
  last_checkin?: string
  checkin_ok?: number
  checkin_off?: boolean
  checkin_off_why?: string
  checkin_points?: number
  checkin_detail?: string
}

export interface Overview {
  stats: Stats
  daily: { date: string; total: number; failed: number }[]
  recent_logs: UsageLog[]
  recent_tasks: VideoTask[]
}

export interface ProbeModel {
  id: string
  /** 推断出的能力：chat | image | video | embedding，空表示未识别 */
  capability: string
  hint?: string
  /** 从上游模型列表里读到的上下文窗口，读不到时为 0 */
  context_length?: number
  /** 输入/输出模态：上游官方标注优先（如 OpenRouter architecture），否则按名字推断 */
  input_modalities?: string[]
  output_modalities?: string[]
}

/** 智力测评结果：单模型三道题的综合评分与档位。 */
export interface BenchResult {
  model: string
  score: number
  tier: string
  items: { question: string; score: number; reason: string; strict_ok: boolean }[]
}

export interface ProbeResult {
  url: string
  ok: boolean
  status: number
  latency_ms: number
  detail: string
  models?: ProbeModel[]
}

export interface ConnectorDraft {
  name?: string
  upstream_name?: string
  capability?: string
  remark?: string
  parse_error?: string
  video?: TemplateSpec
  video_query?: TemplateSpec
  [key: string]: any
}

/** postBinary 发送 JSON 请求并期望二进制响应（语音合成返回的是音频流）。 */
async function postBinary(path: string, body: any): Promise<Blob> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!res.ok) {
    // 失败时上游返回的是 JSON 错误，读出来给用户看。
    throw new Error(errorTextOf(await res.text(), res.status))
  }
  return await res.blob()
}

/** postForm 发送 multipart 表单，boundary 由浏览器自动带上。 */
async function postForm<T>(path: string, form: FormData): Promise<T> {
  const res = await fetch(path, { method: 'POST', body: form })
  const text = await res.text()
  if (!res.ok) {
    throw new Error(errorTextOf(text, res.status))
  }
  return text ? (JSON.parse(text) as T) : (null as T)
}

/** errorTextOf 从错误响应里提取可读信息，兼容 JSON 与纯文本两种返回。 */
function errorTextOf(text: string, status: number): string {
  let data: any = text
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  return (
    data?.error?.message || (typeof data === 'string' && data ? data : '') || `请求失败（HTTP ${status}）`
  )
}

async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const { headers, ...rest } = options
  const res = await fetch(path, {
    ...rest,
    headers: { 'Content-Type': 'application/json', ...(headers as Record<string, string>) },
  })
  const text = await res.text()
  let data: any = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const msg =
      data?.error?.message ||
      (typeof data === 'string' && data ? data : null) ||
      `请求失败（HTTP ${res.status}）`
    throw new Error(msg)
  }
  return data as T
}

const post = <T>(path: string, body?: any) =>
  request<T>(path, { method: 'POST', body: body === undefined ? undefined : JSON.stringify(body) })
const put = <T>(path: string, body?: any) =>
  request<T>(path, { method: 'PUT', body: body === undefined ? undefined : JSON.stringify(body) })
const del = <T>(path: string) => request<T>(path, { method: 'DELETE' })

export interface StreamHandlers {
  onDelta?: (content: string, reasoning: string) => void
  onToolCalls?: (calls: any[]) => void
  onError?: (message: string) => void
  onDone?: () => void
  /** 面板调试台专用：本次调用最终命中的上游渠道与（auto 时的）难度评估 */
  onMeta?: (meta: {
    model?: string
    provider?: string
    requested?: string
    difficulty?: { score: number; tier: string; reason: string }
  }) => void
}

// 元信息是全局共享的：App.vue 与几乎每个页面都会读 state.meta，
// 缺失时各自调 getMeta()。挂 Cloudflare Tunnel 时这是实打实的浪费——
// 首屏会看到两次并发的 /api/meta（各 21KB，且都要走隧道）。
//
// 两层去重：
//  1) in-flight Promise：并发调用共享同一次请求，请求失败即清空允许重试。
//  2) localStorage 快照：服务端已给 ETag，但浏览器重载仍会带
//     If-None-Match 回源校验——走隧道仍要付一个 RTT。这里再省一次。
let metaInflight: Promise<Meta> | null = null
const META_CACHE_KEY = 'relay.meta.snapshot'
const META_TTL_MS = 5 * 60 * 1000

function readMetaSnapshot(): Meta | null {
  try {
    const raw = localStorage.getItem(META_CACHE_KEY)
    if (!raw) return null
    const o = JSON.parse(raw)
    if (!o || typeof o.t !== 'number' || !o.meta) return null
    if (Date.now() - o.t > META_TTL_MS) {
      localStorage.removeItem(META_CACHE_KEY)
      return null
    }
    return o.meta as Meta
  } catch {
    return null
  }
}

function writeMetaSnapshot(meta: Meta) {
  try {
    localStorage.setItem(META_CACHE_KEY, JSON.stringify({ t: Date.now(), meta }))
  } catch {
    /* 隐私模式或配额满，写不进去不影响功能 */
  }
}

async function fetchMetaOnce(): Promise<Meta> {
  if (!metaInflight) {
    const cached = readMetaSnapshot()
    if (cached) {
      metaInflight = Promise.resolve(cached).finally(() => {
        metaInflight = null
      })
    } else {
      metaInflight = request<Meta>('/api/meta')
        .then((m) => {
          writeMetaSnapshot(m)
          return m
        })
        .finally(() => {
          metaInflight = null
        })
    }
  }
  return metaInflight
}

/** 强制重新拉取元信息（保存设置后用），同时清掉本地快照。 */
function refetchMeta(): Promise<Meta> {
  metaInflight = null
  try {
    localStorage.removeItem(META_CACHE_KEY)
  } catch {
    /* 忽略 */
  }
  return fetchMetaOnce()
}

/** 前向代理条目（中继自托管）：把上游地址内嵌在 /p/ 路由后，渠道的 base_url 填成
 *  https://<relay>/p/<slug> 即可让中继替它去打目标。access_key 是访问密钥，
 * 由渠道 Headers 里的 X-Proxy-Key 携带；api_key 可选，填了会在转发时注入为 Bearer。 */
export interface RelayProxy {
  id: number
  name: string
  slug: string
  target_base: string
  enabled: boolean
  remark: string
  created_at: string
  updated_at: string
  api_key_mask?: string
  access_key_mask?: string
  /** 仅在新建时返回一次明文访问密钥与可直接复制的代理 URL */
  access_key?: string
  proxy_url?: string
}

export const api = {
  // 元信息 / 概览
  getMeta: fetchMetaOnce,
  refetchMeta,
  getOverview: () => request<Overview>('/api/overview'),

  // 意图路由
  getIntent: () =>
    request<{
      config: IntentConfig
      models: IntentOption[]
      tiers: string[]
    }>('/api/intent'),
  saveIntent: (cfg: IntentConfig) => post<IntentConfig>('/api/intent', cfg),
  resolveIntent: (payload: Record<string, unknown>) =>
    post<{ requested_model: string; decision: Record<string, any> }>('/api/intent/resolve', payload),

  // 渠道
  listProviders: () => request<Provider[]>('/api/providers'),
  saveProvider: (p: Partial<Provider>) =>
    p.id ? put<Provider>(`/api/providers/${p.id}`, p) : post<Provider>('/api/providers', p),
  deleteProvider: (id: number) => del<{ ok: boolean }>(`/api/providers/${id}`),
  /** 批量操作（ids + enable/disable/delete），三个列表页共用 */
  batchProviders: (ids: number[], action: 'enable' | 'disable' | 'delete') =>
    post<{ ok: boolean; affected: number; failed?: number[] }>('/api/providers/batch', { ids, action }),
  testProvider: (payload: {
    id?: number
    kind?: string
    base_url?: string
    api_key?: string
    no_version_path?: boolean
  }) => post<{ results: ProbeResult[] }>('/api/providers/test', payload),

  // AutoGLM 账号渠道：手机号 + 验证码登录，令牌由服务端代管
  autoclawAccounts: () => request<{ accounts: AutoClawState[] }>('/api/autoclaw/accounts'),
  autoclawSendCode: (id: number, phone: string) =>
    post<{ ok: boolean }>(`/api/providers/${id}/autoclaw/send-code`, { phone }),
  autoclawLogin: (id: number, phone: string, code: string) =>
    post<AutoClawState>(`/api/providers/${id}/autoclaw/login`, { phone, code }),
  autoclawRefresh: (id: number) => post<AutoClawState>(`/api/providers/${id}/autoclaw/refresh`, {}),
  autoclawLogout: (id: number) => post<AutoClawState>(`/api/providers/${id}/autoclaw/logout`, {}),

  // 账号类渠道：通用凭据管理 + 站内一键登录
  accountAccounts: () => request<{ accounts: AccountState[] }>('/api/account/accounts'),
  accountConnect: (id: number, fields: Record<string, string>) =>
    post<AccountState>(`/api/providers/${id}/account/connect`, fields),
  accountRefresh: (id: number) => post<AccountState>(`/api/providers/${id}/account/refresh`, {}),
  accountLogout: (id: number) => post<AccountState>(`/api/providers/${id}/account/logout`, {}),
  /** 手动触发一次每日签到（后台每 30 分钟也会自动补签） */
  accountCheckin: (id: number) =>
    post<{ status: string; detail: string; state: AccountState }>(`/api/providers/${id}/account/checkin`, {}),

  // ---------- 签到中心（三套签到统一视图） ----------
  /** 聚合 WorkBuddy / TRAE / 账号渠道的今日签到状态 */
  checkinOverview: () => request<CheckinOverview>('/api/checkin/overview'),
  /** 设置自动签到开关：provider_id=0 表示全局总闸（暂停所有后台自动签到） */
  checkinAuto: (providerId: number, on: boolean) =>
    post<{ scope: 'all' | 'provider'; auto_off: boolean }>('/api/checkin/auto', {
      provider_id: providerId,
      on,
    }),
  accountLoginStart: (id: number, phone?: string) =>
    post<AccountLoginStart>(`/api/providers/${id}/account/login/start`, { phone: phone || '' }),
  accountLoginPoll: (id: number, code?: string) =>
    post<AccountState | { pending: boolean; hint: string }>(`/api/providers/${id}/account/login/poll`, {
      code: code || '',
    }),
  // 授权码提交：授权完成后浏览器跳 127.0.0.1 回环打不开，把地址栏链接粘回来换票
  accountLoginCode: (id: number, url: string) =>
    post<AccountState>(`/api/providers/${id}/account/login/code`, { url }),
  // 网页内授权：代理官方登录页 + 捕获 Cookie + 换票
  accountBrowserStart: (id: number) =>
    post<BrowserLoginStart>(`/api/providers/${id}/account/browser/start`, {}),
  accountBrowserPoll: (id: number) =>
    post<AccountState | { pending: boolean; cookies: number; hint: string }>(
      `/api/providers/${id}/account/browser/poll`,
      {},
    ),

  // WorkBuddy 官方网页 CLI 授权
  /** 上传官方 CLI 的凭据文件（workbuddy-<uid>.json）直接添加/更新渠道 */
  wbImportCredential: (payload: { text: string; name?: string; provider_id?: number }) =>
    post<WBCredImportResult>('/api/providers/wb-credential', payload),
  /**
   * 批量导入凭据文件：一次多条，逐条独立成败。
   * 每条会自动错开首次改名 / 首次活跃时间（序号越大越晚），避免整批同刻动作。
   */
  wbImportCredentialBatch: (items: { file?: string; text: string; name?: string }[]) =>
    post<WBCredBatchResult>('/api/providers/wb-credential/batch', { items }),
  /** 取授权链接：用户在浏览器打开 authUrl 完成官方登录 */
  wbAuthStart: (id: number, realm: 'cn' | 'global') =>
    post<{ auth_url: string; state: string; realm: string }>(`/api/providers/${id}/wb-auth-start`, { realm }),
  /** 轮询登录结果：pending = 还没登录完；ok = 已拿到令牌并自动导入模型 */
  wbAuthPoll: (id: number) => post<WBAuthPollResult>(`/api/providers/${id}/wb-auth-poll`, {}),
  /** 手动重拉官方模型目录（含注释与倍率） */
  wbAuthImport: (id: number) => post<{ imported: number }>(`/api/providers/${id}/wb-auth-import`, {}),
  /** 清空授权（令牌 + 账号 + 等待中的登录 state） */
  wbAuthLogout: (id: number) => post<{ ok: boolean }>(`/api/providers/${id}/wb-auth-logout`, {}),
  /** 手动触发每日签到（后台每 30 分钟也会自动补签） */
  wbCheckin: (id: number) =>
    post<{ status: 'ok' | 'already'; date: string }>(`/api/providers/${id}/wb-checkin`, {}),
  /**
   * 观察期管理。
   * start  —— 重新开始 N 天观察期（期间不参与路由，照常签到）
   * verify —— 立即做一次上线探测：通过则入池，返回 11140 则标记受限
   * clear  —— 清除观察期与受限标记，直接入池
   */
  wbTrial: (id: number, action: 'start' | 'verify' | 'clear', days?: number) =>
    post<{
      ok?: boolean
      status: string
      model?: string
      reason?: string
      trial_until?: string
      days?: number
    }>(`/api/providers/${id}/wb-trial`, { action, ...(days ? { days } : {}) }),
  /**
   * 概览页「账号养成进展」：每个 workbuddy 账号的阶段、观察期剩余、签到、心跳、余额。
   * stage: unauthorized | restricted | disabled | trial | active
   */
  wbAccounts: () => request<{ accounts: WbAccountStage[]; today: string }>('/api/workbuddy/accounts'),
  /** 账号完整档案：上游 / 代理 / 保活 / 改名 / 模型 / 活动流水 */
  wbAccountDetail: (id: number) => request<WbAccountDetail>(`/api/workbuddy/accounts/${id}`),
  /** 猫猫旅行手动触发：depart 立即派出（到达先领奖）/ claim 只领取 / round 跑一轮状态机 */
  wbTravel: (id: number, action: 'depart' | 'claim' | 'round') =>
    post<{
      ok: boolean
      action: string
      state: string
      credit?: number
      arrive_at?: number
      remain_sec?: number
      location?: string
    }>(`/api/workbuddy/accounts/${id}/travel`, { action }),
  /** 成长计划：手动领取全部可领任务奖励（新手任务/小猫随首领任务发放） */
  wbGrowth: (id: number) =>
    post<{ ok: boolean; buddy_name?: string; buddy_rarity?: string; claimed?: string; last_msg?: string }>(
      `/api/workbuddy/accounts/${id}/growth`,
      {},
    ),
  /** 活动流水（分页/按类型） */
  wbActivity: (id: number, opts?: { limit?: number; kind?: string }) => {
    const q = new URLSearchParams()
    if (opts?.limit) q.set('limit', String(opts.limit))
    if (opts?.kind) q.set('kind', opts.kind)
    const qs = q.toString()
    return request<{ activities: WbActivity[]; count: number }>(
      `/api/workbuddy/accounts/${id}/activity${qs ? '?' + qs : ''}`,
    )
  },
  /** 设置出口代理；proxy 传空串或 clear=true 表示改回直连 */
  wbSetProxy: (id: number, proxy: string) =>
    post<{ status: string; on: boolean; masked: string }>(`/api/providers/${id}/wb-proxy`, {
      proxy,
      clear: !proxy.trim(),
    }),
  /** 切换出口策略：mode="direct" 强制直连（系统永不自动分配代理），mode="auto" 交回系统自动管理 */
  wbSetProxyMode: (id: number, mode: 'auto' | 'direct') =>
    post<{ status: string; mode: string; on: boolean }>(`/api/providers/${id}/wb-proxy`, { mode }),
  /** 用该账号当前的出口（代理或直连）打一次上游，验证链路是否通 */
  wbProxyProbe: (id: number) => post<WbEgressProbe>(`/api/providers/${id}/wb-proxy-probe`, {}),
  /** 从代理池里重新分配一个出口（挑健康且占用最少的）；池子空则改回直连 */
  wbProxyAssign: (id: number) =>
    post<{ status: string; proxy?: string; message?: string }>(`/api/providers/${id}/wb-proxy-assign`, {}),
  /** 代理池：批量粘贴导入（一行一个，支持 # 注释） */
  wbProxyPoolAdd: (specs: string, label?: string) =>
    post<{ added: number; duplicated: number; rejected: string[] }>('/api/workbuddy/proxies', {
      specs,
      ...(label ? { label } : {}),
    }),
  /** 代理池列表（含探测状态、占用数、可用数量） */
  wbProxyPool: () => request<{ proxies: WbProxyEntry[]; available: number }>('/api/workbuddy/proxies'),
  /** 立即探活：id 传 0 表示整个池子 */
  wbProxyPoolProbe: (id = 0) =>
    post<{ results: WbProxyProbeResult[] }>('/api/workbuddy/proxies/probe', id ? { id } : {}),
  /** 从池中删除一个代理 */
  wbProxyPoolDelete: (id: number) =>
    request<{ status: string }>(`/api/workbuddy/proxies?id=${id}`, { method: 'DELETE' }),
  /** 启停池内代理：停用后不再参与自动分配（已占用它的账号会在巡检时迁走） */
  wbProxyPoolToggle: (id: number, on: boolean) =>
    post<{ status: string }>('/api/workbuddy/proxies/toggle', { id, on }),

  // ---------- 前向代理（中继自托管） ----------
  /** 代理条目列表（密钥脱敏） */
  listProxies: () => request<RelayProxy[]>('/api/proxies'),
  /**
   * 新建/更新代理条目。
   * api_key 仅在填写时随请求发送（留空表示沿用现有值，不覆盖）；access_key 不在此处传，
   * 改用「重置密钥」接口，避免页面反复回显明文。
   */
  saveProxy: (p: Partial<RelayProxy> & { api_key?: string }) => {
    const body: Record<string, unknown> = {
      name: p.name,
      target_base: p.target_base,
      enabled: p.enabled,
      remark: p.remark ?? '',
    }
    if (p.slug) body.slug = p.slug
    if (p.api_key && p.api_key.trim()) body.api_key = p.api_key.trim()
    return p.id ? put<RelayProxy>(`/api/proxies/${p.id}`, body) : post<RelayProxy>('/api/proxies', body)
  },
  deleteProxy: (id: number) => del<{ ok: boolean }>(`/api/proxies/${id}`),
  /** 重置访问密钥（旧密钥立即失效，返回一次新明文） */
  resetProxyKey: (id: number) =>
    post<{ ok: boolean; access_key: string; access_key_mask: string; proxy_url: string }>(
      `/api/proxies/${id}/reset-key`,
      {},
    ),
  /**
   * 改昵称：now 立刻换成随机昵称（可传 name 指定）；on 重新排一次自动改名；off 关闭自动改名。
   */
  wbRename: (id: number, action: 'now' | 'on' | 'off', name?: string) =>
    post<{
      ok?: boolean
      status: string
      nickname?: string
      prev?: string
      reason?: string
      rename_next?: string
    }>(`/api/providers/${id}/wb-rename`, { action, ...(name ? { name } : {}) }),
  /**
   * 手动心跳：now 立刻用网页端形态发一条随机话题；on/off 开关每日自动心跳。
   */
  wbHeartbeat: (id: number, action: 'now' | 'on' | 'off') =>
    post<{
      ok: boolean
      model?: string
      reply?: string
      latency_ms?: number
      status?: string
      next?: string
      reason?: string
      restricted?: boolean
    }>(`/api/providers/${id}/wb-heartbeat`, { action }),

  /** workbuddy 积分汇总：按 realm 分组的两个总统计 + 各账号明细；refresh=1 强制重查 */
  wbCredits: (refresh = false) =>
    request<WBCreditsReport>(`/api/workbuddy/credits${refresh ? '?refresh=1' : ''}`),

  // ---------- TRAE 每日积分签到 ----------
  /** TRAE 账号列表（token 打码、今日签到状态、累计积分） */
  traeAccounts: () => request<{ accounts: TraeAccount[]; count: number }>('/api/trae/accounts'),
  /** 添加 TRAE 账号：token + device_id 手动粘贴（SOLO 版 req_source 传 2） */
  traeAccountAdd: (body: {
    token: string
    device_id?: string
    req_source?: number
    name?: string
    remark?: string
  }) => post<{ ok: boolean; id: number; name: string }>('/api/trae/accounts', body),
  /** 删除 TRAE 账号 */
  traeAccountDelete: (id: number) =>
    request<{ ok: boolean }>(`/api/trae/accounts/${id}`, { method: 'DELETE' }),
  /** 手动签到（会清掉 token 过期/没有活动的标记重试一次） */
  traeCheckin: (id: number) =>
    post<{
      ok: boolean
      status?: string
      date?: string
      credits?: number
      reason?: string
      auth_expired?: boolean
      not_enabled?: boolean
    }>(`/api/providers/${id}/trae-checkin`, {}),
  /** TRAE 账号的签到流水（复用活动流水表） */
  traeActivity: (id: number, limit = 100) =>
    request<{ activities: WbActivity[]; count: number }>(`/api/trae/accounts/${id}/activity?limit=${limit}`),
  /** TRAE 官方实时充值：在售商品（订阅 + 积分包，令牌服务端持有） */
  traeRechargeProducts: (accountId: number) =>
    request<{ account_id: number; products: TraeProduct[] }>(
      `/api/trae/recharge/products?account=${accountId}`,
    ),
  /** TRAE 创建充值订单：返回官方支付二维码内容（pay_url）与订单号 */
  traeRechargeOrder: (body: { account_id: number; product_id: string }) =>
    post<{ account_id: number; order_id: string; pay_url: string; expire_ms?: number; price_info?: unknown }>(
      '/api/trae/recharge/order',
      body,
    ),
  /** TRAE 轮询订单支付状态：status 0未知 1待支付 2成功 3失败 4超时 */
  traeRechargeStatus: (accountId: number, orderId: string) =>
    request<{ account_id: number; order_id: string; status: number; paid: boolean; status_label: string }>(
      `/api/trae/recharge/status?account=${accountId}&order_id=${encodeURIComponent(orderId)}`,
    ),
  /** 官方授权第一步：生成授权页链接（设备与密钥现场生成，会话 30 分钟内有效） */
  traeAuthorizeStart: (body: { realm?: string; req_source?: number; remark?: string }) =>
    post<{
      ok: boolean
      state: string
      url: string
      callback_url: string
      port: number
      realm: string
      remark: string
    }>('/api/trae/authorize/start', body),
  /** 官方授权第二步：粘回授权页回调链接，换 token 并建号 */
  traeAuthorizeFinish: (body: { state: string; callback_url: string; remark?: string }) =>
    post<{
      ok: boolean
      id?: number
      name?: string
      account_name?: string
      uid?: string
      /** 新 token 过期时间（RFC3339） */
      expires?: string
      /** 是否拿到 refresh token（能自动续期） */
      renew?: boolean
      reason?: string
      auth_rejected?: boolean
    }>('/api/trae/authorize/finish', body),
  /** 手动续期（授权账号专用：马上换新 token，不等临期） */
  traeRenew: (id: number) =>
    post<{ ok: boolean; expires?: string; reason?: string; auth_rejected?: boolean }>(
      `/api/providers/${id}/trae-renew`,
      {},
    ),

  // 渠道健康（熔断状态）
  providerHealth: () => request<ProviderHealth[]>('/api/providers/health'),
  resetProviderHealth: (id: number) => post<{ ok: boolean }>(`/api/providers/${id}/reset`),
  resetAllProviderHealth: () => post<{ ok: boolean }>('/api/providers/reset'),

  // 用量报表与备份
  getStats: (days = 7) => request<StatsReport>(`/api/stats?days=${days}`),
  exportBackup: () => request<any>('/api/backup'),
  importBackup: (payload: any) => post<Record<string, number>>('/api/backup', payload),

  // 免费模型实时识别与导入
  /** 实时探测上游 /v1/models，返回被识别为免费的模型列表 */
  fetchFreeModels: (params: { provider_id?: number; all?: boolean } = {}) => {
    const q = new URLSearchParams()
    if (params.provider_id) q.set('provider_id', String(params.provider_id))
    if (params.all) q.set('all', '1')
    return request<FreeScanReport>(`/api/free${q.size ? `?${q}` : ''}`)
  },
  /** 实时识别上游最新免费模型并批量入库（跳过已存在）；不传 provider_id 自动匹配 OpenRouter */
  importFreeModels: (body: { provider_id?: number } = {}) => post<FreeImportReport>('/api/free/import', body),

  // 模型
  /** all=true 返回全量并附带 usable 标记；默认只返回可用模型（渠道至少可调通） */
  listModels: (params: { all?: boolean } = {}) =>
    request<Model[]>(`/api/models${params.all ? '?all=1' : ''}`),
  saveModel: (m: Partial<Model>) =>
    m.id ? put<Model>(`/api/models/${m.id}`, m) : post<Model>('/api/models', m),
  /** 用内置预设一键创建模型，只需给出预设 ID 与绑定的渠道 */
  createModelFromPreset: (body: { preset_id: string; provider_id: number; name?: string }) =>
    post<Model | { ok: true; name: string; existed: true }>('/api/models/preset', body),
  /** 主模型智力测评：三道固定题 + 主模型评分，结果写回模型档位 */
  benchmarkModel: (model: string) => post<BenchResult>('/api/models/benchmark', { model }),
  deleteModel: (id: number) => del<{ ok: boolean }>(`/api/models/${id}`),
  /** 模型路由预览：干跑选路管线，返回智能优选排序结果与各目标画像 */
  modelRoute: (id: number) => request<RoutePreview>(`/api/models/${id}/route`),
  /** 指定上游测试：对模型绑定的某个渠道发起一次最小 chat 调用（跳过调度/熔断/画像） */
  testModelUpstream: (id: number, providerId: number) =>
    post<{ ok: boolean; provider: string; upstream: string; ms: number }>('/api/models/test-upstream', {
      id,
      provider_id: providerId,
    }),
  batchModels: (ids: number[], action: 'enable' | 'disable' | 'delete') =>
    post<{ ok: boolean; affected: number; failed?: number[] }>('/api/models/batch', { ids, action }),

  // 模型库
  listCatalog: (params: { provider_id?: number; capability?: string } = {}) => {
    const q = new URLSearchParams()
    if (params.provider_id) q.set('provider_id', String(params.provider_id))
    if (params.capability) q.set('capability', params.capability)
    return request<CatalogModel[]>(`/api/catalog?${q.toString()}`)
  },
  saveCatalog: (m: Partial<CatalogModel>) =>
    m.id ? put<CatalogModel>(`/api/catalog/${m.id}`, m) : post<CatalogModel>('/api/catalog', m),
  deleteCatalog: (id: number) => del<{ ok: boolean }>(`/api/catalog/${id}`),
  importCatalog: (body: { provider_id: number; models: Partial<CatalogModel>[] }) =>
    post<{ created: number; updated: number }>('/api/catalog/import', body),
  /** 立即重拉全部 WorkBuddy 渠道的官方模型目录（后台也会按设置定时自动刷新） */
  wbCatalogRefresh: () =>
    post<{ ok: boolean; providers: number; failed: number; changed: number }>('/api/catalog/wb-refresh', {}),

  // 秘钥
  listKeys: () => request<APIKey[]>('/api/keys'),
  saveKey: (k: Partial<APIKey>) =>
    k.id ? put<APIKey>(`/api/keys/${k.id}`, k) : post<APIKey>('/api/keys', k),
  deleteKey: (id: number) => del<{ ok: boolean }>(`/api/keys/${id}`),
  batchKeys: (ids: number[], action: 'enable' | 'disable' | 'delete') =>
    post<{ ok: boolean; affected: number; failed?: number[] }>('/api/keys/batch', { ids, action }),

  // 技能
  listSkills: () => request<Skill[]>('/api/skills'),
  saveSkill: (s: Partial<Skill>) =>
    s.id ? put<Skill>(`/api/skills/${s.id}`, s) : post<Skill>('/api/skills', s),
  deleteSkill: (id: number) => del<{ ok: boolean }>(`/api/skills/${id}`),
  generateSkill: (body: { description: string; capability?: string }) =>
    post<{ draft: any; raw_reply: string; system_model: string }>('/api/skills/generate', body),

  // 任务 / 日志
  // 多模态自动聚合：apply=false 只返回计划，apply=true 按勾选的 key 应用
  autoAggregate: (body: { apply?: boolean; declares?: string[]; creates?: string[] } = {}) =>
    post<{ declares: AggDeclareItem[]; creates: AggCreateItem[]; applied?: number }>(
      '/api/models/auto-aggregate',
      body,
    ),
  // WorkBuddy 渠道聚合建模：N 个 WB 渠道 × M 个上游模型 → 一个对外模型。
  // apply=false 只出计划；同名模型已存在时纯追加，不覆盖原有上游。
  wbAggregateOptions: () => request<WBAggOptions>('/api/models/wb-aggregate/options'),
  wbAggregate: (body: {
    name: string
    provider_ids: number[]
    upstream_names: string[]
    capability?: string
    apply?: boolean
  }) => post<WBAggPlan | WBAggResult>('/api/models/wb-aggregate', body),
  // 自然语言建模：主 AI 把一句话转成模型配置草案（不落库）。
  // 注意：面板上的建模入口已换成「快速建模」（前端纯本地归组，零 token 消耗），
  // 这个接口保留给站内 agent 与 Open API(/open/v1/models/ai-create) 使用。
  aiCreateModel: (prompt: string) => post<AICreateResponse>('/api/models/ai-create', { prompt }),
  // 站内 AI 智能体：主 AI 带工具循环，与用户同权限执行管理操作。
  // 只保留流式入口——非流式那一版从来没被调用过（后端 /api/agent/chat 仍支持
  // stream=false，供脚本直接 POST，不走这里）。
  // 每步工具执行实时推送，最终回复单独推送（SSE，`data:` 行内带 type 字段）
  agentChatStream: (
    messages: { role: string; content: string }[],
    handlers: AgentStreamHandlers,
    signal?: AbortSignal,
  ) => streamAgentChat(messages, handlers, signal),
  // 上游健康画像：每次真实调用的滚动累计，供展示与排障
  upstreamStats: () => request<UpstreamStat[]>('/api/stats/upstreams'),
  listTasks: (limit = 50) => request<VideoTask[]>(`/api/tasks?limit=${limit}`),
  deleteTask: (id: string) => del<{ ok: boolean }>(`/api/tasks/${encodeURIComponent(id)}`),
  listLogs: (
    params: {
      limit?: number
      before?: number
      capability?: string
      q?: string
      /** 精确匹配调用方密钥名 */
      key?: string
      /** 精确匹配对外模型名 */
      model?: string
      /** 屏蔽名单：排除这些密钥的调用记录 */
      exclude_keys?: string[]
    } = {},
  ) => {
    const q = new URLSearchParams()
    if (params.limit) q.set('limit', String(params.limit))
    if (params.before) q.set('before', String(params.before))
    if (params.capability) q.set('capability', params.capability)
    if (params.q) q.set('q', params.q)
    if (params.key) q.set('key', params.key)
    if (params.model) q.set('model', params.model)
    if (params.exclude_keys?.length) q.set('exclude_keys', params.exclude_keys.join(','))
    return request<UsageLog[]>(`/api/logs?${q.toString()}`)
  },
  clearLogs: () => del<{ ok: boolean }>('/api/logs'),

  /** 单条日志完整正文（列表只带 600 字符预览，详情按需取全量） */
  getLog: (id: number) => request<UsageLog>(`/api/logs/${id}`),

  /** AI 诊断一条调用日志（主模型撰写 markdown，服务端缓存；refresh 强制重写） */
  diagnoseLog: (id: number, refresh = false) =>
    post<{ diagnosis: string; cached: boolean }>('/api/logs/diagnose', { id, refresh }),

  // 首次引导
  getSetup: () => request<SetupStatus>('/api/setup'),
  saveSetup: (body: { api_key?: string; create_access_key?: boolean; access_key_name?: string }) =>
    post<{ saved_provider?: string; access_key?: string; status: SetupStatus }>('/api/setup', body),

  // 设置
  getSettings: () => request<Record<string, string>>('/api/settings'),
  saveSettings: (payload: Record<string, string>) => post<Record<string, string>>('/api/settings', payload),
  /** 穿透对外链接连通性校验：服务端真实请求 {url}/healthz */
  checkPublicUrl: (url = '') =>
    post<{ ok: boolean; url: string; status?: number; latency_ms?: number; error?: string }>(
      '/api/settings/public-url-check',
      { url },
    ),

  // 开放管理 API 令牌（/open/v1/* 的凭据；用管理员密码进）
  /** 列出已配置的令牌（只有哈希，无法还原明文） */
  listOpenTokens: () =>
    request<{
      enabled: boolean
      source: string
      stored_count: number
      env_count: number
      total_count: number
      tokens: Array<{ hash: string; short_hash: string; source: string }>
      header: string
      env_hint: string
    }>('/api/openapi/tokens'),
  /** 生成新令牌；明文只在这次响应里返回 */
  createOpenToken: () =>
    post<{ token: string; hash: string; usage: string; note: string }>('/api/openapi/tokens', {}),
  /** 吊销令牌，传哈希或前 8 位 */
  revokeOpenToken: (hash: string) => del<{ ok: boolean }>(`/api/openapi/tokens/${hash}`),

  // 无人值守：自检 / 巡检历史 / 通知测试
  selfCheck: () => request<SelfCheck>('/api/selfcheck'),
  /** 主模型解读自检结果（markdown 行动建议） */
  interpretSelfCheck: () => post<{ interpretation: string }>('/api/selfcheck/interpret'),
  healthHistory: (params: { provider_id?: number; limit?: number; hours?: number } = {}) => {
    const q = new URLSearchParams()
    if (params.provider_id) q.set('provider_id', String(params.provider_id))
    if (params.limit) q.set('limit', String(params.limit))
    if (params.hours) q.set('hours', String(params.hours))
    const qs = q.toString()
    return request<{ checks: HealthCheck[]; uptime: Record<string, ProviderUptime> }>(
      '/api/health/history' + (qs ? `?${qs}` : ''),
    )
  },
  testNotify: () => post<{ ok: boolean; sent: number; channels: string[] }>('/api/notify/test', {}),

  /** 飞书整合测试：校验应用凭据；带 chat_id 时顺便发一条测试消息 */
  bridgeFeishuTest: (chatId?: string) =>
    post<{ token_ok: boolean; send_ok?: boolean; error?: string }>('/api/bridge/feishu/test', {
      chat_id: chatId || '',
    }),

  bridgeFeishuStatus: () =>
    request<{
      enabled: boolean
      transport: string
      credentials_ok: boolean
      ws_connected: boolean
      ws_last_error: string
      mode: string
      agent_ready: boolean
      chat_ready: boolean
      notify_chat_id: string
      alert_enabled: boolean
      report_enabled: boolean
      report_weekday: string
      report_hour: string
    }>('/api/bridge/feishu/status'),

  // ---------- 用户门户：凭对外秘钥认证 ----------
  /** 门户公开信息：无需秘钥，只用于未登录主页展示（不含任何可调用能力与敏感数据） */
  userPublic: () =>
    request<{
      service: string
      notice: string
      total_models: number
      capabilities: { capability: string; count: number }[]
      chat_endpoint: string
      image_endpoint: string
      base_path: string
      docs: string
    }>('/api/user/public'),
  userMe: (key: string) =>
    request<{
      name: string
      models: string[]
      enabled: boolean
      expires_at: string
      remark: string
      rpm: number
      daily_quota: number
      daily_tokens: number
      today_calls: number
      today_tokens: number
      last_used_at: string
    }>('/api/user/me', { headers: { Authorization: 'Bearer ' + key } }),

  userModels: (key: string) =>
    request<{ name: string; capability: string; upstreams: number; remark: string }[]>('/api/user/models', {
      headers: { Authorization: 'Bearer ' + key },
    }),

  userLogs: (key: string, limit = 50) =>
    request<{ logs: UsageLog[]; ok: number; fail: number }>('/api/user/logs?limit=' + limit, {
      headers: { Authorization: 'Bearer ' + key },
    }),

  /** 模型介绍（主模型撰写的 markdown，服务端缓存）；refresh=true 强制重写 */
  userModelIntro: (key: string, name: string, refresh = false) =>
    request<{ intro: string; cached: boolean }>(
      '/api/user/model-intro?name=' + encodeURIComponent(name) + (refresh ? '&refresh=1' : ''),
      { method: refresh ? 'POST' : 'GET', headers: { Authorization: 'Bearer ' + key } },
    ),

  /** 门户侧边栏自定义外链 + 公告（外链无需秘钥；notice 为 markdown，空串表示未配置） */
  portalLinks: () => request<{ links: { name: string; url: string }[]; notice: string }>('/api/portal/links'),

  /** 门户可视化编辑保存：notice（公告 markdown）与 links（门户可见外链）可任选其一或同时提交 */
  portalSave: (content: { notice?: string; links?: { name: string; url: string }[] }) =>
    post<{ ok: boolean }>('/api/portal/links', content),

  /** 手动覆盖某模型的介绍（markdown）；与 AI 重写共用同一端点，带 intro 字段即覆盖 */
  userModelIntroSave: (key: string, name: string, intro: string) =>
    request<{ intro: string; cached: boolean }>('/api/user/model-intro?name=' + encodeURIComponent(name), {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + key },
      body: JSON.stringify({ intro }),
    }),

  // 调试台
  playgroundChat: (body: any) => post<any>('/api/playground/chat', body),
  playgroundImage: (body: any) => post<any>('/api/playground/image', body),
  playgroundVideo: (body: any) => post<VideoTask>('/api/playground/video', body),
  /** 语音合成：返回音频二进制，页面可直接播放或下载 */
  playgroundSpeech: (body: any) => postBinary('/api/playground/speech', body),
  /** 语音识别：以 multipart 上传音频文件 */
  playgroundTranscribe: (form: FormData) =>
    postForm<{ text?: string; [key: string]: any }>('/api/playground/transcriptions', form),

  // 连接器生成器
  connectorGenerate: (body: {
    description?: string
    base_url?: string
    sample_request?: string
    sample_response?: string
    capability?: string
  }) =>
    post<{ draft: ConnectorDraft; raw_reply: string; system_model: string }>(
      '/api/connectors/generate',
      body,
    ),
  connectorTry: (body: {
    provider_id: number
    upstream_name?: string
    prompt?: string
    duration?: number
    size?: string
    spec: TemplateSpec
  }) => post<{ ok: boolean; response?: any; error?: string }>('/api/connectors/try', body),
}

// 调试台流式对话：解析 OpenAI 风格 SSE 分片。
export async function streamChat(body: any, handlers: StreamHandlers, signal?: AbortSignal): Promise<void> {
  let res: Response
  try {
    res = await fetch('/api/playground/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal,
    })
  } catch (e: any) {
    // 取消也要走 onDone：调用方靠它解除忙碌态。原先 AbortError 直接 return，
    // 导致「点了停止后输入框永久停在停止按钮」——取消发生在等响应头阶段时必现。
    if (e?.name !== 'AbortError') handlers.onError?.(e?.message || '网络请求失败')
    handlers.onDone?.()
    return
  }
  if (!res.ok || !res.body) {
    let msg = `请求失败（HTTP ${res.status}）`
    try {
      const text = await res.text()
      const parsed = JSON.parse(text)
      msg = parsed?.error?.message || msg
    } catch {
      /* ignore */
    }
    handlers.onError?.(msg)
    handlers.onDone?.()
    return
  }
  const reader = res.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      const events = buffer.split('\n\n')
      buffer = events.pop() || ''
      for (const evt of events) {
        const line = evt.trim()
        if (!line.startsWith('data:')) continue
        const payload = line.slice(5).trim()
        if (payload === '[DONE]') {
          handlers.onDone?.()
          return
        }
        try {
          const chunk = JSON.parse(payload)
          if (chunk.object === 'relay.meta') {
            handlers.onMeta?.({
              model: chunk.model,
              provider: chunk.provider,
              requested: chunk.requested,
              difficulty: chunk.difficulty,
            })
            continue
          }
          if (chunk.error) {
            handlers.onError?.(chunk.error.message || '上游返回错误')
            continue
          }
          const delta = chunk.choices?.[0]?.delta
          if (delta) {
            if (delta.content || delta.reasoning_content) {
              handlers.onDelta?.(delta.content || '', delta.reasoning_content || '')
            }
            if (delta.tool_calls) handlers.onToolCalls?.(delta.tool_calls)
          }
        } catch {
          /* 忽略无法解析的分片 */
        }
      }
    }
  } catch (e: any) {
    if (e?.name !== 'AbortError') handlers.onError?.(e?.message || '流式读取中断')
  }
  handlers.onDone?.()
}

// 站内 AI 智能体的流式事件回调：类型定义在 agent/types.ts（与组件、富视图、持久化共用一份，
// 免得后端加字段、前端类型落后）。这里重新导出，保持 api.ts 作为 HTTP 层门面的用法不变。
export type { AgentStreamHandlers }

// streamAgentChat 以 SSE 消费 /api/agent/chat（stream=true）：
// 后端每步推 {type:"step"}，结束推 {type:"reply"}，异常推 {type:"error"}。
export async function streamAgentChat(
  messages: { role: string; content: string }[],
  handlers: AgentStreamHandlers,
  signal?: AbortSignal,
): Promise<void> {
  let res: Response
  try {
    res = await fetch('/api/agent/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ messages, stream: true }),
      signal,
    })
  } catch (e: any) {
    // 取消也要走 onDone：调用方靠它解除忙碌态。原先 AbortError 直接 return，
    // 导致「点了停止后输入框永久停在停止按钮」——取消发生在等响应头阶段时必现。
    if (e?.name !== 'AbortError') handlers.onError?.(e?.message || '网络请求失败')
    handlers.onDone?.()
    return
  }
  if (!res.ok || !res.body) {
    let msg = `请求失败（HTTP ${res.status}）`
    try {
      const parsed = JSON.parse(await res.text())
      msg = parsed?.error?.message || msg
    } catch {
      /* ignore */
    }
    handlers.onError?.(msg)
    handlers.onDone?.()
    return
  }
  const reader = res.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      const events = buffer.split('\n\n')
      buffer = events.pop() || ''
      for (const evt of events) {
        const line = evt.trim()
        if (!line.startsWith('data:')) continue
        const payload = line.slice(5).trim()
        if (payload === '[DONE]') {
          handlers.onDone?.()
          return
        }
        let chunk: any
        try {
          chunk = JSON.parse(payload)
        } catch {
          continue
        }
        if (chunk.type === 'step' && chunk.step) {
          handlers.onStep?.(chunk.step)
        } else if (chunk.type === 'reply') {
          handlers.onReply?.({
            reply: chunk.reply,
            system_model: chunk.system_model,
            latency_ms: chunk.latency_ms,
            ask: chunk.ask,
          })
        } else if (chunk.type === 'error') {
          handlers.onError?.(chunk.message || '智能体执行失败')
        }
      }
    }
  } catch (e: any) {
    if (e?.name !== 'AbortError') handlers.onError?.(e?.message || '流式读取中断')
  }
  handlers.onDone?.()
}
