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
  ({ chat: '对话', image: '绘图', video: '视频', embedding: '向量', speech: '语音', transcribe: '转写' }[
    String(v)
  ] || String(v || '—'))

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
  const idx = s.summary.search(/：\s*[\[{]/)
  if (idx >= 0) return s.summary.slice(0, idx)
  if (/^[\[{]/.test(s.summary.trim())) return '读取成功，结果如下'
  return s.summary
}
