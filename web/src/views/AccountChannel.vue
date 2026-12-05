<script setup lang="ts">
// 单个账号授权渠道的详情子页（12 家共用同一组件，按路由里的 preset id 区分）。
//
// 定位与 WorkBuddy 账号页一致：左侧是该平台已建成的渠道列表，右侧是选中渠道的
// 全部事实——登录态、到期、熔断健康、模型清单、以及续期/清除/探测/拉模型等操作。
// 与总览页的分工：总览负责「12 家一眼看全 + 首次接入」，这里负责「某一家深入管理」。
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import PresetLogo from '../components/PresetLogo.vue'
import AccountWizard from '../components/AccountWizard.vue'
import NavIcon from '../components/NavIcon.vue'
import {
  api,
  type AccountState,
  type AutoClawState,
  type CatalogModel,
  type Provider,
  type ProviderHealth,
  type ProviderPreset,
  type ProbeResult,
} from '../api'
import { providers, state, toast, confirmDialog } from '../store'
import {
  AUTOMATION_CHANNEL_IDS,
  accountNameOf,
  canRefreshChannel,
  channelsOfPreset,
  importModels,
  modeTextOf,
  stateOfChannel,
  statusOfChannel,
  type ImportStat,
} from '../accountShared'

const route = useRoute()
const router = useRouter()

const presetId = computed(() => String(route.params.id || ''))
const preset = computed<ProviderPreset | null>(() => {
  if (!AUTOMATION_CHANNEL_IDS.includes(presetId.value as any)) return null
  return (state.meta?.provider_presets || []).find((p) => p.id === presetId.value) || null
})

const loading = ref(false)
const acStates = ref<Record<number, AutoClawState>>({})
const accountStates = ref<Record<number, AccountState>>({})
const health = ref<Record<number, ProviderHealth>>({})
const selId = ref(0)
const tab = ref<'overview' | 'models' | 'auth' | 'checkin'>('overview')
const busy = ref(0)

const channels = computed<Provider[]>(() => (preset.value ? channelsOfPreset(preset.value, providers.value || []) : []))
const selected = computed<Provider | null>(() => channels.value.find((x) => x.id === selId.value) || null)

watch(channels, (list) => {
  if (!list.length) { selId.value = 0; return }
  if (!list.some((x) => x.id === selId.value)) selId.value = list[0].id
}, { immediate: true })

async function load() {
  loading.value = true
  try {
    const [list, ac, acc, hl] = await Promise.all([
      api.listProviders(), api.autoclawAccounts(), api.accountAccounts(), api.providerHealth(),
    ])
    providers.value = list
    const am: Record<number, AutoClawState> = {}
    for (const a of ac.accounts || []) am[a.provider_id] = a
    acStates.value = am
    const nm: Record<number, AccountState> = {}
    for (const a of acc.accounts || []) nm[a.provider_id] = a
    accountStates.value = nm
    const hm: Record<number, ProviderHealth> = {}
    for (const h of hl || []) hm[h.provider_id] = h
    health.value = hm
  } catch (e: any) {
    toast(e.message || '加载渠道失败', 'error')
  } finally {
    loading.value = false
  }
}
onMounted(load)
watch(presetId, () => { selId.value = 0; tab.value = 'overview'; load() })

function select(x: Provider) {
  selId.value = x.id
  tab.value = 'overview'
  probe.value = null
}

function statusOf(x: Provider) { return statusOfChannel(x, acStates.value, accountStates.value) }
function accountName(x: Provider) { return accountNameOf(x, acStates.value, accountStates.value) }
function canRefresh(x: Provider) { return canRefreshChannel(x, acStates.value, accountStates.value) }
function stateOf(x: Provider) { return stateOfChannel(x, acStates.value, accountStates.value) }
function loggedInOf(x: Provider) { return !!stateOf(x)?.logged_in }

function rel(iso?: string): string {
  if (!iso) return ''
  const t = new Date(iso).getTime()
  if (!Number.isFinite(t)) return ''
  const diff = t - Date.now()
  const mins = Math.round(Math.abs(diff) / 60000)
  const txt = mins < 1 ? '刚刚' : mins < 60 ? `${mins} 分钟` : mins < 1440 ? `${Math.round(mins / 60)} 小时` : `${Math.round(mins / 1440)} 天`
  return diff >= 0 ? `${txt}后` : `${txt}前`
}
function absTime(v?: string | number): string {
  if (!v) return '—'
  const d = new Date(typeof v === 'number' ? (v > 1e12 ? v : v * 1000) : v)
  if (!Number.isFinite(d.getTime())) return String(v)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

// ---------- 模型 ----------
const models = ref<CatalogModel[]>([])
const modelLoading = ref(false)
async function loadModels() {
  const x = selected.value
  if (!x) return
  modelLoading.value = true
  try {
    models.value = await api.listCatalog({ provider_id: x.id })
  } catch (e: any) {
    toast(e.message || '读取模型失败', 'error')
  } finally {
    modelLoading.value = false
  }
}
watch([selId, () => tab.value], ([id, t]) => { if (t === 'models' && id) loadModels() })

const modelBusy = ref(0)
async function toggleModel(m: CatalogModel) {
  busy.value = m.id
  try {
    await api.saveCatalog({
      id: m.id, provider_id: m.provider_id, model_id: m.model_id, capability: m.capability,
      source: m.source, enabled: !m.enabled, remark: m.remark, created_at: m.created_at,
      updated_at: m.updated_at, context_length: m.context_length,
      input_modalities: m.input_modalities, output_modalities: m.output_modalities,
    })
    await loadModels()
  } catch (e: any) {
    toast(e.message || '切换失败', 'error')
  } finally {
    busy.value = 0
  }
}

// ---------- 操作 ----------
const importing = ref(0)
const probe = ref<ProbeResult | null>(null)
const probing = ref(false)

async function pullModels() {
  const x = selected.value
  if (!x) return
  importing.value = x.id
  try {
    const s: ImportStat = await importModels(x, () => {})
    if (!s.total) { toast('没探测到模型，请先确认凭据/登录', 'error'); return }
    const bits = [`已入模型库 ${s.created} 个（更新 ${s.updated || 0} 个）`]
    if (s.skipped) bits.push(`跳过 ${s.skipped} 个已存在`)
    if (s.failed) bits.push(`失败 ${s.failed}`)
    toast(bits.join('，'))
    await load()
    if (tab.value === 'models') await loadModels()
  } catch (e: any) {
    toast(e.message || '拉取失败', 'error')
  } finally {
    importing.value = 0
  }
}

async function doProbe() {
  const x = selected.value
  if (!x) return
  probing.value = true
  probe.value = null
  try {
    const r = await api.testProvider({ id: x.id })
    probe.value = r.results?.[0] || null
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    probing.value = false
  }
}

async function refreshAccount() {
  const x = selected.value
  if (!x) return
  busy.value = x.id
  try {
    if (x.kind === 'autoclaw') acStates.value[x.id] = await api.autoclawRefresh(x.id)
    else accountStates.value[x.id] = await api.accountRefresh(x.id)
    toast('令牌已续期')
    await load()
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  } finally {
    busy.value = 0
  }
}

async function logoutAccount() {
  const x = selected.value
  if (!x) return
  const ok = await confirmDialog({
    title: '清除登录凭据',
    message: `确认清除「${x.name}」的登录凭据？清除后需重新授权，模型会把该渠道视为不可用。`,
    confirmText: '清除',
  })
  if (!ok) return
  busy.value = x.id
  try {
    if (x.kind === 'autoclaw') acStates.value[x.id] = await api.autoclawLogout(x.id)
    else accountStates.value[x.id] = await api.accountLogout(x.id)
    toast('凭据已清除')
    await load()
  } catch (e: any) {
    toast(e.message || '清除失败', 'error')
  } finally {
    busy.value = 0
  }
}

async function toggleEnabled() {
  const x = selected.value
  if (!x) return
  busy.value = x.id
  try {
    await api.batchProviders([x.id], x.enabled ? 'disable' : 'enable')
    toast(x.enabled ? '渠道已停用' : '渠道已启用')
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busy.value = 0
  }
}

// ---------- 每日签到 ----------
const checkinBusy = ref(0)
async function doCheckin() {
  const x = selected.value
  if (!x) return
  checkinBusy.value = x.id
  try {
    const r = await api.accountCheckin(x.id)
    const map = x.kind === 'autoclaw' ? acStates.value : accountStates.value
    map[x.id] = r.state
    if (r.status === 'ok') toast(`签到成功${r.state.checkin_points ? `（+${r.state.checkin_points}）` : ''}`)
    else if (r.status === 'already') toast('今天已签过到')
    else toast(r.detail || '签到完成')
  } catch (e: any) {
    toast(e.message || '签到失败', 'error')
  } finally {
    checkinBusy.value = 0
  }
}

// ---------- 重新授权 ----------
const wizardTarget = ref<{ preset: ProviderPreset; provider: Provider | null } | null>(null)
function openWizard() {
  if (!preset.value) return
  if (preset.value.unsupported) {
    toast(`${preset.value.name} 暂不支持：${preset.value.unsupported_reason || '需要请求签名'}`, 'error')
    return
  }
  wizardTarget.value = { preset: preset.value, provider: selected.value || channels.value[0] || null }
}

function goBack() { router.push('/automation?tab=channels') }
</script>

<template>
  <div class="ch-page">
    <div class="row" style="justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 10px">
      <div class="row" style="gap: 10px; align-items: center; min-width: 0">
        <button class="btn btn-sm btn-ghost" title="返回授权渠道总览" @click="goBack">← 总览</button>
        <template v-if="preset">
          <PresetLogo :id="preset.id" :icon="preset.icon" :size="26" />
          <div style="min-width: 0">
            <h2 style="margin: 0; font-size: 17px">{{ preset.name }}</h2>
            <div class="muted" style="font-size: 13px; margin-top: 2px">
              {{ modeTextOf(preset) }} · 渠道 {{ channels.length }} ·
              已登录 {{ channels.filter(statusOf).filter((s) => s.cls === 'ok').length }}
            </div>
          </div>
        </template>
        <h2 v-else style="margin: 0">未知渠道</h2>
      </div>
      <div class="row" style="gap: 8px">
        <button class="btn btn-sm btn-ghost" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
        <button v-if="preset" class="btn btn-sm btn-primary" :disabled="preset.unsupported" @click="openWizard">
          {{ channels.length ? '管理 / 重新授权' : '一键接入' }}
        </button>
      </div>
    </div>

    <div v-if="!preset" class="card empty">
      <div class="big">没有这个授权渠道</div>
      <div>该平台不在 12 家授权渠道里，或链接里的 id 不对。</div>
      <button class="btn btn-sm" style="margin-top: 12px" @click="goBack">返回总览</button>
    </div>

    <div v-else class="ch-layout">
      <!-- 左：该平台的渠道列表 -->
      <div class="card ch-list">
        <div v-if="!channels.length && !loading" class="dim" style="font-size: 13px; padding: 6px">
          还没有接入这个平台。点右上角「一键接入」开始授权。
        </div>
        <button
          v-for="x in channels"
          :key="x.id"
          class="ch-item"
          :class="{ on: x.id === selId }"
          @click="select(x)"
        >
          <div class="row" style="justify-content: space-between; gap: 6px">
            <b class="clamp-1" style="font-size: 13px">{{ x.name }}</b>
            <span class="badge" :class="statusOf(x).cls">{{ statusOf(x).label }}</span>
          </div>
          <div class="row muted" style="gap: 6px; font-size: 11px; margin-top: 5px; flex-wrap: wrap">
            <span v-if="accountName(x)">{{ accountName(x) }}</span>
            <span v-else>未取到账号</span>
            <span>·</span>
            <span>{{ x.model_count || 0 }} 模型</span>
            <span v-if="!x.enabled" class="badge warn">已停用</span>
          </div>
        </button>
      </div>

      <!-- 右：渠道详情 -->
      <div class="ch-detail">
        <div v-if="!selected" class="card dim" style="font-size: 13px">
          {{ loading ? '加载中…' : (channels.length ? '从左侧选择一个渠道' : '接入后这里会显示渠道详情') }}
        </div>

        <template v-else>
          <div class="card">
            <div class="row" style="justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap">
              <div style="min-width: 0">
                <div class="row" style="gap: 8px; flex-wrap: wrap">
                  <h3 class="card-title" style="margin: 0">{{ selected.name }}</h3>
                  <span class="badge" :class="statusOf(selected).cls">{{ statusOf(selected).label }}</span>
                  <span v-if="!selected.enabled" class="badge warn">已停用</span>
                  <span v-if="health[selected.id] && !health[selected.id].open" class="badge danger">
                    熔断中（{{ health[selected.id].remain_sec }}s）
                  </span>
                </div>
                <div class="muted" style="font-size: 13px; margin-top: 5px">
                  {{ preset!.name }} · {{ modeTextOf(preset!) }} · 创建于 {{ absTime(selected.created_at) }}
                </div>
              </div>
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <button class="btn btn-sm" :disabled="!!busy || probing" @click="doProbe">
                  {{ probing ? '探测中…' : '测试连通' }}
                </button>
                <button class="btn btn-sm" :disabled="!!busy || importing === selected.id" @click="pullModels">
                  {{ importing === selected.id ? '拉取中…' : '拉取模型' }}
                </button>
                <button v-if="canRefresh(selected)" class="btn btn-sm btn-ghost" :disabled="!!busy" @click="refreshAccount">续期</button>
                <button class="btn btn-sm btn-ghost" :disabled="!!busy" @click="toggleEnabled">{{ selected.enabled ? '停用' : '启用' }}</button>
                <button class="btn btn-sm btn-ghost" :disabled="!!busy" @click="logoutAccount">清除登录</button>
              </div>
            </div>

            <div v-if="probe" class="card" style="padding: 10px 12px; margin-top: 10px">
              <div class="row" style="gap: 8px; flex-wrap: wrap">
                <span class="badge" :class="probe.ok ? 'ok' : 'danger'">{{ probe.ok ? '链路通' : '不通' }}</span>
                <span class="muted" style="font-size: 13px">HTTP {{ probe.status || '—' }} · {{ probe.latency_ms }}ms</span>
                <span v-if="probe.models?.length" class="dim" style="font-size: 13px">发现 {{ probe.models.length }} 个模型</span>
              </div>
              <div v-if="probe.detail" class="dim" style="font-size: 12px; margin-top: 6px; word-break: break-all">{{ probe.detail.slice(0, 300) }}</div>
            </div>

            <div class="tabs" style="margin-top: 12px">
              <button class="tab" :class="{ active: tab === 'overview' }" @click="tab = 'overview'">概况</button>
              <button class="tab" :class="{ active: tab === 'models' }" @click="tab = 'models'">
                模型 <span class="dim">{{ selected.model_count || 0 }}</span>
              </button>
              <button class="tab" :class="{ active: tab === 'auth' }" @click="tab = 'auth'">授权</button>
              <button
                v-if="stateOf(selected)?.checkin_supported"
                class="tab"
                :class="{ active: tab === 'checkin' }"
                @click="tab = 'checkin'"
              >签到<span v-if="stateOf(selected)?.checkin_today" class="badge ok" style="margin-left: 5px">今日已签</span></button>
            </div>
          </div>

          <!-- 概况 -->
          <div v-if="tab === 'overview'" class="card">
            <h4 class="ch-h">登录态</h4>
            <div class="ch-kv">
              <span>状态</span>
              <span><span class="badge" :class="statusOf(selected).cls">{{ statusOf(selected).label }}</span></span>
              <span>账号</span><span>{{ accountName(selected) || '—' }}</span>
              <span>用户 ID</span><code class="mono">{{ stateOf(selected)?.user_id || '—' }}</code>
              <span>令牌到期</span>
              <span>
                {{ stateOf(selected)?.expires_at ? absTime(stateOf(selected)!.expires_at) : '—' }}
                <span v-if="stateOf(selected)?.expiring_soon" class="badge warn" style="margin-left: 6px">{{ rel(stateOf(selected)!.expires_at) }}到期</span>
              </span>
              <span>可续期</span>
              <span><span class="badge" :class="canRefresh(selected) ? 'ok' : 'warn'">{{ canRefresh(selected) ? '支持站内续期' : '需重新授权' }}</span></span>
              <span>令牌长度</span><span class="dim">{{ stateOf(selected)?.token_len || '—' }}</span>
              <span v-if="stateOf(selected)?.need_relogin" style="color: var(--danger)">需重新登录</span>
              <span v-if="stateOf(selected)?.need_relogin" class="danger">凭据已失效，请点「管理 / 重新授权」</span>
            </div>

            <h4 class="ch-h">渠道配置</h4>
            <div class="ch-kv">
              <span>上游地址</span>
              <code class="mono ch-break">{{ selected.base_urls?.join(' / ') || '—' }}</code>
              <span>类型</span><span class="mono">{{ selected.kind }} / {{ selected.account_channel || '—' }}</span>
              <span>模型数</span><span>{{ selected.model_count || 0 }}</span>
              <span>启停</span><span><span class="badge" :class="selected.enabled ? 'ok' : ''">{{ selected.enabled ? '启用' : '停用' }}</span></span>
              <span>备注</span><span class="muted">{{ selected.remark || '—' }}</span>
              <span>更新于</span><span class="dim">{{ absTime(selected.updated_at) }}</span>
            </div>

            <h4 class="ch-h">熔断健康</h4>
            <div v-if="!health[selected.id]" class="dim" style="font-size: 13px">暂无熔断记录（未出现过连续失败）</div>
            <div v-else class="ch-kv">
              <span>状态</span>
              <span><span class="badge" :class="health[selected.id].open ? 'ok' : 'danger'">{{ health[selected.id].open ? '正常' : '已熔断' }}</span></span>
              <span>连续失败</span><span>{{ health[selected.id].fails }}</span>
              <span>剩余冷却</span><span>{{ health[selected.id].remain_sec }}s</span>
              <span v-if="health[selected.id].last_error">最近错误</span>
              <span v-if="health[selected.id].last_error" class="danger" style="word-break: break-all">{{ health[selected.id].last_error!.slice(0, 200) }}</span>
            </div>
          </div>

          <!-- 模型 -->
          <div v-if="tab === 'models'" class="card">
            <div class="row" style="justify-content: space-between; margin-bottom: 10px; flex-wrap: wrap; gap: 8px">
              <div class="muted" style="font-size: 13px">该渠道探测到的模型（模型库候选）。启停只影响是否参与路由。</div>
              <button class="btn btn-sm btn-ghost" :disabled="!!busy || importing === selected.id" @click="pullModels">
                {{ importing === selected.id ? '拉取中…' : '重新拉取' }}
              </button>
            </div>
            <div v-if="modelLoading" class="dim" style="font-size: 13px">加载中…</div>
            <div v-else-if="!models.length" class="dim" style="font-size: 13px">
              还没有模型记录。点「重新拉取」从上游探测并入库。
            </div>
            <table v-else class="table">
              <thead>
                <tr><th>模型</th><th>能力</th><th>上下文</th><th>状态</th><th>备注</th></tr>
              </thead>
              <tbody>
                <tr v-for="m in models" :key="m.id">
                  <td class="mono" style="font-size: 13px">{{ m.model_id }}</td>
                  <td><span class="badge">{{ m.capability }}</span></td>
                  <td class="dim">{{ m.context_length ? `${Math.round(m.context_length / 1000)}K` : '—' }}</td>
                  <td>
                    <button class="btn btn-sm btn-ghost" :disabled="busy === m.id" @click="toggleModel(m)">
                      <span class="badge" :class="m.enabled ? 'ok' : ''">
                        <span v-if="m.enabled" class="dot" />{{ m.enabled ? '启用' : '停用' }}
                      </span>
                    </button>
                  </td>
                  <td class="muted clamp-1" style="max-width: 260px; font-size: 13px">{{ m.remark || '—' }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <!-- 授权 -->
          <div v-if="tab === 'auth'" class="card">
            <h4 class="ch-h" style="margin-top: 0">授权方式</h4>
            <div class="ch-kv">
              <span>方式</span><span>{{ modeTextOf(preset!) }}</span>
              <span>凭据</span><span class="muted">{{ preset!.credential }}</span>
              <span>状态</span><span><span class="badge" :class="statusOf(selected).cls">{{ statusOf(selected).label }}</span></span>
            </div>
            <div class="hint" style="margin-top: 12px; max-width: 620px">
              如需更换账号或凭据失效，点下方按钮重新走一遍授权流程；重新授权会覆盖当前渠道的登录凭据。
            </div>
            <div class="row" style="gap: 8px; margin-top: 10px">
              <button class="btn btn-sm btn-primary" :disabled="preset!.unsupported" @click="openWizard">管理 / 重新授权</button>
              <button v-if="canRefresh(selected)" class="btn btn-sm btn-ghost" :disabled="!!busy" @click="refreshAccount">立即续期</button>
              <button class="btn btn-sm btn-ghost" :disabled="!!busy" @click="logoutAccount">清除登录</button>
            </div>
          </div>

          <!-- 签到 -->
          <div v-if="tab === 'checkin'" class="card">
            <template v-if="stateOf(selected)?.checkin_supported">
              <div class="row" style="justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 10px">
                <div>
                  <h4 class="ch-h" style="margin-top: 0">每日签到</h4>
                  <div class="muted" style="font-size: 13px; max-width: 560px; line-height: 1.6">
                    后台每 30 分钟自动补签（北京时间按天，一天只签一次）。也可在这里手动签一次。
                  </div>
                </div>
                <button
                  class="btn btn-sm"
                  :class="stateOf(selected)?.checkin_today ? 'btn-ghost' : 'btn-primary'"
                  :disabled="checkinBusy === selected.id || !loggedInOf(selected)"
                  @click="doCheckin"
                >
                  {{ checkinBusy === selected.id ? '签到中…' : (stateOf(selected)?.checkin_today ? '再签一次' : '立即签到') }}
                </button>
              </div>
              <div class="ch-kv" style="margin-top: 12px">
                <span>今日状态</span>
                <span>
                  <span v-if="stateOf(selected)?.checkin_today" class="badge ok"><span class="dot" />今日已签</span>
                  <span v-else-if="stateOf(selected)?.checkin_off" class="badge warn" :title="stateOf(selected)?.checkin_off_why">无签到活动</span>
                  <span v-else class="badge warn">今日未签</span>
                </span>
                <span>最近签到</span><span>{{ stateOf(selected)?.last_checkin || '从未' }}</span>
                <span>累计签到</span><span>{{ stateOf(selected)?.checkin_ok || 0 }} 次</span>
                <span>累计积分</span><span class="dim">{{ stateOf(selected)?.checkin_points ? `+${stateOf(selected)!.checkin_points}` : '—' }}</span>
                <span v-if="stateOf(selected)?.checkin_detail">最近说明</span>
                <span v-if="stateOf(selected)?.checkin_detail" class="muted">{{ stateOf(selected)!.checkin_detail }}</span>
              </div>
              <div v-if="!loggedInOf(selected)" class="hint" style="margin-top: 12px">账号未登录，请先到「授权」tab 完成登录后再签到。</div>
            </template>
            <div v-else class="dim" style="font-size: 13px">该平台没有签到活动，无需签到。</div>
          </div>
        </template>
      </div>
    </div>

    <AccountWizard
      v-if="wizardTarget"
      :preset="wizardTarget.preset"
      :provider="wizardTarget.provider"
      @close="wizardTarget = null"
      @saved="wizardTarget = null; load()"
    />
  </div>
</template>

<style scoped>
.ch-page { display: flex; flex-direction: column; gap: 14px; }
.ch-layout { display: grid; grid-template-columns: 280px minmax(0, 1fr); gap: 14px; align-items: start; }
@media (max-width: 980px) { .ch-layout { grid-template-columns: 1fr; } }
.ch-list { display: flex; flex-direction: column; gap: 6px; padding: 10px; max-height: calc(100vh - 200px); overflow-y: auto; position: sticky; top: 12px; }
.ch-item { display: block; width: 100%; text-align: left; padding: 9px 10px; border-radius: 9px; border: 1px solid transparent; background: transparent; cursor: pointer; color: inherit; font: inherit; }
.ch-item:hover { background: var(--fill-quiet); }
.ch-item.on { border-color: var(--line-strong); background: var(--fill-quiet); }
.ch-detail { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.ch-h { font-size: 13px; font-weight: 600; opacity: 0.7; margin: 14px 0 8px; }
.ch-kv { display: grid; grid-template-columns: 96px minmax(0, 1fr); gap: 7px 12px; font-size: 13px; align-items: baseline; }
.ch-kv > span:nth-child(odd) { opacity: 0.6; }
.ch-kv code { background: var(--fill-quiet); border: 0; border-radius: 5px; padding: 1px 6px; justify-self: start; max-width: 100%; }
.ch-break { word-break: break-all; }
.card.empty { padding: 28px; text-align: center; color: var(--text-mute); }
.card.empty .big { font-size: 15px; font-weight: 600; color: var(--text); margin-bottom: 6px; }
.danger { color: var(--danger); }
.tabs .tab { background: transparent; border: 0; font-family: inherit; font-size: 13px; line-height: 1.2; display: inline-flex; align-items: center; gap: 5px; }
.tabs .tab:focus-visible { outline: 2px solid var(--accent, #4c8dff); outline-offset: 2px; }
</style>
