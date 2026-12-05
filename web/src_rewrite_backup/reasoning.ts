import type { ReasoningSpec } from './api'

// 思考等级的展示口径。规范档位由服务端统一定义（relay/reasoning.go），
// 这里只负责中文标签与摘要，避免界面和后端口径漂移。
export const REASONING_LEVELS = [
  { id: 'off', label: '关闭', short: '关' },
  { id: 'minimal', label: '最低', short: '最低' },
  { id: 'low', label: '低', short: '低' },
  { id: 'medium', label: '中', short: '中' },
  { id: 'high', label: '高', short: '高' },
] as const

/** 档位的完整中文名。 */
export function reasoningLevelLabel(id: string): string {
  return REASONING_LEVELS.find((l) => l.id === id)?.label || id
}

/** 档位的极短名，用在空间紧张的徽标里。 */
export function reasoningLevelShort(id: string): string {
  return REASONING_LEVELS.find((l) => l.id === id)?.short || id
}

/**
 * 卡片上的一行摘要。三种情况要分清：
 *   - 原生推理模型：思考恒开，调档无意义；
 *   - 开关型上游：只有开/关，没有中间档；
 *   - 真分档：列出可选档位。
 */
export function reasoningSummary(spec?: ReasoningSpec): string {
  if (!spec?.supported || !spec.levels?.length) return ''
  // 徽标外面已经带了「思考」二字，这里不要再重复一遍「思考恒开」。
  if (spec.always_on) return '恒开'
  if (spec.granularity === 'toggle') {
    return spec.levels.includes('off') ? '开关（开/关）' : '开关（仅开）'
  }
  return spec.levels.map(reasoningLevelLabel).join(' / ')
}

/** 是否允许在界面上让用户挑档位。 */
export function reasoningAdjustable(spec?: ReasoningSpec): boolean {
  return !!spec?.supported && !spec.always_on && (spec.levels?.length || 0) > 1
}
