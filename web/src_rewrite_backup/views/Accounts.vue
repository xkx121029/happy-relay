<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import Modal from '../components/Modal.vue'
import {
  api,
  type AutoClawState,
  type Provider,
  type ProviderPreset,
  type AccountState,
  type AccountLoginStart,
} from '../api'
import { providers, state, toast } from '../store'

// 账号渠道页：收纳所有「不是直接填一个 API Key 就能用」的上游——
// 需要手机号登录、网页令牌、Cookie 或客户端标识头的逆向/聚合平台。
//
// 交互原则（一站式向导）：
//   每个平台只有一个「一键接入」入口；点开后在一个弹窗里按模式走完
//   授权 → 自动建渠道 → 拉取模型 → 入库，全程留在本页，不跳出。
//   · sms    —— 手机号 + 短信验证码（AutoGLM / Loomy）
//   · device —— 设备码授权（MiniMax 可 iframe 内嵌；Qoder 官方禁止内嵌，新标签）
//   · manual —— 按字段粘贴凭据（8 家网页/Cookie 类）

const loading = ref(true)
const presets = computed<ProviderPreset[]>(() => state.meta?.provider_presets || [])

// AutoGLM / 账号类渠道的登录态（令牌只存服务端，这里只拿展示字段）。
const acStates = ref<Record<number, AutoClawState>>({})
const accountStates = ref<Record<number, AccountState>>({})
// 每个平台探测到的模型数，用来一眼看出「配好了没有」。
const modelCount = ref<Record<number, number>>({})

async function load() {
  loading.value = true
  try {
    const [list, ac, vg] = await Promise.all([
      api.listProviders(), api.autoclawAccounts(), api.accountAccounts(),
    ])
    providers.value = list
    const acMap: Record<number, AutoClawState> = {}
    for (const a of ac.accounts || []) acMap[a.provider_id] = a
    acStates.value = acMap
    const accountMap: Record<number, AccountState> = {}
    for (const a of vg.accounts || []) accountMap[a.provider_id] = a
    accountStates.value = accountMap
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

// ---------- 平台与渠道的匹配 ----------
function hostOf(u: string): string {
  try {
    return new URL(u).host
  } catch {
    return u
  }
}

// 一个平台下的全部渠道：类型相同且主机对得上（或渠道没填地址，用默认地址的）。
function channelsOf(p: ProviderPreset): Provider[] {
  const want = hostOf(p.base_url)
  return (providers.value || []).filter((x) => {
    if (x.kind !== p.kind) return false
    const urls = x.base_urls || []
    if (!urls.length) return x.kind === p.kind && p.kind === 'autoclaw'
    return urls.some((u) => hostOf(u) === want)
  })
}

function handledCount(p: ProviderPreset): number {
  return channelsOf(p).length
}

function kindLabel(kind: string): string {
  if (kind === 'anthropic') return 'Anthropic 协议'
  if (kind === 'autoclaw') return '账号登录'
  return 'OpenAI 兼容'
}

function loggedIn(x: Provider): boolean {
  if (x.kind === 'autoclaw') return !!acStates.value[x.id]?.logged_in
  return !!accountStates.value[x.id]?.logged_in
}

function statusOf(x: Provider): { label: string; cls: string } {
  if (x.kind === 'autoclaw') {
    const st = acStates.value[x.id]
    if (st?.logged_in) return { label: '已登录', cls: 'ok' }
    if (st?.need_relogin) return { label: '待登录', cls: 'warn' }
    return { label: '未登录', cls: 'warn' }
  }
  if (x.kind === 'account') {
    const st = accountStates.value[x.id]
    if (st?.logged_in) return { label: st.expiring_soon ? '待续期' : '已登录', cls: st.expiring_soon ? 'warn' : 'ok' }
    return { label: '待登录', cls: 'warn' }
  }
  if (!x.enabled) return { label: '已停用', cls: '' }
  return { label: '在池', cls: 'ok' }
}

// 平台下是否所有渠道都已登录（用于卡片顶部的状态徽章）。
function allLoggedIn(p: ProviderPreset): boolean {
  const chs = channelsOf(p)
  return !!chs.length && chs.every(loggedIn)
}

// ---------- 拉取模型并入库 ----------
// 这是「反代」真正落地的一步：探测到的上游模型逐个建成对外模型，
// 之后客户端拿 sk- 密钥按模型名调用走的就是这个账号渠道。
interface ImportStat { created: number; skipped: number; failed: number; total: number }

async function importModels(x: Provider): Promise<ImportStat> {
  const stat: ImportStat = { created: 0, skipped: 0, failed: 0, total: 0 }
  const r = await api.testProvider({ id: x.id })
  const ms = r.results?.[0]?.models || []
  stat.total = ms.length
  modelCount.value[x.id] = ms.length
  if (!ms.length) return stat
  const existing = await api.listModels({ all: true })
  const names = new Set((existing || []).map((m) => m.name))
  for (const m of ms) {
    if (names.has(m.id)) {
      stat.skipped++
      continue
    }
    try {
      await api.saveModel({
        name: m.id,
        upstream_name: m.id,
        capability: m.capability || 'chat',
        provider_id: x.id,
        inputs: [{
          provider_id: x.id,
          upstream_name: m.id,
          input_modalities: m.input_modalities,
          output_modalities: m.output_modalities,
        }],
        config: m.context_length ? { context_length: m.context_length } : {},
        enabled: true,
      })
      stat.created++
      names.add(m.id)
    } catch {
      stat.failed++
    }
  }
  return stat
}

const importing = ref(0)

async function pullModels(x: Provider) {
  importing.value = x.id
  try {
    const s = await importModels(x)
    if (!s.total) {
      toast('没探测到模型，请先确认凭据/登录', 'error')
      return
    }
    const bits = [`已导入 ${s.created} 个模型`]
    if (s.skipped) bits.push(`跳过 ${s.skipped} 个已存在`)
    if (s.failed) bits.push(`失败 ${s.failed}`)
    toast(bits.join('，') + '（模型库可见）')
    await load()
  } catch (e: any) {
    toast(e.message || '拉取失败', 'error')
  } finally {
    importing.value = 0
  }
}

async function toggle(x: Provider) {
  try {
    await api.saveProvider({ ...x, enabled: !x.enabled })
    await load()
    toast(x.enabled ? `已停用「${x.name}」` : `已启用「${x.name}」`)
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  }
}

// ---------- 一站式接入向导 ----------
type WizardMode = 'sms' | 'device' | 'manual'

interface Wizard {
  preset: ProviderPreset
  provider: Provider | null
  mode: WizardMode
  isAutoClaw: boolean
  // device 模式：官方授权页能否 iframe 内嵌（MiniMax 能，Qoder 不能）
  embed: boolean
  step: 'input' | 'verify' | 'wait' | 'done'
  busy: boolean
  err: string
  // sms
  phone: string
  code: string
  countdown: number
  // device
  deviceStarted: boolean
  authUrl: string
  userCode: string
  polling: boolean
  interval: number
  // manual
  fields: Record<string, string>
  // result
  result?: ImportStat
}

// 官方授权页允许 iframe 内嵌的渠道：
//   minimax —— account.minimax.cn 无 X-Frame-Options，实测登录页完整渲染
//   officeace / codearts —— auth.huaweicloud.com / codearts.huaweicloud.com 无 frame-ancestors 限制
// Qoder 的 device/selectAccounts 返回 frame-ancestors 'none'，内嵌白屏，只能新标签。
// trae —— 授权完成后会 redirect 回中转站 callback，在 iframe 内显示完成页也 OK，一并内嵌。
const EMBED_DEVICE = new Set(['minimax', 'officeace', 'codearts', 'trae'])

// 这些是「账号授权」（登录后服务端轮询换凭据），不是「设备码扫码」，文案要区分。
const OAUTH_CHANNELS = new Set(['officeace', 'codearts', 'trae'])

const wizard = ref<Wizard | null>(null)
let wTimer: ReturnType<typeof setInterval> | undefined

function stopWTimer() {
  if (wTimer) {
    clearInterval(wTimer)
    wTimer = undefined
  }
}

onUnmounted(stopWTimer)

function openWizard(p: ProviderPreset) {
  if (p.unsupported) {
    toast(`${p.name} 暂不支持：${p.unsupported_reason || '需要请求签名'}`, 'error')
    return
  }
  stopWTimer()
  const existing = channelsOf(p)[0] || null
  const mode: WizardMode = p.kind === 'autoclaw' ? 'sms' : ((p.login_mode as WizardMode) || 'manual')
  const fields: Record<string, string> = {}
  for (const f of p.credential_fields || []) fields[f.key] = ''
  wizard.value = {
    preset: p,
    provider: existing,
    mode,
    isAutoClaw: p.kind === 'autoclaw',
    embed: mode === 'device' && EMBED_DEVICE.has(p.id),
    step: 'input',
    busy: false,
    err: '',
    phone: '',
    code: '',
    countdown: 0,
    deviceStarted: false,
    authUrl: '',
    userCode: '',
    polling: false,
    interval: 5,
    fields,
  }
}

function closeWizard() {
  stopWTimer()
  wizard.value = null
}

// 渠道不存在时按预设自动建一个，拿到 id 后所有登录/凭据操作都挂在它上面。
async function ensureProvider(w: Wizard): Promise<Provider> {
  if (w.provider) return w.provider
  const p = w.preset
  const saved = await api.saveProvider({
    name: p.name,
    kind: p.kind,
    base_urls: [p.base_url],
    api_keys: [],
    headers: p.headers || {},
    models_path: p.models_path || '',
    account_channel: p.account_channel || '',
    no_version_path: !!p.no_version_path,
    strategy: 'failover',
    timeout_sec: 0,
    enabled: true,
    remark: p.note || p.credential || '',
  })
  w.provider = saved
  providers.value = [...(providers.value || []), saved]
  return saved
}

// sms 第一步（发码）/ device 第一步（建设备码）：先确保渠道存在。
async function wizardStart() {
  const w = wizard.value
  if (!w) return
  w.err = ''
  if (w.mode === 'sms' && !w.phone.trim()) {
    w.err = '请先填手机号'
    return
  }
  w.busy = true
  try {
    const x = await ensureProvider(w)
    if (w.mode === 'sms') {
      if (w.isAutoClaw) {
        await api.autoclawSendCode(x.id, w.phone.trim())
      } else {
        const s = await api.accountLoginStart(x.id, w.phone.trim())
        if (s.mode === 'device') {
          // 预设是 sms 但上游返回设备码：兜底切到 device 流程。
          w.mode = 'device'
          applyDeviceStart(w, s)
          return
        }
      }
      w.step = 'verify'
      w.countdown = 60
      startWCountdown(w)
    } else if (w.mode === 'device') {
      const s = await api.accountLoginStart(x.id, '')
      applyDeviceStart(w, s)
    }
  } catch (e: any) {
    w.err = e.message || '发起失败'
  } finally {
    w.busy = false
  }
}

function applyDeviceStart(w: Wizard, s: AccountLoginStart) {
  w.authUrl = s.auth_url || ''
  w.userCode = s.user_code || ''
  w.interval = Math.max(3, s.interval || 5)
  w.deviceStarted = true
  w.step = 'wait'
  startDevicePoll(w)
}

function startWCountdown(w: Wizard) {
  stopWTimer()
  wTimer = setInterval(() => {
    w.countdown--
    if (w.countdown <= 0) stopWTimer()
  }, 1000)
}

function startDevicePoll(w: Wizard) {
  stopWTimer()
  w.polling = true
  wTimer = setInterval(async () => {
    const cur = wizard.value
    if (!cur || cur !== w || !w.provider) {
      stopWTimer()
      return
    }
    try {
      const r = await api.accountLoginPoll(w.provider.id, '')
      if ('pending' in r && r.pending) return
      stopWTimer()
      w.polling = false
      accountStates.value[w.provider.id] = r as AccountState
      await afterAuth(w)
    } catch (e: any) {
      // pending 之外的临时网络错误忽略，继续轮询；过期则停下来提示。
      if (e.message?.includes('expired')) {
        stopWTimer()
        w.polling = false
        w.err = '授权已过期，请重新开始'
      }
    }
  }, w.interval * 1000)
}

// sms 第二步：提交验证码，成功后自动拉模型入库。
async function wizardVerify() {
  const w = wizard.value
  if (!w || !w.provider) return
  if (!w.code.trim()) {
    w.err = '请填验证码'
    return
  }
  w.err = ''
  w.busy = true
  try {
    if (w.isAutoClaw) {
      acStates.value[w.provider.id] = await api.autoclawLogin(w.provider.id, w.phone.trim(), w.code.trim())
    } else {
      const r = await api.accountLoginPoll(w.provider.id, w.code.trim())
      if ('pending' in r && r.pending) {
        w.err = '验证未通过，请重试'
        return
      }
      accountStates.value[w.provider.id] = r as AccountState
    }
    await afterAuth(w)
  } catch (e: any) {
    w.err = e.message || '登录失败'
  } finally {
    w.busy = false
  }
}

// manual：保存凭据后自动拉模型入库。
async function wizardSaveManual() {
  const w = wizard.value
  if (!w) return
  for (const f of w.preset.credential_fields || []) {
    if (f.required && !w.fields[f.key]?.trim()) {
      w.err = `请填写「${f.label}」`
      return
    }
  }
  w.err = ''
  w.busy = true
  try {
    const x = await ensureProvider(w)
    const st = await api.accountConnect(x.id, w.fields)
    accountStates.value[x.id] = st
    await afterAuth(w)
  } catch (e: any) {
    w.err = e.message || '保存失败'
  } finally {
    w.busy = false
  }
}

// 授权/凭据成功后统一收尾：停轮询 → 显示完成态 → 拉模型入库。
async function afterAuth(w: Wizard) {
  stopWTimer()
  w.polling = false
  w.step = 'done'
  w.busy = true
  w.err = ''
  try {
    // 等一拍，让服务端写完凭据再探测。
    await new Promise((r) => setTimeout(r, 300))
    w.result = await importModels(w.provider!)
  } catch (e: any) {
    w.err = '模型拉取失败：' + (e.message || '')
  } finally {
    w.busy = false
  }
  await load()
}

async function wizardRecheck() {
  const w = wizard.value
  if (!w || !w.provider) return
  w.busy = true
  w.err = ''
  try {
    w.result = await importModels(w.provider)
  } catch (e: any) {
    w.err = e.message || '拉取失败'
  } finally {
    w.busy = false
  }
  await load()
}

async function wizardRefresh() {
  const w = wizard.value
  if (!w || !w.provider) return
  try {
    if (w.isAutoClaw) acStates.value[w.provider.id] = await api.autoclawRefresh(w.provider.id)
    else accountStates.value[w.provider.id] = await api.accountRefresh(w.provider.id)
    toast('令牌已续期')
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  }
}

async function wizardLogout() {
  const w = wizard.value
  if (!w || !w.provider) return
  const id = w.provider.id
  try {
    if (w.isAutoClaw) acStates.value[id] = await api.autoclawLogout(id)
    else accountStates.value[id] = await api.accountLogout(id)
    w.result = undefined
    w.step = 'input'
    w.err = ''
    w.code = ''
    w.deviceStarted = false
    w.countdown = 0
    for (const f of w.preset.credential_fields || []) w.fields[f.key] = ''
    toast('已清除登录态')
  } catch (e: any) {
    toast(e.message || '清除失败', 'error')
  }
  await load()
}

function openAuth(url: string) {
  if (url) window.open(url, '_blank', 'noopener')
}

function maskPhone(p: string): string {
  return p.length >= 7 ? `${p.slice(0, 3)}****${p.slice(-4)}` : p
}

// 账号授权型（vs 设备码扫码）：决定弹窗里的提示文案。
function isOAuthWizard(): boolean {
  const w = wizard.value
  return !!w && OAUTH_CHANNELS.has(w.preset.id)
}

const wizardTitle = computed(() => {
  const w = wizard.value
  if (!w) return ''
  if (w.step === 'done') return `${w.preset.name} · 接入完成`
  if (w.step === 'verify') return `验证 ${w.preset.name}`
  if (w.step === 'wait') return `授权 ${w.preset.name}`
  return w.loggedIn ? `管理 ${w.preset.name}` : `一键接入 ${w.preset.name}`
})

// 供模板判断向导内是否已登录（续期/清除按钮用）。
const wizardLoggedIn = computed(() => {
  const w = wizard.value
  return !!w && !!w.provider && loggedIn(w.provider)
})

// 排序：已接入的排前面，未支持的排最后。
const sortedPresets = computed(() => {
  return [...presets.value].sort((a, b) => {
    const sa = (a.unsupported ? 2 : 0) + (allLoggedIn(a) ? 0 : handledCount(a) > 0 ? 0 : 1)
    const sb = (b.unsupported ? 2 : 0) + (allLoggedIn(b) ? 0 : handledCount(b) > 0 ? 0 : 1)
    return sa - sb
  })
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h2>账号渠道</h2>
        <p class="muted">
          需要登录账号或粘贴令牌的上游（逆向客户端 / 聚合平台）。点「一键接入」在弹窗内完成授权、拉模型、入库，全程不用离开本页。直接填 API Key 的平台请去「渠道」页。
        </p>
      </div>
      <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
    </div>

    <div class="acc-grid">
      <div v-for="p in sortedPresets" :key="p.id" class="card acc-card" :class="{ off: p.unsupported }">
        <div class="acc-head">
          <div class="acc-title">
            <span class="acc-name">{{ p.name }}</span>
            <span class="acc-kind">{{ kindLabel(p.kind) }}</span>
          </div>
          <span v-if="p.unsupported" class="acc-badge warn">暂不支持</span>
          <span v-else-if="allLoggedIn(p)" class="acc-badge ok">已接入</span>
          <span v-else-if="handledCount(p)" class="acc-badge warn">待授权</span>
        </div>

        <div class="acc-cred">{{ p.credential }}</div>

        <div v-if="p.unsupported" class="acc-unsupported">
          {{ p.unsupported_reason }}
        </div>

        <template v-else>
          <div v-if="channelsOf(p).length" class="acc-channels">
            <div v-for="x in channelsOf(p)" :key="x.id" class="acc-ch">
              <span class="acc-ch-name">{{ x.name }}</span>
              <span class="acc-badge" :class="statusOf(x).cls">{{ statusOf(x).label }}</span>
              <span class="acc-ch-meta">
                {{ modelCount[x.id] ? `${modelCount[x.id]} 模型` : `已绑 ${x.model_count || 0} 模型` }}
              </span>
              <button
                class="btn btn-xs btn-ghost"
                :disabled="importing === x.id"
                @click="pullModels(x)"
              >{{ importing === x.id ? '拉取中…' : '拉取' }}</button>
            </div>
          </div>
          <div v-else class="acc-empty">还没接入，点下面按钮开始</div>

          <div class="acc-foot">
            <button class="btn btn-sm btn-primary" @click="openWizard(p)">
              {{ handledCount(p) ? '管理 / 重新授权' : '一键接入' }}
            </button>
            <a v-if="p.signup_url" class="acc-link" :href="p.signup_url" target="_blank" rel="noreferrer">
              获取凭据 ↗
            </a>
          </div>
        </template>
      </div>
    </div>

    <!-- 一站式接入向导 -->
    <Modal
      v-if="wizard"
      wide
      :title="wizardTitle"
      :subtitle="wizard.preset.credential"
      :busy="wizard.busy"
      @close="closeWizard"
    >
      <!-- 步骤指示 -->
      <div class="wz-steps">
        <span class="wz-step" :class="{ on: wizard.step === 'input' }">
          <i>1</i> {{ wizard.mode === 'manual' ? '填凭据' : '授权' }}
        </span>
        <span class="wz-step-line"></span>
        <span class="wz-step" :class="{ on: wizard.step === 'verify' || wizard.step === 'wait' || wizard.step === 'done' }">
          <i>2</i> 验证
        </span>
        <span class="wz-step-line"></span>
        <span class="wz-step" :class="{ on: wizard.step === 'done' }">
          <i>3</i> 模型入库
        </span>
      </div>

      <div v-if="wizard.err" class="wz-err">{{ wizard.err }}</div>

      <!-- 第一步：sms 手机号 -->
      <template v-if="wizard.step === 'input' && wizard.mode === 'sms'">
        <div class="hint ac-note">填手机号收验证码。登录后本页会自动建渠道、拉模型、入库，不用做任何别的事。</div>
        <div class="field">
          <label>手机号</label>
          <input v-model="wizard.phone" class="input" placeholder="11 位手机号" autocomplete="tel" @keyup.enter="wizardStart" />
        </div>
      </template>

      <!-- 第一步：device 设备码 -->
      <template v-else-if="wizard.step === 'input' && wizard.mode === 'device'">
        <div class="hint ac-note">
          {{ isOAuthWizard()
            ? '点「开始授权」打开官方登录页，用你的账号登录并同意授权；本页会自动获取凭据、拉取模型。'
            : '点「开始授权」生成授权码。' + (wizard.embed ? '官方授权页会内嵌在弹窗里，在本页点确认即可。' : '需在官方授权页确认（本页会自动等待，完成后自动拉取模型）。') }}
        </div>
        <div class="wz-mode-badge">{{ isOAuthWizard() ? '账号授权 · 登录后本页自动获取凭据' : '设备码扫码授权 · 本页自动等待结果' }}</div>
      </template>

      <!-- 第一步：manual 凭据字段 -->
      <template v-else-if="wizard.step === 'input'">
        <div class="hint ac-note">
          在官方客户端 / 网页登录后，按下面字段粘贴凭据。保存后本页会自动建渠道、拉模型、入库；凭据只存服务端，不会下发前端。
        </div>
        <div v-for="f in wizard.preset.credential_fields || []" :key="f.key" class="field">
          <label>{{ f.label }}{{ f.required ? ' *' : '' }}</label>
          <input
            v-model="wizard.fields[f.key]"
            class="input code"
            :class="{ 'input-secret': f.secret }"
            :type="f.secret ? 'password' : 'text'"
            :placeholder="f.placeholder || ''"
          />
        </div>
      </template>

      <!-- 第二步：sms 验证码 -->
      <template v-else-if="wizard.step === 'verify'">
        <div class="hint ac-note">验证码已发到 {{ maskPhone(wizard.phone) }}。填入后自动登录、拉模型、入库。</div>
        <div class="field">
          <label>验证码</label>
          <div class="login-code-row">
            <input v-model="wizard.code" class="input" placeholder="6 位短信验证码" autocomplete="one-time-code" @keyup.enter="wizardVerify" />
            <button class="btn btn-sm" :disabled="wizard.busy || wizard.countdown > 0" @click="wizardStart">
              {{ wizard.countdown > 0 ? `${wizard.countdown}s` : '重发' }}
            </button>
          </div>
        </div>
      </template>

      <!-- 第二步：device 等待授权 -->
      <template v-else-if="wizard.step === 'wait'">
        <div v-if="wizard.userCode" class="account-user-code">
          授权码：<strong>{{ wizard.userCode }}</strong>
        </div>

        <template v-if="wizard.embed">
          <iframe
            v-if="wizard.authUrl"
            :src="wizard.authUrl"
            class="wz-iframe"
            referrerpolicy="no-referrer"
            allow="clipboard-write"
          ></iframe>
          <div class="hint wz-iframe-tip">在上面的官方页面登录并确认授权；确认后本页会自动继续，不用回来点按钮。</div>
        </template>
        <template v-else>
          <div class="hint account-auth-hint">
            该平台的官方页面禁止内嵌，请点下面按钮在新标签完成授权；回到本页后会自动继续。
          </div>
          <button class="btn btn-sm" @click="openAuth(wizard.authUrl)">打开官方授权页 ↗</button>
        </template>

        <div class="account-poll-status">
          <span class="account-spinner" :class="{ active: wizard.polling }"></span>
          {{ wizard.polling ? '等待授权确认…（完成后自动拉取模型）' : '轮询已暂停' }}
        </div>
      </template>

      <!-- 第三步：完成 -->
      <template v-else-if="wizard.step === 'done'">
        <div class="wz-done">
          <div class="wz-done-icon">✓</div>
          <div class="wz-done-title">接入完成，模型已入库</div>
          <div v-if="wizard.result" class="wz-done-stat">
            探测 {{ wizard.result.total }} 个 · 新增 {{ wizard.result.created }} 个 · 跳过 {{ wizard.result.skipped }} 个<span v-if="wizard.result.failed"> · 失败 {{ wizard.result.failed }}</span>
          </div>
          <div v-else-if="wizard.busy" class="wz-done-stat">正在拉取模型…</div>
          <div class="wz-done-tip">现在可以用 sk- 密钥按模型名调用了，模型在「模型库」页可见。</div>
        </div>
      </template>

      <template #footer>
        <button class="btn btn-ghost" @click="closeWizard">关闭</button>

        <!-- 第一步 -->
        <template v-if="wizard.step === 'input'">
          <button
            v-if="wizard.mode === 'manual'"
            class="btn btn-primary"
            :disabled="wizard.busy"
            @click="wizardSaveManual"
          >保存并拉取模型</button>
          <button
            v-else
            class="btn btn-primary"
            :disabled="wizard.busy"
            @click="wizardStart"
          >{{ wizard.mode === 'sms' ? '发送验证码' : '开始授权' }}</button>
        </template>

        <!-- sms 第二步 -->
        <button
          v-else-if="wizard.step === 'verify'"
          class="btn btn-primary"
          :disabled="wizard.busy"
          @click="wizardVerify"
        >登录并拉取模型</button>

        <!-- device 第二步：手动确认兜底 -->
        <button
          v-else-if="wizard.step === 'wait'"
          class="btn btn-primary"
          :disabled="wizard.busy"
          @click="wizardRecheck"
        >已完成授权，拉取模型</button>

        <!-- 第三步：完成态操作 -->
        <template v-else-if="wizard.step === 'done'">
          <button
            v-if="wizardLoggedIn && (wizard.isAutoClaw || wizard.mode !== 'manual')"
            class="btn btn-ghost"
            @click="wizardRefresh"
          >续期</button>
          <button class="btn btn-ghost" :disabled="wizard.busy" @click="wizardRecheck">重新拉取</button>
          <button class="btn btn-ghost danger" @click="wizardLogout">清除登录</button>
        </template>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
/* 页面头部沿用全局 .page-head，不再各页自定义，保证全站一致 */
.acc-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(390px, 1fr));
  gap: 14px;
}
.acc-card {
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.acc-card.off {
  opacity: 0.72;
}
.acc-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.acc-title {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}
.acc-name {
  font-size: 15px;
  font-weight: 650;
}
.acc-kind {
  font-size: 11px;
  color: var(--text-mute);
  padding: 1px 6px;
  border: 1px solid var(--border);
  border-radius: 5px;
  white-space: nowrap;
}
.acc-badge {
  font-size: 11px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border);
  color: var(--text-mute);
  white-space: nowrap;
}
.acc-badge.ok {
  color: var(--ok);
  border-color: color-mix(in srgb, var(--ok) 45%, transparent);
  background: color-mix(in srgb, var(--ok) 12%, transparent);
}
.acc-badge.warn {
  color: var(--warn);
  border-color: color-mix(in srgb, var(--warn) 45%, transparent);
  background: color-mix(in srgb, var(--warn) 12%, transparent);
}
.acc-cred {
  font-size: 12.5px;
  color: var(--text-dim);
  line-height: 1.6;
}
.acc-unsupported {
  font-size: 12px;
  line-height: 1.65;
  color: var(--warn);
  background: color-mix(in srgb, var(--warn) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--warn) 26%, transparent);
  border-radius: 8px;
  padding: 8px 10px;
}
.acc-channels {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.acc-ch {
  border: 1px solid var(--border);
  border-radius: 9px;
  padding: 9px 11px;
  background: var(--surface-2);
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
}
.acc-ch-name {
  font-weight: 600;
  font-size: 13px;
}
.acc-ch-meta {
  font-size: 11.5px;
  color: var(--text-mute);
  margin-left: auto;
}
.btn-xs {
  padding: 3px 9px;
  font-size: 12px;
  border-radius: 7px;
}
.acc-empty {
  font-size: 12.5px;
  color: var(--text-mute);
  padding: 10px 2px;
}
.acc-foot {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: auto;
  padding-top: 4px;
}
.acc-link {
  font-size: 12px;
  color: var(--accent-text);
}
.ac-note {
  padding: 9px 11px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-text) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent-text) 24%, transparent);
  margin-bottom: 12px;
}
.login-code-row {
  display: flex;
  gap: 8px;
}
.login-code-row .input {
  flex: 1;
}
.danger {
  color: var(--danger);
}
.input-secret {
  font-family: var(--mono, monospace);
  letter-spacing: 0.3px;
}

/* ---- 向导 ---- */
.wz-steps {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 16px;
  padding: 10px 12px;
  border-radius: 9px;
  background: var(--surface-2);
}
.wz-step {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--text-mute);
  white-space: nowrap;
}
.wz-step i {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  font-style: normal;
  font-size: 11px;
  border: 1px solid var(--border);
}
.wz-step.on {
  color: var(--accent-text);
  font-weight: 600;
}
.wz-step.on i {
  border-color: var(--accent-text);
  background: color-mix(in srgb, var(--accent-text) 14%, transparent);
}
.wz-step-line {
  flex: 1;
  height: 1px;
  background: var(--border);
}
.wz-err {
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--danger);
  background: color-mix(in srgb, var(--danger) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--danger) 30%, transparent);
  border-radius: 8px;
  padding: 8px 10px;
  margin-bottom: 12px;
}
.wz-mode-badge {
  font-size: 12px;
  color: var(--text-dim);
  padding: 8px 11px;
  border: 1px dashed var(--border);
  border-radius: 8px;
  text-align: center;
}
.wz-iframe {
  width: 100%;
  height: 430px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--surface-2);
}
.wz-iframe-tip {
  margin-top: 8px;
}
.wz-done {
  text-align: center;
  padding: 18px 12px 8px;
}
.wz-done-icon {
  width: 46px;
  height: 46px;
  margin: 0 auto 12px;
  border-radius: 50%;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 24px;
  color: var(--ok);
  background: color-mix(in srgb, var(--ok) 14%, transparent);
  border: 1px solid color-mix(in srgb, var(--ok) 40%, transparent);
}
.wz-done-title {
  font-size: 16px;
  font-weight: 650;
  margin-bottom: 6px;
}
.wz-done-stat {
  font-size: 13px;
  color: var(--text-dim);
  margin-bottom: 8px;
}
.wz-done-tip {
  font-size: 12px;
  color: var(--text-mute);
}

/* device 轮询状态 */
.account-user-code {
  font-size: 14px;
  padding: 12px 14px;
  margin-bottom: 10px;
  border-radius: 9px;
  background: color-mix(in srgb, var(--accent-text) 10%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent-text) 26%, transparent);
}
.account-user-code strong {
  font-family: var(--mono, monospace);
  font-size: 17px;
  letter-spacing: 2px;
}
.account-auth-hint {
  margin-bottom: 10px;
}
.account-poll-status {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 14px;
  font-size: 12.5px;
  color: var(--text-dim);
}
.account-spinner {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  border: 2px solid var(--border);
  border-top-color: var(--accent-text);
}
.account-spinner.active {
  animation: account-spin 0.8s linear infinite;
}
@keyframes account-spin {
  to { transform: rotate(360deg); }
}
</style>
