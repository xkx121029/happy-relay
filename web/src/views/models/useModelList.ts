// 模型页的加载 / 筛选 / 分页 / 视图偏好。
// 从原来的 views/Models.vue 抽出，页面只负责拼装。
import { computed, ref, watch } from 'vue'
import { api, type CatalogModel, type Model } from '../../api'
import { models, providers, toast } from '../../store'
import { PAGE_SIZE, VIEW_MODE_KEY } from './types'

export function useModelList() {
  const loading = ref(true)
  const catalog = ref<CatalogModel[]>([])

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
  const viewMode = ref<'block' | 'list'>('block')
  try {
    const saved = localStorage.getItem(VIEW_MODE_KEY)
    if (saved === 'block' || saved === 'list') viewMode.value = saved
  } catch {
    /* localStorage 不可用时忽略 */
  }
  watch(viewMode, (v) => {
    try {
      localStorage.setItem(VIEW_MODE_KEY, v)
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
  const page = ref(1)
  const pageCount = computed(() => Math.max(1, Math.ceil(shownModels.value.length / PAGE_SIZE)))
  const pagedModels = computed(() =>
    shownModels.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE),
  )
  watch([usableFilter, providerFilter], () => {
    page.value = 1
  })

  function catalogOf(providerID: number): CatalogModel[] {
    return catalog.value.filter((c) => c.provider_id === providerID && c.enabled)
  }

  return {
    loading,
    catalog,
    load,
    usableFilter,
    usableCount,
    providerFilter,
    modelProviderIDs,
    viewMode,
    shownModels,
    page,
    pageCount,
    pagedModels,
    catalogOf,
  }
}
