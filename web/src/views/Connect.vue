<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import NavIcon from '../components/NavIcon.vue'
import PresetWizard from '../components/PresetWizard.vue'
import PresetLogo from '../components/PresetLogo.vue'
import AddProvider from '../components/AddProvider.vue'
import AccountWizard from '../components/AccountWizard.vue'
import { logoForName } from '../logo'
import {
  api,
  type AutoClawState,
  type FreeImportReport,
  type FreeModelView,
  type ModelPreset,
  type Provider,
  type ProviderPreset,
  type AccountState,
} from '../api'
import { models, providers, state, toast } from '../store'
import { capLabel, kindLabel } from '../utils'
import { importModels, isAccountPreset, type ImportStat } from '../accountShared'

// 免费平台的名称（如「智谱 GLM」）→ 官方 logo 文件名。
function logoFile(name: string): string {
  return logoForName(name).src.replace('/logos/', '').replace(/\.svg$/, '')
}

// ============================================================================
// 接入上游（统一入口）
// 全站唯一的「接上游」流水线，按接入方式分四个标签：
//   · 账号授权 —— 短信 / 设备码 / 粘贴凭据（向导自动建渠道 → 授权 → 拉模型入库）
//   · API 密钥 —— 有 Key 直接填（自动建渠道 → 连通测试 → 拉模型入库）
//   · 免费内置 —— 永久免费平台目录（申请 Key 向导 + 一键添加模型）
//   · 自定义   —— 连接器生成器 / 高级手动表单入口
// 旧入口（账号渠道 / 内置模型）已重定向到这里，渠道页只负责运营管理。
// ============================================================================

const route = useRoute()
const router = useRouter()
const loading = ref(true)
const presets = computed<ProviderPreset[]>(() => state.meta?.provider_presets || [])

// Key 类平台的接入统一走「新增渠道」三选一向导（本页传 presetId 直达配置步）。
const addPreset = ref('')
const addCustom = ref(false)

async function onAddCreated(p: Provider) {
  await load()
  toast(`渠道「${p.name}」已创建，模型已入库`)
}

// AutoGLM / 账号类渠道的登录态（令牌只存服务端，这里只拿展示字段）。
const acStates = ref<Record<number, AutoClawState>>({})
const accountStates = ref<Record<number, AccountState>>({})
// 每个平台探测到的模型数，用来一眼看出「配好了没有」。
const modelCount = ref<Record<number, number>>({})

async function load() {
  loading.value = true
  try {
    const [list, ac, vg] = await Promise.all([
      api.listProviders(), api.autoclawAccounts(), api.accountAccounts(),
    ])
    providers.value = list
    const acMap: Record<number, AutoClawState> = {}
    for (const a of ac.accounts || []) acMap[a.provider_id] = a
    acStates.value = acMap
    const accountMap: Record<number, AccountState> = {}
    for (const a of vg.accounts || []) accountMap[a.provider_id] = a
    accountStates.value = accountMap
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

// ---------- 标签 ----------
type Tab = 'account' | 'key' | 'free' | 'more'
const tab = ref<Tab>(((route.query.tab as string) || 'account') as Tab)

// freeLoaded 必须声明在下方 immediate watch 之前：watch 带 immediate 会在
// setup 阶段同步触发 ensureFreeLoaded，若引用后置的 const 会撞上暂时性死区
// （"Cannot access 'freeLoaded' before initialization"），导致 ?tab=free
// 直开页面时模型标记永远不加载。
const freeLoaded = ref(false)

watch(tab, (t) => {
  if (route.query.tab !== t) router.replace({ query: { ...route.query, tab: t } })
  if (t === 'free') ensureFreeLoaded()
}, { immediate: true })

// ---------- 平台与渠道的匹配 ----------
function hostOf(u: string): string {
  try {
    return new URL(u).host
  } catch {
    return u
  }
}

// 一个平台下的全部渠道：类型相同且主机对得上（或渠道没填地址，用默认地址的）。
function channelsOf(p: ProviderPreset): Provider[] {
  const want = hostOf(p.base_url)
  return (providers.value || []).filter((x) => {
    if (x.kind !== p.kind) return false
    const urls = x.base_urls || []
    if (!urls.length) return x.kind === p.kind && p.kind === 'autoclaw'
    return urls.some((u) => hostOf(u) === want)
  })
}

function handledCount(p: ProviderPreset): number {
  return channelsOf(p).length
}

function kindText(kind: string): string {
  if (kind === 'anthropic') return 'Anthropic 协议'
  if (kind === 'autoclaw') return '账号登录'
  return 'OpenAI 兼容'
}

function loggedIn(x: Provider): boolean {
  if (x.kind === 'autoclaw') return !!acStates.value[x.id]?.logged_in
  return !!accountStates.value[x.id]?.logged_in
}

function statusOf(x: Provider): { label: string; cls: string } {
  if (x.kind === 'autoclaw') {
    const st = acStates.value[x.id]
    if (st?.logged_in) return { label: '已登录', cls: 'ok' }
    if (st?.need_relogin) return { label: '待登录', cls: 'warn' }
    return { label: '未登录', cls: 'warn' }
  }
  if (x.kind === 'account') {
    const st = accountStates.value[x.id]
    if (st?.logged_in) return { label: st.expiring_soon ? '待续期' : '已登录', cls: st.expiring_soon ? 'warn' : 'ok' }
    return { label: '待登录', cls: 'warn' }
  }
  if (!x.enabled) return { label: '已停用', cls: '' }
  return { label: '在池', cls: 'ok' }
}

// 平台下是否所有渠道都已登录（用于卡片顶部的状态徽章）。
function allLoggedIn(p: ProviderPreset): boolean {
  const chs = channelsOf(p)
  return !!chs.length && chs.every(loggedIn)
}

const sorted = computed(() =>
  [...presets.value].sort((a, b) => {
    const rank = (x: ProviderPreset) => (x.unsupported ? 2 : handledCount(x) > 0 ? 0 : 1)
    return rank(a) - rank(b)
  }),
)

const accountPresets = computed(() => sorted.value.filter((p) => isAccountPreset(p)))
const keyPresets = computed(() => sorted.value.filter((p) => !isAccountPreset(p)))

/* ---------- 检索 / 状态筛选 / 批量拉取：平台多了也能秒找 ---------- */
const accQuery = ref('')
const accFilter = ref<'all' | 'ready' | 'todo' | 'off'>('all')
function presetReady(p: ProviderPreset): boolean {
  if (p.unsupported) return false
  const chs = channelsOf(p)
  if (!chs.length) return false
  if (p.kind === 'autoclaw' || p.kind === 'account') return chs.every(loggedIn)
  return true
}
function filterPresets(list: ProviderPreset[]): ProviderPreset[] {
  const q = accQuery.value.trim().toLowerCase()
  return list.filter((p) => {
    if (accFilter.value === 'ready' && !presetReady(p)) return false
    if (accFilter.value === 'todo' && (p.unsupported || presetReady(p))) return false
    if (accFilter.value === 'off' && !p.unsupported) return false
    if (!q) return true
    return `${p.name} ${p.short || ''} ${p.credential || ''} ${kindText(p.kind)}`.toLowerCase().includes(q)
  })
}
const visibleAccountPresets = computed(() => filterPresets(accountPresets.value))
const visibleKeyPresets = computed(() => filterPresets(keyPresets.value))
const accStats = computed(() => {
  const all = [...accountPresets.value, ...keyPresets.value]
  return {
    all: all.length,
    ready: all.filter(presetReady).length,
    todo: all.filter((p) => !p.unsupported && !presetReady(p)).length,
    off: all.filter((p) => p.unsupported).length,
  }
})
const bulkPulling = ref(false)
async function bulkPull() {
  const targets = (providers.value || []).filter((x) => x.enabled)
  if (!targets.length) { toast('还没有已启用的渠道可拉取', 'info'); return }
  bulkPulling.value = true
  let created = 0
  let ok = 0
  for (const x of targets) {
    try {
      const s = await pullIntoModels(x)
      created += s.created
      ok++
    } catch { /* 单个渠道失败不阻断其余 */ }
  }
  bulkPulling.value = false
  await load()
  toast(`已拉取 ${ok}/${targets.length} 个渠道，新增 ${created} 个模型`)
}

// ---------- 拉取模型并入库 ----------
// 探测与入库逻辑在 accountShared.ts，与账号自动化页共用；这里只多记一份
// 「探测到几个模型」用于卡片展示。
async function pullIntoModels(x: Provider): Promise<ImportStat> {
  return importModels(x, (id, n) => { modelCount.value[id] = n })
}

const importing = ref(0)

async function pullModels(x: Provider) {
  importing.value = x.id
  try {
    const s = await pullIntoModels(x)
    if (!s.total) {
      toast('没探测到模型，请先确认凭据/登录', 'error')
      return
    }
    const bits = [`已入模型库 ${s.created} 个（更新 ${s.updated || 0} 个）`]
    if (s.skipped) bits.push(`跳过 ${s.skipped} 个已存在`)
    if (s.failed) bits.push(`失败 ${s.failed}`)
    toast(bits.join('，'))
    await load()
  } catch (e: any) {
    toast(e.message || '拉取失败', 'error')
  } finally {
    importing.value = 0
  }
}

async function toggle(x: Provider) {
  try {
    await api.saveProvider({ ...x, enabled: !x.enabled })
    await load()
    toast(x.enabled ? `已停用「${x.name}」` : `已启用「${x.name}」`)
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  }
}

// ---------- 统一接入向导（组件在 components/AccountWizard.vue） ----------
// 接入页与账号自动化页共用同一个向导组件：短信 / 设备码 / 网页内 / 粘贴凭据
// 四种模式的状态机都收在组件里，两边行为不会走偏。
interface WizardTarget { preset: ProviderPreset; provider: Provider | null }
const wizardTarget = ref<WizardTarget | null>(null)

function openWizard(p: ProviderPreset) {
  if (p.unsupported) {
    toast(`${p.name} 暂不支持：${p.unsupported_reason || '需要请求签名'}`, 'error')
    return
  }
  const existing = channelsOf(p)[0] || null
  wizardTarget.value = { preset: p, provider: existing }
}

function closeWizard() {
  wizardTarget.value = null
}

// ============================================================================
// 免费内置平台（原「内置模型」页并入）
// ============================================================================

const presetBusy = ref('')
const activeGroup = ref('')
const wizardGroup = ref<PresetGroup | null>(null)
const realnameFilter = ref<'all' | 'free' | 'realname'>('all')

const modelPresets = computed<ModelPreset[]>(() => state.meta?.model_presets || [])

const MODALITY_LABELS: Record<string, string> = {
  text: '文本',
  image: '图片',
  video: '视频',
  file: '文档',
  audio: '音频',
}

function modalityText(mods?: string[]): string {
  if (!mods?.length) return '—'
  return mods.map((m) => MODALITY_LABELS[m] || m).join(' + ')
}

interface PresetGroup {
  name: string
  kind: string
  baseURL: string
  signupURL: string
  note: string
  /** 开通该平台是否需要实名认证 */
  realname: boolean
  items: ModelPreset[]
}

const allGroups = computed<PresetGroup[]>(() => {
  const map = new Map<string, PresetGroup>()
  for (const p of modelPresets.value) {
    let g = map.get(p.provider_name)
    if (!g) {
      g = {
        name: p.provider_name,
        kind: p.provider_kind,
        baseURL: p.provider_base_url || '',
        signupURL: p.signup_url || '',
        note: p.provider_note || '',
        realname: !!p.realname_required,
        items: [],
      }
      map.set(p.provider_name, g)
    }
    g.items.push(p)
  }
  return [...map.values()]
})

const freeGroups = computed<PresetGroup[]>(() => {
  if (realnameFilter.value === 'free') return allGroups.value.filter((g) => !g.realname)
  if (realnameFilter.value === 'realname') return allGroups.value.filter((g) => g.realname)
  return allGroups.value
})

const freeCounts = computed(() => ({
  all: allGroups.value.length,
  free: allGroups.value.filter((g) => !g.realname).length,
  realname: allGroups.value.filter((g) => g.realname).length,
}))

// 全流程四选一：选完方式后，建渠道 / 测连通 / 导入模型全部自动完成。
const flowTabs = computed(() => [
  { id: 'account' as Tab, n: '01', label: '账号授权', desc: '短信 · 设备码 · 粘贴凭据', count: accountPresets.value.filter((p) => !p.unsupported).length },
  { id: 'key' as Tab, n: '02', label: 'API 密钥', desc: '有 Key 直接填', count: keyPresets.value.filter((p) => !p.unsupported).length },
  { id: 'free' as Tab, n: '03', label: '免费内置', desc: '永久免费平台目录', count: freeCounts.value.all },
  { id: 'more' as Tab, n: '04', label: '自定义', desc: '连接器 · 高级表单', count: 0 },
])

// 切换实名筛选后，当前选中的平台可能被过滤掉，回落到列表第一个。
watch(realnameFilter, () => {
  if (!freeGroups.value.some((g) => g.name === activeGroup.value)) {
    activeGroup.value = freeGroups.value[0]?.name || ''
  }
})

// 已建好的同名渠道，用于在分组里直接把预设挂上去。
function providerFor(g: PresetGroup): number {
  return providers.value.find((p) => p.name === g.name)?.id || 0
}

// probeOk 缓存本次会话里各渠道的连通测试结论：通过过的渠道不再重复探测。
const probeOk = ref<Record<number, boolean>>({})

// ensureTested 确保渠道配置完成且连通测试通过，否则返回 false 并给出原因。
async function ensureTested(pid: number): Promise<boolean> {
  if (probeOk.value[pid]) return true
  const prov = providers.value.find((p) => p.id === pid)
  if (!prov) return false
  if (!prov.api_keys?.length) {
    toast('该渠道还没配置密钥，请先走「一键接入」完成配置', 'error')
    return false
  }
  const r = await api.testProvider({ id: pid })
  const ok = !!r.results?.[0]?.ok
  probeOk.value[pid] = ok
  if (!ok) {
    toast('连通测试未通过：测试通过后才能把模型加入列表，可到「渠道」页排查', 'error')
  }
  return ok
}

// 该预设对应的对外模型是否已创建（按模型名比对）。
function added(p: ModelPreset): boolean {
  return models.value.some((m) => m.name === p.name)
}

async function usePreset(p: ModelPreset, g: PresetGroup) {
  const pid = providerFor(g)
  if (!pid) {
    toast('请先通过「一键接入」创建渠道', 'error')
    return
  }
  presetBusy.value = p.id
  try {
    if (!(await ensureTested(pid))) return
    const r = await api.createModelFromPreset({ preset_id: p.id, provider_id: pid, name: p.name })
    if ((r as any).existed) toast(`模型「${(r as any).name}」已存在`, 'info')
    else toast(`已创建模型「${(r as any).name}」`)
    await refreshFreeMarks()
  } catch (e: any) {
    toast(e.message || '创建失败', 'error')
  } finally {
    presetBusy.value = ''
  }
}

// 只刷新 models 标记，避免整页 loading 闪一下。
async function refreshFreeMarks() {
  try {
    models.value = await api.listModels({ all: true })
  } catch {
    /* 标记刷新失败不阻塞 */
  }
}

// 首次切到免费 tab 时拉取模型标记。
async function ensureFreeLoaded() {
  if (freeLoaded.value) return
  freeLoaded.value = true
  try {
    if (!state.meta) state.meta = await api.getMeta()
    const m = await api.listModels({ all: true })
    models.value = m
    if (!activeGroup.value || !freeGroups.value.some((g) => g.name === activeGroup.value)) {
      activeGroup.value = freeGroups.value[0]?.name || ''
    }
  } catch {
    freeLoaded.value = false
  }
}

// ---------- OpenRouter 免费模型实时识别 ----------
// 不走静态预设：实时探测上游 /v1/models，把当前全部免费模型（:free 后缀 /
// pricing=0）一键入库。上游上新后点一次即可同步，跳过已存在的。
const liveFreeBusy = ref(false)
const liveFreeReport = ref<FreeImportReport | null>(null)

async function importLiveFree() {
  if (liveFreeBusy.value) return
  liveFreeBusy.value = true
  try {
    const rep = await api.importFreeModels({})
    liveFreeReport.value = rep
    if (!rep.free_count) {
      toast('上游没扫到免费模型（可能渠道不可用或上游暂时无免费条目）', 'error')
    } else if (rep.created_count) {
      toast(`已导入 ${rep.created_count} 个最新免费模型${rep.existed_count ? `，${rep.existed_count} 个已存在` : ''}`)
    } else {
      toast(`没有新增：${rep.existed_count} 个免费模型都已在列表里`, 'info')
    }
    if (rep.failed.length) toast(`${rep.failed.length} 个入库失败：${rep.failed[0]}`, 'error')
    await refreshFreeMarks()
  } catch (e: any) {
    toast(e.message || '识别失败', 'error')
  } finally {
    liveFreeBusy.value = false
  }
}

// ---------- 平台面板内的实时识别 ----------
// 免费内置 tab 里，点开「支持实时探测」的平台（OpenRouter）时，
// 在预设列表上方就地展示上游当前的全部免费模型，可逐个添加或全部入库——
// 静态预设只覆盖内置目录，实时区保证上游上新即刻可选。
interface LiveFreeState {
  loading: boolean
  error: string
  models: FreeModelView[]
  providerId: number
}
const liveFreeByGroup = ref<Record<string, LiveFreeState>>({})
const liveFreeAdding = ref('')

// isLiveGroup 判断该平台是否有渠道且渠道指向上游开放模型列表（OpenRouter）。
// 判据：渠道名或入口地址含 openrouter——只有这类渠道的 /v1/models 才是
// 公开可探测且带 pricing 元信息的。
function isLiveGroup(g: PresetGroup): boolean {
  const p = providers.value.find((x) => x.name === g.name)
  if (!p) return false
  return /openrouter/i.test(p.name) || (p.base_urls || []).some((u) => /openrouter\.ai/i.test(u))
}

// knownUpstreams 全库已有的对外名/上游名，用于把实时模型标记成「已在列表」。
const knownUpstreams = computed(() => {
  const s = new Set<string>()
  for (const m of models.value) {
    s.add(m.name)
    s.add(m.upstream_name)
    for (const i of m.inputs || []) s.add(i.upstream_name)
  }
  return s
})

async function ensureLiveFree(g: PresetGroup) {
  const p = providers.value.find((x) => x.name === g.name)
  if (!p) return
  const st = liveFreeByGroup.value[g.name]
  if (st && (st.loading || st.models.length || st.error)) return
  liveFreeByGroup.value[g.name] = { loading: true, error: '', models: [], providerId: p.id }
  try {
    const rep = await api.fetchFreeModels({ provider_id: p.id })
    const own = rep.providers.find((x) => x.provider.id === p.id)
    liveFreeByGroup.value[g.name] = {
      loading: false,
      error: own?.ok ? '' : own?.error || '探测失败',
      models: rep.free_models.filter((m) => m.provider_id === p.id),
      providerId: p.id,
    }
  } catch (e: any) {
    liveFreeByGroup.value[g.name] = { loading: false, error: e.message || '探测失败', models: [], providerId: p.id }
  }
}

// 点开平台或实时报告更新后，按需探测该平台的实时免费列表。
watch(activeGroup, (name) => {
  const g = freeGroups.value.find((x) => x.name === name)
  if (g && isLiveGroup(g)) ensureLiveFree(g)
})

function reloadLiveFree(g: PresetGroup) {
  delete liveFreeByGroup.value[g.name]
  ensureLiveFree(g)
}

// addLiveModel 把单个实时识别到的免费模型入库（对外名 = 上游原始 ID）。
async function addLiveModel(g: PresetGroup, m: FreeModelView) {
  const p = providers.value.find((x) => x.name === g.name)
  if (!p || liveFreeAdding.value) return
  liveFreeAdding.value = m.model_id
  try {
    await api.saveModel({
      name: m.model_id,
      upstream_name: m.model_id,
      capability: m.capability || 'chat',
      inputs: [{ provider_id: p.id, upstream_name: m.model_id }],
      config: { context_length: m.context_length || 0 },
      enabled: true,
      remark: `免费模型（自动识别）：${m.free_reason}`,
    })
    toast(`已添加 ${m.model_id}`)
    await refreshFreeMarks()
  } catch (e: any) {
    toast(e.message || '添加失败', 'error')
  } finally {
    liveFreeAdding.value = ''
  }
}
</script>

<template>
  <div>
    <!-- 全流程接入 · 头部 -->
    <div class="flow-hero">
      <div class="fh-glow" />
      <div class="fh-head">
        <div>
          <div class="fh-eyebrow">SETUP · 全流程接入</div>
          <h2>接入上游，一步到位</h2>
          <p>选一种方式，建渠道、测连通、拉模型全部自动完成。</p>
        </div>
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
      </div>
      <div class="flow-tabs">
        <button
          v-for="f in flowTabs"
          :key="f.id"
          class="flow-tab"
          :class="{ on: tab === f.id }"
          @click="tab = f.id"
        >
          <span class="ft-n">{{ f.n }}</span>
          <span class="ft-body"><b>{{ f.label }}</b><small>{{ f.desc }}</small></span>
          <span v-if="f.count" class="ft-count">{{ f.count }}</span>
        </button>
      </div>
    </div>

    <div v-if="loading" class="card"><div class="skeleton" style="height: 200px" /></div>

    <!-- ================= 账号授权 ================= -->
    <template v-else-if="tab === 'account'">
      <div class="hint" style="margin-bottom: 12px">
        需要登录账号或粘贴令牌的平台（逆向客户端 / 订阅账号）。点「一键接入」在弹窗内完成授权、拉模型、入库。
      </div>
      <div class="acc-toolbar">
        <div class="acc-search">
          <NavIcon name="search" />
          <input v-model="accQuery" class="input" type="search" placeholder="搜索平台名称、协议或凭据…" />
        </div>
        <div class="seg">
          <button class="seg-item" :class="{ active: accFilter === 'all' }" @click="accFilter = 'all'">全部 {{ accStats.all }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'ready' }" @click="accFilter = 'ready'">已接入 {{ accStats.ready }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'todo' }" @click="accFilter = 'todo'">待授权 {{ accStats.todo }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'off' }" @click="accFilter = 'off'">不支持 {{ accStats.off }}</button>
        </div>
        <button class="btn btn-sm" :disabled="bulkPulling || !providers.length" @click="bulkPull">
          {{ bulkPulling ? '拉取中…' : '批量拉取模型' }}
        </button>
      </div>
      <div v-if="!visibleAccountPresets.length" class="card empty">
        <div class="big">没有匹配的平台</div>
        <div>换个关键词，或把筛选切回「全部」。</div>
      </div>
      <div class="acc-grid">
        <div v-for="p in visibleAccountPresets" :key="p.id" class="card acc-card" :class="{ off: p.unsupported }">
          <div class="acc-head">
            <div class="acc-title">
              <PresetLogo :id="p.id" :icon="p.icon" :size="22" />
              <span class="acc-name">{{ p.name }}</span>
              <span class="acc-kind">{{ kindText(p.kind) }}</span>
            </div>
            <span v-if="p.unsupported" class="acc-badge warn">暂不支持</span>
            <span v-else-if="allLoggedIn(p)" class="acc-badge ok">已接入</span>
            <span v-else-if="handledCount(p)" class="acc-badge warn">待授权</span>
          </div>

          <div class="acc-cred">{{ p.credential }}</div>

          <div v-if="p.unsupported" class="acc-unsupported">
            {{ p.unsupported_reason }}
          </div>

          <template v-else>
            <div v-if="channelsOf(p).length" class="acc-channels">
              <div v-for="x in channelsOf(p)" :key="x.id" class="acc-ch">
                <span class="acc-ch-name">{{ x.name }}</span>
                <span class="acc-badge" :class="statusOf(x).cls">{{ statusOf(x).label }}</span>
                <span class="acc-ch-meta">
                  {{ modelCount[x.id] ? `${modelCount[x.id]} 模型` : `已绑 ${x.model_count || 0} 模型` }}
                </span>
                <button
                  class="btn btn-xs btn-text"
                  :disabled="importing === x.id"
                  @click="pullModels(x)"
                >{{ importing === x.id ? '拉取中…' : '拉取' }}</button>
                <button class="btn btn-xs btn-text" @click="toggle(x)">
                  {{ x.enabled ? '停用' : '启用' }}
                </button>
              </div>
            </div>
            <div v-else class="acc-empty">还没接入，点下面按钮开始</div>

            <div class="acc-foot">
              <button class="btn btn-sm btn-primary" @click="openWizard(p)">
                {{ handledCount(p) ? '管理 / 重新授权' : '一键接入' }}
              </button>
              <a v-if="p.signup_url" class="acc-link" :href="p.signup_url" target="_blank" rel="noreferrer">
                获取凭据 ↗
              </a>
            </div>
          </template>
        </div>
      </div>
    </template>

    <!-- ================= API 密钥 ================= -->
    <template v-else-if="tab === 'key'">
      <div class="hint" style="margin-bottom: 12px">
        拿到 API Key 就能用的平台。点「填 Key 接入」，粘贴密钥后自动建渠道、连通测试、拉模型入库。
      </div>
      <div class="acc-toolbar">
        <div class="acc-search">
          <NavIcon name="search" />
          <input v-model="accQuery" class="input" type="search" placeholder="搜索平台名称、协议或凭据…" />
        </div>
        <div class="seg">
          <button class="seg-item" :class="{ active: accFilter === 'all' }" @click="accFilter = 'all'">全部 {{ accStats.all }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'ready' }" @click="accFilter = 'ready'">已接入 {{ accStats.ready }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'todo' }" @click="accFilter = 'todo'">待授权 {{ accStats.todo }}</button>
          <button class="seg-item" :class="{ active: accFilter === 'off' }" @click="accFilter = 'off'">不支持 {{ accStats.off }}</button>
        </div>
        <button class="btn btn-sm" :disabled="bulkPulling || !providers.length" @click="bulkPull">
          {{ bulkPulling ? '拉取中…' : '批量拉取模型' }}
        </button>
      </div>
      <div v-if="!visibleKeyPresets.length" class="card empty">
        <div class="big">没有匹配的平台</div>
        <div>换个关键词，或把筛选切回「全部」。</div>
      </div>
      <div class="acc-grid">
        <div v-for="p in visibleKeyPresets" :key="p.id" class="card acc-card" :class="{ off: p.unsupported }">
          <div class="acc-head">
            <div class="acc-title">
              <PresetLogo :id="p.id" :icon="p.icon" :size="22" />
              <span class="acc-name">{{ p.short || p.name }}</span>
              <span class="acc-kind">{{ kindText(p.kind) }}</span>
            </div>
            <span v-if="p.unsupported" class="acc-badge warn">暂不支持</span>
            <span v-else-if="channelsOf(p).length" class="acc-badge ok">已接入</span>
          </div>

          <div class="acc-cred">{{ p.credential }}</div>

          <div v-if="p.unsupported" class="acc-unsupported">
            {{ p.unsupported_reason }}
          </div>

          <template v-else>
            <div v-if="channelsOf(p).length" class="acc-channels">
              <div v-for="x in channelsOf(p)" :key="x.id" class="acc-ch">
                <span class="acc-ch-name">{{ x.name }}</span>
                <span class="acc-badge" :class="statusOf(x).cls">{{ statusOf(x).label }}</span>
                <span class="acc-ch-meta">
                  {{ modelCount[x.id] ? `${modelCount[x.id]} 模型` : `已绑 ${x.model_count || 0} 模型` }}
                </span>
                <button
                  class="btn btn-xs btn-ghost"
                  :disabled="importing === x.id"
                  @click="pullModels(x)"
                >{{ importing === x.id ? '拉取中…' : '拉取' }}</button>
              </div>
            </div>

            <div class="acc-foot">
              <button class="btn btn-sm btn-primary" @click="addPreset = p.id">
                {{ handledCount(p) ? '追加密钥 / 管理' : '填 Key 接入' }}
              </button>
              <a v-if="p.website" class="acc-link" :href="p.website" target="_blank" rel="noreferrer">官网 ↗</a>
              <a v-if="p.signup_url" class="acc-link" :href="p.signup_url" target="_blank" rel="noreferrer">申请 Key ↗</a>
            </div>
          </template>
        </div>
      </div>
    </template>

    <!-- ================= 免费内置 ================= -->
    <template v-else-if="tab === 'free'">
      <div class="hint" style="margin-bottom: 16px">
        全部为「永久免费、无需充值」的平台。点「一键接入」填密钥即可自动建渠道、测连通、导入模型。
      </div>
      <div class="row" style="gap: 6px; margin-bottom: 16px; flex-wrap: wrap">
        <span class="chip" :class="{ active: realnameFilter === 'all' }" @click="realnameFilter = 'all'">
          全部平台（{{ freeCounts.all }}）
        </span>
        <span class="chip" :class="{ active: realnameFilter === 'free' }" @click="realnameFilter = 'free'">
          无需实名（{{ freeCounts.free }}）
        </span>
        <span class="chip" :class="{ active: realnameFilter === 'realname' }" @click="realnameFilter = 'realname'">
          需实名认证（{{ freeCounts.realname }}）
        </span>
      </div>

      <!-- OpenRouter 免费模型实时识别（不走预设） -->
      <div class="card livefree-card" style="margin-bottom: 16px">
        <div class="row" style="align-items: center; gap: 12px">
          <span class="livefree-dot" :class="{ on: liveFreeBusy }" />
          <div style="flex: 1; min-width: 0">
            <b>最新免费模型 · 实时识别</b>
            <div class="muted" style="font-size: 13px; margin-top: 3px">
              实时探测 OpenRouter 上游模型列表，把当前全部免费模型一键入库——上游上新即时跟进，已存在的自动跳过。
            </div>
          </div>
          <button class="btn btn-sm btn-primary" :disabled="liveFreeBusy" @click="importLiveFree">
            {{ liveFreeBusy ? '识别中…' : '拉取最新免费模型' }}
          </button>
        </div>
        <div v-if="liveFreeReport && liveFreeReport.free_count" class="livefree-result">
          <span class="badge ok">+{{ liveFreeReport.created_count }} 新增</span>
          <span v-if="liveFreeReport.existed_count" class="badge">{{ liveFreeReport.existed_count }} 已存在</span>
          <span class="mono muted" style="font-size: 11px">
            {{ (liveFreeReport.created.length || liveFreeReport.existed).slice(0, 6).join(' · ') }}
            {{ (liveFreeReport.created.length || liveFreeReport.existed).length > 6 ? ' …' : '' }}
          </span>
        </div>
      </div>

      <div v-if="freeGroups.length" class="preset-groups">
        <aside class="preset-rail">
          <button
            v-for="g in freeGroups"
            :key="g.name"
            class="rail-item"
            :class="{ active: activeGroup === g.name }"
            @click="activeGroup = g.name"
          >
            <PresetLogo :id="g.name" :icon="logoFile(g.name)" :size="18" />
            <span class="rail-text">
              <span class="rail-label">{{ g.name }}</span>
              <span class="rail-desc">{{ g.items.length }} 个模型</span>
            </span>
            <span v-if="!providerFor(g)" class="rail-dot" title="尚未创建该渠道" />
          </button>
        </aside>

        <div class="preset-body">
          <template v-for="g in freeGroups" :key="g.name">
            <div v-show="activeGroup === g.name">
              <div class="preset-head">
                <div>
                  <div class="row" style="gap: 8px">
                    <PresetLogo :id="g.name" :icon="logoFile(g.name)" :size="24" />
                    <b>{{ g.name }}</b>
                    <span class="badge">{{ kindLabel(g.kind) }}</span>
                    <span class="badge" :class="g.realname ? 'warn' : 'ok'">
                      {{ g.realname ? '需实名认证' : '无需实名' }}
                    </span>
                    <span v-if="providerFor(g)" class="badge ok">渠道已就绪</span>
                    <span v-else class="badge warn">尚未创建渠道</span>
                  </div>
                  <div v-if="g.note" class="muted" style="font-size: 13px; margin-top: 6px">
                    {{ g.note }}
                  </div>
                  <div v-if="g.baseURL" class="mono muted" style="font-size: 11px; margin-top: 4px">
                    {{ g.baseURL }}
                  </div>
                </div>
                <div class="row" style="gap: 8px; flex: 0 0 auto">
                  <button class="btn btn-sm btn-primary" @click="wizardGroup = g">
                    {{ providerFor(g) ? '重新配置' : '一键接入' }}
                  </button>
                </div>
              </div>

              <!-- 实时免费模型区：上游当前的全部免费条目，不走预设 -->
              <div v-if="isLiveGroup(g)" class="livefree-panel">
                <div class="lf-panel-head">
                  <span class="livefree-dot" :class="{ on: liveFreeByGroup[g.name]?.loading }" />
                  <b style="font-size: 13px">实时免费模型</b>
                  <span v-if="liveFreeByGroup[g.name]?.models.length" class="badge ok">
                    {{ liveFreeByGroup[g.name].models.length }} 个
                  </span>
                  <span class="muted" style="font-size: 12px; flex: 1">
                    上游当前免费条目，随上游上新实时变化
                  </span>
                  <button class="btn btn-sm" @click="reloadLiveFree(g)">重新探测</button>
                  <button
                    class="btn btn-sm btn-primary"
                    :disabled="liveFreeBusy || !liveFreeByGroup[g.name]?.models.length"
                    @click="importLiveFree()"
                  >
                    {{ liveFreeBusy ? '导入中…' : '全部入库' }}
                  </button>
                </div>

                <div v-if="liveFreeByGroup[g.name]?.loading" class="lf-state">
                  正在探测上游模型列表…
                </div>
                <div v-else-if="liveFreeByGroup[g.name]?.error" class="lf-state err">
                  探测失败：{{ liveFreeByGroup[g.name].error }}
                </div>
                <div
                  v-else
                  v-for="fm in liveFreeByGroup[g.name]?.models"
                  :key="fm.model_id"
                  class="lf-row"
                >
                  <div style="flex: 1; min-width: 0">
                    <div class="mono lf-name">{{ fm.model_id }}</div>
                    <div class="muted" style="font-size: 11.5px; margin-top: 2px">
                      {{ capLabel(fm.capability || 'chat') }}
                      <template v-if="fm.context_length">· {{ (fm.context_length / 1000).toFixed(0) }}K 上下文</template>
                      <template v-if="fm.daily_limit">· 每日约 {{ fm.daily_limit }} 次</template>
                    </div>
                  </div>
                  <span v-if="knownUpstreams.has(fm.model_id)" class="badge ok">已在列表</span>
                  <button
                    v-else
                    class="btn btn-sm"
                    :disabled="liveFreeAdding === fm.model_id"
                    @click="addLiveModel(g, fm)"
                  >
                    {{ liveFreeAdding === fm.model_id ? '添加中…' : '添加' }}
                  </button>
                </div>
                <div v-if="liveFreeReport && isLiveGroup(g)" class="muted" style="font-size: 11.5px; margin-top: 6px">
                  上次批量入库：+{{ liveFreeReport.created_count }} 新增 · {{ liveFreeReport.existed_count }} 已存在
                </div>
              </div>

              <div
                v-for="p in g.items"
                :key="p.id"
                class="row preset-row"
                style="align-items: flex-start; gap: 12px"
              >
                <div style="flex: 1; min-width: 0">
                  <div class="row" style="gap: 8px">
                    <a
                      v-if="p.signup_url"
                      class="preset-name"
                      :href="p.signup_url"
                      target="_blank"
                      rel="noreferrer"
                      :title="'打开 ' + p.name + ' 的 API 配置页面（申请 / 配置密钥）'"
                    >{{ p.name }} ↗</a>
                    <b v-else>{{ p.name }}</b>
                    <span class="badge ok">免费</span>
                    <span class="badge">{{ capLabel(p.capability) }}</span>
                    <span v-if="added(p)" class="badge brand">已添加</span>
                  </div>
                  <div class="muted" style="font-size: 13px; margin-top: 4px">
                    {{ p.description }}
                  </div>
                  <div class="muted" style="font-size: 13px; margin-top: 4px">
                    {{ modalityText(p.input_modalities) }} → {{ modalityText(p.output_modalities) }}
                    <template v-if="p.context_length">
                      · 上下文 {{ Math.round(p.context_length / 1000) }}K
                    </template>
                  </div>
                  <div class="mono muted" style="font-size: 11px; margin-top: 3px">
                    {{ p.upstream_name }}
                  </div>
                </div>
                <button
                  class="btn btn-sm"
                  :disabled="!!presetBusy || !providerFor(g)"
                  @click="usePreset(p, g)"
                >
                  {{ presetBusy === p.id ? '创建中…' : added(p) ? '重新添加' : '添加' }}
                </button>
              </div>
            </div>
          </template>
        </div>
      </div>

      <div v-else class="card empty">
        <div class="big">没有符合筛选条件的平台</div>
        <div>换个筛选条件，或点右上角「刷新」重试。</div>
      </div>
    </template>

    <!-- ================= 自定义 ================= -->
    <template v-else>
      <div class="acc-grid">
        <div class="card acc-card">
          <div class="acc-head">
            <div class="acc-title">
              <span class="acc-name">连接器生成器</span>
              <span class="acc-kind">AI 生成</span>
            </div>
          </div>
          <div class="acc-cred">
            手里是不在模板里的奇怪接口？把接口描述（文档 / cURL / 抓包）交给 AI，自动生成渠道模板并试跑，通过后保存为对外模型。
          </div>
          <div class="acc-foot">
            <RouterLink class="btn btn-sm btn-primary" to="/connector">打开连接器生成器</RouterLink>
          </div>
        </div>

        <div class="card acc-card">
          <div class="acc-head">
            <div class="acc-title">
              <span class="acc-name">自己填 API</span>
              <span class="acc-kind">自定义</span>
            </div>
          </div>
          <div class="acc-cred">
            模板里没有的任意端点：填入口地址与密钥，支持 OpenAI 兼容与 Anthropic 协议，自动连通测试并拉取模型入库。多入口 × 多密钥等高级组合走渠道页高级表单。
          </div>
          <div class="acc-foot">
            <button class="btn btn-sm btn-primary" @click="addCustom = true">填 API 接入</button>
            <RouterLink class="btn btn-sm btn-ghost" to="/providers">高级表单</RouterLink>
          </div>
        </div>

        <div class="card acc-card">
          <div class="acc-head">
            <div class="acc-title">
              <span class="acc-name">模型库</span>
              <span class="acc-kind">候选池</span>
            </div>
          </div>
          <div class="acc-cred">
            渠道探测到的上游模型会汇总在模型库（仅候选，不对外）。需要对外时在「模型」页引用，或手动登记条目。
          </div>
          <div class="acc-foot">
            <RouterLink class="btn btn-sm" to="/catalog">打开模型库</RouterLink>
            <RouterLink class="btn btn-sm btn-ghost" to="/models">去模型页</RouterLink>
          </div>
        </div>
      </div>
    </template>

    <!-- ================= 统一接入向导（共用组件） ================= -->
    <AccountWizard
      v-if="wizardTarget"
      :preset="wizardTarget.preset"
      :provider="wizardTarget.provider"
      @close="closeWizard"
      @saved="load"
    />

    <!-- 免费平台配置向导 -->
    <PresetWizard
      v-if="wizardGroup"
      :group="wizardGroup"
      @close="wizardGroup = null"
      @saved="refreshFreeMarks()"
    />

    <!-- 新增渠道 · 三选一向导（Key 类平台 / 自定义 API 的统一入口） -->
    <AddProvider
      v-if="addPreset"
      :preset-id="addPreset"
      @close="addPreset = ''"
      @advanced="addPreset = ''; router.push('/providers')"
      @created="onAddCreated"
    />
    <AddProvider
      v-if="addCustom"
      start-mode="custom"
      @close="addCustom = false"
      @advanced="addCustom = false; router.push('/providers')"
      @created="onAddCreated"
    />
  </div>
</template>

<style scoped>
/* ---------- 免费模型实时识别 ---------- */
.livefree-card {
  padding: 14px 16px;
  border: 1px solid transparent;
  background:
    linear-gradient(var(--panel), var(--panel)) padding-box,
    linear-gradient(120deg, rgba(124, 108, 255, 0.45), rgba(168, 85, 247, 0.25), rgba(124, 108, 255, 0.45)) border-box;
  background-size: auto, 200% 100%;
  animation: livefree-sheen 6s linear infinite;
}
@keyframes livefree-sheen {
  to { background-position: 0 0, 200% 0; }
}
.livefree-dot {
  width: 9px; height: 9px; border-radius: 50%;
  background: var(--ok); flex: 0 0 auto;
  box-shadow: 0 0 0 3px rgba(52, 199, 123, 0.18);
}
.livefree-dot.on {
  background: var(--brand);
  box-shadow: 0 0 0 3px rgba(124, 108, 255, 0.22);
  animation: livefree-pulse 1.1s ease-in-out infinite;
}
@keyframes livefree-pulse {
  50% { opacity: 0.35; }
}
.livefree-result {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  margin-top: 10px; padding-top: 10px;
  border-top: 1px dashed var(--border);
  font-size: 13px;
}
/* 平台面板内的实时免费模型区 */
.livefree-panel {
  margin: 12px 0 14px;
  padding: 12px 14px;
  border: 1px solid var(--accent-dim);
  border-radius: var(--r-lg, 12px);
  background: var(--surface-2);
}
.lf-panel-head {
  display: flex; align-items: center; gap: 8px;
  margin-bottom: 8px; flex-wrap: wrap;
}
.lf-state {
  padding: 10px 0; font-size: 13px; color: var(--text-mute);
}
.lf-state.err { color: var(--danger, #f87171); }
.lf-row {
  display: flex; align-items: center; gap: 10px;
  padding: 7px 4px;
  border-top: 1px solid var(--hairline);
}
.lf-row:first-of-type { border-top: none; }
.lf-name { font-size: 13px; }

/* ---------- 全流程接入头部 ---------- */
.flow-hero {
  position: relative; overflow: hidden;
  padding: 24px 26px 0;
  border: 1px solid var(--border);
  border-radius: var(--r-xl);
  background: linear-gradient(115deg, var(--bg-elev), #16122a 62%, var(--bg-elev));
  box-shadow: var(--shadow);
  margin-bottom: 18px;
}
.fh-glow {
  position: absolute; top: -180px; right: -60px; width: 400px; height: 400px;
  background: radial-gradient(circle, rgba(124,108,255,.22), transparent 65%);
  pointer-events: none;
}
:root[data-theme=light] .flow-hero {
  background: linear-gradient(115deg, #fff, #efedff 62%, #fff);
}
:root[data-theme=light] .fh-glow {
  background: radial-gradient(circle, rgba(109,92,231,.14), transparent 65%);
}
.fh-head { position: relative; display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; }
.fh-eyebrow {
  font-size: 11px; font-weight: 700; letter-spacing: .13em; color: var(--accent-text);
  margin-bottom: 7px;
}
.fh-head h2 { margin: 0; font-size: 28px; font-weight: 700; letter-spacing: -.02em; }
.fh-head p { margin: 5px 0 0; font-size: 13px; color: var(--text-dim); }
.flow-tabs {
  position: relative; display: grid; grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 8px; margin-top: 20px;
}
.flow-tab {
  display: flex; align-items: center; gap: 10px; min-width: 0;
  padding: 12px 13px; border: 1px solid transparent;
  border-bottom: 2px solid transparent;
  border-radius: var(--r) var(--r) 0 0;
  background: var(--surface-2); color: var(--text-mute);
  text-align: left; cursor: pointer; font-family: inherit;
  transition: color var(--dur-slow), background var(--dur-slow), border-color var(--dur-slow), transform var(--dur-slow) var(--ease-out);
}
.flow-tab:hover { color: var(--text); background: var(--surface-3); }
.flow-tab.on {
  color: var(--text); background: var(--bg-elev-2);
  border-color: var(--border); border-bottom-color: var(--accent);
}
.ft-n { font-size: 11px; font-weight: 700; letter-spacing: .06em; color: var(--accent-text); opacity: .7; }
.flow-tab.on .ft-n { opacity: 1; }
.ft-body { display: grid; gap: 2px; min-width: 0; }
.ft-body b { font-size: 13px; font-weight: 600; white-space: nowrap; }
.ft-body small { font-size: 11px; color: var(--text-mute); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ft-count {
  margin-left: auto; flex: 0 0 auto; font-size: 11px; font-variant-numeric: tabular-nums;
  padding: 2px 7px; border-radius: 20px; background: var(--surface-3);
}
@media (max-width: 900px) {
  .flow-hero { padding: 20px 18px 0; }
  .flow-tabs { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 560px) {
  .flow-tabs { grid-template-columns: 1fr; }
  .flow-tab { border-radius: var(--r); }
}

/* ---------- 标签栏 ---------- */
.xr-tabs {
  display: flex;
  gap: 4px;
  border-bottom: 1px solid var(--hairline);
  margin-bottom: 16px;
}
.xr-tab {
  appearance: none;
  background: transparent;
  border: none;
  border-bottom: 2px solid transparent;
  margin-bottom: -1px;
  padding: 9px 14px;
  font-family: inherit;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-mute);
  cursor: pointer;
  transition: color .12s, border-color .12s;
}
.xr-tab span { font-size: 11px; color: var(--text-mute); margin-left: 4px; }
.xr-tab:hover { color: var(--text); }
.xr-tab.on { color: var(--accent-text); border-bottom-color: var(--accent); }
.xr-tab.on span { color: var(--accent-text); }

/* ---------- 平台卡片网格 ---------- */
.acc-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(330px, 1fr));
  gap: 12px;
}
.acc-card {
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.acc-card.off {
  opacity: 0.72;
}
.acc-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.acc-title {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}
.acc-name {
  font-size: 15px;
  font-weight: 600;
}
.acc-kind {
  font-size: 11px;
  color: var(--text-mute);
  padding: 1px 6px;
  border: 1px solid var(--border);
  border-radius: 5px;
  white-space: nowrap;
}
.acc-badge {
  font-size: 11px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border);
  color: var(--text-mute);
  white-space: nowrap;
}
.acc-badge.ok {
  color: var(--ok);
  border-color: color-mix(in srgb, var(--ok) 45%, transparent);
  background: color-mix(in srgb, var(--ok) 12%, transparent);
}
.acc-badge.warn {
  color: var(--warn);
  border-color: color-mix(in srgb, var(--warn) 45%, transparent);
  background: color-mix(in srgb, var(--warn) 12%, transparent);
}
.acc-cred {
  font-size: 13px;
  color: var(--text-dim);
  line-height: 1.6;
}
.acc-unsupported {
  font-size: 13px;
  line-height: 1.65;
  color: var(--warn);
  background: color-mix(in srgb, var(--warn) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--warn) 26%, transparent);
  border-radius: 8px;
  padding: 8px 10px;
}
.acc-channels {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.acc-ch {
  border: 1px solid var(--hairline);
  border-radius: 8px;
  padding: 9px 11px;
  background: var(--surface-2);
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
}
.acc-ch-name {
  font-weight: 600;
  font-size: 13px;
}
.acc-ch-meta {
  font-size: 11px;
  color: var(--text-mute);
  margin-left: auto;
}
.btn-xs {
  padding: 3px 9px;
  font-size: 13px;
  border-radius: 6px;
}
.acc-empty {
  font-size: 13px;
  color: var(--text-mute);
  padding: 10px 2px;
}
.acc-foot {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: auto;
  padding-top: 4px;
}
.acc-link {
  font-size: 13px;
  color: var(--accent-text);
}
.ac-note {
  padding: 9px 11px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-text) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent-text) 24%, transparent);
  margin-bottom: 12px;
}
.login-code-row {
  display: flex;
  gap: 8px;
}
.login-code-row .input {
  flex: 1;
}
.danger {
  color: var(--danger);
}
.input-secret {
  font-family: var(--mono, monospace);
  letter-spacing: 0.3px;
}

/* ---- 向导 ---- */
.wz-steps {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 16px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--surface-2);
}
.wz-step {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-mute);
  white-space: nowrap;
}
.wz-step i {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  font-style: normal;
  font-size: 11px;
  border: 1px solid var(--border);
}
.wz-step.on {
  color: var(--accent-text);
  font-weight: 600;
}
.wz-step.on i {
  border-color: var(--accent-text);
  background: color-mix(in srgb, var(--accent-text) 14%, transparent);
}
.wz-step-line {
  flex: 1;
  height: 1px;
  background: var(--hairline);
}
.wz-err {
  font-size: 13px;
  line-height: 1.5;
  color: var(--danger);
  background: color-mix(in srgb, var(--danger) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--danger) 30%, transparent);
  border-radius: 8px;
  padding: 8px 10px;
  margin-bottom: 12px;
}
.wz-mode-badge {
  font-size: 13px;
  color: var(--text-dim);
  padding: 8px 11px;
  border: 1px dashed var(--border);
  border-radius: 8px;
  text-align: center;
}
.wz-iframe {
  width: 100%;
  height: 430px;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--surface-2);
}
.wz-iframe-tip {
  margin-top: 8px;
}
.wz-done {
  text-align: center;
  padding: 18px 12px 8px;
}
.wz-done-icon {
  width: 46px;
  height: 46px;
  margin: 0 auto 12px;
  border-radius: 50%;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 28px;
  color: var(--ok);
  background: color-mix(in srgb, var(--ok) 14%, transparent);
  border: 1px solid color-mix(in srgb, var(--ok) 40%, transparent);
}
.wz-done-title {
  font-size: 15px;
  font-weight: 600;
  margin-bottom: 6px;
}
.wz-done-stat {
  font-size: 13px;
  color: var(--text-dim);
  margin-bottom: 8px;
}
.wz-done-tip {
  font-size: 13px;
  color: var(--text-mute);
}

/* device 轮询状态 */
.account-user-code {
  font-size: 15px;
  padding: 12px 14px;
  margin-bottom: 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-text) 10%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent-text) 26%, transparent);
}
.account-user-code strong {
  font-family: var(--mono, monospace);
  font-size: 20px;
  letter-spacing: 2px;
}
.account-auth-hint {
  margin-bottom: 10px;
}
.account-poll-status {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 14px;
  font-size: 13px;
  color: var(--text-dim);
}
.account-spinner {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  border: 2px solid var(--border);
  border-top-color: var(--accent-text);
}
.account-spinner.active {
  animation: account-spin 0.8s linear infinite;
}
@keyframes account-spin {
  to { transform: rotate(360deg); }
}

@media (max-width: 640px) {
  .acc-grid { grid-template-columns: 1fr; }
}
</style>
