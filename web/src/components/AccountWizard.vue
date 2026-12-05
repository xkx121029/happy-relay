<script setup lang="ts">
// 账号授权统一向导（接入页 / 账号自动化页共用）。
// 一个弹窗走完：短信验证码 / 设备码授权 / 网页内授权 / 粘贴凭据 → 建渠道 →
// 拉模型入库。四种模式的状态机都收在这里，页面只负责传 preset 和已有渠道。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Modal from './Modal.vue'
import {
  api,
  type AccountLoginStart,
  type AccountState,
  type AutoClawState,
  type Provider,
  type ProviderPreset,
} from '../api'
import { providers, toast } from '../store'
import {
  EMBED_DEVICE,
  OAUTH_CHANNELS,
  importModels,
  modeOf,
  type ImportStat,
  type WizardMode,
} from '../accountShared'

const props = defineProps<{
  preset: ProviderPreset
  provider: Provider | null
}>()
const emit = defineEmits<{ (e: 'close'): void; (e: 'saved'): void }>()

// 本地登录态：仅供本弹窗判断「管理 / 接入」与续期、清除按钮用，
// 令牌本身永远只在服务端。拉到的登录态通过 saved 事件让父页刷新。
const acStates = ref<Record<number, AutoClawState>>({})
const accountStates = ref<Record<number, AccountState>>({})

async function loadStates() {
  try {
    const [ac, acc] = await Promise.all([api.autoclawAccounts(), api.accountAccounts()])
    const m: Record<number, AutoClawState> = {}
    for (const a of ac.accounts || []) m[a.provider_id] = a
    acStates.value = m
    const n: Record<number, AccountState> = {}
    for (const a of acc.accounts || []) n[a.provider_id] = a
    accountStates.value = n
  } catch { /* 弹窗内不因状态拉取失败而中断 */ }
}
onMounted(loadStates)
// 向导内新建的渠道先记在本地：父组件要等 saved 事件才刷新，期间验证码 /
// 完成登录等步骤都得认得这个 id，否则会报「渠道不存在」。
const localProvider = ref<Provider | null>(props.provider)
watch(() => props.provider?.id, (id) => {
  if (id && id !== localProvider.value?.id) localProvider.value = props.provider
})

interface Wizard {
  mode: WizardMode
  isAutoClaw: boolean
  embed: boolean
  step: 'input' | 'verify' | 'wait' | 'done'
  busy: boolean
  err: string
  phone: string
  code: string
  countdown: number
  deviceStarted: boolean
  authUrl: string
  userCode: string
  polling: boolean
  interval: number
  browserToken: string
  browserURL: string
  browserHint: string
  fields: Record<string, string>
  apiKey: string
  result?: ImportStat
}

const wizard = ref<Wizard | null>(null)
let wTimer: ReturnType<typeof setInterval> | undefined

function stopWTimer() {
  if (wTimer) {
    clearInterval(wTimer)
    wTimer = undefined
  }
}
onUnmounted(stopWTimer)

function open() {
  stopWTimer()
  const p = props.preset
  const mode = modeOf(p)
  const fields: Record<string, string> = {}
  for (const f of p.credential_fields || []) fields[f.key] = ''
  wizard.value = {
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
    browserToken: '',
    browserURL: '',
    browserHint: '',
    fields,
    apiKey: '',
  }
}
open()

function close() {
  stopWTimer()
  emit('close')
}

// 渠道不存在时按预设自动建一个，拿到 id 后所有登录/凭据操作都挂在它上面。
async function ensureProvider(w: Wizard, apiKeys?: string[]): Promise<Provider> {
  if (props.provider) return props.provider
  const p = props.preset
  const saved = await api.saveProvider({
    name: p.name,
    kind: p.kind,
    base_urls: [p.base_url],
    api_keys: apiKeys || [],
    headers: p.headers || {},
    models_path: p.models_path || '',
    account_channel: p.account_channel || '',
    no_version_path: !!p.no_version_path,
    strategy: 'failover',
    timeout_sec: 0,
    enabled: true,
    remark: p.note || p.credential || '',
  })
  providers.value = [...(providers.value || []), saved]
  localProvider.value = saved
  return saved
}

function currentProvider(): Provider | null {
  return localProvider.value
}

// sms 第一步（发码）/ device 第一步（建设备码）/ key 第一步（建渠道+验证）：先确保渠道存在。
async function wizardStart() {
  const w = wizard.value
  if (!w) return
  w.err = ''
  if (w.mode === 'sms' && !w.phone.trim()) {
    w.err = '请先填手机号'
    return
  }
  if (w.mode === 'key' && !props.provider && !w.apiKey.trim() && !props.preset.no_key && props.preset.vendor_kind !== 'local') {
    w.err = '请填 API 密钥（本地免密钥服务可留空）'
    return
  }
  w.busy = true
  try {
    if (w.mode === 'key') {
      const keys = w.apiKey.trim()
        ? w.apiKey.trim().split(/\s+/).filter(Boolean)
        : []
      const x = await ensureProvider(w, keys)
      await afterAuth(w, x)
      return
    }
    const x = await ensureProvider(w)
    if (w.mode === 'sms') {
      if (w.isAutoClaw) {
        await api.autoclawSendCode(x.id, w.phone.trim())
      } else {
        const s = await api.accountLoginStart(x.id, w.phone.trim())
        if (s.mode === 'device') {
          // 预设是 sms 但上游返回设备码：兜底切到 device 流程。
          w.mode = 'device'
          applyDeviceStart(w, s, x)
          return
        }
      }
      w.step = 'verify'
      w.countdown = 60
      startWCountdown(w)
    } else if (w.mode === 'device') {
      const s = await api.accountLoginStart(x.id, '')
      applyDeviceStart(w, s, x)
    } else if (w.mode === 'browser') {
      const s = await api.accountBrowserStart(x.id)
      w.browserToken = s.token
      w.browserURL = s.proxy_url + '?url=' + encodeURIComponent(s.start_url)
      w.browserHint = s.hint
      w.interval = Math.max(2, s.interval || 3)
      w.step = 'wait'
      startBrowserPoll(w, x)
    }
  } catch (e: any) {
    w.err = e.message || '发起失败'
  } finally {
    w.busy = false
  }
}

function applyDeviceStart(w: Wizard, s: AccountLoginStart, x: Provider) {
  w.authUrl = s.auth_url || ''
  w.userCode = s.user_code || ''
  w.interval = Math.max(3, s.interval || 5)
  w.deviceStarted = true
  w.step = 'wait'
  startDevicePoll(w, x)
}

function startWCountdown(w: Wizard) {
  stopWTimer()
  wTimer = setInterval(() => {
    w.countdown--
    if (w.countdown <= 0) stopWTimer()
  }, 1000)
}

function startDevicePoll(w: Wizard, x: Provider) {
  stopWTimer()
  w.polling = true
  wTimer = setInterval(async () => {
    const cur = wizard.value
    if (!cur || cur !== w) {
      stopWTimer()
      return
    }
    try {
      const r = await api.accountLoginPoll(x.id, '')
      if ('pending' in r && r.pending) return
      stopWTimer()
      w.polling = false
      accountStates.value[x.id] = r as AccountState
      await afterAuth(w, x)
    } catch (e: any) {
      if (e.message?.includes('expired')) {
        stopWTimer()
        w.polling = false
        w.err = '授权已过期，请重新开始'
      }
    }
  }, w.interval * 1000)
}

// browser：用户点「完成登录」时主动查一次（轮询也在跑，这里加速）。
async function wizardBrowserConfirm() {
  const w = wizard.value
  const x = currentProvider()
  if (!w || !x) return
  w.busy = true
  w.err = ''
  try {
    const r = await api.accountBrowserPoll(x.id)
    if ('pending' in r && r.pending) {
      w.err = r.hint || `还没抓到登录态（已捕获 ${r.cookies} 项 Cookie），请确认已在内嵌页面完成登录`
      return
    }
    accountStates.value[x.id] = r as AccountState
    await afterAuth(w, x)
  } catch (e: any) {
    w.err = e.message || '登录态检测失败'
  } finally {
    w.busy = false
  }
}

function startBrowserPoll(w: Wizard, x: Provider) {
  stopWTimer()
  w.polling = true
  wTimer = setInterval(async () => {
    const cur = wizard.value
    if (!cur || cur !== w) {
      stopWTimer()
      return
    }
    try {
      const r = await api.accountBrowserPoll(x.id)
      if ('pending' in r && r.pending) return
      stopWTimer()
      w.polling = false
      accountStates.value[x.id] = r as AccountState
      await afterAuth(w, x)
    } catch { /* 临时错误继续轮询 */ }
  }, w.interval * 1000)
}

// sms 第二步：提交验证码，成功后自动拉模型入库。
async function wizardVerify() {
  const w = wizard.value
  const x = currentProvider()
  if (!w || !x) return
  if (!w.code.trim()) {
    w.err = '请填验证码'
    return
  }
  w.err = ''
  w.busy = true
  try {
    if (w.isAutoClaw) {
      acStates.value[x.id] = await api.autoclawLogin(x.id, w.phone.trim(), w.code.trim())
    } else {
      const r = await api.accountLoginPoll(x.id, w.code.trim())
      if ('pending' in r && r.pending) {
        w.err = '验证未通过，请重试'
        return
      }
      accountStates.value[x.id] = r as AccountState
    }
    await afterAuth(w, x)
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
  for (const f of props.preset.credential_fields || []) {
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
    await afterAuth(w, x)
  } catch (e: any) {
    w.err = e.message || '保存失败'
  } finally {
    w.busy = false
  }
}

// 授权/凭据成功后统一收尾：停轮询 → 显示完成态 → 拉模型入库。
async function afterAuth(w: Wizard, x: Provider) {
  stopWTimer()
  w.polling = false
  w.step = 'done'
  w.busy = true
  w.err = ''
  try {
    await new Promise((r) => setTimeout(r, 300))
    w.result = await importModels(x)
  } catch (e: any) {
    const msg = e.message || ''
    w.err = '模型拉取失败：' + msg
    // 果办：模型网关的 AppKey/AppSecret 由服务端「接入模型」端点补发。
    // 首次拉取若撞上凭据尚未落库，自动续期一次（Refresh 会重新拿凭据）再拉。
    if (props.preset.id === 'officeace' && /signature|auth parameter|unauthorized|401|鉴权|签名/i.test(msg)) {
      try {
        await api.accountRefresh(x.id)
        w.result = await importModels(x)
        w.err = ''
      } catch (e2: any) {
        w.err = '模型拉取失败：' + (e2.message || msg)
      }
    }
  } finally {
    w.busy = false
  }
  emit('saved')
}

async function wizardRecheck() {
  const w = wizard.value
  const x = currentProvider()
  if (!w || !x) return
  w.busy = true
  w.err = ''
  try {
    w.result = await importModels(x)
  } catch (e: any) {
    w.err = e.message || '拉取失败'
  } finally {
    w.busy = false
  }
  emit('saved')
}

async function wizardRefresh() {
  const x = currentProvider()
  if (!x) return
  try {
    if (wizard.value?.isAutoClaw) acStates.value[x.id] = await api.autoclawRefresh(x.id)
    else accountStates.value[x.id] = await api.accountRefresh(x.id)
    toast('令牌已续期')
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  }
}

async function wizardLogout() {
  const w = wizard.value
  const x = currentProvider()
  if (!w || !x) return
  const id = x.id
  try {
    if (w.isAutoClaw) acStates.value[id] = await api.autoclawLogout(id)
    else accountStates.value[id] = await api.accountLogout(id)
    w.result = undefined
    w.step = 'input'
    w.err = ''
    w.code = ''
    w.deviceStarted = false
    w.countdown = 0
    for (const f of props.preset.credential_fields || []) w.fields[f.key] = ''
    toast('已清除登录态')
  } catch (e: any) {
    toast(e.message || '清除失败', 'error')
  }
  emit('saved')
}

function openAuth(url: string) {
  if (url) window.open(url, '_blank', 'noopener')
}

function maskPhone(p: string): string {
  return p.length >= 7 ? `${p.slice(0, 3)}****${p.slice(-4)}` : p
}

function isOAuthWizard(): boolean {
  return !!wizard.value && OAUTH_CHANNELS.has(props.preset.id)
}

const wizardTitle = computed(() => {
  const w = wizard.value
  if (!w) return ''
  if (w.step === 'done') return `${props.preset.name} · 接入完成`
  if (w.step === 'verify') return `验证 ${props.preset.name}`
  if (w.step === 'wait') return `授权 ${props.preset.name}`
  if (w.mode === 'key') return `接入 ${props.preset.name}`
  return wizardLoggedIn.value ? `管理 ${props.preset.name}` : `一键接入 ${props.preset.name}`
})

const wizardLoggedIn = computed(() => {
  const x = currentProvider()
  return !!x && (wizard.value?.mode === 'key' || !!acStates.value[x.id]?.logged_in || !!accountStates.value[x.id]?.logged_in)
})
</script>

<template>
  <Modal
    v-if="wizard"
    wide
    :title="wizardTitle"
    :subtitle="preset.credential"
    :busy="wizard.busy"
    @close="close"
  >
    <div v-if="wizard.mode === 'key' || wizard.mode === 'manual'" class="wz-steps">
      <span class="wz-step on"><i>✓</i> 一键接入 · 自动建渠道并导入模型</span>
    </div>
    <div v-else class="wz-steps">
      <span class="wz-step" :class="{ on: wizard.step === 'input' }"><i>1</i> 授权</span>
      <span class="wz-step-line"></span>
      <span class="wz-step" :class="{ on: wizard.step === 'verify' || wizard.step === 'wait' || wizard.step === 'done' }"><i>2</i> 验证</span>
      <span class="wz-step-line"></span>
      <span class="wz-step" :class="{ on: wizard.step === 'done' }"><i>3</i> 模型入库</span>
    </div>

    <div v-if="wizard.err" class="wz-err">{{ wizard.err }}</div>

    <template v-if="wizard.step === 'input' && wizard.mode === 'key'">
      <div class="hint ac-note">
        粘贴 API 密钥（可粘贴多个，空格分隔）。保存后自动建渠道、连通测试并拉取模型入库；密钥只存服务端，不会下发前端。
      </div>
      <div class="field">
        <label>API 密钥{{ preset.no_key || preset.vendor_kind === 'local' ? '（本地/免密钥服务可留空）' : ' *' }}</label>
        <textarea v-model="wizard.apiKey" class="input code" rows="3" placeholder="sk-..." autocomplete="off" />
      </div>
      <div class="field">
        <label>入口地址（可选，默认用官方地址）</label>
        <input class="input code" :value="preset.base_url" disabled />
        <div class="hint">如需自定义入口，请到「渠道」页编辑该渠道。</div>
      </div>
    </template>

    <template v-else-if="wizard.step === 'input' && wizard.mode === 'sms'">
      <div class="hint ac-note">填手机号收验证码。登录后本页会自动建渠道、拉模型、入库，不用做任何别的事。</div>
      <div class="field">
        <label>手机号</label>
        <input v-model="wizard.phone" class="input" placeholder="11 位手机号" autocomplete="tel" @keyup.enter="wizardStart" />
      </div>
    </template>

    <template v-else-if="wizard.step === 'input' && wizard.mode === 'device'">
      <div class="hint ac-note">
        {{ isOAuthWizard()
          ? '点「开始授权」打开官方登录页，用你的账号登录并同意授权；本页会自动获取凭据、拉取模型。'
          : '点「开始授权」生成授权码。' + (wizard.embed ? '官方授权页会内嵌在弹窗里，在本页点确认即可。' : '需在官方授权页确认（本页会自动等待，完成后自动拉取模型）。') }}
      </div>
      <div class="wz-mode-badge">{{ isOAuthWizard() ? '账号授权 · 登录后本页自动获取凭据' : '设备码扫码授权 · 本页自动等待结果' }}</div>
    </template>

    <template v-else-if="wizard.step === 'input' && wizard.mode === 'browser'">
      <div class="hint ac-note">
        点「打开登录页」后，官方登录页会内嵌在弹窗里（经本站同源代理）。用你的账号正常登录，登录成功后点「完成登录」，本页会自动抓登录态、换取凭据、拉取模型。
      </div>
      <div class="wz-mode-badge">网页内授权 · 无需手动复制 Cookie</div>
    </template>

    <template v-else-if="wizard.step === 'input'">
      <div class="hint ac-note">
        在官方客户端 / 网页登录后，按下面字段粘贴凭据。保存后本页会自动建渠道、拉模型、入库；凭据只存服务端，不会下发前端。
      </div>
      <div v-for="f in preset.credential_fields || []" :key="f.key" class="field">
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

    <template v-else-if="wizard.step === 'wait'">
      <template v-if="wizard.mode === 'browser'">
        <div class="hint account-auth-hint">{{ wizard.browserHint }}</div>
        <iframe
          v-if="wizard.browserURL"
          :src="wizard.browserURL"
          class="wz-iframe"
          referrerpolicy="no-referrer"
          allow="clipboard-write"
        ></iframe>
        <div class="account-poll-status">
          <span class="account-spinner" :class="{ active: wizard.polling }"></span>
          {{ wizard.polling ? '正在等待登录态…（登录后自动继续）' : '检测已暂停' }}
        </div>
      </template>
      <template v-else>
        <div v-if="wizard.userCode" class="account-user-code">授权码：<strong>{{ wizard.userCode }}</strong></div>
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
          <div class="hint account-auth-hint">该平台的官方页面禁止内嵌，请点下面按钮在新标签完成授权；回到本页后会自动继续。</div>
          <button class="btn btn-sm" @click="openAuth(wizard.authUrl)">打开官方授权页 ↗</button>
        </template>
        <div class="account-poll-status">
          <span class="account-spinner" :class="{ active: wizard.polling }"></span>
          {{ wizard.polling ? '等待授权确认…（完成后自动拉取模型）' : '轮询已暂停' }}
        </div>
      </template>
    </template>

    <template v-else-if="wizard.step === 'done'">
      <div class="wz-done">
        <div class="wz-done-icon">✓</div>
        <div class="wz-done-title">接入完成，模型已入模型库</div>
        <div v-if="wizard.result" class="wz-done-stat">
          探测 {{ wizard.result.total }} 个 · 新增 {{ wizard.result.created }} 个 · 更新 {{ wizard.result.updated || 0 }} 个<span v-if="wizard.result.failed"> · 失败 {{ wizard.result.failed }}</span>
        </div>
        <div v-else-if="wizard.busy" class="wz-done-stat">正在拉取模型…</div>
        <div class="wz-done-tip">模型先进「模型库」作候选，不会直接对外开放；到「模型」页用快速建模引用后，客户端才能按名调用。</div>
      </div>
    </template>

    <template #footer>
      <button class="btn btn-ghost" @click="close">关闭</button>
      <template v-if="wizard.step === 'input'">
        <button v-if="wizard.mode === 'manual'" class="btn btn-primary" :disabled="wizard.busy" @click="wizardSaveManual">保存并拉取模型</button>
        <button v-else-if="wizard.mode === 'key'" class="btn btn-primary" :disabled="wizard.busy" @click="wizardStart">
          {{ wizard.busy ? '接入中…' : '接入并拉取模型' }}
        </button>
        <button v-else class="btn btn-primary" :disabled="wizard.busy" @click="wizardStart">
          {{ wizard.mode === 'sms' ? '发送验证码' : '开始授权' }}
        </button>
      </template>
      <button v-else-if="wizard.step === 'verify'" class="btn btn-primary" :disabled="wizard.busy" @click="wizardVerify">登录并拉取模型</button>
      <button v-else-if="wizard.step === 'wait' && wizard.mode === 'browser'" class="btn btn-primary" :disabled="wizard.busy" @click="wizardBrowserConfirm">
        {{ wizard.busy ? '检测中…' : '完成登录' }}
      </button>
      <button v-else-if="wizard.step === 'wait'" class="btn btn-primary" :disabled="wizard.busy" @click="wizardRecheck">已完成授权，拉取模型</button>
      <template v-else-if="wizard.step === 'done'">
        <button
          v-if="wizardLoggedIn && (wizard.isAutoClaw || wizard.mode === 'device' || wizard.mode === 'browser' || wizard.mode === 'manual')"
          class="btn btn-ghost"
          @click="wizardRefresh"
        >续期</button>
        <button class="btn btn-ghost" :disabled="wizard.busy" @click="wizardRecheck">重新拉取</button>
        <button v-if="wizard.mode !== 'key'" class="btn btn-ghost danger" @click="wizardLogout">清除登录</button>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.wz-steps { display: flex; align-items: center; gap: 8px; margin-bottom: 16px; padding: 10px 12px; border-radius: 8px; background: var(--surface-2); }
.wz-step { display: flex; align-items: center; gap: 6px; font-size: 13px; color: var(--text-mute); white-space: nowrap; }
.wz-step i { display: inline-flex; align-items: center; justify-content: center; width: 18px; height: 18px; border-radius: 50%; font-style: normal; font-size: 11px; border: 1px solid var(--border); }
.wz-step.on { color: var(--accent-text); font-weight: 600; }
.wz-step.on i { border-color: var(--accent-text); background: color-mix(in srgb, var(--accent-text) 14%, transparent); }
.wz-step-line { flex: 1; height: 1px; background: var(--hairline); }
.wz-err { font-size: 13px; line-height: 1.5; color: var(--danger); background: color-mix(in srgb, var(--danger) 9%, transparent); border: 1px solid color-mix(in srgb, var(--danger) 30%, transparent); border-radius: 8px; padding: 8px 10px; margin-bottom: 12px; }
.wz-mode-badge { font-size: 13px; color: var(--text-dim); padding: 8px 11px; border: 1px dashed var(--border); border-radius: 8px; text-align: center; }
.wz-iframe { width: 100%; height: 430px; border: 1px solid var(--border); border-radius: 8px; background: var(--surface-2); }
.wz-iframe-tip { margin-top: 8px; }
.wz-done { text-align: center; padding: 18px 12px 8px; }
.wz-done-icon { width: 46px; height: 46px; margin: 0 auto 12px; border-radius: 50%; display: flex; align-items: center; justify-content: center; font-size: 28px; color: var(--ok); background: color-mix(in srgb, var(--ok) 14%, transparent); border: 1px solid color-mix(in srgb, var(--ok) 40%, transparent); }
.wz-done-title { font-size: 15px; font-weight: 600; margin-bottom: 6px; }
.wz-done-stat { font-size: 13px; color: var(--text-dim); margin-bottom: 8px; }
.wz-done-tip { font-size: 13px; color: var(--text-mute); }
.account-user-code { font-size: 15px; padding: 12px 14px; margin-bottom: 10px; border-radius: 8px; background: color-mix(in srgb, var(--accent-text) 10%, transparent); border: 1px solid color-mix(in srgb, var(--accent-text) 26%, transparent); }
.account-user-code strong { font-family: var(--mono, monospace); font-size: 20px; letter-spacing: 2px; }
.account-auth-hint { margin-bottom: 10px; }
.account-poll-status { display: flex; align-items: center; gap: 8px; margin-top: 14px; font-size: 13px; color: var(--text-dim); }
.account-spinner { width: 12px; height: 12px; border-radius: 50%; border: 2px solid var(--border); border-top-color: var(--accent-text); }
.account-spinner.active { animation: account-spin 0.8s linear infinite; }
@keyframes account-spin { to { transform: rotate(360deg); } }
.login-code-row { display: flex; gap: 8px; }
.login-code-row .input { flex: 1; }
.danger { color: var(--danger); }
.input-secret { font-family: var(--mono, monospace); letter-spacing: 0.3px; }
.ac-note { padding: 9px 11px; border-radius: 8px; background: color-mix(in srgb, var(--accent-text) 9%, transparent); border: 1px solid color-mix(in srgb, var(--accent-text) 24%, transparent); margin-bottom: 12px; }
</style>
