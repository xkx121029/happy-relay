// Agent 会话的共享类型。
//
// 单独成文件的原因：api.ts（HTTP 层）、AgentChat.vue（渲染）、toolView.ts（富视图）、
// storage.ts（持久化）四个地方都依赖同一份结构。原先 api.ts 里那份手写类型少了
// detail/params，导致「后端明明下发了字段，前端类型里没有」的静默偏差。

/** 一步工具执行的轨迹。 */
export interface AgentStep {
  action: string
  ok: boolean
  summary?: string
  error?: string
  /** 后端未截断的完整结果（JSON 字符串），可展开查看 */
  detail?: string
  /** 工具入参（后端已对凭据类字段脱敏） */
  params?: Record<string, unknown>
}

/** 交互引导卡：秘钥输入框 / 模型勾选。 */
export interface AgentAsk {
  kind: 'secret' | 'choice'
  label?: string
  options?: string[]
  multi?: boolean
  placeholder?: string
}

/** 一条会话消息。 */
export interface AgentMsg {
  role: 'user' | 'assistant'
  content: string
  steps?: AgentStep[]
  systemModel?: string
  latencyMS?: number
  ask?: AgentAsk
  /** 引导卡已被用户响应，之后只读展示 */
  askDone?: boolean
}

/** reply 事件载荷。 */
export interface AgentReplyPayload {
  reply: string
  system_model: string
  latency_ms: number
  ask?: AgentAsk
}

/** 流式回调集合。 */
export interface AgentStreamHandlers {
  /** 每完成一步工具（查/改/删）调用一次 */
  onStep?: (step: AgentStep) => void
  /** 最终回复（可能附带已热生效的 settings 变更与引导卡） */
  onReply?: (r: AgentReplyPayload) => void
  onError?: (message: string) => void
  onDone?: () => void
}
