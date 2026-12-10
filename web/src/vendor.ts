// 厂商识别与品牌预设
// ----------------------------------------------------------------------------
// 面板里到处只有一串裸模型名（gpt-4o-mini、deepseek-chat、claude-3-5-sonnet…），
// 一眼看不出是谁家的。这里维护一张「厂商 → 品牌色 + 识别规则」的预设表：
//   1. 列表、日志、调试台输出都用同一套识别结果，不会一处认得出、一处认不出；
//   2. 识别只依赖模型名/渠道名，不依赖网络、不依赖后端，模型库一更新立刻生效；
//   3. 认不出来的厂商不硬猜——回到中性的首字母标记，不误导。

export interface Vendor {
  /** 稳定的短标识，LOGO 组件与样式类都用它 */
  key: string
  /** 展示名 */
  label: string
  /** 品牌主色（渐变起点） */
  from: string
  /** 品牌主色（渐变终点） */
  to: string
  /** 标记文字颜色 */
  ink: string
  /** 识别规则：按顺序匹配，命中即停 */
  patterns: RegExp[]
}

// 顺序有意义：先认专属前缀，再认泛用词（llama、gpt 这类容易和其他名字撞）。
export const VENDORS: Vendor[] = [
  {
    key: 'openai',
    label: 'OpenAI',
    from: '#10a37f',
    to: '#0b7a5e',
    ink: '#ffffff',
    patterns: [
      /^gpt[-_.]?/i,
      /^o[134]([-_.]|$)/i,
      /chatgpt/i,
      /dall[-_]?e/i,
      /whisper/i,
      /^text-embedding/i,
      /^sora/i,
    ],
  },
  {
    key: 'anthropic',
    label: 'Anthropic',
    from: '#d97757',
    to: '#b4553a',
    ink: '#ffffff',
    patterns: [/claude/i, /^anthropic/i],
  },
  {
    key: 'google',
    label: 'Google',
    from: '#4285f4',
    to: '#1a56c4',
    ink: '#ffffff',
    patterns: [/gemini/i, /^gemma/i, /^palm/i, /^imagen/i, /veo[-_.]?\d/i],
  },
  {
    key: 'deepseek',
    label: 'DeepSeek',
    from: '#4d6bfe',
    to: '#2b3fd6',
    ink: '#ffffff',
    patterns: [/deepseek/i],
  },
  {
    key: 'qwen',
    label: '通义千问',
    from: '#615ced',
    to: '#3d38b8',
    ink: '#ffffff',
    patterns: [/qwen/i, /^qwq/i, /tongyi/i, /^wanx/i, /dashscope/i],
  },
  {
    key: 'zhipu',
    label: '智谱',
    from: '#2f6bff',
    to: '#1a3fb8',
    ink: '#ffffff',
    patterns: [/^glm/i, /chatglm/i, /cogview/i, /cogvideo/i, /codegeex/i, /zhipu/i],
  },
  {
    key: 'moonshot',
    label: '月之暗面',
    from: '#1f2233',
    to: '#3b3f57',
    ink: '#ffffff',
    patterns: [/moonshot/i, /kimi/i],
  },
  {
    key: 'bytedance',
    label: '字节跳动',
    from: '#325bff',
    to: '#1f3bb3',
    ink: '#ffffff',
    patterns: [/^doubao/i, /seedream/i, /seedance/i, /^seed[-_.]/i, /skylark/i],
  },
  {
    key: 'tencent',
    label: '腾讯',
    from: '#0a6cff',
    to: '#0044c4',
    ink: '#ffffff',
    patterns: [/hunyuan/i, /^hy\d/i, /^hunyuan/i],
  },
  {
    key: 'baidu',
    label: '百度',
    from: '#2932e1',
    to: '#1b21a8',
    ink: '#ffffff',
    patterns: [/ernie/i, /wenxin/i, /^文心/i],
  },
  {
    key: 'meta',
    label: 'Meta',
    from: '#0866ff',
    to: '#0b4bb3',
    ink: '#ffffff',
    patterns: [/llama/i, /^meta[-_.]/i],
  },
  {
    key: 'mistral',
    label: 'Mistral',
    from: '#ff7000',
    to: '#d14600',
    ink: '#ffffff',
    patterns: [/mistral/i, /mixtral/i, /codestral/i, /devstral/i, /pixtral/i],
  },
  {
    key: 'xai',
    label: 'xAI',
    from: '#1c1c1e',
    to: '#3a3a3d',
    ink: '#ffffff',
    patterns: [/grok/i, /^xai/i],
  },
  {
    key: 'microsoft',
    label: 'Microsoft',
    from: '#2f6fd0',
    to: '#1b4a94',
    ink: '#ffffff',
    patterns: [/^phi[-_.]?\d/i, /copilot/i],
  },
  {
    key: 'nvidia',
    label: 'NVIDIA',
    from: '#76b900',
    to: '#4f7d00',
    ink: '#ffffff',
    patterns: [/nemotron/i, /nvidia/i],
  },
  {
    key: 'iflytek',
    label: '讯飞',
    from: '#0b6cf0',
    to: '#0847a8',
    ink: '#ffffff',
    patterns: [/spark/i, /xinghuo/i, /^星火/],
  },
  {
    key: 'minimax',
    label: 'MiniMax',
    from: '#ff5a5f',
    to: '#c93f45',
    ink: '#ffffff',
    patterns: [/minimax/i, /^abab/i],
  },
  {
    key: 'stepfun',
    label: '阶跃星辰',
    from: '#00b3a4',
    to: '#00857a',
    ink: '#ffffff',
    patterns: [/^step[-_.]?\d/i, /stepfun/i],
  },
  {
    key: 'cohere',
    label: 'Cohere',
    from: '#39594d',
    to: '#253b33',
    ink: '#ffffff',
    patterns: [/^command/i, /cohere/i],
  },
  {
    key: '01ai',
    label: '零一万物',
    from: '#00a86b',
    to: '#007a4d',
    ink: '#ffffff',
    patterns: [/^yi[-_.]/i, /01[-_.]?ai/i],
  },
  {
    key: 'baichuan',
    label: '百川',
    from: '#ff6a3d',
    to: '#c94a26',
    ink: '#ffffff',
    patterns: [/baichuan/i],
  },
  {
    key: 'perplexity',
    label: 'Perplexity',
    from: '#20808d',
    to: '#155f69',
    ink: '#ffffff',
    patterns: [/sonar/i, /pplx/i, /perplexity/i],
  },
  {
    key: 'workbuddy',
    label: 'WorkBuddy',
    from: '#6d8dff',
    to: '#45e0c8',
    ink: '#08101f',
    patterns: [/workbuddy/i, /codebuddy/i],
  },
]

/** unknown 用于认不出来的厂商：中性玻璃底 + 首字母。 */
export const UNKNOWN_VENDOR: Vendor = {
  key: 'unknown',
  label: '其他',
  from: '#8b93a7',
  to: '#5b6274',
  ink: '#ffffff',
  patterns: [],
}

const BY_KEY = new Map(VENDORS.map((v) => [v.key, v]))

export function vendorByKey(key: string): Vendor {
  return BY_KEY.get(key) || UNKNOWN_VENDOR
}

/**
 * 识别厂商：模型名优先，其次渠道名，最后看渠道类型。
 * 结论只用于展示（配色 + 标记），认错也不会影响调用链路。
 */
export function detectVendor(modelName?: string, providerName?: string, kind?: string): Vendor {
  const probes = [modelName, providerName].filter((v): v is string => !!v && v.trim() !== '')
  for (const probe of probes) {
    for (const v of VENDORS) {
      if (v.patterns.some((re) => re.test(probe))) return v
    }
  }
  // 渠道类型兜底：workbuddy 官方渠道的模型名（hy3 之类）认不出厂商时，
  // 至少标成 WorkBuddy，别显示成一串首字母。
  if (kind === 'workbuddy') return vendorByKey('workbuddy')
  return UNKNOWN_VENDOR
}

/** 认不出厂商时用的首字母/首字：gpt-4o → G，通义 → 通。 */
export function monogramOf(name?: string, fallback = '?'): string {
  const s = (name || '').trim()
  if (!s) return fallback
  const first = s[0]
  return /[a-zA-Z]/.test(first) ? first.toUpperCase() : first
}

// ----------------------------------------------------------------------------
// 模型名归一化：把「同一家的同一个模型」在不同渠道上的写法收敛成一个 key。
// 例：meta/llama-3.1-70b-instruct / llama-3.1-70b-instruct / Llama-3.1-70B
//     → llama-3.1-70b
// 归一化只用于「找同族上游」，最终建模型时上游名仍用原始 id（调用必须原样）。
// ----------------------------------------------------------------------------

// 只剥「包装用」后缀：instruct / it / 量化 / preview 这些不影响模型身份。
// 注意不要把 -chat、-v3 剥掉——deepseek-chat 和 deepseek-v3 是两个模型，
// 剥成一个就会把不同模型错误地聚合成一条上游链。
const SIZE_SUFFIX = /-(instruct|it|hf|fp8|fp16|bf16|awq|gptq|int4|int8|quantized|preview|latest|exp)$/i

export function normalizeModelId(raw: string): string {
  let s = (raw || '').trim().toLowerCase()
  if (!s) return ''
  // 去掉聚合平台前缀：meta/、qwen/、deepseek-ai/、openai/、nvidia/…
  s = s.replace(/^[a-z0-9][a-z0-9._-]*\//, '')
  // 去掉日期与量化后缀：-2024-08-06、-0806、-8bit
  s = s.replace(/-\d{4}-\d{2}-\d{2}$/, '').replace(/-\d{4}$/, '')
  s = s.replace(/-(\d+bit|int\d+|fp\d+|bf16)$/i, '')
  // 反复剥掉包装后缀（可能叠加：-instruct-v0.1 之类）
  for (let i = 0; i < 3; i++) {
    const next = s.replace(SIZE_SUFFIX, '')
    if (next === s) break
    s = next
  }
  // 字母与数字之间统一补连字符：qwen2.5-72b 与 qwen-2.5-72b 视为同一个模型
  //（各家写 "Qwen2.5" / "Gpt4o" 的习惯不一致，这一步专门抹平）。
  s = s.replace(/([a-z])(\d)/g, '$1-$2')
  // 分隔符统一，去掉多余空格
  return s
    .replace(/[_\s]+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^-|-$/g, '')
}

/** 对外模型名用的「干净写法」：去掉 org/ 前缀，保留原大小写。 */
export function displayModelName(raw: string): string {
  const s = (raw || '').trim()
  const cut = s.lastIndexOf('/')
  return cut >= 0 && cut < s.length - 1 ? s.slice(cut + 1) : s
}
