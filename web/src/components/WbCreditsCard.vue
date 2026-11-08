<script setup lang="ts">
// WorkBuddy 积分总览 + 每日签到（首页 / 渠道页共用的统一卡片）。
// 自包含：自行拉取积分汇总与渠道列表；签到按钮「已签到」态取自 wb_auth.last_checkin。
import { computed, onMounted, ref } from 'vue'
import { api, type Provider, type WBCreditsReport } from '../api'
import { toast } from '../store'

const emit = defineEmits<{ (e: 'changed'): void }>()

const credits = ref<WBCreditsReport | null>(null)
const loading = ref(false)
const provs = ref<Provider[]>([])
const checkinId = ref(0)
const checkinAllBusy = ref(false)

const realmKeys = ['cn', 'global'] as const

async function load(refresh = false) {
  loading.value = true
  try {
    const [report, list] = await Promise.all([api.wbCredits(refresh), api.listProviders()])
    credits.value = report
    provs.value = list
  } catch {
    // 展示型卡片：查询失败不阻塞页面、不弹错（失败明细会显示在卡片里）
  } finally {
    loading.value = false
  }
}
defineExpose({ load })

const hasAccounts = computed(
  () => !!credits.value && Object.values(credits.value.realms).some((t) => t.accounts > 0),
)

/** 授权中的 workbuddy 账号（签到状态来自 wb_auth.last_checkin，北京时区日期） */
const wbAccounts = computed(() =>
  provs.value.filter((p) => p.kind === 'workbuddy' && p.wb_auth?.authorized),
)

function todayStr() {
  const d = new Date()
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

function checkedToday(p: Provider) {
  return p.wb_auth?.last_checkin === todayStr()
}

const pendingCount = computed(() => wbAccounts.value.filter((p) => !checkedToday(p)).length)
const allChecked = computed(() => wbAccounts.value.length > 0 && pendingCount.value === 0)

async function doCheckin(p: Provider) {
  checkinId.value = p.id
  try {
    const res = await api.wbCheckin(p.id)
    toast(res.status === 'already' ? `「${p.name}」今天已签过到` : `「${p.name}」签到成功（${res.date}）`, 'success')
    await load(true)
    emit('changed')
  } catch (e: any) {
    toast(e.message || '签到失败', 'error')
  } finally {
    checkinId.value = 0
  }
}

/** 一键签到：把今天还没签的账号逐个补签（单号失败不影响其他号） */
async function checkinAll() {
  checkinAllBusy.value = true
  let okN = 0
  try {
    for (const p of wbAccounts.value.filter((x) => !checkedToday(x))) {
      try {
        await api.wbCheckin(p.id)
        okN++
      } catch {
        /* 单号失败继续下一个 */
      }
    }
    if (okN) toast(`已为 ${okN} 个账号完成签到`, 'success')
    await load(true)
    emit('changed')
  } finally {
    checkinAllBusy.value = false
  }
}

function fmtCredits(n: number) {
  return (n || 0).toLocaleString('zh-CN')
}

function creditPct(remain: number, size: number) {
  if (!size || size <= 0) return 0
  return Math.max(0, Math.min(100, Math.round((remain / size) * 100)))
}

// 全账号合计（跨国内/国际版）：今日已用是「积分还够烧多久」的核心读数。
const realmTotals = computed(() => {
  let used = 0
  let remain = 0
  let size = 0
  const realms = credits.value?.realms || ({} as WBCreditsReport['realms'])
  for (const k in realms) {
    used += realms[k]?.used || 0
    remain += realms[k]?.remain || 0
    size += realms[k]?.size || 0
  }
  return { used, remain, size }
})

onMounted(() => load())
</script>

<template>
  <div v-if="hasAccounts" class="card wb-credits" style="margin-bottom: 16px; padding: 14px">
    <div class="row" style="justify-content: space-between; margin-bottom: 10px">
      <div class="row" style="gap: 8px">
        <b>WorkBuddy 积分</b>
        <span v-if="credits?.checked_at" class="muted" style="font-size: 11.5px">
          更新于 {{ credits.checked_at }}
        </span>
      </div>
      <div class="row" style="gap: 6px">
        <span v-if="allChecked" class="badge ok" style="cursor: default"><span class="dot" />已签到</span>
        <button
          v-else
          class="btn btn-sm btn-primary"
          :disabled="checkinAllBusy"
          :title="`还有 ${pendingCount} 个账号今天未签到`"
          @click="checkinAll"
        >
          {{ checkinAllBusy ? '签到中…' : `一键签到（${pendingCount}）` }}
        </button>
        <button class="btn btn-sm btn-ghost" :disabled="loading" @click="load(true)">
          {{ loading ? '查询中…' : '刷新' }}
        </button>
      </div>
    </div>

    <!-- 全账号合计：今日消耗放最显眼的位置 -->
    <div class="row" style="gap: 26px; margin-bottom: 12px; align-items: flex-end">
      <div class="col" style="gap: 2px">
        <span class="muted" style="font-size: 11px">今日已用</span>
        <span style="font-size: 22px; font-weight: 700">{{ fmtCredits(realmTotals.used) }}</span>
      </div>
      <div class="col" style="gap: 2px">
        <span class="muted" style="font-size: 11px">剩余</span>
        <span style="font-size: 22px; font-weight: 600">{{ fmtCredits(realmTotals.remain) }}</span>
      </div>
      <div class="col" style="gap: 2px">
        <span class="muted" style="font-size: 11px">总额</span>
        <span class="muted" style="font-size: 22px; font-weight: 600">{{ fmtCredits(realmTotals.size) }}</span>
      </div>
    </div>

    <!-- 国内版 / 国际版两个总统计 -->
    <div class="grid cols-2" style="gap: 12px">
      <div
        v-for="rk in realmKeys"
        :key="rk"
        class="wb-sub"
      >
        <div class="row" style="justify-content: space-between">
          <b style="font-size: 13px">{{ rk === 'cn' ? '国内版' : '国际版' }}</b>
          <span class="badge">{{ credits!.realms[rk].ok }}/{{ credits!.realms[rk].accounts }} 账号</span>
        </div>
        <div style="margin-top: 8px">
          <span style="font-size: 22px; font-weight: 700">{{ fmtCredits(credits!.realms[rk].remain) }}</span>
          <span class="muted" style="font-size: 12px"> / {{ fmtCredits(credits!.realms[rk].size) }} 剩余</span>
        </div>
        <div class="progress" style="height: 6px; margin-top: 8px; border-radius: 3px">
          <i :style="{ width: creditPct(credits!.realms[rk].remain, credits!.realms[rk].size) + '%' }" />
        </div>
        <div class="muted" style="font-size: 11.5px; margin-top: 6px">
          已用 {{ fmtCredits(credits!.realms[rk].used) }} · 纯 workbuddy 模型按余额优先调度
        </div>
      </div>
    </div>

    <!-- 账号签到状态：已签到只显示徽标，未签到可单点补签 -->
    <div v-if="wbAccounts.length" class="row" style="flex-wrap: wrap; gap: 6px; margin-top: 12px">
      <div
        v-for="p in wbAccounts"
        :key="p.id"
        class="row"
        style="gap: 6px; padding: 3px 6px 3px 10px; border: 1px solid rgba(127, 127, 127, 0.2); border-radius: 999px; font-size: 12px"
      >
        <span class="clamp-1" style="max-width: 150px">{{ p.wb_auth?.nickname || p.name }}</span>
        <span class="muted" style="font-size: 11px">{{ p.wb_auth?.realm === 'global' ? '国际' : '国内' }}</span>
        <span v-if="checkedToday(p)" class="badge ok" style="cursor: default"><span class="dot" />已签到</span>
        <button
          v-else
          class="btn btn-sm btn-ghost"
          style="padding: 1px 8px; font-size: 11px"
          :disabled="checkinId === p.id || checkinAllBusy"
          :title="p.wb_auth?.last_checkin ? `上次签到：${p.wb_auth.last_checkin}（北京时区）` : '从未签到'"
          @click="doCheckin(p)"
        >
          {{ checkinId === p.id ? '签到中…' : '签到' }}
        </button>
      </div>
    </div>

    <!-- 积分查询失败的账号明细 -->
    <div
      v-if="(credits?.accounts || []).some((a) => !a.ok)"
      class="muted"
      style="font-size: 12px; margin-top: 10px"
    >
      ⚠
      {{
        (credits!.accounts || [])
          .filter((a) => !a.ok)
          .map((a) => `${a.name}：${a.error}`)
          .join('；')
      }}
    </div>
  </div>
</template>
