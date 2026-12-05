<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import BatchBar from '../components/BatchBar.vue'
import VendorLogo from '../components/VendorLogo.vue'
import { useBatch } from '../batch'
import Modal from '../components/Modal.vue'
import TemplateEditor from '../components/TemplateEditor.vue'
import {
  api,
  type AggCreateItem,
  type AggDeclareItem,
  type CatalogModel,
  type Model,
  type ModelConfig,
  type ModelInput,
  type Provider,
  type TemplateSpec,
  type UpstreamStat,
  type VideoPreset,
  type WBAggOptions,
  type WBAggPlan,
  type WBAggResult,
} from '../api'
import { confirmDialog, models, providers, state, toast } from '../store'
import { capLabel, prettyJSON } from '../utils'
import { REASONING_LEVELS, reasoningLevelLabel, reasoningSummary } from '../reasoning'
import { detectVendor, displayModelName, normalizeModelId, vendorByKey } from '../vendor'

const loading = ref(true)
const editing = ref(false)
const saving = ref(false)
const catalog = ref<CatalogModel[]>([])

interface ModelForm {
  id: number
  inputs: ModelInput[]
  route_strategy: string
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
  config: ModelConfig
}

function blank(): ModelForm {
  const first = providers.value[0]
  return {
    id: 0,
    inputs: first ? [{ provider_id: first.id, upstream_name: '', input_modalities: [] }] : [],
    route_strategy: 'failover',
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
    config: { chat: {}, image: {}, video: {}, video_query: {} },
  }
}

const form = reactive<ModelForm>(blank())

const capabilities = computed(
  () =>
    state.meta?.capabilities || [
      { value: 'chat', label: '文本对话' },
      { value: 'image', label: '图片生成' },
      { value: 'video', label: '视频生成' },
      { value: 'embedding', label: '文本向量' },
    ],
)

const presets = computed<VideoPreset[]>(() => state.meta?.video_presets || [])

const tierOptions = [
  { value: '', label: '自动（按模型名推断）' },
  { value: 'light', label: '轻量 · 短问答' },
  { value: 'standard', label: '标准 · 日常任务' },
  { value: 'pro', label: '强力 · 复杂推理' },
]

// ---------- 思考等级 ----------
const reasoningModes = [
  { value: 'auto' as const, label: '自动识别' },
  { value: 'off' as const, label: '不支持思考' },
  { value: 'manual' as const, label: '手动指定' },
]
const reasoningDialects = [
  { value: 'reasoning_effort', label: 'reasoning_effort（OpenAI / GPT-5 / o 系列）' },
  { value: 'thinking_toggle', label: 'thinking 开关（GLM-4.5+ / 混元）' },
  { value: 'anthropic_thinking', label: 'thinking 预算（Claude）' },
  { value: 'gemini_thinking', label: 'thinkingBudget（Gemini）' },
]

// editingSpec 是正在编辑的模型当前被识别出的思考能力，用于回显判定依据。
const editingSpec = computed(() => models.value.find((m) => m.id === form.id)?.reasoning)

// 默认档位的可选项跟着「支持的档位」走，避免选出模型不接受的档。
const defaultLevelOptions = computed(() => {
  const allowed =
    form.reasoningMode === 'manual' && form.reasoningLevels.length
      ? form.reasoningLevels
      : editingSpec.value?.levels || REASONING_LEVELS.map((l) => l.id)
  // 声明恒开后 off 不可能生效，别让它出现在默认值里。
  return REASONING_LEVELS.filter(
    (l) => allowed.includes(l.id) && !(form.reasoningAlwaysOn && l.id === 'off')
  ).map((l) => ({
    id: l.id,
    label: reasoningLevelLabel(l.id),
  }))
})

// 勾上「恒开」就把 off 从选择里摘掉：留着它只会让人以为还能关。
watch(
  () => form.reasoningAlwaysOn,
  (on) => {
    if (!on) return
    form.reasoningLevels = form.reasoningLevels.filter((l) => l !== 'off')
    if (form.reasoningDefault === 'off') form.reasoningDefault = ''
  }
);

// currentContext 展示该模型当前生效的上下文窗口：
// 优先用表单里填写的值，其次是模型库探测值（都没填时后端还会按模型名推断）。
const currentContext = computed(() => {
  const typed = Number(form.context_length)
  if (typed > 0) return Math.round(typed)
  return models.value.find((m) => m.id === form.id)?.catalog_context_length || 0
})

const boundProviders = computed<Provider[]>(() =>
  form.inputs
    .map((i) => providers.value.find((p) => p.id === i.provider_id))
    .filter((p): p is Provider => !!p),
)

const hasTemplateProvider = computed(() => boundProviders.value.some((p) => p.kind === 'template'))
const needChat = computed(() => hasTemplateProvider.value && form.capability === 'chat')
const needImage = computed(() => hasTemplateProvider.value && form.capability === 'image')
const needVideo = computed(() => form.capability === 'video')

function catalogOf(providerID: number): CatalogModel[] {
  return catalog.value.filter((c) => c.provider_id === providerID && c.enabled)
}

async function load() {
  loading.value = true
  try {
    // 拉全量（含 usable 标记），由前端做「可用/不可用」筛选与统计；
    // 其余页面（调试台、秘钥等）默认拿到的就是已过滤的可用列表。
    const [p, m, c] = await Promise.all([
      api.listProviders(),
      api.listModels({ all: true }),
      api.listCatalog(),
    ])
    providers.value = p
    models.value = m
    catalog.value = c
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}

// 可用性筛选：默认只看可用的，调不通的模型不混在列表里误导人；
// 切到「不可用」或「全部」可以管理它们（配好渠道后自动恢复可用）。
const usableFilter = ref<'usable' | 'unusable' | 'all'>('usable')
const usableCount = computed(() => models.value.filter((m) => m.usable !== false).length)

// 上游筛选：只看绑定了某个渠道的模型（按模型的上游输入匹配，含多上游模型）。
const providerFilter = ref(0) // 0 = 全部上游
function modelProviderIDs(m: Model): number[] {
  if (m.inputs?.length) return m.inputs.map((i) => i.provider_id)
  return m.provider_ids?.length ? m.provider_ids : []
}

// 视图切换：卡片(块布局) / 列表。记到 localStorage，刷新不丢。
const VM_KEY = 'relay.ui.models.view'
const viewMode = ref<'block' | 'list'>('block')
try {
  const saved = localStorage.getItem(VM_KEY)
  if (saved === 'block' || saved === 'list') viewMode.value = saved
} catch {
  /* localStorage 不可用时忽略 */
}
watch(viewMode, (v) => {
  try {
    localStorage.setItem(VM_KEY, v)
  } catch {
    /* ignore */
  }
})

const shownModels = computed(() => {
  let list = models.value
  if (usableFilter.value === 'unusable') list = list.filter((m) => m.usable === false)
  else if (usableFilter.value === 'usable') list = list.filter((m) => m.usable !== false)
  if (providerFilter.value > 0) {
    const pid = providerFilter.value
    list = list.filter((m) => modelProviderIDs(m).includes(pid))
  }
  return list
})

// ---------- 分页：批量选择的全选只作用于当前页 ----------
const PAGE_SIZE = 50
const page = ref(1)
const pageCount = computed(() => Math.max(1, Math.ceil(shownModels.value.length / PAGE_SIZE)))
const pagedModels = computed(() =>
  shownModels.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE),
)
watch([usableFilter, providerFilter], () => {
  page.value = 1
})

// ---------- 批量操作（全选=当前筛选视图的当前页） ----------
const bat = useBatch(
  () => pagedModels.value.map((m: Model) => m.id),
  (ids, action) => api.batchModels(ids, action),
  load,
)

onMounted(load)

function ensureSpecs() {
  if (hasTemplateProvider.value && form.capability === 'chat' && !form.config.chat) form.config.chat = {}
  if (hasTemplateProvider.value && form.capability === 'image' && !form.config.image) form.config.image = {}
  if (form.capability === 'video') {
    if (!form.config.video) form.config.video = {}
    if (!form.config.video_query) form.config.video_query = {}
  }
}

watch([hasTemplateProvider, () => form.capability], ensureSpecs)

function addInput() {
  if (!providers.value.length) {
    toast('请先在「渠道」里创建上游', 'error')
    return
  }
  const used = new Set(form.inputs.map((i) => i.provider_id))
  const next = providers.value.find((p) => !used.has(p.id)) || providers.value[0]
  form.inputs.push({ provider_id: next.id, upstream_name: '', input_modalities: [] })
}

function moveInput(index: number, delta: number) {
  const target = index + delta
  if (target < 0 || target >= form.inputs.length) return
  const arr = form.inputs
  const tmp = arr[index]
  arr[index] = arr[target]
  arr[target] = tmp
}

function onProviderChange(input: ModelInput) {
  // 换了渠道，上游模型名一般也要换，交给用户重新选。
  input.upstream_name = ''
}

function openCreate() {
  if (!providers.value.length) {
    toast('请先在「渠道」里创建上游', 'error')
    return
  }
  Object.assign(form, blank())
  form.config = { chat: {}, image: {}, video: {}, video_query: {} }
  ensureSpecs()
  editing.value = true
}

function openEdit(m: Model) {
  let inputs: ModelInput[] = []
  if (m.inputs && m.inputs.length) {
    inputs = m.inputs.map((i) => ({
      provider_id: i.provider_id,
      upstream_name: i.upstream_name || m.upstream_name,
      input_modalities: i.input_modalities ? [...i.input_modalities] : [],
    }))
  } else if (m.provider_ids && m.provider_ids.length) {
    inputs = m.provider_ids.map((id) => ({ provider_id: id, upstream_name: m.upstream_name, input_modalities: [] }))
  }
  Object.assign(form, {
    id: m.id,
    inputs,
    route_strategy: m.config?.route_strategy || 'failover',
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
      m.config?.defaults && Object.keys(m.config.defaults).length ? prettyJSON(m.config.defaults) : '{}',
    rpm: m.config?.rpm ? String(m.config.rpm) : '',
    tpm: m.config?.tpm ? String(m.config.tpm) : '',
    price_in: m.config?.price_in ? String(m.config.price_in) : '',
    price_out: m.config?.price_out ? String(m.config.price_out) : '',
    price_image: m.config?.price_image ? String(m.config.price_image) : '',
    config: {
      chat: m.config?.chat ? JSON.parse(JSON.stringify(m.config.chat)) : undefined,
      image: m.config?.image ? JSON.parse(JSON.stringify(m.config.image)) : undefined,
      video: m.config?.video ? JSON.parse(JSON.stringify(m.config.video)) : undefined,
      video_query: m.config?.video_query ? JSON.parse(JSON.stringify(m.config.video_query)) : undefined,
    },
  })
  ensureSpecs()
  editing.value = true
}

function isSpecEmpty(s?: TemplateSpec | null): boolean {
  if (!s) return true
  const hasBody = !!s.body && Object.keys(s.body).length > 0
  const hasResp =
    !!s.response &&
    Object.values(s.response).some((v) => v && (typeof v !== 'object' || Object.keys(v as any).length > 0))
  return !s.path && !hasBody && !hasResp
}

function parseObject(text: string): { ok: boolean; value?: Record<string, any> } {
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

async function save() {
  if (!form.name.trim()) {
    toast('请填写对外模型名', 'error')
    return
  }
  const inputs = form.inputs
    .filter((i) => i.provider_id > 0 && i.upstream_name.trim())
    .map((i) => ({
      provider_id: i.provider_id,
      upstream_name: i.upstream_name.trim(),
      // 模态留空 = 交给后端按模型名自动推断；声明了才覆盖。
      input_modalities: i.input_modalities?.length ? i.input_modalities : undefined,
    }))
  if (!inputs.length) {
    toast('请至少配置一个上游（渠道 + 上游模型名）', 'error')
    return
  }
  const parsed = parseObject(form.defaultsText)
  if (!parsed.ok) {
    toast('默认参数必须是合法的 JSON 对象', 'error')
    return
  }

  const config: ModelConfig = {}
  if (form.system_prompt.trim()) config.system_prompt = form.system_prompt.trim()
  if (parsed.value && Object.keys(parsed.value).length) config.defaults = parsed.value
  if (inputs.length > 1) config.route_strategy = form.route_strategy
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
  if (needChat.value && !isSpecEmpty(form.config.chat)) config.chat = form.config.chat!
  if (needImage.value && !isSpecEmpty(form.config.image)) config.image = form.config.image!
  if (needVideo.value && !isSpecEmpty(form.config.video)) config.video = form.config.video!
  if (needVideo.value && !isSpecEmpty(form.config.video_query))
    config.video_query = form.config.video_query!

  saving.value = true
  try {
    await api.saveModel({
      id: form.id || undefined,
      inputs,
      upstream_name: inputs[0].upstream_name,
      name: form.name.trim(),
      capability: form.capability,
      config,
      enabled: form.enabled,
      remark: form.remark.trim(),
    })
    toast('模型已保存')
    editing.value = false
    await load()
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    saving.value = false
  }
}

async function remove(m: Model) {
  const ok = await confirmDialog({
    title: '删除模型',
    message: `确定删除模型「${m.name}」？使用它的客户端将立即无法调用。`,
    confirmText: '删除',
  })
  if (!ok) return
  try {
    await api.deleteModel(m.id)
    toast('已删除')
    await load()
  } catch (e: any) {
    toast(e.message || '删除失败', 'error')
  }
}

function applyPreset(preset: VideoPreset) {
  form.capability = 'video'
  form.config.video = preset.video ? JSON.parse(JSON.stringify(preset.video)) : {}
  form.config.video_query = preset.video_query ? JSON.parse(JSON.stringify(preset.video_query)) : {}
  toast('已套用预设：' + preset.name)
}

function capBadge(cap: string) {
  return { chat: 'brand', image: 'warn', video: 'ok', embedding: '' }[cap] || ''
}

function inputSummary(m: Model) {
  const list = m.inputs?.length ? m.inputs : []
  if (!list.length) return m.upstream_name || '—'
  const first = list[0]
  const name = providers.value.find((p) => p.id === first.provider_id)?.name || `#${first.provider_id}`
  return `${name} · ${first.upstream_name}`
}

// ---------- 多模态聚合：把多个单模态上游挂到同一个对外模型 ----------
//
// 引擎按「请求实际用到的输入模态」过滤目标（expandTargets + inputModalitiesMatch）：
// 纯文本请求可以命中任何上游；带图/带音频的请求只会路由到声明（或按名称推断）
// 支持对应模态的上游。因此把「纯文本模型」排在前面、「多模态模型」排在后面，
// 一个对外模型名就能同时服务两类请求，并保留渠道内故障转移。

const MODALITY_OPTIONS = [
  { value: 'text', label: '文本' },
  { value: 'image', label: '图片' },
  { value: 'audio', label: '音频' },
]

function toggleInputModality(inp: ModelInput, v: string) {
  const set = new Set(inp.input_modalities || [])
  if (set.has(v)) set.delete(v)
  else set.add(v)
  inp.input_modalities = Array.from(set)
}

function modalityLabel(inp: ModelInput): string {
  const list = inp.input_modalities || []
  if (!list.length) return '自动推断'
  return list
    .map((v) => MODALITY_OPTIONS.find((o) => o.value === v)?.label || v)
    .join('+')
}

// aggregationNote 生成模型列表里的聚合路由说明；没有声明模态时返回空串。
function aggregationNote(m: Model): string {
  const list = m.inputs || []
  if (m.capability !== 'chat' || list.length < 2) return ''
  const declared = list.filter((i) => i.input_modalities?.length)
  if (!declared.length) return ''
  const parts: string[] = []
  const textOnly = declared.filter((i) => i.input_modalities!.length === 1 && i.input_modalities![0] === 'text')
  const vision = declared.filter((i) => i.input_modalities!.includes('image'))
  const audio = declared.filter((i) => i.input_modalities!.includes('audio'))
  if (textOnly.length) parts.push('纯文本 → ' + textOnly.map((i) => i.upstream_name).join('/'))
  if (vision.length) parts.push('带图 → ' + vision.map((i) => i.upstream_name).join('/'))
  if (audio.length) parts.push('带音频 → ' + audio.map((i) => i.upstream_name).join('/'))
  return parts.join('；')
}

function inputCount(m: Model): number {
  if (m.inputs?.length) return m.inputs.length
  return m.provider_ids?.length || 1
}

// ---------- 多模态自动聚合 ----------
// 扫描模型库，把「能读图但没被利用起来」的视觉上游自动变成聚合配置：
// 已被模型引用的 → 补声明模态；没被引用的 → 新建聚合模型（视觉主上游 + 纯文本故障转移）。
// 先出计划、前端勾选、再应用，避免一键改一堆。

const aggOpen = ref(false)
const aggLoading = ref(false)
const aggApplying = ref(false)
const aggPlan = ref<{ declares: AggDeclareItem[]; creates: AggCreateItem[] } | null>(null)
const aggSelDeclares = ref<Record<string, boolean>>({})
const aggSelCreates = ref<Record<string, boolean>>({})

const aggSelCount = computed(
  () =>
    Object.values(aggSelDeclares.value).filter(Boolean).length +
    Object.values(aggSelCreates.value).filter(Boolean).length,
)

async function openAggregate() {
  aggOpen.value = true
  aggLoading.value = true
  try {
    const plan = await api.autoAggregate({})
    aggPlan.value = plan
    aggSelDeclares.value = Object.fromEntries(plan.declares.map((d) => [d.key, true]))
    aggSelCreates.value = Object.fromEntries(plan.creates.map((c) => [c.key, true]))
  } catch (e: any) {
    toast(e.message || '生成聚合计划失败', 'error')
    aggOpen.value = false
  } finally {
    aggLoading.value = false
  }
}

async function applyAggregate() {
  if (!aggPlan.value) return
  const declares = aggPlan.value.declares.filter((d) => aggSelDeclares.value[d.key]).map((d) => d.key)
  const creates = aggPlan.value.creates.filter((c) => aggSelCreates.value[c.key]).map((c) => c.key)
  if (!declares.length && !creates.length) {
    toast('请至少勾选一项', 'error')
    return
  }
  aggApplying.value = true
  try {
    const res = await api.autoAggregate({ apply: true, declares, creates })
    toast(`已应用 ${res.applied ?? 0} 项聚合配置`)
    aggOpen.value = false
    await load()
  } catch (e: any) {
    toast(e.message || '应用失败', 'error')
  } finally {
    aggApplying.value = false
  }
}

function modalityText(list: string[]): string {
  return list.map((v) => MODALITY_OPTIONS.find((o) => o.value === v)?.label || v).join('+')
}

// ---------- 上游健康画像 ----------
// 每次真实调用的滚动累计（成功率 / EWMA 延迟 / 连续失败），重启不丢。
// 路由自学习的数据来源：连续失败 >= 3 的上游会被自动排到尝试队列尾部。

const profileOpen = ref(false)
const profileLoading = ref(false)
const profileList = ref<UpstreamStat[]>([])

async function openProfile() {
  profileOpen.value = true
  profileLoading.value = true
  try {
    profileList.value = await api.upstreamStats()
  } catch (e: any) {
    toast(e.message || '加载画像失败', 'error')
  } finally {
    profileLoading.value = false
  }
}

function rateText(s: UpstreamStat): string {
  if (s.success_rate === undefined || s.success_rate < 0) return '—'
  return s.success_rate.toFixed(1) + '%'
}

function rateClass(s: UpstreamStat): string {
  const r = s.success_rate ?? -1
  if (r < 0) return ''
  if (r >= 95) return 'ok'
  if (r >= 70) return ''
  return 'danger'
}

function healthLabel(s: UpstreamStat): string {
  if (s.consec_fails >= 3) return '连续失败 ' + s.consec_fails + ' 次'
  if (s.consec_fails > 0) return '最近失败 ' + s.consec_fails + ' 次'
  if (s.ok_count > 0) return '正常'
  return '新上游'
}

function healthClass(s: UpstreamStat): string {
  if (s.consec_fails >= 3) return 'danger'
  if (s.consec_fails > 0) return 'warn'
  if (s.ok_count > 0) return 'ok'
  return 'brand'
}

// ---------- 快速建模：按模型名自动识别 + 一键匹配上游 ----------
// 不再让用户写自然语言提示词（"帮我把 XX 的模型整合成 YY"），也不消耗 token：
// 直接把模型库里的候选按「归一化模型名」分组 —— 同一个模型在不同渠道上的写法
// 会收敛到一组（meta/llama-3.1-70b-instruct 与 llama-3.1-70b 视为同族），
// 一组就是一个建议的对外模型，组里的每条记录就是一条匹配好的上游。
// 用户只需要挑厂商（预设点）、勾几组、点生成。

interface QuickUpstream {
  provider_id: number
  provider_name: string
  provider_kind: string
  upstream_name: string
  input_modalities: string[]
  context_length: number
}

interface QuickGroup {
  key: string
  /** 建议的对外模型名 */
  name: string
  capability: string
  vendor: string
  upstreams: QuickUpstream[]
  /** 同名对外模型已存在时指向它，生成动作退化为「补齐上游」 */
  existing?: Model
  selected: boolean
}

const quickOpen = ref(false)
const quickBuilding = ref(false)
const quickGroups = ref<QuickGroup[]>([])
const quickVendor = ref('') // '' = 全部厂商
const quickCap = ref('chat')
const quickOnlyMulti = ref(false)

const quickModel = computed(() => {
  const list = quickGroups.value.filter((g) => g.selected)
  const creates = list.filter((g) => !g.existing).length
  const updates = list.filter((g) => g.existing).length
  return { total: list.length, creates, updates }
})

// 厂商预设点：带 logo、带组数，点一下就把列表筛到这一家。
const quickVendors = computed(() => {
  const map = new Map<string, { key: string; label: string; count: number }>()
  for (const g of quickGroups.value) {
    const vendor = vendorByKey(g.vendor)
    const hit = map.get(vendor.key)
    if (hit) hit.count++
    else map.set(vendor.key, { key: vendor.key, label: vendor.label, count: 1 })
  }
  return [...map.values()].sort((a, b) => b.count - a.count)
})

const quickShown = computed(() => {
  let list = quickGroups.value.filter((g) => g.capability === quickCap.value)
  if (quickVendor.value) list = list.filter((g) => g.vendor === quickVendor.value)
  if (quickOnlyMulti.value) list = list.filter((g) => g.upstreams.length >= 2)
  // 多上游的排前面：一眼就能看到「哪些模型能真的做故障转移」。
  return [...list].sort((a, b) => b.upstreams.length - a.upstreams.length || a.name.localeCompare(b.name))
})

const quickCapOptions = computed(() => {
  const keys = [...new Set(quickGroups.value.map((g) => g.capability))]
  const order = ['chat', 'image', 'video', 'embedding', 'speech', 'transcription']
  return order.filter((k) => keys.includes(k)).map((k) => ({ value: k, label: capLabel(k), count: quickGroups.value.filter((g) => g.capability === k).length }))
})

async function openQuick() {
  quickOpen.value = true
  quickBuilding.value = true
  try {
    if (!catalog.value.length) catalog.value = await api.listCatalog()
    if (!providers.value.length) providers.value = await api.listProviders()
    buildQuickGroups()
  } catch (e: any) {
    toast(e.message || '读取模型库失败', 'error')
  } finally {
    quickBuilding.value = false
  }
}

function buildQuickGroups() {
  const enabledProviders = new Map(providers.value.filter((p) => p.enabled).map((p) => [p.id, p]))
  const buckets = new Map<string, QuickGroup>()
  for (const c of catalog.value) {
    if (!c.enabled) continue
    const p = enabledProviders.get(c.provider_id)
    if (!p) continue
    const key = `${c.capability}::${normalizeModelId(c.model_id)}`
    if (!key.endsWith('::')) {
      let g = buckets.get(key)
      if (!g) {
        g = {
          key,
          name: c.model_id,
          capability: c.capability,
          vendor: detectVendor(c.model_id, p.name, p.kind).key,
          upstreams: [],
          selected: false,
        }
        g.name = displayModelName(c.model_id)
        buckets.set(key, g)
      }
      // 建议名取「最干净」的写法：不带组织前缀、长度短的优先，
      // 最后统一去掉 org/ 前缀（对外模型名不需要 org 信息）。
      if (nameScore(c.model_id) < nameScore(g.name)) g.name = displayModelName(c.model_id)
      if (!g.upstreams.some((u) => u.provider_id === c.provider_id && u.upstream_name === c.model_id)) {
        g.upstreams.push({
          provider_id: c.provider_id,
          provider_name: p.name,
          provider_kind: p.kind,
          upstream_name: c.model_id,
          input_modalities: c.input_modalities || [],
          context_length: c.context_length || 0,
        })
      }
    }
  }

  const groups = [...buckets.values()]
  // 已存在的同名对外模型：标记出来，生成时只补上游、不重复创建。
  const byName = new Map(models.value.map((m) => [m.name.toLowerCase(), m]))
  for (const g of groups) {
    g.existing = byName.get(g.name.toLowerCase())
    const missing = g.existing
      ? g.upstreams.filter(
          (u) => !g.existing!.inputs?.some((i) => i.provider_id === u.provider_id && i.upstream_name === u.upstream_name),
        ).length
      : g.upstreams.length
    // 默认只勾「多上游聚合」和「已有同名模型但缺上游」这两种有明确收益的；
    // 单上游模型默认不建——一口气生成几十个单上游模型等于把模型页塞满，
    // 需要的话打开「包含单上游模型」再手动全选。
    g.selected = g.capability === 'chat' && (g.upstreams.length >= 2 || (g.existing && missing > 0))
  }
  groups.sort((a, b) => b.upstreams.length - a.upstreams.length || a.name.localeCompare(b.name))
  quickGroups.value = groups
  quickVendor.value = ''
  if (!quickCapOptions.value.some((o) => o.value === quickCap.value)) {
    quickCap.value = quickCapOptions.value[0]?.value || 'chat'
  }
}

// nameScore 越小越"干净"：没有组织前缀、没有版本尾巴、名字短的优先当对外名。
function nameScore(name: string): number {
  let s = 0
  if (name.includes('/')) s += 100
  if (/-(instruct|chat|preview|latest)$/i.test(name)) s += 20
  return s + name.length / 100
}

function quickInputs(g: QuickGroup): ModelInput[] {
  return g.upstreams.map((u) => ({
    provider_id: u.provider_id,
    upstream_name: u.upstream_name,
    input_modalities: u.input_modalities,
  }))
}

function toggleQuickAll(on: boolean) {
  for (const g of quickShown.value) g.selected = on
}

async function applyQuick() {
  const picked = quickGroups.value.filter((g) => g.selected)
  if (!picked.length) {
    toast('先勾选要生成的模型', 'error')
    return
  }
  quickBuilding.value = true
  let created = 0
  let merged = 0
  for (const g of picked) {
    try {
      if (g.existing) {
        // 补齐上游：保留用户已有的顺序与备注，只把缺的接在末尾。
        const inputs = [...(g.existing.inputs || [])]
        for (const u of g.upstreams) {
          if (!inputs.some((i) => i.provider_id === u.provider_id && i.upstream_name === u.upstream_name)) {
            inputs.push({ provider_id: u.provider_id, upstream_name: u.upstream_name, input_modalities: u.input_modalities })
          }
        }
        await api.saveModel({ ...g.existing, inputs })
        merged++
      } else {
        await api.saveModel({
          id: 0,
          name: g.name,
          upstream_name: g.upstreams[0]?.upstream_name || '',
          capability: g.capability,
          enabled: true,
          remark: '',
          inputs: quickInputs(g),
          config: {
            route_strategy: 'failover',
            context_length: Math.max(0, ...g.upstreams.map((u) => u.context_length)),
          },
        } as any)
        created++
      }
    } catch (e: any) {
      toast(`「${g.name}」生成失败：${e.message || '未知错误'}`, 'error')
    }
  }
  quickBuilding.value = false
  if (created || merged) {
    toast(`已生成 ${created} 个模型${merged ? `，补齐 ${merged} 个已有模型的上游` : ''}`)
    quickOpen.value = false
    // 新模型的渠道可能还没配密钥（usable=false），默认筛选会把它藏起来，
    // 用户会以为没生成成功——这里直接切到「全部」，让结果立刻可见。
    usableFilter.value = 'all'
    await load()
  }
}

// ---------- WorkBuddy 渠道聚合建模 ----------
// 一个对外模型 = N 个 WB 渠道 × M 个上游模型；以后新渠道授权成功会自动接进来。
const wbAggOpen = ref(false)
const wbAggLoading = ref(false)
const wbAggApplying = ref(false)
const wbAggOptions = ref<WBAggOptions>({ providers: [], models: [] })
const wbAggProviders = ref<number[]>([])
const wbAggModels = ref<string[]>([])
const wbAggName = ref('HY4')
const wbAggPlan = ref<WBAggPlan | null>(null)
const wbAggErr = ref('')

async function openWBAgg() {
  wbAggOpen.value = true
  wbAggLoading.value = true
  wbAggPlan.value = null
  wbAggErr.value = ''
  try {
    const o = await api.wbAggregateOptions()
    wbAggOptions.value = o
    wbAggProviders.value = o.providers.filter((p) => p.enabled).map((p) => p.id)
    // 默认勾「支持渠道数最多」的 4 个模型，正好对应常见的 4 个上游模型打通全部渠道。
    wbAggModels.value = o.models.slice(0, 4).map((m) => m.model_id)
    await previewWBAgg()
  } catch (e: any) {
    wbAggErr.value = e.message || '读取 WorkBuddy 渠道 / 模型库失败'
  } finally {
    wbAggLoading.value = false
  }
}

function wbAggPayload(apply: boolean) {
  return {
    name: wbAggName.value.trim(),
    provider_ids: wbAggProviders.value,
    upstream_names: wbAggModels.value,
    apply,
  }
}

async function previewWBAgg() {
  wbAggPlan.value = null
  wbAggErr.value = ''
  if (!wbAggName.value.trim() || !wbAggProviders.value.length || !wbAggModels.value.length) return
  try {
    wbAggPlan.value = (await api.wbAggregate(wbAggPayload(false))) as WBAggPlan
  } catch (e: any) {
    wbAggErr.value = e.message || '生成计划失败'
  }
}

async function applyWBAgg() {
  wbAggApplying.value = true
  try {
    const res = (await api.wbAggregate(wbAggPayload(true))) as WBAggResult
    toast(
      res.created
        ? `已创建对外模型「${res.model.name}」，接入 ${res.added} 条上游`
        : `已向「${res.model.name}」追加 ${res.added} 条上游`,
    )
    wbAggOpen.value = false
    usableFilter.value = 'all'
    await load()
  } catch (e: any) {
    toast(e.message || '聚合建模失败', 'error')
  } finally {
    wbAggApplying.value = false
  }
}

function toggleWBAggAllProviders(on: boolean) {
  wbAggProviders.value = on
    ? wbAggOptions.value.providers.filter((p) => p.enabled).map((p) => p.id)
    : []
  previewWBAgg()
}

function toggleWBAggAllModels(on: boolean) {
  wbAggModels.value = on ? wbAggOptions.value.models.map((m) => m.model_id) : []
  previewWBAgg()
}

// 立即重拉官方目录，并让新上架的模型马上出现在候选里（保留已勾选的项）。
const wbCatalogRefreshing = ref(false)
async function refreshWBCatalog() {
  wbCatalogRefreshing.value = true
  try {
    const res = await api.wbCatalogRefresh()
    toast(
      `模型库已刷新：${res.providers} 个渠道成功、新增/更新 ${res.changed} 条` +
        (res.failed ? `，${res.failed} 个渠道失败` : ''),
    )
    const o = await api.wbAggregateOptions()
    wbAggOptions.value = o
    wbAggModels.value = wbAggModels.value.filter((id) => o.models.some((m) => m.model_id === id))
    wbAggProviders.value = wbAggProviders.value.filter((id) => o.providers.some((p) => p.id === id))
    await previewWBAgg()
  } catch (e: any) {
    toast(e.message || '刷新模型库失败', 'error')
  } finally {
    wbCatalogRefreshing.value = false
  }
}

// ---------- 一键连通测试 ----------
// 走调试台入口对模型发一条最小请求，验证「对外模型 → 上游 → 密钥」整条链路，
// 并回显实际命中的渠道与耗时。仅支持 chat（image 会真实出图、花钱，留去调试台试）。
const testResults = ref<
  Record<string, { state: 'running' | 'ok' | 'fail'; ms?: number; provider?: string; error?: string }>
>({})

async function testModel(m: Model) {
  const cur = testResults.value[m.name]
  if (cur?.state === 'running') return
  if (m.capability !== 'chat') {
    toast('一键测试目前只支持文本模型，其他能力请去调试台手动试', 'error')
    return
  }
  testResults.value = { ...testResults.value, [m.name]: { state: 'running' } }
  const started = performance.now()
  try {
    const res = await api.playgroundChat({
      model: m.name,
      stream: false,
      messages: [{ role: 'user', content: 'ping' }],
      max_tokens: 8,
    })
    testResults.value = {
      ...testResults.value,
      [m.name]: {
        state: 'ok',
        ms: Math.round(performance.now() - started),
        provider: res?.provider || '',
      },
    }
  } catch (e: any) {
    testResults.value = {
      ...testResults.value,
      [m.name]: {
        state: 'fail',
        ms: Math.round(performance.now() - started),
        error: e.message || '测试失败',
      },
    }
  }
}

function testTip(m: Model): string {
  const r = testResults.value[m.name]
  if (!r) return '发一条 ping 验证整条链路'
  if (r.state === 'running') return '测试中…'
  if (r.state === 'ok') return `命中 ${r.provider || '上游'} · ${r.ms} ms`
  return r.error || '测试失败'
}

// ---------- 指定上游测试：上游列里的每个 chip 可单独点击测连通 ----------
// 跳过调度/熔断/画像直打该渠道，逐上游排查「哪个号不通」。
const upTestResults = ref<Record<string, { state: 'running' | 'ok' | 'fail'; ms?: number; error?: string }>>({})

function modelInputs(m: Model): ModelInput[] {
  if (m.inputs?.length) return m.inputs
  return (m.provider_ids || []).map((id) => ({ provider_id: id, upstream_name: m.upstream_name }))
}

function upTestKey(m: Model, inp: ModelInput): string {
  return `${m.id}:${inp.provider_id}:${inp.upstream_name}`
}

function upTestState(m: Model, inp: ModelInput) {
  return upTestResults.value[upTestKey(m, inp)]
}

function upTestTip(m: Model, inp: ModelInput): string {
  const r = upTestState(m, inp)
  const label = inputLabel(inp)
  if (!r) return `单独测试上游「${label}」`
  if (r.state === 'running') return `正在测试「${label}」…`
  if (r.state === 'ok') return `「${label}」测试通过（${r.ms} ms）`
  return `「${label}」测试失败：${r.error || '未知错误'}`
}

function inputLabel(inp: ModelInput): string {
  const pname = providers.value.find((p) => p.id === inp.provider_id)?.name || `#${inp.provider_id}`
  return inp.upstream_name ? `${pname} · ${inp.upstream_name}` : pname
}

// ---------- 列表卡片：上游链折叠 ----------
// 一个聚合模型可能挂十几二十个上游，全平铺会把每一行撑成一堵墙。
// 默认只展示前 3 个（足够看出主备关系），其余折叠成「+N」，点开再看全量。
const ROUTE_PREVIEW = 3
const expandedModels = reactive(new Set<number>())

function providerName(id: number): string {
  return providers.value.find((p) => p.id === id)?.name || `#${id}`
}

function visibleInputs(m: Model): ModelInput[] {
  const list = modelInputs(m)
  if (expandedModels.has(m.id) || list.length <= ROUTE_PREVIEW) return list
  return list.slice(0, ROUTE_PREVIEW)
}

function hiddenInputCount(m: Model): number {
  const list = modelInputs(m)
  if (expandedModels.has(m.id) || list.length <= ROUTE_PREVIEW) return 0
  return list.length - ROUTE_PREVIEW
}

function toggleExpandModel(id: number) {
  if (expandedModels.has(id)) expandedModels.delete(id)
  else expandedModels.add(id)
}

// routeLabel 把调度策略翻成一句短话，替代原来那句冗长的说明文字。
function routeLabel(m: Model): string {
  const strategy = m.config?.route_strategy || 'failover'
  if (inputCount(m) <= 1) return ''
  return { failover: '主备切换', round_robin: '轮询', random: '随机' }[strategy] || strategy
}

// extraModalityText 只标出「文本以外」的模态：
// 绝大多数上游都是纯文本，给每个 chip 都挂一个「文本」小标签纯属噪音。
function extraModalityText(inp: ModelInput): string {
  const extra = (inp.input_modalities || []).filter((v) => v !== 'text')
  if (!extra.length) return ''
  return modalityText(extra)
}

// aggShort 是多模态聚合的一句话摘要（完整内容放 title）。
function aggShort(m: Model): string {
  const note = aggregationNote(m)
  if (!note) return ''
  const parts = note.split('；').length
  return `多模态聚合 · ${parts} 条路由规则`
}

async function testUpstream(m: Model, inp: ModelInput) {
  const key = upTestKey(m, inp)
  if (upTestResults.value[key]?.state === 'running') return
  upTestResults.value = { ...upTestResults.value, [key]: { state: 'running' } }
  const started = performance.now()
  try {
    const res = await api.testModelUpstream(m.id, inp.provider_id)
    const ms = Math.round(performance.now() - started)
    upTestResults.value = { ...upTestResults.value, [key]: { state: 'ok', ms } }
    toast(`「${inputLabel(inp)}」测试通过（${ms} ms）`, 'success')
  } catch (e: any) {
    const ms = Math.round(performance.now() - started)
    upTestResults.value = { ...upTestResults.value, [key]: { state: 'fail', ms, error: e.message || '测试失败' } }
    toast(`「${inputLabel(inp)}」测试失败：${e.message || '未知错误'}`, 'error')
  }
}

function tierLabel(m: Model) {
  const t = m.config?.tier
  if (!t) return '自动'
  return tierName(t)
}

function tierName(t: string) {
  return ({ light: '轻量', standard: '标准', pro: '强力' })[t] || t
}

// ---------- 智力测评 ----------

// 主模型当考官：三道固定题（数学 / 逻辑 / 指令遵循）考每个文本模型，
// 主模型按参考答案打 0-100 分，档位随分数写回，auto 同档位内优先选高分模型。
const benchOpen = ref(false)
const benchBusy = ref('') // 正在测评的模型名；'__all__' 表示全部测评中
const benchErr = ref<Record<string, string>>({})
const systemModel = computed(() => state.meta?.settings?.system_model || '')

// 被测对象：启用且可用的文本模型，排除 auto（是规则不是模型）与主模型（考官本人）。
const benchModels = computed(() =>
  models.value.filter(
    (m) =>
      m.enabled &&
      m.usable !== false &&
      m.capability === 'chat' &&
      m.name !== 'auto' &&
      m.name !== systemModel.value,
  ),
)

function openBench() {
  if (!systemModel.value) {
    toast('请先在「设置 → 通用 → 系统级 AI 模型」里指定主模型，由它担任考官', 'error')
    return
  }
  benchErr.value = {}
  benchOpen.value = true
}

async function runBench(name: string) {
  benchErr.value = { ...benchErr.value, [name]: '' }
  try {
    const r = await api.benchmarkModel(name)
    // 测评产物就地写进本地列表，省一次整页刷新。
    const m = models.value.find((x) => x.name === name)
    if (m) m.config = { ...m.config, tier: r.tier, intelligence: r.score }
    toast(`「${name}」测评完成：${r.score} 分（${tierName(r.tier)}）`)
  } catch (e: any) {
    benchErr.value = { ...benchErr.value, [name]: e.message || '测评失败' }
  }
}

async function runBenchAll() {
  if (!benchModels.value.length) return
  benchBusy.value = '__all__'
  try {
    for (const m of benchModels.value) {
      benchBusy.value = m.name
      await runBench(m.name)
    }
  } finally {
    benchBusy.value = ''
  }
}
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>模型</h2>
        <p>
          对外模型可以组合多个上游（每个上游是「渠道 + 模型名」），失败时自动切换；上游模型名可从
          <router-link to="/catalog">模型库</router-link> 里挑。
        </p>
      </div>
      <div class="row">
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <RouterLink class="btn btn-sm" to="/builtin">内置模型</RouterLink>
        <button class="btn btn-sm" @click="openBench">智力测评</button>
        <button class="btn btn-sm" @click="openAggregate">多模态自动聚合</button>
        <button
          class="btn btn-ai btn-sm"
          @click="openWBAgg"
          title="选 WorkBuddy 渠道 × 上游模型，聚合成一个对外模型；新渠道授权成功后会自动接入"
        >
          WB 聚合建模
        </button>
        <button class="btn btn-sm" @click="openProfile">上游画像</button>
        <button class="btn btn-ai btn-sm" @click="openQuick" title="按模型名自动识别厂商与同族上游，一键生成对外模型">
          快速建模
        </button>
        <button class="btn btn-primary btn-sm" @click="openCreate">新建模型</button>
      </div>
    </div>

    <div class="toolbar">
      <div class="row" style="gap: 6px">
        <button
          class="btn btn-sm"
          :class="usableFilter === 'usable' ? '' : 'btn-ghost'"
          @click="usableFilter = 'usable'"
        >
          可用（{{ usableCount }}）
        </button>
        <button
          class="btn btn-sm"
          :class="usableFilter === 'unusable' ? '' : 'btn-ghost'"
          @click="usableFilter = 'unusable'"
        >
          不可用（{{ models.length - usableCount }}）
        </button>
        <button
          class="btn btn-sm"
          :class="usableFilter === 'all' ? '' : 'btn-ghost'"
          @click="usableFilter = 'all'"
        >
          全部
        </button>
        <select v-model.number="providerFilter" class="select" style="width: 190px" title="按绑定渠道筛选模型">
          <option :value="0">全部上游（{{ models.length }}）</option>
          <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
        </select>
        <div class="view-toggle" role="group" aria-label="视图切换">
          <button type="button" :class="{ active: viewMode === 'block' }" @click="viewMode = 'block'" title="卡片 / 块布局">
            <span class="vt-ico">▦</span> 卡片
          </button>
          <button type="button" :class="{ active: viewMode === 'list' }" @click="viewMode = 'list'" title="列表布局">
            <span class="vt-ico">☰</span> 列表
          </button>
        </div>
      </div>
      <span class="muted" style="font-size: 12px">
        不可用 = 绑定渠道都没配密钥、连通测试也没通过过；配好渠道后会自动恢复可用。
      </span>
    </div>

    <div v-if="loading" class="table-wrap">
      <table class="table">
        <tbody>
          <tr v-for="i in 4" :key="i">
            <td v-for="j in 6" :key="j"><div class="skeleton" /></td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else-if="shownModels.length" class="model-list-wrap">
      <BatchBar :count="bat.selCount.value" :busy="bat.batchBusy.value" @act="bat.batch" @clear="bat.clearSel" />
      <div class="model-list-head">
        <label class="mc-all">
          <input
            type="checkbox"
            class="row-check"
            :checked="bat.allSelected.value"
            :indeterminate="bat.someSelected.value"
            @change="bat.toggleAll"
          />
          <span>全选当前页</span>
        </label>
        <span class="muted">共 {{ shownModels.length }} 个模型</span>
      </div>
      <!-- 块布局：响应式卡片网格 -->
      <div v-if="viewMode === 'block'" class="model-list">
        <article
          v-for="m in pagedModels"
          :key="m.id"
          class="model-card"
          :class="{ 'is-selected': bat.sel.value.has(m.id), 'is-off': !m.enabled || m.usable === false }"
        >
          <label class="mc-check">
            <input type="checkbox" class="row-check" :checked="bat.sel.value.has(m.id)" @change="bat.toggleSel(m.id)" />
          </label>

          <div class="mc-body">
            <div class="mc-top">
              <div class="mc-head">
                <VendorLogo :name="m.name" :provider="m.provider_name" :kind="m.provider_kind" size="md" />
                <span class="mc-name mono">{{ m.name }}</span>
                <span class="badge" :class="capBadge(m.capability)">{{ capLabel(m.capability) }}</span>
                <span class="mc-tier">{{ tierLabel(m) }}</span>
                <span
                  v-if="reasoningSummary(m.reasoning)"
                  class="mc-think"
                  :class="{ 'is-always': m.reasoning?.always_on, 'is-toggle': m.reasoning?.granularity === 'toggle' }"
                  :title="`思考等级：${reasoningSummary(m.reasoning)}${m.reasoning?.source ? '（' + m.reasoning.source + '）' : ''}`"
                >
                  思考 {{ reasoningSummary(m.reasoning) }}
                </span>
                <span v-if="m.config?.intelligence" class="mc-score" title="智力测评分">{{ m.config.intelligence }} 分</span>
              </div>
              <div class="mc-status">
                <span v-if="!m.enabled" class="badge"><span class="dot" />停用</span>
                <span
                  v-else-if="m.usable === false"
                  class="badge danger"
                  title="绑定渠道都没配密钥且连通测试未通过"
                >
                  <span class="dot" />不可用
                </span>
                <span v-else class="badge ok"><span class="dot" />可用</span>
              </div>
            </div>
            <div v-if="m.remark" class="mc-remark">{{ m.remark }}</div>

            <div class="mc-route">
              <template v-for="(inp, idx) in visibleInputs(m)" :key="idx">
                <button
                  type="button"
                  class="up-chip"
                  :class="{
                    ok: upTestState(m, inp)?.state === 'ok',
                    fail: upTestState(m, inp)?.state === 'fail',
                  }"
                  :disabled="upTestState(m, inp)?.state === 'running'"
                  :title="upTestTip(m, inp)"
                  @click="testUpstream(m, inp)"
                >
                  <span class="up-rank">{{ idx + 1 }}</span>
                  <span class="up-prov">{{ providerName(inp.provider_id) }}</span>
                  <span class="up-sep">·</span>
                  <span class="up-model mono">{{ inp.upstream_name || '自动' }}</span>
                  <span v-if="extraModalityText(inp)" class="up-mod">{{ extraModalityText(inp) }}</span>
                  <span v-if="upTestState(m, inp)" class="up-state">
                    {{
                      upTestState(m, inp)!.state === 'ok'
                        ? '✓'
                        : upTestState(m, inp)!.state === 'fail'
                          ? '✕'
                          : '…'
                    }}
                  </span>
                </button>
              </template>
              <button
                v-if="hiddenInputCount(m)"
                type="button"
                class="up-chip more"
                :title="`展开其余 ${hiddenInputCount(m)} 个上游`"
                @click="toggleExpandModel(m.id)"
              >
                +{{ hiddenInputCount(m) }}
              </button>
              <button
                v-else-if="expandedModels.has(m.id) && inputCount(m) > ROUTE_PREVIEW"
                type="button"
                class="up-chip more"
                title="收起"
                @click="toggleExpandModel(m.id)"
              >
                收起
              </button>
            </div>

            <div class="mc-foot">
              <div class="mc-notes">
                <span v-if="routeLabel(m)" class="mc-note">{{ routeLabel(m) }}</span>
                <span v-if="aggShort(m)" class="mc-note" :title="aggregationNote(m)">{{ aggShort(m) }}</span>
                <span v-if="!modelInputs(m).length" class="mc-note">未绑定上游 · {{ inputSummary(m) }}</span>
                <span
                  v-if="testResults[m.name] && testResults[m.name].state !== 'running'"
                  class="mc-note mc-test"
                  :style="{ color: testResults[m.name].state === 'fail' ? 'var(--danger)' : 'var(--ok)' }"
                >
                  {{ testTip(m) }}
                </span>
              </div>
              <div class="mc-actions">
                <button
                  class="btn btn-sm btn-ghost"
                  :disabled="testResults[m.name]?.state === 'running'"
                  :title="testTip(m)"
                  @click="testModel(m)"
                >
                  {{ testResults[m.name]?.state === 'running' ? '测试中…' : '测试' }}
                </button>
                <button class="btn btn-sm btn-ghost" @click="openEdit(m)">编辑</button>
                <button class="btn btn-sm btn-ghost danger" @click="remove(m)">删除</button>
              </div>
            </div>
          </div>
        </article>
      </div>

      <!-- 列表布局：紧凑单行 -->
      <div v-else class="model-rows">
        <div
          v-for="m in pagedModels"
          :key="m.id"
          class="m-row"
          :class="{ 'is-selected': bat.sel.value.has(m.id), 'is-off': !m.enabled || m.usable === false }"
        >
          <label class="mr-check">
            <input type="checkbox" class="row-check" :checked="bat.sel.value.has(m.id)" @change="bat.toggleSel(m.id)" />
          </label>
          <div class="mr-logo">
            <VendorLogo :name="m.name" :provider="m.provider_name" :kind="m.provider_kind" size="sm" />
          </div>
          <div class="mr-main">
            <span class="mc-name mono">{{ m.name }}</span>
            <span class="badge" :class="capBadge(m.capability)">{{ capLabel(m.capability) }}</span>
            <span class="mc-tier">{{ tierLabel(m) }}</span>
            <span
              v-if="reasoningSummary(m.reasoning)"
              class="mc-think"
              :class="{ 'is-always': m.reasoning?.always_on, 'is-toggle': m.reasoning?.granularity === 'toggle' }"
            >思考 {{ reasoningSummary(m.reasoning) }}</span>
            <span v-if="m.config?.intelligence" class="mc-score">{{ m.config.intelligence }} 分</span>
          </div>
          <div class="mr-route" :title="modelInputs(m).map((i) => providerName(i.provider_id) + ' · ' + (i.upstream_name || '自动')).join('；')">
            <template v-for="(inp, idx) in visibleInputs(m)" :key="idx">
              <button
                type="button"
                class="up-chip sm"
                :class="{ ok: upTestState(m, inp)?.state === 'ok', fail: upTestState(m, inp)?.state === 'fail' }"
                :disabled="upTestState(m, inp)?.state === 'running'"
                :title="upTestTip(m, inp)"
                @click="testUpstream(m, inp)"
              >
                <span class="up-rank">{{ idx + 1 }}</span>
                <span class="up-prov">{{ providerName(inp.provider_id) }}</span>
                <span class="up-sep">·</span>
                <span class="up-model mono">{{ inp.upstream_name || '自动' }}</span>
              </button>
            </template>
            <button v-if="hiddenInputCount(m)" type="button" class="up-chip more" @click="toggleExpandModel(m.id)">+{{ hiddenInputCount(m) }}</button>
          </div>
          <div class="mr-status">
            <span v-if="!m.enabled" class="badge"><span class="dot" />停用</span>
            <span v-else-if="m.usable === false" class="badge danger"><span class="dot" />不可用</span>
            <span v-else class="badge ok"><span class="dot" />可用</span>
          </div>
          <div class="mr-actions">
            <button class="btn btn-sm btn-ghost" :disabled="testResults[m.name]?.state === 'running'" :title="testTip(m)" @click="testModel(m)">
              {{ testResults[m.name]?.state === 'running' ? '测…' : '测试' }}
            </button>
            <button class="btn btn-sm btn-ghost" @click="openEdit(m)">编辑</button>
            <button class="btn btn-sm btn-ghost danger" @click="remove(m)">删除</button>
          </div>
        </div>
      </div>
      <!-- 分页条：全选只作用于当前页，跨页操作先筛上游再翻页 -->
      <div v-if="pageCount > 1" class="model-pager">
        <span class="muted">
          共 {{ shownModels.length }} 个模型 · 第 {{ page }} / {{ pageCount }} 页 · 全选仅勾选当前页（{{ pagedModels.length }} 个）
        </span>
        <div class="row" style="gap: 6px">
          <button class="btn btn-sm btn-ghost" :disabled="page <= 1" @click="page--">上一页</button>
          <button class="btn btn-sm btn-ghost" :disabled="page >= pageCount" @click="page++">下一页</button>
        </div>
      </div>
    </div>

    <div v-else-if="models.length" class="card empty">
      <div class="empty-icon">◇</div>
      <div class="big">当前筛选下没有模型</div>
      <div v-if="usableFilter === 'usable'">
        所有模型都不可用：给绑定渠道配上密钥（或通过连通测试）后它们会自动恢复。
      </div>
      <div v-else>换一个筛选条件试试。</div>
      <div class="empty-cta">
        <button class="btn btn-sm" @click="usableFilter = 'all'; providerFilter = 0">查看全部</button>
        <RouterLink class="btn btn-sm btn-ghost" to="/providers">去渠道页配置密钥</RouterLink>
      </div>
    </div>

    <div v-else class="card empty">
      <div class="empty-icon">◇</div>
      <div class="big">还没有模型</div>
      <div>对外模型决定客户端能调用什么；上游模型名可以从「模型库」里挑。</div>
      <div class="empty-cta">
        <button class="btn btn-primary btn-sm" @click="openCreate">新建模型</button>
        <RouterLink class="btn btn-sm btn-ghost" to="/providers">先去添加渠道</RouterLink>
      </div>
    </div>

    <Modal
      v-if="editing"
      wide
      :title="form.id ? '编辑模型' : '新建模型'"
      subtitle="可以配置多个上游，按顺序尝试，失败自动切换。"
      @close="editing = false"
    >
      <div class="grid cols-2" style="gap: 0 18px">
        <div class="field">
          <label>对外模型名</label>
          <input v-model="form.name" class="input code" placeholder="gpt-4o-mini" />
        </div>
        <div class="field">
          <label>能力</label>
          <select v-model="form.capability" class="select">
            <option v-for="c in capabilities" :key="c.value" :value="c.value">{{ c.label }}</option>
          </select>
          <div class="hint">{{ capabilities.find((c) => c.value === form.capability)?.endpoint }}</div>
        </div>
      </div>

      <div class="field">
        <label>上游列表（按顺序尝试，失败自动切换）</label>
        <div
          v-for="(inp, i) in form.inputs"
          :key="i"
          class="upstream-row"
        >
          <div class="row" style="align-items: center; gap: 8px; flex-wrap: nowrap">
            <span class="badge brand">{{ i + 1 }}</span>
            <select
              v-model.number="inp.provider_id"
              class="select"
              style="flex: 1; min-width: 120px"
              @change="onProviderChange(inp)"
            >
              <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
            </select>
            <input
              v-model="inp.upstream_name"
              class="input code"
              style="flex: 1.4; min-width: 140px"
              :list="`cat-${i}`"
              placeholder="上游模型名（可从模型库选）"
            />
            <datalist :id="`cat-${i}`">
              <option v-for="c in catalogOf(inp.provider_id)" :key="c.id" :value="c.model_id" />
            </datalist>
            <button class="btn btn-sm btn-ghost" :disabled="i === 0" @click="moveInput(i, -1)">上移</button>
            <button
              class="btn btn-sm btn-ghost"
              :disabled="i === form.inputs.length - 1"
              @click="moveInput(i, 1)"
            >
              下移
            </button>
            <button class="btn btn-sm btn-ghost" style="color: var(--danger)" @click="form.inputs.splice(i, 1)">
              移除
            </button>
          </div>
          <div class="modality-row">
            <span class="hint" style="flex: none">输入模态：</span>
            <span
              v-for="mo in MODALITY_OPTIONS"
              :key="mo.value"
              class="modality-chip"
              :class="{ active: inp.input_modalities?.includes(mo.value) }"
              @click="toggleInputModality(inp, mo.value)"
            >{{ mo.label }}</span>
            <span class="hint">{{ modalityLabel(inp) }}</span>
          </div>
        </div>
        <div v-if="!form.inputs.length" class="hint">还没有上游，请点击下面的按钮添加。</div>
        <button class="btn btn-sm" @click="addInput">+ 添加上游</button>
        <div class="hint">
          下拉里带出的是模型库里该渠道探测到的模型；也可以直接手填。同一个模型在不同渠道上的上游名可以不同。
          为每个上游声明输入模态后，可把纯文本模型和多模态模型聚合成一个对外模型：纯文本请求路由到纯文本上游，带图/带音频请求自动路由到声明了对应模态的上游。
        </div>
      </div>

      <div class="grid" :class="form.capability === 'image' ? 'cols-3' : 'cols-2'" style="gap: 0 14px">
        <div class="field">
          <label>自动切换策略</label>
          <select v-model="form.route_strategy" class="select" :disabled="form.inputs.length < 2">
            <option value="failover">主备（按顺序，失败切换）</option>
            <option value="round_robin">轮询（依次轮流使用）</option>
            <option value="random">随机</option>
          </select>
        </div>
        <div class="field">
          <label>档位（供 auto 自动模型挑选）</label>
          <select v-model="form.tier" class="select">
            <option v-for="t in tierOptions" :key="t.value" :value="t.value">{{ t.label }}</option>
          </select>
        </div>
        <div v-if="form.capability === 'image'" class="field">
          <label>图片请求模式</label>
          <select v-model="form.image_mode" class="select">
            <option value="">标准（参数放顶层）</option>
            <option value="extra_body">extra_body（Agnes 等）</option>
          </select>
          <div class="hint">
            Agnes Image 2.1 Flash 要求 response_format 与参考图放在 extra_body 里，选这一项即可兼容。
          </div>
        </div>
      </div>

      <!-- 思考等级：默认自动识别，识别不准时才手动覆盖 -->
      <div class="field">
        <label>思考等级</label>
        <div class="rsn-row">
          <button
            v-for="mode in reasoningModes"
            :key="mode.value"
            type="button"
            class="rsn-mode"
            :class="{ active: form.reasoningMode === mode.value }"
            @click="form.reasoningMode = mode.value"
          >
            {{ mode.label }}
          </button>
        </div>
        <div class="hint">
          <template v-if="form.reasoningMode === 'auto'">
            按渠道类型与上游模型名自动识别。当前识别：
            <b>{{ reasoningSummary(editingSpec) || '不支持思考' }}</b>
            <template v-if="editingSpec?.source">（{{ editingSpec.source }}）</template>
          </template>
          <template v-else-if="form.reasoningMode === 'off'">
            显式声明该模型不支持思考：对外不返回 reasoning 字段，客户端会隐藏思考强度入口。
          </template>
          <template v-else>
            手动指定：对外只暴露下面勾选的档位，客户端传入其它档位会被收敛到最接近的一档。
          </template>
        </div>
      </div>
      <div v-if="form.reasoningMode !== 'off'" class="field">
        <label>{{ form.reasoningMode === 'manual' ? '支持的档位' : '默认档位' }}</label>
        <div v-if="form.reasoningMode === 'manual'" class="rsn-levels">
          <label
            v-for="lv in REASONING_LEVELS"
            :key="lv.id"
            class="rsn-chip"
            :class="{ on: form.reasoningLevels.includes(lv.id), off: form.reasoningAlwaysOn && lv.id === 'off' }"
          >
            <input
              v-model="form.reasoningLevels"
              type="checkbox"
              :value="lv.id"
              class="row-check"
              :disabled="form.reasoningAlwaysOn && lv.id === 'off'"
            />
            <span>{{ lv.label }}</span>
          </label>
        </div>
        <label v-if="form.reasoningMode === 'manual'" class="rsn-sub">默认档位</label>
        <select v-model="form.reasoningDefault" class="select">
          <option value="">不指定（用识别出的默认档）</option>
          <option v-for="lv in defaultLevelOptions" :key="lv.id" :value="lv.id">{{ lv.label }}</option>
        </select>
        <div class="hint">
          客户端在请求里传 <code>reasoning_effort</code> 时以客户端为准；没传时用这里的默认档。
          中转站会把它翻译成上游真正认识的参数（OpenAI 的 reasoning_effort、Claude 的 thinking
          预算、Gemini 的 thinkingBudget、GLM/混元的思考开关）。
        </div>
      </div>
      <div v-if="form.reasoningMode === 'manual'" class="field">
        <label>思考开关</label>
        <label class="rsn-chip" :class="{ on: form.reasoningAlwaysOn }" style="width: fit-content">
          <input v-model="form.reasoningAlwaysOn" type="checkbox" class="row-check" />
          <span>思考恒开（关不掉）</span>
        </label>
        <div class="hint">
          同一个上游模型挂在两个账号上时，可能一个能关、一个强制思考。勾上后对外不再提供
          <code>off</code>，也不会向上游注入任何思考参数。
        </div>
      </div>
      <div v-if="form.reasoningMode === 'manual'" class="field">
        <label>上游方言（一般不用改）</label>
        <select v-model="form.reasoningDialect" class="select">
          <option value="">按渠道类型自动决定</option>
          <option v-for="d in reasoningDialects" :key="d.value" :value="d.value">{{ d.label }}</option>
        </select>
        <div class="hint">只有自建上游的参数形状和公开模型不一致时才需要指定。</div>
      </div>

      <div class="field">
        <label>上下文窗口（token）</label>
        <input
          v-model="form.context_length"
          class="input"
          type="number"
          min="0"
          placeholder="留空自动推断"
        />
        <div class="hint">
          用于调用前的容量校验与 auto 路由。留空时依次回退到模型库探测值、按上游模型名推断。
          <template v-if="currentContext > 0">
            当前生效约 {{ currentContext.toLocaleString() }} tokens。
          </template>
          <template v-else>当前无法确定，将不做长度校验。</template>
        </div>
      </div>

      <div class="field">
        <label>系统提示（可选）</label>
        <textarea v-model="form.system_prompt" class="textarea" rows="2" placeholder="会自动加在对话最前面" />
      </div>

      <div class="field">
        <label>默认参数（JSON）</label>
        <textarea v-model="form.defaultsText" class="textarea code" rows="3" placeholder='{"temperature": 0.7}' />
      </div>

      <h4 style="margin: 18px 0 8px; font-size: 13px; opacity: 0.85">限速与计费（可选）</h4>
      <div class="grid cols-2" style="gap: 0 14px">
        <div class="field">
          <label>每分钟请求上限 RPM</label>
          <input v-model="form.rpm" class="input" type="number" min="0" placeholder="0 = 不限制" />
        </div>
        <div class="field">
          <label>每分钟 Token 上限 TPM</label>
          <input v-model="form.tpm" class="input" type="number" min="0" placeholder="0 = 不限制" />
        </div>
        <div class="field">
          <label>输入单价（每 1K token）</label>
          <input v-model="form.price_in" class="input" type="number" min="0" step="0.0001" placeholder="0 = 不计费" />
        </div>
        <div class="field">
          <label>输出单价（每 1K token）</label>
          <input v-model="form.price_out" class="input" type="number" min="0" step="0.0001" placeholder="0 = 不计费" />
        </div>
        <div class="field" style="margin-bottom: 0">
          <label>图片单价（每张）</label>
          <input v-model="form.price_image" class="input" type="number" min="0" step="0.0001" placeholder="0 = 不计费" />
        </div>
      </div>
      <div class="hint" style="margin-top: 6px">
        RPM / TPM 用于按对外模型维度限流（超出返回 429）；单价用于估算每次调用成本并记进调用日志。
      </div>

      <div v-if="presets.length && form.capability === 'video'" class="field">
        <label>视频模板预设</label>
        <div class="chips">
          <span v-for="p in presets" :key="p.name" class="chip" :title="p.description" @click="applyPreset(p)">
            {{ p.name }}
          </span>
        </div>
      </div>

      <template v-if="needChat">
        <TemplateEditor v-if="form.config.chat" :spec="form.config.chat" label="对话模板（自定义渠道）" />
      </template>
      <template v-if="needImage">
        <TemplateEditor v-if="form.config.image" :spec="form.config.image" label="图片模板（自定义渠道）" />
      </template>
      <template v-if="needVideo">
        <TemplateEditor v-if="form.config.video" :spec="form.config.video" label="视频提交模板" show-response />
        <TemplateEditor
          v-if="form.config.video_query"
          :spec="form.config.video_query"
          label="视频查询模板（异步任务需要）"
          show-response
        />
      </template>

      <div class="field">
        <label>备注</label>
        <input v-model="form.remark" class="input" placeholder="可选说明" />
      </div>

      <label class="switch">
        <input v-model="form.enabled" type="checkbox" />
        <span class="track" />
        <span>启用该模型</span>
      </label>

      <template #footer>
        <button class="btn" @click="editing = false">取消</button>
        <button class="btn btn-primary" :disabled="saving" @click="save">
          {{ saving ? '保存中…' : '保存' }}
        </button>
      </template>
    </Modal>

    <!-- 智力测评：主模型当考官，实测档位写回模型，auto 同档位优先选高分 -->
    <Modal
      v-if="benchOpen"
      title="模型智力测评"
      wide
      :subtitle="`考官：主模型「${systemModel}」。三道固定题（数学 / 逻辑 / 指令遵循）按表现打 0-100 分，档位随分数自动标记：≥75 强力、≥45 标准、其余轻量。`"
      @close="benchOpen = false"
    >
      <div class="row" style="margin-bottom: 12px">
        <button
          class="btn btn-primary btn-sm"
          :class="{ 'is-loading': benchBusy === '__all__' }"
          :disabled="!!benchBusy || !benchModels.length"
          @click="runBenchAll"
        >
          {{ benchBusy === '__all__' ? '测评中…' : `全部测评（${benchModels.length} 个）` }}
        </button>
        <span class="muted" style="font-size: 12.5px">逐个串行执行，耗时取决于各模型的响应速度</span>
      </div>
      <div
        v-for="m in benchModels"
        :key="m.id"
        class="row preset-row"
        style="align-items: center; gap: 10px"
      >
        <div style="flex: 1; min-width: 0">
          <div class="row" style="gap: 8px">
            <span class="mono" style="font-weight: 600">{{ m.name }}</span>
            <span class="badge">{{ tierLabel(m) }}</span>
            <span v-if="m.config?.intelligence" class="badge brand">{{ m.config.intelligence }} 分</span>
            <span v-else class="badge">未测评</span>
          </div>
          <div v-if="benchErr[m.name]" class="hint err" style="margin-top: 4px">{{ benchErr[m.name] }}</div>
        </div>
        <button
          class="btn btn-sm"
          :class="{ 'is-loading': benchBusy === m.name }"
          :disabled="!!benchBusy"
          @click="runBench(m.name)"
        >
          {{ benchBusy === m.name ? '测评中…' : '测评' }}
        </button>
      </div>
      <template #footer>
        <span class="muted" style="font-size: 12.5px">
          测评会真实调用：每个模型作答 3 次 + 主模型评分 3 次，注意免费额度消耗。
        </span>
        <button class="btn" @click="benchOpen = false">关闭</button>
      </template>
    </Modal>

    <Modal v-if="aggOpen" wide title="多模态自动聚合" subtitle="扫描模型库里的视觉上游，自动生成聚合配置计划。" @close="aggOpen = false">
      <div v-if="aggLoading" class="card empty">
        <div class="big">正在扫描模型库…</div>
      </div>
      <template v-else>
        <div v-if="!aggPlan?.declares.length && !aggPlan?.creates.length" class="card empty">
          <div class="big">没有可自动聚合的内容</div>
          <div>模型库里的视觉上游都已被引用，或还没有探测到带模态信息的视觉模型。先去「渠道」页探测、或到「模型库」确认模态标注。</div>
        </div>

        <template v-else>
          <div v-if="aggPlan?.declares.length" class="field">
            <div class="field-label">补声明模态（{{ aggPlan.declares.length }}）</div>
            <div class="hint" style="margin-bottom: 8px">这些模型的上游在模型库里标注了图片输入，但模型配置没声明、名字也推断不出来，补上后带图请求才能路由过去。</div>
            <div v-for="d in aggPlan.declares" :key="d.key" class="agg-item">
              <label class="row" style="gap: 8px; cursor: pointer">
                <input v-model="aggSelDeclares[d.key]" type="checkbox" />
                <span class="mono">{{ d.model_name }}</span>
                <span class="muted">上游</span>
                <span class="mono">{{ d.provider_name }} · {{ d.upstream_name }}</span>
                <span class="badge brand">声明 {{ modalityText(d.modalities) }}</span>
              </label>
            </div>
          </div>

          <div v-if="aggPlan?.creates.length" class="field">
            <div class="field-label">新建聚合模型（{{ aggPlan.creates.length }}）</div>
            <div class="hint" style="margin-bottom: 8px">视觉上游还没被任何模型使用。新建后：纯文本请求走同渠道纯文本上游（更省更快），带图请求自动路由到视觉主上游。</div>
            <div v-for="c in aggPlan.creates" :key="c.key" class="agg-item">
              <label class="row" style="gap: 8px; cursor: pointer; align-items: flex-start">
                <input v-model="aggSelCreates[c.key]" type="checkbox" style="margin-top: 3px" />
                <span>
                  <span class="mono" style="font-weight: 600">{{ c.name }}</span>
                  <span class="badge warn" style="margin-left: 6px">视觉主上游</span>
                  <div class="muted" style="font-size: 12px; margin-top: 2px">
                    {{ c.provider_name }} · <span class="mono">{{ c.upstream_name }}</span>（{{ modalityText(c.modalities) }}）
                  </div>
                  <div v-if="c.failovers.length" class="muted" style="font-size: 12px">
                    纯文本故障转移：<span class="mono">{{ c.failovers.join(', ') }}</span>
                  </div>
                </span>
              </label>
            </div>
          </div>
        </template>
      </template>
      <template #footer>
        <span class="muted" style="font-size: 12.5px">
          已选 {{ aggSelCount }} 项 · 只改这里列出的内容，不动其它配置
        </span>
        <button class="btn" @click="aggOpen = false">取消</button>
        <button
          class="btn btn-primary"
          :disabled="aggLoading || aggApplying || !aggSelCount"
          @click="applyAggregate"
        >
          {{ aggApplying ? '应用中…' : '应用勾选项' }}
        </button>
      </template>
    </Modal>

    <Modal
      v-if="profileOpen"
      wide
      title="上游画像"
      subtitle="每次真实调用的滚动累计。连续失败 ≥3 次的上游会被路由自动降权（排到尝试队列尾部），重启不丢。"
      @close="profileOpen = false"
    >
      <div v-if="profileLoading" class="card empty"><div class="big">加载中…</div></div>
      <div v-else-if="!profileList.length" class="card empty">
        <div class="big">还没有画像数据</div>
        <div>发起一次真实调用后这里会开始积累。跑得越久画像越准，路由越懂得避开常挂的上游。</div>
      </div>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>渠道 / 上游</th>
              <th>状态</th>
              <th class="num">成功 / 失败</th>
              <th class="num">成功率</th>
              <th class="num">平均延迟</th>
              <th>最近错误</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in profileList" :key="s.provider_id + '::' + s.upstream_name">
              <td>
                <div class="row" style="gap: 6px; align-items: center">
                  <span class="mono clamp-1">{{ s.upstream_name }}</span>
                  <span v-if="s.provider_kind === 'workbuddy'" class="badge brand" style="font-weight: 400">WorkBuddy</span>
                </div>
                <div class="muted" style="font-size: 11.5px">{{ s.provider_name || '渠道 #' + s.provider_id }}</div>
              </td>
              <td><span class="badge" :class="healthClass(s)"><span class="dot" />{{ healthLabel(s) }}</span></td>
              <td class="num nowrap">
                <span style="color: var(--ok)">{{ s.ok_count }}</span>
                <span class="muted"> / </span>
                <span :style="s.fail_count ? 'color: var(--danger)' : ''">{{ s.fail_count }}</span>
              </td>
              <td class="num nowrap">
                <span :class="rateClass(s)">{{ rateText(s) }}</span>
              </td>
              <td class="num muted nowrap">
                {{ s.avg_latency_ms ? Math.round(s.avg_latency_ms) + ' ms' : '—' }}
              </td>
              <td class="dim clamp-1" :title="s.last_error">{{ s.last_error || '—' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <template #footer>
        <span class="muted" style="font-size: 12.5px">共 {{ profileList.length }} 个上游 · 数据随调用实时累计</span>
        <button class="btn btn-sm" :disabled="profileLoading" @click="openProfile">刷新</button>
        <button class="btn" @click="profileOpen = false">关闭</button>
      </template>
    </Modal>

    <!-- 快速建模：识别模型名 → 匹配同族上游 → 一键生成，不消耗 token -->
    <Modal
      v-if="quickOpen"
      wide
      title="快速建模"
      subtitle="直接读模型库：同名模型自动归到一组，一组就是一个对外模型，组内每条记录是一条已匹配的上游。勾选后一键生成。"
      @close="quickOpen = false"
    >
      <div v-if="quickBuilding" class="card empty"><div class="big">正在识别模型库…</div></div>

      <template v-else-if="quickGroups.length">
        <!-- 厂商预设点：点一下只看这家 -->
        <div class="qm-presets">
          <button class="qm-preset" :class="{ active: !quickVendor }" @click="quickVendor = ''">
            <span class="qm-preset-all">全部</span>
            <span class="qm-preset-count">{{ quickGroups.length }}</span>
          </button>
          <button
            v-for="v in quickVendors"
            :key="v.key"
            class="qm-preset"
            :class="{ active: quickVendor === v.key }"
            @click="quickVendor = quickVendor === v.key ? '' : v.key"
          >
            <VendorLogo :vendor="v.key" size="xs" />
            <span>{{ v.label }}</span>
            <span class="qm-preset-count">{{ v.count }}</span>
          </button>
        </div>

        <div class="qm-bar">
          <div class="row" style="gap: 6px; flex-wrap: wrap">
            <button
              v-for="c in quickCapOptions"
              :key="c.value"
              class="btn btn-sm"
              :class="quickCap === c.value ? '' : 'btn-ghost'"
              @click="quickCap = c.value"
            >
              {{ c.label }}（{{ c.count }}）
            </button>
          </div>
          <label class="qm-toggle">
            <input v-model="quickOnlyMulti" type="checkbox" class="row-check" />
            <span>只看可聚合（≥2 上游）</span>
          </label>
        </div>

        <div class="row" style="justify-content: space-between; margin-bottom: 8px">
          <span class="muted" style="font-size: 12px">
            {{ quickShown.length }} 组建议 · 已选 {{ quickModel.total }}（新建 {{ quickModel.creates }} / 补齐 {{ quickModel.updates }}）
          </span>
          <div class="row" style="gap: 6px">
            <button class="btn btn-sm btn-ghost" @click="toggleQuickAll(true)">全选本页</button>
            <button class="btn btn-sm btn-ghost" @click="toggleQuickAll(false)">清空</button>
          </div>
        </div>

        <div class="qm-list">
          <label
            v-for="g in quickShown"
            :key="g.key"
            class="qm-item"
            :class="{ selected: g.selected }"
          >
            <input v-model="g.selected" type="checkbox" class="row-check" />
            <VendorLogo :name="g.name" :vendor="g.vendor" size="md" />
            <div class="qm-body">
              <div class="qm-head">
                <span class="mono qm-name">{{ g.name }}</span>
                <span class="badge" :class="capBadge(g.capability)">{{ capLabel(g.capability) }}</span>
                <span v-if="g.existing" class="badge ok">
                  <span class="dot" />已存在 · 补齐上游
                </span>
                <span class="badge">{{ g.upstreams.length }} 个上游</span>
              </div>
              <div class="qm-route">
                <span v-for="(u, k) in g.upstreams.slice(0, 4)" :key="k" class="qm-chip">
                  <span class="qm-chip-prov">{{ u.provider_name }}</span>
                  <span class="up-sep">·</span>
                  <span class="mono">{{ u.upstream_name }}</span>
                </span>
                <span v-if="g.upstreams.length > 4" class="qm-chip more">+{{ g.upstreams.length - 4 }}</span>
              </div>
            </div>
          </label>
        </div>
      </template>

      <div v-else class="card empty">
        <div class="big">模型库里还没有可用候选</div>
        <div>先在「渠道」页探测并导入模型，或给 WorkBuddy 渠道完成授权后点「拉取模型」。</div>
        <div class="empty-cta">
          <RouterLink class="btn btn-sm" to="/providers">去渠道页</RouterLink>
        </div>
      </div>

      <template #footer>
        <span class="muted" style="font-size: 12.5px">
          对外模型名取该组里最干净的写法，上游名一律保留原始 id（调用要原样传给上游）
        </span>
        <button class="btn" @click="quickOpen = false">关闭</button>
        <button class="btn btn-primary" :disabled="quickBuilding || !quickModel.total" @click="applyQuick">
          {{ quickBuilding ? '生成中…' : `一键生成（${quickModel.total}）` }}
        </button>
      </template>
    </Modal>

    <!-- WorkBuddy 渠道聚合建模：N 渠道 × M 上游模型 → 一个对外模型 -->
    <Modal
      v-if="wbAggOpen"
      wide
      title="WorkBuddy 聚合建模"
      subtitle="选若干 WorkBuddy 渠道 + 若干上游模型，笛卡尔积合成一个对外模型；调用这个模型名即可在所有渠道、所有上游之间故障转移。以后新渠道授权成功会自动接进来。"
      @close="wbAggOpen = false"
    >
      <div v-if="wbAggLoading" class="card empty"><div class="big">正在读取渠道与模型库…</div></div>

      <template v-else>
        <div class="card" style="padding: 12px; margin-bottom: 12px">
          <div class="field-label">对外模型名</div>
          <input v-model="wbAggName" class="input code" placeholder="例如 HY4" @change="previewWBAgg" />
          <div class="muted" style="font-size: 12px; margin-top: 6px">
            同名模型已存在时只追加缺失的上游，原有模型、渠道、配置全部保留。
          </div>
        </div>

        <div class="row" style="gap: 12px; align-items: flex-start; flex-wrap: wrap">
          <div class="card" style="flex: 1; min-width: 260px; padding: 12px">
            <div class="row" style="justify-content: space-between; margin-bottom: 8px">
              <strong>WorkBuddy 渠道（{{ wbAggProviders.length }} / {{ wbAggOptions.providers.length }}）</strong>
              <div class="row" style="gap: 6px">
                <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllProviders(true)">全选</button>
                <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllProviders(false)">清空</button>
              </div>
            </div>
            <div style="max-height: 280px; overflow: auto">
              <label
                v-for="p in wbAggOptions.providers"
                :key="p.id"
                class="row"
                :style="{
                  gap: '8px', padding: '8px 10px', marginBottom: '6px', cursor: 'pointer',
                  border: '1px solid ' + (wbAggProviders.includes(p.id) ? 'var(--accent)' : 'var(--border)'),
                  borderRadius: 'var(--r-sm)', background: 'var(--surface-2)'
                }"
              >
                <input v-model="wbAggProviders" type="checkbox" class="row-check" :value="p.id" @change="previewWBAgg" />
                <span class="mono" style="flex: 1">{{ p.name }}</span>
                <span class="badge" :class="p.authorized ? 'ok' : ''">{{ p.authorized ? '已授权' : '未授权' }}</span>
                <span v-if="!p.enabled" class="badge">停用</span>
              </label>
              <div v-if="!wbAggOptions.providers.length" class="muted" style="font-size: 12px">还没有 WorkBuddy 渠道</div>
            </div>
          </div>

          <div class="card" style="flex: 1; min-width: 260px; padding: 12px">
            <div class="row" style="justify-content: space-between; margin-bottom: 8px">
              <strong>上游模型（{{ wbAggModels.length }} / {{ wbAggOptions.models.length }}）</strong>
              <div class="row" style="gap: 6px">
                <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllModels(true)">全选</button>
                <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllModels(false)">清空</button>
              </div>
            </div>
            <div style="max-height: 280px; overflow: auto">
              <label
                v-for="mo in wbAggOptions.models"
                :key="mo.model_id"
                class="row"
                :style="{
                  gap: '8px', padding: '8px 10px', marginBottom: '6px', cursor: 'pointer',
                  border: '1px solid ' + (wbAggModels.includes(mo.model_id) ? 'var(--accent)' : 'var(--border)'),
                  borderRadius: 'var(--r-sm)', background: 'var(--surface-2)'
                }"
              >
                <input v-model="wbAggModels" type="checkbox" class="row-check" :value="mo.model_id" @change="previewWBAgg" />
                <span class="mono" style="flex: 1">{{ mo.model_id }}</span>
                <span class="badge">{{ mo.providers }} 渠道</span>
              </label>
              <div v-if="!wbAggOptions.models.length" class="muted" style="font-size: 12px">
                模型库为空：先给 WorkBuddy 渠道完成授权并拉取模型
              </div>
            </div>
          </div>
        </div>

        <div class="card" style="padding: 12px; margin-top: 12px">
          <div v-if="wbAggErr" class="badge danger">{{ wbAggErr }}</div>
          <div v-else-if="wbAggPlan">
            <strong class="mono">{{ wbAggPlan.name }}</strong>：
            {{ wbAggPlan.providers.length }} 个渠道 × {{ wbAggPlan.upstream_names.length }} 个上游模型
            → 新增 <strong>{{ wbAggPlan.inputs.length }}</strong> 条上游
            <span v-if="wbAggPlan.exists" class="muted">
              （原已有 {{ wbAggPlan.existing_count }} 条，合计 {{ wbAggPlan.total_count }} 条）
            </span>
            <span v-else class="muted">（新建模型，合计 {{ wbAggPlan.total_count }} 条）</span>
          </div>
          <div v-else class="muted">选好渠道和上游模型后即可应用</div>
        </div>
      </template>

      <template #footer>
        <span class="muted" style="font-size: 12.5px">组合上限 1000 条；上游模型名按原样传给上游</span>
        <button
          class="btn btn-sm"
          :disabled="wbCatalogRefreshing || wbAggLoading || wbAggApplying"
          @click="refreshWBCatalog"
        >
          {{ wbCatalogRefreshing ? '刷新中…' : '刷新模型库' }}
        </button>
        <button class="btn" @click="wbAggOpen = false">关闭</button>
        <button
          class="btn btn-primary"
          :disabled="wbAggLoading || wbAggApplying || !wbAggName.trim() || !wbAggProviders.length || !wbAggModels.length || !!wbAggErr"
          @click="applyWBAgg"
        >
          {{ wbAggApplying ? '应用中…' : '应用聚合建模' }}
        </button>
      </template>
    </Modal>
  </div>
</template>
