<script setup lang="ts">
// 网络代理聚合页：前向代理（中继自托管 /p/ 转发）+ 出口代理池。
// tab 与 ?tab= 查询参数双向同步，旧链接 /proxies、/egress-proxies 自动重定向。
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Proxies from './Proxies.vue'
import EgressProxy from './EgressProxy.vue'

const route = useRoute()
const router = useRouter()

const TABS = [
  { key: 'forward', label: '前向代理', desc: '中继自托管转发：把上游地址内嵌进 /p/ 路由' },
  { key: 'egress', label: '出口代理池', desc: '集中管理出网 IP，账号级风控的关键' },
] as const

const active = computed<string>(() => {
  const t = route.query.tab
  return t === 'egress' ? 'egress' : 'forward'
})

function setTab(k: string) {
  if (k === active.value) return
  router.replace({ query: { ...route.query, tab: k === 'forward' ? undefined : k } })
}
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>网络代理</h2>
        <p>入站转发与出站 IP 的统一管理：上游走前向代理，账号风控看出口代理。</p>
      </div>
    </div>

    <div class="seg agg-tabs">
      <button
        v-for="t in TABS"
        :key="t.key"
        type="button"
        class="seg-item"
        :class="{ active: active === t.key }"
        :title="t.desc"
        @click="setTab(t.key)"
      >
        {{ t.label }}
      </button>
    </div>

    <div class="agg-body">
      <KeepAlive>
        <Proxies v-if="active === 'forward'" />
        <EgressProxy v-else />
      </KeepAlive>
    </div>
  </div>
</template>

<style scoped>
/* 子页面自带页头，聚合页的 tab 已承担上下文，隐藏避免重复 */
.agg-body :deep(.page-head) { display: none; }
.agg-body :deep(.page-head + *) { margin-top: 0; }
/* 分段控件本体在 design.css（唯一来源），这里只补聚合页需要的下间距 */
.agg-tabs { margin-bottom: 16px; }
</style>
