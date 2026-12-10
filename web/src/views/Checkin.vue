<script setup lang="ts">
// 签到中心：WorkBuddy / TRAE / 账号渠道三套签到体系的统一管理页。
//
// 三套签到原本各管各的（账号自动化页 / TRAE 页 / 账号渠道详情），
// 「今天哪些号没签上」要翻三个地方。这里做三件事：
//   1. 一张表看全：三类账号统一成同一行形状（状态 / 最近 / 累计 / 积分）；
//   2. 一键全签：只挑「今天还没签」的，前端并发 2 个排队，避免同时打上游；
//   3. 自动签到开关：单账号 + 全局总闸（后台 loop 会认这两个开关）。
//
// 真正的签到执行仍走各家已有的单签端点——它们会顺手清掉「无活动」标记、
// 写活动流水，在聚合层重写一遍只会制造第二套事实。
import { computed, onMounted, reactive, ref } from 'vue'
import { api, type CheckinItem, type CheckinOverview } from '../api'
import PresetLogo from '../components/PresetLogo.vue'
import { state, toast } from '../store'

const loading = ref(true)
const ov = ref<CheckinOverview | null>(null)
const busy = reactive<Record<number, boolean>>({})
const gateBusy = ref(false)

/** 批量签到进度：running 时按钮显示 done/total */
const batch = ref({ running: false, done: 0, total: 0, ok: 0, fail: 0 })

const items = computed(() => ov.value?.items || [])
const summary = computed(() => ov.value?.summary || {})
const autoOff = computed(() => !!ov.value?.auto_off)
const pendingCount = computed(() => items.value.filter((i) => i.status === 'pending').length)

/** 分组：三套体系各一栏，空的组不渲染 */
const groups = computed(() => {
  const all = items.value
  return [
    {
      key: 'workbuddy',
      label: 'WorkBuddy',
      desc: '多账号保活签到，签到拿额度',
      items: all.filter((i) => i.kind === 'workbuddy'),
    },
    {
      key: 'trae',
      label: 'TRAE',
      desc: '每日积分签到（普通 100 / 会员 200）',
      items: all.filter((i) => i.kind === 'trae'),
    },
    {
      key: 'account',
      label: '账号渠道',
      desc: '办公客户端账号授权渠道',
      items: all.filter((i) => i.kind === 'account' || i.kind === 'autoclaw'),
    },
  ].filter((g) => g.items.length)
})

/** 「不可签」合计：无活动 + 未登录 + 停用 + 无实现 */
const blockedCount = computed(() => {
  const s = summary.value
  return (s.off || 0) + (s.unlogged || 0) + (s.disabled || 0) + (s.unsupported || 0)
})

const presets = computed(() => state.meta?.provider_presets || [])
function platformName(it: CheckinItem): string {
  if (it.kind === 'workbuddy') return 'WorkBuddy'
  if (it.kind === 'trae') return 'TRAE'
  return presets.value.find((p) => p.id === it.platform)?.name || it.platform
}
function platformIcon(it: CheckinItem): string | undefined {
  return presets.value.find((p) => p.id === it.platform)?.icon
}

const STATUS_TEXT: Record<string, string> = {
  done: '今日已签',
  pending: '待签',
  off: '无签到活动',
  unlogged: '未登录',
  disabled: '已停用',
  unsupported: '不支持',
}
function statusCls(s: string): string {
  if (s === 'done') return 'ok'
  if (s === 'pending') return 'warn'
  if (s === 'unlogged') return 'danger'
  return 'mute'
}

/** 累计 / 积分列按类型取不同含义：账号渠道是累计签到积分，TRAE 给当前余额 */
function pointsText(it: CheckinItem): string {
  if (it.kind === 'trae') {
    return it.credits ? `余 ${it.credits.toLocaleString()}` : '—'
  }
  if (it.points) return `+${it.points.toLocaleString()}`
  return '—'
}

/** 手动签不了的硬条件：没实现 / 没登录 / 渠道停用 */
function cannotSign(it: CheckinItem): boolean {
  return !it.supported || !it.logged_in || !it.enabled
}

async function load() {
  loading.value = true
  try {
    ov.value = await api.checkinOverview()
  } catch (e: any) {
    toast(e.message || '加载签到状态失败', 'error')
  } finally {
    loading.value = false
  }
}

type OneResult = { ok: boolean; msg: string; already?: boolean }

/** 按渠道类型分流到各自的单签端点，统一成 { ok, msg } */
async function runOne(it: CheckinItem): Promise<OneResult> {
  try {
    if (it.kind === 'workbuddy') {
      const r = await api.wbCheckin(it.provider_id)
      return { ok: true, msg: r.status === 'already' ? '今日已签过' : '签到成功', already: r.status === 'already' }
    }
    if (it.kind === 'trae') {
      const r = await api.traeCheckin(it.provider_id)
      if (r.ok) {
        const msg = r.status === 'already' ? '今日已签过' : r.status === 'ratelimited' ? '遇限流，稍后自动重试' : '签到成功'
        return { ok: true, msg, already: r.status === 'already' }
      }
      return { ok: false, msg: r.reason || '签到失败' }
    }
    const r = await api.accountCheckin(it.provider_id)
    switch (r.status) {
      case 'ok':
        return { ok: true, msg: r.detail || '签到成功' }
      case 'already':
        return { ok: true, msg: '今日已签过', already: true }
      case 'noactivity':
        return { ok: false, msg: r.detail || '该账号没有签到活动' }
      case 'nocred':
        return { ok: false, msg: '未登录或凭据缺失' }
      default:
        return { ok: true, msg: r.detail || '已完成' }
    }
  } catch (e: any) {
    return { ok: false, msg: e.message || '签到失败' }
  }
}

async function signOne(it: CheckinItem) {
  if (busy[it.provider_id]) return
  busy[it.provider_id] = true
  try {
    const r = await runOne(it)
    toast(`${it.name}：${r.msg}`, r.ok ? 'ok' : 'error')
    await load()
  } finally {
    busy[it.provider_id] = false
  }
}

/** 一键全签：只签 pending，两个 worker 并行拉队列。 */
async function runAll() {
  const queue = items.value.filter((i) => i.status === 'pending')
  if (!queue.length) {
    toast('今天没有待签的账号')
    return
  }
  batch.value = { running: true, done: 0, total: queue.length, ok: 0, fail: 0 }
  const worker = async () => {
    for (;;) {
      const it = queue.shift()
      if (!it) return
      busy[it.provider_id] = true
      const r = await runOne(it)
      busy[it.provider_id] = false
      batch.value.done++
      if (r.ok) batch.value.ok++
      else batch.value.fail++
    }
  }
  try {
    await Promise.all([worker(), worker()])
  } finally {
    batch.value.running = false
  }
  const { ok, fail } = batch.value
  toast(`签到完成：成功 ${ok} 个${fail ? `，失败 ${fail} 个` : ''}`, fail ? 'error' : 'ok')
  await load()
}

async function setAuto(it: CheckinItem, on: boolean) {
  try {
    await api.checkinAuto(it.provider_id, on)
    toast(`${it.name}：自动签到已${on ? '开启' : '关闭'}`)
    await load()
  } catch (e: any) {
    toast(e.message || '设置失败', 'error')
    await load()
  }
}

async function setGlobalAuto(on: boolean) {
  gateBusy.value = true
  try {
    await api.checkinAuto(0, on)
    toast(on ? '已恢复自动签到' : '已暂停全部自动签到（手动签不受影响）')
    await load()
  } catch (e: any) {
    toast(e.message || '设置失败', 'error')
    await load()
  } finally {
    gateBusy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="checkin-page">
    <div class="page-head">
      <div>
        <h2>签到中心</h2>
        <p>
          WorkBuddy、TRAE 与账号渠道的每日签到集中在这里。后台每 30 分钟自动补签，
          按北京时区一天只签一次；手动签随时可以补。
        </p>
      </div>
      <div class="head-ops">
        <span class="chip date-chip">{{ ov?.today || '—' }}</span>
        <button
          class="btn btn-primary"
          :disabled="batch.running || !pendingCount"
          @click="runAll"
        >
          {{ batch.running ? `签到中 ${batch.done}/${batch.total}` : `一键全签${pendingCount ? ` · ${pendingCount}` : ''}` }}
        </button>
      </div>
    </div>

    <!-- 自动签到总闸 -->
    <div class="card gate">
      <div class="gate-main">
        <div class="gate-title">
          自动签到
          <span class="badge" :class="autoOff ? 'warn' : 'ok'">{{ autoOff ? '已暂停' : '运行中' }}</span>
        </div>
        <div class="gate-desc">
          关闭后所有账号都只在你手动点「签到」时执行；续期、保活等其它后台任务不受影响。
          单个账号也可以在表格里单独关。
        </div>
      </div>
      <label class="switch" :class="{ busy: gateBusy }">
        <input
          type="checkbox"
          :checked="!autoOff"
          :disabled="gateBusy"
          @change="setGlobalAuto(($event.target as HTMLInputElement).checked)"
        />
        <span class="track"><span class="thumb"></span></span>
      </label>
    </div>

    <!-- 统计 -->
    <div class="stat-grid">
      <div class="stat">
        <span class="label">账号</span>
        <span class="value">{{ summary.total || 0 }}</span>
        <span class="foot">三类签到账号合计</span>
      </div>
      <div class="stat">
        <span class="label">今日已签</span>
        <span class="value">{{ summary.done || 0 }}</span>
        <span class="foot">{{ summary.total ? Math.round(((summary.done || 0) / summary.total) * 100) : 0 }}% 完成</span>
      </div>
      <div class="stat">
        <span class="label">待签</span>
        <span class="value">{{ summary.pending || 0 }}</span>
        <span class="foot">今天还没签的</span>
      </div>
      <div class="stat">
        <span class="label">不可签</span>
        <span class="value">{{ blockedCount }}</span>
        <span class="foot">无活动 / 未登录 / 停用</span>
      </div>
    </div>

    <div v-if="loading && !ov" class="card empty">正在读取签到状态…</div>
    <div v-else-if="!items.length" class="card empty">
      <div class="big">还没有可签到的账号</div>
      <div>先在「账号自动化」里接入 WorkBuddy、TRAE 或账号渠道，这里就会自动出现。</div>
    </div>

    <!-- 分组列表 -->
    <section v-for="g in groups" :key="g.key" class="card group">
      <div class="group-head">
        <span class="group-title">{{ g.label }}</span>
        <span class="group-desc">{{ g.desc }}</span>
        <span class="group-count">{{ g.items.length }} 个</span>
      </div>

      <div class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>账号</th>
              <th>状态</th>
              <th>最近签到</th>
              <th class="num">累计签到</th>
              <th class="num">积分</th>
              <th>自动</th>
              <th class="ops-col"></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="it in g.items" :key="it.provider_id" :class="{ 'row-dim': it.status === 'disabled' || it.status === 'unsupported' }">
              <td>
                <div class="who">
                  <PresetLogo :id="it.platform" :icon="platformIcon(it)" :size="20" />
                  <div class="who-txt">
                    <span class="who-name">{{ it.name }}</span>
                    <span class="who-sub">
                      {{ platformName(it) }}<template v-if="it.account"> · {{ it.account }}</template>
                    </span>
                  </div>
                </div>
              </td>
              <td>
                <span class="badge" :class="statusCls(it.status)" :title="it.blocked || it.detail || ''">
                  {{ STATUS_TEXT[it.status] }}
                </span>
              </td>
              <td class="mono">{{ it.last || '—' }}</td>
              <td class="num">{{ it.ok_count || '—' }}</td>
              <td class="num">{{ pointsText(it) }}</td>
              <td>
                <label class="switch sm">
                  <input
                    type="checkbox"
                    :checked="!it.auto_off"
                    :disabled="!it.supported"
                    @change="setAuto(it, ($event.target as HTMLInputElement).checked)"
                  />
                  <span class="track"><span class="thumb"></span></span>
                </label>
              </td>
              <td class="ops">
                <button
                  class="btn btn-sm"
                  :class="{ 'btn-primary': it.status === 'pending' }"
                  :disabled="busy[it.provider_id] || cannotSign(it)"
                  :title="cannotSign(it) ? it.blocked || '当前无法签到' : '立即签到'"
                  @click="signOne(it)"
                >
                  {{ busy[it.provider_id] ? '签到中…' : it.status === 'off' ? '重试' : '签到' }}
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <!-- 批量进度 -->
    <div v-if="batch.running" class="batch-bar">
      <div class="batch-track"><span :style="{ width: `${batch.total ? (batch.done / batch.total) * 100 : 0}%` }"></span></div>
      <span class="batch-text">正在签到 {{ batch.done }}/{{ batch.total }}</span>
    </div>
  </div>
</template>

<style scoped>
.checkin-page { display: flex; flex-direction: column; gap: 14px; }
.head-ops { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.date-chip { font-variant-numeric: tabular-nums; color: var(--text-mute); }

/* 总闸 */
.gate { display: flex; align-items: center; justify-content: space-between; gap: 18px; padding: 16px 20px; }
.gate-main { min-width: 0; }
.gate-title { display: flex; align-items: center; gap: 8px; font-size: var(--fs-sub); font-weight: 600; }
.gate-desc { margin-top: 5px; font-size: 12px; line-height: 1.6; color: var(--text-mute); max-width: 78ch; }

/* 统计 */
.stat-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 12px; }

/* 分组 */
.group { padding: 0; overflow: hidden; }
.group-head {
  display: flex; align-items: baseline; gap: 10px;
  padding: 14px 18px 12px; border-bottom: 1px solid var(--hairline); flex-wrap: wrap;
}
.group-title { font-size: var(--fs-sub); font-weight: 600; }
.group-desc { font-size: 12px; color: var(--text-mute); }
.group-count { margin-left: auto; font-size: 11px; color: var(--text-mute); }
.table-wrap { overflow-x: auto; }
.table { min-width: 720px; }
.table td { vertical-align: middle; }
.table .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; font-variant-numeric: tabular-nums; }
.row-dim td { opacity: .55; }

.who { display: flex; align-items: center; gap: 9px; min-width: 0; }
.who-txt { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
.who-name { font-size: 13px; font-weight: 600; color: var(--text); }
.who-sub { font-size: 11px; color: var(--text-mute); }
.ops-col { width: 90px; }
.ops { text-align: right; }

/* 开关：无依赖的自绘控件，尺寸与 btn-sm 对齐 */
.switch { position: relative; display: inline-flex; align-items: center; cursor: pointer; }
.switch input { position: absolute; opacity: 0; width: 0; height: 0; }
.switch .track {
  width: 36px; height: 20px; border-radius: 99px; background: var(--surface-3);
  border: 1px solid var(--border); transition: background .16s, border-color .16s;
  display: inline-flex; align-items: center; padding: 0 2px;
}
.switch .thumb {
  width: 14px; height: 14px; border-radius: 50%; background: var(--text-mute);
  transition: transform .16s, background .16s; transform: translateX(0);
}
.switch input:checked + .track { background: var(--ok-dim); border-color: color-mix(in srgb, var(--ok) 55%, transparent); }
.switch input:checked + .track .thumb { background: var(--ok); transform: translateX(16px); }
.switch input:disabled + .track { opacity: .4; cursor: not-allowed; }
.switch.sm .track { width: 30px; height: 17px; }
.switch.sm .thumb { width: 12px; height: 12px; }
.switch.sm input:checked + .track .thumb { transform: translateX(13px); }
.switch.busy { opacity: .6; pointer-events: none; }

/* 批量进度 */
.batch-bar {
  position: fixed; left: 50%; bottom: 24px; transform: translateX(-50%);
  display: flex; align-items: center; gap: 12px; z-index: 40;
  background: var(--panel); border: 1px solid var(--border-strong);
  border-radius: 99px; padding: 10px 16px; box-shadow: var(--card-shadow);
}
.batch-track { width: 140px; height: 5px; border-radius: 99px; background: var(--surface-3); overflow: hidden; }
.batch-track span { display: block; height: 100%; background: var(--accent); transition: width .2s; }
.batch-text { font-size: 12px; color: var(--text-dim); font-variant-numeric: tabular-nums; }

@media (max-width: 640px) {
  .gate { flex-direction: column; align-items: flex-start; gap: 12px; }
  .table { min-width: 640px; }
}
</style>
