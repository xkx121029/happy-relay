// ============================================================================
// 导航与路由 · 单一配置源
// 侧栏分组、路由表、文档标题都从这里派生，加页面只改这一处。
//
// 信息架构（v3，入口收敛）：
//   运行  —— 概览 / Agent / 调试台
//   接入  —— 接入上游 / 渠道 / 模型库 / 模型 / 秘钥 / 账号自动化（WorkBuddy+TRAE 聚合）
//   网络  —— 网络代理（前向代理+出口代理聚合）
//   系统  —— 调用日志 / 设置 / 用户门户
// 工具级页面（任务 / 连接器生成器）保留路由但不再占侧栏，
// 从概览与接入页的入口卡进入。
// ============================================================================

export interface NavItemDef {
  path: string
  label: string
  desc: string
  icon: string
}

export interface NavGroupDef {
  name: string
  items: NavItemDef[]
}

export const NAV_GROUPS: NavGroupDef[] = [
  {
    name: '运行',
    items: [
      { path: '/', label: '主页', desc: '常用操作、运行状态与接入流程', icon: 'grid' },
      { path: '/overview', label: '概览', desc: '调用统计与近期动态', icon: 'list' },
      {
        path: '/agent',
        label: 'Agent',
        desc: '主模型指挥面板：自然语言查配置、建模型、改设置',
        icon: 'spark',
      },
      { path: '/playground', label: '调试台', desc: '直接在网页里对话、出图、出视频', icon: 'chat' },
    ],
  },
  {
    name: '接入',
    items: [
      {
        path: '/connect',
        label: '全流程接入',
        desc: '账号授权 / API 密钥 / 免费内置 / 自定义，一步到位',
        icon: 'gift',
      },
      {
        path: '/providers',
        label: '渠道',
        desc: '上游渠道的运营管理：启停、测试、健康与高级配置',
        icon: 'server',
      },
      {
        path: '/catalog',
        label: '模型库',
        desc: '建模台：一键聚合多渠道同名模型，生成可故障转移的对外模型',
        icon: 'box',
      },
      { path: '/models', label: '模型', desc: '配置对外模型与映射', icon: 'chip' },
      { path: '/keys', label: '秘钥', desc: '分发给客户端的访问凭据', icon: 'key' },
      {
        path: '/automation',
        label: '账号自动化',
        desc: '12 家授权渠道总览 · WorkBuddy 保活 · TRAE 签到',
        icon: 'wand',
      },
      {
        path: '/checkin',
        label: '签到中心',
        desc: 'WorkBuddy / TRAE / 账号渠道的每日签到统一管理',
        icon: 'check',
      },
    ],
  },
  {
    name: '网络',
    items: [{ path: '/network', label: '网络代理', desc: '前向代理（/p/ 转发）与出口代理池', icon: 'globe' }],
  },
  {
    name: '系统',
    items: [
      { path: '/logs', label: '调用日志', desc: '请求明细与用量统计', icon: 'list' },
      { path: '/settings', label: '设置', desc: '面板与服务端选项', icon: 'sliders' },
      { path: '/user', label: '用户门户', desc: '持秘钥用户的自助界面（独立布局）', icon: 'chat' },
    ],
  },
]

/** 不占侧栏的工具页：保留路由，从概览 / 接入页入口卡进入；移动端在「更多」抽屉。 */
export const OFFNAV_ITEMS: NavItemDef[] = [
  { path: '/tasks', label: '任务', desc: '视频任务的进度与结果', icon: 'film' },
  { path: '/connector', label: '连接器生成器', desc: '用 AI 把接口描述翻译成模板', icon: 'plug' },
]

export const ALL_NAV_ITEMS: NavItemDef[] = [...NAV_GROUPS.flatMap((g) => g.items), ...OFFNAV_ITEMS]

/** path → 文档标题 */
export function titleOf(path: string): string {
  return ALL_NAV_ITEMS.find((i) => i.path === path)?.label || ''
}
