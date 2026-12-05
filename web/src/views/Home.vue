<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import NavIcon from '../components/NavIcon.vue'
import { api, type Overview } from '../api'
import { prefs, state } from '../store'
import { fmtNumber } from '../utils'

const router = useRouter()
const data = ref<Overview | null>(null)
const now = ref('')

function tick() {
  now.value = new Date().toLocaleString('zh-CN', {
    month: 'long', day: 'numeric', weekday: 'long', hour: '2-digit', minute: '2-digit', hour12: false,
  })
}
const greeting = computed(() => {
  const h = new Date().getHours()
  return h < 6 ? '夜深了' : h < 11 ? '早上好' : h < 14 ? '中午好' : h < 18 ? '下午好' : '晚上好'
})

onMounted(() => {
  tick()
  setInterval(tick, 30000)
  api.getOverview().then((o) => { data.value = o }).catch(() => {})
})

function go(path: string) { router.push(path) }

const stats = computed(() => data.value?.stats)
const metrics = computed(() => [
  { label: '渠道', value: fmtNumber(stats.value?.providers || 0), icon: 'server', path: '/providers' },
  { label: '模型', value: fmtNumber(stats.value?.models || 0), icon: 'chip', path: '/models' },
  { label: '今日调用', value: fmtNumber(stats.value?.today_calls || 0), icon: 'list', path: '/logs' },
  { label: '成功率', value: `${(stats.value?.success_rate ?? 0).toFixed(1)}%`, icon: 'spark', path: '/overview' },
])

interface Quick { path: string; label: string; desc: string; icon: string; tone?: 'primary' }
// 只留「不在接入流程里」的日常入口。接入、模型、秘钥、调试这四个
// 已经由下方流程承担，再在常用卡里重复一遍，用户就得在两张几乎一样的卡之间做选择。
const quicks: Quick[] = [
  { path: '/providers', label: '渠道运营', desc: '启停、测连通、看健康与用量', icon: 'server', tone: 'primary' },
  { path: '/agent', label: 'Agent 助手', desc: '用自然语言查配置、建模型、改设置', icon: 'spark' },
  { path: '/logs', label: '调用日志', desc: '请求明细与失败原因', icon: 'list' },
  { path: '/settings', label: '面板设置', desc: '主题、密度、落地页与服务端选项', icon: 'sliders' },
]

const flow = [
  { n: '01', title: '接入上游', desc: '填一次密钥，自动建渠道、测连通、导入模型', path: '/connect', action: '去接入' },
  { n: '02', title: '配置模型', desc: '确认对外模型名与能力，按需调整映射', path: '/models', action: '去配置' },
  { n: '03', title: '分发秘钥', desc: '生成 sk- 密钥，客户端按 OpenAI 格式调用', path: '/keys', action: '去创建' },
  { n: '04', title: '验证调用', desc: '在调试台发一发请求，确认全链路通畅', path: '/playground', action: '去试试' },
]

const runtime = computed(() => state.meta?.runtime)
</script>

<template>
  <div class="home">
    <section class="home-hero">
      <div class="hero-glow" />
      <div class="hero-copy">
        <div class="hero-eyebrow"><span class="live-dot" /> {{ now }}</div>
        <h1>{{ greeting }}，中转站已就绪</h1>
        <p>把上游接进来、配好模型、分发密钥，三步就能开始调用。</p>
        <div class="hero-actions">
          <button class="btn btn-primary hero-cta" @click="go('/connect')">
            <NavIcon name="gift" /> 开始接入 <NavIcon name="arrow" class="cta-arrow" />
          </button>
          <button class="btn hero-ghost" @click="go('/playground')">打开调试台</button>
        </div>
      </div>
      <div class="hero-metrics">
        <button v-for="m in metrics" :key="m.label" class="metric" @click="go(m.path)">
          <span class="metric-ic"><NavIcon :name="m.icon" /></span>
          <strong>{{ m.value }}</strong>
          <small>{{ m.label }}</small>
        </button>
      </div>
    </section>

    <section class="home-sec">
      <div class="home-sec-head">
        <div><h2>常用操作</h2><p>最常用的功能都在这里，Ctrl+K 也能搜到</p></div>
        <button class="sec-link" @click="go('/settings')">面板设置<NavIcon name="arrow" class="link-arrow" /></button>
      </div>
      <div class="quick-grid">
        <button
          v-for="q in quicks"
          :key="q.path"
          class="quick-card"
          :class="{ featured: q.tone === 'primary' }"
          @click="go(q.path)"
        >
          <span class="quick-ic"><NavIcon :name="q.icon" /></span>
          <span class="quick-body"><b>{{ q.label }}</b><small>{{ q.desc }}</small></span>
          <NavIcon name="arrow" class="quick-arrow" />
        </button>
      </div>
    </section>

    <section class="home-sec">
      <div class="home-sec-head">
        <div><h2>接入流程</h2><p>第一次用？照着这四步走一遍就行</p></div>
        <span v-if="runtime" class="runtime-tag">v{{ runtime.version || '—' }}</span>
      </div>
      <div class="flow-steps">
        <button v-for="s in flow" :key="s.n" class="flow-step" @click="go(s.path)">
          <span class="step-n">{{ s.n }}</span>
          <span class="step-body">
            <b>{{ s.title }}</b>
            <small>{{ s.desc }}</small>
          </span>
          <span class="step-go">{{ s.action }}</span>
        </button>
      </div>
    </section>

    <div class="home-foot">
      默认落地页可在 <button @click="go('/settings')">面板设置</button> 中修改（当前：{{ prefs.defaultPage }}）
    </div>
  </div>
</template>

<style scoped>
.home { display: grid; gap: 26px; max-width: 1320px; margin: 0 auto; }

/* Hero */
.home-hero {
  position: relative;
  overflow: hidden;
  display: grid;
  grid-template-columns: minmax(0, 1.35fr) minmax(320px, .65fr);
  gap: 30px;
  align-items: center;
  padding: 34px 36px;
  border: 1px solid var(--border);
  border-radius: var(--r-xl);
  /* 中间调由品牌色与面板色混合，深浅主题自动适配，不再各写一条覆盖 */
  background: linear-gradient(120deg, var(--bg-elev) 0%, color-mix(in srgb, var(--accent) 9%, var(--bg-elev)) 60%, var(--bg-elev) 100%);
  box-shadow: var(--shadow);
}
.hero-glow {
  position: absolute; inset: -40% -10% auto auto; width: 520px; height: 520px;
  background: radial-gradient(circle, color-mix(in srgb, var(--accent) 26%, transparent), transparent 66%);
  pointer-events: none; filter: blur(8px);
}
:root[data-theme=light] .hero-glow {
  background: radial-gradient(circle, color-mix(in srgb, var(--accent) 14%, transparent), transparent 66%);
}
.hero-copy { position: relative; z-index: 1; }
.hero-eyebrow {
  display: inline-flex; align-items: center; gap: 8px;
  font-size: 11px; letter-spacing: .11em; text-transform: uppercase;
  color: var(--accent-text); font-weight: 700; margin-bottom: 12px;
}
.live-dot {
  width: 7px; height: 7px; border-radius: 50%; background: var(--ok);
  box-shadow: 0 0 0 4px var(--ok-dim); animation: livePulse 2.4s ease-in-out infinite;
}
@keyframes livePulse { 50% { box-shadow: 0 0 0 7px rgba(63,185,80,.04); } }
.home-hero h1 {
  margin: 0 0 8px; font-size: clamp(24px, 2.4vw, 34px); line-height: 1.2;
  letter-spacing: -.025em; font-weight: 700;
}
.home-hero p { margin: 0 0 22px; color: var(--text-dim); font-size: 13px; }
.hero-actions { display: flex; gap: 10px; flex-wrap: wrap; }
.hero-cta { display: inline-flex; align-items: center; gap: 8px; padding: 10px 18px; font-size: 13px; }
.hero-cta :deep(svg) { width: 15px; height: 15px; }
.cta-arrow { width: 15px; height: 15px; margin-left: 2px; transition: transform var(--dur-slow) var(--ease-out); }
.hero-cta:hover .cta-arrow { transform: translateX(4px); }
.hero-ghost { padding: 10px 18px; font-size: 13px; }

.hero-metrics {
  position: relative; z-index: 1;
  display: grid; grid-template-columns: 1fr 1fr; gap: 10px;
}
.metric {
  display: grid; justify-items: start; gap: 2px;
  padding: 14px 16px; border: 1px solid var(--border); border-radius: var(--r);
  background: var(--surface-2); text-align: left; cursor: pointer;
  transition: transform var(--dur-slow) var(--ease-out), border-color var(--dur-slow), background var(--dur-slow);
}
.metric:hover { transform: translateY(-2px); border-color: var(--border-strong); background: var(--surface-3); }
.metric-ic { color: var(--accent-text); margin-bottom: 4px; }
.metric-ic :deep(svg) { width: 16px; height: 16px; }
.metric strong { font-size: 28px; line-height: 1.1; letter-spacing: -.02em; font-variant-numeric: tabular-nums; }
.metric small { color: var(--text-mute); font-size: 11px; }

/* 区块 */
.home-sec { display: grid; gap: 14px; }
.home-sec-head { display: flex; align-items: flex-end; justify-content: space-between; gap: 16px; }
.home-sec-head h2 { margin: 0; font-size: 15px; font-weight: 700; letter-spacing: -.01em; }
.home-sec-head p { margin: 4px 0 0; font-size: 13px; color: var(--text-mute); }
.sec-link {
  display: inline-flex; align-items: center; gap: 4px;
  background: none; border: 0; color: var(--accent-text); font-size: 13px;
  cursor: pointer; padding: 4px 0; transition: opacity var(--dur-slow);
}
.sec-link:hover { opacity: .75; }
.link-arrow { width: 13px; height: 13px; }
.runtime-tag { font-size: 11px; color: var(--text-mute); font-variant-numeric: tabular-nums; }

/* 常用操作 */
.quick-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 12px; }
.quick-card {
  position: relative; overflow: hidden;
  display: flex; align-items: center; gap: 13px;
  padding: 15px 16px; min-height: 76px;
  border: 1px solid var(--border); border-radius: var(--r-lg);
  background: var(--panel); box-shadow: var(--card-shadow);
  text-align: left; cursor: pointer; color: var(--text);
  transition: transform var(--dur-slow) var(--ease-out), border-color var(--dur-slow), box-shadow var(--dur-slow);
}
.quick-card::after {
  content: ''; position: absolute; inset: 0; border-radius: inherit;
  background: var(--brand-grad); opacity: 0; transition: opacity var(--dur-slow); pointer-events: none;
}
.quick-card:hover { transform: translateY(-3px); border-color: var(--border-strong); box-shadow: var(--shadow); }
.quick-card:hover::after { opacity: .035; }
.quick-card.featured {
  border-color: rgba(124,108,255,.42);
  background: linear-gradient(135deg, rgba(124,108,255,.13), var(--panel) 65%);
}
.quick-card.featured:hover { border-color: var(--accent); }
.quick-ic {
  flex: 0 0 auto; width: 38px; height: 38px; display: grid; place-items: center;
  border-radius: 10px; background: var(--surface-3); color: var(--text-dim);
  transition: color var(--dur-slow), background var(--dur-slow);
}
.featured .quick-ic { background: var(--brand-grad); color: #fff; box-shadow: 0 6px 18px -8px var(--accent); }
.quick-ic :deep(svg) { width: 18px; height: 18px; }
.quick-body { display: grid; gap: 3px; min-width: 0; }
.quick-body b { font-size: 13px; font-weight: 600; }
.quick-body small { font-size: 11px; color: var(--text-mute); line-height: 1.45; }
.quick-arrow {
  width: 15px; height: 15px; flex: none;
  margin-left: auto; color: var(--text-mute);
  transition: transform var(--dur-slow) var(--ease-out), color var(--dur-slow);
}
.quick-card:hover .quick-arrow { transform: translateX(3px); color: var(--accent-text); }

/* 流程：一条横线串四步，比四张同规格卡片更能读出「顺序」 */
.flow-steps {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  background: var(--panel);
  box-shadow: var(--card-shadow);
  overflow: hidden;
}
.flow-step {
  position: relative;
  display: grid;
  gap: 4px;
  padding: 16px 18px 15px;
  border: 0;
  border-left: 1px solid var(--hairline);
  background: transparent;
  text-align: left;
  cursor: pointer;
  color: var(--text);
  transition: background var(--dur);
}
.flow-step:first-child { border-left: 0; }
.flow-step:hover { background: var(--surface-2); }
.step-n {
  font-size: 11px;
  font-weight: 600;
  letter-spacing: .1em;
  color: var(--accent-text);
  font-variant-numeric: tabular-nums;
}
.step-body { display: grid; gap: 3px; }
.step-body b { font-size: 13px; font-weight: 600; }
.step-body small { font-size: 11px; color: var(--text-mute); line-height: 1.5; }
.step-go {
  margin-top: 6px;
  font-size: 11px;
  color: var(--accent-text);
  opacity: 0;
  transform: translateX(-3px);
  transition: opacity var(--dur), transform var(--dur);
}
.flow-step:hover .step-go { opacity: 1; transform: translateX(0); }
/* 触屏没有 hover，真实的「去接入」文案要常驻，否则手机上这行永远看不见 */
@media (hover: none) {
  .step-go { opacity: .85; transform: none; }
}

.home-foot { text-align: center; font-size: 11px; color: var(--text-mute); padding: 4px 0 10px; }
.home-foot button { background: none; border: 0; color: var(--accent-text); cursor: pointer; font: inherit; }

@media (max-width: 1000px) {
  .home-hero { grid-template-columns: 1fr; padding: 26px; }
  .flow-steps { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .flow-step { border-top: 1px solid var(--hairline); }
  .flow-step:nth-child(-n+2) { border-top: 0; }
  .flow-step:nth-child(odd) { border-left: 0; }
}
@media (max-width: 560px) {
  .home { gap: 22px; }
  .quick-grid { grid-template-columns: 1fr; }
  .flow-steps { grid-template-columns: 1fr; }
  .flow-step { border-left: 0; border-top: 1px solid var(--hairline); }
  .flow-step:first-child { border-top: 0; }
  .hero-metrics { grid-template-columns: 1fr 1fr; }
}
</style>
