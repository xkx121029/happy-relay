<script setup lang="ts">
// 单步工具结果的富卡片：把 list_models / get_settings 这类结构化结果渲染成表格。
// 抽成独立组件的原因：时间线里「单步」和「折叠组展开后的子步骤」都要用到它，
// 放在同一个组件里会被迫把那 15 行模板复制两遍。取数逻辑仍在 agent/toolView.ts。
import { computed } from 'vue'
import type { AgentStep } from '../agent/types'
import { toolView } from '../agent/toolView'

const props = defineProps<{ step: AgentStep }>()

// toolView 内部按 step 对象做 WeakMap 缓存，流式重渲不会重复 parse
const view = computed(() => toolView(props.step))
</script>

<template>
  <div v-if="view" class="toolcard">
    <table>
      <thead>
        <tr>
          <th v-for="col in view.cols" :key="col">{{ col }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="(r, ri) in view.rows" :key="ri">
          <td v-for="(c, ci) in r" :key="ci" :class="c.cls">{{ c.t }}</td>
        </tr>
      </tbody>
    </table>
    <div v-if="view.more > 0" class="toolcard-more">还有 {{ view.more }} 条未展开，点「详情」看全部</div>
  </div>
</template>

<style scoped>
.toolcard {
  margin-top: 6px;
  border: 1px solid var(--border);
  border-radius: 8px;
  overflow: hidden;
  background: var(--bg);
}
.toolcard table {
  width: 100%;
  border-collapse: collapse;
  font-size: 11px;
}
.toolcard th {
  text-align: left;
  padding: 6px 10px;
  font-weight: 400;
  color: var(--text-mute);
  border-bottom: 1px solid var(--border);
  background: var(--bg-hover);
}
.toolcard td {
  padding: 5px 10px;
  border-bottom: 1px solid var(--border);
  color: var(--text-dim);
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.toolcard tr:last-child td {
  border-bottom: none;
}
.toolcard td.name {
  color: var(--text);
  font-family: var(--mono);
  font-size: 11px;
}
.toolcard td.ok {
  color: var(--ok);
}
.toolcard td.off {
  color: var(--text-mute);
}
.toolcard td.cap {
  color: var(--accent-text);
}
.toolcard-more {
  padding: 5px 10px;
  font-size: 11px;
  color: var(--text-mute);
}
</style>
