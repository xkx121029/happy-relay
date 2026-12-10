<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { api, type Overview, type StatsReport } from '../api'
import { capLabel, fmtNumber, fmtTime, relative } from '../utils'
import { prefs, toast } from '../store'
import WbCreditsCard from '../components/WbCreditsCard.vue'
import WbLifecycleCard from '../components/WbLifecycleCard.vue'
import ModelRankList, { type RankRow } from '../components/ModelRankList.vue'
import ModelTrendChart, { type TrendSeries } from '../components/ModelTrendChart.vue'

const router = useRouter()
const data = ref<Overview | null>(null)
const report = ref<StatsReport | null>(null)
const loading = ref(true)
const failed = ref(false)
const lastUpdated = ref('')

async function load(silent = false, full = true) {
  if (!silent) loading.value = true
  try {
    // 轻量刷新（自动刷新 tick）只拉概览 + 健康巡检两个轻接口；
    // 14 天用量聚合 getStats 与 providers 列表很重，只在 full 时拉，由定时器降频。
    const overviewP = api.getOverview()
    const healthP = api.healthHistory({ limit: 1 })
    let statsP: ReturnType<typeof api.getStats> | null = null
    let provsP: Promise<{ id: number; name: string; enabled: boolean }[]> | null = null
    if (full) {
      statsP = api.getStats(14)
      provsP = api.listProviders()
    }
    const [overview, health] = await Promise.all([overviewP, healthP])
    data.value = overview
    if (full && statsP && provsP) {
      const [stats, provs] = await Promise.all([statsP, provsP])
      report.value = stats
      providersCache.value = pros(provs)
    }
    buildUptime(providersCache.value, health.uptime || {})
    lastUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
    failed.value = false
  } catch (e: any) {
    // 自动刷新失败时保持安静，避免反复弹出提示。
    if (!silent) {
      failed.value = true
      toast(e.message || '概览加载失败', 'error')
    }
  } finally {
    if (!silent) loading.value = false
  }
}

// ---------- 渠道健康速览 ----------

interface UptimeRow {
  id: number
  name: string
  uptime: number // -1 表示没有巡检样本
  avg: number
  lastOk: boolean
  err: string
}

const uptimeRows = ref<UptimeRow[]>([])

/* ---------------- 调用概览：排行 + 折线 ---------------- */

// 排行数据直接复用 /api/stats 的 by_model（已按调用量倒序）。
const rankRows = computed<RankRow[]>(() =>
  (report.value?.by_model || []).map((m) => ({
    name: m.model,
    calls: m.calls,
    failed: m.failed,
    tokens: m.tokens,
    avgLatency: m.avg_latency_ms,
  })),
)

// 折线图有两种口径：调用次数 / Token。同一份数据两个视图，切换不重新请求。
const trendMetric = ref<'calls' | 'tokens'>('calls')

const trendLabels = computed(() => {
  const days = report.value?.days || 14
  const out: string[] = []
  for (let i = days - 1; i >= 0; i--) {
    const d = new Date()
    d.setDate(d.getDate() - i)
    out.push(`${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`)
  }
  return out
})

// 后端只返回有数据的天，这里按 labels 全量补齐（缺天记 0），
// 否则中间断一天折线就会把两天连成直线，看不出真实的空窗。
const trendSeries = computed<TrendSeries[]>(() => {
  const points = report.value?.model_daily || []
  if (!points.length) return []
  const days = report.value?.days || 14
  const dayKeys = trendLabels.value
  // 以日期起算点还原完整日期串（后端给的是 2006-01-02）。
  const start = new Date()
  start.setDate(start.getDate() - (days - 1))
  start.setHours(0, 0, 0, 0)

  const byModel = new Map<string, number[]>()
  for (const p of points) {
    if (!byModel.has(p.model)) byModel.set(p.model, Array.from({ length: days }, () => 0))
    const idx = dayKeys.indexOf(p.date.slice(5, 10))
    if (idx >= 0) {
      const arr = byModel.get(p.model)!
      arr[idx] = trendMetric.value === 'calls' ? p.calls : p.tokens
    }
  }
  // 总量大的排前面，配色顺序也就稳定（第一色永远是主力模型）。
  return [...byModel.entries()]
    .map(([name, values]) => ({ name, values }))
    .sort((a, b) => b.values.reduce((x, y) => x + y, 0) - a.values.reduce((x, y) => x + y, 0))
})

const trendHasData = computed(() => trendSeries.value.some((s) => s.values.some((v) => v > 0)))

function fmtTrend(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}K`
  return String(Math.round(n))
}

function pickModel(name: string) {
  router.push({ path: '/models' })
  toast(`已跳转到模型页，搜索「${name}」可查看配置`, 'info')
}

// 渠道列表刷新频率远低于调用数据：全量加载时缓存一次，轻量刷新（自动刷新 tick）直接复用，
// 避免每个 tick 都把整个 providers 列表再拉一遍。
const providersCache = ref<{ id: number; name: string }[]>([])

function pros(list: { id: number; name: string; enabled: boolean }[]) {
  return list.filter((p) => p.enabled)
}

function buildUptime(provs: { id: number; name: string }[], up: Record<string, any>) {
  uptimeRows.value = provs
    .map((p) => {
      const u = up[String(p.id)]
      return {
        id: p.id,
        name: p.name,
        uptime: u ? (u.uptime as number) : -1,
        avg: u ? Math.round(u.avg_latency_ms as number) : 0,
        lastOk: u ? (u.last_ok as boolean) : true,
        err: u?.last_error || '',
      }
    })
    // 有异常的渠道排前面，健康速览一眼看到的就是问题项。
    .sort((a, b) => {
      if (a.uptime < 0) return 1
      if (b.uptime < 0) return -1
      return a.uptime - b.uptime
    })
}

function uptimeClass(u: number): string {
  if (u < 0) return 'mute'
  if (u >= 95) return 'ok'
  if (u >= 70) return 'warn'
  return 'danger'
}

function uptimeText(u: number): string {
  return u < 0 ? '无数据' : `${u.toFixed(0)}%`
}

let refreshTimer: number | null = null
let refreshTick = 0

// scheduleRefresh 按设置里的间隔静默刷新，0 表示关闭。
// 轻量刷新每个 tick 都跑（概览+健康），但 14 天聚合统计约每 5 分钟才全量拉一次，
// 避免高频 tick 反复打重查询。
function scheduleRefresh() {
  if (refreshTimer !== null) window.clearInterval(refreshTimer)
  refreshTimer = null
  refreshTick = 0
  const sec = prefs.autoRefreshSec
  if (sec > 0) {
    const fullEvery = Math.max(1, Math.round(300 / sec))
    refreshTimer = window.setInterval(() => {
      refreshTick++
      load(true, refreshTick % fullEvery === 0)
    }, sec * 1000)
  }
}

onMounted(async () => {
  await load()
  scheduleRefresh()
})

onUnmounted(() => {
  if (refreshTimer !== null) window.clearInterval(refreshTimer)
})

const daily = computed(() => [...(data.value?.daily || [])].reverse())
const dailyMax = computed(() => Math.max(1, ...daily.value.map((d) => d.total)))

function barHeight(total: number): string {
  return Math.max(3, Math.round((total / dailyMax.value) * 100)) + '%'
}

// 失败段占整根柱子的比例：柱内底部叠红色，一眼看出哪天在抖。
function failPct(d: { total: number; failed: number }): string {
  if (!d.total || !d.failed) return '0%'
  return Math.min(100, Math.round((d.failed / d.total) * 100)) + '%'
}

const stats = computed(
  () =>
    data.value?.stats || {
      providers: 0,
      models: 0,
      keys: 0,
      skills: 0,
      today_calls: 0,
      total_calls: 0,
      success_rate: 100,
      avg_latency_ms: 0,
      prompt_tokens: 0,
      completion_tokens: 0,
      failed_calls: 0,
      today_tokens: 0,
      avg_daily_tokens: 0,
    },
)

function taskBadge(status: string) {
  if (status === 'succeeded') return 'ok'
  if (status === 'failed') return 'danger'
  return 'warn'
}

function taskLabel(status: string) {
  return { queued: '排队中', running: '生成中', succeeded: '已完成', failed: '失败' }[status] || status
}

// 成功率刻度环与文字状态共用同一判定：≥95 良好 / ≥70 波动 / 否则告警。
const rateColor = computed(() =>
  stats.value.success_rate >= 95
    ? 'var(--ok)'
    : stats.value.success_rate >= 70
      ? 'var(--warn)'
      : 'var(--danger)',
)
const rateLevel = computed(() =>
  stats.value.success_rate >= 95 ? '良好' : stats.value.success_rate >= 70 ? '波动' : '告警',
)
</script>

<template>
  <div>
    <!-- 页头 v2：标题 + 操作胶囊 -->
    <div class="page-head">
      <div>
        <h2>运行概览</h2>
        <p>中转站的整体调用情况与最近动态。</p>
      </div>
      <div class="row">
        <span v-if="lastUpdated && !loading" class="xr-timechip">
          更新于 {{ lastUpdated }}
        </span>
        <button class="btn btn-sm" :disabled="loading" @click="load()">刷新</button>
      </div>
    </div>

    <!-- 加载态：骨架屏 -->
    <template v-if="loading">
      <div class="xr-kpis" style="margin-bottom: 16px">
        <div v-for="i in 5" :key="i" class="xr-kpi">
          <div class="skeleton" style="width: 40px" />
          <div class="skeleton" style="width: 70px; height: 22px; margin-top: 10px" />
          <div class="skeleton" style="width: 56px; margin-top: 8px" />
        </div>
      </div>
      <div class="grid cols-2">
        <div class="card"><div class="skeleton" style="height: 150px" /></div>
        <div class="card"><div class="skeleton" style="height: 150px" /></div>
      </div>
    </template>

    <!-- 失败态 -->
    <div v-else-if="failed" class="card empty">
      <div class="big">概览加载失败</div>
      <div style="margin-bottom: 16px">无法连接服务端，请确认服务正在运行。</div>
      <button class="btn btn-primary btn-sm" @click="load()">重试</button>
    </div>

    <template v-else>
      <!-- KPI 指标条 v2：一行五格，首格主读数 + 成功率环 -->
      <div class="xr-kpis">
        <div class="xr-kpi xr-kpi-main">
          <div class="xr-kpi-top">
            <span class="xr-kpi-k">累计调用</span>
            <div
              class="gauge"
              :style="{ '--val': stats.success_rate, '--gc': rateColor }"
              :title="`成功率 ${stats.success_rate.toFixed(1)}%`"
            >
              <span class="gauge-val">{{ stats.success_rate.toFixed(1) }}%</span>
            </div>
          </div>
          <div class="xr-kpi-v">{{ fmtNumber(stats.total_calls) }}</div>
          <div class="xr-kpi-f">
            <span class="badge" :class="rateLevel === '良好' ? 'ok' : rateLevel === '波动' ? 'warn' : 'danger'">
              {{ rateLevel }}
            </span>
            失败 {{ fmtNumber(stats.failed_calls) }} 次
          </div>
        </div>
        <div class="xr-kpi">
          <span class="xr-kpi-k">今日调用</span>
          <div class="xr-kpi-v">{{ fmtNumber(stats.today_calls) }}</div>
          <div class="xr-kpi-f">共 {{ fmtNumber(stats.total_calls) }} 次累计</div>
        </div>
        <div class="xr-kpi">
          <span class="xr-kpi-k">Token 今日</span>
          <div class="xr-kpi-v">{{ fmtNumber(stats.today_tokens) }}</div>
          <div class="xr-kpi-f">日均 {{ fmtNumber(stats.avg_daily_tokens) }}</div>
        </div>
        <div class="xr-kpi">
          <span class="xr-kpi-k">Token 累计</span>
          <div class="xr-kpi-v">{{ fmtNumber(stats.prompt_tokens + stats.completion_tokens) }}</div>
          <div class="xr-kpi-f">输入+输出合计</div>
        </div>
        <div class="xr-kpi">
          <span class="xr-kpi-k">资源</span>
          <div class="xr-kpi-v">{{ stats.providers }}<span class="xr-kpi-unit">渠道</span></div>
          <div class="xr-kpi-f">{{ stats.models }} 模型 · {{ stats.keys }} 秘钥 · 均耗 {{ Math.round(stats.avg_latency_ms) }}ms</div>
        </div>
      </div>

      <!-- WorkBuddy 积分与生命周期（无账号时自动隐藏） -->
      <WbCreditsCard @changed="load(true)" />
      <WbLifecycleCard @changed="load(true)" />

      <!-- v2 版式：趋势 + 健康速览并列；任务 + 模型用量并列 -->
      <div class="xr-duo">
        <div class="card">
          <h3 class="card-title">近 14 天调用趋势</h3>
          <div v-if="daily.length" class="bars">
            <div v-for="(d, i) in daily" :key="d.date" class="bar-col">
              <div class="bar-track">
                <div
                  class="bar"
                  :class="{ 'has-fail': d.failed > 0, today: i === daily.length - 1 }"
                  :style="{ height: barHeight(d.total) }"
                  :title="`${d.date}：共 ${d.total} 次，失败 ${d.failed} 次`"
                >
                  <i v-if="d.failed > 0" class="bar-fail" :style="{ height: failPct(d) }" />
                </div>
              </div>
              <span class="bar-label" :class="{ 'bar-label-today': i === daily.length - 1 }">
                {{ d.date.slice(5) }}
              </span>
            </div>
          </div>
          <div v-else class="empty">
            <div class="big">暂无调用数据</div>
            <div>配置渠道与模型后，从调试台发起一次调用即可看到统计。</div>
            <div class="empty-cta">
              <RouterLink class="btn btn-sm btn-primary" to="/providers">添加渠道</RouterLink>
              <RouterLink class="btn btn-sm" to="/playground">去调试台</RouterLink>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="row" style="justify-content: space-between; margin-bottom: 16px">
            <h3 class="card-title" style="margin: 0">渠道健康</h3>
            <button class="btn btn-sm btn-ghost" @click="router.push('/providers')">渠道管理</button>
          </div>
          <div v-if="uptimeRows.length" class="uptime-grid">
            <button
              v-for="u in uptimeRows"
              :key="u.id"
              class="uptime-item"
              :title="u.err ? `最近错误：${u.err}` : u.avg ? `平均耗时 ${u.avg} ms` : u.name"
              @click="router.push('/providers')"
            >
              <span class="uptime-dot" :class="uptimeClass(u.uptime)" />
              <span class="uptime-name clamp-1">{{ u.name }}</span>
              <span class="uptime-pct" :class="uptimeClass(u.uptime)">{{ uptimeText(u.uptime) }}</span>
              <span v-if="u.uptime >= 0 && u.avg" class="uptime-avg nowrap">{{ u.avg }} ms</span>
            </button>
          </div>
          <div v-else class="empty"><div class="big">暂无巡检数据</div></div>
        </div>
      </div>

      <!-- WorkBuddy 积分总览 + 每日签到 -->
      <div class="xr-duo">
        <div class="card">
          <div class="row" style="justify-content: space-between; margin-bottom: 16px">
            <h3 class="card-title" style="margin: 0">最近视频任务</h3>
            <button class="btn btn-sm btn-ghost" @click="router.push('/tasks')">全部</button>
          </div>
          <div v-if="data?.recent_tasks?.length" class="xr-tasklist">
            <div v-for="t in data.recent_tasks" :key="t.id" class="xr-task">
              <div class="row" style="justify-content: space-between; gap: 8px">
                <span class="mono clamp-1">{{ t.model }}</span>
                <span class="badge" :class="taskBadge(t.status)">{{ taskLabel(t.status) }}</span>
              </div>
              <div class="progress" style="margin: 7px 0 5px">
                <i :style="{ width: t.progress + '%' }" />
              </div>
              <div class="row" style="justify-content: space-between; font-size: 11px">
                <span class="muted mono clamp-1">{{ t.id }}</span>
                <span class="muted nowrap">{{ relative(t.created_at) }}</span>
              </div>
            </div>
          </div>
          <div v-else class="empty">
            <div class="big">暂无视频任务</div>
            <div>通过 /v1/videos 或调试台提交后，这里会显示进度。</div>
          </div>
        </div>

        <div class="card">
          <h3 class="card-title">模型调用排行 · 近 14 天</h3>
          <ModelRankList :rows="rankRows" :limit="8" :on-click="pickModel" @pick="pickModel" />
        </div>
      </div>

      <!-- 各模型调用趋势：一张折线看清主力模型的使用节奏与异常日 -->
      <div class="card">
        <div class="row" style="justify-content: space-between; margin-bottom: 4px">
          <div>
            <h3 class="card-title" style="margin: 0">各模型调用趋势 · 近 14 天</h3>
            <p class="muted" style="margin: 3px 0 0; font-size: 11px">
              只画调用量最高的 8 个模型；悬停查看当日明细。
            </p>
          </div>
          <div class="seg" role="group" aria-label="趋势口径">
            <button
              type="button"
              class="seg-item"
              :class="{ active: trendMetric === 'calls' }"
              @click="trendMetric = 'calls'"
            >
              调用次数
            </button>
            <button
              type="button"
              class="seg-item"
              :class="{ active: trendMetric === 'tokens' }"
              @click="trendMetric = 'tokens'"
            >
              Token
            </button>
          </div>
        </div>
        <ModelTrendChart
          v-if="trendHasData"
          :labels="trendLabels"
          :series="trendSeries"
          :height="260"
          :format="fmtTrend"
        />
        <div v-else class="empty">
          <div class="big">近 14 天暂无调用</div>
          <div>发起调用后这里会出现各模型的逐日趋势。</div>
        </div>
      </div>

      <!-- 渠道用量 + 最近调用 -->
      <div class="xr-duo">
        <div class="card">
          <h3 class="card-title">渠道用量 · 近 14 天</h3>
          <div v-if="report?.by_provider?.length" class="table-wrap">
            <table class="table">
              <thead>
                <tr>
                  <th>渠道</th>
                  <th class="num">调用</th>
                  <th class="num">失败</th>
                  <th class="num">均耗</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="p in report.by_provider" :key="p.provider">
                  <td class="clamp-1">{{ p.provider }}</td>
                  <td class="num">{{ p.calls }}</td>
                  <td class="num" :style="p.failed ? 'color: var(--danger)' : ''">{{ p.failed }}</td>
                  <td class="num muted nowrap">{{ Math.round(p.avg_latency_ms) }} ms</td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-else class="empty"><div class="big">近 14 天暂无数据</div></div>
        </div>

        <div class="card">
          <div class="row" style="justify-content: space-between; margin-bottom: 16px">
            <h3 class="card-title" style="margin: 0">最近调用</h3>
            <button class="btn btn-sm btn-ghost" @click="router.push('/logs')">查看全部</button>
          </div>
          <div v-if="data?.recent_logs?.length" class="table-wrap">
            <table class="table">
              <thead>
                <tr>
                  <th>时间</th>
                  <th>能力</th>
                  <th>模型</th>
                  <th>渠道</th>
                  <th>状态</th>
                  <th class="num">耗时</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="l in data.recent_logs" :key="l.id">
                  <td class="nowrap muted">{{ fmtTime(l.created_at) }}</td>
                  <td><span class="badge brand">{{ capLabel(l.capability) }}</span></td>
                  <td class="mono clamp-1">{{ l.model }}</td>
                  <td class="dim clamp-1">{{ l.provider_name || '—' }}</td>
                  <td>
                    <span class="badge" :class="l.status >= 400 || l.error ? 'danger' : 'ok'">
                      {{ l.status >= 400 || l.error ? '失败' : '成功' }}
                    </span>
                  </td>
                  <td class="num muted nowrap">{{ l.latency_ms }} ms</td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-else class="empty">
            <div class="big">还没有调用记录</div>
            <div>从调试台发一条消息，或者用秘钥从客户端调用一次，这里就会记录下来。</div>
            <div class="empty-cta">
              <RouterLink class="btn btn-sm btn-primary" to="/playground">去调试台</RouterLink>
              <RouterLink class="btn btn-sm" to="/keys">创建访问秘钥</RouterLink>
            </div>
          </div>
        </div>
      </div>

      <!-- 底部浮条 -->
      <div class="floatbar">
        <div class="fb-item">
          <span class="fb-k">累计</span>
          <span class="fb-v">{{ fmtNumber(stats.total_calls) }}</span>
        </div>
        <div class="fb-sep" />
        <div class="fb-item">
          <span class="fb-k">今日</span>
          <span class="fb-v">{{ fmtNumber(stats.today_calls) }}</span>
        </div>
        <div class="fb-sep" />
        <div class="fb-item">
          <span class="fb-k">失败</span>
          <span class="fb-v" style="color: var(--danger)">{{ fmtNumber(stats.failed_calls) }}</span>
        </div>
        <div class="fb-sep" />
        <div class="fb-item">
          <span class="fb-k">成功率</span>
          <span class="fb-v" :style="{ color: rateColor }">{{ stats.success_rate.toFixed(1) }}%</span>
        </div>
        <div class="fb-spacer" />
        <span class="muted nowrap" style="font-size: 13px">更新于 {{ lastUpdated }}</span>
        <button class="btn btn-sm" :disabled="loading" @click="load()">刷新</button>
      </div>
    </template>
  </div>
</template>

<style scoped>
/* KPI 指标条 v2 */
.xr-kpis {
  display: grid;
  grid-template-columns: 1.6fr 1fr 1fr 1fr 1.2fr;
  gap: 12px;
  margin-bottom: 16px;
}
.xr-kpi {
  background: var(--bg-elev);
  border: 1px solid var(--hairline);
  border-radius: var(--r);
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}
.xr-kpi-main { border-color: var(--border); }
.xr-kpi-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.xr-kpi-k {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-mute);
  text-transform: uppercase;
  letter-spacing: .06em;
}
.xr-kpi-v {
  font-size: 28px;
  font-weight: 600;
  letter-spacing: -.02em;
  font-variant-numeric: tabular-nums;
  color: var(--text);
  line-height: 1.1;
}
.xr-kpi-unit { font-size: 13px; font-weight: 400; color: var(--text-mute); margin-left: 5px; }
.xr-kpi-f {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
  color: var(--text-mute);
}
.xr-timechip {
  font-size: 13px;
  color: var(--text-mute);
  padding: 4px 10px;
  border-radius: 99px;
  border: 1px solid var(--hairline);
  background: var(--surface-2);
  white-space: nowrap;
}

/* 双栏布局 v2 */
.xr-duo {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 14px;
  margin-bottom: 16px;
}
.xr-tasklist {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

@media (max-width: 1100px) {
  .xr-kpis { grid-template-columns: repeat(3, 1fr); }
  .xr-kpi-main { grid-column: span 3; }
  .xr-duo { grid-template-columns: 1fr; }
}
@media (max-width: 640px) {
  .xr-kpis { grid-template-columns: 1fr 1fr; }
  .xr-kpi-main { grid-column: span 2; }
}
</style>
