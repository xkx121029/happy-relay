<script setup lang="ts">
// 账号自动化聚合页：授权渠道总览 + WorkBuddy 账号档案 + TRAE 每日签到。
// 三个原独立能力作为子组件/tab 嵌入，tab 状态与 ?tab= 查询参数双向同步（可直接分享链接）。
// 授权渠道 tab 与接入页共用 AccountWizard 组件与 accountShared 逻辑，风格与行为一致。
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import WorkBuddy from './WorkBuddy.vue'
import Trae from './Trae.vue'
import AccountWizard from '../components/AccountWizard.vue'
import PresetLogo from '../components/PresetLogo.vue'
import NavIcon from '../components/NavIcon.vue'
import {
  api,
  type AccountState,
  type AutoClawState,
  type Provider,
  type ProviderPreset,
} from '../api'
import { providers, state, toast } from '../store'
import { AUTOMATION_CHANNEL_IDS, importModels, type ImportStat } from '../accountShared'

const route = useRoute()
const router = useRouter()

const TABS = [
  { key: 'channels', label: '授权渠道', desc: '12 家账号授权渠道的登录态、续期与接入' },
  { key: 'workbuddy', label: 'WorkBuddy 账号', desc: '账号档案、生命周期、保活与回复历史' },
  { key: 'trae', label: 'TRAE 签到', desc: 'TRAE 账号每日自动签到领积分' },
] as const

const active = computed<string>(() => {
  const t = route.query.tab
  return t === 'workbuddy' || t === 'trae' ? t : 'channels'
})

function setTab(k: string) {
  if (k === active.value) return
  router.replace({ query: { ...route.query, tab: k === 'channels' ? undefined : k } })
}

// ---------- 授权渠道总览 ----------
const loading = ref(false)
const acStates = ref<Record<number, AutoClawState>>({})
const accountStates = ref<Record<number, AccountState>>({})
const modelCount = ref<Record<number, number>>({})
const query = ref('')
const filter = ref<'all' | 'ready' | 'todo'>('all')
const importing = ref(0)
const wizardTarget = ref<{ preset: ProviderPreset; provider: Provider | null } | null>(null)

const presets = computed<ProviderPreset[]>(() => {
  const ids = new Set<string>(AUTOMATION_CHANNEL_IDS)
  return (state.meta?.provider_presets || [])
    .filter((p) => ids.has(p.id))
    .sort((a, b) => AUTOMATION_CHANNEL_IDS.indexOf(a.id as any) - AUTOMATION_CHANNEL_IDS.indexOf(b.id as any))
})

async function load() {
  loading.value = true
  try {
    const [list, ac, acc] = await Promise.all([
      api.listProviders(), api.autoclawAccounts(), api.accountAccounts(),
    ])
    providers.value = list
    const am: Record<number, AutoClawState> = {}
    for (const a of ac.accounts || []) am[a.provider_id] = a
    acStates.value = am
    const nm: Record<number, AccountState> = {}
    for (const a of acc.accounts || []) nm[a.provider_id] = a
    accountStates.value = nm
  } catch (e: any) {
    toast(e.message || '加载授权渠道失败', 'error')
  } finally {
    loading.value = false
  }
}
onMounted(load)

function hostOf(u: string): string {
  try { return new URL(u).host } catch { return u }
}
function channelsOf(p: ProviderPreset): Provider[] {
  const want = hostOf(p.base_url)
  return (providers.value || []).filter((x) => {
    if (x.kind !== p.kind) return false
    const urls = x.base_urls || []
    if (!urls.length) return x.kind === 'autoclaw'
    return urls.some((u) => hostOf(u) === want)
  })
}
function loggedIn(x: Provider): boolean {
  if (x.kind === 'autoclaw') return !!acStates.value[x.id]?.logged_in
  return !!accountStates.value[x.id]?.logged_in
}
function statusOf(x: Provider): { label: string; cls: string } {
  if (x.kind === 'autoclaw') {
    const st = acStates.value[x.id]
    if (st?.logged_in) return { label: st.expiring_soon ? '待续期' : '已登录', cls: st.expiring_soon ? 'warn' : 'ok' }
    return { label: st?.need_relogin ? '待登录' : '未登录', cls: 'warn' }
  }
  const st = accountStates.value[x.id]
  if (st?.logged_in) return { label: st.expiring_soon ? '待续期' : '已登录', cls: st.expiring_soon ? 'warn' : 'ok' }
  return { label: '待登录', cls: 'warn' }
}
function accountOf(x: Provider) {
  return x.kind === 'autoclaw' ? acStates.value[x.id] : accountStates.value[x.id]
}
function accountName(x: Provider): string {
  const st = accountOf(x) as { user_name?: string; phone?: string; user_id?: string } | undefined
  return st?.user_name || st?.phone || st?.user_id || ''
}
function canRefresh(x: Provider): boolean {
  if (x.kind === 'autoclaw') return loggedIn(x)
  return !!accountStates.value[x.id]?.can_refresh
}
function kindText(kind: string): string {
  if (kind === 'autoclaw') return '短信登录'
  return '账号授权'
}
function presetReady(p: ProviderPreset): boolean {
  const chs = channelsOf(p)
  return !!chs.length && chs.every(loggedIn)
}
function modeText(p: ProviderPreset): string {
  if (p.kind === 'autoclaw') return '短信验证码'
  return { sms: '短信验证码', device: '设备码 / 授权', browser: '网页内授权', manual: '粘贴凭据' }[(p.login_mode || '') as string] || '账号授权'
}

const visible = computed(() => presets.value.filter((p) => {
  if (filter.value === 'ready' && !presetReady(p)) return false
  if (filter.value === 'todo' && presetReady(p)) return false
  const q = query.value.trim().toLowerCase()
  if (!q) return true
  return `${p.name} ${p.short || ''} ${p.credential || ''} ${modeText(p)}`.toLowerCase().includes(q)
}))

const stats = computed(() => {
  const all = presets.value
  return {
    all: all.length,
    ready: all.filter(presetReady).length,
    channels: (providers.value || []).filter((x) => x.kind === 'account' || x.kind === 'autoclaw').length,
  }
})

function openWizard(p: ProviderPreset) {
  if (p.unsupported) {
    toast(`${p.name} 暂不支持：${p.unsupported_reason || '需要请求签名'}`, 'error')
    return
  }
  wizardTarget.value = { preset: p, provider: channelsOf(p)[0] || null }
}

async function pullModels(x: Provider) {
  importing.value = x.id
  try {
    const s: ImportStat = await importModels(x, (id, n) => { modelCount.value[id] = n })
    if (!s.total) { toast('没探测到模型，请先确认凭据/登录', 'error'); return }
    const bits = [`已入模型库 ${s.created} 个（更新 ${s.updated || 0} 个）`]
    if (s.skipped) bits.push(`跳过 ${s.skipped} 个已存在`)
    if (s.failed) bits.push(`失败 ${s.failed}`)
    toast(bits.join('，'))
    await load()
  } catch (e: any) {
    toast(e.message || '拉取失败', 'error')
  } finally {
    importing.value = 0
  }
}

async function refreshAccount(x: Provider) {
  try {
    if (x.kind === 'autoclaw') acStates.value[x.id] = await api.autoclawRefresh(x.id)
    else accountStates.value[x.id] = await api.accountRefresh(x.id)
    toast('令牌已续期')
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  }
}
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>账号自动化</h2>
        <p>上游账号的登录态、保活与定时任务，全部在同一处管理。</p>
      </div>
    </div>

    <div class="seg agg-tabs">
      <button
        v-for="t in TABS"
        :key="t.key"
        type="button"
        class="seg-item"
        :class="{ active: active === t.key }"
        :title="t.desc"
        @click="setTab(t.key)"
      >
        {{ t.label }}
      </button>
    </div>

    <div class="agg-body">
      <template v-if="active === 'channels'">
        <div class="ch-toolbar">
          <div class="acc-search">
            <NavIcon name="search" />
            <input v-model="query" class="input" type="search" placeholder="搜索平台名称或授权方式…" />
          </div>
          <div class="seg">
            <button class="seg-item" :class="{ active: filter === 'all' }" @click="filter = 'all'">全部 {{ stats.all }}</button>
            <button class="seg-item" :class="{ active: filter === 'ready' }" @click="filter = 'ready'">已授权 {{ stats.ready }}</button>
            <button class="seg-item" :class="{ active: filter === 'todo' }" @click="filter = 'todo'">待授权 {{ stats.all - stats.ready }}</button>
          </div>
          <button class="btn btn-sm" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新状态' }}</button>
        </div>

        <div class="ch-stats">
          <div class="stat"><b>{{ stats.all }}</b><span>授权平台</span></div>
          <div class="stat"><b>{{ stats.ready }}</b><span>已授权</span></div>
          <div class="stat"><b>{{ stats.channels }}</b><span>已建渠道</span></div>
        </div>

        <div v-if="!visible.length" class="card empty">
          <div class="big">没有匹配的渠道</div>
          <div>换个关键词，或把筛选切回「全部」。</div>
        </div>
        <div class="acc-grid">
          <div v-for="p in visible" :key="p.id" class="card acc-card">
            <div class="acc-head">
              <div class="acc-title">
                <PresetLogo :id="p.id" :icon="p.icon" :size="22" />
                <RouterLink class="acc-name acc-name-link" :to="`/automation/channel/${p.id}`" :title="`进入 ${p.name} 账号详情`">{{ p.name }}</RouterLink>
                <span class="acc-kind">{{ kindText(p.kind) }}</span>
              </div>
              <span v-if="presetReady(p)" class="acc-badge ok">已授权</span>
              <span v-else-if="channelsOf(p).length" class="acc-badge warn">待授权</span>
            </div>

            <div class="acc-cred">{{ p.credential }}</div>
            <div class="ch-mode">{{ modeText(p) }}</div>

            <div v-if="channelsOf(p).length" class="acc-channels">
              <div v-for="x in channelsOf(p)" :key="x.id" class="acc-ch">
                <span class="acc-ch-name">{{ x.name }}</span>
                <span class="acc-badge" :class="statusOf(x).cls">{{ statusOf(x).label }}</span>
                <span
                  v-if="(accountOf(x) as any)?.checkin_supported"
                  class="acc-badge"
                  :class="(accountOf(x) as any)?.checkin_today ? 'ok' : ''"
                  :title="(accountOf(x) as any)?.checkin_detail || '每日签到'"
                >{{ (accountOf(x) as any)?.checkin_today ? '已签' : '签到' }}</span>
                <span v-if="accountName(x)" class="acc-ch-meta">{{ accountName(x) }}</span>
                <button class="btn btn-xs btn-text" :disabled="importing === x.id" @click="pullModels(x)">
                  {{ importing === x.id ? '拉取中…' : '拉取' }}
                </button>
                <button
                  v-if="canRefresh(x)"
                  class="btn btn-xs btn-text"
                  @click="refreshAccount(x)"
                >续期</button>
                <span class="acc-ch-meta">
                  {{ modelCount[x.id] ? `${modelCount[x.id]} 模型` : `已绑 ${x.model_count || 0} 模型` }}
                </span>
              </div>
            </div>
            <div v-else class="acc-empty">还没接入，点下面按钮开始</div>

            <div class="acc-foot">
              <template v-if="channelsOf(p).length">
                <RouterLink class="btn btn-sm btn-primary" :to="`/automation/channel/${p.id}`">账号详情 →</RouterLink>
                <button class="btn btn-sm btn-ghost" @click="openWizard(p)">重新授权</button>
              </template>
              <button v-else class="btn btn-sm btn-primary" @click="openWizard(p)">一键接入</button>
              <RouterLink class="acc-link" to="/connect?tab=account">去接入页 ↗</RouterLink>
            </div>
          </div>
        </div>

        <AccountWizard
          v-if="wizardTarget"
          :preset="wizardTarget.preset"
          :provider="wizardTarget.provider"
          @close="wizardTarget = null"
          @saved="load"
        />
      </template>
      <KeepAlive v-else>
        <WorkBuddy v-if="active === 'workbuddy'" />
        <Trae v-else />
      </KeepAlive>
    </div>
  </div>
</template>

<style scoped>
/* 子页面自带页头，聚合页的 tab 已承担上下文，隐藏避免重复 */
.agg-body :deep(.page-head) { display: none; }
.agg-body :deep(.page-head + *) { margin-top: 0; }
/* 分段控件本体在 design.css（唯一来源），这里只补聚合页需要的下间距 */
.agg-tabs { margin-bottom: 16px; }

.ch-toolbar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 12px; }
.acc-search { display: flex; align-items: center; gap: 6px; color: var(--text-mute); }
.acc-search .input { width: 240px; }
.ch-stats { display: flex; gap: 10px; flex-wrap: wrap; margin-bottom: 14px; }
.ch-stats .stat { min-width: 110px; padding: 10px 14px; border: 1px solid var(--hairline); border-radius: 9px; background: var(--surface-2); display: flex; flex-direction: column; gap: 2px; }
.ch-stats .stat b { font-size: 19px; line-height: 1.1; }
.ch-stats .stat span { font-size: 12px; color: var(--text-mute); }
.acc-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(330px, 1fr)); gap: 12px; }
.acc-card { padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
.acc-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.acc-title { display: flex; align-items: center; gap: 8px; min-width: 0; }
.acc-name { font-size: 15px; font-weight: 600; }
.acc-name-link { color: inherit; text-decoration: none; }
.acc-name-link:hover { color: var(--accent-text); text-decoration: underline; }
.acc-kind { font-size: 11px; color: var(--text-mute); padding: 1px 6px; border: 1px solid var(--border); border-radius: 5px; white-space: nowrap; }
.acc-badge { font-size: 11px; font-weight: 600; padding: 1px 7px; border-radius: 999px; border: 1px solid var(--border); color: var(--text-mute); white-space: nowrap; }
.acc-badge.ok { color: var(--ok); border-color: color-mix(in srgb, var(--ok) 45%, transparent); background: color-mix(in srgb, var(--ok) 12%, transparent); }
.acc-badge.warn { color: var(--warn); border-color: color-mix(in srgb, var(--warn) 45%, transparent); background: color-mix(in srgb, var(--warn) 12%, transparent); }
.acc-cred { font-size: 13px; color: var(--text-dim); line-height: 1.6; }
.ch-mode { font-size: 11px; color: var(--accent-text); }
.acc-channels { display: flex; flex-direction: column; gap: 8px; }
.acc-ch { border: 1px solid var(--hairline); border-radius: 8px; padding: 9px 11px; background: var(--surface-2); display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; }
.acc-ch-name { font-weight: 600; font-size: 13px; }
.acc-ch-meta { font-size: 11px; color: var(--text-mute); margin-left: auto; }
.btn-xs { padding: 3px 9px; font-size: 13px; border-radius: 6px; }
.acc-empty { font-size: 13px; color: var(--text-mute); padding: 10px 2px; }
.acc-foot { display: flex; align-items: center; gap: 12px; margin-top: auto; padding-top: 4px; }
.acc-link { font-size: 13px; color: var(--accent-text); }
.card.empty { padding: 28px; text-align: center; color: var(--text-mute); }
.card.empty .big { font-size: 15px; font-weight: 600; color: var(--text); margin-bottom: 6px; }
@media (max-width: 640px) { .acc-grid { grid-template-columns: 1fr; } .acc-search .input { width: 100%; } }
</style>
