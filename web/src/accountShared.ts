import { api, type AccountState, type AutoClawState, type Provider, type ProviderPreset } from './api'

// ============================================================================
// 账号授权渠道的共享逻辑：接入页与账号自动化页都从这里取，避免两份实现走偏。
// 只放「与页面无关」的纯逻辑：模式判定、模型探测入库。
// ============================================================================

export interface ImportStat {
  created: number
  skipped: number
  failed: number
  total: number
  /** 已存在且被刷新的条目数（模型库导入的去重结果） */
  updated?: number
}

/**
 * 把探测到的上游模型写入模型库（候选，不直接对外）。
 * 需要对外开放时，在「模型」页用快速建模引用模型库条目。
 */
export async function probeToCatalog(
  providerId: number,
  ms: Array<{
    id: string
    capability?: string
    context_length?: number
    input_modalities?: string[]
    output_modalities?: string[]
  }>,
): Promise<ImportStat> {
  const stat: ImportStat = { created: 0, skipped: 0, failed: 0, total: ms.length }
  if (!ms.length) return stat
  try {
    const res = await api.importCatalog({
      provider_id: providerId,
      models: ms.map((m) => ({
        model_id: m.id,
        capability: m.capability || 'chat',
        enabled: true,
        source: 'probe',
        context_length: m.context_length || 0,
        input_modalities: m.input_modalities,
        output_modalities: m.output_modalities,
      })),
    })
    stat.created = res.created
    stat.updated = res.updated || 0
    stat.skipped = Math.max(0, ms.length - res.created - (res.updated || 0))
  } catch {
    stat.failed = ms.length
  }
  return stat
}

/**
 * 探测上游模型并写入模型库（候选清单，不会直接对外开放）。
 * onProbe 用于让调用方把探测到的模型数记在自己页面上（可选）。
 */
export async function importModels(
  x: Provider,
  onProbe?: (id: number, count: number) => void,
): Promise<ImportStat> {
  const r = await api.testProvider({ id: x.id })
  const ms = r.results?.[0]?.models || []
  if (onProbe) onProbe(x.id, ms.length)
  return probeToCatalog(x.id, ms)
}

/**
 * 官方授权页允许 iframe 内嵌的渠道（禁止内嵌/依赖第一方 Cookie 的只能新标签）。
 * minimax 不在此列：授权页未登录时靠第三方 Cookie 跳 /unified-login 再跳回，
 * iframe 跨站下 Cookie 被浏览器拦掉 →「登录→跳回→仍 401」死循环（2026-12-05）。
 * codearts 也不在此列：授权页现在无条件 302 跳 auth.huaweicloud.com 统一登录
 * 再跳回，整条登录链依赖第一方 Cookie，iframe 里同样死循环（2026-12-05）。
 * 这类必须新标签打开（第一方 Cookie 才走得通），服务端后台完成器兜底收凭据。
 */
export const EMBED_DEVICE = new Set(['officeace', 'trae'])

/** 这些是「账号授权」（登录后服务端轮询换凭据），不是「设备码扫码」，文案要区分。 */
export const OAUTH_CHANNELS = new Set(['officeace', 'codearts', 'trae'])

/**
 * 网页内授权（browser 模式）的「官方站直登 + 粘贴凭据」兜底。
 * raccoon 的登录页用阿里云人机验证（chunk 3661 → o.alicdn.com/captcha-frontend/aliyunCaptcha），
 * 验证实例在阿里云控制台绑定了官方域名白名单：经本站代理打开时（代理域名）滑块
 * 注定验证不过——这是上游风控，代理侧无法伪装。唯一通路是让用户去官方域名下
 * 正常登录，再把登录态 Cookie 粘回来，服务端走既有 Refresh 换 access_token。
 */
export interface PasteCookieFallback {
  /** 官方登录站直达地址（人机验证在官方域名下工作正常）。 */
  site: string
  /** 主 Cookie 名（网页登录实际种的登录态；桌面客户端的 raccoon_refresh_token 网页不种）。 */
  cookieName: string
  /** 兜底可接受的其他凭据名（粘整条 Cookie 也认）。 */
  altNames?: string[]
  /** 复制路径说明。 */
  howto: string
}

export const PASTE_COOKIE_FALLBACK: Record<string, PasteCookieFallback> = {
  raccoon: {
    site: 'https://xiaohuanxiong.com',
    cookieName: 'xhx_token',
    altNames: ['raccoon_refresh_token'],
    howto:
      '登录成功后按 F12 打开开发者工具 →「控制台/Console」输入 document.cookie 回车，把输出整段复制粘贴到下面（里面有 xhx_token 就对了）。',
  },
  // meoo 登录同样走 account.aliyun.com（人机验证绑官方域名，代理域内滑块过不去），
  // 且会话 Cookie 是 HttpOnly——document.cookie 读不到，必须从 Network 面板
  // 的请求标头里整段复制 Cookie。会话 Cookie 名未公开，所以粘整段即可。
  meoo: {
    site: 'https://meoo.com',
    cookieName: 'Cookie 请求头整段',
    howto:
      '登录成功后按 F12 打开开发者工具 →「网络/Network」→ 刷新页面 → 点任意一条发往 meoo.com 的请求（如 entitlement/get）→「请求标头」→ 找到 Cookie: 那一行，把冒号后的整段内容复制粘贴到下面。',
  },
}

export type WizardMode = 'sms' | 'device' | 'browser' | 'manual' | 'key'

export function modeOf(p: ProviderPreset): WizardMode {
  if (p.kind === 'autoclaw') return 'sms'
  const lm = (p.login_mode || '') as WizardMode
  if (lm === 'sms' || lm === 'device' || lm === 'browser' || lm === 'manual') return lm
  return 'key'
}

/** 12 家账号授权渠道：autoclaw + 声明了 login_mode 的平台。 */
export function isAccountPreset(p: ProviderPreset): boolean {
  if (p.kind === 'autoclaw') return true
  return ['sms', 'device', 'browser', 'manual'].includes((p.login_mode || '') as string)
}

/**
 * 账号自动化页「授权渠道」tab 的白名单：明确是网页内账号授权接入的 12 家。
 * 与 isAccountPreset 的区别：后者还包含 factory / grok / mimo-app 等订阅账号，
 * 它们走订阅凭据而不是站内 OAuth/短信登录，不在这个 tab 的语义里。
 */
export const AUTOMATION_CHANNEL_IDS = [
  'loomy',
  'minimax',
  'qoder',
  'officeace',
  'codearts',
  'trae',
  'autoclaw',
  'dumate',
  'raccoon',
  'xfyun',
  'meoo',
  'qwen_office',
] as const

// ---------- 渠道详情子页面共用的纯函数 ----------
// 只依赖传入的 providers / 登录态表，不碰组件状态，接入页与详情页都可直接用。

export function hostOf(u: string): string {
  try {
    return new URL(u).host
  } catch {
    return u
  }
}

/** 某个 preset 对应已建成的渠道（同一平台可能有多条账号记录）。 */
export function channelsOfPreset(p: ProviderPreset, list: Provider[]): Provider[] {
  const wantHost = hostOf(p.base_url)
  return (list || []).filter((x) => {
    if (x.kind !== p.kind) return false
    const urls = x.base_urls || []
    if (!urls.length) return p.kind === 'autoclaw' && x.kind === 'autoclaw'
    return urls.some((u) => hostOf(u) === wantHost)
  })
}

/** 两类登录态的公共视图：字段都可选，页面按需读，避免联合类型逐处断言。 */
export interface ChannelState {
  provider_id?: number
  name?: string
  enabled?: boolean
  channel?: string
  logged_in?: boolean
  can_refresh?: boolean
  user_id?: string
  user_name?: string
  phone?: string
  expires_at?: string
  expiring_soon?: boolean
  need_relogin?: boolean
  token_len?: number
  checkin_supported?: boolean
  checkin_today?: boolean
  last_checkin?: string
  checkin_ok?: number
  checkin_off?: boolean
  checkin_off_why?: string
  checkin_points?: number
  checkin_detail?: string
}

export function stateOfChannel(
  x: Provider,
  ac: Record<number, AutoClawState>,
  acc: Record<number, AccountState>,
): ChannelState | undefined {
  return x.kind === 'autoclaw' ? ac[x.id] : acc[x.id]
}

export function statusOfChannel(
  x: Provider,
  ac: Record<number, AutoClawState>,
  acc: Record<number, AccountState>,
): { label: string; cls: string } {
  const st = stateOfChannel(x, ac, acc)
  if (st?.logged_in)
    return { label: st.expiring_soon ? '待续期' : '已登录', cls: st.expiring_soon ? 'warn' : 'ok' }
  return { label: st?.need_relogin ? '待登录' : x.kind === 'autoclaw' ? '待登录' : '未登录', cls: 'warn' }
}

export function accountNameOf(
  x: Provider,
  ac: Record<number, AutoClawState>,
  acc: Record<number, AccountState>,
): string {
  const st = stateOfChannel(x, ac, acc)
  return st?.user_name || st?.phone || st?.user_id || ''
}

export function canRefreshChannel(
  x: Provider,
  ac: Record<number, AutoClawState>,
  acc: Record<number, AccountState>,
): boolean {
  if (x.kind === 'autoclaw') return !!ac[x.id]?.logged_in
  return !!acc[x.id]?.can_refresh
}

export function modeTextOf(p: ProviderPreset): string {
  if (p.kind === 'autoclaw') return '短信验证码'
  return (
    (
      { sms: '短信验证码', device: '设备码 / 授权', browser: '网页内授权', manual: '粘贴凭据' } as Record<
        string,
        string
      >
    )[(p.login_mode || '') as string] || '账号授权'
  )
}
