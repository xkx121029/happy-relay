<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute } from 'vue-router'
import Modal from '../components/Modal.vue'
import Select from '../components/Select.vue'
import VendorLogo from '../components/VendorLogo.vue'
import { api, type CatalogModel, type Model } from '../api'
import {
  aggregateGroups,
  aggregatePayload,
  groupOutcome,
  mergedInputs,
  modalityConflict,
  singlePayload,
  type AggregateGroup,
} from '../modelkit'
import { confirmDialog, providers, state, toast } from '../store'
import { capLabel, kindLabel } from '../utils'

// ============================================================================
// 模型库 · 建模台
// ----------------------------------------------------------------------------
// 三层信息架构，回答三个不同的问题，不让用户在一张表里同时找三件事：
//   概览层（指标带）   我这一池子里，有多少能直接聚合成能故障转移的模型？
//   聚合层（族卡片）   这一族要绑哪几条上游？聚合后会新建还是补齐已有模型？
//   明细层（条目表格） 单独某一条上游，叫什么、多大上下文、被谁引用？
// 默认落在聚合层——「一键聚合」是这个页面存在的理由，明细是深挖时才来的地方。
// ============================================================================

type ViewMode = 'aggregate' | 'detail'

const list = ref<CatalogModel[]>([])
const models = ref<Model[]>([])
const loading = ref(true)
const busy = ref(false)
// 支持 /catalog?view=detail 深链：从主页或模型页跳过来时可以直接落在对应层。
const route = useRoute()
const view = ref<ViewMode>(route.query.view === 'detail' ? 'detail' : 'aggregate')

const search = ref('')
const filterProvider = ref(0)
const filterCapability = ref('')
const onlyMulti = ref(false)
/** 只看「还没被任何对外模型引用」的库条目（概览卡的第三块点进来时用）。 */
const onlyOrphan = ref(false)

const editing = ref(false)
const saving = ref(false)
const expanded = ref<Set<string>>(new Set())
const previewOpen = ref(false)
const previewList = ref<AggregateGroup[]>([])

const blank = () => ({
  id: 0,
  provider_id: providers.value[0]?.id || 0,
  model_id: '',
  capability: 'chat',
  enabled: true,
  remark: '',
  context_length: '',
})
const form = reactive(blank())

const capabilities = computed(
  () =>
    state.meta?.capabilities || [
      { value: 'chat', label: '文本对话' },
      { value: 'image', label: '图片生成' },
      { value: 'video', label: '视频生成' },
      { value: 'embedding', label: '文本向量' },
    ],
)

function fmtK(n: number): string {
  if (!n) return '—'
  if (n >= 1000000) return Math.round(n / 10000) / 100 + 'M'
  if (n >= 1000) return Math.round(n / 1000) + 'K'
  return String(n)
}

// ---------- 聚合族（共享算法，见 modelkit.ts） ----------
const groups = computed(() => aggregateGroups(list.value, providers.value, models.value))

const stat = computed(() => {
  const gs = groups.value
  return {
    entries: list.value.length,
    aggregate: gs.filter((g) => !g.existing && g.upstreams.length >= 2).length,
    fill: gs.filter((g) => g.existing && g.missing > 0).length,
    orphan: list.value.filter((c) => !c.used_by).length,
  }
})

function matchesSearch(text: string): boolean {
  const q = search.value.trim().toLowerCase()
  return !q || text.toLowerCase().includes(q)
}

const groupsShown = computed(() => {
  let gs = groups.value
  if (filterProvider.value) gs = gs.filter((g) => g.upstreams.some((u) => u.provider_id === filterProvider.value))
  if (filterCapability.value) gs = gs.filter((g) => g.capability === filterCapability.value)
  if (onlyMulti.value) gs = gs.filter((g) => g.upstreams.length >= 2)
  if (onlyOrphan.value) gs = gs.filter((g) => !g.existing)
  gs = gs.filter((g) => matchesSearch(g.name) || g.upstreams.some((u) => matchesSearch(u.upstream_name)))
  // 多上游的排前面：一眼就能看到「哪些能真的做故障转移」。
  return [...gs].sort((a, b) => b.upstreams.length - a.upstreams.length || a.name.localeCompare(b.name))
})

const pickedGroups = computed(() => groups.value.filter((g) => g.selected))
const pickedCount = computed(() => pickedGroups.value.filter((g) => groupOutcome(g) !== 'complete').length)

const rowsShown = computed(() => {
  let rows = list.value
  if (filterProvider.value) rows = rows.filter((c) => c.provider_id === filterProvider.value)
  if (filterCapability.value) rows = rows.filter((c) => c.capability === filterCapability.value)
  if (onlyOrphan.value) rows = rows.filter((c) => !c.used_by)
  return rows.filter((c) => matchesSearch(c.model_id) || matchesSearch(c.provider_name || ''))
})

const grouped = computed(() => {
  const map = new Map<number, CatalogModel[]>()
  for (const item of rowsShown.value) {
    const arr = map.get(item.provider_id) || []
    arr.push(item)
    map.set(item.provider_id, arr)
  }
  return [...map.entries()].map(([providerID, items]) => ({
    providerID,
    providerName: items[0]?.provider_name || `渠道 #${providerID}`,
    providerKind: items[0]?.provider_kind || '',
    items,
  }))
})

// ---------- 明细层多选（批量建模） ----------
const sel = ref<Set<number>>(new Set())
const selCount = computed(() => sel.value.size)
function toggleSel(id: number) {
  const s = new Set(sel.value)
  s.has(id) ? s.delete(id) : s.add(id)
  sel.value = s
}
const allRowsSelected = computed(
  () => rowsShown.value.length > 0 && rowsShown.value.every((c) => sel.value.has(c.id)),
)
function toggleAllRows() {
  const s = new Set<number>()
  if (!allRowsSelected.value) rowsShown.value.forEach((c) => s.add(c.id))
  sel.value = s
}
function clearSel() {
  sel.value = new Set()
}

async function load() {
  loading.value = true
  try {
    // all=1 拿全量模型：不可用（渠道刚建、还没测通）的模型也要算进「已存在」，
    // 否则同一个模型会被当成本地不存在，重复创建一次。
    const [cat, ms] = await Promise.all([api.listCatalog(), api.listModels({ all: true })])
    list.value = cat
    models.value = ms
  } catch (e: any) {
    toast(e.message || '加载模型库失败', 'error')
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  try {
    if (!state.meta) state.meta = await api.getMeta()
    if (!providers.value.length) providers.value = await api.listProviders()
  } catch {
    /* 元信息失败不阻塞 */
  }
  await load()
})

// ---------- 概览层：四块指标即四个预设筛选 ----------
function focusStat(kind: 'entries' | 'aggregate' | 'fill' | 'orphan') {
  view.value = 'aggregate'
  onlyMulti.value = false
  onlyOrphan.value = false
  if (kind === 'aggregate') {
    onlyMulti.value = true
    onlyOrphan.value = true
  } else if (kind === 'fill') {
    onlyOrphan.value = false
    onlyMulti.value = true
  } else if (kind === 'orphan') {
    onlyOrphan.value = true
  }
}

function toggleExpand(key: string) {
  const s = new Set(expanded.value)
  s.has(key) ? s.delete(key) : s.add(key)
  expanded.value = s
}

function toggleGroup(g: AggregateGroup, on?: boolean) {
  g.selected = on === undefined ? !g.selected : on
}

function selectAllShown() {
  for (const g of groupsShown.value) if (groupOutcome(g) !== 'complete') g.selected = true
}
function clearAll() {
  for (const g of groups.value) g.selected = false
}

// ---------- 一键聚合 ----------
function openPreview(picked: AggregateGroup[]) {
  const usable = picked.filter((g) => groupOutcome(g) !== 'complete')
  if (!usable.length) {
    toast('这些模型已经是最新状态，没有需要变更的上游', 'error')
    return
  }
  previewList.value = usable
  previewOpen.value = true
}

async function runAggregate() {
  if (!previewList.value.length) return
  busy.value = true
  let created = 0
  let merged = 0
  let failed = 0
  for (const g of previewList.value) {
    try {
      if (g.existing) {
        await api.saveModel({ ...g.existing, inputs: mergedInputs(g.existing, g) })
        merged++
      } else {
        await api.saveModel(aggregatePayload(g))
        created++
      }
    } catch (e: any) {
      failed++
      toast(`「${g.name}」聚合失败：${e.message || '未知错误'}`, 'error')
    }
  }
  busy.value = false
  previewOpen.value = false
  clearAll()
  if (created || merged) {
    const bits = []
    if (created) bits.push(`新建 ${created} 个模型`)
    if (merged) bits.push(`补齐 ${merged} 个模型的上游`)
    if (failed) bits.push(`${failed} 个失败`)
    toast(bits.join('，'))
    await load()
  }
}

// ---------- 明细层：单条 / 批量建模 ----------
async function buildOne(c: CatalogModel) {
  busy.value = true
  try {
    await api.saveModel(singlePayload(c))
    toast(`已建模「${c.model_id}」`)
    await load()
  } catch (e: any) {
    toast(e.message || '建模失败', 'error')
  } finally {
    busy.value = false
  }
}

async function buildSelected() {
  const picked = rowsShown.value.filter((c) => sel.value.has(c.id))
  if (!picked.length) return
  const ok = await confirmDialog({
    title: '批量建模',
    message: `将把选中的 ${picked.length} 个上游条目各建一个对外模型（单上游，之后可在模型页补渠道）。继续？`,
    confirmText: '开始建模',
  })
  if (!ok) return
  busy.value = true
  let created = 0
  let failed = 0
  for (const c of picked) {
    try {
      await api.saveModel(singlePayload(c))
      created++
    } catch {
      failed++
    }
  }
  busy.value = false
  clearSel()
  toast(`已建 ${created} 个模型${failed ? `，${failed} 个失败（多为重名）` : ''}`)
  await load()
}

// ---------- 手动登记 / 编辑 / 移除（原有能力，保留） ----------
function openCreate() {
  if (!providers.value.length) {
    toast('请先在「渠道」里创建上游', 'error')
    return
  }
  Object.assign(form, blank())
  editing.value = true
}

function openEdit(item: CatalogModel) {
  Object.assign(form, {
    id: item.id,
    provider_id: item.provider_id,
    model_id: item.model_id,
    capability: item.capability,
    enabled: item.enabled,
    remark: item.remark,
    context_length: item.context_length ? String(item.context_length) : '',
  })
  editing.value = true
}

async function save() {
  if (!form.model_id.trim()) {
    toast('请填写上游模型名', 'error')
    return
  }
  if (!form.provider_id) {
    toast('请选择所属渠道', 'error')
    return
  }
  saving.value = true
  try {
    await api.saveCatalog({
      id: form.id || undefined,
      provider_id: form.provider_id,
      model_id: form.model_id.trim(),
      capability: form.capability,
      enabled: form.enabled,
      remark: form.remark.trim(),
      context_length: Math.max(0, Math.round(Number(form.context_length) || 0)),
      source: 'manual',
    })
    toast('已保存到模型库')
    editing.value = false
    await load()
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    saving.value = false
  }
}

async function remove(item: CatalogModel) {
  if (item.used_by) {
    toast(`该模型已被 ${item.used_by} 个对外模型引用，请先解除引用`, 'error')
    return
  }
  const ok = await confirmDialog({
    title: '从模型库移除',
    message: `确定从模型库移除「${item.model_id}」？`,
    confirmText: '移除',
  })
  if (!ok) return
  try {
    await api.deleteCatalog(item.id)
    toast('已移除')
    await load()
  } catch (e: any) {
    toast(e.message || '移除失败', 'error')
  }
}

function capBadge(capability: string) {
  return { chat: 'brand', image: 'warn', video: 'ok', embedding: '' }[capability] || ''
}

function outcomeText(g: AggregateGroup): string {
  const o = groupOutcome(g)
  return o === 'create' ? '一键聚合' : o === 'fill' ? `补 ${g.missing} 条上游` : '已完整'
}

/** 按渠道聚合上游：同一渠道贡献多条同族写法时只出现一次，右侧标 ×N。 */
function providerChips(g: AggregateGroup): { provider_id: number; name: string; n: number }[] {
  const map = new Map<number, { provider_id: number; name: string; n: number }>()
  for (const u of g.upstreams) {
    const hit = map.get(u.provider_id)
    if (hit) hit.n++
    else map.set(u.provider_id, { provider_id: u.provider_id, name: u.provider_name, n: 1 })
  }
  return [...map.values()]
}

function ctxRange(g: AggregateGroup): string {
  if (!g.contextMax) return '上下文未知'
  if (g.contextMin === g.contextMax) return `上下文 ${fmtK(g.contextMax)}`
  return `上下文 ${fmtK(g.contextMin)} ~ ${fmtK(g.contextMax)}`
}
</script>

<template>
  <div class="workbench">
    <div class="page-head">
      <div>
        <h2>模型库 · 建模台</h2>
        <p>
          库里的候选<strong>不会直接对外</strong>。把同一模型在多个渠道上的写法聚合成一个对外模型，
          才是「一条上游挂了自动换下一条」的来源。
        </p>
      </div>
      <div class="row">
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <RouterLink class="btn btn-sm" to="/models">对外模型</RouterLink>
        <button class="btn btn-primary btn-sm" @click="openCreate">手动登记</button>
      </div>
    </div>

    <!-- 第 1 层：概览。四块数字本身就是筛选器，点一下就是「我只看这一种」。 -->
    <div class="stat-strip">
      <button class="stat" :class="{ active: !onlyMulti && !onlyOrphan }" @click="focusStat('entries')">
        <span class="stat-k">库内可用</span>
        <b>{{ stat.entries }}</b>
        <small>可被引用的上游条目</small>
      </button>
      <button class="stat" :class="{ active: onlyMulti && onlyOrphan }" @click="focusStat('aggregate')">
        <span class="stat-k">可聚合</span>
        <b class="accent">{{ stat.aggregate }}</b>
        <small>跨 ≥2 个渠道、尚未建模型</small>
      </button>
      <button class="stat" :class="{ active: onlyMulti && !onlyOrphan }" @click="focusStat('fill')">
        <span class="stat-k">可补齐</span>
        <b>{{ stat.fill }}</b>
        <small>已有同名模型，还缺上游</small>
      </button>
      <button class="stat" :class="{ active: !onlyMulti && onlyOrphan }" @click="focusStat('orphan')">
        <span class="stat-k">未被引用</span>
        <b>{{ stat.orphan }}</b>
        <small>入库但还没有对外模型用它</small>
      </button>
    </div>

    <!-- 第 2 层：视图切换 + 筛选。聚合看「机会」，明细看「条目」。 -->
    <div class="toolbar">
      <div class="seg" role="tablist">
        <button :class="{ on: view === 'aggregate' }" role="tab" @click="view = 'aggregate'">
          聚合视图
          <span v-if="stat.aggregate + stat.fill" class="seg-n">{{ stat.aggregate + stat.fill }}</span>
        </button>
        <button :class="{ on: view === 'detail' }" role="tab" @click="view = 'detail'">明细视图</button>
      </div>
      <input v-model="search" class="input search" placeholder="搜模型名或渠道名…" />
      <Select v-model.number="filterProvider" style="width: 150px" aria-label="按渠道筛选">
        <option :value="0">全部渠道</option>
        <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
      </Select>
      <Select v-model="filterCapability" style="width: 130px" aria-label="按能力筛选">
        <option value="">全部能力</option>
        <option v-for="c in capabilities" :key="c.value" :value="c.value">{{ c.label }}</option>
      </Select>
      <label v-if="view === 'aggregate'" class="switch compact">
        <input v-model="onlyMulti" type="checkbox" />
        <span class="track" />
        <span>只看多上游</span>
      </label>
      <span class="muted count">
        {{ view === 'aggregate' ? groupsShown.length + ' 族' : rowsShown.length + ' 条' }}
      </span>
    </div>

    <div v-if="loading" class="card"><div class="skeleton" style="height: 200px" /></div>

    <!-- ============ 聚合层 ============ -->
    <template v-else-if="view === 'aggregate'">
      <div v-if="groupsShown.length" class="agg-wrap">
        <div class="batchbar">
          <span>
            已选 <b>{{ pickedGroups.length }}</b> 族 · 将变更
            <b>{{ pickedCount }}</b> 个对外模型
          </span>
          <div class="row">
            <button class="btn btn-sm btn-ghost" @click="selectAllShown">全选可聚合</button>
            <button v-if="pickedGroups.length" class="btn btn-sm btn-ghost" @click="clearAll">取消选择</button>
            <button
              class="btn btn-primary btn-sm"
              :disabled="!pickedCount || busy"
              @click="openPreview(pickedGroups)"
            >
              一键聚合 {{ pickedCount ? `(${pickedCount})` : '' }}
            </button>
          </div>
        </div>

        <div class="agg-grid">
          <div v-for="g in groupsShown" :key="g.key" class="agg-card" :class="{ on: g.selected }">
            <div class="agg-head">
              <label class="agg-check" :title="groupOutcome(g) === 'complete' ? '已完整：所有上游都已在该模型里' : ''">
                <input
                  type="checkbox"
                  class="row-check"
                  :checked="g.selected"
                  :disabled="groupOutcome(g) === 'complete'"
                  @change="toggleGroup(g)"
                />
              </label>
              <VendorLogo :vendor="g.vendor" :name="g.upstreams[0]?.upstream_name" size="md" />
              <div class="agg-title">
                <b>{{ g.name }}</b>
                <div class="agg-sub">
                  <span class="badge" :class="capBadge(g.capability)">{{ capLabel(g.capability) }}</span>
                  <span>{{ g.upstreams.length }} 条上游 · {{ providerChips(g).length }} 个渠道</span>
                  <span>·</span>
                  <span>{{ ctxRange(g) }}</span>
                </div>
              </div>
              <span v-if="g.existing" class="badge" :class="g.missing ? 'warn' : 'ok'">
                {{ g.missing ? '已有 · 缺上游' : '已完整' }}
              </span>
            </div>

            <div class="agg-chips">
              <span v-for="c in providerChips(g).slice(0, 3)" :key="c.provider_id" class="chip">
                {{ c.name }}<em v-if="c.n > 1">×{{ c.n }}</em>
              </span>
              <span v-if="providerChips(g).length > 3" class="chip more">
                +{{ providerChips(g).length - 3 }} 个渠道
              </span>
              <span v-if="modalityConflict(g)" class="chip warn" title="同族上游支持的输入模态不一致，聚合后按第一条为准">
                模态不一致
              </span>
            </div>

            <div class="agg-foot">
              <button v-if="g.upstreams.length > 1" class="btn btn-sm btn-ghost" @click="toggleExpand(g.key)">
                {{ expanded.has(g.key) ? '收起上游' : '查看上游' }}
              </button>
              <span v-else class="agg-single">单上游 · 无故障转移收益</span>
              <button
                class="btn btn-sm"
                :class="groupOutcome(g) === 'complete' ? 'btn-ghost' : 'btn-primary'"
                :disabled="groupOutcome(g) === 'complete' || busy"
                @click="openPreview([g])"
              >
                {{ outcomeText(g) }}
              </button>
            </div>

            <div v-if="expanded.has(g.key)" class="agg-up">
              <div v-for="u in g.upstreams" :key="u.provider_id + u.upstream_name" class="agg-up-row">
                <span class="up-provider">{{ u.provider_name }}</span>
                <span class="mono up-name">{{ u.upstream_name }}</span>
                <span class="dim">{{ fmtK(u.context_length) }}</span>
                <span v-if="u.input_modalities?.length" class="dim">{{ u.input_modalities.join(' / ') }}</span>
                <span
                  v-if="g.existing?.inputs?.some((i) => i.provider_id === u.provider_id && i.upstream_name === u.upstream_name)"
                  class="badge ok"
                >已在模型内</span>
              </div>
            </div>
          </div>
        </div>
      </div>

      <div v-else class="card empty">
        <div class="empty-icon">◇</div>
        <div class="big">没有可聚合的候选</div>
        <div>要么库还是空的，要么当前筛选条件下每个模型只在单一渠道出现。换渠道探测，或放宽筛选。</div>
        <div class="empty-cta">
          <RouterLink class="btn btn-sm" to="/providers">去渠道探测</RouterLink>
          <button class="btn btn-sm btn-ghost" @click="search = ''; filterProvider = 0; filterCapability = ''; onlyMulti = false; onlyOrphan = false">
            清空筛选
          </button>
        </div>
      </div>
    </template>

    <!-- ============ 明细层 ============ -->
    <template v-else>
      <div v-if="rowsShown.length" class="agg-wrap">
        <div class="batchbar">
          <label class="row" style="gap: 8px">
            <input type="checkbox" class="row-check" :checked="allRowsSelected" @change="toggleAllRows" />
            <span>已选 <b>{{ selCount }}</b> 条</span>
          </label>
          <div class="row">
            <button v-if="selCount" class="btn btn-sm btn-ghost" @click="clearSel">取消</button>
            <button class="btn btn-primary btn-sm" :disabled="!selCount || busy" @click="buildSelected">
              批量建模 {{ selCount ? `(${selCount})` : '' }}
            </button>
          </div>
        </div>

        <div v-for="group in grouped" :key="group.providerID" class="card" style="padding: 0">
          <div class="row" style="padding: 12px 16px; border-bottom: 1px solid var(--border)">
            <VendorLogo :name="group.items[0]?.model_id" :provider="group.providerName" :kind="group.providerKind" />
            <strong>{{ group.providerName }}</strong>
            <span class="badge">{{ kindLabel(group.providerKind) }}</span>
            <span class="muted" style="font-size: 13px">{{ group.items.length }} 个模型</span>
          </div>
          <div class="table-wrap" style="border: none">
            <table class="table">
              <thead>
                <tr>
                  <th style="width: 34px" />
                  <th>上游模型名</th>
                  <th>能力</th>
                  <th>上下文</th>
                  <th>来源</th>
                  <th class="num">被引用</th>
                  <th>状态</th>
                  <th style="text-align: right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="item in group.items" :key="item.id" :class="{ picked: sel.has(item.id) }">
                  <td>
                    <input type="checkbox" class="row-check" :checked="sel.has(item.id)" @change="toggleSel(item.id)" />
                  </td>
                  <td>
                    <div class="mono">{{ item.model_id }}</div>
                    <div v-if="item.remark" class="muted" style="font-size: 11px">{{ item.remark }}</div>
                  </td>
                  <td><span class="badge" :class="capBadge(item.capability)">{{ capLabel(item.capability) }}</span></td>
                  <td class="dim mono">{{ item.context_length ? fmtK(item.context_length) : '—' }}</td>
                  <td>
                    <span class="badge" :class="item.source === 'probe' ? 'brand' : ''">
                      {{ item.source === 'probe' ? '探测' : '手工' }}
                    </span>
                  </td>
                  <td class="num dim">{{ item.used_by ? item.used_by + ' 个' : '—' }}</td>
                  <td>
                    <span class="badge" :class="item.enabled ? 'ok' : ''">
                      <span class="dot" />{{ item.enabled ? '可用' : '停用' }}
                    </span>
                  </td>
                  <td>
                    <div class="row" style="justify-content: flex-end; gap: 4px">
                      <button class="btn btn-sm btn-ghost" :disabled="busy" @click="buildOne(item)">建模</button>
                      <button class="btn btn-sm btn-ghost" @click="openEdit(item)">编辑</button>
                      <button class="btn btn-sm btn-ghost danger-text" @click="remove(item)">移除</button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <div v-else class="card empty">
        <div class="empty-icon">▦</div>
        <div class="big">模型库还是空的</div>
        <div>授权渠道拉取的模型会自动进这里；也可以到「渠道」里点「获取模型」手动探测入库。</div>
        <div class="empty-cta">
          <RouterLink class="btn btn-sm" to="/providers">去渠道探测</RouterLink>
          <button class="btn btn-sm btn-ghost" @click="openCreate">手动登记</button>
        </div>
      </div>
    </template>

    <!-- 聚合预览：点下去之前先把「新建什么 / 补什么 / 有什么不对」摊开 -->
    <Modal
      v-if="previewOpen"
      title="确认聚合"
      :subtitle="`${previewList.length} 族 · 新建 ${previewList.filter((g) => !g.existing).length} 个 · 补齐 ${previewList.filter((g) => g.existing).length} 个`"
      :busy="busy"
      wide
      @close="previewOpen = false"
    >
      <div class="preview">
        <div v-for="g in previewList" :key="g.key" class="preview-row">
          <VendorLogo :vendor="g.vendor" :name="g.upstreams[0]?.upstream_name" />
          <div class="preview-body">
            <b>{{ g.name }}</b>
            <small>
              {{ capLabel(g.capability) }} ·
              {{ g.existing ? `已有模型，补 ${g.missing} 条上游` : `新建模型，绑 ${g.upstreams.length} 条上游` }} ·
              {{ ctxRange(g) }}
            </small>
          </div>
          <span class="badge" :class="g.existing ? 'warn' : 'brand'">{{ g.existing ? '补齐' : '新建' }}</span>
        </div>
      </div>
      <div class="preview-hint">
        聚合后的模型按 <strong>failover</strong> 路由：清单中第一条渠道优先，失败自动换下一条。
        价格、限速、模板等深度配置到「模型」页继续调。
      </div>
      <template #footer>
        <button class="btn" @click="previewOpen = false">取消</button>
        <button class="btn btn-primary" :disabled="busy" @click="runAggregate">
          {{ busy ? '聚合中…' : `确认聚合 ${previewList.length} 族` }}
        </button>
      </template>
    </Modal>

    <Modal
      v-if="editing"
      :title="form.id ? '编辑模型库条目' : '登记上游模型'"
      subtitle="模型库只是候选清单，不会直接对外提供服务。"
      submit-on-enter
      :busy="saving"
      @submit="save"
      @close="editing = false"
    >
      <div class="field">
        <label>所属渠道</label>
        <Select v-model.number="form.provider_id" aria-label="所属渠道">
          <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
        </Select>
      </div>
      <div class="field">
        <label>上游模型名</label>
        <input v-model="form.model_id" class="input code" placeholder="gpt-4o-mini" />
      </div>
      <div class="field">
        <label>能力</label>
        <Select v-model="form.capability" aria-label="能力">
          <option v-for="c in capabilities" :key="c.value" :value="c.value">{{ c.label }}</option>
        </Select>
      </div>
      <div class="field">
        <label>上下文窗口（token）</label>
        <input
          v-model="form.context_length"
          class="input"
          type="number"
          min="0"
          placeholder="探测不到时可手工填写"
        />
        <div class="hint">对外模型未声明上下文时，会回退到这里的值。</div>
      </div>
      <div class="field">
        <label>备注</label>
        <input v-model="form.remark" class="input" placeholder="可选说明" />
      </div>
      <label class="switch">
        <input v-model="form.enabled" type="checkbox" />
        <span class="track" />
        <span>标记为可用</span>
      </label>

      <template #footer>
        <button class="btn" @click="editing = false">取消</button>
        <button class="btn btn-primary" :disabled="saving" @click="save">
          {{ saving ? '保存中…' : '保存' }}
        </button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.workbench { display: grid; gap: 16px; }

/* ---------- 第 1 层：指标带 ---------- */
.stat-strip { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
.stat {
  display: grid; gap: 2px; padding: 14px 16px; text-align: left;
  border: 1px solid var(--border); border-radius: var(--r);
  background: var(--panel); color: var(--text); cursor: pointer;
  transition: border-color var(--dur-slow), background var(--dur-slow), transform var(--dur-slow) var(--ease-out);
}
.stat:hover { transform: translateY(-2px); border-color: var(--border-strong); }
.stat.active { border-color: color-mix(in srgb, var(--accent) 55%, transparent); background: color-mix(in srgb, var(--accent) 8%, var(--panel)); }
.stat-k { font-size: 11px; color: var(--text-mute); letter-spacing: .04em; }
.stat b { font-size: 28px; line-height: 1.15; letter-spacing: -.02em; font-variant-numeric: tabular-nums; }
.stat b.accent { color: var(--accent-text); }
.stat small { font-size: 11px; color: var(--text-mute); line-height: 1.4; }

/* ---------- 第 2 层：分段控件 ---------- */
.toolbar { flex-wrap: wrap; }
.seg {
  display: inline-flex; padding: 3px; gap: 2px;
  border: 1px solid var(--border); border-radius: 999px; background: var(--surface-2);
}
.seg button {
  display: inline-flex; align-items: center; gap: 6px;
  padding: 5px 14px; border: 0; border-radius: 999px;
  background: transparent; color: var(--text-dim); font-size: 13px; cursor: pointer;
  transition: background var(--dur), color var(--dur);
}
.seg button:hover { color: var(--text); }
.seg button.on { background: var(--surface-3); color: var(--text); font-weight: 600; }
.seg-n {
  min-width: 18px; padding: 0 5px; border-radius: 999px; text-align: center;
  background: var(--accent-dim); color: var(--accent-text); font-size: 11px; font-weight: 600;
}
.search { flex: 1 1 180px; min-width: 160px; max-width: 300px; }
.count { margin-left: auto; font-size: 13px; }
.switch.compact { font-size: 13px; gap: 8px; }

/* ---------- 聚合族 ---------- */
.agg-wrap { display: grid; gap: 12px; }
.batchbar {
  display: flex; align-items: center; justify-content: space-between; gap: 16px;
  padding: 10px 14px; border: 1px solid var(--border); border-radius: var(--r);
  background: var(--surface-2); font-size: 13px; color: var(--text-dim);
}
.batchbar b { color: var(--text); font-variant-numeric: tabular-nums; }

.agg-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(330px, 1fr)); gap: 12px; }
.agg-card {
  display: grid; gap: 10px; padding: 14px 16px;
  border: 1px solid var(--border); border-radius: var(--r-lg);
  background: var(--panel); box-shadow: var(--card-shadow);
  transition: border-color var(--dur-slow), transform var(--dur-slow) var(--ease-out), box-shadow var(--dur-slow);
}
.agg-card:hover { transform: translateY(-2px); border-color: var(--border-strong); box-shadow: var(--shadow); }
.agg-card.on { border-color: color-mix(in srgb, var(--accent) 60%, transparent); box-shadow: 0 0 0 1px var(--accent-dim), var(--card-shadow); }
.agg-head { display: flex; align-items: center; gap: 10px; min-width: 0; }
/* 状态徽章钉在右上：它描述的是「这一族的对外状态」，和左边元信息不同层级，
   紧贴元信息会读成「上下文 128K 且缺上游」，语义串台。 */
.agg-head > .badge { margin-left: auto; flex: none; }
.agg-check { display: flex; align-items: center; }
.agg-title { min-width: 0; display: grid; gap: 4px; }
.agg-title b { font-size: 13px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.agg-sub { display: flex; align-items: center; gap: 6px; font-size: 11px; color: var(--text-mute); flex-wrap: wrap; }
.agg-chips { display: flex; flex-wrap: wrap; gap: 6px; }
.chip {
  padding: 2px 8px; border-radius: 999px; font-size: 11px;
  background: var(--surface-3); color: var(--text-dim); border: 1px solid var(--hairline);
  max-width: 160px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.chip em { margin-left: 4px; font-style: normal; color: var(--text-mute); font-variant-numeric: tabular-nums; }
.chip.more { color: var(--text-mute); }
.chip.warn { background: var(--warn-dim); color: var(--warn); border-color: transparent; }
.agg-foot {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  margin-top: auto; padding-top: 10px; border-top: 1px solid var(--hairline);
}
.agg-single { font-size: 11px; color: var(--text-mute); }
.agg-up { display: grid; gap: 6px; padding: 10px; border-radius: var(--r); background: var(--surface-2); }
.agg-up-row {
  display: grid; grid-template-columns: minmax(70px, .8fr) minmax(0, 1.4fr) auto auto;
  gap: 10px; align-items: center; font-size: 11px; color: var(--text-dim);
}
.up-provider { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.up-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text); }

/* ---------- 明细表 ---------- */
tr.picked td { background: color-mix(in srgb, var(--accent) 7%, transparent); }
.danger-text { color: var(--danger); }

/* ---------- 聚合预览 ---------- */
.preview { display: grid; gap: 8px; max-height: 46vh; overflow: auto; }
.preview-row {
  display: flex; align-items: center; gap: 10px;
  padding: 9px 10px; border-radius: var(--r); background: var(--surface-2);
}
.preview-body { display: grid; gap: 2px; min-width: 0; flex: 1; }
.preview-body b { font-size: 13px; font-weight: 600; }
.preview-body small { font-size: 11px; color: var(--text-mute); }
.preview-hint { margin-top: 12px; font-size: 11px; color: var(--text-mute); line-height: 1.6; }

@media (max-width: 900px) {
  .stat-strip { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .agg-grid { grid-template-columns: 1fr; }
}
@media (max-width: 560px) {
  .stat b { font-size: 20px; }
  .agg-up-row { grid-template-columns: 1fr; gap: 2px; }
}
</style>
