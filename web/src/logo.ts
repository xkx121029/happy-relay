// ============================================================================
// 官方 logo 资产映射
// SVG 全部来自 @lobehub/icons-static-svg（下载后随 go:embed 打包，离线可用）。
// magpie 厂商预设的 Icon 字段与文件名一致；办公/订阅类预设靠下面的别名表映射。
// 没有官方 logo 的小众平台回退到品牌色字母头像（VendorLogo 组件处理）。
// ============================================================================

import { FAV_FILES } from './logo_fav'

/** 预设 Icon / 预设 id → 本地 logo 文件名（不含 .svg） */
const LOGO_ALIASES: Record<string, string> = {
  // ---- 办公客户端逆向（KindAccount，无 Icon 字段，按 id 映射）----
  officeace: 'huaweicloud-color',
  codearts: 'huaweicloud-color',
  minimax: 'minimax-color',
  loomy: 'spark',
  xfyun: 'spark',
  zhipu_glm: 'zhipu-color',

  // ---- 订阅账号 / 免费（presets_subs.go，按 id 映射）----
  'zhipu-glm-4v-flash': 'zhipu-color',
  'zhipu-cogview-3-flash': 'zhipu-color',
  'zhipu-cogvideox-flash': 'zhipu-color',
  'silicon-qwen3-8b': 'siliconcloud-color',
  'silicon-deepseek-r1-7b': 'siliconcloud-color',
  'silicon-glm-4-9b': 'siliconcloud-color',
  'silicon-deepseek-ocr': 'siliconcloud-color',
  'modelscope-qwen-image': 'modelscope-color',
  'qianfan-ernie-speed-8k': 'baiducloud-color',
  'spark-lite': 'spark',
  'openrouter-deepseek-r1-free': 'openrouter',
  'openrouter-qwen3-235b-free': 'openrouter',
  'openrouter-gemini-flash-free': 'openrouter',
  'nvidia-deepseek-r1': 'nvidia-color',
  'nvidia-nemotron-super-49b': 'nvidia-color',
  'groq-gpt-oss-120b': 'groq',
  'hunyuan-lite': 'hunyuan',
  grok: 'grok',
  'mimo-app': 'mimo',
  'qoder-global': 'qoder',
  commandcode: 'commandcode',
  cherryin: 'cherryin',
  'cherryin-color': 'cherryin',

  // ---- magpie Icon 名 → 本地文件名的差异项 ----
  // '' 表示确实没有官方 logo：直接走字母头像，不发 404 请求。
  synthetic: '',
  'pipellm-color': '',
  pipellm: '',
  'mlx-serve': 'omlx',
  aigocode: '',
  gpustack: '',
  zed: '',
  factory: '',
  mimocode: 'xiaomimimo',
  yylx: '',
  xiaomi: 'xiaomimimo',
}

// 本地 /logos/ 实际打包的文件清单（与 web/public/logos 同步，go:embed 离线可用）。
// 未知 id 不再乐观拼 URL——直接返回空 src 走字母头像，全站零 404。
const LOGO_FILES = new Set([
  'agnesai',
  'ai302-color',
  'aihubmix-color',
  'aihubmix',
  'aimlapi',
  'antigravity',
  'arcee',
  'azure-color',
  'baichuan-color',
  'baiducloud-color',
  'bailian-color',
  'baseten',
  'bedrock-color',
  'cerebras-color',
  'cherryin',
  'chutes',
  'claude-color',
  'cline',
  'cloudflare-color',
  'cohere-color',
  'commandcode',
  'crusoe',
  'cursor',
  'deepinfra-color',
  'deepseek-color',
  'devin',
  'digitalocean',
  'dothoosh',
  'empiriolabs',
  'fireworks-color',
  'friendli',
  'gemini-color',
  'github',
  'gmicloud',
  'greenpt',
  'grok',
  'groq',
  'huawei',
  'huaweicloud-color',
  'huggingface',
  'hunyuan',
  'hyperbolic-color',
  'inception',
  'inceptron',
  'inference',
  'infermatic-color',
  'ionet',
  'kilo',
  'kimi',
  'kiro',
  'liquid',
  'llmgateway',
  'lmstudio',
  'longcat',
  'magpie',
  'meta-color',
  'mimo',
  'minimax-color',
  'mistral-color',
  'modelscope-color',
  'moonshot',
  'morph',
  'nebius',
  'nousresearch',
  'nova',
  'novita-color',
  'nvidia-color',
  'ollama',
  'omlx',
  'openai',
  'opencode',
  'openrouter',
  'perplexity-color',
  'phala',
  'poe-color',
  'poolside',
  'qiniu',
  'qoder',
  'qwen-color',
  'reflection',
  'sakana',
  'sambanova',
  'sensenova-color',
  'sensenova',
  'siliconcloud-color',
  'snowflake',
  'spark',
  'stepfun',
  'submodel',
  'tencent',
  'tencentcloud-color',
  'together-color',
  'trae',
  'typesafe',
  'upstage',
  'venice',
  'vercel',
  'vertexai-color',
  'volcengine-color',
  'voyage-color',
  'wafer',
  'wandb',
  'workbuddy-color',
  'workbuddy',
  'xai',
  'xiaomimimo',
  'zai',
  'zenmux',
  'zhipu-color',
])

/** 字母头像兜底的品牌色（与官方品牌色一致，未收录的用确定性色相） */
const BRAND_COLORS: Record<string, string> = {
  autoclaw: '#d97757',
  dumate: '#0aa2c0',
  raccoon: '#ff8a00',
  meoo: '#7c5cff',
  workbuddy: '#2f81f7',
  zcode: '#10a37f',
  synthetic: '#e2e8f0',
  pipellm: '#8b5cf6',
  aigocode: '#059669',
  gpustack: '#f59e0b',
  zed: '#084cc8',
  factory: '#6f6f6f',
  yylx: '#0ea5e9',
}

export interface LogoInfo {
  /** 官方 SVG 路径（/logos/xxx.svg）；空串表示无官方 logo */
  src: string
  /** 字母头像兜底色 */
  color: string
  /** 字母头像取的首字 */
  letter: string
}

/** 名称关键词 → logo（免费内置平台按 ProviderName 匹配） */
const NAME_KEYWORDS: [RegExp, string][] = [
  [/zhipu|智谱|glm/i, 'zhipu-color'],
  [/siliconflow|硅基流动/i, 'siliconcloud-color'],
  [/openrouter/i, 'openrouter'],
  [/modelscope|魔搭/i, 'modelscope-color'],
  [/nvidia/i, 'nvidia-color'],
  [/千帆|qianfan|baidu/i, 'baiducloud-color'],
  [/groq/i, 'groq'],
  [/讯飞|spark|loomy/i, 'spark'],
  [/混元|hunyuan|tencent/i, 'hunyuan'],
  [/anthropic|claude/i, 'claude-color'],
  [/openai/i, 'openai'],
  [/gemini|google/i, 'gemini-color'],
  [/deepseek/i, 'deepseek-color'],
  [/kimi|moonshot|月之暗面/i, 'kimi'],
  [/qwen|通义/i, 'qwen-color'],
  [/minimax/i, 'minimax-color'],
  [/华为|huawei|officeace|果办/i, 'huaweicloud-color'],
  [/火山|豆包|volcengine|doubao/i, 'volcengine-color'],
  [/xai|grok/i, 'xai'],
  [/trae/i, 'trae'],
  [/qoder/i, 'qoder'],
  [/cursor/i, 'cursor'],
  [/devin/i, 'devin'],
  [/kiro/i, 'kiro'],
  // ---- 自定义渠道名里常见的真实厂商（识别不出才走字母头像） ----
  [/workbuddy|codebuddy/i, 'workbuddy-color'],
  [/raccoon|小浣熊/i, 'sensenova-color'],
  [/dumate/i, 'baiducloud-color'],
  [/bigmodel/i, 'zhipu-color'],
  [/agnes/i, 'agnesai'],
]

/** 渠道类型 → logo（名称识别不出时按 kind 兜底，workbuddy 系账号全是自定义昵称） */
const KIND_LOGOS: Record<string, string> = {
  workbuddy: 'workbuddy-color',
  trae: 'trae',
  zhipu: 'zhipu-color',
}

/** 按任意名称（渠道名 / 平台名）尽力识别 logo。 */
export function logoForName(name: string): LogoInfo {
  for (const [re, file] of NAME_KEYWORDS) {
    if (re.test(name)) return logoFor(name, file)
  }
  return logoFor(name)
}

/** 按渠道类型兜底识别 logo（自定义昵称的 workbuddy/trae/智谱渠道用） */
export function logoForKind(kind?: string): LogoInfo | null {
  if (!kind) return null
  const file = KIND_LOGOS[kind]
  if (!file) return null
  return logoFor(kind, file)
}

/** 按预设 id（或任意标识）解析 logo。icon 字段优先于 id。 */
export function logoFor(id: string, icon?: string): LogoInfo {
  const key = icon || id
  let src = ''
  if (LOGO_ALIASES[key] !== undefined) {
    const file = LOGO_ALIASES[key]
    if (file) src = `/logos/${file}.svg`
    else {
      // 空别名（确认无官方 SVG）：落到站点 favicon，-color/-text 变体回退基础名
      const base = key.replace(/-(color|text)$/, '')
      const fav = FAV_FILES[`fav/${key}`] || FAV_FILES[`fav/${base}`]
      src = fav ? `/logos/${fav}` : ''
    }
  } else if (LOGO_FILES.has(key)) {
    src = `/logos/${key}.svg`
  } else if (FAV_FILES[key]) {
    // 长尾上游的站点 favicon（构建期抓取，fav/<id> 前缀，自带扩展名）
    src = `/logos/${FAV_FILES[key]}`
  }
  // 其余情况 src 保持空串：走字母头像，不发 404
  let color = BRAND_COLORS[id]
  if (!color) {
    // 确定性色相：名字哈希 → HSL，保证同一平台每次颜色一致
    let h = 0
    for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) % 360
    color = `hsl(${h} 62% 52%)`
  }
  const letter = (id.replace(/[^a-zA-Z0-9\u4e00-\u9fa5]/g, '')[0] || '?').toUpperCase()
  return { src, color, letter }
}
