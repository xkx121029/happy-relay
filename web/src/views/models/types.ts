// 模型页的类型与常量。
// 之所以单独成文件：界面选项（档位、模态、策略）会被多个 composable 与模板同时引用，
// 放在页面里会导致循环依赖。
import type { ModelConfig, ModelInput, VideoPreset } from '../../api'

export interface ModelForm {
  id: number
  inputs: ModelInput[]
  route_strategy: string
  /** 0/空=跟随全局设置；>0=本模型最多尝试多少个渠道 */
  failover_max_providers: string
  tier: string
  image_mode: string
  context_length: string
  // ---------- 思考等级 ----------
  // reasoningMode 是界面上三选一的开关：
  //   auto    —— 按渠道类型 + 上游模型名自动识别（默认）
  //   off     —— 显式声明该模型不支持思考
  //   manual  —— 手动指定档位（覆盖识别结果）
  reasoningMode: 'auto' | 'off' | 'manual'
  reasoningLevels: string[]
  reasoningDefault: string
  reasoningDialect: string
  // reasoningAlwaysOn 声明「思考关不掉」：上游不认任何关闭参数，别向客户端承诺 off。
  // 典型场景是同一个上游模型名挂在两个账号上，其中一个账号强制思考。
  reasoningAlwaysOn: boolean
  name: string
  capability: string
  enabled: boolean
  remark: string
  system_prompt: string
  defaultsText: string
  rpm: string
  tpm: string
  price_in: string
  price_out: string
  price_image: string
  // 缓存命中 / 缓存写入单价：留空不计，填了才按缓存价结算这部分 token。
  price_cache_read: string
  price_cache_write: string
  config: ModelConfig
}

export const TIER_OPTIONS = [
  { value: '', label: '自动（按模型名推断）' },
  { value: 'light', label: '轻量 · 短问答' },
  { value: 'standard', label: '标准 · 日常任务' },
  { value: 'pro', label: '强力 · 复杂推理' },
]

export const REASONING_MODES = [
  { value: 'auto' as const, label: '自动识别' },
  { value: 'off' as const, label: '不支持思考' },
  { value: 'manual' as const, label: '手动指定' },
]

export const REASONING_DIALECTS = [
  { value: 'reasoning_effort', label: 'reasoning_effort（OpenAI / GPT-5 / o 系列）' },
  { value: 'thinking_toggle', label: 'thinking 开关（GLM-4.5+ / 混元）' },
  { value: 'anthropic_thinking', label: 'thinking 预算（Claude）' },
  { value: 'gemini_thinking', label: 'thinkingBudget（Gemini）' },
]

export const MODALITY_OPTIONS = [
  { value: 'text', label: '文本' },
  { value: 'image', label: '图片' },
  { value: 'audio', label: '音频' },
]

/** 每页模型数；批量全选只作用于当前页。 */
export const PAGE_SIZE = 50
/** 卡片里默认平铺的上游条数，其余折叠成「+N」。 */
export const ROUTE_PREVIEW = 3
export const VIEW_MODE_KEY = 'relay.ui.models.view'

export function blankForm(firstProviderID: number): ModelForm {
  return {
    id: 0,
    inputs: firstProviderID
      ? [{ provider_id: firstProviderID, upstream_name: '', input_modalities: [] }]
      : [],
    route_strategy: 'failover',
    failover_max_providers: '',
    tier: '',
    image_mode: '',
    context_length: '',
    reasoningMode: 'auto',
    reasoningLevels: [],
    reasoningDefault: '',
    reasoningDialect: '',
    reasoningAlwaysOn: false,
    name: '',
    capability: 'chat',
    enabled: true,
    remark: '',
    system_prompt: '',
    defaultsText: '{}',
    rpm: '',
    tpm: '',
    price_in: '',
    price_out: '',
    price_image: '',
    price_cache_read: '',
    price_cache_write: '',
    config: { chat: {}, image: {}, video: {}, video_query: {} },
  }
}

/** 把已有模型摊平成表单值。 */
export function formFromModel(m: any, deps: { prettyJSON: (v: any) => string }): Partial<ModelForm> {
  let inputs: ModelInput[] = []
  if (m.inputs && m.inputs.length) {
    inputs = m.inputs.map((i: ModelInput) => ({
      provider_id: i.provider_id,
      upstream_name: i.upstream_name || m.upstream_name,
      weight: i.weight,
      input_modalities: i.input_modalities ? [...i.input_modalities] : [],
    }))
  } else if (m.provider_ids && m.provider_ids.length) {
    inputs = m.provider_ids.map((id: number) => ({
      provider_id: id,
      upstream_name: m.upstream_name,
      input_modalities: [],
    }))
  }
  return {
    id: m.id,
    inputs,
    route_strategy: m.config?.route_strategy || 'failover',
    failover_max_providers: m.config?.failover_max_providers ? String(m.config.failover_max_providers) : '',
    tier: m.config?.tier || '',
    image_mode: m.config?.image_mode || '',
    context_length: m.config?.context_length ? String(m.config.context_length) : '',
    reasoningMode: m.config?.reasoning_disabled
      ? 'off'
      : m.config?.reasoning_levels?.length || m.config?.reasoning_always_on
        ? 'manual'
        : 'auto',
    reasoningLevels: [...(m.config?.reasoning_levels || [])],
    reasoningDefault: m.config?.reasoning_default || '',
    reasoningDialect: m.config?.reasoning_dialect || '',
    reasoningAlwaysOn: !!m.config?.reasoning_always_on,
    name: m.name,
    capability: m.capability,
    enabled: m.enabled,
    remark: m.remark,
    system_prompt: m.config?.system_prompt || '',
    defaultsText:
      m.config?.defaults && Object.keys(m.config.defaults).length ? deps.prettyJSON(m.config.defaults) : '{}',
    rpm: m.config?.rpm ? String(m.config.rpm) : '',
    tpm: m.config?.tpm ? String(m.config.tpm) : '',
    price_in: m.config?.price_in ? String(m.config.price_in) : '',
    price_out: m.config?.price_out ? String(m.config.price_out) : '',
    price_image: m.config?.price_image ? String(m.config.price_image) : '',
    price_cache_read: m.config?.price_cache_read ? String(m.config.price_cache_read) : '',
    price_cache_write: m.config?.price_cache_write ? String(m.config.price_cache_write) : '',
    config: {
      chat: m.config?.chat ? JSON.parse(JSON.stringify(m.config.chat)) : undefined,
      image: m.config?.image ? JSON.parse(JSON.stringify(m.config.image)) : undefined,
      video: m.config?.video ? JSON.parse(JSON.stringify(m.config.video)) : undefined,
      video_query: m.config?.video_query ? JSON.parse(JSON.stringify(m.config.video_query)) : undefined,
    },
  }
}

/**
 * 表单 → 提交给后端的 payload。
 * 拆成纯函数是为了能单独核对「留空 = 不下发」的口径，别在组件里拼。
 */
export function buildModelPayload(
  form: ModelForm,
  flags: { needChat: boolean; needImage: boolean; needVideo: boolean },
): { ok: true; payload: any } | { ok: false; reason: string; focus: 'name' | 'upstream' | 'defaults' } {
  if (!form.name.trim()) return { ok: false, reason: '请填写对外模型名', focus: 'name' }

  const inputs = form.inputs
    .filter((i) => i.provider_id > 0 && i.upstream_name.trim())
    .map((i) => ({
      provider_id: i.provider_id,
      upstream_name: i.upstream_name.trim(),
      // 智能调度权重：只传合法值（0.1~10），1/空都不下发（=默认，不参与折算）。
      weight: i.weight && i.weight >= 0.1 && i.weight <= 10 && i.weight !== 1 ? i.weight : undefined,
      // 模态留空 = 交给后端按模型名自动推断；声明了才覆盖。
      input_modalities: i.input_modalities?.length ? i.input_modalities : undefined,
    }))
  if (!inputs.length)
    return { ok: false, reason: '请至少配置一个上游（渠道 + 上游模型名）', focus: 'upstream' }

  const parsed = parseObject(form.defaultsText)
  if (!parsed.ok) return { ok: false, reason: '默认参数必须是合法的 JSON 对象', focus: 'defaults' }

  const config: ModelConfig = {}
  if (form.system_prompt.trim()) config.system_prompt = form.system_prompt.trim()
  if (parsed.value && Object.keys(parsed.value).length) config.defaults = parsed.value
  if (inputs.length > 1) config.route_strategy = form.route_strategy
  // 渠道故障转移上限：留空/0 表示跟随全局设置，>0 覆盖。
  const failoverLimit = Number(form.failover_max_providers)
  if (failoverLimit > 0) config.failover_max_providers = Math.round(failoverLimit)
  if (form.tier) config.tier = form.tier
  if (form.capability === 'image' && form.image_mode) config.image_mode = form.image_mode
  // 上下文窗口：留空表示交给模型库探测值与启发式推断。
  const ctx = Number(form.context_length)
  if (ctx > 0) config.context_length = Math.round(ctx)

  // 思考等级：默认全部留空，交给服务端按渠道类型 + 上游模型名识别。
  if (form.reasoningMode === 'off') {
    config.reasoning_disabled = true
  } else if (form.reasoningMode === 'manual') {
    // 恒开时 off 必须从档位里去掉，否则等于承诺一个做不到的档位。
    const levels = form.reasoningAlwaysOn
      ? form.reasoningLevels.filter((l) => l !== 'off')
      : form.reasoningLevels
    if (levels.length) config.reasoning_levels = [...levels]
    if (form.reasoningDefault && !(form.reasoningAlwaysOn && form.reasoningDefault === 'off')) {
      config.reasoning_default = form.reasoningDefault
    }
    if (form.reasoningDialect) config.reasoning_dialect = form.reasoningDialect
    if (form.reasoningAlwaysOn) config.reasoning_always_on = true
  } else if (form.reasoningDefault) {
    // 自动识别档位、只调默认值：这是最常见的用法（识别对了，只想默认开高一点）。
    config.reasoning_default = form.reasoningDefault
  }

  // 限速与单价：留空或 0 表示不设限 / 不计费。
  const rpm = Number(form.rpm)
  if (rpm > 0) config.rpm = rpm
  const tpm = Number(form.tpm)
  if (tpm > 0) config.tpm = tpm
  const priceIn = Number(form.price_in)
  if (priceIn > 0) config.price_in = priceIn
  const priceOut = Number(form.price_out)
  if (priceOut > 0) config.price_out = priceOut
  const priceImage = Number(form.price_image)
  if (priceImage > 0) config.price_image = priceImage
  // 缓存单价：只有填了才写入。不填 = 不计缓存部分，成本口径与旧版一致。
  const priceCacheRead = Number(form.price_cache_read)
  if (priceCacheRead > 0) config.price_cache_read = priceCacheRead
  const priceCacheWrite = Number(form.price_cache_write)
  if (priceCacheWrite > 0) config.price_cache_write = priceCacheWrite

  if (flags.needChat && !isSpecEmpty(form.config.chat)) config.chat = form.config.chat!
  if (flags.needImage && !isSpecEmpty(form.config.image)) config.image = form.config.image!
  if (flags.needVideo && !isSpecEmpty(form.config.video)) config.video = form.config.video!
  if (flags.needVideo && !isSpecEmpty(form.config.video_query)) config.video_query = form.config.video_query!

  return {
    ok: true,
    payload: {
      id: form.id || undefined,
      inputs,
      upstream_name: inputs[0].upstream_name,
      name: form.name.trim(),
      capability: form.capability,
      config,
      enabled: form.enabled,
      remark: form.remark.trim(),
    },
  }
}

/** 上下文窗口：128000 → 128K，1000000 → 1M */
export function ctxText(n?: number): string {
  if (!n || n <= 0) return ''
  if (n >= 1_000_000) return `${Math.round(n / 100_000) / 10}M`
  if (n >= 1000) return `${Math.round(n / 1000)}K`
  return `${n}`
}

export function isSpecEmpty(s?: TemplateSpecLike | null): boolean {
  if (!s) return true
  const hasBody = !!s.body && Object.keys(s.body).length > 0
  const hasResp =
    !!s.response &&
    Object.values(s.response).some((v) => v && (typeof v !== 'object' || Object.keys(v as any).length > 0))
  return !s.path && !hasBody && !hasResp
}

type TemplateSpecLike = { path?: string; body?: Record<string, any>; response?: Record<string, any> }

export function parseObject(text: string): { ok: boolean; value?: Record<string, any> } {
  const t = text.trim()
  if (!t) return { ok: true }
  try {
    const v = JSON.parse(t)
    if (v === null || typeof v !== 'object' || Array.isArray(v)) return { ok: false }
    return { ok: true, value: v }
  } catch {
    return { ok: false }
  }
}

export type VideoPresetList = VideoPreset[]
