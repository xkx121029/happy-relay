<script setup lang="ts">
// WorkBuddy 账号管理页。
//
// 这一页的定位是「一个账号的全部事实都在这里」：它从哪来、往上打哪个入口、
// 现在能不能用、有没有被判管控、出口 IP 在哪、保活消息发不发、发过什么回了什么。
//
// 设计取舍：左侧列表 + 右侧详情，而不是「一列大卡片」。
// 因为这里的操作对象的粒度是「单个账号」（改代理、发一条、改名），
// 详情视图能让同一账号的所有配置和证据集中在一屏，不用在长列表里滚。
import { computed, onMounted, onUnmounted, ref } from 'vue'
import {
  api,
  type WbAccountDetail,
  type WbAccountStage,
  type WbActivity,
  type WbProxyEntry,
  type WBCredImportResult,
} from '../api'
import Modal from '../components/Modal.vue'
import { confirmDialog, toast } from '../store'
import { proxyHost, proxyScheme } from '../utils'

const loading = ref(true)
const accounts = ref<WbAccountStage[]>([])
const selId = ref(0)
const detail = ref<WbAccountDetail | null>(null)
const detailLoading = ref(false)
const tab = ref<'overview' | 'activity' | 'proxy' | 'pool' | 'models'>('overview')
const busy = ref(false)

// ---------- 列表 ----------

async function load() {
  try {
      const res = await api.wbAccounts()
    // 排序按「需要关注的程度」，而不是按 ID：
    // 受限的号要立刻换、未授权的要先补授权、观察期的只需等——
    // 把待处理的排在最上面，比让人在长列表里找红点更省事。
    const rank: Record<string, number> = {
      restricted: 0,
      unauthorized: 1,
      trial: 2,
      active: 3,
      disabled: 4,
    }
    accounts.value = (res.accounts || []).slice().sort((a, b) => {
      const d = (rank[a.stage] ?? 9) - (rank[b.stage] ?? 9)
      if (d !== 0) return d
      return (b.activity_today || 0) - (a.activity_today || 0)
    })
    if (!selId.value && accounts.value.length) {
      select(accounts.value[0].provider_id)
    } else if (selId.value && !accounts.value.some((a) => a.provider_id === selId.value)) {
      // 选中的账号被删了：退回第一个
      selId.value = accounts.value.length ? accounts.value[0].provider_id : 0
      if (selId.value) await select(selId.value)
      else detail.value = null
    }
  } catch (e: any) {
    toast(e.message || '加载账号列表失败', 'error')
  } finally {
    loading.value = false
  }
}

async function select(id: number) {
  if (selId.value === id && detail.value) return
  selId.value = id
  await loadDetail()
}

async function loadDetail() {
  if (!selId.value) return
  detailLoading.value = true
  try {
    detail.value = await api.wbAccountDetail(selId.value)
    // 输入框永远留空：服务端下发的是打码值，预填进去再保存会把真口令写成 ****。
    proxyInput.value = ''
  } catch (e: any) {
    toast(e.message || '加载账号详情失败', 'error')
    detail.value = null
  } finally {
    detailLoading.value = false
  }
}

onMounted(load)

/** 统计条 */
const stats = computed(() => {
  const s = { total: 0, active: 0, trial: 0, restricted: 0, proxied: 0 }
  for (const a of accounts.value) {
    s.total++
    if (a.stage === 'active') s.active++
    else if (a.stage === 'trial') s.trial++
    else if (a.stage === 'restricted' || a.stage === 'autolock') s.restricted++
    if (a.proxy) s.proxied++
  }
  return s
})

const stageMeta: Record<string, { label: string; cls: string }> = {
  active: { label: '在池', cls: 'ok' },
  trial: { label: '观察期', cls: 'warn' },
  restricted: { label: '账号受限', cls: 'danger' },
  autolock: { label: '风控锁定', cls: 'warn' },
  disabled: { label: '已停用', cls: '' },
  unauthorized: { label: '未授权', cls: 'warn' },
}
function stageOf(a: WbAccountStage) {
  return stageMeta[a.stage] || { label: a.stage, cls: '' }
}

/** 相对时间 */
function rel(iso?: string): string {
  if (!iso) return ''
  const t = new Date(iso).getTime()
  if (!Number.isFinite(t)) return ''
  const diff = t - Date.now()
  const abs = Math.abs(diff)
  const mins = Math.round(abs / 60000)
  const txt =
    mins < 1 ? '刚刚' : mins < 60 ? `${mins} 分钟` : mins < 1440 ? `${Math.round(mins / 60)} 小时` : `${Math.round(mins / 1440)} 天`
  return diff >= 0 ? `${txt}后` : `${txt}前`
}

function absTime(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (!Number.isFinite(d.getTime())) return iso
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

// ---------- 动作 ----------

async function doVerify() {
  if (!detail.value) return
  busy.value = true
  try {
    const res = await api.wbTrial(detail.value.account.provider_id, 'verify')
    if (res.status === 'verified') toast(`验证通过，已入池（${res.model}）`, 'success')
    else if (res.status === 'restricted') toast(`被上游限制：${res.reason || '风控封号'}`, 'error')
    else toast(`验证未通过：${res.reason || '未知原因'}`, 'error')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

async function doClearRestricted() {
  if (!detail.value) return
  const ok = await confirmDialog({
    title: '清除受限标记',
    message: '确认该账号已被上游解封？清除后会重新参与路由，若仍被限制会再次被标记。',
    confirmText: '清除',
  })
  if (!ok) return
  busy.value = true
  try {
    await api.wbTrial(detail.value.account.provider_id, 'clear')
    toast('已清除受限标记')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

async function doHeartbeatNow() {
  if (!detail.value) return
  busy.value = true
  try {
    const res = await api.wbHeartbeat(detail.value.account.provider_id, 'now')
    if (res.ok) toast(`已发出并收到回复：${res.reply || ''}`, 'success')
    else if (res.restricted) toast('账号已被上游限制', 'error')
    else toast(`发送失败：${res.reason || '未知原因'}`, 'error')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

async function toggleHeartbeat() {
  if (!detail.value) return
  const on = detail.value.heartbeat.on
  busy.value = true
  try {
    await api.wbHeartbeat(detail.value.account.provider_id, on ? 'off' : 'on')
    toast(on ? '已暂停保活消息' : '已开启保活消息')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

async function doRename() {
  if (!detail.value) return
  busy.value = true
  try {
    const res = await api.wbRename(detail.value.account.provider_id, 'now')
    if (res.ok && res.nickname) toast(`已改名为「${res.nickname}」`, 'success')
    else toast(`改名失败：${res.reason || '上游未接受'}`, 'error')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '改名失败', 'error')
  } finally {
    busy.value = false
  }
}

async function toggleEnabled() {
  if (!detail.value) return
  const a = detail.value.account
  busy.value = true
  try {
    await api.batchProviders([a.provider_id], a.enabled ? 'disable' : 'enable')
    toast(a.enabled ? '渠道已停用' : '渠道已启用')
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

// ---------- 代理 ----------

const proxyInput = ref('')
const probing = ref(false)
const probe = ref<{ ok: boolean; status: number; latency_ms: number; via: string; egress_ip?: string; error?: string } | null>(null)

async function saveProxy() {
  if (!detail.value) return
  busy.value = true
  try {
    await api.wbSetProxy(detail.value.account.provider_id, proxyInput.value.trim())
    toast(proxyInput.value.trim() ? '出口代理已保存' : '已改为直连')
    proxyInput.value = ''
    probe.value = null
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    busy.value = false
  }
}

// 切换「强制直连」：direct=不走任何代理，auto=交回系统自动管理出口。
async function toggleForceDirect() {
  if (!detail.value) return
  const next: 'auto' | 'direct' = detail.value.proxy.mode === 'direct' ? 'auto' : 'direct'
  busy.value = true
  try {
    await api.wbSetProxyMode(detail.value.account.provider_id, next)
    toast(next === 'direct' ? '已设为强制直连（不走出口代理）' : '已交回系统自动管理出口')
    probe.value = null
    await Promise.all([load(), loadDetail()])
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = false
  }
}

// ---------- 出口代理池 ----------

const pool = ref<WbProxyEntry[]>([])
const poolAvailable = ref(0)
const poolInput = ref('')
const poolMsg = ref('')
const poolBusy = ref(false)
const poolProbing = ref(false)

async function loadPool() {
  poolBusy.value = true
  try {
    const res = await api.wbProxyPool()
    pool.value = res.proxies || []
    poolAvailable.value = res.available || 0
  } catch (e: any) {
    toast(e.message || '读取代理池失败', 'error')
  } finally {
    poolBusy.value = false
  }
}

async function addPool() {
  if (!poolInput.value.trim()) return
  poolBusy.value = true
  poolMsg.value = ''
  try {
    const res = await api.wbProxyPoolAdd(poolInput.value)
    const parts: string[] = []
    if (res.added) parts.push(`新增 ${res.added} 条`)
    if (res.duplicated) parts.push(`已在池中 ${res.duplicated} 条`)
    if (res.rejected && res.rejected.length) parts.push(`被拒绝 ${res.rejected.length} 条：${res.rejected.join('；')}`)
    poolMsg.value = parts.join('，') || '没有可添加的地址'
    poolInput.value = ''
    await loadPool()
  } catch (e: any) {
    poolMsg.value = e.message || '添加失败'
    toast(e.message || '添加失败', 'error')
  } finally {
    poolBusy.value = false
  }
}

async function probePool() {
  poolProbing.value = true
  try {
    const res = await api.wbProxyPoolProbe(0)
    const bad = (res.results || []).filter((r) => !r.ok)
    toast(bad.length ? `探测完成：${bad.length} 条不通` : '全部代理均可用')
    await loadPool()
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    poolProbing.value = false
  }
}

async function probeOne(id: number) {
  poolBusy.value = true
  try {
    await api.wbProxyPoolProbe(id)
    await loadPool()
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    poolBusy.value = false
  }
}

async function togglePool(e: WbProxyEntry) {
  poolBusy.value = true
  try {
    await api.wbProxyPoolToggle(e.id, !e.enabled)
    await loadPool()
  } catch (e2: any) {
    toast(e2.message || '操作失败', 'error')
  } finally {
    poolBusy.value = false
  }
}

async function removePool(e: WbProxyEntry) {
  if (!confirm(`从池中删除 ${e.spec}？正在使用它的账号不会被改动，但之后不会再自动分配给它。`)) return
  poolBusy.value = true
  try {
    await api.wbProxyPoolDelete(e.id)
    await loadPool()
  } catch (err: any) {
    toast(err.message || '删除失败', 'error')
  } finally {
    poolBusy.value = false
  }
}

async function assignProxy() {
  if (!detail.value) return
  busy.value = true
  try {
    const res = await api.wbProxyAssign(detail.value.account.provider_id)
    toast(res.status === 'direct' ? (res.message || '池中没有可用代理，已保持直连') : '已重新分配出口')
    await Promise.all([load(), loadDetail(), loadPool()])
  } catch (e: any) {
    toast(e.message || '分配失败', 'error')
  } finally {
    busy.value = false
  }
}

async function probeEgress() {
  if (!detail.value) return
  probing.value = true
  probe.value = null
  try {
    probe.value = await api.wbProxyProbe(detail.value.account.provider_id)
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    probing.value = false
  }
}

// ---------- 模型 ----------

const modelBusy = ref(0)

async function toggleModel(m: { id: number; model_id: string; capability: string; enabled: boolean; source: string; context_length: number; remark: string }) {
  if (!detail.value) return
  modelBusy.value = m.id
  try {
    await api.saveCatalog({
      id: m.id,
      provider_id: detail.value.account.provider_id,
      model_id: m.model_id,
      capability: m.capability,
      source: m.source,
      enabled: !m.enabled,
      remark: m.remark,
      created_at: '',
      updated_at: '',
      context_length: m.context_length,
    })
    await loadDetail()
  } catch (e: any) {
    toast(e.message || '切换失败', 'error')
  } finally {
    modelBusy.value = 0
  }
}

// ---------- 活动流水 ----------

const kindMeta: Record<string, { label: string; cls: string }> = {
  heartbeat: { label: '保活', cls: 'brand' },
  checkin: { label: '签到', cls: '' },
  rename: { label: '改名', cls: '' },
  trial: { label: '探测', cls: '' },
  proxy: { label: '代理', cls: '' },
  travel: { label: '旅行', cls: 'brand' },
  growth: { label: '成长', cls: 'ok' },
}
function kindOf(k: string) {
  return kindMeta[k] || { label: k, cls: '' }
}

// ---------- 猫猫旅行 ----------

/** 30 秒一跳的时钟：在途倒计时用（列表与详情共用）。 */
const nowTick = ref(Date.now())
let travelTimer = 0
onMounted(() => {
  travelTimer = window.setInterval(() => (nowTick.value = Date.now()), 30_000)
})
onUnmounted(() => window.clearInterval(travelTimer))

/** 在途剩余时间的可读文案；空串表示不在途或没有到达时间。 */
function travelRemain(a: WbAccountStage): string {
  if (a.travel_state !== 'traveling' || !a.travel_arrive_at) return ''
  const left = Math.floor(a.travel_arrive_at - nowTick.value / 1000)
  if (left <= 0) return '快到了'
  const h = Math.floor(left / 3600)
  const m = Math.floor((left % 3600) / 60)
  return h > 0 ? `${h}小时${m}分` : `${m}分钟`
}

/** 猫猫旅行状态徽章：在途(带倒计时) / 归来 / 领满 / 异常；没开启或无活动时不显示。 */
function travelChip(a: WbAccountStage): { text: string; cls: string } | null {
  if (!a.travel_on) return null
  switch (a.travel_state) {
    case 'traveling': {
      const r = travelRemain(a)
      return { text: r ? `🧳 在途 · 剩 ${r}` : '🧳 在途', cls: 'brand' }
    }
    case 'claimed':
      return { text: `🐱 ${a.travel_last_msg || '归来'}`, cls: 'ok' }
    case 'limit':
      return { text: '今日已领满', cls: 'warn' }
    case 'no_buddy':
      return { text: '🐱 待领猫', cls: 'warn' }
    case 'error':
      return { text: '巡检异常', cls: 'danger' }
    default:
      return null
  }
}

/** 手动触发猫猫旅行（派出/领取）。 */
const travelBusy = ref('')
async function travelAction(action: 'depart' | 'claim') {
  if (!detail.value || travelBusy.value) return
  travelBusy.value = action
  try {
    const res = await api.wbTravel(detail.value.account.provider_id, action)
    if (action === 'claim' && res.credit) {
      toast(`领取 ${res.credit} 积分`, 'ok')
    } else if (res.state === 'traveling') {
      const m = res.remain_sec ? `约 ${Math.ceil(res.remain_sec / 60)} 分钟后回来` : '已在途'
      toast(`猫猫已派出${res.location ? `（${res.location}）` : ''}，${m}`, 'ok')
    } else {
      toast('已执行', 'ok')
    }
    await loadDetail()
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    travelBusy.value = ''
  }
}

/** 手动领取成长计划任务奖励（新手任务/小猫）。 */
const growthBusy = ref(false)
async function growthClaim() {
  if (!detail.value || growthBusy.value) return
  growthBusy.value = true
  try {
    const res = await api.wbGrowth(detail.value.account.provider_id)
    const buddy = res.buddy_name ? `，小猫「${res.buddy_name}」（${res.buddy_rarity}）` : ''
    toast(res.last_msg || '已执行' + buddy, 'ok')
    await loadDetail()
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    growthBusy.value = false
  }
}

/** 活动页的类型筛选 */
const actFilter = ref('')
const activities = computed<WbActivity[]>(() => {
  const list = detail.value?.activity || []
  return actFilter.value ? list.filter((x) => x.kind === actFilter.value) : list
})

// ---------- 添加账号（多选凭据导入） ----------

const addOpen = ref(false)
const addBusy = ref(false)
const addErr = ref('')
interface AddItem {
  key: number
  file: string
  text: string
  account: string
  state: 'ready' | 'ok' | 'fail'
  error: string
  result: WBCredImportResult | null
}
const addItems = ref<AddItem[]>([])
const addDone = ref(false)
let addKey = 0

function openAdd() {
  addOpen.value = true
  addItems.value = []
  addErr.value = ''
  addDone.value = false
}

function previewCredential(text: string) {
  try {
    const d = JSON.parse(text)
    const acc = d.account || {}
    const auth = d.auth || d
    const uid: string = acc.uid || auth.uid || ''
    const nick: string = acc.nickname || auth.nickname || ''
    const realm = auth.realm === 'global' || /workbuddy\.ai/.test(auth.domain || '') ? '国际版' : '国内版'
    return { uid, account: [nick, uid ? uid.slice(0, 8) + '…' : '', realm].filter(Boolean).join(' · ') }
  } catch {
    return null
  }
}

async function onAddFiles(e: Event) {
  const input = e.target as HTMLInputElement
  const files = Array.from(input.files || [])
  input.value = ''
  if (!files.length) return
  addDone.value = false
  addErr.value = ''
  const seen = new Set(addItems.value.map((i) => i.account))
  for (const f of files) {
    if (f.size > 1 << 20) {
      addErr.value = `${f.name} 超过 1MB，已跳过`
      continue
    }
    let text = ''
    try {
      text = await f.text()
    } catch {
      addErr.value = `${f.name} 读取失败，已跳过`
      continue
    }
    const pv = previewCredential(text)
    const account = pv ? pv.account : '未识别'
    if (pv?.uid && seen.has(account)) continue
    seen.add(account)
    addItems.value.push({ key: ++addKey, file: f.name, text, account, state: 'ready', error: '', result: null })
  }
}

async function submitAdd() {
  const todo = addItems.value.filter((i) => i.state === 'ready' || i.state === 'fail')
  if (!todo.length) {
    toast('先选至少一个凭据文件', 'error')
    return
  }
  addBusy.value = true
  addErr.value = ''
  try {
    const res = await api.wbImportCredentialBatch(todo.map((i) => ({ file: i.file, text: i.text })))
    todo.forEach((item, idx) => {
      const r = res.items[idx]
      if (r?.ok && r.result) {
        item.state = 'ok'
        item.result = r.result
      } else {
        item.state = 'fail'
        item.error = r?.error || '导入失败'
      }
    })
    addDone.value = true
    toast(`导入完成：新建 ${res.created}，更新 ${res.updated}，失败 ${res.failed}`, res.failed ? 'error' : 'success')
    await load()
  } catch (e: any) {
    addErr.value = e.message || '批量导入失败'
  } finally {
    addBusy.value = false
  }
}
</script>

<template>
  <div class="wb-page">
    <!-- 页头 -->
    <div class="row" style="justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 10px">
      <div>
        <h2 style="margin: 0">WorkBuddy 账号</h2>
        <div class="muted" style="font-size: 12.5px; margin-top: 4px">
          账号 {{ stats.total }} · 在池 <b>{{ stats.active }}</b> · 观察期 <b>{{ stats.trial }}</b> ·
          受限 <b :style="stats.restricted ? 'color: var(--danger)' : ''">{{ stats.restricted }}</b> ·
          走代理 {{ stats.proxied }}（其余直连）
        </div>
      </div>
      <div class="row" style="gap: 8px">
        <button class="btn btn-sm btn-ghost" :disabled="loading" @click="load">
          {{ loading ? '刷新中…' : '刷新' }}
        </button>
        <button class="btn btn-sm btn-primary" @click="openAdd">添加账号</button>
      </div>
    </div>

    <div class="wb-layout">
      <!-- 左：账号列表 -->
      <div class="card wb-list">
        <div v-if="!accounts.length && !loading" class="dim" style="font-size: 12.5px">
          还没有 WorkBuddy 账号。点右上角「添加账号」上传凭据文件。
        </div>
        <button
          v-for="a in accounts"
          :key="a.provider_id"
          class="wb-item"
          :class="{ on: a.provider_id === selId }"
          @click="select(a.provider_id)"
        >
          <div class="row" style="justify-content: space-between; gap: 6px">
            <b class="clamp-1" style="font-size: 13px">{{ a.nickname || a.name }}</b>
            <span class="badge" :class="stageOf(a).cls">
              <span v-if="stageOf(a).cls === 'ok'" class="dot" />
              {{ stageOf(a).label }}
            </span>
          </div>
          <div class="row muted" style="gap: 6px; font-size: 11px; margin-top: 5px; flex-wrap: wrap">
            <span>{{ a.name }}</span>
            <span>·</span>
            <span>{{ a.realm === 'global' ? '国际' : '国内' }}</span>
            <span v-if="a.stage === 'trial' && a.trial_days_left > 0">· 剩 {{ a.trial_days_left }} 天</span>
            <span v-if="a.stage === 'autolock' && a.auto_lock_until">· {{ rel(a.auto_lock_until) }}解禁</span>
          </div>
          <div class="row" style="gap: 5px; margin-top: 6px; flex-wrap: wrap">
            <span v-if="a.proxy" class="badge" :class="proxyScheme(a.proxy) === 'socks5' ? 'ok' : ''" :title="`出口代理：${a.proxy}`">
              代理 {{ proxyHost(a.proxy) }}
            </span>
            <span v-else class="badge">直连</span>
            <span class="badge" :class="a.heartbeat_on ? '' : 'warn'" :title="a.heartbeat_on ? '保活消息已开启' : '保活消息已关闭'">
              保活{{ a.heartbeat_on ? '开' : '关' }}
            </span>
            <span
              v-if="travelChip(a)"
              class="badge"
              :class="travelChip(a)!.cls"
              :title="a.travel_last_msg ? `最近动作：${a.travel_last_msg}（累计领取 ${a.travel_total} 次）` : '猫猫旅行'"
            >
              {{ travelChip(a)!.text }}
            </span>
            <span class="badge" :class="a.activity_today ? 'ok' : ''" :title="'今日活动条数'">
              今日 {{ a.activity_today }}
            </span>
          </div>
        </button>
      </div>

      <!-- 右：详情 -->
      <div class="wb-detail">
        <div v-if="!detail" class="card dim" style="font-size: 12.5px">
          {{ detailLoading ? '加载中…' : '从左侧选择一个账号' }}
        </div>

        <template v-else>
          <!-- 详情头 -->
          <div class="card">
            <div class="row" style="justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap">
              <div style="min-width: 0">
                <div class="row" style="gap: 8px; flex-wrap: wrap">
                  <h3 class="card-title" style="margin: 0">{{ detail.account.nickname || detail.upstream.name }}</h3>
                  <span class="badge" :class="stageOf(detail.account).cls">
                    <span v-if="stageOf(detail.account).cls === 'ok'" class="dot" />
                    {{ stageOf(detail.account).label }}
                    <template v-if="detail.account.stage === 'trial' && detail.account.trial_days_left > 0">
                      · 剩 {{ detail.account.trial_days_left }} 天
                    </template>
                    <template v-if="detail.account.stage === 'autolock' && detail.account.auto_lock_until">
                      · {{ rel(detail.account.auto_lock_until) }}解禁
                    </template>
                  </span>
                  <span class="badge">{{ detail.upstream.realm === 'global' ? '国际版' : '国内版' }}</span>
                  <span v-if="detail.proxy.on" class="badge" :class="detail.proxy.scheme === 'socks5' ? 'ok' : ''">
                    代理 {{ detail.proxy.host }}
                  </span>
                  <span v-else class="badge">直连</span>
                </div>
                <div class="muted" style="font-size: 12px; margin-top: 5px">
                  渠道 <span class="mono">{{ detail.upstream.name }}</span> ·
                  {{ detail.upstream.add_method }} ·
                  今日调用 {{ detail.stats.calls_today }} · 今日活动 {{ detail.stats.activity_today }}
                </div>
              </div>
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <button class="btn btn-sm" :disabled="busy" @click="doHeartbeatNow">发一条</button>
                <button class="btn btn-sm btn-ghost" :disabled="busy" @click="doRename">换名字</button>
                <button
                  v-if="detail.account.stage === 'trial'"
                  class="btn btn-sm btn-ghost"
                  :disabled="busy"
                  @click="doVerify"
                >
                  立即验证
                </button>
                <button
                  v-if="detail.account.stage === 'restricted' || detail.account.stage === 'autolock'"
                  class="btn btn-sm btn-ghost"
                  :disabled="busy"
                  @click="doClearRestricted"
                >
                  {{ detail.account.stage === 'autolock' ? '提前解禁' : '清除受限' }}
                </button>
                <button class="btn btn-sm btn-ghost" :disabled="busy" @click="toggleEnabled">
                  {{ detail.account.enabled ? '停用' : '启用' }}
                </button>
              </div>
            </div>

            <div class="tabs" style="margin-top: 12px">
              <button class="tab" :class="{ active: tab === 'overview' }" @click="tab = 'overview'">概况</button>
              <button class="tab" :class="{ active: tab === 'activity' }" @click="tab = 'activity'">
                活动 <span class="dim">{{ detail.activity.length }}</span>
              </button>
              <button class="tab" :class="{ active: tab === 'proxy' }" @click="tab = 'proxy'">出口代理</button>
              <button class="tab" :class="{ active: tab === 'pool' }" @click="tab = 'pool'; loadPool()">
                代理池
                <span v-if="poolAvailable > 0" class="badge ok" style="margin-left: 4px">{{ poolAvailable }}</span>
              </button>
              <button class="tab" :class="{ active: tab === 'models' }" @click="tab = 'models'">
                模型 <span class="dim">{{ detail.models.length }}</span>
              </button>
            </div>
          </div>

          <!-- 概况 -->
          <div v-if="tab === 'overview'" class="card">
            <h4 class="wb-h">上游</h4>
            <div class="wb-kv">
              <span>对话入口</span><code class="mono wb-break">{{ detail.upstream.chat_url }}</code>
              <span>来源域</span><code class="mono">{{ detail.upstream.origin }}</code>
              <span>账号 UID</span><code class="mono">{{ detail.upstream.uid || '—' }}</code>
              <span>企业 ID</span><code class="mono">{{ detail.upstream.enterprise_id || '（个人号）' }}</code>
              <span>添加方法</span><span>{{ detail.upstream.add_method }}</span>
              <span>令牌到期</span>
              <span>
                {{ detail.upstream.token_expire_at ? absTime(new Date(detail.upstream.token_expire_at * 1000).toISOString()) : '—' }}
                <span v-if="detail.upstream.has_refresh" class="badge ok" style="margin-left: 6px">可自动续期</span>
                <span v-else class="badge warn" style="margin-left: 6px">无刷新令牌</span>
              </span>
              <span>保活消息</span>
              <span>
                <span class="badge" :class="detail.heartbeat.on ? 'ok' : 'warn'">{{ detail.heartbeat.on ? '已开启' : '已关闭' }}</span>
                <span class="muted" style="font-size: 12px; margin-left: 8px">
                  成功 {{ detail.heartbeat.ok }} · 连败 {{ detail.heartbeat.fail }} ·
                  {{ detail.heartbeat.next ? `下次 ${rel(detail.heartbeat.next)}` : '未排期' }}
                </span>
              </span>
              <span>昵称</span>
              <span>
                {{ detail.rename.current || '—' }}
                <span v-if="detail.rename.prev" class="dim" style="font-size: 12px">（原 {{ detail.rename.prev }}）</span>
                <span v-if="detail.rename.auto" class="badge" style="margin-left: 6px">系统生成</span>
                <span v-if="detail.rename.next" class="badge warn" style="margin-left: 6px">
                  {{ rel(detail.rename.next) }}自动改
                </span>
                <span v-if="detail.rename.err" class="badge danger" style="margin-left: 6px" :title="detail.rename.err">
                  改名失败
                </span>
              </span>
            </div>

            <h4 class="wb-h">生命周期</h4>
            <div v-if="detail.account.stage === 'trial'" style="margin-bottom: 8px">
              <div class="progress" style="height: 6px; border-radius: 3px">
                <i :style="{ width: `${Math.min(100, Math.max(0, detail.account.trial_progress * 100)).toFixed(1)}%` }" />
              </div>
              <div class="dim" style="font-size: 11.5px; margin-top: 5px">
                观察期第 {{ detail.account.trial_total_days - detail.account.trial_days_left }}/{{
                  detail.account.trial_total_days
                }}
                天 · {{ rel(detail.account.trial_until) }}自动验证入池（期间不参与路由，照常签到与保活）
              </div>
            </div>
            <div class="wb-kv">
              <span>当前阶段</span>
              <span>{{ stageOf(detail.account).label }}</span>
              <span>最近验证</span>
              <span>{{ detail.account.verified_at ? absTime(detail.account.verified_at) : '未验证过' }}</span>
              <span>最近签到</span>
              <span>
                <template v-if="detail.account.checkin_off">
                  <span class="badge">上游无此活动</span>
                  <span class="dim" style="margin-left: 6px">已停止自动签到</span>
                  <span v-if="detail.account.checkin_off_why" class="dim" :title="detail.account.checkin_off_why">
                    （{{ detail.account.checkin_off_why.slice(0, 28) }}…）
                  </span>
                </template>
                <template v-else>
                  {{ detail.account.last_checkin || '从未' }}
                  <span v-if="detail.account.checkin_today" class="badge ok" style="margin-left: 6px">今日已签</span>
                </template>
              </span>
              <template v-if="detail.account.stage === 'restricted'">
                <span>受限原因</span>
                <span style="color: var(--danger)">
                  {{ detail.account.restricted_reason || '账号异常' }}
                  <span class="dim">（{{ rel(detail.account.restricted_at) }}）</span>
                </span>
              </template>
              <span>猫猫旅行</span>
              <span>
                <template v-if="detail.account.travel_off">
                  <span class="badge">上游无此活动</span>
                  <span v-if="detail.account.travel_off_why" class="dim" style="margin-left: 6px" :title="detail.account.travel_off_why">
                    （{{ detail.account.travel_off_why.slice(0, 28) }}…）
                  </span>
                </template>
                <template v-else-if="travelChip(detail.account)">
                  <span class="badge" :class="travelChip(detail.account)!.cls">{{ travelChip(detail.account)!.text }}</span>
                  <span class="dim" style="margin-left: 6px">
                    累计领取 {{ detail.account.travel_total }} 次
                    <template v-if="detail.account.travel_credit">· 最近 {{ detail.account.travel_credit }} 积分</template>
                    <template v-if="detail.account.travel_last_at">· {{ rel(detail.account.travel_last_at) }}</template>
                    <template v-if="detail.account.travel_location">· {{ detail.account.travel_location }}</template>
                  </span>
                </template>
                <template v-else>
                  <span class="dim">巡检中，下一轮（30 分钟内）出状态</span>
                </template>
                <span style="margin-left: 10px; display: inline-flex; gap: 6px">
                  <button
                    class="btn sm"
                    :disabled="!!travelBusy"
                    :title="detail.account.travel_state === 'traveling' ? '猫猫在途，回不来也派不出' : '立即派出猫猫（若上趟已到达会先领奖励）'"
                    @click="travelAction('depart')"
                  >
                    {{ travelBusy === 'depart' ? '派出中…' : '🧳 立即派出' }}
                  </button>
                  <button
                    class="btn sm"
                    :disabled="!!travelBusy"
                    title="领取已到达的奖励（没回来会提示）"
                    @click="travelAction('claim')"
                  >
                    {{ travelBusy === 'claim' ? '领取中…' : '🐱 领取' }}
                  </button>
                </span>
              </span>
              <span>Buddy 小猫</span>
              <span>
                <template v-if="detail.account.growth_off">
                  <span class="badge">上游无此活动</span>
                  <span v-if="detail.account.growth_off_why" class="dim" style="margin-left: 6px">
                    （{{ detail.account.growth_off_why.slice(0, 28) }}…）
                  </span>
                </template>
                <template v-else>
                  <template v-if="detail.account.growth_buddy_name">
                    <span class="badge ok">🐱 {{ detail.account.growth_buddy_name }}</span>
                    <span class="dim" style="margin-left: 6px">
                      {{ detail.account.growth_buddy_rarity }} 级 · 已领 {{ detail.account.growth_claimed }} 个任务奖励
                      <template v-if="detail.account.growth_last_msg">· {{ detail.account.growth_last_msg }}</template>
                    </span>
                  </template>
                  <template v-else>
                    <span class="dim">
                      暂无小猫——完成「新建 1 个任务并发起对话」后领首只 Buddy
                    </span>
                  </template>
                  <span style="margin-left: 10px">
                    <button class="btn sm" :disabled="growthBusy" title="领取全部已完成未领取的成长任务奖励" @click="growthClaim">
                      {{ growthBusy ? '领取中…' : '🧧 领任务奖励' }}
                    </button>
                  </span>
                </template>
              </span>
              <span>积分余额</span>
              <span>
                <template v-if="detail.credits?.ok">
                  {{ detail.credits.remain }} / {{ detail.credits.size }}
                  <span class="dim">（已用 {{ detail.credits.used }}）</span>
                </template>
                <span v-else class="dim">{{ detail.credits?.error || '尚未取到' }}</span>
              </span>
            </div>
          </div>

          <!-- 活动 -->
          <div v-if="tab === 'activity'" class="card">
            <div class="row" style="justify-content: space-between; gap: 8px; flex-wrap: wrap; margin-bottom: 10px">
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <button class="chip" :class="{ on: actFilter === '' }" @click="actFilter = ''">全部</button>
                <button
                  v-for="(m, k) in kindMeta"
                  :key="k"
                  class="chip"
                  :class="{ on: actFilter === k }"
                  @click="actFilter = k"
                >
                  {{ m.label }}
                </button>
              </div>
              <button class="btn btn-sm btn-ghost" :disabled="busy" @click="toggleHeartbeat">
                {{ detail.heartbeat.on ? '暂停保活' : '开启保活' }}
              </button>
            </div>

            <div v-if="!activities.length" class="dim" style="font-size: 12.5px">
              还没有记录。发一条保活消息之后这里会出现「问了什么、回了什么」。
            </div>

            <div v-else class="wb-acts">
              <div v-for="a in activities" :key="a.id" class="wb-act">
                <div class="wb-act-head">
                  <span class="badge" :class="kindOf(a.kind).cls">{{ kindOf(a.kind).label }}</span>
                  <span class="badge" :class="a.ok ? 'ok' : 'danger'">{{ a.ok ? '成功' : '失败' }}</span>
                  <span class="dim" style="font-size: 11.5px">{{ absTime(a.at) }}</span>
                  <span v-if="a.model" class="dim mono" style="font-size: 11px">{{ a.model }}</span>
                  <span v-if="a.latency_ms" class="dim" style="font-size: 11px">{{ a.latency_ms }}ms</span>
                </div>
                <div v-if="a.prompt" class="wb-act-q">
                  {{ a.kind === 'heartbeat' ? '问：' : '内容：' }}{{ a.prompt }}
                </div>
                <div v-if="a.reply" class="wb-act-a">
                  {{ a.kind === 'heartbeat' ? '答：' : '结果：' }}{{ a.reply }}
                </div>
                <div v-if="a.error" class="wb-act-e">错误：{{ a.error }}</div>
              </div>
            </div>
          </div>

          <!-- 出口代理 -->
          <div v-if="tab === 'proxy'" class="card">
            <div class="row" style="justify-content: space-between; gap: 10px; flex-wrap: wrap">
              <div>
                <h4 class="wb-h" style="margin-top: 0">当前出口</h4>
                <div class="row" style="gap: 8px; flex-wrap: wrap">
                  <span class="badge" :class="detail.proxy.on ? (detail.proxy.scheme === 'socks5' ? 'ok' : 'brand') : ''">
                    {{ detail.proxy.on ? `代理 · ${detail.proxy.scheme}` : '直连（服务器本机 IP）' }}
                  </span>
                  <span v-if="detail.proxy.mode === 'direct'" class="badge brand" title="此渠道已显式要求强制直连，系统绝不自动分配代理">强制直连</span>
                  <code v-if="detail.proxy.on" class="mono">{{ detail.proxy.masked }}</code>
                  <span v-if="detail.proxy.on && detail.account.proxy_pool_id" class="badge" title="由代理池自动分配，代理失效时会自动换">池内分配</span>
                  <span v-else-if="detail.proxy.on" class="badge" title="这个地址是手工填的，系统不会擅自改动">手工指定</span>
                </div>
                <div class="row" style="gap: 10px; margin-top: 10px; align-items: center; flex-wrap: wrap">
                  <button
                    class="btn btn-sm"
                    :class="detail.proxy.mode === 'direct' ? 'btn-primary' : ''"
                    :disabled="busy"
                    @click="toggleForceDirect"
                  >
                    {{ detail.proxy.mode === 'direct' ? '✓ 强制直连中' : '设为强制直连' }}
                  </button>
                  <span class="dim" style="font-size: 11.5px">
                    {{
                      detail.proxy.mode === 'direct'
                        ? '此渠道永远不会被自动分配出口代理，所有请求走服务器本机 IP'
                        : '开启后不走代理池，系统也不会给它自动分配代理'
                    }}
                  </span>
                </div>
                <div class="hint" style="margin-top: 8px; max-width: 520px">
                  账号级风控看的就是出口 IP。同一批号若都从服务器同一个 IP 出去，很容易被判定为同源；
                  给每个号配独立代理能显著降低这种关联。
                </div>
              </div>
              <div class="row" style="gap: 8px">
                <button class="btn btn-sm" :disabled="probing" @click="probeEgress">
                  {{ probing ? '探测中…' : '测试连通' }}
                </button>
                <button class="btn btn-sm btn-ghost" :disabled="busy || detail.proxy.mode === 'direct'" @click="assignProxy">
                  从池里重新分配
                </button>
              </div>
            </div>

            <div v-if="probe" class="card" style="padding: 10px 12px; margin-top: 10px">
              <div class="row" style="gap: 8px; flex-wrap: wrap">
                <span class="badge" :class="probe.ok ? 'ok' : 'danger'">{{ probe.ok ? '链路通' : '不通' }}</span>
                <span class="muted" style="font-size: 12px">
                  经 {{ probe.via === 'direct' ? '直连' : probe.via }} ·
                  HTTP {{ probe.status || '—' }} · {{ probe.latency_ms }}ms
                </span>
                <span v-if="probe.egress_ip" class="mono" style="font-size: 12px">出口 IP {{ probe.egress_ip }}</span>
              </div>
              <div v-if="probe.error" style="color: var(--danger); font-size: 12px; margin-top: 6px">
                {{ probe.error }}
              </div>
            </div>

            <div class="field" style="margin-top: 14px; max-width: 620px">
              <label>设置出口代理</label>
              <input
                v-model="proxyInput"
                class="input"
                placeholder="socks5://user:pass@1.2.3.4:1080 或 http://1.2.3.4:8080（留空=直连）"
              />
              <div class="hint">
                支持 http / https / socks5。地址以 <span class="mono">socks5://</span> 开头时按 SOCKS5 走，
                裸 <span class="mono">host:port</span> 按 HTTP 代理处理。保存后立即对之后的请求生效（连接池按代理地址分桶）。
              </div>
            </div>
            <div class="row" style="gap: 8px">
              <button
                class="btn btn-sm btn-primary"
                :disabled="busy || (!proxyInput.trim() && !detail.proxy.on)"
                @click="saveProxy"
              >
                {{ proxyInput.trim() ? '保存代理' : '改为直连' }}
              </button>
              <span class="dim" style="font-size: 11.5px">口令不会回显，留空保存不改动现有代理</span>
            </div>
          </div>

          <!-- 代理池 -->
          <div v-if="tab === 'pool'" class="card">
            <div class="row" style="justify-content: space-between; gap: 10px; flex-wrap: wrap">
              <div>
                <h4 class="wb-h" style="margin-top: 0">出口代理池</h4>
                <div class="hint" style="max-width: 620px; margin-top: 4px">
                  把代理集中维护在这里，新导入的账号会自动挑一个「健康且占用最少」的出口，不必逐个手填；
                  代理失效时系统会自动隔离它并把受影响的账号迁到别的线路。
                  池子为空时所有账号保持直连——系统不会为了「有代理」去用来历不明的公共代理。
                </div>
              </div>
              <div class="row" style="gap: 8px">
                <button class="btn btn-sm" :disabled="poolBusy" @click="probePool">
                  {{ poolProbing ? '探测中…' : '全部探活' }}
                </button>
                <button class="btn btn-sm btn-ghost" :disabled="poolBusy" @click="loadPool">刷新</button>
              </div>
            </div>

            <div class="field" style="margin-top: 14px">
              <label>批量添加代理（一行一个，<span class="mono">#</span> 开头的行会被忽略）</label>
              <textarea
                v-model="poolInput"
                class="input"
                rows="4"
                placeholder="socks5://user:pass@1.2.3.4:1080&#10;http://2.2.2.2:8080&#10;# 住宅线路 3"
              />
              <div class="row" style="gap: 8px; margin-top: 8px; align-items: center">
                <button class="btn btn-sm btn-primary" :disabled="poolBusy || !poolInput.trim()" @click="addPool">
                  加入池子
                </button>
                <span v-if="poolMsg" class="dim" style="font-size: 12px">{{ poolMsg }}</span>
              </div>
            </div>

            <div v-if="pool.length" style="margin-top: 16px">
              <table class="table">
                <thead>
                  <tr>
                    <th>线路</th>
                    <th>状态</th>
                    <th>占用</th>
                    <th>最近探测</th>
                    <th style="text-align: right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="e in pool" :key="e.id">
                    <td>
                      <div class="mono">{{ e.spec }}</div>
                      <div v-if="e.label" class="dim" style="font-size: 11.5px">{{ e.label }}</div>
                    </td>
                    <td>
                      <span v-if="!e.enabled" class="badge">已停用</span>
                      <span v-else-if="e.quarantine_to" class="badge danger" :title="`隔离至 ${e.quarantine_to}`">
                        隔离中（连续失败 {{ e.fail_streak }}）
                      </span>
                      <span v-else-if="!e.ok" class="badge danger">探测不通</span>
                      <span v-else class="badge ok">可用</span>
                    </td>
                    <td class="mono">{{ e.assigned }}</td>
                    <td class="dim" style="font-size: 12px">
                      <template v-if="e.last_check_at">{{ e.last_check_at.slice(5, 16).replace('T', ' ') }}</template>
                      <span v-else>未探测</span>
                    </td>
                    <td style="text-align: right; white-space: nowrap">
                      <button class="btn btn-sm btn-ghost" :disabled="poolBusy" @click="probeOne(e.id)">探活</button>
                      <button class="btn btn-sm btn-ghost" :disabled="poolBusy" @click="togglePool(e)">
                        {{ e.enabled ? '停用' : '启用' }}
                      </button>
                      <button class="btn btn-sm btn-ghost" :disabled="poolBusy" @click="removePool(e)">删除</button>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div v-else class="hint" style="margin-top: 16px">池子里还没有代理。</div>
          </div>

          <!-- 模型 -->
          <div v-if="tab === 'models'" class="card">
            <div class="row" style="justify-content: space-between; margin-bottom: 10px">
              <div class="muted" style="font-size: 12.5px">
                从该账号官方目录导入的模型。启停只影响「该上游模型是否参与路由」，不改动对外模型。
              </div>
              <router-link to="/catalog" class="btn btn-sm btn-ghost">去模型库</router-link>
            </div>
            <div v-if="!detail.models.length" class="dim" style="font-size: 12.5px">
              这个账号还没有模型记录。导入凭据时会自动拉取官方目录。
            </div>
            <table v-else class="table">
              <thead>
                <tr>
                  <th>模型</th>
                  <th>能力</th>
                  <th>上下文</th>
                  <th>状态</th>
                  <th>备注</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="m in detail.models" :key="m.id">
                  <td class="mono" style="font-size: 12px">{{ m.model_id }}</td>
                  <td><span class="badge">{{ m.capability }}</span></td>
                  <td class="dim">{{ m.context_length ? `${Math.round(m.context_length / 1000)}K` : '—' }}</td>
                  <td>
                    <button
                      class="btn btn-sm btn-ghost"
                      :disabled="modelBusy === m.id"
                      @click="toggleModel(m)"
                    >
                      <span class="badge" :class="m.enabled ? 'ok' : ''">
                        <span v-if="m.enabled" class="dot" />{{ m.enabled ? '启用' : '停用' }}
                      </span>
                    </button>
                  </td>
                  <td class="muted clamp-1" style="max-width: 260px; font-size: 12px">{{ m.remark || '—' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </div>
    </div>

    <!-- 添加账号 -->
    <Modal
      v-if="addOpen"
      title="添加 WorkBuddy 账号"
      subtitle="上传官方 CLI 的 workbuddy-<uid>.json，可一次多选。每个号会自动错开改名与首次活跃时间。"
      @close="addOpen = false"
    >
      <div class="field">
        <label>凭据文件</label>
        <div class="row" style="gap: 8px; align-items: center; flex-wrap: wrap">
          <label class="btn btn-sm" style="cursor: pointer">
            选择文件
            <input type="file" accept=".json,application/json" multiple style="display: none" @change="onAddFiles" />
          </label>
          <span class="muted" style="font-size: 12.5px">
            {{ addItems.length ? `已选 ${addItems.length} 个` : '支持多选' }}
          </span>
          <button v-if="addItems.length && !addBusy" class="btn btn-sm btn-ghost" @click="addItems = []">清空</button>
        </div>
        <div class="hint">
          另一种添加方式是「网页授权」：先建一个空渠道，再在渠道页点官方授权走浏览器登录。
        </div>
      </div>

      <div v-if="addItems.length" class="wb-add-list">
        <div v-for="it in addItems" :key="it.key" class="wb-add-row">
          <div style="min-width: 0; flex: 1">
            <div class="row" style="gap: 6px; flex-wrap: wrap">
              <b class="clamp-1" style="font-size: 12.5px; max-width: 240px">{{ it.file }}</b>
              <span class="badge" :class="it.state === 'ok' ? 'ok' : it.state === 'fail' ? 'danger' : ''">
                {{ it.state === 'ok' ? (it.result?.created ? '已创建' : '已更新') : it.state === 'fail' ? '失败' : '待导入' }}
              </span>
              <span v-if="it.result?.schedule" class="badge">{{ it.result.schedule.rename_in_min }} 分钟后改名</span>
            </div>
            <div class="muted" style="font-size: 11.5px; margin-top: 3px">{{ it.account }}</div>
            <div v-if="it.result?.schedule" class="dim" style="font-size: 11px; margin-top: 2px">
              错峰：{{ it.result.schedule.active_in_min }} 分钟后首次活跃 · 观察期约 {{ it.result.schedule.trial_in_hour }} 小时
            </div>
            <div v-if="it.error" style="color: var(--danger); font-size: 11.5px; margin-top: 3px">{{ it.error }}</div>
          </div>
          <button v-if="!addBusy && !addDone" class="btn btn-sm btn-ghost" @click="addItems = addItems.filter((x) => x.key !== it.key)">
            移除
          </button>
        </div>
      </div>

      <div v-if="addErr" class="card" style="padding: 10px 12px; color: var(--danger); font-size: 12.5px">
        {{ addErr }}
      </div>

      <template #footer>
        <div class="spacer" />
        <button class="btn" @click="addOpen = false">{{ addDone ? '完成' : '取消' }}</button>
        <button v-if="!addDone" class="btn btn-primary" :disabled="addBusy || !addItems.length" @click="submitAdd">
          <span v-if="addBusy" class="spinner" />
          <span v-else>校验并导入 {{ addItems.length ? `(${addItems.length})` : '' }}</span>
        </button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.wb-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.wb-layout {
  display: grid;
  grid-template-columns: 300px minmax(0, 1fr);
  gap: 14px;
  align-items: start;
}
@media (max-width: 980px) {
  .wb-layout {
    grid-template-columns: 1fr;
  }
}
.wb-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px;
  max-height: calc(100vh - 200px);
  overflow-y: auto;
  position: sticky;
  top: 12px;
}
.wb-item {
  display: block;
  width: 100%;
  text-align: left;
  padding: 9px 10px;
  border-radius: 9px;
  border: 1px solid transparent;
  background: transparent;
  cursor: pointer;
  color: inherit;
  font: inherit;
}
.wb-item:hover {
  background: var(--fill-quiet);
}
.wb-item.on {
  border-color: var(--line-strong);
  background: var(--fill-quiet);
}
.wb-detail {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
}
.wb-h {
  font-size: 12.5px;
  font-weight: 600;
  opacity: 0.7;
  margin: 14px 0 8px;
}
.wb-kv {
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  gap: 7px 12px;
  font-size: 12.5px;
  align-items: baseline;
}
.wb-kv > span:nth-child(odd) {
  opacity: 0.6;
}
/* 值里的 code 用「行内代码」形态：不要边框和整宽底色，
   否则一眼看过去像一排禁用的输入框，容易误以为可以编辑。 */
.wb-kv code {
  background: var(--fill-quiet);
  border: 0;
  border-radius: 5px;
  padding: 1px 6px;
  justify-self: start;
  max-width: 100%;
}
.wb-break {
  word-break: break-all;
}
.wb-acts {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 52vh;
  overflow-y: auto;
}
.wb-act {
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: 8px;
}
.wb-act-head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.wb-act-q,
.wb-act-a,
.wb-act-e {
  font-size: 12px;
  margin-top: 5px;
  line-height: 1.5;
}
.wb-act-q {
  opacity: 0.75;
}
.wb-act-a {
  color: var(--ok, #3fb950);
}
.wb-act-e {
  color: var(--danger, #f85149);
}
.wb-add-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 42vh;
  overflow-y: auto;
}
.wb-add-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 9px 11px;
  border: 1px solid var(--line);
  border-radius: 9px;
}
.chip.on {
  background: var(--line);
  border-color: var(--line-strong);
}

/* 全局 .tab 是按普通元素写的，这里用 <button> 做可访问的标签页，
   必须把浏览器默认的按钮底色/边框/字体清掉，否则深色主题下文字会被吃掉。 */
.tabs .tab {
  background: transparent;
  border: 0;
  font-family: inherit;
  font-size: 13px;
  line-height: 1.2;
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.tabs .tab:focus-visible {
  outline: 2px solid var(--accent, #4c8dff);
  outline-offset: 2px;
}
</style>
