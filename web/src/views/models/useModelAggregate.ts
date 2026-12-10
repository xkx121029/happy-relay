// 三种「批量建模」入口：一键聚合（模型库同名归组）、多模态自动聚合、WB 渠道聚合。
// 三者形态相似（先出计划 → 勾选 → 应用），但来源与协议完全不同，所以各自独立状态机，
// 只共享同一个 onDone 回调（应用完都要刷新列表）。
import { computed, ref } from 'vue'
import { api } from '../../api'
import type {
  AggCreateItem,
  AggDeclareItem,
  CatalogModel,
  Model,
  Provider,
  WBAggOptions,
  WBAggPlan,
  WBAggResult,
} from '../../api'
import { toast } from '../../store'
import { capLabel } from '../../utils'
import { vendorByKey } from '../../vendor'
import { aggregateGroups, aggregatePayload, mergedInputs, type AggregateGroup } from '../../modelkit'

export function useQuickAggregate(ctx: {
  catalog: { value: CatalogModel[] }
  providers: { value: Provider[] }
  models: { value: Model[] }
  onDone: () => Promise<void> | void
}) {
  const quickOpen = ref(false)
  const quickBuilding = ref(false)
  const quickGroups = ref<AggregateGroup[]>([])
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
    return order
      .filter((k) => keys.includes(k))
      .map((k) => ({
        value: k,
        label: capLabel(k),
        count: quickGroups.value.filter((g) => g.capability === k).length,
      }))
  })

  function buildQuickGroups() {
    // 分组算法在 modelkit.ts（模型库页用同一套）；这里只管页面状态。
    quickGroups.value = aggregateGroups(ctx.catalog.value, ctx.providers.value, ctx.models.value)
    quickVendor.value = ''
    if (!quickCapOptions.value.some((o) => o.value === quickCap.value)) {
      quickCap.value = quickCapOptions.value[0]?.value || 'chat'
    }
  }

  async function openQuick() {
    quickOpen.value = true
    quickBuilding.value = true
    try {
      if (!ctx.catalog.value.length) ctx.catalog.value = await api.listCatalog()
      if (!ctx.providers.value.length) ctx.providers.value = await api.listProviders()
      buildQuickGroups()
    } catch (e: any) {
      toast(e.message || '读取模型库失败', 'error')
    } finally {
      quickBuilding.value = false
    }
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
          await api.saveModel({ ...g.existing, inputs: mergedInputs(g.existing, g) })
          merged++
        } else {
          await api.saveModel(aggregatePayload(g))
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
      await ctx.onDone()
    }
  }

  return {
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
    buildQuickGroups,
    toggleQuickAll,
    applyQuick,
  }
}

export function useMultimodalAggregate(onDone: () => Promise<void> | void) {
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
      await onDone()
    } catch (e: any) {
      toast(e.message || '应用失败', 'error')
    } finally {
      aggApplying.value = false
    }
  }

  return {
    aggOpen,
    aggLoading,
    aggApplying,
    aggPlan,
    aggSelDeclares,
    aggSelCreates,
    aggSelCount,
    openAggregate,
    applyAggregate,
  }
}

export function useWBAggregate(onDone: () => Promise<void> | void) {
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
  const wbCatalogRefreshing = ref(false)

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
      await onDone()
    } catch (e: any) {
      toast(e.message || '聚合建模失败', 'error')
    } finally {
      wbAggApplying.value = false
    }
  }

  function toggleWBAggAllProviders(on: boolean) {
    wbAggProviders.value = on ? wbAggOptions.value.providers.filter((p) => p.enabled).map((p) => p.id) : []
    previewWBAgg()
  }

  function toggleWBAggAllModels(on: boolean) {
    wbAggModels.value = on ? wbAggOptions.value.models.map((m) => m.model_id) : []
    previewWBAgg()
  }

  // 立即重拉官方目录，并让新上架的模型马上出现在候选里（保留已勾选的项）。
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

  return {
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
  }
}
