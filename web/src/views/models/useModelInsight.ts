// 三个「观察类」弹窗：上游健康画像、模型状态面板（干跑选路）、智力测评。
// 都是只读查询 + 局部写回，和编辑/聚合的状态机互不相干。
import { computed, ref } from 'vue'
import { api } from '../../api'
import type { Model, ModelStat, RoutePreview, RoutePreviewTarget, UpstreamStat } from '../../api'
import { models, state, toast } from '../../store'

export function useUpstreamProfile() {
  const profileOpen = ref(false)
  const profileLoading = ref(false)
  const profileList = ref<UpstreamStat[]>([])

  function healthClass(s: UpstreamStat): string {
    if (s.consec_fails >= 3) return 'danger'
    if (s.consec_fails > 0) return 'warn'
    if (s.ok_count > 0) return 'ok'
    return 'brand'
  }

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

  // 画像弹窗顶部的健康概览：正常 / 观察 / 异常 三个数。
  const profileCounts = computed(() => {
    let ok = 0,
      warn = 0,
      bad = 0,
      fresh = 0
    for (const s of profileList.value) {
      const c = healthClass(s)
      if (c === 'ok') ok++
      else if (c === 'warn') warn++
      else if (c === 'danger') bad++
      else fresh++
    }
    return { ok, warn, bad, fresh }
  })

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

  return {
    profileOpen,
    profileLoading,
    profileList,
    profileCounts,
    openProfile,
    rateText,
    rateClass,
    healthLabel,
    healthClass,
  }
}

export function useModelStatus() {
  const statusOpen = ref(false)
  const statusLoading = ref(false)
  const statusModel = ref<Model | null>(null)
  const statusRoute = ref<RoutePreview | null>(null)
  const statusStats = ref<ModelStat | null>(null)
  const statusErr = ref('')

  async function openStatus(m: Model) {
    statusModel.value = m
    statusOpen.value = true
    statusErr.value = ''
    statusLoading.value = true
    statusRoute.value = null
    statusStats.value = null
    try {
      const [route, rep] = await Promise.all([api.modelRoute(m.id), api.getStats(7).catch(() => null)])
      statusRoute.value = route
      statusStats.value = rep?.by_model.find((s) => s.model === m.name) || null
    } catch (e: any) {
      statusErr.value = e.message || '加载失败'
    } finally {
      statusLoading.value = false
    }
  }

  function balanceText(s: string): string {
    return (
      (
        { off: '关闭（按绑定顺序）', prefer_fast: '速度优先', prefer_healthy: '健康优先' } as Record<
          string,
          string
        >
      )[s] || s
    )
  }

  function pctText(t: RoutePreviewTarget): string {
    if (t.ok_count + t.fail_count === 0) return '—'
    return t.success_rate.toFixed(1) + '%'
  }

  function pctClass(t: RoutePreviewTarget): string {
    if (t.ok_count + t.fail_count === 0) return 'muted'
    if (t.success_rate >= 95) return '' // 默认正文色：健康
    if (t.success_rate >= 70) return 'warn-text'
    return 'err-text'
  }

  function latText(ms: number): string {
    return ms > 0 ? Math.round(ms) + ' ms' : '—'
  }

  return {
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
  }
}

export function useModelBench() {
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

  // 已测模型的平均分（四舍五入整数）；一个都没测过显示「—」。
  const benchAvgScore = computed(() => {
    const scores = benchModels.value
      .map((m) => m.config?.intelligence)
      .filter((n): n is number => typeof n === 'number')
    if (!scores.length) return '—'
    return Math.round(scores.reduce((a, b) => a + b, 0) / scores.length)
  })

  // 分数徽章配色：≥75 强力（ok）、≥45 标准（brand）、其余轻量（warn），与档位规则一致。
  function benchScoreClass(score: number): string {
    if (score >= 75) return 'ok'
    if (score >= 45) return 'brand'
    return 'warn'
  }

  function openBench() {
    if (!systemModel.value) {
      toast('请先在「设置 → 通用 → 系统级 AI 模型」里指定主模型，由它担任考官', 'error')
      return
    }
    benchErr.value = {}
    benchOpen.value = true
  }

  async function runBench(name: string, tierName: (t: string) => string) {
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

  async function runBenchAll(tierName: (t: string) => string) {
    if (!benchModels.value.length) return
    benchBusy.value = '__all__'
    try {
      for (const m of benchModels.value) {
        benchBusy.value = m.name
        await runBench(m.name, tierName)
      }
    } finally {
      benchBusy.value = ''
    }
  }

  return {
    benchOpen,
    benchBusy,
    benchErr,
    systemModel,
    benchModels,
    benchAvgScore,
    benchScoreClass,
    openBench,
    runBench,
    runBenchAll,
  }
}
