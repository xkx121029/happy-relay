<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import Modal from '../components/Modal.vue'
import NavIcon from '../components/NavIcon.vue'
import { api, type RelayProxy } from '../api'
import { confirmDialog, toast } from '../store'
import { copyText } from '../utils'

const list = ref<RelayProxy[]>([])
const loading = ref(true)
const editing = ref(false)
const saving = ref(false)
// 新建成功后的回显（代理 URL + 明文访问密钥，仅展示一次）。
const created = ref<{ proxy_url: string; access_key: string } | null>(null)

function blank() {
  return {
    id: 0 as number,
    name: '',
    target_base: '',
    api_key: '',
    enabled: true,
    remark: '',
  }
}
const form = reactive(blank())

// 当前域名下可直接拼出代理 URL（示例用，实际以前端所在 origin 为准）。
function proxyUrlOf(p: RelayProxy) {
  return location.origin + '/p/' + p.slug
}

async function load() {
  loading.value = true
  try {
    list.value = await api.listProxies()
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}
onMounted(load)

function openCreate() {
  Object.assign(form, blank())
  created.value = null
  editing.value = true
}

function openEdit(p: RelayProxy) {
  Object.assign(form, {
    id: p.id,
    name: p.name,
    target_base: p.target_base,
    api_key: '',
    enabled: p.enabled,
    remark: p.remark,
  })
  created.value = null
  editing.value = true
}

async function save() {
  if (!form.name.trim()) {
    toast('请填写代理名称', 'error')
    return
  }
  if (!/^https?:\/\//.test(form.target_base.trim())) {
    toast('目标地址必须以 http:// 或 https:// 开头', 'error')
    return
  }
  saving.value = true
  try {
    const saved = await api.saveProxy({
      id: form.id || undefined,
      name: form.name.trim(),
      target_base: form.target_base.trim().replace(/\/+$/, ''),
      api_key: form.api_key,
      enabled: form.enabled,
      remark: form.remark.trim(),
    })
    if (!form.id && saved.proxy_url && saved.access_key) {
      // 新建：展示一次代理 URL 与访问密钥，方便直接复制集成。
      created.value = { proxy_url: saved.proxy_url, access_key: saved.access_key }
    } else {
      toast('已保存')
      editing.value = false
      await load()
    }
  } catch (e: any) {
    toast(e.message || '保存失败', 'error')
  } finally {
    saving.value = false
  }
}

// 关闭弹窗：若是编辑或已复制完成，直接关闭并刷新；新建回显态先关闭回显。
function closeModal() {
  if (created.value) {
    editing.value = false
    created.value = null
    load()
    return
  }
  editing.value = false
}

async function remove(p: RelayProxy) {
  const ok = await confirmDialog({
    title: '删除代理',
    message: `确定删除代理「${p.name}」？该 /p/${p.slug} 端点将立即失效，依赖它的渠道会断流。`,
    confirmText: '删除',
  })
  if (!ok) return
  try {
    await api.deleteProxy(p.id)
    toast('已删除')
    await load()
  } catch (e: any) {
    toast(e.message || '删除失败', 'error')
  }
}

async function resetKey(p: RelayProxy) {
  const ok = await confirmDialog({
    title: '重置访问密钥',
    message: `确定重置「${p.name}」的访问密钥？旧密钥立即失效，需同步更新依赖它的渠道 Headers。`,
    confirmText: '重置',
  })
  if (!ok) return
  try {
    const r = await api.resetProxyKey(p.id)
    await copyText(r.access_key)
    toast('已重置，新密钥已复制到剪贴板', 'success')
    await load()
  } catch (e: any) {
    toast(e.message || '重置失败', 'error')
  }
}

async function copy(v: string, msg = '已复制') {
  const ok = await copyText(v)
  toast(ok ? msg : '复制失败', ok ? 'success' : 'error')
}
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>前向代理</h2>
        <p>
          把上游地址内嵌进中继的 <code>/p/</code> 路由，让中继替渠道去打目标——
          适合中继所在网络比客户端更通的场景。每条代理有独立访问密钥，且只转发到已登记的上游（防 SSRF）。
        </p>
      </div>
      <div class="row">
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-primary btn-sm" @click="openCreate">新建代理</button>
      </div>
    </div>

    <div v-if="loading" class="table-wrap">
      <table class="table">
        <tbody>
          <tr v-for="i in 3" :key="i">
            <td v-for="j in 6" :key="j"><div class="skeleton" /></td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else-if="list.length" class="table-wrap">
      <table class="table">
        <thead>
          <tr>
            <th>名称</th>
            <th>目标地址</th>
            <th>短链 slug</th>
            <th>状态</th>
            <th>访问密钥</th>
            <th style="text-align: right">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="p in list" :key="p.id">
            <td>
              <div style="font-weight: 600">{{ p.name }}</div>
              <div v-if="p.remark" class="muted" style="font-size: 11px">{{ p.remark }}</div>
            </td>
            <td>
              <div class="row" style="gap: 6px">
                <span class="mono dim">{{ p.target_base }}</span>
                <button class="btn btn-sm btn-ghost" @click="copy(proxyUrlOf(p), '代理 URL 已复制')">复制 URL</button>
              </div>
            </td>
            <td><code class="mono">{{ p.slug }}</code></td>
            <td>
              <span class="badge" :class="p.enabled ? 'ok' : ''">
                <span class="dot" />
                {{ p.enabled ? '启用' : '停用' }}
              </span>
            </td>
            <td>
              <span class="mono dim">{{ p.access_key_mask || '—' }}</span>
              <span v-if="p.api_key_mask" class="muted" style="font-size: 11px; margin-left: 6px">
                · 含上游密钥 {{ p.api_key_mask }}
              </span>
            </td>
            <td>
              <div class="row" style="justify-content: flex-end; gap: 4px">
                <button class="btn btn-sm btn-ghost" @click="openEdit(p)">编辑</button>
                <button class="btn btn-sm btn-ghost" @click="resetKey(p)">重置密钥</button>
                <button class="btn btn-sm btn-ghost" style="color: var(--danger)" @click="remove(p)">删除</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else class="card empty">
      <div class="empty-icon"><NavIcon name="link" /></div>
      <div class="big">还没有代理</div>
      <div>新建一条后，把生成的代理 URL 填进渠道的 base_url，并在渠道 Headers 里带上 X-Proxy-Key 即可。</div>
      <div class="empty-cta">
        <button class="btn btn-primary btn-sm" @click="openCreate">新建第一条代理</button>
      </div>
    </div>

    <div class="card" style="margin-top: 16px">
      <div class="card-title">怎么用</div>
      <ol style="margin: 8px 0 0 18px; line-height: 1.9">
        <li>新建代理，填好<strong>目标地址</strong>（上游源站，例如 <code>https://api.openai.com</code>，<b>不要</b>带 <code>/v1</code>，引擎会自动补）。</li>
        <li>
          在渠道里把 <code>base_url</code> 设为生成的代理 URL（形如
          <code>https://你的中继域名/p/&lt;slug&gt;</code>），并在渠道的 <strong>Headers</strong> 里加一行
          <code>X-Proxy-Key: &lt;访问密钥&gt;</code>。
        </li>
        <li>
          渠道自己的 <code>api_keys</code>（上游真实密钥）会原样透传给上游；如果想把上游密钥收口在代理里，可在代理条目填
          <code>api_key</code>，转发时会自动注入为 Bearer（此时渠道密钥可留空）。
        </li>
        <li>
          也支持<strong>原样转发</strong>形态：<code>base_url = https://你的中继域名/p/https://api.openai.com/v1</code>，
          该目标主机必须命中某条已启用代理（SSRF 白名单），密钥同样走 <code>X-Proxy-Key</code> 头。
        </li>
      </ol>
      <div class="hint" style="margin-top: 8px">
        访问密钥请勿通过 <code>?k=</code> 塞进 base_url——引擎拼 URL 时会把它破坏；请务必用 <code>X-Proxy-Key</code> 请求头。手动 curl 测试可直接用 <code>?k=</code>。
      </div>
    </div>

    <Modal
      v-if="editing"
      :title="form.id ? '编辑代理' : '新建代理'"
      :subtitle="form.id ? '' : '保存后会自动生成访问密钥与代理 URL。'"
      submit-on-enter
      :busy="saving"
      @submit="save"
      @close="closeModal"
    >
      <!-- 新建成功：回显一次代理 URL 与访问密钥 -->
      <div v-if="created" class="result-box">
        <div class="ok-line">✅ 代理已创建，以下信息仅展示一次，请妥善保存：</div>
        <div class="field">
          <label>代理 URL（填进渠道 base_url）</label>
          <div class="row" style="gap: 6px">
            <input class="input mono" :value="created.proxy_url" readonly />
            <button class="btn btn-sm" @click="copy(created.proxy_url, '代理 URL 已复制')">复制</button>
          </div>
        </div>
        <div class="field">
          <label>访问密钥（填进渠道 Headers 的 X-Proxy-Key）</label>
          <div class="row" style="gap: 6px">
            <input class="input mono" :value="created.access_key" readonly />
            <button class="btn btn-sm" @click="copy(created.access_key, '访问密钥已复制')">复制</button>
          </div>
        </div>
        <div class="hint">别忘了在渠道 Headers 里加 <code>X-Proxy-Key: {{ created.access_key }}</code>。</div>
      </div>

      <template v-else>
        <div class="field">
          <label>名称</label>
          <input v-model="form.name" class="input" placeholder="例如：OpenAI 转发" />
        </div>
        <div class="field">
          <label>目标地址（上游源站，不含版本段）</label>
          <input v-model="form.target_base" class="input mono" placeholder="https://api.openai.com" />
          <div class="hint">填到域名即可，引擎会自动补 /v1；智谱填 https://open.bigmodel.cn/api/paas/v4 这类带版本段的也照填。</div>
        </div>
        <div class="field">
          <label>上游密钥（可选）</label>
          <input v-model="form.api_key" class="input mono" placeholder="留空=不注入，由渠道密钥透传" />
          <div class="hint">填了会在转发时注入为 Authorization: Bearer；留空则把渠道自己的 api_keys 透传给上游。</div>
        </div>
        <div class="field">
          <label>备注</label>
          <input v-model="form.remark" class="input" placeholder="用途说明" />
        </div>
        <label class="switch">
          <input v-model="form.enabled" type="checkbox" />
          <span class="track" />
          <span>启用该代理</span>
        </label>
      </template>

      <template #footer>
        <button class="btn" @click="closeModal">取消</button>
        <button v-if="!created" class="btn btn-primary" :disabled="saving" @click="save">
          {{ saving ? '保存中…' : '保存' }}
        </button>
        <button v-else class="btn btn-primary" @click="closeModal">完成</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.result-box {
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 10px;
  padding: 14px;
}
.ok-line {
  font-weight: 600;
  margin-bottom: 10px;
}
</style>
