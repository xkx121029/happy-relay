<script setup lang="ts">
// 模型调用排行：名次 + 迷你条形 + 关键指标。
// 用条形占比代替纯数字，一眼看出「谁是主力」；失败率高时整行染色，
// 让「调用量最大的模型同时在报错」这种情况自己跳出来。
import { computed } from 'vue'
import { fmtNumber } from '../utils'

export interface RankRow {
  name: string
  calls: number
  failed: number
  tokens: number
  avgLatency: number
}

const props = withDefaults(
  defineProps<{
    rows: RankRow[]
    /** 展示前几名，0 = 全部 */
    limit?: number
    /** 点某行回调（如跳转到该模型的详情） */
    onClick?: (name: string) => void
  }>(),
  { limit: 8 },
)

const shown = computed(() => (props.limit > 0 ? props.rows.slice(0, props.limit) : props.rows))
const top = computed(() => Math.max(1, ...shown.value.map((r) => r.calls)))

function pct(calls: number): number {
  return Math.round((calls / top.value) * 100)
}

function failRate(r: RankRow): number {
  return r.calls ? (r.failed / r.calls) * 100 : 0
}

function rateClass(r: RankRow): string {
  if (!r.calls || !r.failed) return ''
  const p = failRate(r)
  if (p >= 20) return 'danger'
  if (p >= 5) return 'warn'
  return ''
}

/** 名次徽章：前三名给金色/银色/铜色，其余保持低调。 */
function medal(i: number): string {
  return ['gold', 'silver', 'bronze'][i] || ''
}

defineEmits<{ (e: 'pick', name: string): void }>()
</script>

<template>
  <div class="rank-list">
    <div v-if="!shown.length" class="empty">
      <div class="big">暂无可排行的调用</div>
    </div>
    <template v-else>
      <div
        v-for="(r, i) in shown"
        :key="r.name"
        class="rank-row"
        :class="{ 'is-clickable': !!onClick }"
        :title="`${r.name} · ${r.calls} 次调用${r.failed ? ` · 失败 ${r.failed}` : ''}`"
        @click="$emit('pick', r.name)"
      >
      <span class="rank-no" :class="medal(i)">{{ i + 1 }}</span>
      <div class="rank-main">
        <div class="rank-top">
          <span class="rank-name mono clamp-1">{{ r.name }}</span>
          <span class="rank-calls">{{ fmtNumber(r.calls) }}</span>
        </div>
        <div class="rank-bar">
          <i :class="rateClass(r)" :style="{ width: pct(r.calls) + '%' }" />
        </div>
        <div class="rank-meta">
          <span v-if="r.failed" class="rank-fail" :class="rateClass(r)">失败 {{ r.failed }}</span>
          <span v-else class="rank-ok">零失败</span>
          <span class="muted">{{ fmtNumber(r.tokens) }} tokens</span>
          <span class="muted">{{ Math.round(r.avgLatency) }} ms</span>
        </div>
      </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.rank-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.rank-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 8px 8px 8px 6px;
  border-radius: var(--r-xs);
  transition: background 0.14s;
}
.rank-row.is-clickable {
  cursor: pointer;
}
.rank-row:hover {
  background: var(--bg-hover);
}

/* 名次：等宽数字，前三名带底色 */
.rank-no {
  width: 20px;
  height: 20px;
  flex: none;
  display: grid;
  place-items: center;
  font-size: 11px;
  font-weight: 700;
  color: var(--text-mute);
  border-radius: var(--r-xs);
  font-variant-numeric: tabular-nums;
  margin-top: 1px;
}
.rank-no.gold {
  color: #1b1300;
  background: #e3b341;
}
.rank-no.silver {
  color: #14161d;
  background: #b4b9c9;
}
.rank-no.bronze {
  color: #1d1206;
  background: #c98a4b;
}

.rank-main {
  flex: 1;
  min-width: 0;
}
.rank-top {
  display: flex;
  align-items: baseline;
  gap: 8px;
  justify-content: space-between;
}
.rank-name {
  font-size: 13px;
  color: var(--text);
  min-width: 0;
}
.rank-calls {
  font-size: 15px;
  font-weight: 700;
  font-variant-numeric: tabular-nums;
  color: var(--text);
  flex: none;
}
.rank-bar {
  height: 4px;
  border-radius: 99px;
  background: var(--surface-3);
  margin: 5px 0 4px;
  overflow: hidden;
}
.rank-bar i {
  display: block;
  height: 100%;
  border-radius: 99px;
  background: var(--accent);
  transition: width 0.3s var(--ease-out, ease-out);
}
.rank-bar i.warn {
  background: var(--warn);
}
.rank-bar i.danger {
  background: var(--danger);
}
.rank-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  font-size: 11px;
  color: var(--text-mute);
  font-variant-numeric: tabular-nums;
}
.rank-fail {
  color: var(--warn);
}
.rank-fail.danger {
  color: var(--danger);
}
.rank-ok {
  color: var(--ok);
}
</style>
