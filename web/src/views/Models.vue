<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import BatchBar from '../components/BatchBar.vue'
import VendorLogo from '../components/VendorLogo.vue'
import { useBatch } from '../batch'
import Modal from '../components/Modal.vue'
import Select from '../components/Select.vue'
import TemplateEditor from '../components/TemplateEditor.vue'
import { api, type Model, type ModelInput, type VideoPreset } from '../api'
import { confirmDialog, models, providers, toast } from '../store'
import { capLabel } from '../utils'
import { reasoningSummary } from '../reasoning'
import { useModelList } from './models/useModelList'
import { useModelEditor } from './models/useModelEditor'
import { useModelTest } from './models/useModelTest'
import { useQuickAggregate, useMultimodalAggregate, useWBAggregate } from './models/useModelAggregate'
import { useModelBench, useModelStatus, useUpstreamProfile } from './models/useModelInsight'
import {
  MODALITY_OPTIONS,
  REASONING_DIALECTS,
  REASONING_MODES,
  ROUTE_PREVIEW,
  TIER_OPTIONS,
  ctxText,
} from './models/types'

/* ------------------------------------------------------------------
 * 页面逻辑按用途拆在 ./models/ 下的 composable 里，这里只做拼装：
 *   useModelList      加载 / 筛选 / 分页 / 视图偏好
 *   useModelEditor    编辑弹窗（表单、折叠区、校验、保存）
 *   useModelTest      整模与单上游连通测试
 *   useModelAggregate 一键聚合 / 多模态聚合 / WB 聚合
 *   useModelInsight   上游画像 / 模型状态 / 智力测评
 * ------------------------------------------------------------------ */

const list = useModelList()
const {
  loading,
  catalog,
  load,
  usableFilter,
  usableCount,
  providerFilter,
  viewMode,
  shownModels,
  page,
  pageCount,
  pagedModels,
  catalogOf,
} = list

const editor = useModelEditor(load)
const {
  editing,
  saving,
  form,
  capabilities,
  presets,
  editingSpec,
  defaultLevelOptions,
  currentContext,
  folds,
  needChat,
  needImage,
  needVideo,
  folded,
  hasTemplates,
  reasoningFoldSummary,
  limitsFoldSummary,
  routeFoldSummary,
  nameEl,
  upstreamEl,
  defaultsEl,
  addInput,
  moveInput,
  onProviderChange,
  openCreate,
  openEdit,
  save,
} = editor

const test = useModelTest()
const { testResults, testModel, testTip, upTestState, upTestTip, inputLabel, testUpstream } = test

const quick = useQuickAggregate({
  catalog,
  providers,
  models,
  onDone: async () => {
    // 新模型的渠道可能还没配密钥（usable=false），默认筛选会把它藏起来，
    // 用户会以为没生成成功——这里直接切到「全部」，让结果立刻可见。
    usableFilter.value = 'all'
    await load()
  },
})
const {
  quickOpen,
  quickBuilding,
  quickGroups,
  quickVendor,
  quickCap,
  quickOnlyMulti,
  quickModel,
  quickVendors,
  quickShown,
  quickCapOptions,
  openQuick,
  toggleQuickAll,
  applyQuick,
} = quick

const multiAgg = useMultimodalAggregate(load)
const { aggOpen, aggLoading, aggApplying, aggPlan, aggSelDeclares, aggSelCreates, aggSelCount, openAggregate, applyAggregate } =
  multiAgg

const wbAgg = useWBAggregate(async () => {
  usableFilter.value = 'all'
  await load()
})
const {
  wbAggOpen,
  wbAggLoading,
  wbAggApplying,
  wbAggOptions,
  wbAggProviders,
  wbAggModels,
  wbAggName,
  wbAggPlan,
  wbAggErr,
  wbCatalogRefreshing,
  openWBAgg,
  previewWBAgg,
  applyWBAgg,
  toggleWBAggAllProviders,
  toggleWBAggAllModels,
  refreshWBCatalog,
} = wbAgg

const profile = useUpstreamProfile()
const { profileOpen, profileLoading, profileList, profileCounts, openProfile, rateText, rateClass, healthLabel, healthClass } =
  profile

const status = useModelStatus()
const {
  statusOpen,
  statusLoading,
  statusModel,
  statusRoute,
  statusStats,
  statusErr,
  openStatus,
  balanceText,
  pctText,
  pctClass,
  latText,
} = status

const strategyText = editor.strategyText
const tierName = editor.tierLabelByValue

const bench = useModelBench()
const { benchOpen, benchBusy, benchErr, systemModel, benchModels, benchAvgScore, benchScoreClass, openBench } = bench
const runBench = (name: string) => bench.runBench(name, tierName)
const runBenchAll = () => bench.runBenchAll(tierName)

/* ---------------- 页面级 UI 态 ---------------- */
const moreOpen = ref(false)
const tierOptions = TIER_OPTIONS
const reasoningModes = REASONING_MODES
const reasoningDialects = REASONING_DIALECTS

/* ---------------- 批量操作（全选=当前筛选视图的当前页） ---------------- */
const bat = useBatch(
  () => pagedModels.value.map((m: Model) => m.id),
  (ids, action) => api.batchModels(ids, action),
  load,
)

onMounted(load)

/* ---------------- 上游模型候选（Select 用） ---------------- */
/**
 * 这个字段既要从渠道目录里挑，也要能填目录里没有的模型名，所以配 creatable。
 * 按能力分组：一个渠道目录里对话 / 图片 / 视频模型混在一起，几百条不给分组很难找。
 */
function upstreamOptions(providerID: number) {
  const rank: Record<string, number> = { chat: 0, image: 1, video: 2, embedding: 3 }
  const seen = new Set<string>()
  return catalogOf(providerID)
    .slice()
    .sort((a, b) => (rank[a.capability] ?? 9) - (rank[b.capability] ?? 9) || a.model_id.localeCompare(b.model_id))
    .flatMap((c) => {
      if (seen.has(c.model_id)) return [] // 同渠道同模型多处登记只留一条
      seen.add(c.model_id)
      return [
        { value: c.model_id, label: c.model_id, group: capLabel(c.capability), hint: ctxText(c.context_length) },
      ]
    })
}

/* ---------------- 删除 ---------------- */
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

/* ---------------- 展示用纯函数 ---------------- */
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

function toggleInputModality(inp: ModelInput, v: string) {
  const set = new Set(inp.input_modalities || [])
  if (set.has(v)) set.delete(v)
  else set.add(v)
  inp.input_modalities = Array.from(set)
}

function modalityLabel(inp: ModelInput): string {
  const list = inp.input_modalities || []
  if (!list.length) return '自动推断'
  return list.map((v) => MODALITY_OPTIONS.find((o) => o.value === v)?.label || v).join('+')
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

function modalityText(list: string[]): string {
  return list.map((v) => MODALITY_OPTIONS.find((o) => o.value === v)?.label || v).join('+')
}

function modelInputs(m: Model): ModelInput[] {
  if (m.inputs?.length) return m.inputs
  return (m.provider_ids || []).map((id) => ({ provider_id: id, upstream_name: m.upstream_name }))
}

// ---------- 列表卡片：上游链折叠 ----------
// 一个聚合模型可能挂十几二十个上游，全平铺会把每一行撑成一堵墙。
// 默认只展示前 3 个（足够看出主备关系），其余折叠成「+N」，点开再看全量。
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

function tierLabel(m: Model) {
  const t = m.config?.tier
  if (!t) return '自动'
  return tierName(t)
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
        <button
          class="btn btn-ai btn-sm"
          @click="openQuick"
          title="读模型库：同名模型自动归组，一组就是一个对外模型，组内每条记录是一条已匹配的上游"
        >
          一键聚合
        </button>
        <button class="btn btn-primary btn-sm" @click="openCreate">新建模型</button>
        <button class="btn btn-sm btn-ghost" @click="moreOpen = !moreOpen">
          更多操作 {{ moreOpen ? '▴' : '▾' }}
        </button>
      </div>
    </div>

    <!-- 二级工具条：低频但要用的入口，别和数据筛挤在同一行 -->
    <div v-if="moreOpen" class="more-bar">
      <button class="btn btn-sm btn-ghost" :disabled="loading" @click="load">刷新</button>
      <RouterLink class="btn btn-sm btn-ghost" to="/builtin">内置模型</RouterLink>
      <button class="btn btn-sm btn-ghost" @click="openBench">智力测评</button>
      <button class="btn btn-sm btn-ghost" @click="openAggregate">多模态自动聚合</button>
      <button
        class="btn btn-sm btn-ghost"
        @click="openWBAgg"
        title="选 WorkBuddy 渠道 × 上游模型，聚合成一个对外模型；新渠道授权成功后会自动接入"
      >
        WB 聚合建模
      </button>
      <button class="btn btn-sm btn-ghost" @click="openProfile">上游画像</button>
      <RouterLink class="btn btn-sm btn-ghost" to="/catalog">去模型库聚合</RouterLink>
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
        <Select v-model.number="providerFilter" style="width: 190px" aria-label="按绑定渠道筛选模型">
          <option :value="0">全部上游（{{ models.length }}）</option>
          <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
        </Select>
        <div class="view-toggle" role="group" aria-label="视图切换">
          <button type="button" :class="{ active: viewMode === 'block' }" @click="viewMode = 'block'" title="卡片 / 块布局">
            <span class="vt-ico">▦</span> 卡片
          </button>
          <button type="button" :class="{ active: viewMode === 'list' }" @click="viewMode = 'list'" title="列表布局">
            <span class="vt-ico">☰</span> 列表
          </button>
        </div>
      </div>
      <span class="muted" style="font-size: 13px">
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
                <button class="btn btn-sm btn-text" title="查看模型状态与智能优选排序" @click="openStatus(m)">状态</button>
                <button
                  class="btn btn-sm btn-text"
                  :disabled="testResults[m.name]?.state === 'running'"
                  :title="testTip(m)"
                  @click="testModel(m)"
                >
                  {{ testResults[m.name]?.state === 'running' ? '测试中…' : '测试' }}
                </button>
                <button class="btn btn-sm btn-text" @click="openEdit(m)">编辑</button>
                <button class="btn btn-sm btn-text danger" @click="remove(m)">删除</button>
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
            <button class="btn btn-sm btn-text" title="查看模型状态与智能优选排序" @click="openStatus(m)">状态</button>
            <button class="btn btn-sm btn-text" :disabled="testResults[m.name]?.state === 'running'" :title="testTip(m)" @click="testModel(m)">
              {{ testResults[m.name]?.state === 'running' ? '测…' : '测试' }}
            </button>
            <button class="btn btn-sm btn-text" @click="openEdit(m)">编辑</button>
            <button class="btn btn-sm btn-text danger" @click="remove(m)">删除</button>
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
      :title="form.id ? `编辑模型 · ${form.name || '未命名'}` : '新建模型'"
      subtitle="填名字、接渠道，两件事就能调用。其余选项按需展开。"
      @close="editing = false"
    >
      <div class="ef-split">
        <!-- ============ 左栏（窄）：只放名字与渠道 ============ -->
        <div class="ef-left">
          <div class="ef-col-h">基础</div>
          <!-- 身份：一眼填完的必填项 -->
          <div class="ef-core">
            <div class="field ef-core-name">
              <label>对外模型名 <span class="muted" style="font-weight: 400; font-size: 11px">必填</span></label>
              <input
                ref="nameEl"
                v-model="form.name"
                class="input code ef-name-input"
                placeholder="gpt-4o-mini"
              />
              <div class="hint">客户端请求里填的 model 名。</div>
            </div>
            <div class="grid cols-2" style="gap: 0 10px">
              <div class="field">
                <label>能力</label>
                <Select v-model="form.capability" aria-label="能力">
                  <option v-for="c in capabilities" :key="c.value" :value="c.value">{{ c.label }}</option>
                </Select>
              </div>
              <div class="field">
                <label>状态</label>
                <label class="switch" style="height: 34px">
                  <input v-model="form.enabled" type="checkbox" />
                  <span class="track" />
                  <span>{{ form.enabled ? '已启用' : '已停用' }}</span>
                </label>
              </div>
            </div>
            <div class="field ef-remark">
              <input v-model="form.remark" class="input" placeholder="备注（可选）" />
            </div>
          </div>

          <!-- 渠道：必经路径，直接可见，不折叠 -->
          <div ref="upstreamEl" class="ef-sec">
            <div class="ef-sec-h">
              <span>上游渠道</span>
              <span class="grow" />
              <button class="btn btn-sm btn-ghost" @click="addInput">+ 添加</button>
            </div>
        <div v-if="!form.inputs.length" class="dlg-empty" style="padding: 22px">
          <div class="big">还没有绑定任何渠道</div>
          <div class="desc">至少接一个上游，这个模型才能响应调用。</div>
          <button class="btn btn-primary btn-sm" @click="addInput">+ 添加第一个上游</button>
        </div>
        <div v-for="(inp, i) in form.inputs" :key="i" class="ef-up-row">
          <span class="ef-up-idx">{{ i + 1 }}</span>
          <div class="ef-up-main">
            <Select
              v-model.number="inp.provider_id"
              aria-label="上游渠道"
              style="width: 100%"
              @change="onProviderChange(inp)"
            >
              <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }}</option>
            </Select>
            <Select
              v-model="inp.upstream_name"
              :options="upstreamOptions(inp.provider_id)"
              creatable
              aria-label="上游模型名"
              placeholder="上游模型名"
              empty-text="该渠道目录为空，直接输入模型名即可"
              style="width: 100%; margin-top: 6px"
            />
            <div class="ef-up-tools">
              <input
                v-model.number="inp.weight"
                type="number"
                step="0.1"
                min="0.1"
                max="10"
                class="input"
                style="width: 76px; flex: none"
                placeholder="权重"
                aria-label="智能调度权重"
                title="智能调度权重：智能优选里有效延迟=均延迟÷权重。>1 更容易被选中，<1 是惩罚；留空=1 不干预。不影响主备顺序。"
              />
              <span class="grow" />
              <button
                class="btn btn-sm btn-ghost"
                :disabled="i === 0"
                aria-label="上移"
                title="上移（越靠前越先被尝试）"
                @click="moveInput(i, -1)"
              >↑</button>
              <button
                class="btn btn-sm btn-ghost"
                :disabled="i === form.inputs.length - 1"
                aria-label="下移"
                title="下移"
                @click="moveInput(i, 1)"
              >↓</button>
              <button
                class="btn btn-sm btn-ghost"
                style="color: var(--danger)"
                aria-label="移除"
                title="移除该上游"
                @click="form.inputs.splice(i, 1)"
              >✕</button>
            </div>
            <div class="ef-up-mod">
              <span class="hint" style="flex: none">模态</span>
              <span
                v-for="mo in MODALITY_OPTIONS"
                :key="mo.value"
                class="modality-chip"
                :class="{ active: inp.input_modalities?.includes(mo.value) }"
                @click="toggleInputModality(inp, mo.value)"
              >{{ mo.label }}</span>
            </div>
          </div>
        </div>
        <div v-if="form.inputs.length" class="ef-left-note">
          排在前面的先被尝试。声明模态可把纯文本与多模态上游聚合成一个对外模型。
        </div>
      </div>
        </div>

        <!-- ============ 右栏（宽）：进阶配置 ============ -->
        <div class="ef-right">
          <div class="ef-col-h">
            进阶配置
            <span class="ef-col-sub">不配也能用，按需展开</span>
          </div>

          <!-- 进阶：默认收起，摘要行显示当前状态 -->
          <div class="ef-fold">
            <button type="button" :class="folded('route')" @click="folds.route = !folds.route">
              <span class="ef-chev">›</span>
              <span>路由与调度</span>
              <span class="ef-fold-sum">{{ routeFoldSummary }}</span>
            </button>
            <div v-show="folds.route" class="ef-fold-body">
              <div class="grid" :class="form.capability === 'image' ? 'cols-3' : 'cols-2'" style="gap: 0 14px">
                <div class="field">
                  <label>自动切换策略</label>
                  <Select v-model="form.route_strategy" aria-label="自动切换策略" :disabled="form.inputs.length < 2">
                    <option value="failover">主备（按顺序，失败切换）</option>
                    <option value="round_robin">轮询（依次轮流使用）</option>
                    <option value="random">随机</option>
                  </Select>
                </div>
                <div class="field">
                  <label>渠道重试上限（0=跟随全局）</label>
                  <input
                    v-model="form.failover_max_providers"
                    class="input"
                    type="number"
                    min="0"
                    max="200"
                    placeholder="0（不限）"
                  />
                  <div class="hint">上游报错时最多换多少个渠道；全部试完才汇总报错。留空跟随全局设置。</div>
                </div>
                <div class="field">
                  <label>档位（供 auto 挑选）</label>
                  <Select v-model="form.tier" aria-label="档位">
                    <option v-for="t in tierOptions" :key="t.value" :value="t.value">{{ t.label }}</option>
                  </Select>
                </div>
                <div v-if="form.capability === 'image'" class="field">
                  <label>图片请求模式</label>
                  <Select v-model="form.image_mode" aria-label="图片请求模式">
                    <option value="">标准（参数放顶层）</option>
                    <option value="extra_body">extra_body（Agnes 等）</option>
                  </Select>
                </div>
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
                  留空时依次回退到模型库探测值、按模型名推断。
                  <template v-if="currentContext > 0">当前生效约 {{ currentContext.toLocaleString() }} tokens。</template>
                  <template v-else>当前无法确定，将不做长度校验。</template>
                </div>
              </div>
            </div>
          </div>

          <div class="ef-fold">
            <button type="button" :class="folded('reasoning')" @click="folds.reasoning = !folds.reasoning">
              <span class="ef-chev">›</span>
              <span>思考等级</span>
              <span class="ef-fold-sum">{{ reasoningFoldSummary }}</span>
            </button>
            <div v-show="folds.reasoning" class="ef-fold-body">
              <div class="field">
                <label>识别方式</label>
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
                    显式声明不支持思考：对外不返回 reasoning 字段。
                  </template>
                  <template v-else>只暴露下面勾选的档位，客户端传其它档位会收敛到最接近的一档。</template>
                </div>
              </div>
              <template v-if="form.reasoningMode !== 'off'">
                <div class="field">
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
                  <Select v-model="form.reasoningDefault" aria-label="默认思维档位">
                    <option value="">不指定（用识别出的默认档）</option>
                    <option v-for="lv in defaultLevelOptions" :key="lv.id" :value="lv.id">{{ lv.label }}</option>
                  </Select>
                </div>
                <template v-if="form.reasoningMode === 'manual'">
                  <div class="field">
                    <label>思考开关</label>
                    <label class="rsn-chip" :class="{ on: form.reasoningAlwaysOn }" style="width: fit-content">
                      <input v-model="form.reasoningAlwaysOn" type="checkbox" class="row-check" />
                      <span>思考恒开（关不掉）</span>
                    </label>
                  </div>
                  <div class="field">
                    <label>上游方言（一般不用改）</label>
                    <Select v-model="form.reasoningDialect" aria-label="上游方言">
                      <option value="">按渠道类型自动决定</option>
                      <option v-for="d in reasoningDialects" :key="d.value" :value="d.value">{{ d.label }}</option>
                    </Select>
                  </div>
                </template>
              </template>
            </div>
          </div>

          <div class="ef-fold">
            <button type="button" :class="folded('limits')" @click="folds.limits = !folds.limits">
              <span class="ef-chev">›</span>
              <span>系统提示 · 默认参数 · 限速计费</span>
              <span class="ef-fold-sum">{{ limitsFoldSummary }}</span>
            </button>
            <div v-show="folds.limits" class="ef-fold-body">
              <div class="field">
                <label>系统提示（可选）</label>
                <textarea v-model="form.system_prompt" class="textarea" rows="2" placeholder="会自动加在对话最前面" />
              </div>
              <div class="field">
                <label>默认参数（JSON）</label>
                <textarea
                  ref="defaultsEl"
                  v-model="form.defaultsText"
                  class="textarea code"
                  rows="3"
                  placeholder='{"temperature": 0.7}'
                />
              </div>
              <div class="dlg-h">限速与计费（可选）</div>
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
                <div class="field">
                  <label>缓存命中单价（每 1K token）</label>
                  <input v-model="form.price_cache_read" class="input" type="number" min="0" step="0.0001" placeholder="0 = 不计这部分" />
                </div>
                <div class="field" style="margin-bottom: 0">
                  <label>图片单价（每张）</label>
                  <input v-model="form.price_image" class="input" type="number" min="0" step="0.0001" placeholder="0 = 不计费" />
                </div>
              </div>
            </div>
          </div>

          <!-- 请求模板：只在这一步真的需要时出现 -->
          <div v-if="hasTemplates" class="ef-fold">
            <button type="button" :class="folded('template')" @click="folds.template = !folds.template">
              <span class="ef-chev">›</span>
              <span>请求模板</span>
              <span class="ef-fold-sum">自定义渠道 · 视频</span>
            </button>
            <div v-show="folds.template" class="ef-fold-body">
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
            </div>
          </div>
        </div>
      </div>

      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">
            {{ form.inputs.length }} 个上游 · {{ form.enabled ? '已启用' : '已停用' }}
          </span>
          <div class="dlg-acts">
            <button class="btn" @click="editing = false">取消</button>
            <button class="btn btn-primary" :disabled="saving" @click="save">
              {{ saving ? '保存中…' : '保存' }}
            </button>
          </div>
        </div>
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
      <div class="kpi-strip">
        <span class="kpi-chip">待测 <b>{{ benchModels.filter((m) => !m.config?.intelligence).length }}</b> 个</span>
        <span class="kpi-chip">已测 <b>{{ benchModels.filter((m) => m.config?.intelligence).length }}</b> 个</span>
        <span class="kpi-chip">平均分 <b>{{ benchAvgScore }}</b></span>
      </div>

      <div class="row" style="margin-bottom: 10px">
        <button
          class="btn btn-primary btn-sm"
          :class="{ 'is-loading': benchBusy === '__all__' }"
          :disabled="!!benchBusy || !benchModels.length"
          @click="runBenchAll"
        >
          {{ benchBusy === '__all__' ? '测评中…' : `全部测评（${benchModels.length} 个）` }}
        </button>
        <span class="dlg-note">逐个串行执行，耗时取决于各模型的响应速度</span>
      </div>

      <div
        v-for="m in benchModels"
        :key="m.id"
        class="pick-card"
        style="cursor: default"
      >
        <div style="flex: 1; min-width: 0">
          <div class="row" style="gap: 8px">
            <span class="mono" style="font-weight: 600">{{ m.name }}</span>
            <span class="badge">{{ tierLabel(m) }}</span>
          </div>
          <div v-if="benchErr[m.name]" class="hint err" style="margin-top: 4px">{{ benchErr[m.name] }}</div>
        </div>
        <div class="row" style="gap: 8px; flex: none; align-items: center">
          <div v-if="m.config?.intelligence" class="bench-score" :title="`${m.config.intelligence} 分`">
            <i :style="{ width: Math.min(100, m.config.intelligence) + '%' }" />
          </div>
          <span v-if="m.config?.intelligence" class="badge" :class="benchScoreClass(m.config.intelligence)">
            {{ m.config.intelligence }} 分
          </span>
          <span v-else class="badge">未测评</span>
          <button
            class="btn btn-sm"
            :class="{ 'is-loading': benchBusy === m.name }"
            :disabled="!!benchBusy"
            @click="runBench(m.name)"
          >
            {{ benchBusy === m.name ? '测评中…' : m.config?.intelligence ? '重测' : '测评' }}
          </button>
        </div>
      </div>

      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">测评会真实调用：每个模型作答 3 次 + 主模型评分 3 次，注意免费额度消耗。</span>
          <div class="dlg-acts">
            <button class="btn" @click="benchOpen = false">关闭</button>
          </div>
        </div>
      </template>
    </Modal>

    <Modal v-if="aggOpen" wide title="多模态自动聚合" subtitle="扫描模型库里的视觉上游，自动生成聚合配置计划。" @close="aggOpen = false">
      <div v-if="aggLoading" class="dlg-empty">
        <div class="big">正在扫描模型库…</div>
        <div class="desc">按模态标注找出视觉上游，再比对现有模型的声明，通常几秒内完成。</div>
      </div>
      <template v-else>
        <div v-if="!aggPlan?.declares.length && !aggPlan?.creates.length" class="dlg-empty">
          <div class="big">没有可自动聚合的内容</div>
          <div class="desc">模型库里的视觉上游都已被引用，或还没有探测到带模态信息的视觉模型。先去「渠道」页探测、或到「模型库」确认模态标注。</div>
        </div>

        <template v-else>
          <div v-if="aggPlan?.declares.length" class="field">
            <div class="dlg-h">
              补声明模态
              <span class="cnt">{{ aggPlan.declares.length }}</span>
            </div>
            <div class="hint" style="margin-bottom: 8px">这些模型的上游在模型库里标注了图片输入，但模型配置没声明、名字也推断不出来，补上后带图请求才能路由过去。</div>
            <label v-for="d in aggPlan.declares" :key="d.key" class="pick-card" :class="{ selected: aggSelDeclares[d.key] }">
              <input v-model="aggSelDeclares[d.key]" type="checkbox" style="margin-top: 3px" />
              <span>
                <span class="mono" style="font-weight: 600">{{ d.model_name }}</span>
                <span class="badge brand" style="margin-left: 8px">声明 {{ modalityText(d.modalities) }}</span>
                <div class="muted" style="font-size: 13px; margin-top: 2px">
                  上游：<span class="mono">{{ d.provider_name }} · {{ d.upstream_name }}</span>
                </div>
              </span>
            </label>
          </div>

          <div v-if="aggPlan?.creates.length" class="field">
            <div class="dlg-h">
              新建聚合模型
              <span class="cnt">{{ aggPlan.creates.length }}</span>
            </div>
            <div class="hint" style="margin-bottom: 8px">视觉上游还没被任何模型使用。新建后：纯文本请求走同渠道纯文本上游（更省更快），带图请求自动路由到视觉主上游。</div>
            <label v-for="c in aggPlan.creates" :key="c.key" class="pick-card" :class="{ selected: aggSelCreates[c.key] }">
              <input v-model="aggSelCreates[c.key]" type="checkbox" style="margin-top: 3px" />
              <span>
                <span class="mono" style="font-weight: 600">{{ c.name }}</span>
                <span class="badge warn" style="margin-left: 8px">视觉主上游</span>
                <div class="muted" style="font-size: 13px; margin-top: 2px">
                  {{ c.provider_name }} · <span class="mono">{{ c.upstream_name }}</span>（{{ modalityText(c.modalities) }}）
                </div>
                <div v-if="c.failovers.length" class="muted" style="font-size: 13px">
                  纯文本故障转移：<span class="mono">{{ c.failovers.join(', ') }}</span>
                </div>
              </span>
            </label>
          </div>
        </template>
      </template>
      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">已选 {{ aggSelCount }} 项 · 只改这里列出的内容，不动其它配置</span>
          <div class="dlg-acts">
            <button class="btn" @click="aggOpen = false">取消</button>
            <button
              class="btn btn-primary"
              :disabled="aggLoading || aggApplying || !aggSelCount"
              @click="applyAggregate"
            >
              {{ aggApplying ? '应用中…' : '应用勾选项' }}
            </button>
          </div>
        </div>
      </template>
    </Modal>

    <Modal
      v-if="profileOpen"
      wide
      title="上游画像"
      subtitle="每次真实调用的滚动累计。连续失败 ≥3 次的上游会被路由自动降权（排到尝试队列尾部），重启不丢。"
      @close="profileOpen = false"
    >
      <div v-if="profileLoading" class="dlg-empty">
        <div class="big">加载中…</div>
      </div>
      <div v-else-if="!profileList.length" class="dlg-empty">
        <div class="big">还没有画像数据</div>
        <div class="desc">发起一次真实调用后这里会开始积累。跑得越久画像越准，路由越懂得避开常挂的上游。</div>
      </div>
      <template v-else>
        <div class="kpi-strip">
          <span class="kpi-chip">正常 <b>{{ profileCounts.ok }}</b></span>
          <span class="kpi-chip">观察（最近失败） <b>{{ profileCounts.warn }}</b></span>
          <span class="kpi-chip">异常（连续失败） <b>{{ profileCounts.bad }}</b></span>
          <span v-if="profileCounts.fresh" class="kpi-chip">新上游 <b>{{ profileCounts.fresh }}</b></span>
        </div>
        <div class="table-wrap">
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
                  <div class="muted" style="font-size: 11px">{{ s.provider_name || '渠道 #' + s.provider_id }}</div>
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
      </template>
      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">共 {{ profileList.length }} 个上游 · 数据随调用实时累计</span>
          <div class="dlg-acts">
            <button class="btn btn-sm" :disabled="profileLoading" @click="openProfile">刷新</button>
            <button class="btn" @click="profileOpen = false">关闭</button>
          </div>
        </div>
      </template>
    </Modal>

    <!-- 一键聚合：识别模型名 → 匹配同族上游 → 生成对外模型，不消耗 token -->
    <Modal
      v-if="quickOpen"
      wide
      title="一键聚合"
      subtitle="直接读模型库：同名模型自动归到一组，一组就是一个对外模型，组内每条记录是一条已匹配的上游。勾选后一键生成。"
      @close="quickOpen = false"
    >
      <div v-if="quickBuilding" class="dlg-empty">
        <div class="big">正在识别模型库…</div>
        <div class="desc">按归一化模型名自动分组，同名模型在不同渠道的写法会收敛成一组。</div>
      </div>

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
          <span class="muted" style="font-size: 13px">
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

      <div v-else class="dlg-empty">
        <div class="big">模型库里还没有可用候选</div>
        <div class="desc">先在「渠道」页探测并导入模型，或给 WorkBuddy 渠道完成授权后点「拉取模型」。</div>
        <div class="empty-cta">
          <RouterLink class="btn btn-sm" to="/providers">去渠道页</RouterLink>
        </div>
      </div>

      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">对外模型名取该组里最干净的写法，上游名一律保留原始 id（调用要原样传给上游）</span>
          <div class="dlg-acts">
            <button class="btn" @click="quickOpen = false">关闭</button>
            <button class="btn btn-primary" :disabled="quickBuilding || !quickModel.total" @click="applyQuick">
              {{ quickBuilding ? '生成中…' : `一键生成（${quickModel.total}）` }}
            </button>
          </div>
        </div>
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
      <div v-if="wbAggLoading" class="dlg-empty">
        <div class="big">正在读取渠道与模型库…</div>
      </div>

      <template v-else>
        <div class="dlg-h">
          对外模型名
          <span class="grow" />
        </div>
        <div class="card" style="padding: 12px; margin-bottom: 4px">
          <input v-model="wbAggName" class="input code" style="font-size: 15px; font-weight: 600" placeholder="例如 HY4" @change="previewWBAgg" />
          <div class="muted" style="font-size: 13px; margin-top: 6px">
            同名模型已存在时只追加缺失的上游，原有模型、渠道、配置全部保留。
          </div>
        </div>

        <div class="row" style="gap: 12px; align-items: flex-start; flex-wrap: wrap">
          <div style="flex: 1; min-width: 260px">
            <div class="dlg-h">
              WorkBuddy 渠道
              <span class="cnt">{{ wbAggProviders.length }} / {{ wbAggOptions.providers.length }}</span>
              <span class="grow" />
              <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllProviders(true)">全选</button>
              <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllProviders(false)">清空</button>
            </div>
            <div style="max-height: 280px; overflow: auto">
              <label
                v-for="p in wbAggOptions.providers"
                :key="p.id"
                class="pick-card"
                :class="{ selected: wbAggProviders.includes(p.id) }"
              >
                <input v-model="wbAggProviders" type="checkbox" class="row-check" :value="p.id" style="margin-top: 3px" @change="previewWBAgg" />
                <span class="mono" style="flex: 1">{{ p.name }}</span>
                <span class="badge" :class="p.authorized ? 'ok' : ''">{{ p.authorized ? '已授权' : '未授权' }}</span>
                <span v-if="!p.enabled" class="badge">停用</span>
              </label>
              <div v-if="!wbAggOptions.providers.length" class="dlg-empty" style="padding: 20px">
                <div class="desc" style="margin-bottom: 0">还没有 WorkBuddy 渠道</div>
              </div>
            </div>
          </div>

          <div style="flex: 1; min-width: 260px">
            <div class="dlg-h">
              上游模型
              <span class="cnt">{{ wbAggModels.length }} / {{ wbAggOptions.models.length }}</span>
              <span class="grow" />
              <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllModels(true)">全选</button>
              <button class="btn btn-sm btn-ghost" @click="toggleWBAggAllModels(false)">清空</button>
            </div>
            <div style="max-height: 280px; overflow: auto">
              <label
                v-for="mo in wbAggOptions.models"
                :key="mo.model_id"
                class="pick-card"
                :class="{ selected: wbAggModels.includes(mo.model_id) }"
              >
                <input v-model="wbAggModels" type="checkbox" class="row-check" :value="mo.model_id" style="margin-top: 3px" @change="previewWBAgg" />
                <span class="mono" style="flex: 1">{{ mo.model_id }}</span>
                <span class="badge">{{ mo.providers }} 渠道</span>
              </label>
              <div v-if="!wbAggOptions.models.length" class="dlg-empty" style="padding: 20px">
                <div class="desc" style="margin-bottom: 0">模型库为空：先给 WorkBuddy 渠道完成授权并拉取模型</div>
              </div>
            </div>
          </div>
        </div>

        <div class="dlg-h">预览</div>
        <div class="card" style="padding: 12px">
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
        <div class="dlg-foot">
          <span class="dlg-note">组合上限 1000 条；上游模型名按原样传给上游</span>
          <div class="dlg-acts">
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
          </div>
        </div>
      </template>
    </Modal>

    <!-- 模型状态面板：干跑调度管线，展示模型状态 + 智能优选排序 + 各目标画像 -->
    <Modal
      v-if="statusOpen"
      wide
      :title="`模型状态 · ${statusModel?.name || ''}`"
      subtitle="干跑真实调度管线：可用性过滤 → 策略排序 → WB 余额加权 → 再平衡 → 画像降权 → 两级熔断过滤。会话亲和与轮询游标随请求动态变化，此处为当次预演结果。"
      @close="statusOpen = false"
    >
      <div v-if="statusLoading" class="dlg-empty">
        <div class="big">正在预演调度…</div>
        <div class="desc">干跑一遍真实选路管线，不消耗 token。</div>
      </div>
      <div v-else-if="statusErr" class="dlg-empty">
        <div class="big">加载失败</div>
        <div class="desc">{{ statusErr }}</div>
      </div>
      <template v-else-if="statusRoute">
        <!-- 概要指标 -->
        <div class="ms-kpis">
          <div class="ms-kpi"><span class="ms-k">调度策略</span><span class="ms-v">{{ strategyText(statusRoute.strategy) }}</span></div>
          <div class="ms-kpi"><span class="ms-k">再平衡</span><span class="ms-v">{{ balanceText(statusRoute.balance_mode) }}</span></div>
          <div class="ms-kpi">
            <span class="ms-k">上游目标</span>
            <span class="ms-v">{{ statusRoute.targets.filter((t) => t.tried).length }} / {{ statusRoute.targets.length }} 接流量</span>
          </div>
          <div v-if="statusStats" class="ms-kpi">
            <span class="ms-k">7 天调用</span>
            <span class="ms-v">{{ statusStats.calls.toLocaleString() }} 次 · 失败 {{ statusStats.failed }}</span>
          </div>
          <div v-if="statusStats" class="ms-kpi">
            <span class="ms-k">7 天均延迟</span>
            <span class="ms-v">{{ latText(statusStats.avg_latency_ms) }}</span>
          </div>
          <div v-if="statusStats" class="ms-kpi">
            <span class="ms-k">7 天 tokens</span>
            <span class="ms-v">{{ statusStats.tokens.toLocaleString() }}</span>
          </div>
        </div>

        <div v-if="statusRoute.excluded_note" class="ms-note danger-text">
          {{ statusRoute.excluded_note }}
        </div>

        <!-- 智能优选排序结果 -->
        <div class="dlg-h">
          智能优选排序
          <span class="cnt">当前实际尝试顺序</span>
        </div>
        <div v-if="!statusRoute.targets.length" class="hint">没有可用目标：{{ statusRoute.excluded_note || '所有绑定渠道均不可用' }}</div>
        <div v-else class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th style="width: 56px">顺序</th>
                <th>渠道 · 上游模型</th>
                <th>状态</th>
                <th class="num">绑定序</th>
                <th class="num">成功 / 失败</th>
                <th class="num">成功率</th>
                <th class="num">均延迟</th>
                <th>最近错误</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in statusRoute.targets" :key="t.provider_id + '::' + t.upstream_name" :class="{ 'is-off': !t.tried }">
                <td>
                  <span class="badge" :class="t.tried ? (t.final_rank === 1 ? 'brand' : '') : 'danger'">
                    {{ t.tried ? '#' + t.final_rank : '剔除' }}
                  </span>
                </td>
                <td>
                  <div class="row" style="gap: 6px; align-items: center">
                    <span class="mono clamp-1">{{ t.upstream_name }}</span>
                    <span v-if="t.provider_kind === 'workbuddy'" class="badge brand" style="font-weight: 400">WB</span>
                    <span
                      v-if="t.weight && t.weight !== 1"
                      class="badge"
                      :class="t.weight > 1 ? 'ok' : 'warn'"
                      :title="`手动调度权重 ×${t.weight}：智能优选里有效延迟=均延迟÷权重`"
                    >
                      ×{{ t.weight }}
                    </span>
                  </div>
                  <div class="muted" style="font-size: 11px">{{ t.provider_name || '渠道 #' + t.provider_id }}</div>
                </td>
                <td>
                  <div class="row" style="gap: 4px; flex-wrap: wrap">
                    <span v-if="t.tried && t.final_rank === 1" class="badge ok"><span class="dot" />首选</span>
                    <span v-if="t.demoted" class="badge warn" title="连续失败 ≥3 次且近 10 分钟仍在失败：排到队尾但不剔除">画像降权</span>
                    <span v-if="t.sunk" class="badge warn" title="WorkBuddy 余额耗尽：沉底兜底">余额沉底</span>
                    <span v-if="t.wb_credit !== undefined" class="badge" :class="t.wb_credit > 0 ? 'brand' : 'danger'" title="WorkBuddy 剩余积分">
                      余额 {{ t.wb_credit }}
                    </span>
                    <span v-if="t.consec_fails > 0" class="badge warn">连败 {{ t.consec_fails }}</span>
                  </div>
                  <div v-if="t.blocked" class="hint err">{{ t.blocked }}</div>
                </td>
                <td class="num muted">{{ t.config_rank }}</td>
                <td class="num nowrap">
                  <span style="color: var(--ok)">{{ t.ok_count }}</span>
                  <span class="muted"> / </span>
                  <span :style="t.fail_count ? 'color: var(--danger)' : ''">{{ t.fail_count }}</span>
                </td>
                <td class="num nowrap" :class="pctClass(t)">{{ pctText(t) }}</td>
                <td class="num muted nowrap">{{ latText(t.avg_latency_ms) }}</td>
                <td class="dim clamp-1" :title="t.last_error">{{ t.last_error || '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 被可用性过滤排除的绑定渠道 -->
        <template v-if="statusRoute.excluded?.length">
          <div class="dlg-h">
            被可用性过滤排除的绑定渠道
            <span class="cnt">{{ statusRoute.excluded.length }}</span>
          </div>
          <div class="row" style="gap: 6px; flex-wrap: wrap">
            <span
              v-for="x in statusRoute.excluded"
              :key="x.provider_id"
              class="badge danger"
              :title="x.reason"
            >
              {{ x.provider_name || '#' + x.provider_id }} · {{ x.reason }}
            </span>
          </div>
        </template>
      </template>
      <template #footer>
        <div class="dlg-foot">
          <span class="dlg-note">熔断 / 画像 / 余额实时变化，可刷新重看</span>
          <div class="dlg-acts">
            <button class="btn btn-sm" :disabled="statusLoading" @click="statusModel && openStatus(statusModel)">刷新</button>
            <button class="btn" @click="statusOpen = false">关闭</button>
          </div>
        </div>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
/* 二级工具条：低频入口收进来，一级只留「一键聚合 / 新建模型」两个动作。 */
.more-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  padding: 8px 10px;
  border: 1px solid var(--hairline);
  border-radius: var(--r);
  background: var(--surface-2);
}
</style>
