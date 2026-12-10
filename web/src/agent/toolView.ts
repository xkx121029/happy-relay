// 工具执行结果的「富视图」：把 list_models / list_providers / get_settings 这类
// 结构化结果渲染成表格，而不是让用户读一坨裸 JSON。
//
// 从 AgentChat.vue 抽出来的原因：这段是纯数据整形（无 Vue 依赖），
// 单独成模块便于复用与单测；组件只负责渲染，不关心原始 JSON 结构。

import type { AgentStep } from './types'

/** 工具名 → 中文标签。 */
export const actionLabel: Record<string, string> = {
  list_models: '查看模型',
  save_model: '保存模型',
  delete_model: '删除模型',
  list_providers: '查看渠道',
  save_provider: '保存渠道',
  list_catalog: '查模型库',
  get_settings: '读取设置',
  save_settings: '修改设置',
  list_keys: '查看秘钥',
  save_key: '保存秘钥',
  delete_key: '删除秘钥',
  list_skills: '查看技能',
  save_skill: '保存技能',
  delete_skill: '删除技能',
  auto_aggregate: '多模态聚合',
  list_logs: '查看日志',
  upstream_stats: '上游画像',
  clear_logs: '清空日志',
  list_tasks: '查看任务',
  delete_task: '删除任务',
  test_provider: '探测渠道',
  probe_upstream: '探测上游',
  failover: '自动恢复',
  reset_provider: '复位熔断',
  list_health: '巡检记录',
  self_check: '配置自省',
  test_notify: '测试通知',
  feishu_status: '飞书状态',
  export_backup: '导出备份',
}

export function stepName(s: AgentStep): string {
  return actionLabel[s.action] || s.action
}

export interface ToolCell {
  t: string
  /** ok=启用绿 off=停用灰 cap=类型徽标 name=主标识 */
  cls?: string
}

export interface ToolView {
  cols: string[]
  rows: ToolCell[][]
  /** 未展示的剩余条数 */
  more: number
}

const TOOL_MAX_ROWS = 12
const SETTINGS_MAX_ROWS = 20

// WeakMap 缓存：流式重渲时同一个 step 对象只 parse 一次。
// 不用 Map 是为了让旧消息被丢弃后缓存能跟着回收。
const viewCache = new WeakMap<object, ToolView | null>()

/** 取步骤对应的富视图；无法结构化时返回 null（调用方退回纯文本 / 详情）。 */
export function toolView(s: AgentStep): ToolView | null {
  if (viewCache.has(s)) return viewCache.get(s) as ToolView | null
  const v = buildToolView(s)
  viewCache.set(s, v)
  return v
}

function asArray(s: AgentStep): any[] | null {
  if (!s.detail) return null
  try {
    const d = JSON.parse(s.detail)
    return Array.isArray(d) ? d : null
  } catch {
    return null
  }
}

function cell(t: any, cls?: string): ToolCell {
  return { t: String(t ?? ''), cls }
}

const capLabel = (v: any) =>
  ({ chat: '对话', image: '绘图', video: '视频', embedding: '向量', speech: '语音', transcribe: '转写' })[
    String(v)
  ] || String(v || '—')

const statusCell = (on: any) => cell(on ? '启用' : '停用', on ? 'ok' : 'off')

function trunc(v: any, n: number): string {
  const t = String(v ?? '')
  return t.length > n ? t.slice(0, n) + '…' : t
}

/** 键名像凭据的，值一律打码显示（后端已脱敏，这里兜底防万一）。 */
const SENSITIVE = /(secret|pass|token|key|cipher)/i

function buildToolView(s: AgentStep): ToolView | null {
  const arr = asArray(s)
  let cols: string[]
  let rows: ToolCell[][]
  switch (s.action) {
    case 'list_models':
      if (!arr) return null
      cols = ['模型', '类型', '上游', '状态']
      rows = arr.map((m) => [
        cell(m.name, 'name'),
        cell(capLabel(m.capability), 'cap'),
        cell((m.inputs?.length ?? 0) + ' 个'),
        statusCell(m.enabled),
      ])
      break
    case 'list_providers':
      if (!arr) return null
      cols = ['渠道', '平台', '密钥数', '状态']
      rows = arr.map((p) => [
        cell(p.name, 'name'),
        cell(p.kind, 'cap'),
        cell(p.api_key_count ?? 0),
        statusCell(p.enabled),
      ])
      break
    case 'list_keys':
      if (!arr) return null
      cols = ['秘钥', '可用模型', '状态']
      rows = arr.map((k) => [
        cell(k.name, 'name'),
        cell(Array.isArray(k.models) && k.models.length ? trunc(k.models.join('、'), 36) : '全部模型'),
        statusCell(k.enabled),
      ])
      break
    case 'list_skills':
      if (!arr) return null
      cols = ['技能', '类型', '说明', '状态']
      rows = arr.map((k) => [
        cell(k.name, 'name'),
        cell(capLabel(k.capability), 'cap'),
        cell(trunc(k.description, 40)),
        statusCell(k.enabled),
      ])
      break
    case 'get_settings':
    case 'feishu_status': {
      if (!s.detail) return null
      let obj: Record<string, string> | null = null
      try {
        obj = JSON.parse(s.detail)
      } catch {
        /* 不是对象就当纯文本处理 */
      }
      if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return null
      cols = ['配置项', '值']
      rows = Object.keys(obj)
        .sort()
        .map((k) => [
          cell(k, 'name'),
          SENSITIVE.test(k) && obj![k] ? cell('••••••（已配置）', 'off') : cell(trunc(obj![k], 60) || '—'),
        ])
      break
    }
    default:
      return null
  }
  const cap = s.action === 'get_settings' ? SETTINGS_MAX_ROWS : TOOL_MAX_ROWS
  const more = Math.max(0, rows.length - cap)
  return { cols, rows: rows.slice(0, cap), more }
}

/** 富卡片已经展示了结构化结果时，把 summary 里的裸 JSON 尾巴剪掉。 */
export function summaryShort(s: AgentStep): string | undefined {
  if (!toolView(s) || !s.summary) return s.summary
  // 字符类里的 `[` 无需转义，写 `[[{]` 即可（与 `[\[{]` 等价）。
  const idx = s.summary.search(/：\s*[{[]/)
  if (idx >= 0) return s.summary.slice(0, idx)
  if (/^[{[]/.test(s.summary.trim())) return '读取成功，结果如下'
  return s.summary
}

// ---------- 连续同类步骤折叠 ----------
//
// 批量任务（一次建 6 个模型、挨个探 10 个渠道）会让时间线膨胀成几十行同质条目。
// 这里把「连续 + 同工具 + 同结果状态」的步骤并成一条，折叠态显示
// 「执行了 N 次「保存模型」」加一眼能看懂的目标清单；展开后仍是原来的逐条明细。
//
// 成功与失败永远不并进同一组：报错不该被藏进一堆成功里。
// 连续同类失败本身可以折叠（多半是同一个根因），但整组保持红色。

/** 折叠阈值：连续 ≥2 步才值得折。 */
const FOLD_MIN = 2

export interface StepGroup {
  /** 组首步在原始 steps 里的下标：既做渲染 key，也让流式追加时折叠态不丢 */
  start: number
  steps: AgentStep[]
  count: number
  /** 组内步骤是否全部成功（失败组整组标红） */
  ok: boolean
  /** 是否折叠展示 */
  folded: boolean
  /** 折叠态标题「执行了 N 次「保存模型」」；非折叠态就是单步中文名 */
  name: string
  /** 折叠态的紧凑摘要：组内各步的目标名 / 关键结果，去重后最多列 3 项 */
  digest: string
}

/** 从一步的摘要里提炼「这次动了哪个东西」：优先取引号里的名字。 */
function brief(s: AgentStep): string {
  const raw = String((s.ok ? summaryShort(s) : s.error) || '').trim()
  if (!raw) return ''
  const quoted = raw.match(/[「“"]([^」”"]{1,30})[」”"]/)
  if (quoted) return quoted[1]
  // 「共 12 个模型：[…]」这类只留冒号前的部分，别把整坨 JSON 抖出来
  const head = raw.split(/[：:]/)[0] || raw
  const t = head.replace(/\s+/g, ' ').trim()
  return t.length > 22 ? t.slice(0, 22) + '…' : t
}

function digestOf(steps: AgentStep[]): string {
  const seen = new Set<string>()
  const parts: string[] = []
  for (const s of steps) {
    const b = brief(s)
    if (!b || seen.has(b)) continue
    seen.add(b)
    parts.push(b)
  }
  if (!parts.length) return ''
  const head = parts.slice(0, 3).join('、')
  return parts.length > 3 ? `${head} 等 ${parts.length} 项` : head
}

function buildGroups(steps: AgentStep[]): StepGroup[] {
  const out: StepGroup[] = []
  let i = 0
  while (i < steps.length) {
    const head = steps[i]
    let j = i + 1
    while (j < steps.length && steps[j].action === head.action && !!steps[j].ok === !!head.ok) j++
    const slice = steps.slice(i, j)
    const folded = slice.length >= FOLD_MIN
    out.push({
      start: i,
      steps: slice,
      count: slice.length,
      ok: !!head.ok,
      folded,
      name: folded ? `执行了 ${slice.length} 次「${stepName(head)}」` : stepName(head),
      digest: folded ? digestOf(slice) : '',
    })
    i = j
  }
  return out
}

// 流式阶段每来一步都会重渲，按「数组引用 + 长度」缓存分组结果。
const groupCache = new WeakMap<object, { len: number; out: StepGroup[] }>()

export function groupSteps(steps: AgentStep[] | undefined): StepGroup[] {
  if (!steps?.length) return []
  const hit = groupCache.get(steps)
  // 追加只会 push，长度没变就说明分组没变
  if (hit && hit.len === steps.length) return hit.out
  const out = buildGroups(steps)
  groupCache.set(steps, { len: steps.length, out })
  return out
}
