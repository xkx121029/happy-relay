// liquid.ts — 面板液态玻璃（liquidGL v3）· 玻璃底板架构
//
// ============================ 核心思路 ============================
// liquidGL 的默认用法是「透镜盖在内容容器上」：库用 CSS mask 把目标的真实 DOM
// 挖掉，再靠内容层 canvas 把内容重绘到玻璃上方。这在 Vue 动态面板上必炸——
// 异步内容（图表、进度条）晚到时内容层不重绘 → 整卡白板；sticky/overflow:hidden
// 的容器还会把画布裁掉 → 侧栏空白。
//
// 所以这里改成「玻璃底板」：给每张卡在 body 下的独立覆盖层里放一个**空的**
// 玻璃面层（.lg-pane），尺寸/位置跟随卡片；卡片自身背景与伪元素让位（.lg-glass），
// 真实内容原样浮在玻璃上方。透镜里永远没有文字，因此：
//   - 不可能白板（内容层不参与，content: false）
//   - 不可能串位（不注册动态节点，快照只取纯背景层 .bg-photo）
//   - 不可能遮挡交互（面层 pointer-events: none）
//
// 层级：#lg-layer(z1) → 玻璃画布 → #app(z10) 内容。卡片透明即露出玻璃。
//
// 覆盖层不在 Vue 的挂载子树里，重渲染不会删掉面层；位置由滚动/rAF 同步。

/** 玻璃化目标：卡片、统计卡、侧栏。 */
const TARGET = '.card, .stat, .sidebar'

/** 玻璃参数：折射/倒角负责"玻璃感"，tint 压住对比度。 */
const BASE = {
  snapshot: '.bg-photo', // 只折射纯背景层，绝不拍整页（拍整页会串位）
  content: false, // 面层是空的，不需要内容层
  shadow: true,
  specular: true, // 镜面流动高光：平滑背景上最主要的"玻璃感"来源
  reveal: 'none',
  tilt: false,
  draggable: false,
  interaction: 'none',
  helper: false,
  resolution: 1.5,
  magnify: 1,
  refraction: 0.02,
  bevelDepth: 0.11,
  bevelWidth: 0.2,
  frost: 3,
  tint: 'rgba(255, 255, 255, 0.04)',
  zIndex: 6, // 画布落位 = zIndex - 1 = 5，仍在 #app(10) 之下
}

let booted = false
let layer: HTMLDivElement | null = null
let lib: any = null
/** 卡片 → 玻璃面层。用 Map 保证一张卡只有一个面层，不会重复 addLens。 */
const paneByCard = new Map<HTMLElement, HTMLDivElement>()
let rafPending = false
let tickTimer: ReturnType<typeof setInterval> | undefined

/** 是否启用液态玻璃：默认开启，?noliquid / localStorage liquid-off=1 可关。 */
export function liquidEnabled(): boolean {
  try {
    const q = new URLSearchParams(location.search)
    if (q.has('noliquid')) return false
    if (q.has('liquid')) return true
    if (localStorage.getItem('liquid-off') === '1') return false
  } catch {
    /* localStorage 不可用时按开启处理 */
  }
  return true
}

/** 持久化开关：写 localStorage，刷新生效。 */
export function setLiquidEnabled(on: boolean) {
  try {
    if (on) localStorage.removeItem('liquid-off')
    else localStorage.setItem('liquid-off', '1')
  } catch {
    /* ignore */
  }
}

/** 把每个面层对齐到对应卡片的视口矩形。 */
function syncPanes(): void {
  for (const [card, pane] of paneByCard) {
    if (!card.isConnected) continue
    const b = card.getBoundingClientRect()
    const s = pane.style
    s.left = `${Math.round(b.left)}px`
    s.top = `${Math.round(b.top)}px`
    s.width = `${Math.round(b.width)}px`
    s.height = `${Math.round(b.height)}px`
    // 完全滚出视口的面层隐藏，省得库白算
    s.visibility = b.bottom < -4 || b.top > window.innerHeight + 4 ? 'hidden' : 'visible'
  }
}

function scheduleSync(): void {
  if (rafPending) return
  rafPending = true
  requestAnimationFrame(() => {
    rafPending = false
    syncPanes()
  })
}

/** 扫描新增的卡片，补建面层并增量注册进库（同 snapshot/anchor/zIndex 会复用同一画布）。 */
function collect(): void {
  if (!layer || typeof lib !== 'function') return
  // 先清理已被 Vue 移除的卡片：面层要一起销毁，否则会攒下一堆残影
  for (const [card, pane] of paneByCard) {
    if (!card.isConnected) {
      pane.remove()
      paneByCard.delete(card)
    }
  }
  const fresh: HTMLDivElement[] = []
  document.querySelectorAll<HTMLElement>(TARGET).forEach((card) => {
    if (paneByCard.has(card)) return
    const cs = getComputedStyle(card)
    const pane = document.createElement('div')
    pane.className = 'lg-pane'
    pane.setAttribute('aria-hidden', 'true')
    pane.style.borderRadius = cs.borderRadius
    layer!.appendChild(pane)
    paneByCard.set(card, pane)
    // 卡片自身背景 / backdrop-filter / 伪元素让位给玻璃底板
    card.classList.add('lg-glass')
    fresh.push(pane)
  })
  if (!fresh.length) return
  syncPanes()
  fresh.forEach((p) => p.classList.add('lg-fresh'))
  try {
    lib({ ...BASE, target: '.lg-fresh' })
  } catch (e) {
    console.warn('[liquidGL] 注册失败', e)
  } finally {
    fresh.forEach((p) => p.classList.remove('lg-fresh'))
  }
}

/** 首屏初始化。库未就绪或已关闭时静默跳过，不影响面板本身。 */
export function bootLiquid(): void {
  if (booted || !liquidEnabled()) return
  lib = (window as any).liquidGL
  if (typeof lib !== 'function') return
  booted = true
  try {
    layer = document.createElement('div')
    layer.id = 'lg-layer'
    document.body.appendChild(layer)
    // 玻璃底板在内容下方：#app 提到覆盖层之上，卡片透明即可透出玻璃
    const app = document.getElementById('app')
    if (app) {
      app.style.position = 'relative'
      app.style.zIndex = '10'
    }
    collect()
    // 首屏数据异步到达：补几轮扫描
    for (const d of [400, 1200, 2600]) setTimeout(() => collect(), d)
    // 滚动/缩放同步位置
    window.addEventListener('scroll', scheduleSync, { passive: true })
    window.addEventListener('resize', scheduleSync)
    // 图表渲染/展开收起会改卡片高度：低频兜底同步 + 补建
    tickTimer = setInterval(() => {
      collect()
      syncPanes()
    }, 500)
    // 路由切换：新页面挂载后补建面层
    const appEl = document.getElementById('app')
    if (appEl && typeof MutationObserver === 'function') {
      const mo = new MutationObserver(() => {
        if (rafPending) return
        rafPending = true
        requestAnimationFrame(() => {
          rafPending = false
          collect()
        })
      })
      mo.observe(appEl, { childList: true, subtree: true })
    }
  } catch (e) {
    console.warn('[liquidGL] 初始化失败，已保持原生样式', e)
    booted = false
    layer?.remove()
    layer = null
    paneByCard.clear()
  }
}

/** 路由切换后调用：补建新卡片的面层并对齐位置。 */
export function applyLiquid(): void {
  if (!booted) return
  collect()
  scheduleSync()
}

/** 停止（切到 ?noliquid 或调试用）：移除面层与画布，恢复卡片原生样式。 */
export function stopLiquid(): void {
  if (!booted) return
  booted = false
  if (tickTimer) clearInterval(tickTimer)
  paneByCard.forEach((_p, card) => card.classList.remove('lg-glass'))
  paneByCard.clear()
  layer?.remove()
  layer = null
}
