<script setup lang="ts">
// 官方厂商标识（预设用）：渲染本地打包的官方品牌 SVG（@lobehub/icons-static-svg），
// 随 go:embed 离线可用。加载失败（小众平台无官方 logo）回退到品牌色字母头像。
import { computed, ref } from 'vue'
import { logoFor } from '../logo'

const props = withDefaults(
  defineProps<{
    id: string
    icon?: string
    size?: number
  }>(),
  { size: 22 },
)

const info = computed(() => logoFor(props.id, props.icon))
const broken = ref(false)
</script>

<template>
  <span class="plogo" :style="{ width: size + 'px', height: size + 'px' }" :title="id">
    <img v-if="info.src && !broken" :src="info.src" :alt="id" loading="lazy" @error="broken = true" />
    <span
      v-else
      class="plogo-fallback"
      :style="{ background: info.color, fontSize: Math.round(size * 0.52) + 'px' }"
    >{{ info.letter }}</span>
  </span>
</template>

<style scoped>
.plogo {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: none;
  overflow: hidden;
}
.plogo img {
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
}
.plogo-fallback {
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 6px;
  color: #fff;
  font-weight: 700;
  line-height: 1;
  user-select: none;
}
</style>
