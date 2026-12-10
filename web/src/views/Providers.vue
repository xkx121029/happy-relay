<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import BatchBar from '../components/BatchBar.vue'
import { useBatch } from '../batch'
import Modal from '../components/Modal.vue'
import Select from '../components/Select.vue'
import AddProvider from '../components/AddProvider.vue'
import PresetLogo from '../components/PresetLogo.vue'
import { logoForName, logoForKind } from '../logo'
import { api, type AutoClawState, type ProbeModel, type ProbeResult, type Provider, type ProviderHealth, type ProviderPreset, type RelayProxy, type WBCredImportResult } from '../api'
import WbCreditsCard from '../components/WbCreditsCard.vue'
import { confirmDialog, providers, state, toast } from '../store'
import { capLabel, copyText, kindLabel, proxyHost, proxyScheme, relative, strategyLabel } from '../utils'

const loading = ref(true)
const editing = ref(false)
const showAdd = ref(false)
const saving = ref(false)
const testing = ref(false)
const importing = ref(false)
const health = ref<Record<number, ProviderHealth>>({})

// ---------- AutoGLM 账号授权 ----------
// 与 WorkBuddy 同形态：手机号 + 验证码登录，令牌存服务端 Meta 并由它续期，
// 之后这个渠道就能直接反代模型，不需要用户手填任何密钥。
const acState = ref<AutoClawState | null>(null)
const acPhone = ref('')
const acCode = ref('')
const acBusy = ref(false)
const acCountdown = ref(0)
let acTimer: ReturnType<typeof setInterval> | undefined

async function loadAutoClaw(id: number) {
  try {
    const r = await api.autoclawAccounts()
    const st = (r.accounts || []).find((a) => a.provider_id === id) || null
    acState.value = st
    if (st?.phone) acPhone.value = st.phone
  } catch {
    acState.value = null
  }
}

function startCountdown() {
  acCountdown.value = 60
  if (acTimer) clearInterval(acTimer)
  acTimer = setInterval(() => {
    acCountdown.value--
    if (acCountdown.value <= 0 && acTimer) {
      clearInterval(acTimer)
      acTimer = undefined
    }
  }, 1000)
}

async function acSendCode() {
  if (!form.id) return
  if (!acPhone.value.trim()) {
    toast('请先填写手机号', 'error')
    return
  }
  acBusy.value = true
  try {
    await api.autoclawSendCode(form.id, acPhone.value.trim())
    toast('验证码已发送，请查收短信')
    startCountdown()
  } catch (e: any) {
    toast(e.message || '发送验证码失败', 'error')
  } finally {
    acBusy.value = false
  }
}

async function acLogin() {
  if (!form.id) return
  if (!acCode.value.trim()) {
    toast('请填写验证码', 'error')
    return
  }
  acBusy.value = true
  try {
    acState.value = await api.autoclawLogin(form.id, acPhone.value.trim(), acCode.value.trim())
    acCode.value = ''
    toast('登录成功，令牌已保存并开始自动续期')
  } catch (e: any) {
    toast(e.message || '登录失败', 'error')
  } finally {
    acBusy.value = false
  }
}

async function acRefreshToken() {
  if (!form.id) return
  acBusy.value = true
  try {
    acState.value = await api.autoclawRefresh(form.id)
    toast('令牌已续期')
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  } finally {
    acBusy.value = false
  }
}

async function acLogout() {
  if (!form.id) return
  if (!(await confirmDialog('退出登录会删除已保存的令牌，之后需要重新收验证码。确定退出？'))) return
  acBusy.value = true
  try {
    acState.value = await api.autoclawLogout(form.id)
    toast('已退出登录')
  } catch (e: any) {
    toast(e.message || '退出失败', 'error')
  } finally {
    acBusy.value = false
  }
}
// 逆向 / 聚合类上游（百度 Dumate、小浣熊、MiniMax Agent、AutoGLM）的入口地址与
// 客户端标识头都由客户端写死，手填容易漏；这里一键把整组配置填进表单。
const presetList = computed<ProviderPreset[]>(() => state.meta?.provider_presets || [])
const appliedPreset = ref<ProviderPreset | null>(null)

// 预设来自三个来源：办公客户端逆向模板（vendor_kind 空）+ magpie 搬运的标准化厂商
// （vendor/relay/local/remote）+ magpie 社区插件的订阅账号（subscription）。
// 90+ 条平铺无法用，按来源分组并支持搜索。
const presetQuery = ref('')
const PRESET_GROUP_LABEL: Record<string, string> = {
  office: '办公客户端（逆向接入，需登录令牌）',
  subscription: '订阅账号（买的是会员，凭据来自官方客户端）',
  vendor: '官方厂商（填 API Key 即用）',
  relay: '聚合中转平台（一个 Key 接多个厂商）',
  local: '本地模型服务（本机运行，无需密钥）',
  remote: '远程 magpie 节点',
}
const PRESET_GROUP_ORDER = ['office', 'subscription', 'vendor', 'relay', 'local', 'remote']

const presetGroups = computed(() => {
  const q = presetQuery.value.trim().toLowerCase()
  const buckets: Record<string, ProviderPreset[]> = {}
  for (const p of presetList.value) {
    if (q && ![p.name, p.short, p.id, p.vendor_kind].some((x) => (x || '').toLowerCase().includes(q))) {
      continue
    }
    const key = p.vendor_kind || 'office'
    ;(buckets[key] ||= []).push(p)
  }
  return PRESET_GROUP_ORDER.filter((k) => buckets[k]?.length).map((k) => ({
    key: k,
    label: PRESET_GROUP_LABEL[k] || k,
    items: buckets[k],
  }))
})

function applyPreset(p: ProviderPreset) {
  if (p.unsupported) {
    // 接不了的平台只提示原因，不改表单，避免用户以为配置好了。
    toast(`${p.name} 暂不支持自动接入：${p.unsupported_reason || '需要请求签名'}`, 'error')
    appliedPreset.value = p
    return
  }
  appliedPreset.value = p
  form.name = p.name
  form.kind = p.kind
  form.base_urls = [p.base_url]
  form.no_version_path = !!p.no_version_path
  form.models_path = p.models_path || ''
  form.account_channel = p.account_channel || ''
  form.headers = Object.entries(p.headers || {}).map(([k, v]) => ({ k, v }))
  // 落到备注里，日后在列表页也能看出这个渠道吃的是哪种凭据。
  const bits = [p.credential]
  if (p.models?.length) bits.push(`建议模型：${p.models.join('、')}`)
  if (p.note) bits.push(p.note)
  if (p.signup_url) bits.push(`凭据入口：${p.signup_url}`)
  form.remark = bits.filter(Boolean).join(' · ')
}

// 全部前向代理条目（proxies 表），用于「渠道 → 前向代理」下拉绑定。
const proxies = ref<RelayProxy[]>([])
// 当前编辑中的渠道绑定的前向代理名称（仅展示用）。
const boundProxyName = computed(() => {
  if (!form.forward_proxy_id) return ''
  return proxies.value.find((x) => x.id === form.forward_proxy_id)?.name || ''
})

// 列表里回显某渠道绑定的前向代理名称（找不到就退化为「代理#id」）。
function forwardProxyTag(p: Provider): string {
  if (!p.forward_proxy_id) return ''
  return proxies.value.find((x) => x.id === p.forward_proxy_id)?.name || `代理#${p.forward_proxy_id}`
}

// ---------- 批量操作 ----------
const bat = useBatch(
  () => providers.value.map((p: Provider) => p.id),
  (ids, action) => api.batchProviders(ids, action),
  load,
)

const probeOpen = ref(false)
const probeTitle = ref('')
const probeResults = ref<ProbeResult[]>([])
const probeProviderId = ref(0)
const selected = ref<string[]>([])

// 编辑弹窗里回显「当前已配置的代理」（服务端返回的是打码值）。
// 不能把它填进可编辑框，否则用户保存一次就把真口令写成 **** 了。
const currentProxyMask = computed(() => {
  if (!form.id) return ''
  const p = providers.value.find((x: Provider) => x.id === form.id)
  return p?.wb_auth?.proxy || ''
})

// 观察期剩余天数：面板上比一个 RFC3339 时间戳可读得多。
function trialDaysLeft(p: Provider): number {
  const until = p.wb_auth?.trial_until
  if (!until) return 0
  const ms = new Date(until).getTime() - Date.now()
  if (!Number.isFinite(ms) || ms <= 0) return 0
  return Math.ceil(ms / 86400000)
}

interface HeaderRow {
  k: string
  v: string
}

function blank() {
  return {
    id: 0,
    name: '',
    kind: 'openai',
    base_urls: [''],
    api_keys: [''],
    headers: [] as HeaderRow[],
    strategy: 'round_robin',
    timeout_sec: 600,
    enabled: true,
    no_version_path: false,
    models_path: '',
    account_channel: '',
    // 绑定的前向代理 id（proxies 表）；0 表示不绑定，渠道走自己的 base_urls。
    // 绑定后整渠道出口经中继 /p/<slug>，访问密钥由服务端注入，前端不感知。
    forward_proxy_id: 0,
    remark: '',
    // 出口代理：留空走本机直连；填 http://host:port 或 socks5://user:pass@host:port
    // 可让单个账号看起来来自不同网络位置。只对配了它的渠道生效。
    proxy: '',
  }
}

const form = reactive(blank())

const kinds = computed(
  () =>
    state.meta?.kinds || [
      // 兜底列表要与后端 /api/meta 的 kinds 保持一致。
      // 少了 workbuddy 的话，首屏 meta 还没到时用户建不了 WorkBuddy 渠道。
      { value: 'openai', label: 'OpenAI 兼容' },
      { value: 'zhipu', label: '智谱 GLM' },
      { value: 'gemini', label: 'Google Gemini' },
      { value: 'anthropic', label: 'Anthropic Claude' },
      { value: 'template', label: '自定义模板' },
      { value: 'workbuddy', label: 'WorkBuddy 官方' },
    ],
)

const strategies = computed(
  () =>
    state.meta?.strategies || [
      { value: 'round_robin', label: '轮询' },
      { value: 'failover', label: '主备' },
      { value: 'random', label: '随机' },
    ],
)

// 探测到的全部模型（跨入口去重），用于选择与导入。
const allProbeModels = computed<ProbeModel[]>(() => {
  const map = new Map<string, ProbeModel>()
  for (const r of probeResults.value) {
    for (const m of r.models || []) {
      if (!map.has(m.id)) map.set(m.id, m)
    }
  }
  return [...map.values()].sort((a, b) => a.id.localeCompare(b.id))
})

async function load() {
  loading.value = true
  try {
    const [list, healthList, proxyList] = await Promise.all([
      api.listProviders(),
      api.providerHealth(),
      api.listProxies(),
    ])
    providers.value = list
    proxies.value = proxyList
    const map: Record<number, ProviderHealth> = {}
    for (const item of healthList) map[item.provider_id] = item
    health.value = map
  } catch (e: any) {
    toast(e.message || '加载渠道失败', 'error')
  } finally {
    loading.value = false
  }
}

// resetHealth 手动清除某个渠道的熔断状态。
async function resetHealth(p: Provider) {
  try {
    await api.resetProviderHealth(p.id)
    toast(`已恢复渠道「${p.name}」`)
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  }
}

onMounted(() => {
  load()
})

function openCreate() {
  // 「新建渠道」走生产级三选一向导（预设模板 / 反代模板 / 自己填 API）；
  // 多入口×多密钥等高级组合由向导内「高级表单」链接转跳到本页旧表单。
  showAdd.value = true
}

function openAdvancedForm() {
  Object.assign(form, blank())
  form.headers = []
  appliedPreset.value = null
  editing.value = true
}

// 渠道 → 官方 logo 文件名：先按名称识别，认不出按渠道类型兜底
// （workbuddy 系账号全是自定义昵称：wb奶/爷7168/大开心…），最后才走字母头像。
function logoFile(p: { name: string; kind?: string }): string {
  const hit = logoForName(p.name).src || logoForKind(p.kind)?.src || ''
  return hit.replace('/logos/', '').replace(/\.svg$/, '')
}

// 三选一向导里建好渠道后：刷新列表 + 提示。
async function onAddCreated(p: Provider) {
  await load()
  toast(`渠道「${p.name}」已创建`)
}

function openEdit(p: Provider) {
  appliedPreset.value = null
  Object.assign(form, {
    id: p.id,
    name: p.name,
    kind: p.kind,
    base_urls: p.base_urls.length ? [...p.base_urls] : [''],
    api_keys: p.api_keys.length ? [...p.api_keys] : [''],
    headers: Object.entries(p.headers || {}).map(([k, v]) => ({ k, v })),
    strategy: p.strategy,
    timeout_sec: p.timeout_sec,
    enabled: p.enabled,
    no_version_path: p.no_version_path,
    models_path: p.models_path || '',
    account_channel: p.account_channel || '',
    forward_proxy_id: p.forward_proxy_id || 0,
    remark: p.remark,
    // wb_auth.proxy 是打码值（口令变 ****），不能直接回填到可编辑框，
    // 否则一保存就把真口令写成星号；这里留空表示「不修改」。
    proxy: '',
  })
  editing.value = true
  // AutoGLM 渠道额外拉一次登录态（令牌本身不下发，只有登录信息）。
  acState.value = null
  acCode.value = ''
  if (p.kind === 'autoclaw') loadAutoClaw(p.id)
}

function addRow(list: string[]) {
  list.push('')
}
function removeRow(list: string[], i: number) {
  list.splice(i, 1)
  if (list.length === 0) list.push('')
}

function clean(list: string[]) {
  return list.map((s) => s.trim()).filter(Boolean)
}

function buildPayload() {
  const headers: Record<string, string> = {}
  for (const h of form.headers) {
    if (h.k.trim()) headers[h.k.trim()] = h.v.trim()
  }
  return {
    id: form.id || undefined,
    name: form.name.trim(),
    kind: form.kind,
    base_urls: clean(form.base_urls),
    api_keys: clean(form.api_keys),
    headers,
    strategy: form.strategy,
    timeout_sec: Number(form.timeout_sec) || 600,
    enabled: form.enabled,
    no_version_path: form.no_version_path,
    models_path: form.models_path.trim(),
    account_channel: form.account_channel || '',
    forward_proxy_id: form.forward_proxy_id || 0,
    remark: form.remark.trim(),
    // 空串不发：后端用「字段是否存在」区分「不改」与「清空」。
    ...(form.proxy.trim() ? { proxy: form.proxy.trim() } : {}),
  }
}

async function save() {
  if (!form.name.trim()) {
    toast('请填写渠道名称', 'error')
    return
  }
  saving.value = true
  try {
    await api.saveProvider(buildPayload())
    toast('渠道已保存')
    editing.value = false
    await load()
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    saving.value = false
  }
}

async function remove(p: Provider) {
  const ok = await confirmDialog({
    title: '删除渠道',
    message: `确定删除渠道「${p.name}」？仅绑定该渠道的模型会被一并删除，绑定多个渠道的模型会自动摘除它。`,
    confirmText: '删除',
  })
  if (!ok) return
  try {
    await api.deleteProvider(p.id)
    toast('已删除')
    await load()
  } catch (e: any) {
    toast(e.message || '删除失败', 'error')
  }
}

// ---------- 探测与导入 ----------

function selectDefaults() {
  // 默认为「能识别出能力」的模型打勾，未识别的留给用户手动选择。
  selected.value = allProbeModels.value.filter((m) => m.capability).map((m) => m.id)
}

function toggleModel(id: string) {
  const i = selected.value.indexOf(id)
  if (i >= 0) selected.value.splice(i, 1)
  else selected.value.push(id)
}

function selectAll() {
  selected.value = allProbeModels.value.map((m) => m.id)
}

function clearAll() {
  selected.value = []
}

async function testSaved(p: Provider) {
  testing.value = true
  probeProviderId.value = p.id
  probeTitle.value = `获取模型 · ${p.name}`
  probeResults.value = []
  selected.value = []
  probeOpen.value = true
  try {
    const res = await api.testProvider({ id: p.id })
    probeResults.value = res.results || []
    selectDefaults()
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
    probeOpen.value = false
  } finally {
    testing.value = false
  }
}

async function testForm() {
  const urls = clean(form.base_urls)
  if (!urls.length) {
    toast('请先填写入口地址', 'error')
    return
  }
  const key = clean(form.api_keys)[0] || ''
  testing.value = true
  probeProviderId.value = form.id || 0
  probeTitle.value = `获取模型 · ${form.name || '未命名渠道'}`
  probeResults.value = []
  selected.value = []
  probeOpen.value = true
  try {
    const all: ProbeResult[] = []
    for (const url of urls) {
      try {
        const res = await api.testProvider({ kind: form.kind, base_url: url, api_key: key, no_version_path: form.no_version_path })
        all.push(...(res.results || []))
      } catch (e: any) {
        all.push({ url, ok: false, status: 0, latency_ms: 0, detail: e.message || '请求失败' })
      }
    }
    probeResults.value = all
    selectDefaults()
  } finally {
    testing.value = false
  }
}

// resolveImportProviderId 拿到模型要挂载的渠道；从编辑弹窗发起且尚未保存时自动先保存。
async function resolveImportProviderId(): Promise<number> {
  if (probeProviderId.value) return probeProviderId.value
  if (!form.name.trim()) {
    toast('请先填写渠道名称并保存，再加入模型库', 'error')
    return 0
  }
  const saved = await api.saveProvider(buildPayload())
  form.id = saved.id
  probeProviderId.value = saved.id
  await load()
  return saved.id
}

async function importSelected() {
  if (!selected.value.length) {
    toast('请先勾选要入库的模型', 'error')
    return
  }
  importing.value = true
  try {
    const providerID = await resolveImportProviderId()
    if (!providerID) return
    const models = selected.value
      .map((id) => allProbeModels.value.find((m) => m.id === id))
      .filter((m): m is ProbeModel => !!m)
      .map((m) => ({
        model_id: m.id,
        capability: m.capability || 'chat',
        // 把探测到的上下文窗口一并入库，供后续的容量校验与 auto 路由使用。
        context_length: m.context_length || 0,
        // 模态标注（上游官方标注或名字推断）一并入库，建模时会自动带上。
        input_modalities: m.input_modalities || [],
        output_modalities: m.output_modalities || [],
      }))
    const res = await api.importCatalog({ provider_id: providerID, models })
    toast(`已加入模型库：新增 ${res.created} 个，更新 ${res.updated} 个`)
    probeOpen.value = false
    selected.value = []
    await load()
  } catch (e: any) {
    toast(e.message || '加入模型库失败', 'error')
  } finally {
    importing.value = false
  }
}

async function copyKey(k: string) {
  const ok = await copyText(k)
  toast(ok ? '已复制密钥' : '复制失败', ok ? 'success' : 'error')
}

function capBadge(capability: string) {
  return { chat: 'brand', image: 'warn', video: 'ok', embedding: '' }[capability] || ''
}

// ---------- WorkBuddy 官方网页 CLI 授权 ----------

// wbStep: idle 选域 → waiting 等浏览器登录（轮询）→ done 完成。
const wbOpen = ref(false)
const wbStep = ref<'idle' | 'waiting' | 'done'>('idle')
const wbProvider = ref<Provider | null>(null)
const wbRealm = ref<'cn' | 'global'>('cn')
const wbAuthUrl = ref('')
const wbMsg = ref('')
const wbImported = ref(0)
const wbStarting = ref(false)
const wbImportingId = ref(0)
let wbTimer: number | null = null

function wbStopPoll() {
  if (wbTimer) {
    clearInterval(wbTimer)
    wbTimer = null
  }
}

function openWBAuth(p: Provider) {
  wbProvider.value = p
  wbRealm.value = (p.wb_auth?.realm as 'cn' | 'global') || 'cn'
  wbStep.value = 'idle'
  wbAuthUrl.value = ''
  wbMsg.value = ''
  wbImported.value = 0
  wbOpen.value = true
}

function closeWB() {
  wbStopPoll()
  wbOpen.value = false
}

async function wbStart() {
  if (!wbProvider.value) return
  wbStarting.value = true
  try {
    const res = await api.wbAuthStart(wbProvider.value.id, wbRealm.value)
    wbAuthUrl.value = res.auth_url
    wbStep.value = 'waiting'
    wbMsg.value = '等待浏览器登录完成…'
    wbStopPoll()
    wbTimer = window.setInterval(wbPollOnce, 2000)
  } catch (e: any) {
    toast(e.message || '获取授权链接失败', 'error')
  } finally {
    wbStarting.value = false
  }
}

async function wbPollOnce() {
  if (!wbProvider.value) return
  try {
    const res = await api.wbAuthPoll(wbProvider.value.id)
    if (res.status === 'ok') {
      wbStopPoll()
      wbStep.value = 'done'
      const nick = res.account?.nickname || ''
      wbMsg.value = `授权成功${nick ? `：${nick}` : ''}（${res.account?.realm || ''}）`
      wbImported.value = res.imported ?? 0
      if (res.import_error) {
        toast('授权成功，但模型库导入失败：' + res.import_error, 'error')
      } else {
        toast(`授权成功，${res.imported ?? 0} 个官方模型已进模型库（不会自动建对外模型）`, 'success')
      }
      await load()
      wbCard.value?.load(true)
    }
  } catch (e: any) {
    wbStopPoll()
    wbMsg.value = e.message || '轮询失败，请重新获取授权链接'
  }
}

/** 手动重拉官方模型目录（注释与倍率会一并刷新） */
async function wbImport(p: Provider) {
  wbImportingId.value = p.id
  try {
    const res = await api.wbAuthImport(p.id)
    toast(`已拉取 ${res.imported} 个模型到模型库（含注释与倍率）`, 'success')
    await load()
  } catch (e: any) {
    toast(e.message || '拉取模型失败', 'error')
  } finally {
    wbImportingId.value = 0
  }
}

/** 手动触发每日签到（后台每 30 分钟也会自动补签） */
const wbTrialId = ref(0)

// wbTrialDo 触发观察期动作：立即验证 / 清除受限。
// 验证结果是三种状态，必须分开提示，否则用户不知道「失败」和「被封」的区别。
async function wbTrialDo(p: Provider, action: 'verify' | 'clear') {
  wbTrialId.value = p.id
  try {
    const res = await api.wbTrial(p.id, action)
    if (action === 'clear') {
      toast(`已清除「${p.name}」的受限标记`)
    } else if (res.status === 'verified') {
      toast(`「${p.name}」探测通过（${res.model}），已入池参与路由`)
    } else if (res.status === 'restricted') {
      toast(`「${p.name}」被上游判定账号受限：${res.reason || '风控封号'}`, 'error')
    } else {
      toast(`「${p.name}」探测未通过：${res.reason || '未知原因'}（仍留在观察期）`, 'error')
    }
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    wbTrialId.value = 0
  }
}

const wbCheckinId = ref(0)
async function wbCheckin(p: Provider) {
  wbCheckinId.value = p.id
  try {
    const res = await api.wbCheckin(p.id)
    toast(res.status === 'already' ? `今天（${res.date}）已签过到` : `签到成功（${res.date}）`, 'success')
    await load()
    wbCard.value?.load(true)
  } catch (e: any) {
    toast(e.message || '签到失败', 'error')
  } finally {
    wbCheckinId.value = 0
  }
}

// ---------- WorkBuddy 凭据文件导入 ----------
//
// 官方 CLI 会把登录态落成 workbuddy-<uid>.json，直接上传这个文件就能加渠道，
// 省掉「开浏览器点登录」。后端顺序是「先校验令牌、再建渠道」，所以这里
// 只负责读文件 + 预览 + 提交。

const credOpen = ref(false)
const credBusy = ref(false)
const credErr = ref('')

/** 待导入的一条凭据。多选文件时会有一串，逐条独立成败。 */
interface CredItem {
  key: number
  file: string
  text: string
  /** 展示用摘要：账号 · uid · 版本 */
  account: string
  expiry: string
  uid: string
  state: 'ready' | 'busy' | 'ok' | 'fail'
  error: string
  result: WBCredImportResult | null
}

const credItems = ref<CredItem[]>([])
/** 批量导入返回的汇总；有值即表示「已提交过」，弹窗切到结果视图 */
const credSummary = ref<{ created: number; updated: number; failed: number } | null>(null)
let credKey = 0

function openCred() {
  credOpen.value = true
  credItems.value = []
  credErr.value = ''
  credSummary.value = null
}

function closeCred() {
  credOpen.value = false
}

/** 从文件原文里抠出账号与到期时间做预览，读不出来就返回 null（不影响提交）。 */
function previewCredential(text: string): { account: string; expiry: string; uid: string } | null {
  try {
    const d = JSON.parse(text)
    const acc = d.account || {}
    const auth = d.auth || d
    const uid: string = acc.uid || auth.uid || ''
    const nick: string = acc.nickname || auth.nickname || ''
    const domain: string = auth.domain || ''
    const realm = auth.realm === 'global' || /workbuddy\.ai/.test(domain) ? '国际版' : '国内版'
    const exp = Number(auth.expiresAt || 0)
    const expiry = exp > 0 ? new Date(exp * 1000).toLocaleString() : ''
    const account = [nick, uid ? uid.slice(0, 8) + '…' : '', realm].filter(Boolean).join(' · ')
    return { account, expiry, uid }
  } catch {
    return null
  }
}

/**
 * 多选文件：一次读入全部，解析预览后进待导入列表。
 *
 * 同一账号（uid 相同）重复选中只保留一条 —— 双击同一文件、或者同时选了
 * 文件名不同但账号相同的副本时，不该在后端建两条渠道。
 */
async function onCredFiles(e: Event) {
  const input = e.target as HTMLInputElement
  const files = Array.from(input.files || [])
  input.value = '' // 清空，允许重复选同一批文件
  if (!files.length) return
  credErr.value = ''
  credSummary.value = null

  const seen = new Set(credItems.value.map((i) => i.uid).filter(Boolean))
  const skipped: string[] = []
  for (const file of files) {
    if (file.size > 1 << 20) {
      skipped.push(`${file.name}（超过 1MB）`)
      continue
    }
    let text = ''
    try {
      text = await file.text()
    } catch {
      skipped.push(`${file.name}（读取失败）`)
      continue
    }
    const pv = previewCredential(text)
    if (pv?.uid && seen.has(pv.uid)) {
      skipped.push(`${file.name}（账号重复）`)
      continue
    }
    if (pv?.uid) seen.add(pv.uid)
    credItems.value.push({
      key: ++credKey,
      file: file.name,
      text,
      account: pv ? pv.account : '未识别（可能不是凭据文件）',
      expiry: pv?.expiry || '',
      uid: pv?.uid || '',
      state: 'ready',
      error: '',
      result: null,
    })
  }
  if (skipped.length) {
    credErr.value = `已跳过：${skipped.join('、')}`
  }
}

function removeCred(key: number) {
  credItems.value = credItems.value.filter((i) => i.key !== key)
}

/** 待提交的条数（失败过的可以重试） */
const credTodo = computed(() => credItems.value.filter((i) => i.state === 'ready' || i.state === 'fail'))

/**
 * 提交批量导入。
 *
 * 一次请求提交全部，由后端串行处理并逐条回报 —— 前端不做并发，
 * 否则 10 个号同时打上游拉模型目录，最容易触发风控。
 * 后端会按序号给每条排一个错开的改名/活跃时间，这里只负责把结果画出来。
 */
async function submitCred() {
  const todo = credTodo.value
  if (!todo.length) {
    toast('先选至少一个凭据文件', 'error')
    return
  }
  credBusy.value = true
  credErr.value = ''
  credSummary.value = null
  for (const it of todo) {
    it.state = 'busy'
    it.error = ''
  }
  try {
    const res = await api.wbImportCredentialBatch(todo.map((i) => ({ file: i.file, text: i.text })))
    // 后端按提交顺序回报，逐条回填
    todo.forEach((item, idx) => {
      const r = res.items[idx]
      if (!r) {
        item.state = 'fail'
        item.error = '服务端未返回这一条的结果'
        return
      }
      if (r.ok && r.result) {
        item.state = 'ok'
        item.result = r.result
      } else {
        item.state = 'fail'
        item.error = r.error || '导入失败'
      }
    })
    credSummary.value = { created: res.created, updated: res.updated, failed: res.failed }
    const msg = `导入完成：新建 ${res.created}，更新 ${res.updated}，失败 ${res.failed}`
    toast(msg, res.failed ? 'error' : 'success')
    await load()
    wbCard.value?.load(true)
  } catch (e: any) {
    credErr.value = e.message || '批量导入失败'
    for (const it of todo) {
      if (it.state === 'busy') it.state = 'ready'
    }
  } finally {
    credBusy.value = false
  }
}

/** 结果行的状态标签 */
function credStateLabel(it: CredItem) {
  if (it.state === 'busy') return { text: '导入中…', cls: 'warn' }
  if (it.state === 'ok') return { text: it.result?.created ? '已创建' : '已更新', cls: 'ok' }
  if (it.state === 'fail') return { text: '失败', cls: 'danger' }
  return { text: '待导入', cls: '' }
}

// ---------- WorkBuddy 积分总览 + 签到（统一卡片组件，首页/渠道页共用） ----------

const wbCard = ref<InstanceType<typeof WbCreditsCard> | null>(null)

/** 北京时区今天的日期串（与后端 last_checkin 口径一致） */
function wbToday() {
  const d = new Date()
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

function wbCheckedToday(p: Provider) {
  return p.wb_auth?.last_checkin === wbToday()
}

/** 授权状态三态：已授权 / 授权失效（上游作废 refresh token）/ 未授权 */
function wbAuthBadgeText(p: Provider) {
  if (p.wb_auth?.auth_invalid) return '授权失效 · 需重新授权'
  if (p.wb_auth?.authorized) {
    const who = p.wb_auth?.nickname || (p.wb_auth?.realm === 'global' ? '国际版' : '国内版')
    return `已授权 · ${who}`
  }
  return '未授权'
}

function wbAuthBadgeClass(p: Provider) {
  if (p.wb_auth?.auth_invalid) return 'danger'
  return p.wb_auth?.authorized ? 'ok' : 'warn'
}

function wbAuthBadgeTitle(p: Provider) {
  if (p.wb_auth?.auth_invalid) {
    const when = p.wb_auth?.auth_invalid_at ? `（${p.wb_auth.auth_invalid_at}）` : ''
    const why = p.wb_auth?.auth_invalid_reason ? `原因：${p.wb_auth.auth_invalid_reason}` : ''
    return `上游已作废 refresh token，自动续期已停止${when}。${why} 请在渠道面板重新完成网页 CLI 授权，成功后自动续期会自动恢复。`
  }
  if (p.wb_auth?.authorized) {
    return `账号 ${p.wb_auth?.nickname || p.wb_auth?.uid || ''} · ${p.wb_auth?.realm === 'global' ? '国际版' : '国内版'}`
  }
  return '尚未完成官方网页 CLI 授权'
}

async function wbLogout(p: Provider) {
  const ok = await confirmDialog({
    title: '解除授权',
    message: `确定解除「${p.name}」的 WorkBuddy 官方授权？该渠道绑定的模型将无法继续调用，可随时重新授权。`,
    confirmText: '解除',
  })
  if (!ok) return
  try {
    await api.wbAuthLogout(p.id)
    toast('已解除授权')
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  }
}

onUnmounted(wbStopPoll)
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>渠道</h2>
        <p>
          一个渠道可配置多个入口地址与多个密钥；探测时会自动拉取可用模型并推断能力，加入「模型库」后即可在「模型」里引用。
        </p>
      </div>
      <div class="row">
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-sm" @click="openCred" title="用官方 CLI 的 workbuddy-&lt;uid&gt;.json 直接添加渠道">导入凭据</button>
        <button class="btn btn-primary btn-sm" @click="openCreate">新建渠道</button>
      </div>
    </div>

    <!-- 渠道表格优先：运营页首屏就是渠道本体；积分卡放表格之后 -->
    <div v-if="loading" class="table-wrap">
      <table class="table">
        <tbody>
          <tr v-for="i in 4" :key="i">
            <td v-for="j in 8" :key="j"><div class="skeleton" /></td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else-if="providers.length" class="table-wrap">
      <BatchBar :count="bat.selCount.value" :busy="bat.batchBusy.value" @act="bat.batch" @clear="bat.clearSel" />
      <table class="table">
        <thead>
          <tr>
            <th style="width: 34px"><input type="checkbox" class="row-check" :checked="bat.allSelected.value" :indeterminate="bat.someSelected.value" @change="bat.toggleAll" /></th>
            <th>名称</th>
            <th class="hide-sm">类型</th>
            <th class="hide-sm">入口 / 密钥</th>
            <th class="hide-sm">策略</th>
            <th class="num hide-sm">模型</th>
            <th>健康</th>
            <th class="hide-sm">状态</th>
            <th style="text-align: right">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="p in providers" :key="p.id" :class="{ 'row-selected': bat.sel.value.has(p.id) }">
            <td><input type="checkbox" class="row-check" :checked="bat.sel.value.has(p.id)" @change="bat.toggleSel(p.id)" /></td>
            <td>
              <div class="row" style="font-weight: 600; gap: 6px">
                <PresetLogo :id="p.name" :icon="logoFile(p)" :size="18" />
                <span>{{ p.name }}</span>
                <span
                  v-if="p.kind === 'workbuddy'"
                  class="badge"
                  :class="wbAuthBadgeClass(p)"
                  :title="wbAuthBadgeTitle(p)"
                >
                  <span v-if="p.wb_auth?.authorized && !p.wb_auth?.auth_invalid" class="dot" />
                  {{ wbAuthBadgeText(p) }}
                </span>
                <!-- 账号生命周期状态：受限 > 观察期。两者都不参与生产路由，必须一眼可见 -->
                <span
                  v-if="p.kind === 'workbuddy' && p.wb_auth?.restricted_at"
                  class="badge danger"
                  :title="`上游判定账号受限，已自动摘出路由：${p.wb_auth?.restricted_reason || '风控封号'}（${p.wb_auth.restricted_at}）`"
                >
                  账号受限
                </span>
                <span
                  v-else-if="p.kind === 'workbuddy' && p.wb_auth?.in_trial"
                  class="badge warn"
                  :title="`新账号观察期，暂不参与路由；期间照常自动签到，期满自动探测，通过才入池（截止 ${p.wb_auth?.trial_until}）`"
                >
                  观察期 {{ trialDaysLeft(p) }} 天
                </span>
                <!-- 出口代理：走代理就显示具体地址，没配就明说「直连」。
                     账号级风控看的就是出口 IP，这一列必须一眼可见。 -->
                <span
                  v-if="p.wb_auth?.proxy"
                  class="badge"
                  :class="proxyScheme(p.wb_auth.proxy) === 'socks5' ? 'ok' : ''"
                  :title="`出口代理：${p.wb_auth.proxy}（口令已打码）`"
                >
                  代理 {{ proxyHost(p.wb_auth.proxy) }}
                </span>
                <span
                  v-else-if="p.kind === 'workbuddy' && p.wb_auth?.authorized"
                  class="badge"
                  title="未配置出口代理：该账号的请求走服务器本机 IP"
                >
                  直连
                </span>
                <span
                  v-if="p.forward_proxy_id"
                  class="badge info"
                  :title="`该渠道出口经中继前向代理 /p/ 转发（访问密钥由服务端注入）`"
                >
                  前向代理 {{ forwardProxyTag(p) }}
                </span>
                <!-- 自动禁用：凭据失效/额度耗尽这类「不会自己好」的故障，
                     渠道被摘出路由；巡检探通或点「恢复」后自动解除。 -->
                <span
                  v-if="p.auto_ban"
                  class="badge danger"
                  :title="`已自动禁用（${p.auto_ban.kind === 'quota' ? '额度耗尽' : '凭据失效'}）：${p.auto_ban.reason}（${relative(p.auto_ban.since)}）`"
                >
                  已自动禁用
                </span>
              </div>
              <div v-if="p.remark" class="muted clamp-1 pr-remark" style="font-size: 11px">
                {{ p.remark }}
              </div>
            </td>
            <td class="hide-sm"><span class="badge">{{ kindLabel(p.kind) }}</span></td>
            <td class="muted nowrap hide-sm">{{ p.base_urls.length }} 入口 / {{ p.api_keys.length }} 密钥</td>
            <td class="dim nowrap hide-sm">{{ strategyLabel(p.strategy) }}</td>
            <td class="num dim hide-sm">{{ p.model_count ?? 0 }}</td>
            <td>
              <span v-if="p.auto_ban" class="badge danger" :title="p.auto_ban.reason">已禁用</span>
              <span v-else-if="health[p.id]?.open" class="badge danger" :title="health[p.id]?.last_error">
                熔断 {{ health[p.id]?.remain_sec }}s
              </span>
              <span v-else-if="(health[p.id]?.fails ?? 0) > 0" class="badge warn">
                失败 {{ health[p.id]?.fails }}
              </span>
              <span v-else class="badge ok"><span class="dot" />正常</span>
            </td>
            <td class="hide-sm">
              <span class="badge" :class="p.enabled ? 'ok' : ''">
                <span class="dot" />{{ p.enabled ? '启用' : '停用' }}
              </span>
            </td>
            <td>
              <div class="row" style="justify-content: flex-end; gap: 4px">
                <template v-if="p.kind === 'workbuddy'">
                  <span v-if="p.wb_auth?.authorized && wbCheckedToday(p)" class="badge ok" style="cursor: default" :title="`今日（${wbToday()}）已签到`">
                    <span class="dot" />已签到
                  </span>
                  <button
                    v-else-if="p.wb_auth?.authorized"
                    class="btn btn-sm btn-text"
                    :disabled="wbCheckinId === p.id"
                    :title="p.wb_auth?.last_checkin ? `上次签到：${p.wb_auth.last_checkin}（北京时区）` : '从未签到'"
                    @click="wbCheckin(p)"
                  >
                    {{ wbCheckinId === p.id ? '签到中…' : '签到' }}
                  </button>
                  <button
                    v-if="p.wb_auth?.authorized"
                    class="btn btn-sm btn-text"
                    :disabled="wbImportingId === p.id"
                    @click="wbImport(p)"
                  >
                    {{ wbImportingId === p.id ? '拉取中…' : '拉取模型' }}
                  </button>
                  <button
                    v-if="p.wb_auth?.restricted_at"
                    class="btn btn-sm btn-text"
                    :disabled="wbTrialId === p.id"
                    title="清除受限标记并让它重新参与路由。确认账号已恢复再点。"
                    @click="wbTrialDo(p, 'clear')"
                  >
                    {{ wbTrialId === p.id ? '处理中…' : '清除受限' }}
                  </button>
                  <button
                    v-else-if="p.wb_auth?.authorized && p.wb_auth?.in_trial"
                    class="btn btn-sm btn-text"
                    :disabled="wbTrialId === p.id"
                    title="立刻做一次上线探测：通过就提前结束观察期入池，返回「账号受限」则标记摘出"
                    @click="wbTrialDo(p, 'verify')"
                  >
                    {{ wbTrialId === p.id ? '探测中…' : '立即验证' }}
                  </button>
                  <button class="btn btn-sm btn-text" @click="openWBAuth(p)">
                    {{ p.wb_auth?.authorized ? '重新授权' : '官方授权' }}
                  </button>
                  <button v-if="p.wb_auth?.authorized" class="btn btn-sm btn-text" @click="wbLogout(p)">
                    解除授权
                  </button>
                </template>
                <button v-else class="btn btn-sm btn-text" @click="testSaved(p)">获取模型</button>
                <button v-if="health[p.id]?.open || p.auto_ban" class="btn btn-sm btn-text" @click="resetHealth(p)">
                  恢复
                </button>
                <button class="btn btn-sm btn-text" @click="openEdit(p)">编辑</button>
                <button class="btn btn-sm btn-text" style="color: var(--danger)" @click="remove(p)">
                  删除
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else class="card empty">
      <div class="empty-icon">⇅</div>
      <div class="big">还没有渠道</div>
      <div>先接入一个上游服务商，再在「模型」里把它的模型暴露出去。</div>
      <div class="empty-cta">
        <button class="btn btn-primary btn-sm" @click="openCreate">新建渠道</button>
      </div>
    </div>

    <!-- 编辑弹窗 -->
    <Modal
      v-if="editing"
      wide
      :title="form.id ? '编辑渠道' : '新建渠道'"
      subtitle="入口地址与密钥会做笛卡尔积组合，配合调度策略使用。"
      submit-on-enter
      :busy="saving"
      @submit="save"
      @close="editing = false"
    >
      <div v-if="!form.id" class="hint" style="margin-bottom: 16px">
        <strong>推荐：</strong>常用平台请从<RouterLink to="/connect" style="color: var(--accent-text)">「接入上游」</RouterLink>开始——填 Key 或授权后自动建渠道、拉模型入库，全程一步到位。本表单仅供高级自定义场景（多入口 × 多密钥、调度策略、自定义头）。
      </div>

      <div class="grid cols-2" style="gap: 0 18px">
        <div class="field">
          <label>渠道名称</label>
          <input v-model="form.name" class="input" placeholder="例如：主力中转" />
        </div>
        <div class="field">
          <label>渠道类型</label>
          <Select v-model="form.kind" aria-label="渠道类型">
            <option v-for="k in kinds" :key="k.value" :value="k.value">{{ k.label }}</option>
          </Select>
          <div v-if="kinds.find((k) => k.value === form.kind)?.hint" class="hint">
            {{ kinds.find((k) => k.value === form.kind)?.hint }}
          </div>
        </div>
      </div>

      <div class="field">
        <label>入口地址（Base URL）</label>
        <div v-for="(_, i) in form.base_urls" :key="'u' + i" class="list-row">
          <input v-model="form.base_urls[i]" class="input code" placeholder="https://api.example.com/v1" />
          <button class="btn btn-sm btn-ghost" @click="removeRow(form.base_urls, i)">移除</button>
        </div>
        <button class="btn btn-sm" @click="addRow(form.base_urls)">+ 添加入口</button>
        <div class="hint">OpenAI 兼容类型可只填域名，会自动补 /v1；留空则使用官方默认地址。</div>
      </div>

      <label class="switch" style="margin-top: 4px">
        <input v-model="form.no_version_path" type="checkbox" />
        <span class="track" />
        <span>上游接口无 /v1 版本前缀（如 GitHub Models：<span class="mono">models.inference.ai.azure.com</span>）</span>
      </label>

      <div v-if="form.kind === 'account'" class="field">
        <label>上游实现（account_channel）</label>
        <input v-model="form.account_channel" class="input code" placeholder="autoclaw / dumate / raccoon / qoder …" />
        <div class="hint">对应内置的 12 家上游实现，由「账号渠道」页的上游模板自动填入。</div>
      </div>

      <div class="field">
        <label>模型目录路径（可选）</label>
        <input v-model="form.models_path" class="input code" placeholder="留空按协议默认；如 /api/web/llm/v2/model_catalog" />
        <div class="hint">逆向类上游的模型列表常不在 /v1/models，填这里后「探测」才能拉到真实模型。</div>
      </div>

      <!-- AutoGLM 账号授权：手机号 + 验证码登录，令牌由服务端保存并自动续期 -->
      <div v-if="form.kind === 'autoclaw'" class="ac-box">
        <div class="ac-head">
          <span>账号授权</span>
          <span v-if="acState?.logged_in" class="ac-badge ok">已登录{{ acState.user_name ? ' · ' + acState.user_name : '' }}</span>
          <span v-else-if="acState?.need_relogin" class="ac-badge warn">未登录</span>
          <span v-else class="ac-badge">未登录</span>
        </div>

        <div v-if="!form.id" class="hint">先保存渠道，再回到这里用手机号登录。</div>

        <template v-else>
          <div v-if="acState?.logged_in" class="ac-row">
            <div class="ac-info">
              <div>手机号：<span class="mono">{{ acState.phone || '—' }}</span></div>
              <div v-if="acState.expires_at">
                令牌到期：<span class="mono">{{ acState.expires_at.replace('T', ' ').slice(0, 19) }}</span>
                <span v-if="acState.expiring_soon" class="ac-badge warn" style="margin-left: 6px">即将到期</span>
              </div>
              <div class="hint">服务端每 12 小时自动换发令牌，无需手动维护。</div>
            </div>
            <div class="ac-actions">
              <button class="btn btn-sm" :disabled="acBusy" @click="acRefreshToken">续期</button>
              <button class="btn btn-sm btn-ghost" :disabled="acBusy" @click="acLogout">退出登录</button>
            </div>
          </div>

          <div v-else class="ac-row">
            <div class="ac-form">
              <input v-model="acPhone" class="input" placeholder="手机号" autocomplete="tel" />
              <input v-model="acCode" class="input" placeholder="短信验证码" autocomplete="one-time-code" />
            </div>
            <div class="ac-actions">
              <button class="btn btn-sm btn-ghost" :disabled="acBusy || acCountdown > 0" @click="acSendCode">
                {{ acCountdown > 0 ? `${acCountdown}s 后重发` : '发送验证码' }}
              </button>
              <button class="btn btn-sm btn-primary" :disabled="acBusy" @click="acLogin">登录</button>
            </div>
          </div>
        </template>
      </div>

      <div class="field">
        <label>密钥</label>
        <div v-for="(_, i) in form.api_keys" :key="'k' + i" class="list-row">
          <input v-model="form.api_keys[i]" class="input code" placeholder="sk-..." />
          <button class="btn btn-sm btn-ghost" @click="copyKey(form.api_keys[i])">复制</button>
          <button class="btn btn-sm btn-ghost" @click="removeRow(form.api_keys, i)">移除</button>
        </div>
        <button class="btn btn-sm" @click="addRow(form.api_keys)">+ 添加密钥</button>
      </div>

      <div class="field">
        <label>自定义请求头（可选）</label>
        <div v-for="(h, i) in form.headers" :key="'h' + i" class="list-row">
          <input v-model="h.k" class="input code" placeholder="Header 名" />
          <input v-model="h.v" class="input code" placeholder="值" />
          <button class="btn btn-sm btn-ghost" @click="form.headers.splice(i, 1)">移除</button>
        </div>
        <button class="btn btn-sm" @click="form.headers.push({ k: '', v: '' })">+ 添加请求头</button>
      </div>

      <div class="grid cols-2" style="gap: 0 18px">
        <div class="field">
          <label>调度策略</label>
          <Select v-model="form.strategy" aria-label="调度策略">
            <option v-for="s in strategies" :key="s.value" :value="s.value">{{ s.label }}</option>
          </Select>
          <div class="hint">{{ strategies.find((s) => s.value === form.strategy)?.hint }}</div>
        </div>
        <div class="field">
          <label>单次请求超时（秒）</label>
          <input v-model.number="form.timeout_sec" type="number" min="1" class="input" />
        </div>
      </div>

      <div class="field">
        <label>备注</label>
        <input v-model="form.remark" class="input" placeholder="可选说明" />
      </div>

      <div class="field">
        <label>
          出口代理
          <span class="dim" style="font-weight: 400; margin-left: 6px">可选</span>
        </label>
        <input
          v-model="form.proxy"
          class="input code"
          placeholder="留空 = 本机直连；http://host:port 或 socks5://user:pass@host:port"
        />
        <div class="dim" style="font-size: 11px; margin-top: 4px; line-height: 1.5">
          给这个渠道单独指定出口网络。同一台机器上挂多个账号时，
          每个账号走不同出口能避免「同一 IP 短时间登多个号」这种最明显的批量特征。
          <template v-if="editing && currentProxyMask">
            <br />当前已配置：<code>{{ currentProxyMask }}</code>（留空保存不会改动它）
          </template>
        </div>
      </div>

      <div class="field">
        <label>
          前向代理（中继自托管）
          <span class="dim" style="font-weight: 400; margin-left: 6px">可选</span>
        </label>
        <Select v-model.number="form.forward_proxy_id" aria-label="前向代理" pop-width="460px" wrap>
          <option :value="0">不绑定（渠道走自己的 base_urls）</option>
          <option
            v-for="px in proxies"
            :key="px.id"
            :value="px.id"
            :disabled="!px.enabled"
          >
            {{ px.name }}（/p/{{ px.slug }} → {{ px.target_base }}）{{ px.enabled ? '' : '（已禁用）' }}
          </option>
        </Select>
        <div class="dim" style="font-size: 11px; margin-top: 4px; line-height: 1.5">
          绑定后整渠道出口自动改写为
          <code>https://&lt;中继&gt;/p/{{ proxies.find((x) => x.id === form.forward_proxy_id)?.slug || 'slug' }}</code>，
          访问密钥由服务端注入（前端不感知，也不用在渠道里填 X-Proxy-Key）。
          上游密钥可收口在代理条目里（代理的 api_key 会覆盖渠道密钥）；留空则继续用本渠道的密钥。
          <template v-if="form.forward_proxy_id && boundProxyName">
            <br />当前绑定：<code>{{ boundProxyName }}</code>
          </template>
          <template v-if="!proxies.length">
            <br />还没有前向代理，先到「前向代理」页创建一条。
          </template>
        </div>
      </div>

      <label class="switch">
        <input v-model="form.enabled" type="checkbox" />
        <span class="track" />
        <span>启用该渠道</span>
      </label>

      <template #footer>
        <button class="btn" :disabled="testing" @click="testForm">
          <span v-if="testing" class="spinner" />
          <span v-else>测试并获取模型</span>
        </button>
        <div class="spacer" />
        <button class="btn" @click="editing = false">取消</button>
        <button class="btn btn-primary" :disabled="saving" @click="save">
          {{ saving ? '保存中…' : '保存' }}
        </button>
      </template>
    </Modal>

    <!-- 探测结果 -->
    <Modal
      v-if="probeOpen"
      wide
      :title="probeTitle"
      subtitle="逐个入口地址探测，自动列出可用模型并推断能力，可勾选加入模型库。"
      @close="probeOpen = false"
    >
      <div v-if="testing" class="row"><span class="spinner" /> <span class="muted">正在探测…</span></div>

      <template v-else>
        <div v-if="allProbeModels.length" class="row" style="margin-bottom: 16px">
          <span class="muted">已选 {{ selected.length }} / {{ allProbeModels.length }}</span>
          <button class="btn btn-sm btn-ghost" @click="selectAll">全选</button>
          <button class="btn btn-sm btn-ghost" @click="clearAll">清空</button>
          <div class="spacer" />
          <button class="btn btn-primary btn-sm" :disabled="importing || !selected.length" @click="importSelected">
            {{ importing ? '入库中…' : `加入模型库（${selected.length}）` }}
          </button>
        </div>

        <div style="display: flex; flex-direction: column; gap: 12px">
          <div v-for="(r, i) in probeResults" :key="i" class="card" style="padding: 14px">
            <div class="row" style="justify-content: space-between">
              <span class="mono clamp-1" style="max-width: 60%">{{ r.url }}</span>
              <span class="badge" :class="r.ok ? 'ok' : 'danger'">{{ r.ok ? '正常' : '失败' }}</span>
            </div>
            <div class="muted" style="font-size: 13px; margin-top: 6px">
              {{ r.detail }}
              <span v-if="r.status">· HTTP {{ r.status }}</span>
              <span> · {{ r.latency_ms }} ms</span>
            </div>
            <div v-if="r.models && r.models.length" style="margin-top: 10px; max-height: 240px; overflow: auto">
              <label
                v-for="m in r.models"
                :key="m.id"
                class="model-row"
                :title="m.hint || '未识别到能力特征'"
              >
                <input type="checkbox" :checked="selected.includes(m.id)" @change="toggleModel(m.id)" />
                <span class="mono clamp-1" style="flex: 1; font-size: 13px">{{ m.id }}</span>
                <span class="badge" :class="capBadge(m.capability)">
                  {{ m.capability ? capLabel(m.capability) : '未识别' }}
                </span>
              </label>
            </div>
          </div>
          <div v-if="!probeResults.length" class="muted">暂无结果。</div>
        </div>
      </template>
    </Modal>

    <!-- WorkBuddy 凭据文件导入（支持一次多选，逐个错峰上线） -->
    <Modal
      v-if="credOpen"
      title="从凭据文件添加 WorkBuddy 渠道"
      :subtitle="credSummary
        ? `新建 ${credSummary.created} 个、更新 ${credSummary.updated} 个、失败 ${credSummary.failed} 个`
        : '可一次选多个 workbuddy-<uid>.json：先校验令牌，再建渠道并导入官方模型目录。'"
      @close="closeCred"
    >
      <!-- 选择视图 -->
      <template v-if="!credSummary">
        <div class="field">
          <label>凭据文件</label>
          <div class="row" style="gap: 8px; align-items: center; flex-wrap: wrap">
            <label class="btn btn-sm" style="cursor: pointer">
              选择文件
              <input
                type="file"
                accept=".json,application/json"
                multiple
                style="display: none"
                @change="onCredFiles"
              />
            </label>
            <span class="muted" style="font-size: 13px">
              {{ credItems.length ? `已选 ${credItems.length} 个` : '支持多选，一次导入一批' }}
            </span>
            <button v-if="credItems.length && !credBusy" class="btn btn-sm btn-ghost" @click="credItems = []">
              清空
            </button>
          </div>
          <div class="hint">
            文件里应包含 <span class="mono">account.uid</span> 与
            <span class="mono">auth.accessToken / refreshToken</span>；uid 与到期时间缺失时会从令牌载荷里自动读取。
            新账号会按顺序错开：<b>各自随机等待几分钟后才改名</b>，更晚才发第一条活跃消息。
          </div>
        </div>

        <div v-if="credItems.length" class="cred-list">
          <div v-for="it in credItems" :key="it.key" class="cred-row">
            <div style="min-width: 0; flex: 1">
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <b class="clamp-1" style="max-width: 260px; font-size: 13px">{{ it.file }}</b>
                <span class="badge" :class="credStateLabel(it).cls">
                  <span v-if="credStateLabel(it).cls === 'ok'" class="dot" />
                  {{ credStateLabel(it).text }}
                </span>
              </div>
              <div class="muted" style="font-size: 11px; margin-top: 3px">{{ it.account }}</div>
              <div v-if="it.expiry" class="dim" style="font-size: 11px; margin-top: 2px">
                令牌到期：{{ it.expiry }}
              </div>
              <div v-if="it.error" style="color: var(--danger); font-size: 11px; margin-top: 3px">
                {{ it.error }}
              </div>
            </div>
            <button
              v-if="!credBusy"
              class="btn btn-sm btn-ghost"
              title="从待导入列表移除（不影响已导入的渠道）"
              @click="removeCred(it.key)"
            >
              移除
            </button>
          </div>
        </div>

        <div v-if="credErr" class="card" style="padding: 10px 12px; color: var(--danger); font-size: 13px">
          {{ credErr }}
        </div>
      </template>

      <!-- 结果视图 -->
      <template v-else>
        <div class="cred-list">
          <div v-for="it in credItems" :key="it.key" class="cred-row">
            <div style="min-width: 0; flex: 1">
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <b class="clamp-1" style="max-width: 230px; font-size: 13px">
                  {{ it.result?.name || it.file }}
                </b>
                <span class="badge" :class="credStateLabel(it).cls">
                  <span v-if="credStateLabel(it).cls === 'ok'" class="dot" />
                  {{ credStateLabel(it).text }}
                </span>
                <span v-if="it.result?.schedule" class="badge">
                  {{ it.result.schedule.rename_in_min }} 分钟后改名
                </span>
              </div>
              <div v-if="it.result" class="muted" style="font-size: 11px; margin-top: 4px">
                账号 {{ it.result.account.nickname || '—' }}
                （{{ it.result.account.realm === 'global' ? '国际版' : '国内版' }}）
                · <b>{{ it.result.imported }}</b> 个模型已进模型库
                <template v-if="it.result.credits">· 积分 {{ it.result.credits.remain }}</template>
              </div>
              <div v-if="it.result?.schedule" class="dim" style="font-size: 11px; margin-top: 3px">
                错峰计划：{{ it.result.schedule.rename_in_min }} 分钟后自动改名 ·
                {{ it.result.schedule.active_in_min }} 分钟后首次活跃 ·
                观察期约 {{ it.result.schedule.trial_in_hour }} 小时
              </div>
              <div v-if="it.result?.warning" style="color: var(--warn); font-size: 11px; margin-top: 3px">
                {{ it.result.warning }}
              </div>
              <div v-if="it.error" style="color: var(--danger); font-size: 11px; margin-top: 3px">
                {{ it.error }}
              </div>
            </div>
          </div>
        </div>
      </template>

      <template #footer>
        <div class="spacer" />
        <button class="btn" @click="closeCred">{{ credSummary ? '完成' : '取消' }}</button>
        <button
          v-if="!credSummary"
          class="btn btn-primary"
          :disabled="credBusy || !credItems.length"
          @click="submitCred"
        >
          <span v-if="credBusy" class="spinner" />
          <span v-else>校验并导入 {{ credItems.length ? `(${credItems.length})` : '' }}</span>
        </button>
      </template>
    </Modal>

    <!-- WorkBuddy 官方网页 CLI 授权 -->
    <Modal
      v-if="wbOpen"
      :title="`WorkBuddy 官方授权 · ${wbProvider?.name || ''}`"
      subtitle="浏览器完成官方登录后，自动拿到令牌并拉取模型、注释与倍率。"
      @close="closeWB"
    >
      <div v-if="wbProvider?.wb_auth?.authorized && wbStep === 'idle'" class="card" style="padding: 12px; margin-bottom: 16px">
        <span class="badge ok"><span class="dot" />当前已授权</span>
        <span class="muted" style="margin-left: 8px; font-size: 13px">
          账号 {{ wbProvider?.wb_auth?.nickname || wbProvider?.wb_auth?.uid || '—' }} ·
          {{ wbProvider?.wb_auth?.realm === 'global' ? '国际版' : '国内版' }}
        </span>
      </div>

      <!-- 第一步：选域并获取授权链接 -->
      <template v-if="wbStep === 'idle'">
        <div class="field">
          <label>账号版本</label>
          <Select v-model="wbRealm" aria-label="账号版本">
            <option value="cn">国内版（codebuddy.cn）</option>
            <option value="global">国际版（workbuddy.ai）</option>
          </Select>
          <div class="hint">选错版本会登录到另一个账号体系；重新授权会覆盖旧令牌。</div>
        </div>
        <div class="row" style="justify-content: flex-end; margin-top: 8px">
          <button class="btn btn-primary" :disabled="wbStarting" @click="wbStart">
            <span v-if="wbStarting" class="spinner" />
            <span v-else>获取授权链接</span>
          </button>
        </div>
      </template>

      <!-- 第二步：等待浏览器登录，前端每 2 秒轮询 -->
      <template v-else-if="wbStep === 'waiting'">
        <div class="card" style="padding: 14px">
          <div class="row"><span class="spinner" /> <span>{{ wbMsg || '等待浏览器登录完成…' }}</span></div>
          <div class="hint" style="margin-top: 10px">
            1. 点击下方链接在新窗口打开官方登录页；2. 完成登录后本窗口会自动检测到并继续。
          </div>
          <div class="row" style="margin-top: 10px; gap: 8px">
            <a :href="wbAuthUrl" target="_blank" rel="noopener" class="btn btn-primary btn-sm">打开登录页</a>
            <button
              class="btn btn-sm btn-ghost"
              @click="copyText(wbAuthUrl).then((ok) => toast(ok ? '已复制链接' : '复制失败', ok ? 'success' : 'error'))"
            >
              复制链接
            </button>
          </div>
          <div class="mono clamp-1 muted" style="font-size: 11px; margin-top: 8px; max-width: 100%">
            {{ wbAuthUrl }}
          </div>
        </div>
      </template>

      <!-- 第三步：完成 -->
      <template v-else>
        <div class="card" style="padding: 14px">
          <div class="row"><span class="badge ok"><span class="dot" />授权完成</span></div>
          <div style="margin-top: 8px">{{ wbMsg }}</div>
          <div class="muted" style="font-size: 13px; margin-top: 4px">
            <b>{{ wbImported }}</b> 个官方模型已进「模型库」（含中文注释与倍率）。<br />
            需要对外提供时，去「模型」页点「快速建模」一键把同族上游聚合成对外模型；点渠道上的「拉取模型」可随时刷新目录。
          </div>
        </div>
      </template>

      <template #footer>
        <div class="spacer" />
        <button class="btn" @click="closeWB">{{ wbStep === 'done' ? '完成' : '关闭' }}</button>
      </template>
    </Modal>

    <!-- WorkBuddy 积分总览：放在渠道列表之后，不打抢首屏 -->
    <WbCreditsCard ref="wbCard" @changed="load" />

    <!-- 新增渠道 · 三选一向导（预设模板 / 反代模板 / 自己填 API） -->
    <AddProvider
      v-if="showAdd"
      @close="showAdd = false"
      @advanced="showAdd = false; openAdvancedForm()"
      @created="onAddCreated"
    />
  </div>
</template>

<style scoped>
/* 凭据批量导入的待导入 / 结果列表 */
.cred-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 4px;
  max-height: 46vh;
  overflow-y: auto;
}
.cred-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 9px 11px;
  border: 1px solid var(--line);
  border-radius: 9px;
}

/* 上游平台模板选择区 */
.preset-pick {
  margin-bottom: 16px;
  padding: 10px 12px;
  border: 1px dashed var(--line-strong);
  border-radius: 10px;
  background: var(--fill-quiet);
}
.preset-pick-head {
  font-size: 13px;
  font-weight: 600;
  margin-bottom: 8px;
}
.preset-search {
  width: 100%;
  margin-bottom: 10px;
}
.preset-group + .preset-group {
  margin-top: 10px;
}
.preset-group-title {
  font-size: 11px;
  font-weight: 600;
  color: var(--muted, #8a8f98);
  margin-bottom: 6px;
  letter-spacing: 0.2px;
}
.preset-pick-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.preset-note {
  margin-top: 9px;
  line-height: 1.6;
}

/* AutoGLM 账号授权区 */
.ac-box {
  margin: 4px 0 14px;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--fill-quiet);
}
.ac-head {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
  margin-bottom: 8px;
}
.ac-badge {
  font-size: 11px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--line-strong);
  color: var(--text-mute);
}
.ac-badge.ok {
  color: var(--ok);
  border-color: color-mix(in srgb, var(--ok) 45%, transparent);
  background: color-mix(in srgb, var(--ok) 12%, transparent);
}
.ac-badge.warn {
  color: var(--warn);
  border-color: color-mix(in srgb, var(--warn) 45%, transparent);
  background: color-mix(in srgb, var(--warn) 12%, transparent);
}
.ac-row {
  display: flex;
  align-items: flex-start;
  gap: 14px;
  flex-wrap: wrap;
}
.ac-info {
  flex: 1;
  min-width: 220px;
  font-size: 13px;
  line-height: 1.8;
}
.ac-form {
  flex: 1;
  min-width: 220px;
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}
.ac-actions {
  display: flex;
  gap: 8px;
}

.preset-off {
  opacity: 0.5;
}
.preset-off-tag {
  margin-left: 5px;
  font-size: 11px;
  padding: 0 4px;
  border-radius: 4px;
  border: 1px solid currentColor;
  opacity: 0.75;
}
</style>
