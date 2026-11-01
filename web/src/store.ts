import { reactive, ref } from 'vue'
import type { Meta, Model, Provider, Skill } from './api'

// 全局共享状态：面板元信息与跨页面复用列表。
export const state = reactive({
  meta: null as Meta | null,
  loading: false,
})

export const providers = ref<Provider[]>([])
export const models = ref<Model[]>([])
export const skills = ref<Skill[]>([])

export const panelTitle = ref('模型中转站')

// ---------- 面板偏好 ----------
// 偏好本身存在服务端 settings 表里（便于换设备后一致），但只影响前端呈现。

export type ThemeMode = 'dark' | 'light' | 'system'

const THEME_ORDER: ThemeMode[] = ['dark', 'light', 'system']
const THEME_LABELS: Record<string, string> = { dark: '深色', light: '浅色', system: '跟随系统' }

// ---------- 背景 ----------
// 毛玻璃要有「东西可模糊」才成立：纯色背景下 backdrop-filter 什么都糊不到，
// 面板就退化成一块不透明塑料。所以这里提供几套自带细节的底纹，
// 也允许用户塞自己的图片，再配合可调遮罩把亮度压到文字能读的程度。

export type BgMode = 'mesh' | 'grid' | 'dots' | 'noise' | 'custom' | 'none'
export type BgFit = 'cover' | 'contain' | 'tile'

export const BG_MODES: { value: BgMode; label: string; hint: string }[] = [
  { value: 'mesh', label: '雾面明暗', hint: '几团大尺度明暗，最接近真实磨砂玻璃' },
  { value: 'grid', label: '细网格', hint: '高频线条被模糊后化成乳白雾面' },
  { value: 'dots', label: '点阵', hint: '点阵被模糊成细腻的砂面' },
  { value: 'noise', label: '颗粒', hint: '满屏噪点，最像喷砂玻璃' },
  { value: 'custom', label: '自定义图片', hint: '用自己的图片做背景，底色随图走' },
  { value: 'none', label: '不使用', hint: '回到纯色背景，面板将接近纯色' },
]

const BG_MODE_VALUES = BG_MODES.map((m) => m.value)
const BG_CACHE_KEY = 'relay.background.v1'

function clampInt(v: unknown, min: number, max: number, fallback: number): number {
  const n = Math.round(Number(v))
  if (!Number.isFinite(n)) return fallback
  return Math.min(max, Math.max(min, n))
}

// 背景图（base64）在设置表里，要等 /api/meta 回来才生效，
// 首屏会先闪一下纯色。所以本地再镜像一份，启动瞬间就铺上。
interface BgPrefs {
  bgMode: BgMode
  bgImage: string
  bgFit: BgFit
  bgBlur: number
  bgVeil: number
}

function readBgCache(): Partial<BgPrefs> {
  try {
    const raw = localStorage.getItem(BG_CACHE_KEY)
    return raw ? (JSON.parse(raw) as Partial<BgPrefs>) : {}
  } catch {
    return {}
  }
}

const cachedBg = readBgCache()

function pickBgMode(v: unknown): BgMode {
  return BG_MODE_VALUES.includes(v as BgMode) ? (v as BgMode) : 'mesh'
}

function pickBgFit(v: unknown): BgFit {
  return v === 'contain' || v === 'tile' ? v : 'cover'
}

export const prefs = reactive({
  theme: 'dark' as ThemeMode,
  defaultPage: '/',
  autoRefreshSec: 0,
  compact: false,
  confirmDanger: true,
  bgMode: pickBgMode(cachedBg.bgMode),
  bgImage: typeof cachedBg.bgImage === 'string' ? cachedBg.bgImage : '',
  bgFit: pickBgFit(cachedBg.bgFit),
  bgBlur: clampInt(cachedBg.bgBlur, 0, 40, 8),
  bgVeil: clampInt(cachedBg.bgVeil, 0, 92, 38),
})

// applyBackdrop 把背景偏好摊成 CSS 变量，样式表只认变量、不认模式名，
// 这样加一套新底纹只需要再加一个 --bg-preset-* 定义。
// 尺寸与平铺必须按「层」给：网格预设的线层要固定 46px 并平铺，
// 底下的渐变层又要铺满，混在一起就只能退化成一条写死的值。
const BG_PRESET_SIZE: Record<string, string> = {
  mesh: 'cover',
  grid: '46px 46px, 46px 46px, cover, cover',
  dots: '26px 26px, cover',
  noise: '200px 200px, cover',
}

const BG_PRESET_REPEAT: Record<string, string> = {
  mesh: 'no-repeat',
  grid: 'repeat, repeat, no-repeat, no-repeat',
  dots: 'repeat, no-repeat',
  noise: 'repeat, no-repeat',
}

export function applyBackdrop() {
  const root = document.documentElement
  const mode = prefs.bgMode
  let image = 'none'
  let size = 'cover'
  let repeat = 'no-repeat'

  if (mode === 'custom') {
    if (prefs.bgImage) {
      // 引号与反斜杠必须转义，否则 data URI / 带参 URL 会把 url() 拆坏。
      image = `url("${prefs.bgImage.replace(/["\\]/g, '\\$&')}")`
      if (prefs.bgFit === 'contain') {
        size = 'contain'
      } else if (prefs.bgFit === 'tile') {
        size = 'auto'
        repeat = 'repeat'
      }
    }
  } else if (mode !== 'none') {
    image = `var(--bg-preset-${mode})`
    size = BG_PRESET_SIZE[mode] || 'cover'
    repeat = BG_PRESET_REPEAT[mode] || 'no-repeat'
  }

  root.style.setProperty('--bg-image', image)
  root.style.setProperty('--bg-size', size)
  root.style.setProperty('--bg-repeat', repeat)
  root.style.setProperty('--bg-img-blur', `${prefs.bgBlur}px`)
  // 纯色模式不需要压暗，遮罩完全透明，露出 --bg 本身。
  const veil = mode === 'none' ? 0 : prefs.bgVeil / 100
  root.style.setProperty('--bg-veil-a', veil.toFixed(3))
  root.dataset.bg = mode === 'none' ? 'plain' : 'on'

  const snapshot = JSON.stringify({
    bgMode: prefs.bgMode,
    bgImage: prefs.bgImage,
    bgFit: prefs.bgFit,
    bgBlur: prefs.bgBlur,
    bgVeil: prefs.bgVeil,
  })
  // 背景图 base64 可能几百 KB，回到页面就重写一次太亏，值没变就跳过。
  if (snapshot !== lastBgSnapshot) {
    lastBgSnapshot = snapshot
    try {
      localStorage.setItem(BG_CACHE_KEY, snapshot)
    } catch {
      // 配额满（图片太大）时放弃缓存：下次启动会慢一拍，但功能不受影响。
    }
  }
}

let lastBgSnapshot = cachedBg.bgMode ? JSON.stringify(cachedBg) : ''

applyBackdrop()

export function themeLabel(mode: string): string {
  return THEME_LABELS[mode] || THEME_LABELS.dark
}

// prefersLight 用于「跟随系统」模式，系统配色变化时自动重绘。
const prefersLight = window.matchMedia('(prefers-color-scheme: light)')

function effectiveTheme(): 'dark' | 'light' {
  if (prefs.theme === 'system') {
    return prefersLight.matches ? 'light' : 'dark'
  }
  return prefs.theme
}

export function applyTheme() {
  document.documentElement.dataset.theme = effectiveTheme()
  // 切换主题时短暂开启色彩过渡（.theme-anim），让深↔浅平滑渐变，
  // 但不影响日常的 hover 反馈，也避免首屏加载时整页闪烁。
  if (typeof document !== 'undefined' && typeof window !== 'undefined') {
    const root = document.documentElement
    root.classList.add('theme-anim')
    window.clearTimeout((applyTheme as unknown as { _tid?: number })._tid)
    ;(applyTheme as unknown as { _tid?: number })._tid = window.setTimeout(() => {
      root.classList.remove('theme-anim')
    }, 360)
  }
}

export function applyCompact() {
  document.documentElement.dataset.density = prefs.compact ? 'compact' : 'cozy'
}

// cycleTheme 供侧边栏的快捷按钮在三档主题之间循环。
export function cycleTheme(): ThemeMode {
  const next = THEME_ORDER[(THEME_ORDER.indexOf(prefs.theme) + 1) % THEME_ORDER.length]
  prefs.theme = next
  applyTheme()
  return next
}

// applyPrefs 用服务端设置刷新本地偏好并立即生效。
export function applyPrefs(settings?: Record<string, string>) {
  const s = settings || {}
  const theme = (s.theme || 'dark') as ThemeMode
  prefs.theme = THEME_ORDER.includes(theme) ? theme : 'dark'
  prefs.defaultPage = s.default_page || '/'
  prefs.autoRefreshSec = Math.max(0, Number(s.auto_refresh_sec) || 0)
  prefs.compact = s.compact === 'on'
  // 默认开启二次确认，只有显式关闭才不拦截危险操作。
  prefs.confirmDanger = s.confirm_danger !== 'off'
  prefs.bgMode = pickBgMode(s.bg_mode || 'mesh')
  prefs.bgImage = s.bg_image || ''
  prefs.bgFit = pickBgFit(s.bg_fit)
  prefs.bgBlur = clampInt(s.bg_blur, 0, 40, 8)
  prefs.bgVeil = clampInt(s.bg_veil, 0, 92, 38)
  applyTheme()
  applyCompact()
  applyBackdrop()
}

prefersLight.addEventListener('change', () => {
  if (prefs.theme === 'system') applyTheme()
})

applyTheme()
applyCompact()

// 轻量提示条。
export interface ToastItem {
  id: number
  type: 'success' | 'error' | 'info'
  message: string
}

export const toasts = ref<ToastItem[]>([])

// ---------- 全局确认弹窗 ----------
// 供「危险操作二次确认」使用：prefs.confirmDanger 关闭时直接放行。

export interface ConfirmState {
  open: boolean
  title: string
  message: string
  confirmText: string
  danger: boolean
}

export const confirmState = reactive<ConfirmState>({
  open: false,
  title: '',
  message: '',
  confirmText: '确定',
  danger: true,
})

let confirmResolve: ((ok: boolean) => void) | null = null

export function confirmDialog(options: {
  title: string
  message?: string
  confirmText?: string
  danger?: boolean
}): Promise<boolean> {
  if (!prefs.confirmDanger) {
    return Promise.resolve(true)
  }
  // 重复触发时先结算上一个，避免 Promise 悬挂。
  if (confirmResolve) {
    confirmResolve(false)
    confirmResolve = null
  }
  confirmState.open = true
  confirmState.title = options.title
  confirmState.message = options.message || ''
  confirmState.confirmText = options.confirmText || '确定'
  confirmState.danger = options.danger !== false
  return new Promise((resolve) => {
    confirmResolve = resolve
  })
}

export function resolveConfirm(ok: boolean) {
  confirmState.open = false
  if (confirmResolve) {
    confirmResolve(ok)
    confirmResolve = null
  }
}

let toastSeq = 0

// toast 会「排队去重」：短时间内同文案同类型的提示只留一条，避免连点按钮刷屏。
export function toast(message: string, type: ToastItem['type'] = 'success') {
  const dup = toasts.value.find((t) => t.message === message && t.type === type)
  if (dup) {
    dup.id = ++toastSeq
    return
  }
  const id = ++toastSeq
  toasts.value.push({ id, type, message })
  if (toasts.value.length > 4) {
    toasts.value.splice(0, toasts.value.length - 4)
  }
  setTimeout(() => dismissToast(id), 3600)
}

export function dismissToast(id: number) {
  toasts.value = toasts.value.filter((t) => t.id !== id)
}
