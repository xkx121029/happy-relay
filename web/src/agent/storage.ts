// Agent 会话的本地持久化。
//
// 原先在组件里直接 localStorage.setItem(JSON.stringify(msgs)) 且 catch{} 吞掉异常：
// 每条助手消息都带 steps[].detail（列表工具的完整 JSON，单条可达数百 KB），
// 200 条很容易顶穿 5MB 配额 —— 于是「刷新后对话凭空少一截」，且没有任何报错可查。
//
// 现在按「先保内容、再保详情、最后保最近几条」分级降级，并把结果如实告知调用方。

import type { AgentMsg } from './types'
import { stripAgentMarkup } from './markup'

/** 与历史版本保持同一个 key，升级后不丢已有会话。 */
export const STORAGE_KEY = 'agent.chat.v1'

/** 本地留存的对话条数上限（单条约 5MB，200 条足够放下常规长对话）。 */
export const MAX_SAVED_MESSAGES = 200

/** 降级时保留完整 detail 的最近消息条数。 */
const DETAIL_KEEP_RECENT = 6

/** 单条 detail 的落盘上限：更长的详情重新加载后价值有限，不如把配额让给条数。 */
const DETAIL_MAX_CHARS = 20000

export type SaveResult = 'ok' | 'degraded' | 'failed'

interface Tier {
  msgs: AgentMsg[]
  degraded: boolean
}

function trySet(json: string): boolean {
  try {
    localStorage.setItem(STORAGE_KEY, json)
    return true
  } catch {
    // QuotaExceededError / Safari 隐私模式禁用存储，都交给下一级降级处理。
    return false
  }
}

/** 深拷贝消息并裁掉 detail：keepRecent > 0 时只保留最后 N 条消息的详情。 */
function stripDetails(msgs: AgentMsg[], keepRecent: number): AgentMsg[] {
  const cut = Math.max(0, msgs.length - keepRecent)
  return msgs.map((m, i) => {
    if (!m.steps?.length) return m
    const steps = m.steps.map((s) => {
      if (!s.detail) return s
      if (i < cut) {
        // 显式重建而非解构丢弃：避免 noUnusedLocals 报未使用变量。
        return { action: s.action, ok: s.ok, summary: s.summary, error: s.error, params: s.params }
      }
      return s.detail.length > DETAIL_MAX_CHARS
        ? { ...s, detail: s.detail.slice(0, DETAIL_MAX_CHARS) + '\n…（已截断，刷新后仅保留前段）' }
        : s
    })
    return { ...m, steps }
  })
}

/**
 * 保存会话，按四级降级直到写入成功：
 *   1. 完整（含全部 detail）
 *   2. 只有最近 N 条消息保留 detail
 *   3. 全部剥掉 detail（只留摘要与结论，刷新后「详情」不可展开）
 *   4. 再砍到最近 40 条
 * 返回 'failed' 表示浏览器存储彻底写不进去（配额耗尽/隐私模式）。
 */
export function saveChat(msgs: AgentMsg[]): SaveResult {
  if (!msgs.length) {
    clearChatStorage()
    return 'ok'
  }
  const limited = msgs.slice(-MAX_SAVED_MESSAGES)
  const tiers: Tier[] = [
    { msgs: limited, degraded: false },
    { msgs: stripDetails(limited, DETAIL_KEEP_RECENT), degraded: true },
    { msgs: stripDetails(limited, 0), degraded: true },
    { msgs: stripDetails(limited.slice(-40), 0), degraded: true },
  ]
  for (const t of tiers) {
    let json: string
    try {
      json = JSON.stringify(t.msgs)
    } catch {
      continue // 循环引用等（理论上不会发生），继续降级
    }
    if (trySet(json)) return t.degraded ? 'degraded' : 'ok'
  }
  console.warn('[agent] 会话未能写入 localStorage：浏览器存储空间不足或被禁用')
  return 'failed'
}

/** 读取历史会话；数据损坏时清掉脏数据并返回空数组。 */
export function restoreChat(): AgentMsg[] {
  let raw: string | null = null
  try {
    raw = localStorage.getItem(STORAGE_KEY)
  } catch {
    return []
  }
  if (!raw) return []
  try {
    const arr = JSON.parse(raw)
    if (Array.isArray(arr)) {
      return arr
        .filter(
          (m): m is AgentMsg =>
            !!m && (m.role === 'user' || m.role === 'assistant') && typeof m.content === 'string',
        )
        .map(scrubMarkup)
    }
  } catch {
    /* 落到下面统一清理 */
  }
  console.warn('[agent] 本地会话数据已损坏，已清空')
  clearChatStorage()
  return []
}

/**
 * 恢复时顺带剥掉上游函数调用标记。
 *
 * 旧版本把关模型原生标记当最终答复存进了 localStorage（表现为刷新后仍是
 * 一屏 <||DSML||>）。这里读的时候洗一次，既不丢对话，也不用手工清缓存。
 */
function scrubMarkup(m: AgentMsg): AgentMsg {
  const content = stripAgentMarkup(m.content)
  if (content === m.content) return m
  return {
    ...m,
    content: content || '（模型这一轮只输出了不支持的调用标记，内容已丢弃）',
  }
}

export function clearChatStorage(): void {
  try {
    localStorage.removeItem(STORAGE_KEY)
  } catch {
    /* 忽略 */
  }
}
