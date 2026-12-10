<script setup lang="ts">
/* ============================================================================
   Select —— 本站自己的选择器（v4.2）
   ----------------------------------------------------------------------------
   原生 <select> 的下拉由系统绘制，深色主题下弹出层是亮白列表、行高不可控、
   长选项不能换行，和 v4 的实色面板完全不是一个体系。这里改成自绘浮层：

     · 触发器沿用 .input 的尺寸与边框语言，浮层用 --bg-elev + --shadow
     · 浮层 Teleport 到 body 并 fixed 定位，弹窗/滚动容器里不会被裁切
     · 键盘全操作：↑↓ / Home / End / Enter / Esc / 字母跳选
     · 选项多（≥10）自动出现搜索框，也可用 :searchable 强制开关
     · 支持分组、禁用、副标注（hint）、状态点，必要时用 :options 传结构

   兼容旧写法：不传 :options 时，直接读取默认插槽里的 <option>。
   这样各页面只需把 <select> 换成 <Select>，不必重排 option 逻辑。
   ========================================================================= */
import {
  Comment, Fragment, computed, isVNode, nextTick, onBeforeUnmount, onMounted,
  ref, useSlots, watch, type VNode,
} from 'vue'

type Val = string | number | boolean | null | undefined

interface Opt {
  value: Val
  label: string
  /** 右侧的浅色补充说明，例如「默认」「已禁用」 */
  hint?: string
  disabled?: boolean
  /** 分组名，同组选项自动插一条 11px 小标题 */
  group?: string
  /** 左侧状态点：ok / warn / danger / mute / accent，或任意 CSS 颜色 */
  dot?: string
}

const props = withDefaults(defineProps<{
  modelValue?: Val
  /** 结构化选项；留空则从默认插槽的 <option> 解析 */
  options?: Opt[]
  placeholder?: string
  disabled?: boolean
  size?: 'sm' | 'md'
  /** 触发器宽度，例如 '180px'；不传则由外层布局决定 */
  width?: string
  /** true 强制搜索框、false 关闭；默认 auto（选项 ≥10 才出现） */
  searchable?: boolean | 'auto'
  /**
   * 允许输入候选项之外的自定义值：搜索框强制打开，输入内容不在选项里时
   * 多出「使用自定义值」一行；失焦 / 回车 / Tab 会把输入落定。
   * 用于「上游模型名」这类既可挑目录又能手填任意 id 的字段。
   */
  creatable?: boolean
  clearable?: boolean
  align?: 'start' | 'end'
  /** 浮层最小宽度（可大于触发器），长文案选项用得上 */
  popWidth?: string
  /** 选项文案允许换行，不再单行省略 */
  wrap?: boolean
  emptyText?: string
  ariaLabel?: string
}>(), {
  // 必须给默认值：Boolean 出现在联合类型里时，Vue 会把「未传」强转成 false，
  // 那样 auto 分支永远走不到，搜索框就再也不出现了。
  searchable: 'auto',
  size: 'md',
  align: 'start',
  placeholder: '请选择',
  creatable: false,
})

const emit = defineEmits<{
  (e: 'update:modelValue', v: Val): void
  (e: 'change', v: Val): void
  (e: 'open'): void
  (e: 'close'): void
}>()

const slots = useSlots()
const root = ref<HTMLElement | null>(null)
const trigger = ref<HTMLButtonElement | null>(null)
const pop = ref<HTMLElement | null>(null)
const searchEl = ref<HTMLInputElement | null>(null)

const open = ref(false)
const query = ref('')
const active = ref(-1)
const hoverClear = ref(false)
const pos = ref({ top: 0, bottom: null as number | null, left: 0, width: 0, maxHeight: 320, up: false })

/* ---------------- 选项来源：props 优先，回退到 <option> 插槽 ---------------- */
function collect(node: unknown, out: VNode[]) {
  if (node === null || node === undefined || node === false || node === true) return
  if (Array.isArray(node)) {
    for (const n of node) collect(n, out)
    return
  }
  if (!isVNode(node)) return
  if (node.type === Fragment) {
    collect(node.children, out)
    return
  }
  if (node.type === Comment) return
  out.push(node)
}

function textOf(node: unknown): string {
  if (node === null || node === undefined || node === false) return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (isVNode(node)) {
    if (node.type === Comment) return ''
    return textOf(node.children)
  }
  return ''
}

function optFrom(node: VNode, group?: string): Opt | null {
  const p = (node.props || {}) as Record<string, unknown>
  const text = textOf(node.children).replace(/\s+/g, ' ').trim()
  if (p.hidden) return null
  return {
    value: 'value' in p ? (p.value as Val) : text,
    label: p.label !== undefined ? String(p.label) : text,
    disabled: !!p.disabled,
    group,
  }
}

const slotOpts = computed<Opt[]>(() => {
  if (!slots.default) return []
  const nodes: VNode[] = []
  collect(slots.default(), nodes)
  const out: Opt[] = []
  for (const n of nodes) {
    if (n.type === 'option') {
      const o = optFrom(n)
      if (o) out.push(o)
    } else if (n.type === 'optgroup') {
      const g = (n.props || {}) as Record<string, unknown>
      const groupLabel = g.label !== undefined ? String(g.label) : ''
      const inner: VNode[] = []
      collect(n.children, inner)
      for (const m of inner) {
        if (m.type !== 'option') continue
        const o = optFrom(m, groupLabel)
        if (!o) continue
        if (g.disabled) o.disabled = true
        out.push(o)
      }
    }
  }
  return out
})

const opts = computed<Opt[]>(() => (props.options && props.options.length ? props.options : slotOpts.value))

const keyOf = (v: Val) => (v === null || v === undefined || v === '' ? '∅' : typeof v + ':' + String(v))
const isBlank = (v: Val) => v === null || v === undefined || v === ''

const selected = computed(() => opts.value.find((o) => keyOf(o.value) === keyOf(props.modelValue)))

// 当前值不在选项里（手填的上游模型名、目录被删掉的旧模型）时，直接把原值显示出来。
// 只在 creatable 下生效：其他下拉里出现「不在选项里的旧值」应当仍显示占位提示。
const customText = computed(() =>
  props.creatable && !selected.value && !isBlank(props.modelValue) ? String(props.modelValue) : '')

/* ---------------- 过滤与行模型 ---------------- */
const searchOn = computed(() => {
  if (props.creatable) return true // 要能输入自定义值，搜索框必须常在
  if (props.searchable === false) return false
  if (props.searchable === true) return true
  return opts.value.length >= 10
})

/** 自定义值这一行的下标哨兵：真实选项用的是原始下标（0..n-1） */
const CUSTOM_IDX = -1

const filtered = computed(() => {
  const list = opts.value.map((o, idx) => ({ o, idx }))
  const q = query.value.trim().toLowerCase()
  if (!q) return list
  const hit = list.filter(({ o }) =>
    `${o.label} ${o.hint || ''} ${o.group || ''}`.toLowerCase().includes(q))
  if (!props.creatable) return hit
  // 已经能精确匹配到某个选项时不再提供「自定义」，免得和真选项打架。
  const exact = list.some(({ o }) =>
    o.label.toLowerCase() === q || String(o.value).toLowerCase() === q)
  if (!exact) {
    hit.push({ o: { value: query.value.trim(), label: query.value.trim(), hint: '自定义' }, idx: CUSTOM_IDX })
  }
  return hit
})

// pos = 该行在 filtered 里的位置（高亮/键盘用），idx = 选项原始下标（id/查节点用）。
// 过滤后两者不再相等，混用会让 hover 高亮跳到别的行，必须分开。
type Row = { key: string; group?: string; item?: { o: Opt; idx: number; pos: number } }

/** aria-activedescendant 用的 id：同样要按「原始下标」换算 */
const activeId = computed(() => {
  const cur = filtered.value[active.value]
  return cur ? `sel-opt-${cur.idx}` : undefined
})

/** 当前高亮行的原始下标（-2 = 没有高亮，与 CUSTOM_IDX 区分开） */
const activeIdx = computed(() => filtered.value[active.value]?.idx ?? -2)

const rows = computed<Row[]>(() => {
  const out: Row[] = []
  const grouped = filtered.value.some((f) => !!f.o.group)
  let last: string | undefined
  filtered.value.forEach((it, pos) => {
    const g = it.o.group
    if (grouped && g && g !== last) out.push({ key: `g:${g}:${out.length}`, group: g })
    last = g
    out.push({ key: `o:${it.idx}`, item: { o: it.o, idx: it.idx, pos } })
  })
  return out
})

const showPlaceholder = computed(() => !selected.value && !customText.value)
const triggerText = computed(() => selected.value?.label ?? (customText.value || props.placeholder || '请选择'))

/* ---------------- 定位：fixed + 上下翻转 ---------------- */
function measure() {
  const el = trigger.value
  if (!el) return
  const r = el.getBoundingClientRect()
  const gap = 6
  const vh = window.innerHeight
  const below = vh - r.bottom - 12
  const above = r.top - 12
  const up = below < 190 && above > below
  const maxHeight = Math.min(322, Math.max(132, up ? above : below))
  const want = props.popWidth ? parseFloat(props.popWidth) || 0 : 0
  // 浮层永远不超出视口：小屏上 popWidth 指定的大宽度要收回来
  const w = Math.min(Math.max(r.width, want), window.innerWidth - 16)
  let left = props.align === 'end' ? r.right - w : r.left
  left = Math.min(Math.max(8, left), Math.max(8, window.innerWidth - w - 8))
  pos.value = {
    top: up ? 0 : r.bottom + gap,
    bottom: up ? vh - r.top + gap : null,
    left,
    width: w,
    maxHeight,
    up,
  }
}

let scrollTicking = false
function onViewportChange() {
  if (!open.value || scrollTicking) return
  scrollTicking = true
  requestAnimationFrame(() => {
    scrollTicking = false
    if (open.value) measure()
  })
}

function onDocPointer(e: PointerEvent) {
  if (!open.value) return
  const t = e.target as Node
  if (root.value?.contains(t) || pop.value?.contains(t)) return
  close(false)
}

/* ---------------- 开关 ---------------- */
function show() {
  if (props.disabled || open.value) return
  measure()
  open.value = true
  query.value = ''
  const selIdx = filtered.value.findIndex((f) => keyOf(f.o.value) === keyOf(props.modelValue))
  active.value = selIdx >= 0 ? selIdx : firstEnabled()
  emit('open')
  nextTick(() => {
    if (searchOn.value) searchEl.value?.focus()
    // 打开时把当前项摆在列表中部，上下都能看到候选；键盘移动时只做最小滚动。
    scrollActive('center')
  })
}

function close(focusTrigger = true) {
  if (!open.value) return
  commitCustom() // creatable：把没落定的输入提交掉，不能让手打的模型名白输
  open.value = false
  query.value = ''
  hoverClear.value = false
  emit('close')
  if (focusTrigger) trigger.value?.focus()
}

/** Esc = 取消：丢掉输入，别让 close() 把它当成自定义值提交 */
function cancel() {
  query.value = ''
  close()
}

/** 把搜索框里的输入当作自定义值提交（creatable 专用）。精确命中已有选项时不提交。 */
function commitCustom() {
  if (!props.creatable || props.disabled) return
  const q = query.value.trim()
  if (!q) return
  if (opts.value.some((o) => o.label.toLowerCase() === q.toLowerCase() || String(o.value).toLowerCase() === q)) return
  if (keyOf(q) === keyOf(props.modelValue)) return
  emit('update:modelValue', q)
  emit('change', q)
}

function toggle() {
  if (open.value) close()
  else show()
}

function pick(o: Opt) {
  if (o.disabled) return
  query.value = '' // 先清空，免得 close() 里的 commitCustom 用输入覆盖刚选中的项
  if (keyOf(o.value) !== keyOf(props.modelValue)) {
    emit('update:modelValue', o.value)
    emit('change', o.value)
  }
  close()
}

function clear(e: Event) {
  e.stopPropagation()
  if (props.disabled) return
  emit('update:modelValue', '')
  emit('change', '')
  hoverClear.value = false
}

/* ---------------- 键盘 ---------------- */
function firstEnabled() {
  return filtered.value.findIndex((f) => !f.o.disabled)
}
function lastEnabled() {
  for (let i = filtered.value.length - 1; i >= 0; i--) if (!filtered.value[i].o.disabled) return i
  return -1
}
function setActive(i: number) {
  active.value = i
  nextTick(() => scrollActive('nearest'))
}
function move(dir: 1 | -1) {
  const n = filtered.value.length
  if (!n) return
  let i = active.value
  for (let step = 0; step < n; step++) {
    i += dir
    if (i < 0) i = n - 1
    if (i >= n) i = 0
    if (!filtered.value[i].o.disabled) {
      setActive(i)
      return
    }
  }
}
function scrollActive(block: ScrollLogicalPosition = 'nearest') {
  // active 是「过滤后列表里的位置」，data-idx 是「选项原始下标」，两者在过滤后
  // 不再相等——必须换算，否则输入关键词后高亮行会滚到别的选项上。
  const cur = filtered.value[active.value]
  if (!cur) return
  pop.value?.querySelector<HTMLElement>(`[data-idx="${cur.idx}"]`)?.scrollIntoView({ block })
}

// 首字母跳选：连打同一个字母在候选间循环，不同字母 600ms 内拼成前缀。
let typeBuf = ''
let typeAt = 0
function typeAhead(ch: string) {
  const now = Date.now()
  typeBuf = now - typeAt > 600 ? ch : typeBuf + ch
  typeAt = now
  const q = typeBuf.toLowerCase()
  const start = active.value + 1
  for (let k = 0; k < filtered.value.length; k++) {
    const i = (start + k) % filtered.value.length
    const o = filtered.value[i].o
    if (!o.disabled && o.label.toLowerCase().startsWith(q)) {
      setActive(i)
      return
    }
  }
}

function onKey(e: KeyboardEvent) {
  if (props.disabled) return
  const k = e.key
  if (!open.value) {
    if (k === 'Enter' || k === ' ' || k === 'ArrowDown' || k === 'ArrowUp') {
      e.preventDefault()
      show()
    }
    return
  }
  if (k === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    cancel()
    return
  }
  if (k === 'Tab') {
    close(false)
    return
  }
  if (k === 'ArrowDown') { e.preventDefault(); move(1); return }
  if (k === 'ArrowUp') { e.preventDefault(); move(-1); return }
  if (k === 'Home') { e.preventDefault(); setActive(firstEnabled()); return }
  if (k === 'End') { e.preventDefault(); setActive(lastEnabled()); return }
  if (k === 'Enter') {
    e.preventDefault()
    const cur = filtered.value[active.value]
    if (cur && !cur.o.disabled) pick(cur.o)
    return
  }
  if (k.length === 1 && !searchOn.value && !e.ctrlKey && !e.metaKey && !e.altKey) {
    typeAhead(k)
  }
}

watch(query, () => {
  // 输入后默认高亮第一个「真实候选项」：打了 gpt-4 回车应当选中 gpt-4o，
  // 而不是把 gpt-4 当自定义值提交。只有完全没匹配时才会落到自定义那一行。
  const firstReal = filtered.value.findIndex((f) => !f.o.disabled && f.idx !== CUSTOM_IDX)
  active.value = firstReal >= 0 ? firstReal : firstEnabled()
  nextTick(() => scrollActive('nearest'))
})

watch(() => props.disabled, (v) => { if (v) close(false) })

onMounted(() => {
  document.addEventListener('pointerdown', onDocPointer, true)
  window.addEventListener('scroll', onViewportChange, true)
  window.addEventListener('resize', onViewportChange)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onDocPointer, true)
  window.removeEventListener('scroll', onViewportChange, true)
  window.removeEventListener('resize', onViewportChange)
})

const dotClass = (d?: string) =>
  d ? (['ok', 'warn', 'danger', 'mute', 'accent'].includes(d) ? `is-${d}` : 'is-custom') : ''
const dotStyle = (d?: string) =>
  d && !['ok', 'warn', 'danger', 'mute', 'accent'].includes(d) ? { background: d } : {}
</script>

<template>
  <div
    ref="root"
    class="sel"
    :class="[`sel-${size || 'md'}`, { 'is-open': open, 'is-disabled': disabled }]"
    :style="width ? { width } : undefined"
    @keydown="onKey"
  >
    <button
      ref="trigger"
      type="button"
      class="sel-trigger"
      role="combobox"
      :aria-label="ariaLabel"
      :aria-expanded="open"
      aria-haspopup="listbox"
      :aria-activedescendant="open ? activeId : undefined"
      :disabled="disabled"
      :title="selected?.label"
      @click="toggle"
      @mouseenter="hoverClear = true"
      @mouseleave="hoverClear = false"
    >
      <span v-if="selected?.dot" class="sel-dot" :class="dotClass(selected.dot)" :style="dotStyle(selected.dot)" />
      <span class="sel-value" :class="{ 'is-ph': showPlaceholder }">{{ triggerText }}</span>
      <span
        v-if="clearable && !isBlank(modelValue) && !disabled && hoverClear"
        class="sel-clear"
        role="button"
        aria-label="清空"
        @pointerdown.prevent.stop
        @click="clear"
      >×</span>
      <svg v-else class="sel-chevron" width="11" height="11" viewBox="0 0 12 12" aria-hidden="true">
        <path d="M2 4l4 4 4-4" fill="none" stroke="currentColor" stroke-width="1.6"
              stroke-linecap="round" stroke-linejoin="round" />
      </svg>
    </button>

    <Teleport to="body">
      <div
        v-if="open"
        ref="pop"
        class="sel-pop"
        :class="{ 'is-up': pos.up, 'is-wrap': wrap }"
        role="listbox"
        :style="{
          top: pos.top ? pos.top + 'px' : 'auto',
          bottom: pos.bottom !== null ? pos.bottom + 'px' : 'auto',
          left: pos.left + 'px',
          width: pos.width + 'px',
          maxHeight: pos.maxHeight + 'px',
        }"
      >
        <div v-if="searchOn" class="sel-search">
          <svg width="12" height="12" viewBox="0 0 16 16" aria-hidden="true">
            <circle cx="7" cy="7" r="4.6" fill="none" stroke="currentColor" stroke-width="1.5" />
            <path d="M10.6 10.6L14 14" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
          </svg>
          <input
            ref="searchEl"
            v-model="query"
            type="text"
            :placeholder="emptyText && !filtered.length ? emptyText : (creatable ? '搜索，或直接输入' : '搜索…')"
            aria-autocomplete="list"
            spellcheck="false"
            @keydown.esc.prevent.stop="cancel()"
          />
        </div>

        <div class="sel-list">
          <template v-for="r in rows" :key="r.key">
            <div v-if="r.group" class="sel-group">{{ r.group }}</div>
            <button
              v-else-if="r.item"
              :id="`sel-opt-${r.item.idx}`"
              type="button"
              class="sel-opt"
              :class="{
                'is-on': r.item.idx === activeIdx,
                'is-selected': keyOf(r.item.o.value) === keyOf(modelValue),
                'is-dis': r.item.o.disabled,
                'is-create': r.item.idx === CUSTOM_IDX,
              }"
              :data-idx="r.item.idx"
              role="option"
              :aria-selected="keyOf(r.item.o.value) === keyOf(modelValue)"
              :disabled="r.item.o.disabled"
              @mouseenter="active = r.item.pos"
              @mousedown.prevent
              @click="pick(r.item.o)"
            >
              <span
                v-if="r.item.o.dot"
                class="sel-dot"
                :class="dotClass(r.item.o.dot)"
                :style="dotStyle(r.item.o.dot)"
              />
              <span class="sel-opt-label">{{ r.item.o.label }}</span>
              <span v-if="r.item.o.hint" class="sel-opt-hint">{{ r.item.o.hint }}</span>
              <svg
                v-if="keyOf(r.item.o.value) === keyOf(modelValue)"
                class="sel-check" width="12" height="12" viewBox="0 0 16 16" aria-hidden="true"
              >
                <path d="M3 8.4l3.4 3.4L13 5.2" fill="none" stroke="currentColor"
                      stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
              </svg>
            </button>
          </template>
          <div v-if="!filtered.length" class="sel-empty">{{ emptyText || '没有匹配的选项' }}</div>
        </div>
      </div>
    </Teleport>
  </div>
</template>
