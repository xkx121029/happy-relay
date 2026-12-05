import { createRouter, createWebHistory } from 'vue-router'

// 懒加载各页面，减小首屏体积。
const routes = [
  { path: '/', name: 'overview', component: () => import('./views/Overview.vue') },
  { path: '/agent', name: 'agent', component: () => import('./views/Agent.vue') },
  { path: '/playground', name: 'playground', component: () => import('./views/Playground.vue') },
  { path: '/workbuddy', name: 'workbuddy', component: () => import('./views/WorkBuddy.vue') },
  { path: '/trae', name: 'trae', component: () => import('./views/Trae.vue') },
  { path: '/accounts', name: 'accounts', component: () => import('./views/Accounts.vue') },
  { path: '/providers', name: 'providers', component: () => import('./views/Providers.vue') },
  { path: '/catalog', name: 'catalog', component: () => import('./views/Catalog.vue') },
  { path: '/models', name: 'models', component: () => import('./views/Models.vue') },
  { path: '/proxies', name: 'proxies', component: () => import('./views/Proxies.vue') },
  { path: '/egress-proxies', name: 'egress-proxies', component: () => import('./views/EgressProxy.vue') },
  { path: '/builtin', name: 'builtin', component: () => import('./views/Builtin.vue') },
  { path: '/keys', name: 'keys', component: () => import('./views/Keys.vue') },
  { path: '/tasks', name: 'tasks', component: () => import('./views/Tasks.vue') },
  { path: '/connector', name: 'connector', component: () => import('./views/Connector.vue') },
  { path: '/logs', name: 'logs', component: () => import('./views/Logs.vue') },
  { path: '/settings', name: 'settings', component: () => import('./views/Settings.vue') },
  { path: '/user', name: 'user', component: () => import('./views/User.vue') },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const router = createRouter({
  history: createWebHistory(),
  routes,
  scrollBehavior: () => ({ top: 0 }),
})
