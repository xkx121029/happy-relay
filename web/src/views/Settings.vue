<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import Select from '../components/Select.vue'
import type { IntentConfig, IntentOption, RuntimeOptions, SelfCheck } from '../api'
import { api } from '../api'
import { BG_MODES, applyPrefs, models, panelTitle, state, toast } from '../store'
import { renderMarkdown } from '../utils'

const loading = ref(true)
const saving = ref(false)
const backupBusy = ref(false)
// emailPassSet 表示库里已经存了 SMTP 密码；密码不回传明文，
// 输入框留空 + 这个标记就足以告诉用户「已配置」。
const emailPassSet = ref(false)

// 意图路由单独保存（不在通用 settings 表单里），避免和面板偏好混在一次提交里。
const intent = reactive<IntentConfig>({
  enabled: false, judge_model: 'auto', default_model: 'auto',
  rules: [], prompt: '', max_chars: 1200,
})
const intentModels = ref<IntentOption[]>([])
const intentSaving = ref(false)
const intentTestResult = ref('')

const notifying = ref(false)
const checking = ref(false)
const selfCheck = ref<SelfCheck | null>(null)
const showCheck = ref(false)

// 表单统一用字符串保存，便于直接映射到 settings 表的键值；
// 运行参数留空表示沿用环境变量提供的默认值。
const form = reactive({
  panel_title: '',
  system_model: '',
  auto_force_tier: '',
  auto_exclude_models: '',
  auto_hard_keywords: '',
  default_page: '/',
  theme: 'dark',
  compact: false,
  confirm_danger: true,
  auto_refresh_sec: '0',
  // ---- 背景（毛玻璃的「被模糊物」）----
  bg_mode: 'mesh',
  bg_image: '',
  bg_fit: 'cover',
  bg_blur: 8,
  bg_veil: 38,
  max_log_rows: '',
  log_body: true,
  log_body_limit_kb: '',
  stream_smooth: true,
  stream_rate: '',
  heartbeat_sec: '',
  stream_pad_kb: '',
  reasoning_fallback: true,
  video_poll_sec: '',
  context_policy: 'reject',
  context_safety_percent: '',
  cache_ttl: '',
  request_timeout_sec: '',
  failover_max_providers: '',
  log_retention_days: '',
  alert_enabled: false,
  alert_webhook: '',
  notify_feishu_chat_id: '',
  alert_min_fails: '',
  // ---- Agent ----
  agent_full_access: false,
  // ---- 飞书整合（入站 webhook 桥） ----
  bridge_feishu_enabled: false,
  bridge_feishu_transport: 'ws',
  bridge_feishu_app_id: '',
  bridge_feishu_app_secret: '',
  bridge_feishu_encrypt_key: '',
  bridge_feishu_token: '',
  bridge_feishu_mode: 'agent',
  bridge_feishu_model: '',
  bridge_feishu_key: '',
  bridge_feishu_prompt: '',
  bridge_feishu_history: '',
  // ---- 无人值守 ----
  health_enabled: true,
  health_interval: '',
  health_recover: true,
  auto_disable: true,
  agent_fault_heal: false,
  health_keep: '',
  health_timeout: '',
  report_enabled: false,
  report_hour: '',
  report_weekday: '',
  report_fail_rate: '',
  report_key_days: '',
  balance_mode: 'prefer_healthy',
  balance_bad: '',
  // ---- 无人值守：自动备份 ----
  backup_auto_enabled: false,
  backup_auto_hour: '',
  backup_auto_keep: '',
  // ---- 无人值守：WorkBuddy 模型库自动更新 ----
  wb_catalog_auto: true,
  wb_catalog_interval_h: '',
  email_enabled: false,
  email_host: '',
  email_port: '',
  email_user: '',
  email_pass: '',
  email_from: '',
  email_to: '',
  email_insecure: false,
  public_url: '',
  admin_password: '',
})

const chatModels = computed(() => models.value.filter((m) => m.enabled && m.capability === 'chat'))
const defaults = computed(() => state.meta?.runtime?.defaults)
const effective = computed(() => state.meta?.runtime?.values)

// dirty 用于提示「有改动未保存」，避免用户改完直接关页面。
const snapshot = ref('')
const parsedSnapshot = ref<Record<string, any> | null>(null)
const dirty = computed(() => snapshot.value !== '' && JSON.stringify(form) !== snapshot.value)

// explicitMap 记录哪些 key 在数据库里被显式存过。没显式存过的开关，
// 当前显示的是服务端默认值（可能来自环境变量），给个「默认」标记，
// 避免用户误以为这是自己改过的设置。
const explicitMap = ref<Record<string, boolean>>({})

// inherited 判断某个开关当前值是不是「服务端默认」而非用户显式配置：
// 1) 库里没存过；2) 本地也没改过（form 还等于快照）。
function inherited(key: string): boolean {
  if (explicitMap.value[key]) return false
  if (!parsedSnapshot.value) return true
  return (form as any)[key] === parsedSnapshot.value[key]
}

// dirtySections 列出有未保存改动的分节名，给底部保存条做精确定位提示。
const dirtySections = computed(() => SECTIONS.filter((s) => sectionDirty(s.id)).map((s) => s.label))

function takeSnapshot() {
  snapshot.value = JSON.stringify(form)
  parsedSnapshot.value = JSON.parse(snapshot.value)
}

const pageOptions = [
  { value: '/', label: '概览' },
  { value: '/playground', label: '调试台' },
  { value: '/tasks', label: '任务' },
  { value: '/providers', label: '渠道' },
  { value: '/catalog', label: '模型库' },
  { value: '/models', label: '模型' },
  { value: '/builtin', label: '内置模型' },
  { value: '/keys', label: '秘钥' },
  { value: '/connector', label: '连接器生成器' },
  { value: '/logs', label: '调用日志' },
]

// ---------- 左侧分节 ----------
// 每个 section 对应右侧一块内容；id 同时用于「切换」和「未保存改动」的定位。
type SectionId = 'general' | 'appearance' | 'runtime' | 'unattended' | 'alert' | 'backup'

const SECTIONS: { id: SectionId; label: string; desc: string; icon: string }[] = [
  { id: 'general', label: '通用', desc: '面板标题、系统级 AI、默认落地页', icon: '⚙' },
  { id: 'appearance', label: '外观与体验', desc: '主题、密度、交互确认', icon: '◐' },
  { id: 'runtime', label: '运行参数', desc: '日志、流式、上下文与缓存', icon: '⚡' },
  { id: 'unattended', label: '无人值守', desc: '巡检、自动恢复、日报、再平衡与备份', icon: '◈' },
  { id: 'alert', label: '通知与告警', desc: '飞书 / 企业微信 / 邮件通道', icon: '◔' },
  { id: 'backup', label: '备份与接入', desc: '导出导入、客户端连接信息', icon: '⇅' },
]

const activeSection = ref<SectionId>('general')

// 各分节包含的字段名，用于在左侧标出「这一节有未保存改动」。
const SECTION_KEYS: Record<SectionId, string[]> = {
  general: ['panel_title', 'system_model', 'auto_force_tier', 'auto_exclude_models', 'auto_hard_keywords', 'default_page'],
  appearance: [
    'theme',
    'compact',
    'confirm_danger',
    'auto_refresh_sec',
    'bg_mode',
    'bg_image',
    'bg_fit',
    'bg_blur',
    'bg_veil',
  ],
  runtime: [
    'max_log_rows',
    'video_poll_sec',
    'heartbeat_sec',
    'stream_pad_kb',
    'reasoning_fallback',
    'stream_rate',
    'stream_smooth',
    'log_body',
    'log_body_limit_kb',
    'context_policy',
    'context_safety_percent',
    'cache_ttl',
    'request_timeout_sec',
    'failover_max_providers',
    'log_retention_days',
  ],
  alert: [
    'alert_enabled',
    'alert_webhook',
    'notify_feishu_chat_id',
    'alert_min_fails',
    'bridge_feishu_enabled',
    'bridge_feishu_transport',
    'bridge_feishu_app_id',
    'bridge_feishu_app_secret',
    'bridge_feishu_encrypt_key',
    'bridge_feishu_token',
    'bridge_feishu_mode',
    'bridge_feishu_model',
    'bridge_feishu_key',
    'bridge_feishu_prompt',
    'bridge_feishu_history',
    'email_enabled',
    'email_host',
    'email_port',
    'email_user',
    'email_pass',
    'email_from',
    'email_to',
    'email_insecure',
  ],
  unattended: [
    'health_enabled',
    'health_interval',
    'health_recover',
    'auto_disable',
    'agent_fault_heal',
    'health_keep',
    'health_timeout',
    'report_enabled',
    'report_hour',
    'report_weekday',
    'report_fail_rate',
    'report_key_days',
    'balance_mode',
    'balance_bad',
    'backup_auto_enabled',
    'backup_auto_hour',
    'backup_auto_keep',
    'wb_catalog_auto',
    'wb_catalog_interval_h',
  ],
  backup: ['public_url'],
}

function sectionDirty(id: SectionId): boolean {
  if (!dirty.value) return false
  if (!parsedSnapshot.value) return false
  return SECTION_KEYS[id].some((k) => (form as any)[k] !== parsedSnapshot.value[k])
}

// def 返回某个运行参数在未显式设置时的默认值，用于输入框占位提示。
function def(key: keyof RuntimeOptions): string {
  const v = defaults.value?.[key]
  return v === undefined ? '' : String(v)
}

// resetRuntimeDefaults 把运行参数里的数值输入框清空为「默认」——
// 留空即沿用服务端默认值。只动数值字段，不动开关：开关的「默认」由环境变量
// 决定，无法在客户端安全还原，强行改反而可能覆盖掉用户的环境变量意图。
function resetRuntimeDefaults() {
  form.max_log_rows = ''
  form.log_body_limit_kb = ''
  form.stream_rate = ''
  form.heartbeat_sec = ''
  form.stream_pad_kb = ''
  form.reasoning_fallback = true
  form.video_poll_sec = ''
  form.context_safety_percent = ''
  form.cache_ttl = ''
  form.request_timeout_sec = ''
  form.failover_max_providers = ''
  form.log_retention_days = ''
  toast('运行参数数值已清空为默认，记得保存才会生效')
}

async function load() {
  loading.value = true
  try {
    const meta = state.meta || (await api.getMeta())
    state.meta = meta
    // 系统级模型选择用全量列表：已选中的模型即使暂时不可用也要能显示出来。
    const [settings, ms, intentData] = await Promise.all([
      api.getSettings(), api.listModels({ all: true }), api.getIntent(),
    ])
    models.value = ms
    const s = { ...meta.settings, ...settings }
    // 记录哪些 key 是库里显式存过的，用于「默认」标记判定。
    explicitMap.value = Object.fromEntries(Object.keys(settings).map((k) => [k, true]))

    form.panel_title = s.panel_title || ''
    form.system_model = s.system_model || ''
    form.default_page = s.default_page || '/'
    form.auto_force_tier = s.auto_force_tier || ''
    form.auto_exclude_models = s.auto_exclude_models || ''
    form.auto_hard_keywords = s.auto_hard_keywords || ''
    form.theme = s.theme || 'dark'
    form.compact = s.compact === 'on'
    form.confirm_danger = s.confirm_danger !== 'off'
    form.auto_refresh_sec = s.auto_refresh_sec || '0'
    // ---- 背景 ----
    form.bg_mode = s.bg_mode || 'mesh'
    form.bg_image = s.bg_image || ''
    form.bg_fit = s.bg_fit || 'cover'
    form.bg_blur = Number(s.bg_blur ?? 8) || 0
    form.bg_veil = Number(s.bg_veil ?? 38)

    form.max_log_rows = s.max_log_rows || ''
    form.log_body_limit_kb = s.log_body_limit_kb || ''
    form.stream_rate = s.stream_rate || ''
    form.heartbeat_sec = s.heartbeat_sec || ''
    form.stream_pad_kb = s.stream_pad_kb || ''
    form.reasoning_fallback = s.reasoning_fallback !== 'off'
    form.video_poll_sec = s.video_poll_sec || ''
    form.context_policy = s.context_policy || 'reject'
    form.context_safety_percent = s.context_safety_percent || ''
    form.cache_ttl = s.cache_ttl || ''
    form.request_timeout_sec = s.request_timeout_sec || ''
    form.failover_max_providers = s.failover_max_providers ? String(s.failover_max_providers) : ''
    form.log_retention_days = s.log_retention_days || ''
    form.alert_webhook = s.alert_webhook || ''
    form.notify_feishu_chat_id = s.notify_feishu_chat_id || ''
    form.agent_full_access = s.agent_full_access === 'on'
    form.alert_min_fails = s.alert_min_fails || ''
    // ---- 飞书整合 ----
    form.bridge_feishu_enabled = s.bridge_feishu_enabled
      ? s.bridge_feishu_enabled !== 'off'
      : (effective.value?.bridge_feishu_enabled ?? false)
    form.bridge_feishu_transport = s.bridge_feishu_transport || 'ws'
    form.bridge_feishu_app_id = s.bridge_feishu_app_id || ''
    form.bridge_feishu_app_secret = s.bridge_feishu_app_secret || ''
    form.bridge_feishu_encrypt_key = s.bridge_feishu_encrypt_key || ''
    form.bridge_feishu_token = s.bridge_feishu_token || ''
    form.bridge_feishu_mode = s.bridge_feishu_mode || 'agent'
    form.bridge_feishu_model = s.bridge_feishu_model || ''
    form.bridge_feishu_key = s.bridge_feishu_key || ''
    form.bridge_feishu_prompt = s.bridge_feishu_prompt || ''
    form.bridge_feishu_history = s.bridge_feishu_history || ''
    // 开关类没有「留空」状态：没设置过就按当前生效值显示（可能来自环境变量）。
    form.log_body = s.log_body ? s.log_body !== 'off' : (effective.value?.log_body ?? true)
    form.stream_smooth = s.stream_smooth
      ? s.stream_smooth !== 'off'
      : (effective.value?.stream_smooth ?? true)
    form.alert_enabled = s.alert_enabled
      ? s.alert_enabled !== 'off'
      : (effective.value?.alert_enabled ?? false)

    // ---- 无人值守 ----
    form.health_interval = s.health_interval || ''
    form.health_keep = s.health_keep || ''
    form.health_timeout = s.health_timeout || ''
    form.report_hour = s.report_hour || ''
    form.report_weekday = s.report_weekday || ''
    form.report_fail_rate = s.report_fail_rate || ''
    form.report_key_days = s.report_key_days || ''
    form.balance_mode = s.balance_mode || effective.value?.balance_mode || 'prefer_healthy'
    form.balance_bad = s.balance_bad || ''

    // ---- 无人值守：自动备份 ----
    form.backup_auto_hour = s.backup_auto_hour || ''
    form.backup_auto_keep = s.backup_auto_keep || ''
    // ---- 无人值守：WorkBuddy 模型库自动更新 ----
    form.wb_catalog_interval_h = s.wb_catalog_interval_h || ''
    form.wb_catalog_auto = s.wb_catalog_auto
      ? s.wb_catalog_auto !== 'off'
      : (effective.value?.wb_catalog_auto ?? true)
    form.backup_auto_enabled = s.backup_auto_enabled
      ? s.backup_auto_enabled !== 'off'
      : (effective.value?.backup_auto_enabled ?? false)
    form.health_enabled = s.health_enabled
      ? s.health_enabled !== 'off'
      : (effective.value?.health_enabled ?? true)
    form.health_recover = s.health_recover
      ? s.health_recover !== 'off'
      : (effective.value?.health_recover ?? true)
    form.auto_disable = s.auto_disable
      ? s.auto_disable !== 'off'
      : (effective.value?.auto_disable ?? true)
    form.agent_fault_heal = s.agent_fault_heal
      ? s.agent_fault_heal !== 'off'
      : (effective.value?.agent_fault_heal ?? false)
    form.report_enabled = s.report_enabled
      ? s.report_enabled !== 'off'
      : (effective.value?.report_enabled ?? false)

    // ---- 通知渠道 ----
    form.email_host = s.email_host || ''
    form.email_port = s.email_port || ''
    form.email_user = s.email_user || ''
    form.email_from = s.email_from || ''
    form.email_to = s.email_to || ''
    form.public_url = s.public_url || ''
    form.email_enabled = s.email_enabled
      ? s.email_enabled !== 'off'
      : (effective.value?.email_enabled ?? false)
    form.email_insecure = s.email_insecure
      ? s.email_insecure !== 'off'
      : (effective.value?.email_insecure ?? false)
    emailPassSet.value = effective.value?.has_email_pass ?? false
    form.email_pass = ''
    adminPasswordSet.value = s.admin_password_set === '1'

    // ---- 意图路由 ----
    intentModels.value = intentData.models || []
    Object.assign(intent, intentData.config || {})
    if (!intent.rules) intent.rules = []

    panelTitle.value = form.panel_title || '模型中转站'
    document.title = panelTitle.value
    takeSnapshot()
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}

onMounted(load)
onMounted(loadFeishuStatus)
onMounted(loadOpenTokens)

// Ctrl/Cmd+S 直接保存：设置页字段多，用键盘保存比挪鼠标去点按钮顺手。
// 仅在本页挂载期间监听，离开页面即解除，不影响其它页面。
function onKeydown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    e.preventDefault()
    if (dirty.value && !saving.value && !loading.value) save()
  }
}
onMounted(() => window.addEventListener('keydown', onKeydown))
onUnmounted(() => window.removeEventListener('keydown', onKeydown))

// str 统一把表单值转成字符串。Vue 3 的 v-model 绑在 type="number" 上时
// 会自动转成 number（清空时才是空串），直接 .trim() 会抛
// "a.trim is not a function"，导致整个设置页保存失败。这里做类型兜底。
function str(v: unknown): string {
  return v == null ? '' : String(v)
}

// numStr 只保留纯数字，空白或非法输入返回空串（表示沿用默认值）。
function numStr(v: unknown): string {
  const t = str(v).trim()
  return /^\d+$/.test(t) ? t : ''
}

// ---------- 背景设置 ----------
// 图片存进 settings 表，随 /api/meta 一起下发，所以必须压到合理体积：
// 原图直接塞 base64 会让首屏多传好几 MB。1600px 长边的 JPEG 一般在 300KB 内。

const bgUploadBusy = ref(false)

// shrinkImage 用 canvas 重编码，顺便把透明 PNG 的空白底填掉，
// 否则 PNG 转 JPEG 后透明区会变成纯黑。
function shrinkImage(file: File, maxSide: number, quality: number): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error('读取文件失败'))
    reader.onload = () => {
      const img = new Image()
      img.onerror = () => reject(new Error('这个文件不是有效图片'))
      img.onload = () => {
        const scale = Math.min(1, maxSide / Math.max(img.width, img.height))
        const w = Math.max(1, Math.round(img.width * scale))
        const h = Math.max(1, Math.round(img.height * scale))
        const canvas = document.createElement('canvas')
        canvas.width = w
        canvas.height = h
        const ctx = canvas.getContext('2d')
        if (!ctx) {
          reject(new Error('浏览器不支持 canvas'))
          return
        }
        ctx.fillStyle = '#0a0d14'
        ctx.fillRect(0, 0, w, h)
        ctx.drawImage(img, 0, 0, w, h)
        resolve(canvas.toDataURL('image/jpeg', quality))
      }
      img.src = String(reader.result)
    }
    reader.readAsDataURL(file)
  })
}

async function onBgFile(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  // 选完立刻清空，这样连选同一张图也能再次触发 change。
  input.value = ''
  if (!file) return
  if (!file.type.startsWith('image/')) {
    toast('请选择图片文件（jpg / png / webp）', 'error')
    return
  }
  if (file.size > 16 * 1024 * 1024) {
    toast('图片超过 16MB，请先压缩', 'error')
    return
  }
  bgUploadBusy.value = true
  try {
    form.bg_image = await shrinkImage(file, 1600, 0.82)
    form.bg_mode = 'custom'
    toast('图片已载入，点「保存」生效', 'info')
  } catch (err: any) {
    toast(err?.message || '图片处理失败', 'error')
  } finally {
    bgUploadBusy.value = false
  }
}

function clearBgImage() {
  form.bg_image = ''
  if (form.bg_mode === 'custom') form.bg_mode = 'mesh'
}

// bgValue 把表单里的地址兼容成能直接塞进 url() 的形式：
// 图片太大时也提醒一下，否则用户会以为卡住了。
const bgImageLabel = computed(() => {
  const raw = form.bg_image
  if (!raw) return '未选择图片'
  if (raw.startsWith('data:')) {
    const kb = Math.round((raw.length * 3) / 4 / 1024)
    return `本地图片 · 约 ${kb >= 1024 ? (kb / 1024).toFixed(1) + ' MB' : kb + ' KB'}`
  }
  return raw
})

// 预览用表单值实时算，不写进全局 prefs，避免「还没保存界面就变了」。
const bgPreviewStyle = computed(() => {
  const style: Record<string, string> = {}
  if (form.bg_mode === 'custom' && form.bg_image) {
    style.backgroundImage = `url("${form.bg_image.replace(/["\\]/g, '\\$&')}")`
    style.backgroundSize = form.bg_fit === 'contain' ? 'contain' : form.bg_fit === 'tile' ? 'auto' : 'cover'
    style.backgroundRepeat = form.bg_fit === 'tile' ? 'repeat' : 'no-repeat'
  } else if (form.bg_mode !== 'none' && form.bg_mode !== 'custom') {
    style.backgroundImage = `var(--bg-preset-${form.bg_mode})`
    style.backgroundSize = form.bg_mode === 'grid' ? '46px 46px, 46px 46px, cover, cover' : 'cover'
    style.backgroundRepeat = form.bg_mode === 'grid' ? 'repeat, repeat, no-repeat, no-repeat' : 'no-repeat'
  } else {
    style.background = 'var(--bg)'
  }
  style.filter = `blur(${Number(form.bg_blur) || 0}px)`
  return style
})

const bgPreviewVeilStyle = computed(() => ({
  background: `rgba(var(--veil-rgb), ${form.bg_mode === 'none' ? 0 : (Number(form.bg_veil) || 0) / 100})`,
}))

// 地址框里不显示 base64：几万字符塞进 input 既没法看也没法改。
// 本地图片只在下面的说明里标出体积，要换就重新选或直接粘贴 URL。
const bgUrlModel = computed({
  get: () => (form.bg_image.startsWith('data:') ? '' : form.bg_image),
  set: (v: unknown) => {
    form.bg_image = str(v).trim()
  },
})

// 缩略图按同一套预设缩放：网格与点阵要缩小格子，否则一块 40px 的图里
// 只看得见一条线。
function bgThumbStyle(mode: string): Record<string, string> {
  if (mode === 'none') return { background: 'var(--bg)' }
  if (mode === 'custom') {
    if (form.bg_image) {
      return {
        backgroundImage: `url("${form.bg_image.replace(/["\\]/g, '\\$&')}")`,
        backgroundSize: 'cover',
        backgroundPosition: 'center',
      }
    }
    return {
      backgroundImage:
        'repeating-linear-gradient(45deg, rgba(255,255,255,0.14) 0 5px, transparent 5px 10px)',
    }
  }
  const style: Record<string, string> = { backgroundImage: `var(--bg-preset-${mode})` }
  if (mode === 'grid') {
    style.backgroundSize = '11px 11px, 11px 11px, cover, cover'
    style.backgroundRepeat = 'repeat, repeat, no-repeat, no-repeat'
  } else if (mode === 'dots') {
    style.backgroundSize = '7px 7px, cover'
    style.backgroundRepeat = 'repeat, no-repeat'
  } else if (mode === 'noise') {
    style.backgroundSize = '48px 48px, cover'
    style.backgroundRepeat = 'repeat, no-repeat'
  }
  return style
}

async function save() {
  saving.value = true
  try {
    const payload: Record<string, string> = {
      panel_title: str(form.panel_title).trim(),
      system_model: form.system_model,
        auto_force_tier: form.auto_force_tier || '',
      auto_exclude_models: str(form.auto_exclude_models).trim(),
      auto_hard_keywords: str(form.auto_hard_keywords).trim(),
      default_page: form.default_page,
      theme: form.theme,
      compact: form.compact ? 'on' : 'off',
      confirm_danger: form.confirm_danger ? 'on' : 'off',
      auto_refresh_sec: numStr(form.auto_refresh_sec),
      bg_mode: form.bg_mode,
      bg_image: form.bg_image,
      bg_fit: form.bg_fit,
      bg_blur: String(form.bg_blur ?? 0),
      bg_veil: String(form.bg_veil ?? 38),
      max_log_rows: numStr(form.max_log_rows),
      log_body: form.log_body ? 'on' : 'off',
      log_body_limit_kb: numStr(form.log_body_limit_kb),
      stream_smooth: form.stream_smooth ? 'on' : 'off',
      stream_rate: numStr(form.stream_rate),
      heartbeat_sec: numStr(form.heartbeat_sec),
      stream_pad_kb: numStr(form.stream_pad_kb),
      reasoning_fallback: form.reasoning_fallback ? 'on' : 'off',
      video_poll_sec: numStr(form.video_poll_sec),
      context_policy: form.context_policy,
      context_safety_percent: numStr(form.context_safety_percent),
      cache_ttl: numStr(form.cache_ttl),
      request_timeout_sec: numStr(form.request_timeout_sec),
      failover_max_providers: numStr(form.failover_max_providers),
      log_retention_days: numStr(form.log_retention_days),
      alert_enabled: form.alert_enabled ? 'on' : 'off',
      alert_webhook: str(form.alert_webhook).trim(),
      notify_feishu_chat_id: str(form.notify_feishu_chat_id).trim(),
      agent_full_access: form.agent_full_access ? 'on' : 'off',
      alert_min_fails: numStr(form.alert_min_fails),

      // ---- 飞书整合 ----
      bridge_feishu_enabled: form.bridge_feishu_enabled ? 'on' : 'off',
      bridge_feishu_transport: form.bridge_feishu_transport || 'ws',
      bridge_feishu_app_id: str(form.bridge_feishu_app_id).trim(),
      bridge_feishu_app_secret: str(form.bridge_feishu_app_secret).trim(),
      bridge_feishu_encrypt_key: str(form.bridge_feishu_encrypt_key).trim(),
      bridge_feishu_token: str(form.bridge_feishu_token).trim(),
      bridge_feishu_mode: form.bridge_feishu_mode,
      bridge_feishu_model: str(form.bridge_feishu_model).trim(),
      bridge_feishu_key: str(form.bridge_feishu_key).trim(),
      bridge_feishu_prompt: form.bridge_feishu_prompt,
      bridge_feishu_history: numStr(form.bridge_feishu_history),

      // ---- 无人值守 ----
      health_enabled: form.health_enabled ? 'on' : 'off',
      health_interval: numStr(form.health_interval),
      health_recover: form.health_recover ? 'on' : 'off',
      auto_disable: form.auto_disable ? 'on' : 'off',
      agent_fault_heal: form.agent_fault_heal ? 'on' : 'off',
      health_keep: numStr(form.health_keep),
      health_timeout: numStr(form.health_timeout),
      report_enabled: form.report_enabled ? 'on' : 'off',
      report_hour: numStr(form.report_hour),
      report_weekday: form.report_weekday || '',
      report_fail_rate: numStr(form.report_fail_rate),
      report_key_days: numStr(form.report_key_days),
      balance_mode: form.balance_mode,
      balance_bad: numStr(form.balance_bad),

      // ---- 无人值守：自动备份 ----
      backup_auto_enabled: form.backup_auto_enabled ? 'on' : 'off',
      backup_auto_hour: numStr(form.backup_auto_hour),
      backup_auto_keep: numStr(form.backup_auto_keep),
      // ---- 无人值守：WorkBuddy 模型库自动更新 ----
      wb_catalog_auto: form.wb_catalog_auto ? 'on' : 'off',
      wb_catalog_interval_h: numStr(form.wb_catalog_interval_h),

      // ---- 通知渠道 ----
      email_enabled: form.email_enabled ? 'on' : 'off',
      email_host: str(form.email_host).trim(),
      email_port: numStr(form.email_port),
      email_user: str(form.email_user).trim(),
      email_from: str(form.email_from).trim(),
      email_to: str(form.email_to).trim(),
      public_url: str(form.public_url).trim(),
      email_insecure: form.email_insecure ? 'on' : 'off',
    }
    // 密码留空表示不改动：直接下发空串会把已有密码清掉，那是灾难。
    const pass = str(form.email_pass).trim()
    if (pass) payload.email_pass = pass
    const saved = await api.saveSettings(payload)
    // 重新拉取元信息，让「当前生效值」与默认值提示保持准确。
    // 用 refetchMeta 强制绕过 in-flight 去重：这里要的是保存后的新值。
    const meta = await api.refetchMeta()
    state.meta = meta
    // 保存后这些 key 都进了库，不再需要「默认」标记。
    explicitMap.value = Object.fromEntries(Object.keys(payload).map((k) => [k, true]))
    applyPrefs({ ...meta.settings, ...saved })
    panelTitle.value = str(form.panel_title).trim() || '模型中转站'
    document.title = panelTitle.value
    takeSnapshot()
    toast('设置已保存并生效')
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    saving.value = false
  }
}

async function saveIntentConfig() {
  intentSaving.value = true
  try {
    const saved = await api.saveIntent({
      ...intent,
      rules: intent.rules.map((r) => ({
        name: str(r.name).trim(), description: str(r.description).trim(),
        model: str(r.model).trim(), tier: r.tier || '',
      })),
    })
    Object.assign(intent, saved)
    toast('意图路由已保存')
  } catch (e: any) {
    toast(e.message || '意图路由保存失败', 'error')
  } finally {
    intentSaving.value = false
  }
}

function addIntentRule() {
  intent.rules.push({ name: '', description: '', model: 'auto', tier: '' })
}

function removeIntentRule(index: number) {
  intent.rules.splice(index, 1)
}

async function testIntent() {
  try {
    const res = await api.resolveIntent({
      model: 'intent',
      messages: [{ role: 'user', content: intentTestResult.value || '帮我写一段快速排序代码' }],
    })
    intentTestResult.value = `${res.decision.rule} → ${res.decision.model}（${res.decision.reason}）`
  } catch (e: any) {
    toast(e.message || '测试失败', 'error')
  }
}

const baseURL = computed(() => `${location.origin}/v1`)

// ---- 管理员密码（管理面板锁） ----
const adminPasswordSet = ref(false)

async function saveAdminPassword() {
  const pw = str(form.admin_password).trim()
  if (!pw) return
  saving.value = true
  try {
    const saved = await api.saveSettings({ admin_password: pw })
    form.admin_password = ''
    adminPasswordSet.value = saved.admin_password_set === '1'
    state.meta = await api.refetchMeta()
    toast('管理员密码已生效：面板已上锁，接口需携带密码')
  } catch (e: any) {
    toast(e.message || '设置失败', 'error')
  } finally {
    saving.value = false
  }
}

async function clearAdminPassword() {
  if (!window.confirm('关闭保护后，任何能访问本服务的人都能直接打开管理面板，确定吗？')) return
  saving.value = true
  try {
    const saved = await api.saveSettings({ admin_password_clear: '1' })
    adminPasswordSet.value = saved.admin_password_set === '1'
    state.meta = await api.refetchMeta()
    toast('已关闭管理面板保护')
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    saving.value = false
  }
}

// publicBaseURL 配了穿透对外链接后，接入信息里优先展示它（别人拿到的就是穿透地址）。
const publicBaseURL = computed(() => {
  const u = str(form.public_url).trim().replace(/\/+$/, '')
  return u ? (u.includes('://') ? u : 'https://' + u) + '/v1' : ''
})

// ---- 开放管理 API 令牌（/open/v1/* 的凭据） ----
// 令牌明文只在生成时返回一次，所以新令牌生成后必须立刻展示并允许复制，
// 关掉面板就再也拿不回来了——这是有意为之，避免服务端存明文。
const openTokens = ref<{
  enabled: boolean
  source: string
  stored_count: number
  env_count: number
  total_count: number
  tokens: Array<{ hash: string; short_hash: string; preview: string; source: string }>
}>({ enabled: false, source: '', stored_count: 0, env_count: 0, total_count: 0, tokens: [] })
const openTokenBusy = ref(false)
const newOpenTokenPlain = ref('')
const openTokenUsage = ref('')

async function loadOpenTokens() {
  try {
    openTokens.value = await api.listOpenTokens()
  } catch (e: any) {
    // 令牌接口不可用不该影响设置页其余部分，静默降级即可
  }
}

async function createOpenToken() {
  openTokenBusy.value = true
  try {
    const r = await api.createOpenToken()
    newOpenTokenPlain.value = r.token
    openTokenUsage.value = r.usage
    await loadOpenTokens()
    toast('令牌已生成：明文只显示这一次，请立刻复制保存')
  } catch (e: any) {
    toast(e.message || '生成失败', 'error')
  } finally {
    openTokenBusy.value = false
  }
}

async function revokeOpenToken(shortHash: string) {
  if (!window.confirm(`吊销令牌 ${shortHash}… ？用它的脚本会立刻全部失效。`)) return
  openTokenBusy.value = true
  try {
    await api.revokeOpenToken(shortHash)
    if (newOpenTokenPlain.value && openTokenUsage.value.includes(shortHash)) newOpenTokenPlain.value = ''
    await loadOpenTokens()
    toast('令牌已吊销')
  } catch (e: any) {
    toast(e.message || '吊销失败', 'error')
  } finally {
    openTokenBusy.value = false
  }
}

async function copyOpenToken() {
  try {
    await navigator.clipboard.writeText(newOpenTokenPlain.value)
    toast('已复制到剪贴板')
  } catch {
    toast('复制失败，请手动选中复制', 'error')
  }
}

// ---- 穿透对外链接连通性测试 ----
const pubChecking = ref(false)
const pubCheckResult = ref<{ ok: boolean; url: string; latency_ms?: number; error?: string } | null>(null)

async function testPublicUrl() {
  pubChecking.value = true
  pubCheckResult.value = null
  try {
    pubCheckResult.value = await api.checkPublicUrl(str(form.public_url).trim())
  } catch (e: any) {
    pubCheckResult.value = { ok: false, url: form.public_url, error: e?.message || '测试请求失败' }
  } finally {
    pubChecking.value = false
  }
}

// exportBackup 把全部配置下载成 JSON 文件。
async function exportBackup() {
  backupBusy.value = true
  try {
    const data = await api.exportBackup()
    const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `happy-relay-backup-${new Date().toISOString().slice(0, 10)}.json`
    a.click()
    URL.revokeObjectURL(url)
    toast('配置已导出')
  } catch (e: any) {
    toast(e.message || '导出失败', 'error')
  } finally {
    backupBusy.value = false
  }
}

// onImportFile 读取选中的备份文件并合并导入。
async function onImportFile(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  try {
    const payload = JSON.parse(await file.text())
    const summary = await api.importBackup(payload)
    toast(
      `导入完成：渠道 ${summary.providers ?? 0}、模型 ${summary.models ?? 0}、秘钥 ${summary.keys ?? 0}、技能 ${summary.skills ?? 0}`,
    )
    await load()
  } catch (err: any) {
    toast(err.message || '导入失败', 'error')
  } finally {
    input.value = ''
  }
}

// runCheck 执行一次配置自省，把结论摊在设置页里。
// 不做缓存：用户点它就是为了看「现在」的状态。
async function runCheck() {
  checking.value = true
  try {
    selfCheck.value = await api.selfCheck()
    showCheck.value = true
    checkText.value = '' // 新结果 → 旧解读作废
  } catch (e: any) {
    toast(e.message || '自检失败', 'error')
  } finally {
    checking.value = false
  }
}

// ---------- AI 解读（主模型把自检发现转成行动建议） ----------
const checkText = ref('')
const checkAiBusy = ref(false)

async function interpretCheck() {
  if (checkAiBusy.value) return
  checkAiBusy.value = true
  try {
    const r = await api.interpretSelfCheck()
    checkText.value = r.interpretation
  } catch (e: any) {
    toast(e.message || '解读失败', 'error')
  } finally {
    checkAiBusy.value = false
  }
}

// testNotify 发送一条测试通知。必须先保存，否则服务端读到的还是旧配置。
const bridgeTesting = ref(false)
const bridgeWebhookURL = `${location.origin}/webhook/feishu`

// testBridge 校验飞书应用凭据（App ID/Secret 能否换取应用 token）。必须先保存。
async function testBridge() {
  bridgeTesting.value = true
  try {
    await api.bridgeFeishuTest()
    toast('飞书应用凭据校验通过 ✅ 事件订阅回调已可用', 'info')
  } catch (e: any) {
    toast(e.message || '校验失败：请检查 App ID / App Secret 并先保存', 'error')
  } finally {
    bridgeTesting.value = false
  }
}
// ---- 飞书配置向导：实时链路状态（GET /api/bridge/feishu/status，读的是已保存配置）----
const feishuStatus = ref<any>(null)
const feishuStatusLoading = ref(false)

async function loadFeishuStatus() {
  feishuStatusLoading.value = true
  try {
    feishuStatus.value = await api.bridgeFeishuStatus()
  } catch {
    feishuStatus.value = null
  } finally {
    feishuStatusLoading.value = false
  }
}

// gotoField 平滑滚动到指定字段并短暂高亮。
function gotoField(id: string) {
  const el = document.getElementById(id)
  if (!el) return
  el.scrollIntoView({ behavior: 'smooth', block: 'center' })
  el.classList.remove('flash-target')
  // 强制重排后再加类，保证连续点击同一目标也能重新闪一下。
  void el.offsetWidth
  el.classList.add('flash-target')
  setTimeout(() => el.classList.remove('flash-target'), 1600)
}

// feishuSteps 把链路状态翻译成向导步骤；done 由服务端实时状态判定，不是表单里的值。
const feishuSteps = computed(() => {
  const st = feishuStatus.value
  if (!st) return []
  const steps: { title: string; desc: string; done: boolean; optional?: boolean; target?: string }[] = [
    {
      title: '启用整合',
      desc: st.enabled ? '整合已开启' : '打开「启用飞书整合」开关',
      done: !!st.enabled,
      target: 'f-feishu-enable',
    },
    {
      title: '应用凭据',
      desc: st.credentials_ok
        ? 'App ID / Secret 有效，可换取应用身份'
        : '填入 App ID 与 App Secret（需先保存，可点下方「校验应用凭据」）',
      done: !!st.credentials_ok,
      target: 'f-feishu-app',
    },
    {
      title: '事件接入',
      desc:
        st.transport === 'ws'
          ? st.ws_connected
            ? '长连接已建立，实时接收飞书消息'
            : '长连接未建立：保存配置并保持服务运行，稍后自动重连'
          : '回调 URL 模式：需公网可达并已在飞书开放平台配置',
      done: st.transport === 'ws' ? !!st.ws_connected : !!st.credentials_ok,
      target: 'f-feishu-transport',
    },
    {
      title: '回复通道',
      desc:
        st.mode === 'agent'
          ? st.agent_ready
            ? 'Agent 模式就绪：主模型可指挥面板查配置 / 建模型 / 改设置'
            : 'Agent 模式需先在「通用」里选择系统级 AI 模型'
          : st.chat_ready
            ? 'Chat 模式就绪：回环链路已配置'
            : 'Chat 模式需选择回复模型，或站点存在至少一把启用中的秘钥',
      done: st.mode === 'agent' ? !!st.agent_ready : !!st.chat_ready,
      target: 'f-feishu-mode',
    },
    {
      title: '告警 / 日报推送（可选）',
      desc: st.notify_chat_id
        ? `告警与周报卡片直推会话 ${String(st.notify_chat_id).slice(0, 14)}…`
        : '填「飞书应用推送目标 chat_id」后，异常告警与每周状态卡片会直推到你的飞书',
      done: !!st.notify_chat_id,
      optional: true,
      target: 'f-feishu-notify',
    },
  ]
  return steps
})

async function testNotify() {
  if (dirty.value) {
    toast('请先保存设置，测试会使用已保存的配置', 'error')
    return
  }
  notifying.value = true
  try {
    const res = await api.testNotify()
    toast(`测试通知已发送：${(res.channels || []).join('、') || '未知通道'}`)
  } catch (e: any) {
    toast(e.message || '测试通知发送失败', 'error')
  } finally {
    notifying.value = false
  }
}

// checkIcon / checkClass 把自检等级映射成视觉标记。
function checkIcon(level: string): string {
  if (level === 'error') return '✕'
  if (level === 'warn') return '!'
  return '✓'
}
function checkClass(level: string): string {
  if (level === 'error') return 'danger'
  if (level === 'warn') return 'warn'
  return 'ok'
}

const checkSummary = computed(() => {
  const c = selfCheck.value
  if (!c) return ''
  if (c.error_count === 0 && c.warn_count === 0) return '配置正常，未发现问题'
  const parts: string[] = []
  if (c.error_count) parts.push(`${c.error_count} 个问题`)
  if (c.warn_count) parts.push(`${c.warn_count} 个提醒`)
  return '发现 ' + parts.join('、')
})
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>设置</h2>
        <p>面板偏好与服务端运行参数，保存后立即生效，无需重启。</p>
      </div>
      <div class="row">
        <span v-if="dirty" class="badge warn">有未保存的改动</span>
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <button
          class="btn btn-primary btn-sm"
          :class="{ 'is-loading': saving }"
          :disabled="saving || loading"
          @click="save"
        >
          {{ saving ? '保存中…' : '保存设置' }}
        </button>
      </div>
    </div>

    <div class="settings-layout">
      <!-- 左侧：分节导航（窄屏时退化成横向可滚胶囊条） -->
      <div class="rail-scroll">
        <nav class="settings-rail">
          <button
            v-for="s in SECTIONS"
            :key="s.id"
            type="button"
            class="rail-item"
            :class="{ active: activeSection === s.id }"
            @click="activeSection = s.id"
          >
            <span class="rail-icon" aria-hidden="true">{{ s.icon }}</span>
            <span class="rail-text">
              <span class="rail-label">
                {{ s.label }}
                <!-- 该节有未保存改动时点一个小圆点，不用来回翻 -->
                <span v-if="sectionDirty(s.id)" class="rail-dot" title="这一节有未保存的改动" />
              </span>
              <span class="rail-desc">{{ s.desc }}</span>
            </span>
          </button>
        </nav>
      </div>

      <!-- 右侧：当前分节的设置内容 -->
      <div class="settings-panel">
        <!-- 通用 -->
        <section v-show="activeSection === 'general'" class="card">
          <h3 class="card-title">通用</h3>
          <div class="field">
            <label>面板标题</label>
            <input v-model="form.panel_title" class="input" placeholder="模型中转站" />
            <div class="hint">显示在侧边栏与浏览器标题上。</div>
          </div>
          <div class="field">
            <label>系统级 AI 模型</label>
            <Select v-model="form.system_model" aria-label="系统级 AI 模型">
              <option value="">（未指定）</option>
              <option v-for="m in chatModels" :key="m.id" :value="m.name">{{ m.name }}</option>
            </Select>
            <div class="hint">「连接器生成器」与「技能生成」会用它，请选择一个文本对话模型。</div>
          </div>
          <div class="field">
            <label>Agent 最大权限</label>
            <label class="switch">
              <input v-model="form.agent_full_access" type="checkbox" />
              <span class="track" />
              <span>{{ form.agent_full_access ? '已开启（免确认直接执行）' : '已关闭（删除类需二次确认）' }}</span>
            </label>
            <div class="hint">
              开启后站内 Agent 可直接执行全部工具（模型/渠道/秘钥/任务增删、熔断复位、备份导出等），
              删除与清空类操作不再要求二次确认，执行前 Agent 会口头说明后果。仅建议自用环境开启。
            </div>
          </div>
          <div class="subhead">auto 路由规则</div>
          <div class="field">
            <label>强制档位（留空 = 按消息难度自动评估）</label>
            <Select v-model="form.auto_force_tier" aria-label="强制档位">
              <option value="">跟随难度评估（推荐）</option>
              <option value="light">强制 light · 轻量档</option>
              <option value="standard">强制 standard · 标准档</option>
              <option value="pro">强制 pro · 旗舰档</option>
            </Select>
            <div class="hint">强制后所有 model=auto 的请求都优先走该档位，不再做难度评估（候选失败仍会向相邻档位回退）。</div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>排除模型（逗号分隔）</label>
              <input
                v-model="form.auto_exclude_models"
                class="input"
                placeholder="如：m-light,实验模型"
              />
              <div class="hint">这些模型不会出现在 auto 候选里（大小写不敏感）。</div>
            </div>
            <div class="field">
              <label>提档关键词（逗号分隔）</label>
              <input
                v-model="form.auto_hard_keywords"
                class="input"
                placeholder="如：毛肚,部署,复盘"
              />
              <div class="hint">消息命中即加分提档，与内置关键词（代码/算法/重构等）同权。</div>
            </div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>默认落地页</label>
            <Select v-model="form.default_page" aria-label="默认落地页">
              <option v-for="p in pageOptions" :key="p.value" :value="p.value">{{ p.label }}</option>
            </Select>
            <div class="hint">打开面板时自动进入的页面。</div>
          </div>
        </section>

        <!-- 意图路由 -->
        <section v-if="activeSection === 'general'" class="card" style="margin-top: 16px">
          <h3 class="card-title">意图路由</h3>
          <p class="muted" style="margin-top: 0">
            用一个小模型读每轮新消息，按「这句话想干什么」自动选模型。客户端把模型名填成
            <code>intent</code> 即可启用；判定失败会安全回退到默认模型。
          </p>
          <div class="field">
            <label class="switch">
              <input v-model="intent.enabled" type="checkbox" />
              <span class="track" />
              <span>{{ intent.enabled ? '已启用（对外暴露 intent 模型）' : '已关闭' }}</span>
            </label>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>判定模型（建议用小快模型）</label>
              <Select v-model="intent.judge_model" aria-label="判定模型">
                <option v-for="m in intentModels" :key="'j-' + m.name" :value="m.name">{{ m.name }}</option>
              </Select>
            </div>
            <div class="field">
              <label>默认模型（未命中任何规则时）</label>
              <Select v-model="intent.default_model" aria-label="默认模型">
                <option v-for="m in intentModels" :key="'d-' + m.name" :value="m.name">{{ m.name }}</option>
              </Select>
            </div>
          </div>
          <div class="subhead">路由规则</div>
          <div v-for="(rule, i) in intent.rules" :key="'r-' + i" class="grid-2" style="margin-bottom: 8px">
            <div class="field" style="margin-bottom: 0">
              <input v-model="rule.name" class="input" placeholder="规则名，如：写代码" />
            </div>
            <div class="field" style="margin-bottom: 0">
              <input v-model="rule.description" class="input" placeholder="用途描述，如：代码重构、调试、算法题" />
            </div>
            <div class="field" style="margin-bottom: 0">
              <Select v-model="rule.model" aria-label="规则模型">
                <option value="">按档位选择（走 auto）</option>
                <option v-for="m in intentModels" :key="'rm-' + i + '-' + m.name" :value="m.name">{{ m.name }}</option>
              </Select>
            </div>
            <div class="field" style="margin-bottom: 0; display: flex; gap: 8px; align-items: center">
              <Select v-if="!rule.model" v-model="rule.tier" aria-label="档位" style="flex: 1">
                <option value="">auto 自选</option>
                <option value="light">light</option>
                <option value="standard">standard</option>
                <option value="pro">pro</option>
              </Select>
              <button class="btn btn-sm" style="color: var(--danger)" @click="removeIntentRule(i)">删除</button>
            </div>
          </div>
          <div class="row">
            <button class="btn btn-sm" @click="addIntentRule">+ 加一条规则</button>
            <span class="muted" style="font-size: 13px">判定模型只需输出规则名；规则名写简单点，命中更稳。</span>
          </div>
          <div class="field" style="margin-top: 12px">
            <label>判定提示词（一般不用改）</label>
            <textarea v-model="intent.prompt" class="input" rows="3" />
            <div class="hint">只让模型输出规则名，不要解释；留空则恢复内置提示词。</div>
          </div>
          <div class="field">
            <label>新消息截取长度（字符）</label>
            <input v-model.number="intent.max_chars" class="input" type="number" min="100" max="8000" />
            <div class="hint">判定只读最后一条用户消息，避免把整段历史送给判定模型浪费 token。</div>
          </div>
          <div class="row">
            <button class="btn btn-primary" :disabled="intentSaving" @click="saveIntentConfig">
              {{ intentSaving ? '保存中…' : '保存意图路由' }}
            </button>
            <input v-model="intentTestResult" class="input" style="flex: 1" placeholder="输入一句话测试，如：帮我写个快速排序" />
            <button class="btn btn-sm" @click="testIntent">测试判定</button>
          </div>
        </section>

        <!-- 管理员密码（管理面板锁） -->
        <section v-if="activeSection === 'general'" class="card" style="margin-top: 16px">
          <h3 class="card-title">管理员密码</h3>
          <p class="muted" style="margin-top: 0">
            设置后管理面板上锁：裸路由与用户门户照常对外，管理类接口需逐请求携带密码。
            入口是连点左上角 sk- 图标 10 次后输入密码。
          </p>
          <div class="field" style="margin-bottom: 0">
            <label>新密码</label>
            <div class="row">
              <input
                v-model="form.admin_password"
                class="input"
                style="flex: 1"
                type="password"
                placeholder="留空则不修改"
                autocomplete="new-password"
              />
              <button class="btn btn-primary" :disabled="saving || !form.admin_password" @click="saveAdminPassword">
                {{ saving ? '保存中…' : '设置密码' }}
              </button>
            </div>
            <div class="hint">
              当前状态：<b>{{ adminPasswordSet ? '已启用保护' : '未设置（面板不锁）' }}</b>。
              密码只存哈希（sha256+随机盐），库里不落明文。
              <template v-if="adminPasswordSet">
                <button class="btn btn-sm btn-ghost" style="color: var(--danger); margin-left: 8px" @click="clearAdminPassword">
                  关闭保护
                </button>
              </template>
            </div>
            <div class="hint" style="margin-top: 8px">
              忘记密码时的救场通道：给服务加环境变量 <code>RELAY_ADMIN_PASSWORD</code> 后重启即可重新进入面板。
            </div>
          </div>
        </section>

        <!-- 开放管理 API 令牌 -->
        <section v-if="activeSection === 'general'" class="card" style="margin-top: 16px">
          <h3 class="card-title">开放管理 API 令牌</h3>
          <p class="muted" style="margin-top: 0">
            用令牌即可通过 <code>/open/v1/*</code> 以程序方式管理全部配置：建渠道、探测入库、
            批量建模、开关密钥、查日志。令牌与管理员密码互相独立，互不影响。
          </p>

          <div class="hint" style="margin-bottom: 12px">
            当前状态：<b>{{ openTokens.enabled ? '已启用' : '未启用' }}</b>
            <template v-if="openTokens.enabled">
              ，共 {{ openTokens.total_count }} 枚
              <template v-if="openTokens.env_count > 0">（环境变量 {{ openTokens.env_count }} 枚）</template>
            </template>
            <template v-else>
              ，所有 <code>/open/v1/*</code> 接口返回 401。未配令牌时不会误开管理面。
            </template>
          </div>

          <div v-if="newOpenTokenPlain" class="field" style="margin-bottom: 12px">
            <label>新令牌（只显示这一次）</label>
            <div class="row">
              <input :value="newOpenTokenPlain" class="input" style="flex: 1" readonly />
              <button class="btn btn-sm" @click="copyOpenToken">复制</button>
            </div>
            <div class="hint">
              <code>{{ openTokenUsage }}</code>
              —— 服务端只保存哈希，关掉这个面板就再也取不回来了。
            </div>
          </div>

          <div class="field" style="margin-bottom: 0">
            <label>已配置的令牌</label>
            <div v-if="openTokens.tokens.length === 0" class="hint">还没有令牌，点下方按钮生成一枚。</div>
            <div
              v-for="t in openTokens.tokens"
              :key="t.hash"
              class="row"
              style="justify-content: space-between; padding: 6px 0; border-bottom: 1px solid var(--border)"
            >
              <code style="font-size: 13px">{{ t.preview || t.short_hash }}</code>
              <div class="row" style="gap: 8px">
                <span class="muted" style="font-size: 13px">
                  {{ t.source === 'env' ? '环境变量' : '本面板生成' }}
                </span>
                <button
                  v-if="t.source !== 'env'"
                  class="btn btn-sm btn-ghost"
                  style="color: var(--danger)"
                  @click="revokeOpenToken(t.short_hash)"
                >
                  吊销
                </button>
              </div>
            </div>
            <div class="hint" style="margin-top: 10px">
              环境变量里的令牌（<code>RELAY_ADMIN_API_TOKENS</code>）需改 env 后重启才能吊销。
              接口清单：<a href="/open/v1/meta" target="_blank" rel="noopener"><code>/open/v1/meta</code></a>
              · <a href="/open/v1/openapi.json" target="_blank" rel="noopener">OpenAPI 规格</a>
            </div>
          </div>

          <div class="row" style="margin-top: 12px">
            <button class="btn btn-primary" :disabled="openTokenBusy" @click="createOpenToken">
              {{ openTokenBusy ? '生成中…' : '生成新令牌' }}
            </button>
            <button class="btn btn-ghost" :disabled="openTokenBusy" @click="loadOpenTokens">刷新</button>
          </div>
        </section>

        <!-- 外观与体验 -->
        <section v-show="activeSection === 'appearance'" class="card">
          <h3 class="card-title">外观与体验</h3>
          <div class="field">
            <label>背景</label>
            <div class="bg-picker">
              <button
                v-for="m in BG_MODES"
                :key="m.value"
                type="button"
                class="bg-pick"
                :class="{ active: form.bg_mode === m.value }"
                :title="m.hint"
                @click="form.bg_mode = m.value"
              >
                <span class="bg-pick-thumb" :style="bgThumbStyle(m.value)" />
                <span class="bg-pick-name">{{ m.label }}</span>
              </button>
            </div>
            <div class="hint">
              毛玻璃得背后有东西才糊得出质感。选「不使用」会退回纯色，卡片就会显得很平。
            </div>
          </div>

          <div v-if="form.bg_mode === 'custom'" class="field">
            <label>背景图片</label>
            <div class="bg-file-row">
              <input
                v-model="bgUrlModel"
                class="input"
                placeholder="粘贴图片地址，或从本机选一张"
              />
              <label class="btn btn-ghost bg-file-btn">
                {{ bgUploadBusy ? '处理中…' : '选图片' }}
                <input type="file" accept="image/*" hidden @change="onBgFile" />
              </label>
              <button
                v-if="form.bg_image"
                class="btn btn-ghost"
                type="button"
                @click="clearBgImage"
              >
                清除
              </button>
            </div>
            <div class="hint">{{ bgImageLabel }}</div>
          </div>

          <div v-if="form.bg_mode === 'custom'" class="field">
            <label>填充方式</label>
            <Select v-model="form.bg_fit" aria-label="填充方式">
              <option value="cover">铺满（可能裁切）</option>
              <option value="contain">完整显示</option>
              <option value="tile">平铺</option>
            </Select>
          </div>

          <div v-if="form.bg_mode !== 'none'" class="field">
            <label>背景模糊 · {{ form.bg_blur }}px</label>
            <input
              v-model.number="form.bg_blur"
              class="range"
              type="range"
              min="0"
              max="40"
              step="1"
            />
            <div class="hint">越大越柔。0 表示保留原图细节。</div>
          </div>

          <div v-if="form.bg_mode !== 'none'" class="field">
            <label>背景遮罩 · {{ form.bg_veil }}%</label>
            <input
              v-model.number="form.bg_veil"
              class="range"
              type="range"
              min="0"
              max="92"
              step="1"
            />
            <div class="hint">遮罩越浓背景越暗、字越好读；越淡越通透。</div>
          </div>

          <!-- 预览：用表单值实时算，不落全局，保存前就能看清效果 -->
          <div class="bg-preview">
            <div class="bg-preview-photo" :style="bgPreviewStyle" />
            <div class="bg-preview-veil" :style="bgPreviewVeilStyle" />
            <div class="bg-preview-card">
              <div class="bp-title">卡片长这样</div>
              <div class="bp-sub">背景被糊掉，再从卡片里透出来</div>
            </div>
          </div>

          <div class="field">
            <label>主题</label>
            <Select v-model="form.theme" aria-label="主题">
              <option value="dark">深色</option>
              <option value="light">浅色</option>
              <option value="system">跟随系统</option>
            </Select>
            <div class="hint">也可以点右上角的主题按钮快速切换。</div>
          </div>
          <div class="field">
            <label>紧凑模式</label>
            <label class="switch">
              <input v-model="form.compact" type="checkbox" />
              <span class="track" />
              <span>{{ form.compact ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">收紧卡片与列表间距，一屏显示更多内容。</div>
          </div>
          <div class="field">
            <label>危险操作二次确认</label>
            <label class="switch">
              <input v-model="form.confirm_danger" type="checkbox" />
              <span class="track" />
              <span>{{ form.confirm_danger ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">删除渠道、模型、秘钥等操作前先弹窗确认。</div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>概览自动刷新间隔（秒）</label>
            <input
              v-model="form.auto_refresh_sec"
              class="input"
              type="number"
              min="0"
              placeholder="0"
            />
            <div class="hint">填 0 表示不自动刷新，仅「概览」页生效。</div>
          </div>
        </section>

        <!-- 运行参数 -->
        <section v-show="activeSection === 'runtime'" class="card">
          <h3 class="card-title flex-title">
            <span>服务端运行参数</span>
            <button class="btn btn-sm btn-ghost" type="button" @click="resetRuntimeDefaults">数值清空为默认</button>
          </h3>
          <p class="muted" style="margin-top: 0">
            改动后立即生效、无需重启服务。输入框留空表示沿用默认值。
          </p>
          <div class="grid cols-2" style="gap: 0 14px">
            <div class="field">
              <label>日志保留条数</label>
              <input
                v-model="form.max_log_rows"
                class="input"
                type="number"
                min="100"
                :placeholder="'默认 ' + def('max_log_rows')"
              />
              <div class="hint">超出后自动清理最旧的记录。</div>
            </div>
            <div class="field">
              <label>视频轮询间隔（秒）</label>
              <input
                v-model="form.video_poll_sec"
                class="input"
                type="number"
                min="3"
                :placeholder="'默认 ' + def('video_poll_sec')"
              />
              <div class="hint">越小越及时，上游请求也越多。</div>
            </div>
            <div class="field">
              <label>SSE 心跳间隔（秒）</label>
              <input
                v-model="form.heartbeat_sec"
                class="input"
                type="number"
                min="0"
                :placeholder="'默认 ' + def('heartbeat_sec')"
              />
              <div class="hint">防止长连接被中间代理掐断，填 0 关闭。</div>
            </div>
            <div class="field">
              <label>SSE 抢发填充（KB）</label>
              <input
                v-model="form.stream_pad_kb"
                class="input"
                type="number"
                min="0"
                max="256"
                :placeholder="'默认 ' + def('stream_pad_kb')"
              />
              <div class="hint">
                仅当穿透链路上有「缓冲型反代」时才需要：有些内网穿透服务攒不满缓冲区就不往客户端刷，
                抢发的角色帧和心跳会被一起吞掉，客户端看起来就是请求挂起。填 0 关闭。
                节点小宝边缘实测阈值约 12.3 KB，建议填 16。详见 docs/TUNNEL.md 方案 C。
              </div>
            </div>
            <div class="field">
              <label>长输出保障（思考降档重试）<span v-if="inherited('reasoning_fallback')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
              <label class="switch">
                <input v-model="form.reasoning_fallback" type="checkbox" />
                <span class="track" />
                <span>{{ form.reasoning_fallback ? '已开启' : '已关闭' }}</span>
              </label>
              <div class="hint">
                非流式请求里，若上游把 max_tokens 全花在思考上、正文空手而归，自动降一档思考重试一次。
                那种情况下原响应等于没用，重试没有更坏的结果。流式不适用——思考内容早已推给客户端，没法回头。
              </div>
            </div>
            <div class="field">
              <label>流式平滑速率（字符/秒）</label>
              <input
                v-model="form.stream_rate"
                class="input"
                type="number"
                min="5"
                :placeholder="'默认 ' + def('stream_rate')"
              />
              <div class="hint">仅在开启平滑时生效。</div>
            </div>
          </div>
          <div class="field">
            <label>记录请求与响应体<span v-if="inherited('log_body')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.log_body" type="checkbox" />
              <span class="track" />
              <span>{{ form.log_body ? '已开启' : '已关闭（隐私模式）' }}</span>
            </label>
            <div class="hint">关闭后调用日志不再保存请求体与响应预览，适合对隐私敏感的场景。</div>
          </div>
          <div class="field">
            <label>单条日志体积上限（KB）</label>
            <input
              v-model="form.log_body_limit_kb"
              class="input"
              type="number"
              min="1"
              :placeholder="'默认 ' + def('log_body_limit_kb')"
            />
            <div class="hint">请求体与响应体（含流式完整正文）各自超出该大小时截断保存，防止长文对话撑爆数据库。</div>
          </div>
          <div class="field">
            <label>流式输出平滑<span v-if="inherited('stream_smooth')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.stream_smooth" type="checkbox" />
              <span class="track" />
              <span>{{ form.stream_smooth ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">把上游一次吐出的长文本按速率匀速下发，客户端观感更均匀。</div>
          </div>

          <div class="grid cols-2" style="gap: 0 14px">
            <div class="field">
              <label>上下文超限策略</label>
              <Select v-model="form.context_policy" aria-label="上下文超限策略">
                <option value="reject">直接报错（推荐）</option>
                <option value="truncate">自动裁剪历史 + 压缩超长输入</option>
                <option value="off">不校验</option>
              </Select>
              <div class="hint">按估算输入长度与模型窗口判断。自动裁剪会把最早的历史按工具调用整组移除，必要时把超长单条压成「保留头尾、中段省略」；对所有上游协议生效。</div>
            </div>
            <div class="field">
              <label>上下文安全系数（%）</label>
              <input
                v-model="form.context_safety_percent"
                class="input"
                type="number"
                min="50"
                max="100"
                :placeholder="'默认 ' + def('context_safety_percent')"
              />
              <div class="hint">只把窗口的该比例用于输入，其余留给输出与估算误差。</div>
            </div>
          </div>

          <div class="field">
            <label>响应缓存 TTL（秒）</label>
            <input
              v-model="form.cache_ttl"
              class="input"
              type="number"
              min="0"
              :placeholder="'默认 ' + def('cache_ttl')"
            />
            <div class="hint">非流式、非 auto 的相同请求会直接命中缓存；填 0 关闭。</div>
          </div>

          <div class="grid cols-2" style="gap: 0 14px; margin-bottom: 0">
            <div class="field">
              <label>全局上游请求超时（秒）</label>
              <input
                v-model="form.request_timeout_sec"
                class="input"
                type="number"
                min="10"
                :placeholder="'默认 ' + def('request_timeout_sec')"
              />
              <div class="hint">渠道未单独配置超时时生效。流式长回答建议保持较大值，避免被提前掐断。</div>
            </div>
            <div class="field">
              <label>日志保留天数</label>
              <input
                v-model="form.log_retention_days"
                class="input"
                type="number"
                min="0"
                :placeholder="'默认 ' + def('log_retention_days')"
              />
              <div class="hint">超过天数的旧日志自动删除；填 0 表示不按天清理（仍受条数上限约束）。</div>
            </div>
          </div>

          <div class="field" style="margin-top: 14px">
            <label>渠道故障转移上限（个）</label>
            <input
              v-model="form.failover_max_providers"
              class="input"
              type="number"
              min="0"
              max="200"
              :placeholder="'默认 ' + (def('failover_max_providers') || '0（不限）')"
            />
            <div class="hint">
              上游报错会逐个换渠道重试，全部试完才把「#渠道号:错误码」汇总返回给客户端。
              填 0 表示不限（默认，遍历所有渠道）；填 N 则最多尝试 N 个渠道。
              单个模型可在「模型 → 编辑 → 高级」里单独覆盖这个值。
            </div>
          </div>
        </section>

        <!-- 无人值守 -->
        <section v-show="activeSection === 'unattended'" class="card">
          <h3 class="card-title">无人值守</h3>
          <p class="muted" style="margin-top: 0">
            让中转站自己发现问题、自己恢复、定期汇报。这些开关打开后，不需要盯着面板。
          </p>

          <div class="subhead">健康巡检</div>
          <div class="field">
            <label>启用后台巡检<span v-if="inherited('health_enabled')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.health_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.health_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              定期探测每个启用渠道的模型列表接口。关闭后，只能靠真实调用失败才发现渠道挂了。
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>巡检间隔（秒）</label>
              <input
                v-model="form.health_interval"
                class="input"
                type="number"
                min="30"
                :disabled="!form.health_enabled"
                :placeholder="'默认 ' + def('health_interval')"
              />
              <div class="hint">每渠道一次请求，别设太短以免浪费配额。</div>
            </div>
            <div class="field">
              <label>单次巡检超时（秒）</label>
              <input
                v-model="form.health_timeout"
                class="input"
                type="number"
                min="3"
                :disabled="!form.health_enabled"
                :placeholder="'默认 ' + def('health_timeout')"
              />
              <div class="hint">超过这个时间未响应即判为失败。</div>
            </div>
          </div>
          <div class="field">
            <label>自动清除熔断<span v-if="inherited('health_recover')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.health_recover" type="checkbox" :disabled="!form.health_enabled" />
              <span class="track" />
              <span>{{ form.health_recover ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              巡检发现渠道恢复后立即解锁，不必等熔断冷却走完，也不用人工点「重置」。
            </div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>确定性故障自动禁用渠道<span v-if="inherited('auto_disable')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.auto_disable" type="checkbox" />
              <span class="track" />
              <span>{{ form.auto_disable ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              凭据失效、额度耗尽这类「不会自己好」的故障，直接把渠道摘出路由并告警，
              不再让每个请求都撞一次；巡检探通或渠道页点「恢复」后自动重新入池。
            </div>
          </div>
          <div class="field">
            <label>Agent 故障自愈<span v-if="inherited('agent_fault_heal')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.agent_fault_heal" type="checkbox" :disabled="!form.health_enabled" />
              <span class="track" />
              <span>{{ form.agent_fault_heal ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              遇到「非标准错误」（上游用 HTTP 200 包着 error 帧、过去会被当成空输出的那种）时，
              自动派站内 Agent 诊断：临时停用坏渠道 → 每 30 秒探测 → 恢复后自动重新启用。
              依赖「系统级 AI 模型」与后台巡检；Agent 只做可逆的启停，不会删除渠道或改动秘钥。
            </div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>每渠道保留巡检记录</label>
            <input
              v-model="form.health_keep"
              class="input"
              type="number"
              min="20"
              :disabled="!form.health_enabled"
              :placeholder="'默认 ' + def('health_keep')"
            />
            <div class="hint">超出上限的老记录会被自动裁剪，避免数据库膨胀。</div>
          </div>

          <div class="subhead">WorkBuddy 模型库自动更新</div>
          <div class="field">
            <label>
              定时刷新官方模型目录
              <span v-if="inherited('wb_catalog_auto')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span>
            </label>
            <label class="switch">
              <input v-model="form.wb_catalog_auto" type="checkbox" />
              <span class="track" />
              <span>{{ form.wb_catalog_auto ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              逐个 WorkBuddy 渠道重拉官方目录，只增/更新候选清单，不删手工登记的条目、也不自动建对外模型。
              官方上新模型后就能在「模型 → WB 聚合建模」里直接选到。
            </div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>刷新间隔（小时）</label>
            <input
              v-model="form.wb_catalog_interval_h"
              class="input"
              type="number"
              min="1"
              max="168"
              :disabled="!form.wb_catalog_auto"
              :placeholder="'默认 ' + def('wb_catalog_interval_h')"
            />
            <div class="hint">1~168 小时，默认 6。账号之间随机错峰，避免一批号同一秒打上游。</div>
          </div>

          <div class="subhead">日报与异常预警</div>
          <div class="field">
            <label>推送每日用量日报<span v-if="inherited('report_enabled')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.report_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.report_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">汇总昨日的调用量、失败率、渠道表现与巡检可用率。</div>
          </div>
          <div class="field">
            <label>推送频率</label>
            <Select v-model="form.report_weekday" aria-label="推送频率" :disabled="!form.report_enabled">
              <option value="">每天推送</option>
              <option value="1">每周一（周报）</option>
              <option value="2">每周二</option>
              <option value="3">每周三</option>
              <option value="4">每周四</option>
              <option value="5">每周五</option>
              <option value="6">每周六</option>
              <option value="0">每周日</option>
            </Select>
            <div class="hint">选「每周一」即每周一早上按推送时刻发一次系统状态卡片。</div>
          </div>
          <div class="grid-3">
            <div class="field">
              <label>推送时刻（0-23）</label>
              <input
                v-model="form.report_hour"
                class="input"
                type="number"
                min="0"
                max="23"
                :disabled="!form.report_enabled"
                :placeholder="'默认 ' + def('report_hour')"
              />
            </div>
            <div class="field">
              <label>失败率预警线（%）</label>
              <input
                v-model="form.report_fail_rate"
                class="input"
                type="number"
                min="0"
                max="100"
                :disabled="!form.report_enabled"
                :placeholder="'默认 ' + def('report_fail_rate')"
              />
            </div>
            <div class="field">
              <label>秘钥到期提醒（天）</label>
              <input
                v-model="form.report_key_days"
                class="input"
                type="number"
                min="0"
                :disabled="!form.report_enabled"
                :placeholder="'默认 ' + def('report_key_days')"
              />
            </div>
          </div>
          <div class="hint" style="margin-bottom: 16px">
            失败率与秘钥两项填 0 表示关闭对应提醒；预警线只对当天调用超过 20 次的渠道生效，
            避免小样本误报。
          </div>

          <div class="subhead">负载再平衡</div>
          <div class="grid-2">
            <div class="field">
              <label>排序依据</label>
              <Select v-model="form.balance_mode" aria-label="排序依据">
                <option value="off">关闭（按配置顺序）</option>
                <option value="prefer_healthy">优先可用率（默认）</option>
                <option value="prefer_fast">优先延迟</option>
              </Select>
              <div class="hint">多个上游/渠道时，按近期表现在运行期动态调整尝试顺序。</div>
            </div>
            <div class="field">
              <label>劣质渠道阈值（%）</label>
              <input
                v-model="form.balance_bad"
                class="input"
                type="number"
                min="0"
                max="100"
                :disabled="form.balance_mode === 'off'"
                :placeholder="'默认 ' + def('balance_bad')"
              />
              <div class="hint">可用率低于此值的渠道会被排到候选末尾。</div>
            </div>
          </div>
          <div class="hint notice-inline">
            「优先可用率」不会让 100% 与 98% 的渠道互相颠倒——只有掉到阈值以下的渠道才被降权，
            避免调度抖动导致响应缓存反复失效。
          </div>

          <div class="subhead">自动备份</div>
          <div class="field">
            <label>每日自动备份配置<span v-if="inherited('backup_auto_enabled')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.backup_auto_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.backup_auto_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              每天把渠道、模型、秘钥、技能与设置导出到数据目录 backups/ 下，误删、迁移都有底可抄。
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>备份时刻（0-23）</label>
              <input
                v-model="form.backup_auto_hour"
                class="input"
                type="number"
                min="0"
                max="23"
                :disabled="!form.backup_auto_enabled"
                :placeholder="'默认 ' + def('backup_auto_hour')"
              />
            </div>
            <div class="field">
              <label>保留份数</label>
              <input
                v-model="form.backup_auto_keep"
                class="input"
                type="number"
                min="1"
                :disabled="!form.backup_auto_enabled"
                :placeholder="'默认 ' + def('backup_auto_keep')"
              />
              <div class="hint">超出份数的旧备份自动删除，不会撑爆磁盘。</div>
            </div>
          </div>

          <div class="subhead">配置自省</div>
          <div class="row">
            <button class="btn" :class="{ 'is-loading': checking }" :disabled="checking" @click="runCheck">
              {{ checking ? '检查中…' : '运行一次自检' }}
            </button>
            <button
              v-if="selfCheck"
              class="btn"
              :class="checkText ? '' : 'btn-ghost'"
              :disabled="checkAiBusy"
              @click="interpretCheck"
            >
              {{ checkAiBusy ? '主模型解读中…' : checkText ? '重新解读' : 'AI 解读' }}
            </button>
            <span v-if="selfCheck" class="muted" style="font-size: 13px">{{ checkSummary }}</span>
          </div>
          <div v-if="checkText" class="diag-md" style="margin-top: 12px" v-html="renderMarkdown(checkText)"></div>
          <div v-else-if="checkAiBusy" class="muted" style="font-size: 13px; margin-top: 10px">
            <span class="diag-spinner" /> 主模型正在把自检发现整理成行动建议…
          </div>
          <div v-if="showCheck && selfCheck" class="checklist">
            <div
              v-for="it in selfCheck.items"
              :key="it.id"
              class="check-item"
              :class="checkClass(it.level)"
            >
              <span class="check-icon">{{ checkIcon(it.level) }}</span>
              <div>
                <div class="check-title">{{ it.title }}</div>
                <div v-if="it.detail" class="check-detail">{{ it.detail }}</div>
                <div v-if="it.hint" class="check-hint">→ {{ it.hint }}</div>
              </div>
            </div>
          </div>
          <div class="hint" style="margin-top: 12px">
            同样的检查在服务启动时也会跑一次，结论直接写进日志。
          </div>
        </section>

        <!-- 通知与告警 -->
        <section v-show="activeSection === 'alert'" class="card">
          <h3 class="card-title">通知与告警</h3>
          <p class="muted" style="margin-top: 0">
            渠道失败、持续不可用、每日日报都走这里配置的通道。Webhook 与邮件可以同时开，互不影响。
          </p>
          <div class="field">
            <label>启用失败告警<span v-if="inherited('alert_enabled')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.alert_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.alert_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">总开关。关闭时下面所有通道都不会收到失败告警。</div>
          </div>
          <div class="field">
            <label>告警 Webhook（飞书 / 企业微信 / 钉钉）</label>
            <input
              v-model="form.alert_webhook"
              class="input"
              :disabled="!form.alert_enabled"
              placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..."
            />
            <div class="hint">粘贴群机器人 Webhook；代码按域名自动选择消息格式。</div>
          </div>
          <div class="field" id="f-feishu-notify">
            <label>飞书应用推送目标 chat_id（可选）</label>
            <input
              v-model="form.notify_feishu_chat_id"
              class="input code"
              :disabled="!form.alert_enabled"
              placeholder="oc_xxxxxxxx"
            />
            <div class="hint">
              复用「飞书整合」的应用凭据，把告警与日报以卡片直推到该会话（无需群机器人）。
              私聊机器人发条消息，服务日志 [feishu-bridge] 会打印 chat_id。
            </div>
          </div>
          <div class="field">
            <label>连续失败次数才告警</label>
            <input
              v-model="form.alert_min_fails"
              class="input"
              type="number"
              min="1"
              :disabled="!form.alert_enabled"
              :placeholder="'默认 ' + def('alert_min_fails')"
            />
            <div class="hint">按模型 5 分钟窗口统计，避免偶发抖动刷屏。</div>
          </div>

          <div class="subhead">飞书深度整合（入站）</div>
          <p class="muted" style="margin-top: 0">
            让飞书消息直达中继：私聊机器人、或在群里 @机器人 说话，它会回复你。
            回复可「回环」走本站对外模型（路由/熔断/日志全记账），也可直接调用站内 Agent（主模型）指挥面板改配置。
          </p>
          <!-- 配置向导：缺哪一步一目了然，直接跳转 -->
          <div class="feishu-wizard" v-if="feishuStatus">
            <div class="fw-head">
              <span class="fw-title">配置向导</span>
              <span class="muted" style="font-size: 13px">链路状态实时来自服务端（已保存的配置）</span>
              <div class="spacer" />
              <button class="btn btn-ghost btn-sm" :disabled="feishuStatusLoading" @click="loadFeishuStatus">
                <span v-if="feishuStatusLoading" class="spinner" />刷新
              </button>
            </div>
            <div class="fw-steps">
              <div
                v-for="s in feishuSteps"
                :key="s.title"
                class="fw-step"
                :class="{ done: s.done, warn: !s.done && !s.optional, optional: !s.done && s.optional }"
              >
                <span class="fw-dot">{{ s.done ? '✓' : s.optional ? '!' : '✕' }}</span>
                <div class="fw-body">
                  <div class="fw-name">{{ s.title }}</div>
                  <div class="fw-desc">{{ s.desc }}</div>
                </div>
                <a v-if="!s.done && s.target" class="fw-jump" @click.prevent="s.target && gotoField(s.target)">去配置 →</a>
              </div>
            </div>
            <div
              v-if="feishuStatus.transport === 'ws' && !feishuStatus.ws_connected && feishuStatus.ws_last_error"
              class="fw-err"
            >
              长连接最近一次错误：{{ feishuStatus.ws_last_error }}
            </div>
          </div>
          <div class="field" id="f-feishu-enable">
            <label>启用飞书整合</label>
            <label class="switch">
              <input v-model="form.bridge_feishu_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.bridge_feishu_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">
              前置条件：在飞书开放平台创建「企业自建应用」，开通 im:message 收发权限，
              订阅 im.message.receive_v1 事件。
              推荐用「长连接」接收事件：无需公网 IP/域名、无需加解密配置，保存后自动建连。
            </div>
          </div>
          <div class="field" id="f-feishu-transport">
            <label>事件接入方式</label>
            <Select v-model="form.bridge_feishu_transport" aria-label="事件接入方式" :disabled="!form.bridge_feishu_enabled">
              <option value="ws">长连接（推荐，无需公网）</option>
              <option value="webhook">回调 URL 推送（需公网可达）</option>
            </Select>
            <div class="hint">
              长连接：在飞书「事件与回调 → 事件配置」把订阅方式改为「使用长连接接收事件」即可（需先保存本页并保持服务运行）。
            </div>
          </div>
          <div class="field" v-if="form.bridge_feishu_transport === 'webhook'">
            <label>事件订阅回调地址（复制到飞书开放平台）</label>
            <input class="input code" :value="bridgeWebhookURL" readonly @focus="($event.target as HTMLInputElement).select()" />
            <div class="hint">面板必须能被飞书服务器访问到（公网或内网穿透）。长连接模式下此地址不需要。</div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>App ID</label>
              <input
                v-model="form.bridge_feishu_app_id"
                class="input code"
                :disabled="!form.bridge_feishu_enabled"
                placeholder="cli_xxx"
              />
            </div>
            <div class="field">
              <label>App Secret</label>
              <input
                v-model="form.bridge_feishu_app_secret"
                class="input"
                type="password"
                autocomplete="new-password"
                :disabled="!form.bridge_feishu_enabled"
                placeholder="应用凭据 Secret"
              />
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>Encrypt Key（可选）</label>
              <input
                v-model="form.bridge_feishu_encrypt_key"
                class="input"
                :disabled="!form.bridge_feishu_enabled"
                placeholder="事件加密密钥，留空不加密"
              />
            </div>
            <div class="field">
              <label>Verification Token（可选）</label>
              <input
                v-model="form.bridge_feishu_token"
                class="input"
                :disabled="!form.bridge_feishu_enabled"
                placeholder="校验 Token，留空不校验"
              />
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>回复模式</label>
              <Select v-model="form.bridge_feishu_mode" aria-label="回复模式" pop-width="440px" wrap :disabled="!form.bridge_feishu_enabled">
                <option value="agent">Agent 模式 · 主模型指挥面板（查配置 / 建模型 / 改设置）</option>
                <option value="chat">Chat 模式 · 回环走对外模型对话</option>
              </Select>
              <div class="hint">Agent 模式使用「通用」里的系统级 AI 模型；Chat 模式走完整回环链路。</div>
            </div>
            <div class="field">
              <label>飞书回复模型（Chat 模式）</label>
              <Select
                v-model="form.bridge_feishu_model"
                aria-label="飞书回复模型"
                :disabled="!form.bridge_feishu_enabled || form.bridge_feishu_mode !== 'chat'"
              >
                <option value="">选择对外模型</option>
                <option value="auto">auto · 自动选型（按消息难度挑模型）</option>
                <option v-for="m in chatModels" :key="m.name" :value="m.name">{{ m.name }}</option>
              </Select>
              <div class="hint">
                选 auto：每条消息按难度评估（长度 / 图片 / 复杂关键词）自动挑合适档位的模型，
                首个候选失败自动换下一个，整条候选链走完才报错。
              </div>
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>回环秘钥（Chat 模式，可选）</label>
              <input
                v-model="form.bridge_feishu_key"
                class="input code"
                :disabled="!form.bridge_feishu_enabled || form.bridge_feishu_mode !== 'chat'"
                placeholder="留空自动取第一把启用中的秘钥"
              />
            </div>
            <div class="field">
              <label>附加系统提示词（Chat 模式，可选）</label>
              <input
                v-model="form.bridge_feishu_prompt"
                class="input"
                :disabled="!form.bridge_feishu_enabled || form.bridge_feishu_mode !== 'chat'"
                placeholder="例如：你是运维助手，回答保持简短"
              />
            </div>
          </div>
          <div class="field">
            <label>会话上下文轮数（0 = 每条消息独立，不带记忆）</label>
            <input
              v-model="form.bridge_feishu_history"
              class="input"
              type="number"
              min="0"
              max="25"
              :disabled="!form.bridge_feishu_enabled"
              placeholder="默认 10"
            />
            <div class="hint">机器人记住同一会话最近 N 轮对话，可连续追问；30 分钟没说话自动清空记忆。</div>
          </div>
          <div class="field">
            <button class="btn" :disabled="bridgeTesting || !form.bridge_feishu_enabled" @click="testBridge">
              <span v-if="bridgeTesting" class="spinner" />校验应用凭据
            </button>
            <div class="hint">先保存再校验：验证 App ID / Secret 能否正确换取应用身份凭据。</div>
          </div>

          <div class="subhead">邮件通道</div>
          <div class="field">
            <label>启用邮件通知<span v-if="inherited('email_enabled')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.email_enabled" type="checkbox" />
              <span class="track" />
              <span>{{ form.email_enabled ? '已开启' : '已关闭' }}</span>
            </label>
            <div class="hint">SMTP 直发，不依赖第三方推送服务。</div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>SMTP 服务器</label>
              <input
                v-model="form.email_host"
                class="input"
                :disabled="!form.email_enabled"
                placeholder="smtp.qq.com"
              />
            </div>
            <div class="field">
              <label>端口</label>
              <input
                v-model="form.email_port"
                class="input"
                type="number"
                :disabled="!form.email_enabled"
                :placeholder="'默认 ' + def('email_port')"
              />
              <div class="hint">465 走 SSL，其余端口走 STARTTLS。</div>
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>账号</label>
              <input
                v-model="form.email_user"
                class="input"
                :disabled="!form.email_enabled"
                placeholder="you@qq.com"
              />
            </div>
            <div class="field">
              <label>密码 / 授权码</label>
              <input
                v-model="form.email_pass"
                class="input"
                type="password"
                autocomplete="new-password"
                :disabled="!form.email_enabled"
                :placeholder="emailPassSet ? '已配置（留空则不改动）' : 'SMTP 授权码，不是登录密码'"
              />
            </div>
          </div>
          <div class="grid-2">
            <div class="field">
              <label>发件人（可选）</label>
              <input
                v-model="form.email_from"
                class="input"
                :disabled="!form.email_enabled"
                placeholder="留空则用账号"
              />
            </div>
            <div class="field">
              <label>收件人</label>
              <input
                v-model="form.email_to"
                class="input"
                :disabled="!form.email_enabled"
                placeholder="多个用逗号分隔"
              />
            </div>
          </div>
          <div class="field">
            <label>跳过 TLS 证书校验<span v-if="inherited('email_insecure')" class="tag-default" title="未单独配置，当前状态来自服务端默认值">默认</span></label>
            <label class="switch">
              <input v-model="form.email_insecure" type="checkbox" :disabled="!form.email_enabled" />
              <span class="track" />
              <span>{{ form.email_insecure ? '已跳过' : '正常校验' }}</span>
            </label>
            <div class="hint">仅在自签证书的自建邮件服务上打开，公网邮箱不要开。</div>
          </div>
          <div class="field" style="margin-bottom: 0">
            <label>面板对外地址（可选）</label>
            <input
              v-model="form.public_url"
              class="input"
              placeholder="https://relay.example.com"
            />
            <div class="hint">
              填了之后，通知里会附上可直接点开面板的链接。
              穿透后的对外链接在「备份与接入 → 客户端接入」里配置和测试。
            </div>
          </div>

          <div class="row" style="margin-top: 18px">
            <button class="btn" :class="{ 'is-loading': notifying }" :disabled="notifying || loading" @click="testNotify">
              {{ notifying ? '发送中…' : '发送测试通知' }}
            </button>
            <span class="muted" style="font-size: 13px">用已保存的配置真实推送一条</span>
          </div>
          <div class="hint notice-inline">
            收不到？先保存设置再点测试；仍失败就看服务端日志里的 <code>[notify]</code> 行，
            常见原因是未开 SMTP 服务或用错了登录密码（多数邮箱要单独申请授权码）。
          </div>
        </section>

        <!-- 备份与接入 -->
        <template v-if="activeSection === 'backup'">
          <section class="card" style="margin-bottom: 16px">
            <h3 class="card-title">客户端接入</h3>
            <p class="muted" style="margin-top: 0">任何兼容 OpenAI 的客户端填这两项即可使用：</p>
            <div class="meta-list">
              <dt>Base URL</dt>
              <dd class="mono">{{ publicBaseURL || baseURL }}</dd>
              <dt>API Key</dt>
              <dd class="mono">在「秘钥」页创建后复制</dd>
            </div>
            <div class="hint" style="margin-top: 16px">
              对外接口包括 /v1/chat/completions、/v1/images/generations、/v1/embeddings 与任务式的 /v1/videos。
            </div>
          </section>

          <section class="card" style="margin-bottom: 16px">
            <h3 class="card-title">穿透对外链接</h3>
            <p class="muted" style="margin-top: 0">
              用 frp / Cloudflare Tunnel / 花生壳等把本服务穿透到公网后，把外网地址填在这里。
              通知回链、给别人的分享链接都会用它；留空则按浏览器当前访问地址推断。
            </p>
            <div class="field">
              <label>对外链接</label>
              <div class="row">
                <input
                  v-model="form.public_url"
                  class="input"
                  style="flex: 1"
                  placeholder="https://relay.example.com（不带尾部斜杠）"
                  @keydown.enter="testPublicUrl"
                />
                <button
                  class="btn"
                  :class="{ 'is-loading': pubChecking }"
                  :disabled="pubChecking"
                  @click="testPublicUrl"
                >
                  {{ pubChecking ? '测试中…' : '测试连通' }}
                </button>
              </div>
              <div v-if="pubCheckResult" class="hint" :style="{ color: pubCheckResult.ok ? 'var(--ok, #22a06b)' : 'var(--bad, #d64545)' }">
                <template v-if="pubCheckResult.ok">
                  ✓ 连通正常（{{ pubCheckResult.url }}，{{ pubCheckResult.latency_ms }}ms）——穿透已生效，可以把这个地址和秘钥发给客户端用了
                </template>
                <template v-else>✗ {{ pubCheckResult.error }}</template>
              </div>
              <div v-else class="hint">
                没填 scheme 时默认按 https 处理；http 穿透请显式写 http://。
                测试是服务端真实请求一次「对外链接/healthz」，通没通当场见分晓。
              </div>
            </div>
          </section>

          <section class="card">
            <h3 class="card-title">配置备份</h3>
            <p class="muted" style="margin-top: 0">
              导出全部渠道、模型、秘钥、技能、模型库与设置，便于迁移或留档。
            </p>
            <div class="row">
              <button class="btn" :disabled="backupBusy" @click="exportBackup">导出配置</button>
              <label class="btn" style="cursor: pointer">
                导入配置
                <input type="file" accept="application/json" style="display: none" @change="onImportFile" />
              </label>
            </div>
            <div class="hint" style="margin-top: 12px">
              导入为合并方式：同名的渠道 / 模型 / 秘钥 / 技能会被更新，不会删除现有数据。
            </div>
          </section>
        </template>
      </div>
    </div>

    <!-- 底部固定保存条：滚到哪都能保存，不用回到顶部 -->
    <div class="settings-savebar" :class="{ dirty }">
      <span class="muted" style="font-size: 13px">
        <template v-if="dirty">有未保存的改动<template v-if="dirtySections.length">（{{ dirtySections.join('、') }}）</template></template>
        <template v-else>所有改动均已保存</template>
      </span>
      <div class="spacer" />
      <span v-if="dirty" class="muted" style="font-size: 11px">Ctrl+S</span>
      <button
        class="btn btn-primary"
        :class="{ 'is-loading': saving }"
        :disabled="saving || loading || !dirty"
        @click="save"
      >
        {{ saving ? '保存中…' : '保存设置' }}
      </button>
    </div>
  </div>
</template>
