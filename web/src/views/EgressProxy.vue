<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import Modal from '../components/Modal.vue'
import NavIcon from '../components/NavIcon.vue'
import { api, type WbProxyEntry, type WbProxyProbeResult } from '../api'
import { confirmDialog, toast } from '../store'
import { copyText } from '../utils'

const list = ref<WbProxyEntry[]>([])
const available = ref(0)
const loading = ref(true)
const probingAll = ref(false)
const probingId = ref<number | null>(null)
// 最近一次探活结果，按 id 缓存，方便在行内展示延迟/错误。
const lastProbe = reactive<Record<number, WbProxyProbeResult>>({})

const showAdd = ref(false)
const adding = ref(false)
const specText = ref('')
const label = ref('')
const addResult = ref<{ added: number; duplicated: number; rejected: string[] } | null>(null)

async function load() {
  loading.value = true
  try {
    const r = await api.wbProxyPool()
    list.value = r.proxies
    available.value = r.available
  } catch (e: any) {
    toast(e.message || '加载失败', 'error')
  } finally {
    loading.value = false
  }
}
onMounted(load)

function openAdd() {
  specText.value = ''
  label.value = ''
  addResult.value = null
  showAdd.value = true
}

async function submitAdd() {
  const specs = specText.value.trim()
  if (!specs) {
    toast('请至少填写一条代理地址', 'error')
    return
  }
  adding.value = true
  try {
    const r = await api.wbProxyPoolAdd(specs, label.value.trim() || undefined)
    addResult.value = { added: r.added, duplicated: r.duplicated, rejected: r.rejected }
    if (r.added > 0 || r.duplicated > 0) {
      toast(`已加入 ${r.added} 条，已存在 ${r.duplicated} 条`, 'success')
      await load()
    }
  } catch (e: any) {
    toast(e.message || '添加失败', 'error')
  } finally {
    adding.value = false
  }
}

function closeAdd() {
  showAdd.value = false
  addResult.value = null
}

async function doProbe(id: number) {
  probingId.value = id
  try {
    const r = await api.wbProxyPoolProbe(id)
    for (const p of r.results) lastProbe[p.id] = p
    await load()
    const ok = r.results.filter((p) => p.ok).length
    toast(`探测完成：${ok}/${r.results.length} 条通`, ok === r.results.length ? 'success' : 'info')
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    probingId.value = null
  }
}

async function probeAll() {
  probingAll.value = true
  try {
    const r = await api.wbProxyPoolProbe(0)
    for (const p of r.results) lastProbe[p.id] = p
    await load()
    const ok = r.results.filter((p) => p.ok).length
    toast(`探测完成：${ok}/${r.results.length} 条通`, ok === r.results.length ? 'success' : 'info')
  } catch (e: any) {
    toast(e.message || '探测失败', 'error')
  } finally {
    probingAll.value = false
  }
}

async function toggle(p: WbProxyEntry) {
  try {
    await api.wbProxyPoolToggle(p.id, !p.enabled)
    p.enabled = !p.enabled
    toast(p.enabled ? '已启用' : '已停用')
    await load()
  } catch (e: any) {
    toast(e.message || '操作失败', 'error')
  }
}

async function remove(p: WbProxyEntry) {
  const ok = await confirmDialog({
    title: '删除出口代理',
    message: `确定从池子里删除「${p.label || p.spec}」？占用它的账号会在巡检时迁到别的出口（没有备胎则保持现状）。`,
    confirmText: '删除',
  })
  if (!ok) return
  try {
    await api.wbProxyPoolDelete(p.id)
    toast('已删除')
    await load()
  } catch (e: any) {
    toast(e.message || '删除失败', 'error')
  }
}

async function copy(v: string, msg = '已复制') {
  const ok = await copyText(v)
  toast(ok ? msg : '复制失败', ok ? 'success' : 'error')
}

function fmtTime(t?: string) {
  if (!t) return '—'
  const d = new Date(t)
  if (isNaN(d.getTime())) return t
  return d.toLocaleString('zh-CN', { hour12: false })
}

function quarantineLeft(t?: string) {
  if (!t) return ''
  const d = new Date(t).getTime() - Date.now()
  if (d <= 0) return ''
  const m = Math.ceil(d / 60000)
  return m > 0 ? `隔离中（约剩 ${m} 分钟）` : '隔离中'
}
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h2>出口代理</h2>
        <p>
          出口代理<strong>池</strong>：把 WorkBuddy 账号的出网 IP 集中管理，系统自动挑「健康且占用最少」的代理分配，
          并定期探活、故障隔离、自动迁移。当前可用 <strong>{{ available }}</strong> 条。
        </p>
      </div>
      <div class="row">
        <button class="btn btn-sm" :disabled="loading || probingAll" @click="probeAll">
          {{ probingAll ? '探测中…' : '探测全部' }}
        </button>
        <button class="btn btn-sm" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-primary btn-sm" @click="openAdd">添加代理</button>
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
            <th>标签</th>
            <th>代理地址</th>
            <th>状态</th>
            <th style="text-align: center">占用</th>
            <th>健康</th>
            <th style="text-align: right">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="p in list" :key="p.id">
            <td>
              <div style="font-weight: 600">{{ p.label || '—' }}</div>
              <div class="muted" style="font-size: 11px">#{{ p.id }}</div>
            </td>
            <td>
              <div class="row" style="gap: 6px">
                <span class="mono dim">{{ p.spec }}</span>
                <button class="btn btn-sm btn-ghost" @click="copy(p.spec, '代理地址已复制')">复制</button>
              </div>
            </td>
            <td>
              <span class="badge" :class="p.enabled ? 'ok' : ''">
                <span class="dot" />
                {{ p.enabled ? '启用' : '停用' }}
              </span>
            </td>
            <td style="text-align: center">
              <span class="mono">{{ p.assigned }}</span>
            </td>
            <td>
              <div class="row" style="gap: 6px; flex-wrap: wrap">
                <span class="badge" :class="p.ok ? 'ok' : 'bad'" v-if="p.enabled">
                  <span class="dot" />
                  {{ p.ok ? '通' : '不通' }}
                </span>
                <span v-if="p.fail_streak > 0" class="muted" style="font-size: 11px">连续失败 {{ p.fail_streak }}</span>
                <span v-if="quarantineLeft(p.quarantine_to)" class="muted" style="font-size: 11px; color: var(--warn, #b8860b)">
                  {{ quarantineLeft(p.quarantine_to) }}
                </span>
              </div>
              <div v-if="lastProbe[p.id]" class="muted" style="font-size: 11px; margin-top: 2px">
                {{ lastProbe[p.id].ok ? '延迟 ' + lastProbe[p.id].latency_ms + 'ms' : '错误：' + (lastProbe[p.id].error || '未知') }}
              </div>
              <div class="muted" style="font-size: 11px; margin-top: 2px">上次通：{{ fmtTime(p.last_ok_at) }}</div>
            </td>
            <td>
              <div class="row" style="justify-content: flex-end; gap: 4px">
                <button class="btn btn-sm btn-ghost" :disabled="probingId === p.id" @click="doProbe(p.id)">
                  {{ probingId === p.id ? '探测中…' : '探测' }}
                </button>
                <button class="btn btn-sm btn-ghost" @click="toggle(p)">{{ p.enabled ? '停用' : '启用' }}</button>
                <button class="btn btn-sm btn-ghost" style="color: var(--danger)" @click="remove(p)">删除</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-else class="card empty">
      <div class="empty-icon"><NavIcon name="globe" /></div>
      <div class="big">出口代理池是空的</div>
      <div>池子为空时，所有 WorkBuddy 账号<strong>保持直连</strong>。添加代理后，系统会自动给账号分配出口 IP。</div>
      <div class="empty-cta">
        <button class="btn btn-primary btn-sm" @click="openAdd">添加第一条出口代理</button>
      </div>
    </div>

    <div class="card" style="margin-top: 16px">
      <div class="card-title">怎么用</div>
      <ol style="margin: 8px 0 0 18px; line-height: 1.9">
        <li>
          点「添加代理」，一行填一个代理地址（支持 <code>#</code> 注释）。格式：
          <code>socks5://user:pass@host:port</code>、<code>http://host:port</code>、<code>socks5h://host:port</code> 等。
          必须带主机名；非 socks 类还要带端口（范围 1–65535）。
        </li>
        <li>
          账号导入 / 巡检时，系统从池里挑「<strong>健康且占用最少</strong>」的代理自动分配；若设了单代理账号上限，会优先流向没满的出口。
        </li>
        <li>
          后台每 <strong>5 分钟</strong>探活一次：失败的代理进入退避隔离，到期再试；已占用它的账号会迁到别的出口（池空则保持现状）。
          代理握手类错误（如 <code>proxyconnect</code> / <code>socks connect</code>）会立即隔离并切换；401/403 不算代理问题，不会动代理。
        </li>
        <li>
          也可在「WorkBuddy」账号页用「换一个出口」手动触发重新分配。
        </li>
      </ol>
      <div class="hint" style="margin-top: 8px">
        与「<strong>前向代理</strong>」不是一回事：前向代理是中继<strong>当服务器</strong>（<code>/p/</code> 把请求转发到上游，让中继替渠道去打目标）；
        出口代理是中继<strong>当客户端</strong>（拨号出去，给 WB 账号换出网 IP）。因此<strong>不能</strong>把前向代理的 <code>target_base</code>（上游地址）直接填进这里的 <code>spec</code>，
        这里要的是真正的代理地址（如 <code>socks5://…</code> / <code>http://…</code>）。
      </div>
    </div>

    <Modal
      v-if="showAdd"
      title="添加出口代理"
      subtitle="一行一个代理地址，支持 # 注释；批量粘贴后会自动去重与格式校验。"
      :busy="adding"
      submit-on-enter
      @submit="submitAdd"
      @close="closeAdd"
    >
      <div v-if="addResult" class="result-box">
        <div class="ok-line">✅ 导入结果</div>
        <div class="row" style="gap: 16px; margin-bottom: 8px">
          <span>新增 <strong>{{ addResult.added }}</strong> 条</span>
          <span>已存在 <strong>{{ addResult.duplicated }}</strong> 条</span>
          <span v-if="addResult.rejected.length">被拒 <strong>{{ addResult.rejected.length }}</strong> 条</span>
        </div>
        <div v-if="addResult.rejected.length" class="field">
          <label>被拒绝的地址</label>
          <div class="reject-list">
            <div v-for="(r, i) in addResult.rejected" :key="i" class="reject-item">{{ r }}</div>
          </div>
        </div>
        <div class="hint" v-if="addResult.added === 0 && addResult.rejected.length">
          没有可用的代理地址，请检查格式（需 socks5/http 等协议头 + 主机名，非 socks 还需端口）。
        </div>
      </div>

      <template v-else>
        <div class="field">
          <label>代理地址（一行一个，支持 # 注释）</label>
          <textarea
            v-model="specText"
            class="input mono"
            rows="6"
            placeholder="socks5://user:pass@1.2.3.4:1080&#10;http://2.3.4.5:8080&#10;# 这一行是注释，会被忽略"
          />
          <div class="hint">格式：协议://[user:pass@]host[:port]。非 socks 类必须带端口；socks5h 表示用代理做远程 DNS 解析。</div>
        </div>
        <div class="field">
          <label>统一标签（可选）</label>
          <input v-model="label" class="input" placeholder="例如：香港 A / 机房 B；留空则按地址自动记" />
        </div>
      </template>

      <template #footer>
        <button class="btn" @click="closeAdd">取消</button>
        <button v-if="!addResult" class="btn btn-primary" :disabled="adding" @click="submitAdd">
          {{ adding ? '添加中…' : '添加' }}
        </button>
        <button v-else class="btn btn-primary" @click="closeAdd">完成</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.reject-list {
  max-height: 160px;
  overflow: auto;
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 8px 10px;
}
.reject-item {
  font-family: var(--mono, monospace);
  font-size: 13px;
  color: var(--danger, #d33);
  padding: 2px 0;
  word-break: break-all;
}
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
