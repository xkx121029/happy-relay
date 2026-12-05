<script setup lang="ts">
import { computed, ref } from 'vue'
import Modal from './Modal.vue'
import { api, type ModelPreset, type ProbeResult } from '../api'
import { providers, toast } from '../store'
import { kindLabel } from '../utils'

// 一键配置：填密钥 → 自动建/更新渠道 → 连通测试 → 模型入库。
// 不再拆成三步手动点，失败可原地改密钥重试。
const props = defineProps<{
  group: {
    name: string
    kind: string
    baseURL: string
    signupURL: string
    note: string
    /** 开通该平台是否需要实名认证 */
    realname: boolean
    items: ModelPreset[]
  }
}>()
const emit = defineEmits<{ (e: 'close'): void; (e: 'saved'): void }>()

const apiKey = ref('')
const busy = ref(false)
const stage = ref('')
const err = ref('')
const probe = ref<ProbeResult | null>(null)
const done = ref(false)
const showModels = ref(false)
const created = ref<string[]>([])
const existed = ref<string[]>([])
const failed = ref<string[]>([])
// 默认全选：走向导的用户就是想把这个平台的模型都加上。
const chosen = ref<Record<string, boolean>>(Object.fromEntries(props.group.items.map((i) => [i.id, true])))

const existing = computed(() => providers.value.find((p) => p.name === props.group.name))
const hasKey = computed(() => !!existing.value?.api_keys?.length)
const noVersion = computed(() => props.group.items.some((i) => (i as any).no_version_path))
const chosenItems = computed(() => props.group.items.filter((i) => chosen.value[i.id]))

async function run() {
  const key = apiKey.value.trim()
  if (!key && !hasKey.value) {
    toast('请先粘贴 API 密钥', 'error')
    return
  }
  if (!chosenItems.value.length) {
    toast('请至少勾选一个模型', 'error')
    return
  }
  busy.value = true
  err.value = ''
  probe.value = null
  done.value = false
  created.value = []
  existed.value = []
  failed.value = []
  try {
    // 1) 建渠道（同名则更新）。更新时把旧密钥原样带回，避免被后端清掉。
    stage.value = '正在创建渠道…'
    const keys = key ? [key] : existing.value!.api_keys
    const ex = existing.value
    const payload: any = ex
      ? { ...ex, api_keys: keys }
      : {
          name: props.group.name,
          kind: props.group.kind,
          base_urls: props.group.baseURL ? [props.group.baseURL] : [],
          api_keys: keys,
          headers: {},
          strategy: 'failover',
          timeout_sec: 0,
          enabled: true,
          remark: '由一键配置创建',
        }
    if (noVersion.value) payload.no_version_path = true
    const saved = await api.saveProvider(payload)
    const idx = providers.value.findIndex((p) => p.id === saved.id)
    if (idx >= 0) providers.value[idx] = saved
    else providers.value.push(saved)

    // 2) 连通测试：按渠道 ID 走，后端用刚保存的密钥与入口探测。
    stage.value = '正在测试连通…'
    const t = await api.testProvider({ id: saved.id })
    probe.value = t.results?.[0] || null
    if (!probe.value?.ok) {
      err.value = `${probe.value?.detail || '连通测试失败'}。常见原因：密钥错误、实名认证未完成、网络无法直连。改好密钥再点一次即可。`
      return
    }

    // 3) 导入所选模型。
    stage.value = '正在导入模型…'
    for (const p of chosenItems.value) {
      try {
        const r = await api.createModelFromPreset({ preset_id: p.id, provider_id: saved.id, name: p.name })
        if ((r as any).existed) existed.value.push(p.name)
        else created.value.push(p.name)
      } catch {
        failed.value.push(p.name)
      }
    }
    done.value = true
    emit('saved')
  } catch (e: any) {
    err.value = e.message || '配置失败'
  } finally {
    busy.value = false
    stage.value = ''
  }
}
</script>

<template>
  <Modal :title="`一键接入「${group.name}」`" wide @close="emit('close')">
    <div class="hint pz-lead">填一次密钥，点一次按钮，自动完成创建渠道、连通测试、模型入库。已有密钥的渠道可留空沿用。</div>

    <div class="field">
      <label>API 密钥{{ hasKey ? '（已有密钥，留空则沿用）' : ' *' }}</label>
      <input
        v-model="apiKey"
        class="input code"
        type="password"
        autocomplete="off"
        :placeholder="hasKey ? '留空沿用现有密钥，粘贴则覆盖' : 'sk-...'"
        @keyup.enter="run"
      />
      <div class="row pz-key-row">
        <a v-if="group.signupURL" class="btn btn-sm" :href="group.signupURL" target="_blank" rel="noreferrer">
          没有密钥？去申请 ↗
        </a>
        <span class="badge" :class="group.realname ? 'warn' : 'ok'">
          {{ group.realname ? '需实名认证' : '无需实名' }}
        </span>
        <span v-if="group.baseURL" class="mono muted pz-url">{{ group.baseURL }}</span>
      </div>
      <div v-if="group.note" class="hint">{{ group.note }}</div>
      <div class="hint">密钥只保存在你自己的中转站数据库，不会上传到第三方。</div>
    </div>

    <details class="pz-models">
      <summary>
        模型范围：默认全选 {{ group.items.length }} 个 · 点击调整
        <span v-if="chosenItems.length !== group.items.length" class="badge brand">已选 {{ chosenItems.length }}</span>
      </summary>
      <div class="pz-model-list">
        <label v-for="p in group.items" :key="p.id" class="pz-model">
          <input v-model="chosen[p.id]" type="checkbox" />
          <span class="mono">{{ p.name }}</span>
          <span class="muted">{{ p.description }}</span>
        </label>
      </div>
    </details>

    <div v-if="busy" class="hint pz-progress">{{ stage }}</div>
    <div v-if="err" class="pz-err">{{ err }}</div>
    <div v-if="done" class="hint notice-inline">
      <template v-if="created.length">已新增 {{ created.length }} 个模型。</template>
      <template v-if="existed.length"> {{ existed.length }} 个已存在（跳过）。</template>
      <template v-if="failed.length">
        <span style="color: var(--danger)">{{ failed.length }} 个失败：{{ failed.join('、') }}</span>
      </template>
      全部就绪，现在就可以在「调试台」里试一发。
    </div>

    <template #footer>
      <button class="btn" @click="emit('close')">关闭</button>
      <button class="btn btn-primary" :class="{ 'is-loading': busy }" :disabled="busy" @click="run">
        {{ busy ? stage : done ? '重新配置' : '一键配置' }}
      </button>
    </template>
  </Modal>
</template>

<style scoped>
.pz-lead { margin-bottom: 14px; }
.pz-key-row { gap: 10px; margin-top: 9px; flex-wrap: wrap; align-items: center; }
.pz-url { font-size: 11px; }
.pz-models {
  border: 1px solid var(--border);
  border-radius: var(--r);
  padding: 10px 12px;
  margin-top: 4px;
}
.pz-models summary { cursor: pointer; font-size: 13px; color: var(--text-sub); user-select: none; }
.pz-models summary:hover { color: var(--brand); }
.pz-model-list { margin-top: 10px; max-height: 190px; overflow: auto; display: grid; gap: 7px; }
.pz-model { display: flex; align-items: center; gap: 9px; font-size: 13px; cursor: pointer; }
.pz-model .mono { flex: 0 0 auto; }
.pz-model .muted { flex: 1; min-width: 0; font-size: 11px; }
.pz-progress { display: flex; align-items: center; gap: 8px; margin-top: 12px; }
.pz-err {
  margin-top: 12px;
  padding: 9px 12px;
  border: 1px solid var(--danger);
  border-radius: var(--r);
  color: var(--danger);
  font-size: 13px;
  line-height: 1.6;
}
</style>
