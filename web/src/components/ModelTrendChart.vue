<script setup lang="ts">
// 纯 SVG 折线图：不引图表库，避免为一张图拉进几十 KB。
// 设计要点：
//   · 颜色取自 CSS 变量（--accent 系列），深/浅主题自动跟随
//   · 悬停显示竖线与该日各系列的值，鼠标移出即隐藏
//   · 只有一条系列时不画图例，标题已经说明它是什么
import { computed, ref } from 'vue'

export interface TrendSeries {
  name: string
  values: number[]
  /** 可选：覆盖自动配色（传 CSS 颜色值） */
  color?: string
}

const props = withDefaults(
  defineProps<{
    /** X 轴标签，等长于每个系列的 values */
    labels: string[]
    series: TrendSeries[]
    height?: number
    /** 数值格式化（tooltip 与 Y 轴） */
    format?: (n: number) => string
    /** 是否显示网格线 */
    grid?: boolean
  }>(),
  { height: 220, grid: true, format: (n: number) => String(n) },
)

// 调色板：品牌紫 → 青 → 绿 → 黄 → 红 → 蓝，与设计系统语义色同源。
const PALETTE = [
  'var(--accent)',
  'var(--accent-2)',
  'var(--ok)',
  'var(--warn)',
  'var(--danger)',
  '#a78bfa',
  '#38bdf8',
  '#fb923c',
]

const W = 720
const PAD_L = 46
const PAD_R = 12
const PAD_T = 12
const PAD_B = 26

const innerW = W - PAD_L - PAD_R
const innerH = computed(() => props.height - PAD_T - PAD_B)

const maxValue = computed(() => {
  let m = 0
  for (const s of props.series) for (const v of s.values) if (v > m) m = v
  return m || 1
})

/** Y 轴取整刻度：给一个好看的步长，避免出现 1234.5 这种刻度。 */
const yTicks = computed(() => {
  const max = maxValue.value
  // 步长取「1/2/5 × 10^n」里第一个让刻度数不超过 5 的值。
  // 注意：最后一个刻度必须 >= max，否则折线会冲出画布顶部。
  const raw = max / 4
  const mag = Math.pow(10, Math.floor(Math.log10(raw || 1)))
  let step = mag
  for (const m of [1, 2, 5, 10]) {
    step = m * mag
    if (Math.ceil(max / step) <= 4) break
  }
  const top = Math.ceil(max / step) * step
  const out: number[] = []
  for (let v = 0; v <= top + step * 0.0001; v += step) out.push(Math.round(v * 1e6) / 1e6)
  return out
})

const yMax = computed(() => yTicks.value[yTicks.value.length - 1] || 1)

function xAt(i: number): number {
  const n = props.labels.length
  if (n <= 1) return PAD_L + innerW / 2
  return PAD_L + (i / (n - 1)) * innerW
}

function yAt(v: number): number {
  return PAD_T + innerH.value - (v / yMax.value) * innerH.value
}

const paths = computed(() =>
  props.series.map((s, si) => {
    const color = s.color || PALETTE[si % PALETTE.length]
    const pts = s.values.map((v, i) => `${xAt(i).toFixed(1)},${yAt(v).toFixed(1)}`)
    return { name: s.name, color, d: pts.length ? 'M' + pts.join('L') : '' }
  }),
)

/** X 轴标签抽稀：点太多时只标首、中、尾，避免重叠成一团黑。 */
const xLabels = computed(() => {
  const n = props.labels.length
  if (!n) return []
  const maxTicks = 7
  const step = Math.max(1, Math.ceil(n / maxTicks))
  const out: { x: number; text: string }[] = []
  for (let i = 0; i < n; i += step) out.push({ x: xAt(i), text: props.labels[i] })
  const last = n - 1
  if (last > 0 && out[out.length - 1]?.x !== xAt(last)) out.push({ x: xAt(last), text: props.labels[last] })
  return out
})

/* ---------------- 悬停 ---------------- */
const hover = ref<number | null>(null)
const svgEl = ref<SVGSVGElement | null>(null)

function onMove(e: MouseEvent) {
  const svg = svgEl.value
  if (!svg) return
  const rect = svg.getBoundingClientRect()
  // getBoundingClientRect 是缩放后的尺寸，换算回 viewBox 坐标。
  const px = ((e.clientX - rect.left) / rect.width) * W
  const n = props.labels.length
  if (n === 0) return
  const ratio = (px - PAD_L) / innerW
  const idx = Math.round(ratio * (n - 1))
  hover.value = Math.min(n - 1, Math.max(0, idx))
}

const tipRows = computed(() => {
  const i = hover.value
  if (i === null) return []
  return props.series.map((s, si) => ({
    name: s.name,
    color: s.color || PALETTE[si % PALETTE.length],
    value: props.format(s.values[i] ?? 0),
  }))
})

/** tooltip 贴着竖线，靠右时翻到左侧，避免出画面。 */
const tipStyle = computed(() => {
  const i = hover.value
  if (i === null) return {}
  const x = xAt(i)
  const pct = (x / W) * 100
  return pct > 62
    ? { right: `${100 - pct + 2}%`, left: 'auto' }
    : { left: `${pct + 2}%`, right: 'auto' }
})
</script>

<template>
  <div class="trend-chart">
    <svg
      ref="svgEl"
      :viewBox="`0 0 ${W} ${height}`"
      preserveAspectRatio="none"
      class="trend-svg"
      :style="{ height: height + 'px' }"
      @mousemove="onMove"
      @mouseleave="hover = null"
    >
      <!-- 横向网格 -->
      <g v-if="grid">
        <line
          v-for="(t, i) in yTicks"
          :key="'g' + i"
          :x1="PAD_L"
          :x2="W - PAD_R"
          :y1="yAt(t)"
          :y2="yAt(t)"
          class="grid-line"
        />
      </g>

      <!-- Y 轴刻度 -->
      <text v-for="(t, i) in yTicks" :key="'y' + i" :x="PAD_L - 8" :y="yAt(t) + 4" class="axis-text" text-anchor="end">
        {{ format(t) }}
      </text>

      <!-- 折线 -->
      <path v-for="(p, i) in paths" :key="'p' + i" :d="p.d" class="series-line" :style="{ stroke: p.color }" />

      <!-- 悬停竖线 -->
      <line
        v-if="hover !== null"
        :x1="xAt(hover)"
        :x2="xAt(hover)"
        :y1="PAD_T"
        :y2="PAD_T + innerH"
        class="hover-line"
      />
      <circle
        v-if="hover !== null"
        v-for="(s, i) in series"
        :key="'h' + i"
        :cx="xAt(hover)"
        :cy="yAt(s.values[hover] ?? 0)"
        r="3.5"
        class="hover-dot"
        :style="{ fill: s.color || PALETTE[i % PALETTE.length] }"
      />

      <!-- X 轴标签 -->
      <text v-for="(l, i) in xLabels" :key="'x' + i" :x="l.x" :y="height - 8" class="axis-text" text-anchor="middle">
        {{ l.text }}
      </text>
    </svg>

    <div v-if="hover !== null" class="trend-tip" :style="tipStyle">
      <div class="tip-day">{{ labels[hover] }}</div>
      <div v-for="r in tipRows" :key="r.name" class="tip-row">
        <span class="tip-dot" :style="{ background: r.color }" />
        <span class="tip-name clamp-1">{{ r.name }}</span>
        <span class="tip-val">{{ r.value }}</span>
      </div>
    </div>

    <div v-if="series.length > 1" class="trend-legend">
      <span v-for="(s, i) in series" :key="s.name" class="legend-item">
        <span class="legend-dot" :style="{ background: s.color || PALETTE[i % PALETTE.length] }" />
        <span class="clamp-1">{{ s.name }}</span>
      </span>
    </div>
  </div>
</template>

<style scoped>
.trend-chart {
  position: relative;
  width: 100%;
}
.trend-svg {
  display: block;
  width: 100%;
  overflow: visible;
}
.grid-line {
  stroke: var(--hairline);
  stroke-width: 1;
  vector-effect: non-scaling-stroke;
}
.axis-text {
  fill: var(--text-mute);
  font-size: 10px;
  font-family: inherit;
}
.series-line {
  fill: none;
  stroke-width: 2;
  stroke-linejoin: round;
  stroke-linecap: round;
  vector-effect: non-scaling-stroke;
}
.hover-line {
  stroke: var(--border-strong);
  stroke-width: 1;
  stroke-dasharray: 3 3;
  vector-effect: non-scaling-stroke;
}
.hover-dot {
  stroke: var(--bg);
  stroke-width: 1.5;
  vector-effect: non-scaling-stroke;
}

/* tooltip：实色面板 + 投影，不用磨砂（图表上叠磨砂会糊） */
.trend-tip {
  position: absolute;
  top: 8px;
  min-width: 132px;
  max-width: 240px;
  padding: 8px 10px;
  border-radius: var(--r-xs);
  border: 1px solid var(--border);
  background: var(--bg-elev-2);
  box-shadow: var(--card-shadow);
  pointer-events: none;
  z-index: 3;
}
.tip-day {
  font-size: 11px;
  color: var(--text-mute);
  margin-bottom: 5px;
  font-variant-numeric: tabular-nums;
}
.tip-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  line-height: 1.7;
}
.tip-dot,
.legend-dot {
  width: 7px;
  height: 7px;
  border-radius: 2px;
  flex: none;
}
.tip-name {
  flex: 1;
  min-width: 0;
  color: var(--text-dim);
}
.tip-val {
  font-variant-numeric: tabular-nums;
  color: var(--text);
  font-weight: 600;
}

.trend-legend {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 14px;
  margin-top: 8px;
  padding-top: 2px;
}
.legend-item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--text-dim);
  max-width: 150px;
}
</style>
