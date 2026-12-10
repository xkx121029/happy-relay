<script setup lang="ts">
// ============================================================================
// 新增上游渠道 · 生产级三选一向导
//   ① 预设 API 模板 —— 官方厂商 / 订阅账号 / 本地服务（带官方 logo）
//   ② 反代 / 中转模板 —— OpenRouter、SiliconFlow、AiHubMix 等聚合平台
//   ③ 自己填 API —— 任意 OpenAI 兼容 / Anthropic 协议端点
// 统一收尾：建渠道 → 连通测试 → 探测模型入库，全程本组件内闭环。
// 高级场景（多入口 × 多密钥笛卡尔积）从「自己填」步骤转跳渠道页高级表单。
// ============================================================================
import { computed, ref, watch } from 'vue'
import PresetLogo from './PresetLogo.vue'
import Select from './Select.vue'
import { api, type Provider, type ProviderPreset } from '../api'
import { probeToCatalog } from '../accountShared'
import { providers, state, toast } from '../store'

const emit = defineEmits<{
  close: []
  created: [p: Provider]
  advanced: []
}>()

// 外部带着指定模板打开时（如接入页卡片），直接跳到配置步骤；
// startMode='custom' 则直接进入自定义配置。
const props = defineProps<{ presetId?: string; startMode?: Mode }>()

// ---------- 流程状态 ----------
type Mode = 'vendor' | 'relay' | 'custom'
type Step = 'mode' | 'pick' | 'config' | 'done'

const step = ref<Step>('mode')
const mode = ref<Mode>('vendor')
const preset = ref<ProviderPreset | null>(null)

const presets = computed<ProviderPreset[]>(() => state.meta?.provider_presets || [])

// ---------- 步骤指示 ----------
const stepIndex = computed(() => ({ mode: 0, pick: 1, config: 2, done: 3 }[step.value]))
const stepLabels = computed(() =>
  mode.value === 'custom'
    ? ['选择方式', '填写接口', '测试入库', '完成']
    : ['选择方式', '选择模板', '配置测试', '完成'],
)

// ---------- 模板分类与搜索 ----------
const subKind = ref<'all' | 'vendor' | 'subscription' | 'local'>('all')
const query = ref('')

function subOf(p: ProviderPreset): string {
  return p.vendor_kind || ''
}

const pickList = computed(() => {
  let list = presets.value
  if (mode.value === 'relay') {
    list = list.filter((p) => subOf(p) === 'relay')
  } else {
    // 预设 API 模板：官方厂商 + 订阅账号 + 本地服务；账号授权类（登录/粘贴凭据）不在本向导。
    list = list.filter((p) => {
      const k = subOf(p)
      if (p.kind === 'autoclaw' || p.kind === 'account') return false
      return k === 'vendor' || k === 'subscription' || k === 'local' || k === ''
    })
    if (subKind.value !== 'all') list = list.filter((p) => subOf(p) === subKind.value)
  }
  const q = query.value.trim().toLowerCase()
  if (q) {
    list = list.filter((p) =>
      [p.name, p.short, p.id, p.credential, p.note].filter(Boolean).join(' ').toLowerCase().includes(q),
    )
  }
  // 可用的排前面，同组内官方厂商优先，再按名称
  return [...list].sort((a, b) => {
    const r = (x: ProviderPreset) => (x.unsupported ? 2 : 0)
    return r(a) - r(b) || a.name.localeCompare(b.name, 'zh-Hans-CN')
  })
})

const subCounts = computed(() => {
  const c = { all: 0, vendor: 0, subscription: 0, local: 0 }
  for (const p of presets.value) {
    if (p.kind === 'autoclaw' || p.kind === 'account') continue
    const k = subOf(p) as keyof typeof c
    if (k in c && k !== 'all') {
      c[k]++
      c.all++
    }
  }
  return c
})

// ---------- 已接入识别 ----------
function hostOf(u: string): string {
  try {
    return new URL(u).host
  } catch {
    return u
  }
}

function channelsOf(p: ProviderPreset): Provider[] {
  const want = hostOf(p.base_url)
  return (providers.value || []).filter((x) => {
    if (x.kind !== p.kind) return false
    const urls = x.base_urls || []
    if (!urls.length) return false
    return urls.some((u) => hostOf(u) === want)
  })
}

function handledOf(p: ProviderPreset): Provider | null {
  return channelsOf(p)[0] || null
}

// ---------- 配置表单 ----------
const form = ref({
  name: '',
  baseUrl: '',
  keys: '',
  kind: 'openai',
  modelsPath: '',
  noVersionPath: false,
})
const KEY_HINT: Record<string, string> = {
  openai: 'OpenAI 兼容',
  anthropic: 'Anthropic 协议',
}

function pick(p: ProviderPreset) {
  if (p.unsupported) {
    toast(`${p.name} 暂不支持：${p.unsupported_reason || '需要请求签名'}`, 'error')
    return
  }
  preset.value = p
  const existing = handledOf(p)
  form.value = {
    name: p.name,
    baseUrl: p.base_url,
    keys: '',
    kind: p.kind,
    modelsPath: p.models_path || '',
    noVersionPath: !!p.no_version_path,
  }
  existingBanner.value = existing
    ? `已存在同入口的渠道「${existing.name}」——保存会替换它的密钥并重新拉取模型。`
    : ''
  step.value = 'config'
}

function pickCustom() {
  preset.value = null
  form.value = { name: '', baseUrl: '', keys: '', kind: 'openai', modelsPath: '', noVersionPath: false }
  existingBanner.value = ''
  step.value = 'config'
}

const existingBanner = ref('')

// ---------- 创建 → 测试 → 入库 ----------
const busy = ref(false)
const testErr = ref('')
const testInfo = ref<{ latency: number; models: number } | null>(null)

interface ImportStat { created: number; skipped: number; failed: number; total: number; updated?: number }
const result = ref<{ provider: Provider; stat: ImportStat | null } | null>(null)
const doneErr = ref('')

function parseKeys(): string[] {
  return form.value.keys.trim().split(/\s+/).filter(Boolean)
}

async function submit() {
  testErr.value = ''
  testInfo.value = null
  const f = form.value
  const keys = parseKeys()
  if (!f.name.trim()) {
    testErr.value = '请填渠道名称'
    return
  }
  if (!preset.value && !f.baseUrl.trim()) {
    testErr.value = '请填入口地址（例如 https://api.example.com/v1）'
    return
  }
  const needKey = preset.value ? !preset.value.no_key && preset.value.vendor_kind !== 'local' : true
  if (!result.value && needKey && !keys.length) {
    testErr.value = '请填 API 密钥（本地免密钥服务可留空）'
    return
  }
  busy.value = true
  try {
    // 已接入的渠道：替换密钥；否则新建。
    const existing = preset.value ? handledOf(preset.value) : null
    const payload: Record<string, unknown> = {
      name: f.name.trim(),
      kind: f.kind,
      base_urls: [f.baseUrl.trim()],
      api_keys: keys,
      models_path: f.modelsPath.trim(),
      no_version_path: f.noVersionPath,
      strategy: 'failover',
      timeout_sec: 0,
      enabled: true,
      headers: preset.value?.headers || {},
      account_channel: preset.value?.account_channel || '',
      remark: preset.value?.note || preset.value?.credential || '',
    }
    if (existing) payload.id = existing.id
    const saved = await api.saveProvider(payload as Parameters<typeof api.saveProvider>[0])
    if (!providers.value.some((x) => x.id === saved.id)) {
      providers.value = [...(providers.value || []), saved]
    }

    // 连通测试（同时探测模型清单）
    const probe = await api.testProvider({ id: saved.id })
    const r0 = probe.results?.[0]
    if (!r0?.ok) {
      testErr.value = r0?.detail || `连通测试失败（HTTP ${r0?.status ?? '—'}）：请核对密钥与入口地址`
      result.value = { provider: saved, stat: null }
      return
    }
    const models = r0.models || []
    testInfo.value = { latency: r0.latency_ms, models: models.length }

    // 探测结果入库：统一进「模型库」作候选，不直接建对外模型。
    const stat = await probeToCatalog(saved.id, models)
    result.value = { provider: saved, stat }
    doneErr.value = ''
    step.value = 'done'
    emit('created', saved)
  } catch (e: any) {
    testErr.value = e.message || '操作失败'
  } finally {
    busy.value = false
  }
}

// 测试失败后：改完配置直接重试（复用已建渠道，不会重复建）。
async function retry() {
  if (!result.value) return
  busy.value = true
  testErr.value = ''
  try {
    const probe = await api.testProvider({ id: result.value.provider.id })
    const r0 = probe.results?.[0]
    if (!r0?.ok) {
      testErr.value = r0?.detail || `连通测试失败（HTTP ${r0?.status ?? '—'}）`
      return
    }
    // 走完整提交（会复用同一渠道并入库）
    await submit()
  } catch (e: any) {
    testErr.value = e.message || '重试失败'
  } finally {
    busy.value = false
  }
}

function reset() {
  step.value = 'mode'
  mode.value = 'vendor'
  preset.value = null
  result.value = null
  testErr.value = ''
  testInfo.value = null
  existingBanner.value = ''
  query.value = ''
  subKind.value = 'all'
}

function openURL(url?: string) {
  if (url) window.open(url, '_blank', 'noopener')
}

// 模板预览：vendor / relay 各取前几个 logo 展示在方式卡片上
const vendorSample = computed(() =>
  presets.value.filter((p) => subOf(p) === 'vendor' && !p.unsupported).slice(0, 8),
)
const relaySample = computed(() =>
  presets.value.filter((p) => subOf(p) === 'relay' && !p.unsupported).slice(0, 8),
)

const modeMeta = computed(() => ({
  vendor: { count: subCounts.value.all, label: '预设 API 模板' },
  relay: { count: presets.value.filter((p) => subOf(p) === 'relay').length, label: '反代 / 中转模板' },
  custom: { count: 0, label: '自己填 API' },
}))

watch(step, (s) => {
  if (s === 'pick' && !pickList.value.length) subKind.value = 'all'
})

watch(
  () => props.presetId,
  (id) => {
    if (!id) return
    const p = presets.value.find((x) => x.id === id)
    if (p) pick(p)
    else toast(`模板「${id}」不存在`, 'error')
  },
  { immediate: true },
)

watch(
  () => props.startMode,
  (m) => {
    if (m === 'custom') pickCustom()
  },
  { immediate: true },
)
</script>

<template>
  <div class="ap-mask" @click.self="emit('close')">
    <div class="ap-panel">
      <!-- 头部 -->
      <div class="ap-head">
        <div class="ap-title">
          <span class="ap-name">新增上游渠道</span>
          <span v-if="preset" class="ap-crumb">
            <PresetLogo :id="preset.id" :icon="preset.icon" :size="16" />
            {{ preset.short || preset.name }}
          </span>
        </div>
        <button class="ap-close" @click="emit('close')">✕</button>
      </div>

      <!-- 步骤指示 -->
      <div class="ap-steps">
        <template v-for="(label, i) in stepLabels" :key="label">
          <span v-if="i" class="ap-step-line" :class="{ on: stepIndex >= i }" />
          <span class="ap-step" :class="{ on: stepIndex === i, past: stepIndex > i }">
            <i>{{ stepIndex > i ? '✓' : i + 1 }}</i>{{ label }}
          </span>
        </template>
      </div>

      <div class="ap-body">
        <!-- ============ 第一步：三选一 ============ -->
        <template v-if="step === 'mode'">
          <div class="ap-modes">
            <button class="ap-mode" @click="mode = 'vendor'; step = 'pick'">
              <div class="ap-mode-head">
                <span class="ap-mode-name">预设 API 模板</span>
                <span class="ap-mode-count">{{ modeMeta.vendor.count }} 个平台</span>
              </div>
              <div class="ap-mode-desc">
                OpenAI、Anthropic、DeepSeek、智谱、Qwen 等官方厂商，以及订阅账号与本地服务。选模板 → 填 Key → 自动建渠道、测试、拉模型入库。
              </div>
              <div class="ap-mode-logos">
                <PresetLogo v-for="p in vendorSample" :key="p.id" :id="p.id" :icon="p.icon" :size="20" />
              </div>
            </button>

            <button class="ap-mode" @click="mode = 'relay'; step = 'pick'">
              <div class="ap-mode-head">
                <span class="ap-mode-name">反代 / 中转模板</span>
                <span class="ap-mode-count">{{ modeMeta.relay.count }} 个平台</span>
              </div>
              <div class="ap-mode-desc">
                OpenRouter、SiliconFlow、Together、AiHubMix、302.AI 等聚合中转：一个 Key 调多家模型。同样自动测试与拉模型入库。
              </div>
              <div class="ap-mode-logos">
                <PresetLogo v-for="p in relaySample" :key="p.id" :id="p.id" :icon="p.icon" :size="20" />
              </div>
            </button>

            <button class="ap-mode" @click="pickCustom">
              <div class="ap-mode-head">
                <span class="ap-mode-name">自己填 API</span>
                <span class="ap-mode-count">自定义</span>
              </div>
              <div class="ap-mode-desc">
                模板里没有的任意端点：填入口地址与密钥，支持 OpenAI 兼容与 Anthropic 协议，同样自动测试并拉取模型入库。
              </div>
              <div class="ap-mode-logos ap-mode-logos-custom">
                <span class="ap-custom-chip">OpenAI 兼容</span>
                <span class="ap-custom-chip">Anthropic 协议</span>
              </div>
            </button>
          </div>

          <div class="ap-foot-note">
            需要登录账号 / 粘贴凭据的平台（逆向客户端、订阅授权）请走
            <RouterLink to="/connect" class="ap-link">「接入上游」的账号授权</RouterLink>；
            多入口 × 多密钥等高级组合可在配置步骤
            <a class="ap-link" @click="emit('advanced')">打开高级表单</a>。
          </div>
        </template>

        <!-- ============ 第二步：选择模板 ============ -->
        <template v-else-if="step === 'pick'">
          <div class="ap-pick-bar">
            <button class="ap-back" @click="step = 'mode'">← 方式</button>
            <input v-model="query" class="input ap-search" placeholder="搜索平台：OpenAI / DeepSeek / OpenRouter / 本地…" />
            <template v-if="mode === 'vendor'">
              <span class="chip" :class="{ active: subKind === 'all' }" @click="subKind = 'all'">全部 {{ subCounts.all }}</span>
              <span class="chip" :class="{ active: subKind === 'vendor' }" @click="subKind = 'vendor'">官方厂商 {{ subCounts.vendor }}</span>
              <span class="chip" :class="{ active: subKind === 'subscription' }" @click="subKind = 'subscription'">订阅账号 {{ subCounts.subscription }}</span>
              <span class="chip" :class="{ active: subKind === 'local' }" @click="subKind = 'local'">本地服务 {{ subCounts.local }}</span>
            </template>
          </div>

          <div class="ap-grid">
            <button
              v-for="p in pickList"
              :key="p.id"
              class="ap-tpl"
              :class="{ off: p.unsupported, handled: !!handledOf(p) }"
              :title="p.unsupported ? p.unsupported_reason : p.credential"
              @click="pick(p)"
            >
              <span class="ap-tpl-logo">
                <PresetLogo :id="p.id" :icon="p.icon" :size="26" />
              </span>
              <span class="ap-tpl-main">
                <span class="ap-tpl-name">{{ p.short || p.name }}</span>
                <span class="ap-tpl-cred">{{ p.credential }}</span>
              </span>
              <span v-if="p.unsupported" class="ap-tag warn">暂不支持</span>
              <span v-else-if="handledOf(p)" class="ap-tag ok">已接入</span>
              <span v-else-if="p.no_key || p.vendor_kind === 'local'" class="ap-tag">免密钥</span>
            </button>
            <div v-if="!pickList.length" class="ap-empty">没有匹配的平台，换个关键词试试</div>
          </div>
        </template>

        <!-- ============ 第三步：配置 + 测试 ============ -->
        <template v-else-if="step === 'config'">
          <div class="ap-back" @click="step = preset ? 'pick' : 'mode'">← 上一步</div>

          <div v-if="existingBanner" class="ap-banner warn">{{ existingBanner }}</div>
          <div v-if="testErr" class="ap-banner err">
            {{ testErr }}
            <button v-if="result" class="btn btn-xs" :disabled="busy" @click="retry">重试</button>
          </div>

          <div class="ap-form">
            <div class="field">
              <label>渠道名称 *</label>
              <input v-model="form.name" class="input" placeholder="例如：DeepSeek 官方" />
            </div>

            <template v-if="!preset">
              <div class="field">
                <label>协议类型</label>
                <Select v-model="form.kind" aria-label="协议类型">
                  <option value="openai">OpenAI 兼容（绝大多数平台）</option>
                  <option value="anthropic">Anthropic 协议（Claude Messages）</option>
                </Select>
              </div>
            </template>

            <div class="field">
              <label>入口地址{{ preset ? '（模板默认，可改）' : ' *' }}</label>
              <input v-model="form.baseUrl" class="input code" placeholder="https://api.example.com/v1" @keyup.enter="submit" />
              <div v-if="preset?.anthropic_url" class="hint">
                该厂商同时支持 Claude 协议（<span class="mono">{{ preset.anthropic_url }}</span>），同一密钥两端可用。
              </div>
            </div>

            <div class="field">
              <label>API 密钥{{ preset?.no_key || preset?.vendor_kind === 'local' ? '（本地免密钥服务可留空）' : ' *' }}</label>
              <textarea
                v-model="form.keys"
                class="input code"
                rows="3"
                :placeholder="preset?.credential || 'sk-...（可粘贴多个，空格分隔）'"
                autocomplete="off"
              />
              <div class="hint">密钥只存服务端，不会下发前端；可粘贴多个实现同渠道负载。</div>
            </div>

            <div v-if="!preset" class="field">
              <label>模型目录路径（可选）</label>
              <input v-model="form.modelsPath" class="input code" placeholder="留空按协议默认 /models" />
            </div>
          </div>

          <div class="ap-actions">
            <button class="btn btn-ghost" :disabled="busy" @click="step = preset ? 'pick' : 'mode'">上一步</button>
            <button v-if="preset && preset.website" class="btn btn-ghost" @click="openURL(preset.website)">官网 ↗</button>
            <button v-if="preset?.signup_url" class="btn btn-ghost" @click="openURL(preset.signup_url)">申请 Key ↗</button>
            <span class="ap-spacer" />
            <a class="ap-link" @click="emit('advanced')">高级表单（多入口×多密钥）</a>
            <button class="btn btn-primary" :disabled="busy" @click="submit">
              {{ busy ? '创建并测试中…' : result ? '重新测试并入库' : '创建渠道并测试' }}
            </button>
          </div>
        </template>

        <!-- ============ 第四步：完成 ============ -->
        <template v-else-if="step === 'done' && result">
          <div v-if="testErr" class="ap-banner err">
            {{ testErr }}
            <button class="btn btn-xs" :disabled="busy" @click="retry">重试</button>
          </div>
          <div v-else class="ap-done">
            <div class="ap-done-icon">✓</div>
            <div class="ap-done-title">
              {{ result.provider.name }} 已就绪
            </div>
            <div v-if="result.stat" class="ap-done-stat">
              连通测试通过<span v-if="testInfo">（{{ testInfo.latency }}ms · 探测到 {{ testInfo.models }} 个模型）</span>
              ，模型库：新增 {{ result.stat.created }} · 更新 {{ result.stat.updated || 0 }}<span v-if="result.stat.failed"> · 失败 {{ result.stat.failed }}</span>
            </div>
            <div v-else class="ap-done-stat">渠道已创建，{{ busy ? '正在测试与拉取模型…' : '尚未拉取模型' }}</div>
            <div class="ap-done-tip">模型先进「模型库」作候选，不会直接对外开放；到「模型」页用快速建模引用后，客户端才能按名调用。</div>
            <div class="ap-done-actions">
              <RouterLink class="btn btn-primary btn-sm" to="/catalog" @click="emit('close')">去模型库查看</RouterLink>
              <RouterLink class="btn btn-sm" to="/models" @click="emit('close')">去模型页建模</RouterLink>
              <button class="btn btn-sm btn-ghost" @click="reset">再接一个</button>
              <button class="btn btn-sm btn-ghost" @click="emit('close')">完成</button>
            </div>
          </div>
        </template>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ap-mask {
  position: fixed;
  inset: 0;
  z-index: 90;
  background: rgba(2, 6, 16, 0.62);
  backdrop-filter: blur(4px);
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: 6vh 16px 16px;
  overflow-y: auto;
  animation: apMaskIn var(--dur-slow, 0.24s) var(--ease, ease-out);
}
.ap-panel {
  width: 780px;
  max-width: 100%;
  max-height: 86vh;
  display: flex;
  flex-direction: column;
  background: var(--panel-solid-b, rgba(12, 15, 23, .8));
  backdrop-filter: var(--frost-blur-strong);
  -webkit-backdrop-filter: var(--frost-blur-strong);
  border: 1px solid var(--border-strong);
  border-radius: var(--r-lg);
  box-shadow: var(--shadow), var(--top-sheen);
  overflow: hidden;
  animation: apPanelIn var(--dur-slow, 0.24s) var(--ease-out, ease-out);
}
@keyframes apMaskIn { from { opacity: 0; } }
@keyframes apPanelIn {
  from { opacity: 0; transform: translateY(10px) scale(.985); }
}
@media (prefers-reduced-motion: reduce) {
  .ap-mask, .ap-panel { animation: none; }
}
.ap-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 16px 20px 12px;
}
.ap-title {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.ap-name {
  font-size: 15px;
  font-weight: 700;
}
.ap-crumb {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-dim);
  padding: 3px 9px;
  border: 1px solid var(--hairline);
  border-radius: 999px;
  white-space: nowrap;
}
.ap-close {
  appearance: none;
  background: transparent;
  border: none;
  color: var(--text-mute);
  font-size: 15px;
  cursor: pointer;
  padding: 6px 9px;
  border-radius: 8px;
}
.ap-close:hover { color: var(--text); background: var(--surface-2); }

.ap-steps {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 0 20px 14px;
}
.ap-step {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-mute);
  white-space: nowrap;
}
.ap-step i {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  font-style: normal;
  font-size: 11px;
  border: 1px solid var(--border);
}
.ap-step.on { color: var(--text); font-weight: 600; }
.ap-step.on i { border-color: var(--accent); background: color-mix(in srgb, var(--accent) 18%, transparent); color: var(--accent-text); }
.ap-step.past { color: var(--text-dim); }
.ap-step.past i { border-color: var(--ok); color: var(--ok); }
.ap-step-line { flex: 1; height: 1px; background: var(--hairline); }
.ap-step-line.on { background: var(--border-strong); }

.ap-body { padding: 4px 20px 20px; overflow-y: auto; }

/* ---- 第一步：方式卡片 ---- */
.ap-modes {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 12px;
}
.ap-mode {
  appearance: none;
  text-align: left;
  font-family: inherit;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 16px;
  border: 1px solid var(--border);
  border-radius: var(--r);
  background: var(--surface-2);
  color: var(--text);
  cursor: pointer;
  transition: border-color .14s, background .14s, transform .12s;
}
.ap-mode:hover {
  border-color: var(--accent);
  background: color-mix(in srgb, var(--accent) 6%, var(--surface-2));
  transform: translateY(-1px);
}
.ap-mode-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
}
.ap-mode-name { font-size: 15px; font-weight: 600; }
.ap-mode-count { font-size: 11px; color: var(--text-mute); white-space: nowrap; }
.ap-mode-desc {
  font-size: 13px;
  line-height: 1.65;
  color: var(--text-dim);
}
.ap-mode-logos {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  min-height: 20px;
  margin-top: auto;
}
.ap-mode-logos-custom { gap: 6px; }
.ap-custom-chip {
  font-size: 11px;
  color: var(--text-dim);
  border: 1px solid var(--border);
  border-radius: 6px;
  padding: 2px 8px;
}
.ap-foot-note {
  margin-top: 14px;
  font-size: 13px;
  line-height: 1.7;
  color: var(--text-mute);
  padding-top: 12px;
  border-top: 1px solid var(--hairline);
}
.ap-link {
  color: var(--accent-text);
  cursor: pointer;
  text-decoration: none;
}
.ap-link:hover { text-decoration: underline; }

/* ---- 第二步：模板选择 ---- */
.ap-pick-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 16px;
}
.ap-back {
  appearance: none;
  background: transparent;
  border: 1px solid var(--hairline);
  border-radius: 8px;
  color: var(--text-dim);
  font-family: inherit;
  font-size: 13px;
  padding: 6px 10px;
  cursor: pointer;
  flex: none;
  margin-bottom: 8px;
}
.ap-back:hover { color: var(--text); border-color: var(--border); }
.ap-pick-bar .ap-back { margin-bottom: 0; }
.ap-search { flex: 1; min-width: 200px; }
.ap-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(230px, 1fr));
  gap: 8px;
}
.ap-tpl {
  appearance: none;
  font-family: inherit;
  display: flex;
  align-items: center;
  gap: 10px;
  text-align: left;
  padding: 10px 12px;
  border: 1px solid var(--hairline);
  border-radius: var(--r-sm);
  background: var(--surface-2);
  color: var(--text);
  cursor: pointer;
  transition: border-color .12s, background .12s;
  min-width: 0;
}
.ap-tpl:hover { border-color: var(--accent); background: color-mix(in srgb, var(--accent) 6%, var(--surface-2)); }
.ap-tpl.off { opacity: 0.55; }
.ap-tpl.handled { border-color: color-mix(in srgb, var(--ok) 35%, var(--hairline)); }
.ap-tpl-logo { flex: none; display: flex; }
.ap-tpl-main {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1;
}
.ap-tpl-name { font-size: 13px; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.ap-tpl-cred {
  font-size: 11px;
  color: var(--text-mute);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ap-tag {
  flex: none;
  font-size: 11px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border);
  color: var(--text-mute);
  white-space: nowrap;
}
.ap-tag.ok {
  color: var(--ok);
  border-color: color-mix(in srgb, var(--ok) 45%, transparent);
  background: color-mix(in srgb, var(--ok) 12%, transparent);
}
.ap-tag.warn {
  color: var(--warn);
  border-color: color-mix(in srgb, var(--warn) 45%, transparent);
  background: color-mix(in srgb, var(--warn) 12%, transparent);
}
.ap-empty {
  grid-column: 1 / -1;
  text-align: center;
  color: var(--text-mute);
  font-size: 13px;
  padding: 28px 0;
}

/* ---- 第三步：配置 ---- */
.ap-banner {
  font-size: 13px;
  line-height: 1.6;
  border-radius: 8px;
  padding: 9px 12px;
  margin-bottom: 12px;
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.ap-banner.warn {
  color: var(--warn);
  background: color-mix(in srgb, var(--warn) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--warn) 28%, transparent);
}
.ap-banner.err {
  color: var(--danger);
  background: color-mix(in srgb, var(--danger) 9%, transparent);
  border: 1px solid color-mix(in srgb, var(--danger) 30%, transparent);
}
.ap-form { display: flex; flex-direction: column; gap: 2px; }
.ap-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-top: 16px;
  flex-wrap: wrap;
}
.ap-spacer { flex: 1; }
.btn-xs { padding: 3px 9px; font-size: 13px; border-radius: 6px; }

/* ---- 第四步：完成 ---- */
.ap-done { text-align: center; padding: 26px 12px 10px; }
.ap-done-icon {
  width: 46px;
  height: 46px;
  margin: 0 auto 12px;
  border-radius: 50%;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 28px;
  color: var(--ok);
  background: color-mix(in srgb, var(--ok) 14%, transparent);
  border: 1px solid color-mix(in srgb, var(--ok) 40%, transparent);
}
.ap-done-title { font-size: 15px; font-weight: 700; margin-bottom: 6px; }
.ap-done-stat { font-size: 13px; color: var(--text-dim); margin-bottom: 6px; }
.ap-done-tip { font-size: 13px; color: var(--text-mute); margin-bottom: 16px; }
.ap-done-actions { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; }

@media (max-width: 720px) {
  .ap-modes { grid-template-columns: 1fr; }
  .ap-mask { padding: 3vh 10px 10px; }
}
</style>
