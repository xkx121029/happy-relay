import { createRouter, createWebHistory } from 'vue-router'
import { ALL_NAV_ITEMS } from './nav'

// ============================================================================
// 路由表：主路由从 nav.ts 的导航配置派生（单一配置源），
// 工具页、旧路径重定向、兜底在此集中声明。
// ============================================================================

// 主路由的视图加载器：key 必须覆盖 nav.ts 里全部 path。
const VIEWS: Record<string, () => Promise<unknown>> = {
  '/': () => import('./views/Home.vue'),
  '/overview': () => import('./views/Overview.vue'),
  '/agent': () => import('./views/Agent.vue'),
  '/playground': () => import('./views/Playground.vue'),
  '/connect': () => import('./views/Connect.vue'),
  '/providers': () => import('./views/Providers.vue'),
  '/models': () => import('./views/Models.vue'),
  '/keys': () => import('./views/Keys.vue'),
  '/automation': () => import('./views/Automation.vue'),
  '/checkin': () => import('./views/Checkin.vue'),
  '/network': () => import('./views/Network.vue'),
  '/logs': () => import('./views/Logs.vue'),
  '/settings': () => import('./views/Settings.vue'),
  '/user': () => import('./views/User.vue'),
  // 工具页：不占侧栏，从入口卡进入
  '/tasks': () => import('./views/Tasks.vue'),
  '/connector': () => import('./views/Connector.vue'),
  '/catalog': () => import('./views/Catalog.vue'),
}

function nameOf(path: string): string {
  return path === '/' ? 'home' : path.slice(1)
}

const routes = [
  // 主路由 + 工具页，全部由配置派生
  ...ALL_NAV_ITEMS.map((i) => ({
    path: i.path,
    name: nameOf(i.path),
    component: VIEWS[i.path],
  })),

  // ---- 账号渠道详情子页（12 家共用一个组件，按 preset id 区分）----
  {
    path: '/automation/channel/:id',
    name: 'account-channel',
    component: () => import('./views/AccountChannel.vue'),
  },

  // ---- 旧路径重定向（历史链接 / 书签兼容）----
  { path: '/workbuddy', redirect: '/automation?tab=workbuddy' },
  { path: '/trae', redirect: '/automation?tab=trae' },
  { path: '/proxies', redirect: '/network' },
  { path: '/egress-proxies', redirect: '/network?tab=egress' },
  { path: '/accounts', redirect: '/connect' },
  { path: '/builtin', redirect: '/connect?tab=free' },

  // 兜底
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const router = createRouter({
  history: createWebHistory(),
  routes,
  scrollBehavior: () => ({ top: 0 }),
})

// 文档标题跟随当前页
router.afterEach((to) => {
  const label = ALL_NAV_ITEMS.find((i) => i.path === to.path)?.label
  document.title = label ? `${label} · Happy Relay` : 'Happy Relay'
})
