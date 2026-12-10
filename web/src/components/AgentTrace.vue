<script setup lang="ts">
// 一轮回答的工具执行时间线。
//
// 关键行为：连续「同工具 + 同结果」的步骤折叠成一行
// 「执行了 3 次「保存模型」」，折叠态给一条紧凑摘要（改了哪几个对象），
// 展开后仍是原来的逐条明细 + 富卡片。批量任务（建 6 个模型、探 10 个渠道）
// 因此只占几行，而不是把整屏撑满。
//
// 分组规则在 agent/toolView.ts（groupSteps），本组件只管渲染与展开态。
import { computed, ref } from 'vue'
import type { AgentStep } from '../agent/types'
import { groupSteps, summaryShort, type StepGroup } from '../agent/toolView'
import AgentToolCard from './AgentToolCard.vue'

const props = withDefaults(
  defineProps<{
    steps: AgentStep[]
    /** 本轮是否仍在执行：最后一步的圆点会呼吸 */
    live?: boolean
  }>(),
  { live: false },
)

const groups = computed(() => groupSteps(props.steps))

// 展开态用「原始步骤下标」做 key，流式追加新步骤时不会错位、不会丢折叠态。
// 组件随消息实例存在，清空会话时自然复位。
const groupExp = ref<Record<number, boolean>>({})
const stepExp = ref<Record<number, boolean>>({})

function groupOpen(g: StepGroup): boolean {
  return !!groupExp.value[g.start]
}
function toggleGroup(g: StepGroup) {
  groupExp.value[g.start] = !groupExp.value[g.start]
}
function stepOpen(i: number): boolean {
  return !!stepExp.value[i]
}
function toggleStep(i: number) {
  stepExp.value[i] = !stepExp.value[i]
}

/** 组内是否包含最后一个步骤（正在执行的那一步）。 */
function isLive(g: StepGroup): boolean {
  return props.live && g.start + g.count === props.steps.length
}

function stepText(s: AgentStep): string {
  return s.error || summaryShort(s) || (s.ok ? '完成' : '失败')
}
</script>

<template>
  <div class="ai-trace">
    <div
      v-for="g in groups"
      :key="g.start"
      class="ai-step"
      :class="{ fail: !g.ok, live: isLive(g), folded: g.folded }"
    >
      <span class="ai-step-dot" :class="{ cnt: g.folded }">
        {{ g.folded ? g.count : g.ok ? '✓' : '✕' }}
      </span>
      <div class="ai-step-body">
        <div class="ai-step-row">
          <span class="ai-step-name">{{ g.name }}</span>
          <button v-if="g.folded" class="ai-step-toggle" type="button" @click="toggleGroup(g)">
            {{ groupOpen(g) ? '收起' : '展开' }}
          </button>
          <button
            v-else-if="g.steps[0].detail"
            class="ai-step-toggle"
            type="button"
            @click="toggleStep(g.start)"
          >
            {{ stepOpen(g.start) ? '收起' : '详情' }}
          </button>
        </div>

        <!-- 单步：原样呈现 -->
        <template v-if="!g.folded">
          <span class="ai-step-txt">{{ stepText(g.steps[0]) }}</span>
          <AgentToolCard :step="g.steps[0]" />
          <pre v-if="g.steps[0].detail && stepOpen(g.start)" class="ai-step-detail">{{ g.steps[0].detail }}</pre>
        </template>

        <!-- 折叠组：先给一眼摘要，展开后逐条明细 -->
        <template v-else>
          <span v-if="!groupOpen(g) && g.digest" class="ai-step-txt">{{ g.digest }}</span>
          <ol v-if="groupOpen(g)" class="ai-substeps">
            <li v-for="(s, k) in g.steps" :key="k" class="ai-substep">
              <div class="ai-substep-row">
                <span class="ai-substep-idx">{{ k + 1 }}</span>
                <span class="ai-step-txt">{{ stepText(s) }}</span>
                <button v-if="s.detail" class="ai-step-toggle" type="button" @click="toggleStep(g.start + k)">
                  {{ stepOpen(g.start + k) ? '收起' : '详情' }}
                </button>
              </div>
              <AgentToolCard :step="s" />
              <pre v-if="s.detail && stepOpen(g.start + k)" class="ai-step-detail">{{ s.detail }}</pre>
            </li>
          </ol>
        </template>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ai-trace {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-bottom: 2px;
  margin-bottom: 10px;
}
.ai-trace::before {
  content: '';
  position: absolute;
  left: 8px;
  top: 12px;
  bottom: 10px;
  width: 1px;
  background: var(--border);
}
.ai-step {
  position: relative;
  display: flex;
  gap: 10px;
  align-items: flex-start;
}
.ai-step-dot {
  width: 17px;
  height: 17px;
  flex: none;
  margin-top: 2px;
  border-radius: 50%;
  display: grid;
  place-items: center;
  font-size: 11px;
  z-index: 1;
  background: var(--bg-elev);
  border: 1px solid var(--ok);
  color: var(--ok);
}
/* 折叠组：圆点直接显示次数，比 ✓ 更能说明「这里并了 N 步」 */
.ai-step-dot.cnt {
  font-size: 10px;
  font-weight: 600;
  color: var(--accent-text);
  border-color: var(--accent);
}
.ai-step.fail .ai-step-dot {
  border-color: var(--danger);
  color: var(--danger);
}
.ai-step.live .ai-step-dot {
  border-color: var(--accent);
  color: var(--accent);
  animation: ac-pulse 1.1s ease-out infinite;
}
@keyframes ac-pulse {
  0% {
    box-shadow: 0 0 0 0 var(--accent-dim);
  }
  100% {
    box-shadow: 0 0 0 6px transparent;
  }
}
.ai-step-body {
  flex: 1;
  min-width: 0;
}
.ai-step-row {
  display: flex;
  align-items: baseline;
  gap: 8px;
}
.ai-step-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
}
.ai-step.fail .ai-step-name {
  color: var(--danger);
}
.ai-step-toggle {
  border: none;
  background: none;
  font-size: 11px;
  color: var(--accent-text);
  cursor: pointer;
  padding: 0;
}
.ai-step-txt {
  display: block;
  font-size: 13px;
  color: var(--text-mute);
  margin-top: 1px;
  word-break: break-all;
}
.ai-step-detail {
  margin: 6px 0 0;
  padding: 8px 10px;
  max-height: 260px;
  overflow: auto;
  font-family: var(--mono);
  font-size: 11px;
  line-height: 1.6;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  white-space: pre-wrap;
  word-break: break-all;
}

/* 折叠组展开后的子步骤：左侧虚线缩进，和主时间线区分开 */
.ai-substeps {
  list-style: none;
  margin: 6px 0 0;
  padding: 0 0 0 10px;
  display: flex;
  flex-direction: column;
  gap: 7px;
  border-left: 1px dashed var(--border);
}
.ai-substep {
  min-width: 0;
}
.ai-substep-row {
  display: flex;
  align-items: baseline;
  gap: 6px;
}
.ai-substep-idx {
  flex: none;
  min-width: 11px;
  font-family: var(--mono);
  font-size: 10px;
  color: var(--text-mute);
}
.ai-substep .ai-step-txt {
  flex: 1;
  min-width: 0;
  margin-top: 0;
  font-size: 12px;
}
</style>
