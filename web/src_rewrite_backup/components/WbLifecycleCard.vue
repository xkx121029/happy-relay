<script setup lang="ts">
// 账号养成进展卡片（概览页）。
//
// 把散在各个渠道 Meta 里的生命周期状态收拢成一眼能看懂的一条线：
//   导入 → 改名 → 观察期（剩余 N 天）→ 已验证 → 在池
// 并附上「今天到底有没有在干活」的三项事实：签到 / 心跳 / 被调用次数。
//
// 阶段语义由后端算好（stage 字段），前端只负责画和给动作按钮，
// 避免两边各判一套导致「面板说在池、路由却跳过」这种不一致。
import { computed, onMounted, ref } from 'vue'
import { api, type WbAccountStage } from '../api'
import { toast } from '../store'
import { proxyHost, proxyScheme } from '../utils'

const emit = defineEmits<{ (e: 'changed'): void }>()

const accounts = ref<WbAccountStage[]>([])
const loading = ref(false)
const busyId = ref(0)

async function load() {
  loading.value = true
  try {
    const res = await api.wbAccounts()
    accounts.value = res.accounts || []
  } catch {
    // 展示型卡片：失败静默，不打断概览页其它模块
  } finally {
    loading.value = false
  }
}
defineExpose({ load })

onMounted(load)

const stats = computed(() => {
  const s = { active: 0, trial: 0, restricted: 0, other: 0 }
  for (const a of accounts.value) {
    if (a.stage === 'active') s.active++
    else if (a.stage === 'trial') s.trial++
    else if (a.stage === 'restricted' || a.stage === 'autolock') s.restricted++
    else s.other++
  }
  return s
})

const stageMeta: Record<string, { label: string; cls: string }> = {
  active: { label: '在池', cls: 'ok' },
  trial: { label: '观察期', cls: 'warn' },
  restricted: { label: '账号受限', cls: 'danger' },
  autolock: { label: '风控锁定', cls: 'warn' },
  disabled: { label: '已停用', cls: '' },
  unauthorized: { label: '未授权', cls: 'warn' },
}

function stageOf(a: WbAccountStage) {
  return stageMeta[a.stage] || { label: a.stage, cls: '' }
}

/** 进度：导入 → 改名 → 观察 → 验证 → 在池 */
type StepState = 'done' | 'current' | 'failed' | 'pending'
function steps(a: WbAccountStage): { label: string; state: StepState }[] {
  const out: { label: string; state: StepState }[] = []
  const unauth = a.stage === 'unauthorized'
  out.push({ label: '导入', state: unauth ? 'current' : 'done' })

  // 改名：改过 → done；排期中 → current；关掉且失败过 → failed；
  // 未授权/无排期 → pending（这条主线只表示「昵称待处理」，不拦后面的阶段）。
  let rename: StepState = 'pending'
  if (a.renamed_at) rename = 'done'
  else if (unauth) rename = 'pending'
  else if (a.rename_on) rename = 'current'
  else if (a.rename_err) rename = 'failed'
  out.push({ label: '改名', state: rename })

  if (a.stage === 'trial') {
    out.push({ label: '观察期', state: 'current' })
    out.push({ label: '验证', state: 'pending' })
    out.push({ label: '在池', state: 'pending' })
    return out
  }
  out.push({ label: '观察期', state: unauth ? 'pending' : 'done' })

  if (a.stage === 'restricted') {
    out.push({ label: '验证', state: 'failed' })
    out.push({ label: '在池', state: 'pending' })
    return out
  }
  if (a.stage === 'autolock') {
    // 4028 风控锁定：账号没被封，只是临时冷却，到期自动回池。
    out.push({ label: '验证', state: 'done' })
    out.push({ label: '在池', state: 'current' })
    return out
  }
  const verified = !!a.verified_at || a.stage === 'active'
  out.push({ label: '验证', state: verified ? 'done' : 'pending' })
  out.push({ label: '在池', state: a.stage === 'active' ? 'done' : 'pending' })
  return out
}

/** 相对时间：刚刚 / 12 分钟前 / 3 小时前 / 2 天后 */
function rel(iso?: string): string {
  if (!iso) return ''
  const t = new Date(iso).getTime()
  if (!Number.isFinite(t)) return ''
  const diff = t - Date.now()
  const abs = Math.abs(diff)
  const mins = Math.round(abs / 60000)
  const txt =
    mins < 1 ? '刚刚' : mins < 60 ? `${mins} 分钟` : mins < 1440 ? `${Math.round(mins / 60)} 小时` : `${Math.round(mins / 1440)} 天`
  return diff >= 0 ? `${txt}后` : `${txt}前`
}

function pct(a: WbAccountStage) {
  const v = Math.max(0, Math.min(1, a.trial_progress || 0)) * 100
  return `${v.toFixed(1)}%`
}

async function doVerify(a: WbAccountStage) {
  busyId.value = a.provider_id
  try {
    const res = await api.wbTrial(a.provider_id, 'verify')
    if (res.status === 'verified') toast(`「${a.name}」验证通过，已入池（${res.model}）`, 'success')
    else if (res.status === 'restricted') toast(`「${a.name}」被上游限制：${res.reason || '风控封号'}`, 'error')
    else toast(`「${a.name}」验证未通过：${res.reason || '未知原因'}（仍在观察期）`, 'error')
    await load()
    emit('changed')
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busyId.value = 0
  }
}

async function doClearRestricted(a: WbAccountStage) {
  busyId.value = a.provider_id
  try {
    await api.wbTrial(a.provider_id, 'clear')
    toast(`已清除「${a.name}」的受限标记`)
    await load()
    emit('changed')
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busyId.value = 0
  }
}

async function doHeartbeatNow(a: WbAccountStage) {
  busyId.value = a.provider_id
  try {
    const res = await api.wbHeartbeat(a.provider_id, 'now')
    if (res.ok) toast(`「${a.name}」已发出活跃消息：${res.reply || ''}`, 'success')
    else if (res.restricted) toast(`「${a.name}」账号已被上游限制`, 'error')
    else toast(`「${a.name}」发送失败：${res.reason || '未知原因'}`, 'error')
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busyId.value = 0
  }
}

async function toggleHeartbeat(a: WbAccountStage) {
  busyId.value = a.provider_id
  try {
    await api.wbHeartbeat(a.provider_id, a.heartbeat_on ? 'off' : 'on')
    toast(a.heartbeat_on ? `已暂停「${a.name}」每日活跃` : `已开启「${a.name}」每日活跃`)
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  } finally {
    busyId.value = 0
  }
}

/** 立刻换一个昵称（自动生成，不与其它账号重名）。 */
async function doRename(a: WbAccountStage) {
  busyId.value = a.provider_id
  try {
    const res = await api.wbRename(a.provider_id, 'now')
    if (res.ok && res.nickname) {
      toast(`「${res.prev || a.name}」已改名为「${res.nickname}」`, 'success')
    } else {
      toast(`改名失败：${res.reason || '上游未接受'}`, 'error')
    }
    await load()
    emit('changed')
  } catch (e: any) {
    toast(e.message || '改名失败', 'error')
  } finally {
    busyId.value = 0
  }
}
</script>

<template>
  <div v-if="accounts.length" class="card">
    <div class="row" style="justify-content: space-between; align-items: flex-start">
      <div>
        <h3 class="card-title" style="margin: 0">账号养成进展</h3>
        <div class="muted" style="font-size: 12px; margin-top: 4px">
          在池 <b>{{ stats.active }}</b> · 观察期 <b>{{ stats.trial }}</b> ·
          受限 <b :style="stats.restricted ? 'color: var(--danger)' : ''">{{ stats.restricted }}</b>
          <template v-if="stats.other"> · 其它 {{ stats.other }}</template>
        </div>
      </div>
      <button class="btn btn-sm btn-ghost" :disabled="loading" @click="load">
        {{ loading ? '刷新中…' : '刷新' }}
      </button>
    </div>

    <div class="wb-list">
      <div v-for="a in accounts" :key="a.provider_id" class="wb-acct">
        <!-- 第一行：名字 + 阶段 + 今日事实 -->
        <div class="row" style="justify-content: space-between; gap: 10px; flex-wrap: wrap">
          <div class="row" style="gap: 6px; min-width: 0">
            <b class="clamp-1" style="max-width: 190px">{{ a.nickname || a.name }}</b>
            <span class="badge">{{ a.realm === 'global' ? '国际' : '国内' }}</span>
            <span class="badge" :class="stageOf(a).cls">
              <span v-if="stageOf(a).cls === 'ok'" class="dot" />
              {{ stageOf(a).label }}
              <template v-if="a.stage === 'trial' && a.trial_days_left > 0">
                · 剩 {{ a.trial_days_left }} 天
              </template>
            </span>
            <!-- 出口 IP 是账号级风控的第一判据：走代理就亮出具体地址，没配就写「直连」 -->
            <span
              v-if="a.proxy"
              class="badge"
              :class="proxyScheme(a.proxy) === 'socks5' ? 'ok' : ''"
              :title="`出口代理：${a.proxy}（口令已打码）`"
            >
              代理 {{ proxyHost(a.proxy) }}
            </span>
            <span v-else class="badge" title="未配置出口代理：该账号的请求走服务器本机 IP">直连</span>
          </div>
          <div class="row muted" style="gap: 10px; font-size: 11.5px">
            <span v-if="a.checkin_off" :title="a.checkin_off_why || '上游没有签到活动，已停止自动签到'">
              签到 无活动
            </span>
            <span v-else :title="a.last_checkin ? `上次签到：${a.last_checkin}` : '从未签到'">
              签到 {{ a.checkin_today ? '✓' : '—' }}
            </span>
            <span :title="`累计成功 ${a.heartbeat_ok} 次，连续失败 ${a.heartbeat_fail} 次`">
              活跃 {{ a.heartbeat_last ? rel(a.heartbeat_last) : '未开始' }}
            </span>
            <span :title="'今天该账号被路由调用的次数'">调用 {{ a.calls_today }}</span>
            <span v-if="a.credits_ok" :title="'剩余积分 / 总量'">
              余额 {{ a.credits_remain }}
            </span>
          </div>
        </div>

        <!-- 第二行：五步进度（导入 → 改名 → 观察期 → 验证 → 在池） -->
        <div class="wb-steps">
          <template v-for="(s, i) in steps(a)" :key="s.label">
            <span class="wb-step" :class="s.state">
              <i />
              {{ s.label }}
            </span>
            <span v-if="i < steps(a).length - 1" class="wb-line" :class="s.state" />
          </template>
        </div>

        <!-- 第三行：观察期进度条 / 受限原因 + 动作 -->
        <div class="row" style="justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-top: 8px">
          <div style="flex: 1; min-width: 200px">
            <template v-if="a.stage === 'trial'">
              <div class="progress" style="height: 5px; border-radius: 3px">
                <i :style="{ width: pct(a) }" />
              </div>
              <div class="dim" style="font-size: 11px; margin-top: 4px">
                观察期第 {{ a.trial_total_days - a.trial_days_left }}/{{ a.trial_total_days }} 天 ·
                {{ a.trial_until ? rel(a.trial_until) : '' }}自动验证入池
              </div>
              <div class="dim" style="font-size: 11px; margin-top: 2px">
                <template v-if="a.renamed_at">
                  已改名「{{ a.nickname }}」<template v-if="a.nickname_prev">（原 {{ a.nickname_prev }}）</template>
                </template>
                <template v-else-if="a.rename_on">
                  昵称 {{ a.rename_next ? rel(a.rename_next) : '' }}自动换成真人风格
                </template>
                <template v-else>昵称未变动</template>
              </div>
            </template>
            <template v-else-if="a.stage === 'restricted'">
              <div style="font-size: 11.5px" class="muted">
                上游判定：{{ a.restricted_reason || '账号异常' }}
                <span class="dim">（{{ rel(a.restricted_at) }}）</span>
              </div>
            </template>
            <template v-else-if="a.stage === 'active'">
              <div class="dim" style="font-size: 11px">
                {{ a.verified_at ? `已验证 ${rel(a.verified_at)}` : '已入池' }}
                · 每日活跃
                {{ a.heartbeat_on ? (a.heartbeat_next ? rel(a.heartbeat_next) : '已排期') : '已暂停' }}
                <template v-if="a.heartbeat_reply">· 最近一句：{{ a.heartbeat_reply }}</template>
              </div>
            </template>
            <template v-else-if="a.stage === 'unauthorized'">
              <div class="dim" style="font-size: 11px">还没有拿到令牌，请先在「渠道」页完成官方授权</div>
            </template>
            <template v-else>
              <div class="dim" style="font-size: 11px">渠道已停用，不参与路由与活跃</div>
            </template>
          </div>
          <div class="row" style="gap: 6px">
            <button
              v-if="a.stage === 'trial'"
              class="btn btn-sm"
              :disabled="busyId === a.provider_id"
              title="立刻用它自己的模型库探测一次，通过就提前入池"
              @click="doVerify(a)"
            >
              {{ busyId === a.provider_id ? '验证中…' : '立即验证' }}
            </button>
            <button
              v-if="a.stage === 'restricted'"
              class="btn btn-sm btn-ghost"
              :disabled="busyId === a.provider_id"
              title="清除受限标记并重新参与路由。确认账号已恢复再点。"
              @click="doClearRestricted(a)"
            >
              清除受限
            </button>
            <button
              v-if="a.stage === 'active' || a.stage === 'trial'"
              class="btn btn-sm btn-ghost"
              :disabled="busyId === a.provider_id"
              title="现在就用网页端形态发一条随机话题的对话"
              @click="doHeartbeatNow(a)"
            >
              发一条
            </button>
            <button
              v-if="a.stage === 'active' || a.stage === 'trial'"
              class="btn btn-sm btn-ghost"
              :disabled="busyId === a.provider_id"
              title="立刻换成一个自动生成的真人风格昵称（不与其它账号重名）"
              @click="doRename(a)"
            >
              换个名字
            </button>
            <button
              v-if="a.stage === 'active' || a.stage === 'trial'"
              class="btn btn-sm btn-ghost"
              :disabled="busyId === a.provider_id"
              :title="a.heartbeat_on ? '暂停每日自动活跃' : '恢复每日自动活跃'"
              @click="toggleHeartbeat(a)"
            >
              {{ a.heartbeat_on ? '暂停活跃' : '恢复活跃' }}
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.wb-list {
  margin-top: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.wb-acct {
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
}
.wb-steps {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-top: 10px;
  flex-wrap: wrap;
}
.wb-step {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  opacity: 0.55;
}
.wb-step i {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: currentColor;
  opacity: 0.45;
}
.wb-step.done {
  opacity: 1;
  color: var(--ok, #3fb950);
}
.wb-step.done i {
  opacity: 1;
}
.wb-step.current {
  opacity: 1;
  color: var(--warn, #d29922);
  font-weight: 600;
}
.wb-step.current i {
  opacity: 1;
  box-shadow: 0 0 0 3px rgba(210, 153, 34, 0.22);
}
.wb-step.failed {
  opacity: 1;
  color: var(--danger, #f85149);
  font-weight: 600;
}
.wb-step.failed i {
  opacity: 1;
}
.wb-line {
  width: 26px;
  height: 1px;
  background: var(--line-strong);
}
.wb-line.done {
  background: var(--ok, #3fb950);
  opacity: 0.7;
}
</style>
