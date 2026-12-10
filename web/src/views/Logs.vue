<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import Modal from '../components/Modal.vue'
import NavIcon from '../components/NavIcon.vue'
import Select from '../components/Select.vue'
import VendorLogo from '../components/VendorLogo.vue'
import { api, type UsageLog } from '../api'
import { confirmDialog, state, toast } from '../store'
import {
  capLabel,
  fmtTime,
  fmtDate,
  fmtClock,
  fmtNumber,
  fmtTokens,
  prettyJSON,
  relative,
  renderMarkdown,
} from '../utils'

const list = ref<UsageLog[]>([])
const loading = ref(true)
const loadingMore = ref(false)
const capFilter = ref('')
const keyword = ref('')
const detail = ref<UsageLog | null>(null)
// 是否还有更早的日志：最近一次查询返回满页就假定还有，返回空页则到底。
const PAGE = 200
const hasMore = ref(false)
// 自动刷新：开启后每 10 秒拉一次第一页（会重置分页位置）。
const autoRefresh = ref(false)
let autoTimer: number | null = null

// 详情弹窗里的输入/输出切换：默认先看输入，没有请求体时直接看输出。
const detailTab = ref<'req' | 'res'>('req')
watch(detail, (v) => {
  if (v) detailTab.value = v.request_body ? 'req' : 'res'
})

// 保存策略从 meta 的 runtime 快照里读，页面上不提供修改入口（去设置页改）。
const runtime = computed(() => state.meta?.runtime?.values)
const retentionLabel = computed(() => {
  const r = runtime.value
  if (!r) return ''
  return r.log_retention_days > 0 ? `${r.log_retention_days} 天` : '不限时'
})

async function copyBody() {
  const text = detailTab.value === 'req' ? detail.value?.request_body : detail.value?.response_preview
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    toast('已复制到剪贴板')
  } catch {
    toast('复制失败：浏览器未授权剪贴板', 'error')
  }
}

const capOptions = computed(
  () =>
    state.meta?.capabilities || [
      { value: 'chat', label: '文本对话' },
      { value: 'image', label: '图片生成' },
      { value: 'video', label: '视频生成' },
      { value: 'embedding', label: '文本向量' },
    ],
)

// ---- 密钥 / 模型筛选与屏蔽 ----
const keyFilter = ref('')
const modelFilter = ref('')
const keyOptions = ref<string[]>([])
const modelOptions = ref<string[]>([])
// 屏蔽名单：本机视图偏好，存 localStorage；被屏蔽密钥的记录在服务端就排除——
// 前端过滤会把「每页条数」抽稀，游标分页的是否还有更多就判断不准了。
const blockedKeys = ref<string[]>([])
const BLOCK_STORAGE = 'relay-logs-blocked-keys'

function loadBlocked() {
  try {
    const raw = JSON.parse(localStorage.getItem(BLOCK_STORAGE) || '[]')
    blockedKeys.value = Array.isArray(raw) ? raw.filter((k) => typeof k === 'string') : []
  } catch {
    blockedKeys.value = []
  }
}

function saveBlocked() {
  localStorage.setItem(BLOCK_STORAGE, JSON.stringify(blockedKeys.value))
}

function blockKey(name: string) {
  if (!name || blockedKeys.value.includes(name)) return
  blockedKeys.value.push(name)
  saveBlocked()
  toast(`已屏蔽「${name}」的调用记录；点击筛选区的标签可解除`)
  load()
}

function unblockKey(name: string) {
  blockedKeys.value = blockedKeys.value.filter((k) => k !== name)
  saveBlocked()
  load()
}

async function loadFilterOptions() {
  try {
    const [keys, models] = await Promise.all([api.listKeys(), api.listModels({ all: true })])
    keyOptions.value = keys.map((k) => k.name).filter(Boolean).sort()
    modelOptions.value = models.map((m) => m.name).filter(Boolean).sort()
  } catch {
    /* 选项拉不到不影响主列表 */
  }
}

// ---- WB 官方倍率 ----
// 官方没有按次的积分明细接口（积分按任务在服务端内部结算），
// 模型库 remark 里的「倍率 xN」是官方下发的扣费系数，是日志侧能拿到的
// 最真实的消耗信号；精确积分以官方「用量管理」页为准。
const wbRates = ref<Map<string, number>>(new Map())

function parseWbRate(remark: string): number | null {
  const m = /倍率\s*x?\s*([\d.]+)/i.exec(remark || '')
  if (!m) return null
  const v = parseFloat(m[1])
  return Number.isFinite(v) ? v : null
}

async function loadWbRates() {
  try {
    const cat = await api.listCatalog()
    // 归属不明（同名上游既有 WB 又有非 WB 条目）的不显示，避免把别家模型标上 WB 倍率。
    const kinds = new Map<string, Set<string>>()
    const rates = new Map<string, number>()
    for (const c of cat) {
      if (!c.model_id) continue
      const set = kinds.get(c.model_id) || new Set<string>()
      set.add(c.provider_kind || '')
      kinds.set(c.model_id, set)
      if (c.provider_kind === 'WorkBuddy') {
        const r = parseWbRate(c.remark)
        if (r !== null) rates.set(c.model_id, r)
      }
    }
    for (const [id, set] of kinds) {
      if (set.size > 1 || !set.has('WorkBuddy')) rates.delete(id)
    }
    wbRates.value = rates
  } catch {
    /* 倍率是锦上添花，拉不到不影响日志 */
  }
}

async function load() {
  loading.value = true
  try {
    if (!state.meta) state.meta = await api.getMeta()
    const rows = await api.listLogs({
      limit: PAGE,
      capability: capFilter.value,
      q: keyword.value.trim(),
      key: keyFilter.value,
      model: modelFilter.value,
      exclude_keys: blockedKeys.value,
    })
    list.value = rows
    hasMore.value = rows.length >= PAGE
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}

// loadMore 游标分页：以已加载最后一条的 id 为游标继续往更早翻。
async function loadMore() {
  if (loadingMore.value || !list.value.length) return
  loadingMore.value = true
  try {
    const before = list.value[list.value.length - 1].id
    const rows = await api.listLogs({
      limit: PAGE,
      before,
      capability: capFilter.value,
      q: keyword.value.trim(),
      key: keyFilter.value,
      model: modelFilter.value,
      exclude_keys: blockedKeys.value,
    })
    list.value.push(...rows)
    hasMore.value = rows.length >= PAGE
    if (!rows.length) toast('没有更早的日志了')
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loadingMore.value = false
  }
}

function setAutoRefresh(on: boolean) {
  autoRefresh.value = on
  if (autoTimer !== null) {
    clearInterval(autoTimer)
    autoTimer = null
  }
  if (on) autoTimer = window.setInterval(load, 10_000)
}

onUnmounted(() => {
  setAutoRefresh(false)
  if (mq && mqHandler) mq.removeEventListener('change', mqHandler)
})

// 导出当前已加载的日志为 CSV（带 BOM，Excel 打开不乱码）。正文太长不入表，只导结构化字段。
function exportCSV() {
  if (!list.value.length) return
  const esc = (v: unknown) => {
    const s = String(v ?? '')
    return /[",\n]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s
  }
  const head = ['时间', '能力', '模型', '渠道', '上游模型', '状态码', '状态', '流式', '耗时ms', '输入Token', '输出Token', '花费', '错误']
  const lines = [head.map(esc).join(',')]
  for (const l of list.value) {
    lines.push(
      [
        new Date(l.created_at).toLocaleString('zh-CN', { hour12: false }),
        capLabel(l.capability),
        l.model,
        l.provider_name || '',
        l.upstream_name || '',
        l.status,
        ok(l) ? '成功' : '失败',
        l.stream ? '是' : '否',
        l.latency_ms,
        l.prompt_tokens,
        l.completion_tokens,
        l.cost ?? '',
        l.error || '',
      ]
        .map(esc)
        .join(','),
    )
  }
  const blob = new Blob(['\uFEFF' + lines.join('\r\n')], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `relay-logs-${new Date().toISOString().slice(0, 10)}.csv`
  a.click()
  URL.revokeObjectURL(url)
  toast(`已导出 ${list.value.length} 条日志`)
}

onMounted(() => {
  loadBlocked()
  loadFilterOptions()
  loadWbRates()
  load()
  initNarrow()
})

async function clearAll() {
  const ok = await confirmDialog({
    title: '清空调用日志',
    message: '确定清空所有调用日志？该操作不可恢复。',
    confirmText: '清空',
  })
  if (!ok) return
  try {
    await api.clearLogs()
    toast('日志已清空')
    await load()
  } catch (e: any) {
    toast(e.message || '清空失败', 'error')
  }
}

function ok(l: UsageLog) {
  return l.status < 400 && !l.error
}

// ---------- 视图状态（纯前端，不参与请求） ----------

// 窄屏（≤720px）改用卡片列表：表格在手机上无论怎么压列都读不出「一条调用」的整体感。
const NARROW_QUERY = '(max-width: 720px)'
const isNarrow = ref(false)
let mq: MediaQueryList | null = null
let mqHandler: ((e: MediaQueryListEvent) => void) | null = null

function initNarrow() {
  if (typeof window === 'undefined' || !window.matchMedia) return
  mq = window.matchMedia(NARROW_QUERY)
  isNarrow.value = mq.matches
  mqHandler = (e) => (isNarrow.value = e.matches)
  mq.addEventListener('change', mqHandler)
}

// 慢调用阈值：超过它给黄色提示。这是纯展示标记，不影响任何请求或统计口径。
const SLOW_MS = 8000

// 状态快筛：只作用于「已加载的这一页数据」，不发新请求（后端没有对应参数，
// 前端过滤若冒充分页条件会让「是否还有更早」判断失真，所以计数一律如实展示）。
type Quick = 'all' | 'ok' | 'fail' | 'slow'
const quick = ref<Quick>('all')
const quickOptions: { v: Quick; t: string }[] = [
  { v: 'all', t: '全部状态' },
  { v: 'ok', t: '仅成功' },
  { v: 'fail', t: '仅失败' },
  { v: 'slow', t: '慢调用' },
]
function pickQuick(v: string) {
  quick.value = v as Quick
}
// 更多筛选项折叠态：低频条件收起来，一级只留三个最常用的下拉 + 搜索。
// 注意：它和页头「更多▾」下拉是两个独立状态。早先共用一个开关时，
// 页头那个的「点外部关闭」监听会把筛选面板刚点开就关掉。
const filterOpen = ref(false)
// 敏感遮罩：分享屏幕 / 截图时把密钥名与上游模型打码。
const masked = ref(false)

function mask(s: string | undefined | null) {
  if (!s) return '—'
  if (!masked.value) return s
  return s.length <= 4 ? '••••' : s.slice(0, 2) + '••••'
}

const shown = computed(() => {
  const rows = list.value
  if (quick.value === 'all') return rows
  if (quick.value === 'ok') return rows.filter((l) => ok(l))
  if (quick.value === 'fail') return rows.filter((l) => !ok(l))
  return rows.filter((l) => (l.latency_ms || 0) >= SLOW_MS)
})

/* ---------------- 列表虚拟化 ----------------
 * 日志一次加载 200 条、可继续累积到上千条，全量 DOM 会让滚动和筛选明显变卡。
 * 这里不引入第三方库：table 布局必须保留（列宽要按内容对齐），所以用
 * 「占位 tr 撑高 + 只渲染可视窗口内的 tr」的经典做法。
 * 行高不写死：先渲染几条再实测首行高度，内容松紧变化时自动跟上。
 */
const VIRTUAL_MIN = 60 // 少于这个条数全量渲染，避免小列表也做窗口计算
const OVERSCAN = 8
const scrollEl = ref<HTMLElement | null>(null)
const scrollTop = ref(0)
const viewH = ref(0)
const rowH = ref(61)

const virtualOn = computed(() => shown.value.length > VIRTUAL_MIN)
const vStart = computed(() =>
  virtualOn.value ? Math.max(0, Math.floor(scrollTop.value / rowH.value) - OVERSCAN) : 0,
)
const vEnd = computed(() =>
  virtualOn.value
    ? Math.min(shown.value.length, Math.ceil((scrollTop.value + viewH.value) / rowH.value) + OVERSCAN)
    : shown.value.length,
)
const vRows = computed(() => shown.value.slice(vStart.value, vEnd.value))
const padTop = computed(() => vStart.value * rowH.value)
const padBottom = computed(() => Math.max(0, (shown.value.length - vEnd.value) * rowH.value))

function onScroll(e: Event) {
  scrollTop.value = (e.target as HTMLElement).scrollTop
}

function measureRow() {
  const el = scrollEl.value
  if (!el) return
  viewH.value = el.clientHeight
  const tr = el.querySelector<HTMLElement>('tbody tr:not(.v-pad)')
  const h = tr ? Math.round(tr.getBoundingClientRect().height) : 0
  if (h > 0 && Math.abs(h - rowH.value) > 1) rowH.value = h
}

let ro: ResizeObserver | null = null
onMounted(() => {
  nextTick(() => {
    measureRow()
    if (scrollEl.value && typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(() => (viewH.value = scrollEl.value?.clientHeight || 0))
      ro.observe(scrollEl.value)
    }
  })
})
onUnmounted(() => ro?.disconnect())

// 数据变了（筛选 / 加载更早）后行高可能变，同时把窗口拉回顶部避免空白。
// loading 结束时滚动容器才真正挂载，所以要一并监听。
watch([shown, isNarrow, loading], () => {
  scrollTop.value = 0
  if (scrollEl.value) scrollEl.value.scrollTop = 0
  nextTick(measureRow)
})

// 派生统计：全部来自已加载列表，页面上明确写「已加载 N 条」，
// 不假装是全量口径（全量口径在概览页，那走的是 usage_logs ∪ usage_daily 归档）。
const stats = computed(() => {
  const rows = list.value
  let okN = 0
  let failN = 0
  let slowN = 0
  let streamN = 0
  let latSum = 0
  let pin = 0
  let pout = 0
  let cost = 0
  for (const l of rows) {
    if (ok(l)) okN++
    else failN++
    if ((l.latency_ms || 0) >= SLOW_MS) slowN++
    if (l.stream) streamN++
    latSum += l.latency_ms || 0
    pin += l.prompt_tokens || 0
    pout += l.completion_tokens || 0
    if (typeof l.cost === 'number') cost += l.cost
  }
  const total = rows.length
  return {
    total,
    okN,
    failN,
    slowN,
    streamN,
    rate: total ? (okN / total) * 100 : 0,
    avgLat: total ? Math.round(latSum / total) : 0,
    pin,
    pout,
    cost,
  }
})

const activeFilterCount = computed(() => {
  let n = 0
  if (capFilter.value) n++
  if (keyFilter.value) n++
  if (modelFilter.value) n++
  if (keyword.value.trim()) n++
  if (quick.value !== 'all') n++
  return n
})

function resetFilters() {
  capFilter.value = ''
  keyFilter.value = ''
  modelFilter.value = ''
  keyword.value = ''
  quick.value = 'all'
  load()
}

// 耗时带的颜色分段：与 New API 的 TimingMetricsCell 同构（先看快慢，再看是否超时）。
function latTone(l: UsageLog) {
  const ms = l.latency_ms || 0
  if (!ok(l)) return 'is-bad'
  if (ms >= SLOW_MS) return 'is-warn'
  if (ms >= 3000) return 'is-mid'
  return 'is-good'
}

// 流式吞吐：输出 token ÷ 耗时，只对纯文本类有意义的场景展示。
function tps(l: UsageLog) {
  if (!l.stream || !l.latency_ms || !l.completion_tokens) return 0
  const v = (l.completion_tokens / l.latency_ms) * 1000
  return v >= 1 ? Math.round(v) : 0
}

function costText(l: UsageLog) {
  if (typeof l.cost !== 'number') return '—'
  if (l.cost === 0) return '¥0'
  // 日志里单次调用常见 1e-5 量级，科学计数法（¥4.3e-5）在表格里既难读又破坏对齐；
  // 小于一厘时统一收敛成「<¥0.0001」，让它跟其它花费一样是定宽短串。
  if (l.cost < 0.0001) return '<¥0.0001'
  return '¥' + l.cost.toFixed(4)
}

// 更多▾：低频动作收进来，一级操作区只保留刷新/导出这类高频项。
const moreRef = ref<HTMLElement | null>(null)
// 与上面 filterOpen 严格分开：这是页头下拉，filterOpen 是筛选区折叠。
const moreOpen = ref(false)
function onDocClick(e: MouseEvent) {
  if (!moreOpen.value) return
  if (moreRef.value && !moreRef.value.contains(e.target as Node)) moreOpen.value = false
}
onMounted(() => document.addEventListener('click', onDocClick))
onUnmounted(() => document.removeEventListener('click', onDocClick))

// ---------- AI 诊断（主模型撰写，按日志 id 服务端缓存） ----------
const diagText = ref('')
const diagBusy = ref(false)
const diagCached = ref(false)

async function diagnose(refresh = false) {
  if (!detail.value || diagBusy.value) return
  diagBusy.value = true
  try {
    const r = await api.diagnoseLog(detail.value.id, refresh)
    diagText.value = r.diagnosis
    diagCached.value = r.cached
  } catch (e: any) {
    toast(e.message || '诊断失败', 'error')
  } finally {
    diagBusy.value = false
  }
}
// 打开新日志详情时重置诊断区；失败调用自动触发诊断。
watch(detail, (d) => {
  diagText.value = ''
  diagCached.value = false
  if (d && !ok(d)) diagnose()
})

// openDetail 列表数据只带 600 字符正文预览（列表性能优化），
// 打开详情时按 id 取一次全量替换；失败保持列表版本，不打断查看。
const LIST_PREVIEW_LEN = 600
async function openDetail(l: UsageLog) {
  detail.value = l
  const truncated =
    (l.request_body && l.request_body.length >= LIST_PREVIEW_LEN) ||
    (l.response_preview && l.response_preview.length >= LIST_PREVIEW_LEN)
  if (!truncated) return
  try {
    const full = await api.getLog(l.id)
    if (detail.value?.id === l.id) detail.value = full
  } catch {
    /* 静默：预览够看 */
  }
}
</script>

<template>
  <div class="logs-page">
    <div class="page-head">
      <div>
        <h2>调用日志</h2>
        <p>记录每次调用的完整输入输出、模型、渠道、耗时与 token 用量。</p>
      </div>
      <div class="row" style="gap: 6px; flex-wrap: wrap; justify-content: flex-end">
        <div class="seg" role="group" aria-label="自动刷新">
          <button class="seg-item" :class="autoRefresh ? 'active' : ''" @click="setAutoRefresh(true)">
            <span v-if="autoRefresh" class="live-dot" />
            实时
          </button>
          <button class="seg-item" :class="autoRefresh ? '' : 'active'" @click="setAutoRefresh(false)">暂停</button>
        </div>
        <button class="btn btn-sm" :disabled="!list.length" @click="exportCSV">导出</button>
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <div ref="moreRef" class="more-wrap">
          <button class="btn btn-sm btn-ghost" :class="moreOpen ? 'is-on' : ''" @click.stop="moreOpen = !moreOpen">
            <NavIcon name="more" /> 更多
          </button>
          <div v-if="moreOpen" class="more-pop">
            <button class="more-item" @click="masked = !masked; moreOpen = false">
              {{ masked ? '关闭敏感遮罩' : '开启敏感遮罩' }}
            </button>
            <RouterLink class="more-item" to="/settings" @click="moreOpen = false">日志保存策略</RouterLink>
            <button class="more-item danger" @click="moreOpen = false; clearAll()">清空全部日志</button>
          </div>
        </div>
      </div>
    </div>

    <div class="logs-body">
    <!-- 左侧筛选栏：筛选项常驻可见，不再藏在「更多筛选」里 -->
    <aside class="logs-side" :class="{ 'side-open': filterOpen }">
      <div class="side-head" @click="filterOpen = !filterOpen">
        <span class="side-head-title"><NavIcon name="sliders" /> 筛选条件</span>
        <span class="side-head-right">
          <span v-if="activeFilterCount" class="count">{{ activeFilterCount }}</span>
          <span class="side-caret" :class="{ open: filterOpen }">›</span>
        </span>
      </div>

      <div class="side-fields">
        <label class="side-field">
          <span class="side-label">能力</span>
          <Select v-model="capFilter" aria-label="按能力筛选" @change="load">
            <option value="">全部能力</option>
            <option v-for="c in capOptions" :key="c.value" :value="c.value">{{ c.label }}</option>
          </Select>
        </label>

        <label class="side-field">
          <span class="side-label">模型</span>
          <Select v-model="modelFilter" aria-label="按模型筛选" @change="load">
            <option value="">全部模型</option>
            <option v-for="m in modelOptions" :key="m" :value="m">{{ m }}</option>
          </Select>
        </label>

        <label class="side-field">
          <span class="side-label">密钥</span>
          <Select v-model="keyFilter" aria-label="按密钥筛选" @change="load">
            <option value="">全部密钥</option>
            <option v-for="k in keyOptions" :key="k" :value="k">{{ k }}</option>
          </Select>
        </label>

        <div class="side-field">
          <span class="side-label">状态 <em>仅已加载</em></span>
          <div class="side-chips">
            <button
              v-for="q in quickOptions"
              :key="q.v"
              class="chip"
              :class="quick === q.v ? 'active' : ''"
              @click="pickQuick(q.v)"
            >
              {{ q.t }}
            </button>
          </div>
        </div>

        <div class="side-field">
          <span class="side-label">关键词</span>
          <div class="search-box">
            <NavIcon name="search" />
            <input
              v-model="keyword"
              class="search-input"
              placeholder="模型 / 渠道 / 错误片段"
              @keydown.enter="load"
            />
          </div>
        </div>

        <div class="side-actions">
          <button class="btn" @click="load">查询</button>
          <button class="btn btn-ghost" :disabled="!activeFilterCount" @click="resetFilters">重置</button>
        </div>

        <div v-if="blockedKeys.length" class="side-blocked">
          <span class="side-label">已屏蔽密钥</span>
          <button
            v-for="k in blockedKeys"
            :key="k"
            class="chip"
            :title="`解除屏蔽「${k}」`"
            @click="unblockKey(k)"
          >
            {{ k }} <span class="chip-x">×</span>
          </button>
        </div>
      </div>

      <div v-if="runtime" class="side-policy">
        <span class="side-label">保存策略</span>
        <span class="badge" :class="runtime.log_body ? 'ok' : 'warn'">
          <span class="dot" />{{ runtime.log_body ? '记录完整正文' : '隐私模式' }}
        </span>
        <span class="badge mute">保留 {{ retentionLabel }}</span>
        <span class="badge mute">上限 {{ fmtNumber(runtime.max_log_rows) }}</span>
        <RouterLink class="policy-link" to="/settings">调整策略</RouterLink>
      </div>
    </aside>

    <section class="logs-main">
    <!-- 指标带：全部由已加载列表派生，不做第二次请求；明确标注口径，避免被当成全量统计 -->
    <div class="log-stats">
      <span class="log-stat" title="当前已加载到浏览器的条数（游标分页，可继续往下翻）">
        <span class="bar bar-accent" />
        <span class="k">已加载</span>
        <span class="v mono">{{ fmtNumber(stats.total) }}</span>
        <span v-if="hasMore" class="foot">+</span>
      </span>
      <span class="log-stat" :title="`成功 ${stats.okN} 条 / 失败 ${stats.failN} 条`">
        <span class="bar" :class="stats.failN ? 'bar-warn' : 'bar-ok'" />
        <span class="k">成功率</span>
        <span class="v mono" :class="stats.failN ? 'tone-warn' : 'tone-ok'">{{ stats.rate.toFixed(1) }}%</span>
        <span v-if="stats.failN" class="foot">{{ stats.failN }} 失败</span>
      </span>
      <span class="log-stat" :title="`平均耗时；≥${SLOW_MS}ms 视为慢调用，共 ${stats.slowN} 条`">
        <span class="bar bar-cool" />
        <span class="k">均耗时</span>
        <span class="v mono">{{ fmtNumber(stats.avgLat) }}<small>ms</small></span>
        <span v-if="stats.slowN" class="foot">慢 {{ stats.slowN }}</span>
      </span>
      <span class="log-stat" title="已加载日志的输入 / 输出 token 合计">
        <span class="bar bar-cool" />
        <span class="k">Token</span>
        <span class="v mono">{{ fmtTokens(stats.pin) }}<small> / </small>{{ fmtTokens(stats.pout) }}</span>
      </span>
      <span class="log-stat" title="已加载日志的估算花费合计（按模型库定价）">
        <span class="bar bar-accent" />
        <span class="k">花费</span>
        <span class="v mono">{{ stats.cost ? '¥' + stats.cost.toFixed(4) : '—' }}</span>
      </span>
      <span v-if="stats.streamN" class="log-stat">
        <span class="bar bar-cool" />
        <span class="k">流式</span>
        <span class="v mono">{{ stats.streamN }}</span>
      </span>
    </div>

    <!-- 骨架 -->
    <div v-if="loading" class="table-wrap">
      <table class="table">
        <tbody>
          <tr v-for="i in 8" :key="i">
            <td v-for="j in 9" :key="j"><div class="skeleton" /></td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- 空态 -->
    <div v-else-if="!list.length" class="card empty">
      <div class="empty-icon">≡</div>
      <div class="big">{{ activeFilterCount ? '没有匹配的日志' : '暂无日志' }}</div>
      <div v-if="activeFilterCount">换个关键词或清空筛选条件再试。</div>
      <div v-else>发起一次调用后这里会记录明细。</div>
      <div class="empty-cta">
        <button v-if="activeFilterCount" class="btn btn-sm" @click="resetFilters">清空筛选条件</button>
        <RouterLink v-else class="btn btn-sm" to="/playground">去调试台跑一次</RouterLink>
      </div>
    </div>

    <!-- 表格（宽屏） -->
    <div v-else-if="!isNarrow" class="log-list">
      <div
        ref="scrollEl"
        class="table-wrap v-scroll"
        @scroll.passive="onScroll"
      >
        <table class="table log-table">
        <thead>
          <tr>
            <th style="width: 112px">时间</th>
            <th class="hide-sm" style="width: 80px">能力</th>
            <th>模型</th>
            <th class="hide-sm">渠道 / 上游</th>
            <th class="hide-sm hide-md">调用方</th>
            <th style="width: 90px">状态</th>
            <th class="num" style="width: 108px">耗时</th>
            <th class="num hide-sm" style="width: 112px">Token 入 / 出</th>
            <th class="num hide-sm" style="width: 92px">花费</th>
            <th style="width: 64px"></th>
          </tr>
        </thead>
        <tbody>
          <!-- 上占位：把未渲染的行高撑出来，保证滚动条长度与行位置正确 -->
          <tr v-if="padTop" class="v-pad" aria-hidden="true">
            <td :colspan="10" :style="{ height: padTop + 'px', padding: 0, border: 0 }" />
          </tr>
          <tr
            v-for="l in vRows"
            :key="l.id"
            :class="[!ok(l) ? 'row-fail' : '', ok(l) && (l.latency_ms || 0) >= SLOW_MS ? 'row-slow' : '']"
            @click="openDetail(l)"
          >
            <td class="time-cell">
              <div class="mono">{{ fmtClock(l.created_at) }}</div>
              <div class="sub">{{ relative(l.created_at) }}</div>
            </td>
            <td class="hide-sm">
              <span class="cap-tag">{{ capLabel(l.capability) }}</span>
            </td>
            <td>
              <div class="model-cell">
                <VendorLogo :name="l.model" :provider="l.provider_name" size="xs" />
                <span class="mono clamp-1">{{ l.model }}</span>
              </div>
            </td>
            <td class="hide-sm">
              <div class="prov-cell">
                <div class="clamp-1">{{ mask(l.provider_name) || '—' }}</div>
                <div v-if="l.upstream_name" class="sub mono clamp-1" :title="l.upstream_name">
                  {{ mask(l.upstream_name) }}
                </div>
              </div>
            </td>
            <td class="hide-sm hide-md">
              <div class="key-cell">
                <span class="clamp-1" :title="masked ? '' : l.api_key_name">{{ mask(l.api_key_name) }}</span>
                <button
                  v-if="l.api_key_name && !masked"
                  class="icon-btn"
                  :title="`屏蔽「${l.api_key_name}」的调用记录`"
                  @click.stop="blockKey(l.api_key_name)"
                >
                  ⊘
                </button>
              </div>
            </td>
            <td>
              <div class="status-cell">
                <span class="badge" :class="ok(l) ? 'ok' : 'danger'">
                  <span class="dot" />{{ ok(l) ? '成功' : '失败' }}
                </span>
                <span class="code mono" :class="ok(l) ? '' : 'tone-bad'">{{ l.status }}</span>
              </div>
              <span v-if="l.stream" class="stream-flag">流式</span>
            </td>
            <td class="num">
              <div class="lat-cell">
                <span class="lat-bar" :class="latTone(l)" />
                <div class="lat-body">
                  <span class="mono">{{ fmtNumber(l.latency_ms) }}<small>&thinsp;ms</small></span>
                  <span v-if="tps(l)" class="sub">{{ tps(l) }} t/s</span>
                </div>
              </div>
            </td>
            <td class="num nowrap hide-sm">
              <span class="mono">{{ fmtTokens(l.prompt_tokens) }}</span>
              <span class="muted"> / </span>
              <span class="mono">{{ fmtTokens(l.completion_tokens) }}</span>
            </td>
            <td class="num nowrap hide-sm">
              <span class="mono" :class="l.cost ? '' : 'muted'">{{ costText(l) }}</span>
              <div
                v-if="l.upstream_name && wbRates.has(l.upstream_name)"
                class="sub"
                title="WorkBuddy 官方积分倍率（扣费系数）。实际积分按任务级结算，以官方「用量管理」页为准"
              >
                WB ×{{ wbRates.get(l.upstream_name) }}
              </div>
            </td>
            <td>
              <button class="btn btn-sm btn-ghost" @click.stop="openDetail(l)">详情</button>
            </td>
          </tr>
          <!-- 下占位 -->
          <tr v-if="padBottom" class="v-pad" aria-hidden="true">
            <td :colspan="10" :style="{ height: padBottom + 'px', padding: 0, border: 0 }" />
          </tr>
        </tbody>
      </table>
      </div>

      <div class="log-foot">
        <span class="muted">
          已显示 {{ fmtNumber(shown.length) }} 条
          <template v-if="shown.length !== stats.total">（已加载 {{ fmtNumber(stats.total) }} 条）</template>
        </span>
        <button v-if="hasMore || list.length >= PAGE" class="btn btn-sm" :disabled="loadingMore" @click="loadMore">
          {{ loadingMore ? '加载中…' : '加载更早日志' }}
        </button>
      </div>
    </div>

    <!-- 卡片（窄屏） -->
    <div v-else class="log-cards">
      <button
        v-for="l in shown"
        :key="l.id"
        class="log-card"
        :class="[!ok(l) ? 'is-fail' : '', ok(l) && (l.latency_ms || 0) >= SLOW_MS ? 'is-slow' : '']"
        @click="openDetail(l)"
      >
        <div class="lc-top">
          <span class="lc-model mono clamp-1">{{ l.model }}</span>
          <span class="badge" :class="ok(l) ? 'ok' : 'danger'"><span class="dot" />{{ l.status }}</span>
        </div>
        <div class="lc-meta">
          <span class="cap-tag">{{ capLabel(l.capability) }}</span>
          <span class="clamp-1">{{ mask(l.provider_name) || '—' }}</span>
          <span v-if="l.stream" class="stream-flag">流式</span>
        </div>
        <div class="lc-bottom">
          <span class="lc-metric">
            <span class="lc-k">耗时</span>
            <span class="mono">{{ fmtNumber(l.latency_ms) }}ms</span>
          </span>
          <span class="lc-metric">
            <span class="lc-k">Token</span>
            <span class="mono">{{ fmtTokens(l.prompt_tokens) }}/{{ fmtTokens(l.completion_tokens) }}</span>
          </span>
          <span class="lc-metric">
            <span class="lc-k">花费</span>
            <span class="mono">{{ costText(l) }}</span>
          </span>
          <span class="lc-time">{{ relative(l.created_at) }}</span>
        </div>
      </button>
      <button v-if="hasMore || list.length >= PAGE" class="btn btn-sm" :disabled="loadingMore" @click="loadMore">
        {{ loadingMore ? '加载中…' : '加载更早日志' }}
      </button>
    </div>
    </section>
    </div>

    <Modal v-if="detail" wide title="调用详情" :subtitle="relative(detail.created_at)" @close="detail = null">
      <!-- 头部：状态即视觉主语，一眼判断这条调用成功还是失败 -->
      <div class="dt-head" :class="ok(detail) ? 'is-ok' : 'is-fail'">
        <div class="dt-head-main">
          <VendorLogo :name="detail.model" :provider="detail.provider_name" size="sm" />
          <div style="min-width: 0">
            <div class="dt-model mono clamp-1">{{ detail.model }}</div>
            <div class="sub">{{ capLabel(detail.capability) }} · {{ fmtTime(detail.created_at) }}</div>
          </div>
        </div>
        <span class="badge" :class="ok(detail) ? 'ok' : 'danger'">
          <span class="dot" />{{ ok(detail) ? '成功' : '失败' }} {{ detail.status }}
        </span>
      </div>

      <div class="dt-grid">
        <div class="dt-kpi">
          <span class="k">耗时</span>
          <span class="v mono">{{ fmtNumber(detail.latency_ms) }}<small>ms</small></span>
        </div>
        <div class="dt-kpi">
          <span class="k">输入 Token</span>
          <span class="v mono">{{ fmtNumber(detail.prompt_tokens) }}</span>
        </div>
        <div class="dt-kpi">
          <span class="k">输出 Token</span>
          <span class="v mono">{{ fmtNumber(detail.completion_tokens) }}</span>
        </div>
        <div class="dt-kpi">
          <span class="k">花费</span>
          <span class="v mono">{{ costText(detail) }}</span>
        </div>
        <div class="dt-kpi">
          <span class="k">模式</span>
          <span class="v">{{ detail.stream ? '流式' : '非流式' }}</span>
        </div>
      </div>

      <!-- 路由链：这条请求从哪个模型、哪个渠道、哪个上游出去的 -->
      <div class="dt-route">
        <span class="dt-route-k">路由</span>
        <span class="chip">{{ detail.model }}</span>
        <NavIcon name="arrow" />
        <span class="chip">{{ mask(detail.provider_name) || '—' }}</span>
        <NavIcon name="arrow" />
        <span class="chip mono">{{ mask(detail.upstream_name) || '—' }}</span>
        <template v-if="detail.api_key_name">
          <span class="dt-route-sep" />
          <span class="chip"><NavIcon name="key" />{{ mask(detail.api_key_name) }}</span>
        </template>
        <span
          v-if="detail.upstream_name && wbRates.has(detail.upstream_name)"
          class="chip"
          title="WorkBuddy 官方积分倍率"
        >
          WB ×{{ wbRates.get(detail.upstream_name) }}
        </span>
      </div>

      <div v-if="detail.error" class="field">
        <div class="field-label">错误信息</div>
        <pre class="code-block err-block">{{ detail.error }}</pre>
      </div>

      <!-- AI 诊断：失败自动触发，也可手动重跑 -->
      <div class="field">
        <div class="row" style="justify-content: space-between; margin-bottom: 8px">
          <div class="field-label" style="margin: 0">
            AI 诊断
            <span v-if="diagCached && diagText" class="muted" style="font-size: 11px; margin-left: 6px">缓存结果</span>
          </div>
          <button class="btn btn-sm btn-ghost" :disabled="diagBusy" @click="diagnose(true)">
            {{ diagBusy ? '主模型分析中…' : diagText ? '重新诊断' : 'AI 诊断' }}
          </button>
        </div>
        <div v-if="diagBusy && !diagText" class="muted" style="font-size: 13px; padding: 10px 0">
          <span class="diag-spinner" /> 主模型正在分析这条调用…
        </div>
        <div v-else-if="diagText" class="md diag-md" v-html="renderMarkdown(diagText)"></div>
        <div v-else class="muted" style="font-size: 13px">让主模型基于这条日志的模型/渠道/状态码/错误片段给出根因与修复建议。</div>
      </div>

      <div v-if="detail.request_body || detail.response_preview" class="field">
        <div class="row" style="justify-content: space-between; margin-bottom: 8px">
          <div class="seg">
            <button
              v-if="detail.request_body"
              class="seg-item"
              :class="detailTab === 'req' ? 'active' : ''"
              @click="detailTab = 'req'"
            >
              输入 · 请求体
            </button>
            <button
              v-if="detail.response_preview"
              class="seg-item"
              :class="detailTab === 'res' ? 'active' : ''"
              @click="detailTab = 'res'"
            >
              输出 · 模型回复
            </button>
          </div>
          <button class="btn btn-sm btn-ghost" @click="copyBody">复制</button>
        </div>
        <pre v-if="detailTab === 'req'" class="code-block log-body">{{ prettyJSON(detail.request_body || '') }}</pre>
        <pre v-else class="code-block log-body">{{ detail.response_preview }}</pre>
      </div>
    </Modal>
  </div>
</template>

<style scoped>
/* ===== 指标带 ===== */
/* 一排紧凑的读数胶囊而不是五张大卡：日志页的主角是表格，指标只做上下文。 */
.log-stats {
  display: flex;
  flex-wrap: wrap;
  gap: 7px;
  margin-bottom: 10px;
}
.log-stat {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  height: 32px;
  padding: 0 11px;
  border: 1px solid var(--hairline);
  border-radius: var(--r-sm);
  background: var(--surface-2);
  font-size: 12px;
  white-space: nowrap;
}
.log-stat .bar {
  width: 2.5px;
  height: 13px;
  border-radius: 99px;
  flex: none;
}
.bar-accent { background: var(--accent); }
.bar-ok { background: var(--ok); }
.bar-warn { background: var(--warn); }
.bar-cool { background: var(--accent-2); }
.log-stat .k { color: var(--text-mute); }
.log-stat .v {
  font-weight: 650;
  color: var(--text);
  font-variant-numeric: tabular-nums;
  letter-spacing: -.01em;
}
.log-stat .v small { font-size: 10px; font-weight: 500; color: var(--text-mute); margin-left: 1px; }
.log-stat .foot { font-size: 11px; color: var(--text-mute); }
.tone-ok { color: var(--ok) !important; }
.tone-warn { color: var(--warn) !important; }
.tone-bad { color: var(--danger) !important; }

/* ===== 左右布局：左侧常驻筛选栏 + 右侧结果区（对标 New API）===== */
.logs-body {
  display: grid;
  grid-template-columns: 218px minmax(0, 1fr);
  gap: 14px;
  align-items: start;
}
.logs-side {
  border: 1px solid var(--hairline);
  border-radius: var(--r);
  background: var(--panel);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  position: sticky;
  top: 12px;
}
.side-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  cursor: default;
  font-size: 12px;
  font-weight: 650;
  color: var(--text);
  padding-bottom: 9px;
  border-bottom: 1px solid var(--hairline);
}
.side-head-title { display: inline-flex; align-items: center; gap: 6px; }
.side-head-title :deep(.nav-icon) { width: 14px; height: 14px; color: var(--accent-text); }
.side-head-right { display: inline-flex; align-items: center; gap: 6px; }
.side-head .count {
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 99px;
  background: var(--accent-dim);
  color: var(--accent-text);
  font-size: 10px;
  font-weight: 700;
  line-height: 18px;
  text-align: center;
}
.side-caret { display: none; }
.side-fields { display: flex; flex-direction: column; gap: 11px; }
.side-field { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
.side-field :deep(.sel-btn), .side-field :deep(.sel-trigger) { width: 100%; }
.side-label {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-mute);
  letter-spacing: .03em;
}
.side-label em { font-style: normal; font-weight: 400; opacity: .65; }
.side-chips { display: flex; flex-wrap: wrap; gap: 5px; }
.side-actions { display: flex; gap: 6px; }
.side-actions .btn { flex: 1; }
.side-blocked { display: flex; flex-direction: column; gap: 5px; }
.chip-x { color: var(--danger); font-weight: 700; margin-left: 2px; }
.side-policy {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 5px;
  padding-top: 10px;
  border-top: 1px solid var(--hairline);
}
.policy-link {
  font-size: 11px;
  color: var(--text-mute);
  text-decoration: none;
  border-bottom: 1px dashed var(--border-strong);
}
.policy-link:hover { color: var(--accent-text); }

.search-box {
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  height: 32px;
  padding: 0 9px;
  border: 1px solid var(--border);
  border-radius: var(--r-sm);
  background: var(--surface-2);
  color: var(--text-mute);
  transition: border-color .12s, color .12s;
}
.search-box:focus-within { border-color: var(--accent); color: var(--accent-text); }
.search-box :deep(.nav-icon) { width: 14px; height: 14px; flex: none; }
.search-input {
  flex: 1;
  min-width: 0;
  border: none;
  background: none;
  outline: none;
  color: var(--text);
  font-family: inherit;
  font-size: 12.5px;
}
.search-input::placeholder { color: var(--text-mute); }

.logs-main { min-width: 0; }

/* 左栏常驻后，结果区实际宽度 = 视口 - 侧栏 - 筛选栏。在 1600px 以下
   10 列放不下，先收「调用方」（详情弹窗里有完整的密钥/路由信息），
   保证 Token / 花费 / 详情这些高频列始终可见。 */
@media (min-width: 901px) and (max-width: 1600px) {
  .log-table .hide-md { display: none; }
}

/* ===== 更多▾ 弹出 ===== */
.more-wrap { position: relative; }
.more-pop {
  position: absolute;
  right: 0;
  top: calc(100% + 6px);
  z-index: 30;
  min-width: 168px;
  padding: 5px;
  border: 1px solid var(--border);
  border-radius: var(--r-sm);
  background: var(--bg-elev);
  box-shadow: var(--shadow);
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.more-item {
  appearance: none;
  border: none;
  background: none;
  text-align: left;
  padding: 8px 10px;
  border-radius: var(--r-xs);
  color: var(--text-dim);
  font-family: inherit;
  font-size: 13px;
  cursor: pointer;
  text-decoration: none;
}
.more-item:hover { background: var(--bg-hover); color: var(--text); }
.more-item.danger { color: var(--danger); }

/* ===== 表格 ===== */
/* 虚拟滚动容器：表格自己滚动，thead 的 sticky 才有意义；
   高度按视口算，下方留出页脚与安全区。 */
.v-scroll {
  height: calc(100vh - 340px);
  min-height: 320px;
  overflow: auto;
  overscroll-behavior: contain;
}
.v-pad td { padding: 0 !important; border: 0 !important; background: none !important; }
/* 左栏占了 218px，结果区必须更紧凑：把单元格内边距与内容宽度收紧，
   让 10 列在 1440 视口里完整显示而不是横向滚动。 */
.log-table th, .log-table td { padding-left: 8px; padding-right: 8px; }
.log-table td { vertical-align: middle; }
.log-table tbody tr { cursor: pointer; }
.log-table td:first-child { font-weight: 400; color: var(--text-dim); }
/* 行着色：失败淡红、慢调用淡黄。比在状态列加徽章更早被眼睛捕捉到。 */
.log-table tbody tr.row-fail { background: rgba(248, 81, 73, .055); }
.log-table tbody tr.row-slow { background: rgba(227, 179, 65, .045); }
.log-table tbody tr.row-fail:hover { background: rgba(248, 81, 73, .1); }
.log-table tbody tr.row-slow:hover { background: rgba(227, 179, 65, .085); }

.time-cell .mono { font-size: 12.5px; color: var(--text); }
.sub { font-size: 11px; color: var(--text-mute); line-height: 1.45; margin-top: 1px; }
.model-cell { display: flex; align-items: center; gap: 7px; min-width: 0; }
.model-cell .clamp-1 { max-width: 190px; font-size: 12.5px; }
.cap-tag {
  display: inline-block;
  padding: 2px 7px;
  border-radius: var(--r-xs);
  background: var(--accent-dim);
  color: var(--accent-text);
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
}
.key-cell { display: flex; align-items: center; gap: 4px; min-width: 0; }
.key-cell .clamp-1 { max-width: 100px; }
.icon-btn {
  appearance: none;
  border: none;
  background: none;
  color: var(--text-mute);
  font-size: 12px;
  line-height: 1;
  padding: 2px 3px;
  border-radius: var(--r-xs);
  cursor: pointer;
  flex: none;
}
.icon-btn:hover { color: var(--danger); background: var(--danger-dim); }
.status-cell { display: flex; align-items: center; gap: 6px; }
.code { font-size: 11px; color: var(--text-mute); }
.stream-flag {
  display: inline-block;
  margin-top: 2px;
  font-size: 10.5px;
  color: var(--accent-2);
}

/* 耗时：一条竖色带把「快/慢/超时」变成可扫视的信号 */
.lat-cell { display: flex; align-items: center; justify-content: flex-end; gap: 7px; }
.lat-bar { width: 3px; height: 24px; border-radius: 99px; flex: none; }
.lat-bar.is-good { background: var(--ok); }
.lat-bar.is-mid { background: var(--accent-2); }
.lat-bar.is-warn { background: var(--warn); }
.lat-bar.is-bad { background: var(--danger); }
.lat-body { display: flex; flex-direction: column; align-items: flex-end; line-height: 1.3; white-space: nowrap; }
.lat-body .mono { font-size: 12.5px; }
.lat-body small { font-size: 10px; color: var(--text-mute); margin-left: 2px; }
/* 渠道 / 上游两行都必须单行截断：上游名往往很长，换行会把整行高度顶起来，
   表格就变成高低不齐的锯齿。全名走 title 悬停看。 */
.prov-cell { min-width: 0; }
.prov-cell .clamp-1 { max-width: 155px; }

.log-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 14px;
  border-top: 1px solid var(--hairline);
  font-size: 12px;
}

/* ===== 窄屏卡片 ===== */
.log-cards { display: flex; flex-direction: column; gap: 8px; }
.log-card {
  appearance: none;
  text-align: left;
  font-family: inherit;
  display: flex;
  flex-direction: column;
  gap: 7px;
  width: 100%;
  padding: 11px 12px;
  border: 1px solid var(--hairline);
  border-left: 3px solid var(--border);
  border-radius: var(--r-sm);
  background: var(--panel);
  cursor: pointer;
}
.log-card.is-fail { border-left-color: var(--danger); background: rgba(248, 81, 73, .05); }
.log-card.is-slow { border-left-color: var(--warn); }
.lc-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.lc-model { font-size: 13px; font-weight: 600; color: var(--text); }
.lc-meta { display: flex; align-items: center; gap: 7px; font-size: 11.5px; color: var(--text-mute); }
.lc-bottom {
  display: flex;
  align-items: center;
  gap: 12px;
  font-size: 11.5px;
  color: var(--text-dim);
  padding-top: 8px;
  border-top: 1px solid var(--hairline);
  flex-wrap: wrap;
}
/* 三个读数各带一个小标签：纯空格分隔在窄屏会连成一片，读不出哪个是耗时哪个是花费 */
.lc-metric { display: inline-flex; align-items: baseline; gap: 4px; }
.lc-k { font-size: 10px; color: var(--text-mute); }
.lc-time { margin-left: auto; color: var(--text-mute); }

/* ===== 详情弹窗 ===== */
.dt-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 11px 13px;
  margin-bottom: 12px;
  border: 1px solid var(--hairline);
  border-radius: var(--r-sm);
  background: var(--surface-2);
}
.dt-head.is-fail { border-color: rgba(248, 81, 73, .35); background: var(--danger-dim); }
.dt-head-main { display: flex; align-items: center; gap: 9px; min-width: 0; }
.dt-model { font-size: 14px; font-weight: 650; color: var(--text); }
.dt-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 8px;
  margin-bottom: 12px;
}
.dt-kpi {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 9px 11px;
  border: 1px solid var(--hairline);
  border-radius: var(--r-sm);
  background: var(--surface-2);
}
.dt-kpi .k { font-size: 10.5px; color: var(--text-mute); text-transform: uppercase; letter-spacing: .05em; }
.dt-kpi .v { font-size: 14px; font-weight: 650; color: var(--text); font-variant-numeric: tabular-nums; }
.dt-kpi .v small { font-size: 10px; color: var(--text-mute); margin-left: 1px; }
.dt-route {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  padding: 9px 11px;
  margin-bottom: 14px;
  border: 1px dashed var(--border);
  border-radius: var(--r-sm);
  font-size: 12px;
  color: var(--text-mute);
}
.dt-route :deep(.nav-icon) { width: 12px; height: 12px; opacity: .6; }
.dt-route .chip { display: inline-flex; align-items: center; gap: 4px; font-size: 11.5px; max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.dt-route-k { font-size: 10.5px; text-transform: uppercase; letter-spacing: .05em; }
.dt-route-sep { width: 1px; height: 14px; background: var(--border); margin: 0 2px; }
.err-block { color: var(--danger); border-color: rgba(248, 81, 73, .3) !important; }
.live-dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  margin-right: 5px;
  border-radius: 99px;
  background: var(--ok);
  animation: pulse 1.6s infinite;
}
@keyframes pulse {
  0%, 100% { opacity: 1; box-shadow: 0 0 0 0 var(--ok-dim); }
  50% { opacity: .55; box-shadow: 0 0 0 3px transparent; }
}

@media (max-width: 900px) {
  .dt-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); }
  /* 窄屏：筛选栏变成顶部可折叠卡片，默认收起，点标题展开 */
  .logs-body { grid-template-columns: minmax(0, 1fr); gap: 10px; }
  .logs-side { position: static; padding: 0; }
  .side-head { padding: 10px 12px; cursor: pointer; }
  .side-caret { display: inline-block; font-size: 18px; line-height: 1; color: var(--text-mute); transition: transform .16s; }
  .side-caret.open { transform: rotate(90deg); }
  .side-fields, .side-policy { display: none; }
  .logs-side.side-open .side-fields,
  .logs-side.side-open .side-policy { display: flex; }
  .side-fields { padding: 0 12px 12px; }
  .side-policy { margin: 0 12px 12px; }
}
@media (max-width: 560px) {
  /* 5 个 KPI 在 430px 下排 2 列会剩一个孤零零的半格，改成 3 列 × 2 行更匀称 */
  .dt-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 6px; }
  .dt-kpi { padding: 8px 9px; }
  .dt-kpi .v { font-size: 13px; }
  .log-stat { height: 30px; font-size: 11.5px; }
  /* 路由链路：箭头在换行时容易孤零零挂在行尾，窄屏直接隐藏箭头，靠 chip 间距表达顺序 */
  .dt-route { gap: 6px; font-size: 11.5px; }
  .dt-route :deep(.nav-icon) { display: none; }
  .dt-route .chip { max-width: 100%; }
}
</style>
