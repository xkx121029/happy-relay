<template>
  <div class="trae-page">
    <div class="page-head">
      <div>
        <h2>TRAE 签到</h2>
        <p>官方授权登录一次即可自动续期，每日签到领积分（普通 100 / 会员 200）。</p>
      </div>
    </div>
    <!-- 官方授权向导：主推的添加方式。授权一次，token 临期自动续，
         不用再翻 DevTools 抄 token，也不会 14 天后突然失效。 -->
    <div class="card auth-card">
      <div class="auth-head">
        <span class="auth-title">官方授权登录</span>
        <span class="auth-sub">像登录 IDE 一样授权一次，之后自动续期</span>
      </div>

      <!-- 第一步：选站点/版本，打开授权页 -->
      <div v-if="authStep === 'idle'" class="auth-body">
        <div class="auth-fields">
          <div class="field">
            <label>站点</label>
            <Select v-model="authForm.realm" aria-label="站点">
              <option value="cn">TRAE 国内版（trae.cn）</option>
            </Select>
          </div>
          <div class="field">
            <label>版本</label>
            <Select v-model="authForm.req_source" aria-label="版本">
              <option :value="1">普通版</option>
              <option :value="2">SOLO 版</option>
            </Select>
          </div>
          <div class="field grow">
            <label>备注（可选）</label>
            <input v-model="authForm.remark" type="text" placeholder="这个号是谁的 / 干嘛用的" />
          </div>
          <button class="btn primary" :disabled="authBusy" @click="authStart">
            {{ authBusy ? '生成中...' : '打开授权页' }}
          </button>
        </div>
        <div class="auth-note">
          走的就是 TRAE 官方授权页（IDE 客户端同款流程），授权只用于每日签到。
          服务端会为这个账号生成独立的设备与密钥，token 存在本服务数据库里，
          列表页永远显示打码值。副作用：约每 13 天自动续期一次，续期瞬间这个号的
          IDE 登录会被踢掉（官方单设备策略，重新登一下 IDE 即可）。
          <br />
          充值：点账号行「充值」会打开充值中心，先选套餐再生成一张二维码，手机扫它
          跳到 TRAE 官方充值页（Lite ¥49 / Pro ¥99 / Pro+ ¥239 / Ultra ¥699，会员可增购
          积分 1000 积分=50 元），登录对应账号扫码支付（支付宝/微信/抖音）——千万别登错号。
        </div>
      </div>

      <!-- 第二步：等用户把地址栏里的回调链接粘回来 -->
      <div v-else class="auth-body">
        <ol class="auth-steps">
          <li>在刚打开的 <b>TRAE 授权页</b>里登录，点「允许授权」。</li>
          <li>
            浏览器接着会跳到一个
            <code>http://127.0.0.1:{{ authPending?.port }}/authorize?userJwt=...</code>
            的地址，<b>页面打不开是正常的</b>——那是给你电脑占位的回调地址，本来就没有服务。
          </li>
          <li>把<b>地址栏里的完整链接</b>复制下来，粘到下面，点「完成授权」。</li>
        </ol>
        <div class="field">
          <textarea
            v-model="authCallback"
            rows="3"
            placeholder="http://127.0.0.1:54321/authorize?userJwt=eyJ...&amp;userInfo=..."
          ></textarea>
        </div>
        <div class="auth-actions">
          <button class="btn primary" :disabled="authBusy || !authCallback.trim()" @click="authFinish">
            {{ authBusy ? '授权中...' : '完成授权' }}
          </button>
          <button class="btn" @click="authReset">重新开始</button>
          <button class="btn sm" @click="reopenAuth">重新打开授权页</button>
          <span class="auth-hint" v-if="authStale">
            授权会话生成超过 30 分钟可能已失效，失败的话点「重新开始」
          </span>
        </div>
      </div>
    </div>

    <!-- 统计条 -->
    <div class="stat-row">
      <div class="stat"><b>{{ accounts.length }}</b><span>账号</span></div>
      <div class="stat"><b>{{ checkedToday }}</b><span>今日已签</span></div>
      <div class="stat"><b>{{ totalCredits.toLocaleString() }}</b><span>剩余积分</span></div>
      <div class="stat"><b>{{ totalOK }}</b><span>累计签到</span></div>
      <div class="stat warn" v-if="deadCount"><b>{{ deadCount }}</b><span>token 待更新</span></div>
    </div>

    <!-- 手动添加（备用）：授权流程不好使时的退路 -->
    <div class="card add-card">
      <div class="add-head" @click="addOpen = !addOpen">
        <span>手动添加 token（备用）</span>
        <span class="add-toggle">{{ addOpen ? '收起' : '展开' }}</span>
      </div>
      <div v-if="addOpen" class="add-body">
        <div class="howto-note">
          TRAE 桌面版登录后拿 token 三选一：① <b>开发者工具</b>：Trae → 菜单
          <code>帮助 → 切换开发者工具</code> → Application → Local Storage →
          找 <code>trae.cn</code> 域 → 复制 <code>Cloud-IDE-Token</code> 的值；
          ② <b>本地脚本</b>：跑开源的 trae-checkin 脚本（读 storage.json 自动解密），
          会连 device_id 一起打印；③ <b>SOLO 版</b>登录态：下方「版本」选 SOLO。
          device_id 尽量一起填，留空部分账号会被上游以「设备注册过期」拒掉。
          手动号没有 refresh token，14 天后要重新贴——嫌烦就用上面的官方授权。
        </div>
        <div class="field">
          <label>token（Cloud-IDE-JWT）<em>*</em></label>
          <input v-model="form.token" type="password" placeholder="eyJhbGciOi..." autocomplete="off" />
        </div>
        <div class="field">
          <label>device_id</label>
          <input v-model="form.device_id" type="text" placeholder="可留空" autocomplete="off" />
        </div>
        <div class="field">
          <label>版本</label>
          <Select v-model="form.req_source" aria-label="版本">
            <option :value="1">普通版（Trae CN / Trae）</option>
            <option :value="2">SOLO 版</option>
          </Select>
        </div>
        <div class="field">
          <label>备注</label>
          <input v-model="form.remark" type="text" placeholder="这个号是谁的 / 干嘛用的" />
        </div>
        <div class="add-actions">
          <button class="btn primary" :disabled="adding || !form.token.trim()" @click="addAccount">
            {{ adding ? '添加中...' : '添加' }}
          </button>
          <span class="add-hint">添加后每 30 分钟自动扫一次，当天没签就补（账号间自动错峰）</span>
        </div>
      </div>
    </div>

    <!-- 账号表 -->
    <div class="card">
      <div class="tbl-head">
        <span>签到账号</span>
        <button class="btn sm" :disabled="loading" @click="load">{{ loading ? '刷新中...' : '刷新' }}</button>
      </div>
      <div v-if="!loading && !accounts.length" class="empty">还没有 TRAE 账号，先用上面的官方授权添加一个</div>
      <table v-else class="tbl">
        <thead>
          <tr>
            <th>账号</th><th>token</th><th>版本 / 授权</th><th>今日</th>
            <th class="num">累计</th><th class="num">积分</th><th>最近签到</th><th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="a in accounts" :key="a.id" :class="{ off: !a.enabled }">
            <td>
              <div class="cell-name">{{ a.name }}</div>
              <div class="cell-sub" v-if="a.account_name">TRAE：{{ a.account_name }}</div>
              <div class="cell-sub" v-if="a.remark">{{ a.remark }}</div>
            </td>
            <td><code class="mono">{{ a.token_mask || '—' }}</code></td>
            <td>
              <div>{{ a.req_source_label }}</div>
              <div class="cell-sub" v-if="a.has_refresh">
                <span class="mini-badge renew" title="官方授权账号，token 临期自动续期">自动续期</span>
                <span class="mini-sub" v-if="a.expires_at">有效期至 {{ fmtDate(a.expires_at) }}</span>
                <span class="mini-sub" v-if="a.renew_ok">· 已续 {{ a.renew_ok }} 次</span>
              </div>
              <div class="cell-sub" v-else>手动 token</div>
            </td>
            <td>
              <span v-if="a.checkin_off" class="badge off" :title="a.checkin_off_why">无签到活动</span>
              <span v-else-if="a.token_dead" class="badge dead" :title="a.has_refresh ? '授权已失效，请重新授权或点续期' : '登录态已过期，换个 token'">
                {{ a.has_refresh ? '授权失效' : 'token 过期' }}
              </span>
              <span v-else-if="a.checked_today" class="badge ok">已签</span>
              <span v-else class="badge wait">待签</span>
            </td>
            <td class="num">{{ a.checkin_ok }}</td>
            <td class="num">
              <span v-if="a.low_credits" class="mini-badge warn" title="剩余积分不足 1000，该去官网充值了">积分不足</span>{{ a.credits ? a.credits.toLocaleString() : '—' }}
              <div class="cell-sub" v-for="(pk, i) in a.credit_packs" :key="i">
                {{ pk.name }}：{{ pk.credits.toLocaleString()
                }}<span v-if="pk.expire"> · {{ pk.expire }} 到期</span>
              </div>
            </td>
            <td class="mono sm">{{ a.last_checkin || '—' }}</td>
            <td class="ops">
              <button class="btn sm" :disabled="busyId === a.id" @click="checkin(a)">
                {{ busyId === a.id ? '...' : '签到' }}
              </button>
              <button v-if="a.has_refresh" class="btn sm" :disabled="busyId === a.id" @click="renew(a)">续期</button>
              <button class="btn sm" @click="openRecharge(a)">充值</button>
              <button class="btn sm danger" @click="remove(a)">删</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- 充值中心：官网实时套餐 → 直接创建官方订单 → 展示官方支付二维码 → 轮询到账 -->
    <div v-if="rechargeOpen" class="modal-mask" @click.self="closeRecharge">
      <div class="modal recharge-modal">
        <div class="modal-head">
          <span>为「{{ rechargeFor?.account_name || rechargeFor?.name }}」充值</span>
          <button class="x" @click="closeRecharge" title="关闭">×</button>
        </div>

        <template v-if="payOrder">
          <button class="btn sm ghost" @click="payOrder = null">‹ 返回选套餐</button>
          <h3 class="qr-title">{{ payOrder.name }} · {{ payOrder.price }}</h3>
          <div class="qr-box" :class="{ paid: payStatus === 2 }" v-html="qrSvg"></div>
          <p class="qr-hint">
            <template v-if="payStatus === 2">✅ <b>支付成功</b>！权益/积分已到账，稍后可在积分列查看。</template>
            <template v-else-if="payStatus === 3">❌ 支付失败，可返回重新下单。</template>
            <template v-else-if="payStatus === 4">⏰ 订单已超时，请返回重新下单。</template>
            <template v-else>
              用 <b>支付宝 / 微信 / 抖音</b> 扫上方二维码支付（TRAE 官方实时生成的支付码，
              5 分钟内有效）。订单号 <code>{{ payOrder.orderId }}</code>
              · 状态：<b>{{ payLabel }}</b><span class="poll-dot"></span>
            </template>
          </p>
          <div class="qr-actions">
            <button v-if="payStatus !== 2" class="btn" @click="refreshPayStatus">刷新状态</button>
            <a class="btn" :href="payOrder.payUrl" target="_blank" rel="noopener">在浏览器打开支付页</a>
          </div>
        </template>

        <template v-else>
          <div class="recharge-tabs">
            <button :class="['tab', { on: rechargeTab === 'member' }]" @click="rechargeTab = 'member'">订阅套餐</button>
            <button :class="['tab', { on: rechargeTab === 'credit' }]" @click="rechargeTab = 'credit'">积分加量包</button>
          </div>
          <p class="recharge-tip">
            套餐与价格来自 <b>TRAE 官网实时接口</b>（用本面板已保存的登录态查询）。点「立即购买」
            会直接创建官方订单并出<b>官方支付二维码</b>，手机扫码（支付宝/微信/抖音）完成支付，
            权益/积分自动到账。<b>本面板不代收、无法代付。</b>
          </p>
          <div v-if="productsLoading" class="recharge-note">正在拉取官网实时套餐…</div>
          <div v-else-if="productsError" class="recharge-note">
            {{ productsError }}
            <button class="btn sm" @click="loadProducts">重试</button>
          </div>
          <div v-else class="plan-grid">
            <div v-for="p in rechargePlans" :key="p.id" class="plan-card">
              <div class="plan-name">{{ p.name }}<span v-if="p.period" class="plan-period">{{ p.period }}</span></div>
              <div class="plan-price">{{ p.price }}</div>
              <div v-if="p.credits" class="plan-credits">{{ p.credits.toLocaleString() }} 积分</div>
              <button class="btn primary block" @click="buy(p)">立即购买</button>
            </div>
            <div v-if="!rechargePlans.length" class="recharge-note">官网暂无该分类在售商品</div>
          </div>
          <p v-if="rechargeTab === 'credit'" class="recharge-note">
            积分加量包下单若报「订单参数错误」，说明官方对该类商品的下单链路有额外限制，请去官网购买或先订阅。
          </p>
        </template>
      </div>
    </div>

    <!-- 流水 -->
    <div class="card" v-if="acts.length">
      <div class="tbl-head"><span>签到流水（最近 20 条）</span></div>
      <table class="tbl">
        <thead>
          <tr><th>时间</th><th>账号</th><th>结果</th><th>详情</th></tr>
        </thead>
        <tbody>
          <tr v-for="(act, i) in acts" :key="i">
            <td class="mono sm">{{ fmtTime(act.at) }}</td>
            <td>{{ act.name }}</td>
            <td>
              <span v-if="act.ok" class="badge ok">成功</span>
              <span v-else class="badge dead">失败</span>
            </td>
            <td class="mono sm">{{ act.ok ? (act.reply || '签到成功') : act.error || '' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<script setup lang="ts">
// TRAE 每日积分签到页。
//
// 与 WorkBuddy 账号页的分工：那一边是「账号的全部事实」（路由/代理/保活），
// 这一边只管签到——TRAE 账号不进路由、不反代，唯一任务就是每天把积分领回来。
// 所以布局是「授权向导 + 一张表 + 一条流水」。
//
// 授权流程（官方授权页 + 复制回调链接）之所以长这样：授权页只认
// 127.0.0.1 回调，中转站跑在 NAS 上够不到用户浏览器，只能由用户把
// 地址栏里那串带着凭证的链接粘回来。服务端拿到后立刻用现场生成的
// 设备密钥做一次绑定换发，之后每 13 天自动续期。
import { computed, onMounted, ref } from 'vue'
import Select from '../components/Select.vue'
import { api, type TraeAccount, type TraeProduct, type WbActivity } from '../api'
import QRCode from 'qrcode'
import { confirmDialog, toast } from '../store'

const PENDING_KEY = 'trae_auth_pending_v1'
/** 授权会话 30 分钟过期，前端提前几分钟开始提示「可能失效」 */
const PENDING_STALE_MS = 25 * 60 * 1000

const loading = ref(true)
const accounts = ref<TraeAccount[]>([])
const acts = ref<(WbActivity & { name: string })[]>([])
const addOpen = ref(false)
const adding = ref(false)
const busyId = ref(0)

const form = ref({ token: '', device_id: '', req_source: 1, remark: '' })

// ---------- 官方授权向导 ----------
const authStep = ref<'idle' | 'waiting'>('idle')
const authBusy = ref(false)
const authForm = ref({ realm: 'cn', req_source: 1, remark: '' })
const authPending = ref<{
  state: string
  url: string
  realm: string
  req_source: number
  remark: string
  port: number
  started_at: number
} | null>(null)
const authCallback = ref('')

const authStale = computed(
  () => authPending.value !== null && Date.now() - authPending.value.started_at > PENDING_STALE_MS,
)

const checkedToday = computed(() => accounts.value.filter((a) => a.checked_today).length)
const totalCredits = computed(() => accounts.value.reduce((s, a) => s + (a.credits || 0), 0))
const totalOK = computed(() => accounts.value.reduce((s, a) => s + (a.checkin_ok || 0), 0))
const deadCount = computed(() => accounts.value.filter((a) => a.token_dead).length)

async function load() {
  loading.value = true
  try {
    const res = await api.traeAccounts()
    // 排序：要处理的排前面（token 过期 > 无活动 > 待签 > 已签）。
    const rank = (a: TraeAccount) =>
      a.checkin_off ? 1 : a.token_dead ? 0 : a.checked_today ? 3 : 2
    accounts.value = (res.accounts || []).slice().sort((a, b) => rank(a) - rank(b))
  } catch (e: any) {
    toast(e.message || '加载 TRAE 账号失败', 'error')
  } finally {
    loading.value = false
  }
}

async function loadActs() {
  // 流水取最近签过的前 3 个账号各 8 条，拼一起按时间排。
  const recent = accounts.value.slice(0, 3)
  const all: (WbActivity & { name: string })[] = []
  for (const a of recent) {
    try {
      const res = await api.traeActivity(a.id, 8)
      for (const act of res.activities || []) all.push({ ...act, name: a.name })
    } catch {
      // 单个账号流水拉不到不阻塞其它
    }
  }
  all.sort((x, y) => (x.at < y.at ? 1 : -1))
  acts.value = all.slice(0, 20)
}

// ---------- 授权：第一步 ----------
async function authStart() {
  authBusy.value = true
  try {
    const res = await api.traeAuthorizeStart({
      realm: authForm.value.realm,
      req_source: authForm.value.req_source,
      remark: authForm.value.remark.trim(),
    })
    authPending.value = {
      state: res.state,
      url: res.url,
      realm: res.realm,
      req_source: authForm.value.req_source,
      remark: authForm.value.remark.trim(),
      port: res.port,
      started_at: Date.now(),
    }
    // 刷新页面不丢进行中的授权：服务端会话 30 分钟有效，前端先记着。
    localStorage.setItem(PENDING_KEY, JSON.stringify(authPending.value))
    window.open(res.url, '_blank', 'noopener')
    authStep.value = 'waiting'
    toast('授权页已在新标签页打开；登录并允许后，把回调链接粘回来', 'ok')
  } catch (e: any) {
    toast(e.message || '生成授权链接失败', 'error')
  } finally {
    authBusy.value = false
  }
}

function reopenAuth() {
  if (authPending.value) window.open(authPending.value.url, '_blank', 'noopener')
}

function authReset() {
  authPending.value = null
  authCallback.value = ''
  authStep.value = 'idle'
  localStorage.removeItem(PENDING_KEY)
}

// ---------- 授权：第二步 ----------
async function authFinish() {
  if (!authPending.value) return
  authBusy.value = true
  try {
    const res = await api.traeAuthorizeFinish({
      state: authPending.value.state,
      callback_url: authCallback.value.trim(),
      remark: authPending.value.remark,
    })
    if (res.ok) {
      toast(`授权成功：${res.name}${res.renew ? '，已开启自动续期' : ''}`, 'ok')
      authReset()
      await load()
      loadActs()
    } else {
      toast(`授权失败：${res.reason || '未知原因'}`, 'error')
      // 被拒 = refresh 死了，重试没意义，回第一步重来。
      if (res.auth_rejected) authReset()
    }
  } catch (e: any) {
    const msg = e.message || '授权失败'
    if (msg.includes('过期') || msg.includes('会话')) {
      toast('授权会话已过期，请重新打开授权页', 'error')
      authReset()
    } else {
      toast(msg, 'error')
    }
  } finally {
    authBusy.value = false
  }
}

// ---------- 手动添加（备用） ----------
async function addAccount() {
  adding.value = true
  try {
    await api.traeAccountAdd({
      token: form.value.token.trim(),
      device_id: form.value.device_id.trim(),
      req_source: form.value.req_source,
      remark: form.value.remark.trim(),
    })
    toast('已添加，下轮巡检自动签到', 'ok')
    form.value = { token: '', device_id: '', req_source: form.value.req_source, remark: '' }
    addOpen.value = false
    await load()
    loadActs()
  } catch (e: any) {
    toast(e.message || '添加失败', 'error')
  } finally {
    adding.value = false
  }
}

// ---------- 签到 / 续期 / 删除 ----------
async function checkin(a: TraeAccount) {
  busyId.value = a.id
  try {
    const res = await api.traeCheckin(a.id)
    if (res.ok) {
      if (res.status === 'already') toast(`${a.name} 今日已签过`, 'ok')
      else if (res.status === 'ratelimited') toast(`${a.name} 签到遇 TRAE 限流，已安排稍后自动重试`, 'info')
      else toast(`${a.name} 签到成功`, 'ok')
    } else {
      const why = res.auth_expired ? '（token 已过期，请更新）' : res.not_enabled ? '（该账号没有签到活动）' : ''
      toast(`签到失败${why}：${res.reason || ''}`, 'error')
    }
    await load()
    loadActs()
  } catch (e: any) {
    toast(e.message || '签到失败', 'error')
  } finally {
    busyId.value = 0
  }
}

async function renew(a: TraeAccount) {
  busyId.value = a.id
  try {
    const res = await api.traeRenew(a.id)
    if (res.ok) {
      toast(`${a.name} 续期成功${res.expires ? '，有效期至 ' + fmtDate(res.expires) : ''}`, 'ok')
    } else {
      const why = res.auth_rejected ? '（授权已失效，请重新授权）' : ''
      toast(`续期失败${why}：${res.reason || ''}`, 'error')
    }
    await load()
  } catch (e: any) {
    toast(e.message || '续期失败', 'error')
  } finally {
    busyId.value = 0
  }
}

async function remove(a: TraeAccount) {
  const ok = await confirmDialog(`删除 TRAE 账号「${a.name}」？只是不再签到，不影响你的 TRAE 账号本身。`)
  if (!ok) return
  try {
    await api.traeAccountDelete(a.id)
    toast('已删除', 'ok')
    await load()
    loadActs()
  } catch (e: any) {
    toast(e.message || '删除失败', 'error')
  }
}

// ---------- 充值中心（官网实时套餐 → 官方订单 → 官方支付二维码 → 轮询到账） ----------
// 用中转站已保存的 TRAE 登录态（Cloud-IDE-JWT，服务端持有），直接调官网支付接口：
//   sellable_product_list  拉实时在售套餐（¥ 计价）
//   create_cn_order        创建官方订单，响应 pay_info.pay_data 就是官方支付二维码内容
//   order_pay_status       轮询支付状态（0未知 1待支付 2成功 3失败 4超时）
// 面板只透传官方数据、渲染二维码，支付本身发生在支付宝/微信/抖音收银台，
// 不碰用户钱包。积分加量包官方下单链路有额外限制（报 9050），UI 已提示。

const rechargeOpen = ref(false)
const rechargeFor = ref<TraeAccount | null>(null)
const rechargeTab = ref<'member' | 'credit'>('member')

const products = ref<TraeProduct[]>([])
const productsLoading = ref(false)
const productsError = ref('')

const payOrder = ref<{ name: string; price: string; orderId: string; payUrl: string } | null>(null)
const payStatus = ref(1)
const payLabel = ref('待支付')
let payTimer: number | null = null

const rechargePlans = computed(() =>
  products.value.filter((p) => (rechargeTab.value === 'member' ? p.kind === 'subscription' : p.kind === 'credits')),
)

function openRecharge(a: TraeAccount) {
  rechargeFor.value = a
  rechargeTab.value = 'member'
  payOrder.value = null
  products.value = []
  rechargeOpen.value = true
  loadProducts()
}
function closeRecharge() {
  rechargeOpen.value = false
  rechargeFor.value = null
  payOrder.value = null
  stopPolling()
}

async function loadProducts() {
  if (!rechargeFor.value) return
  productsLoading.value = true
  productsError.value = ''
  try {
    const r = await api.traeRechargeProducts(rechargeFor.value.id)
    products.value = r.products || []
  } catch (e: any) {
    productsError.value = e.message || '拉取套餐失败'
  } finally {
    productsLoading.value = false
  }
}

async function buy(p: TraeProduct) {
  if (!rechargeFor.value) return
  try {
    const r = await api.traeRechargeOrder({ account_id: rechargeFor.value.id, product_id: p.id })
    if (!r.pay_url) throw new Error('上游未返回支付码，请稍后重试')
    payOrder.value = { name: p.name, price: p.price, orderId: r.order_id, payUrl: r.pay_url }
    payStatus.value = 1
    payLabel.value = '待支付'
    try {
      qrSvg.value = await QRCode.toString(r.pay_url, { type: 'svg', margin: 1, width: 200 })
    } catch {
      qrSvg.value = ''
    }
    startPolling()
  } catch (e: any) {
    toast(e.message || '下单失败', 'error')
  }
}

function startPolling() {
  stopPolling()
  payTimer = window.setInterval(refreshPayStatus, 3000)
}
function stopPolling() {
  if (payTimer) {
    clearInterval(payTimer)
    payTimer = null
  }
}
async function refreshPayStatus() {
  const o = payOrder.value
  if (!o || !rechargeFor.value) return
  try {
    const r = await api.traeRechargeStatus(rechargeFor.value.id, o.orderId)
    payStatus.value = r.status
    payLabel.value = r.status_label || String(r.status)
    if (r.paid) {
      stopPolling()
      toast('支付成功，积分已到账', 'ok')
      await load()
    } else if (r.status === 3 || r.status === 4) {
      stopPolling()
    }
  } catch {
    /* 单次轮询失败静默，下个周期再试 */
  }
}

const qrSvg = ref('')

function fmtTime(iso: string): string {
  if (!iso) return ''
  return iso.replace('T', ' ').slice(0, 16)
}

function fmtDate(iso: string): string {
  if (!iso) return ''
  return iso.replace('T', ' ').slice(0, 10)
}

onMounted(() => {
  // 恢复进行中的授权：刷新页面不用重走一遍浏览器登录。
  try {
    const raw = localStorage.getItem(PENDING_KEY)
    if (raw) {
      const p = JSON.parse(raw)
      if (p && p.state) {
        authPending.value = p
        authForm.value.req_source = p.req_source || 1
        authForm.value.remark = p.remark || ''
        authStep.value = 'waiting'
      }
    }
  } catch {
    localStorage.removeItem(PENDING_KEY) // 本地状态损坏，丢掉重来
  }
  load().then(loadActs)
})
</script>

<style scoped>
.trae-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
/* 卡片 / 统计块统一到全局「液态玻璃」语言，与渠道、模型等页保持一致 */
.card {
  position: relative;
  border: 1px solid transparent;
  border-radius: var(--r-lg);
  background: var(--glass-fill) padding-box, var(--glass-stroke-soft) border-box, linear-gradient(var(--card-solid), var(--card-solid)) padding-box;
  backdrop-filter: var(--glass-blur);
  -webkit-backdrop-filter: var(--glass-blur);
  box-shadow: var(--glass-shadow), var(--glass-inset);
  padding: 16px 18px;
}
/* 官方授权向导 */
.auth-head {
  display: flex;
  align-items: baseline;
  gap: 10px;
  flex-wrap: wrap;
  margin-bottom: 10px;
}
.auth-title {
  font-weight: 600;
  font-size: 15px;
}
.auth-sub {
  font-size: 13px;
  opacity: 0.6;
}
.auth-fields {
  display: flex;
  gap: 10px;
  align-items: end;
  flex-wrap: wrap;
}
.auth-fields .grow {
  flex: 1;
  min-width: 180px;
}
.auth-note {
  margin-top: 10px;
  font-size: 13px;
  opacity: 0.65;
  line-height: 1.7;
}
.auth-steps {
  margin: 0 0 12px;
  padding-left: 20px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 13px;
  line-height: 1.7;
}
.auth-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
  margin-top: 4px;
}
.auth-hint {
  font-size: 11px;
  opacity: 0.55;
}
.auth-body textarea {
  padding: 7px 9px;
  border-radius: 8px;
  border: 1px solid var(--line-strong);
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 13px;
  width: 100%;
  resize: vertical;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  word-break: break-all;
}
.howto-note {
  margin-bottom: 12px;
  font-size: 13px;
  opacity: 0.7;
  line-height: 1.7;
}
/* 统计条 */
.stat-row {
  display: flex;
  gap: 10px;
  flex-wrap: wrap;
}
.stat {
  flex: 1;
  min-width: 100px;
  border: 1px solid transparent;
  border-radius: var(--r);
  background: var(--glass-fill) padding-box, var(--glass-stroke-soft) border-box, linear-gradient(var(--card-solid), var(--card-solid)) padding-box;
  backdrop-filter: var(--glass-blur);
  -webkit-backdrop-filter: var(--glass-blur);
  box-shadow: var(--glass-shadow);
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.stat b {
  font-size: 20px;
  font-weight: 600;
}
.stat span {
  font-size: 13px;
  opacity: 0.6;
}
.stat.warn b {
  color: var(--state-wait);
}
/* 添加表单 */
.add-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  cursor: pointer;
  font-weight: 600;
  font-size: 15px;
  user-select: none;
}
.add-toggle {
  font-size: 13px;
  font-weight: 400;
  opacity: 0.6;
}
.add-body {
  margin-top: 12px;
  display: grid;
  grid-template-columns: 2fr 1fr 1fr 1fr auto;
  gap: 10px;
  align-items: end;
}
.add-body .howto-note {
  grid-column: 1 / -1;
  margin-bottom: 0;
}
@media (max-width: 980px) {
  .add-body {
    grid-template-columns: 1fr 1fr;
  }
}
.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.field label {
  font-size: 13px;
  opacity: 0.7;
}
.field label em {
  color: var(--state-bad);
  font-style: normal;
}
.field input,
.field select {
  padding: 7px 9px;
  border-radius: 8px;
  border: 1px solid var(--line-strong);
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 13px;
  width: 100%;
}
.add-actions {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.add-hint {
  font-size: 11px;
  opacity: 0.55;
  max-width: 200px;
  line-height: 1.4;
}
/* 表格 */
.tbl-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-weight: 600;
  font-size: 15px;
  margin-bottom: 8px;
}
.tbl {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
}
.tbl th {
  text-align: left;
  font-weight: 400;
  font-size: 13px;
  opacity: 0.6;
  padding: 6px 8px;
  border-bottom: 1px solid var(--line);
}
.tbl td {
  padding: 8px;
  border-bottom: 1px solid var(--line-soft);
  vertical-align: top;
}
.tbl tr:last-child td {
  border-bottom: none;
}
.tbl tr.off {
  opacity: 0.5;
}
.tbl .num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}
.tbl .sm {
  font-size: 13px;
}
.cell-name {
  font-weight: 600;
}
.cell-sub {
  font-size: 13px;
  opacity: 0.6;
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 0.92em;
  background: var(--fill-quiet);
  border-radius: 4px;
  padding: 1px 5px;
}
.mini-badge {
  display: inline-block;
  padding: 0 6px;
  border-radius: 99px;
  font-size: 11px;
  border: 1px solid color-mix(in srgb,var(--state-good) 45%,transparent);
  color: var(--state-good);
  background: var(--state-good-dim);
  margin-right: 6px;
}
.mini-badge.warn {
  border-color: color-mix(in srgb,var(--state-wait) 50%,transparent);
  color: var(--state-wait);
  background: var(--state-wait-dim);
}
.mini-sub {
  font-size: 11px;
  opacity: 0.55;
}
.ops {
  white-space: nowrap;
}
.empty {
  padding: 28px;
  text-align: center;
  opacity: 0.55;
  font-size: 13px;
}
/* 徽标 */
.badge {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 3px 10px;
  border-radius: var(--r-full);
  font-size: 11px;
  font-weight: 600;
  line-height: 1.55;
  border: 1px solid var(--line);
  background: var(--fill-quiet);
  color: var(--text-dim);
}
.badge.ok {
  color: var(--state-good);
  border-color: color-mix(in srgb,var(--state-good) 45%,transparent);
  background: var(--state-good-dim);
}
.badge.wait {
  color: var(--state-wait);
  border-color: color-mix(in srgb,var(--state-wait) 45%,transparent);
  background: var(--state-wait-dim);
}
.badge.dead {
  color: var(--state-bad);
  border-color: color-mix(in srgb,var(--state-bad) 45%,transparent);
  background: var(--state-bad-dim);
}
.badge.off {
  opacity: 0.6;
}
/* 充值中心弹窗 */
.modal-mask {
  position: fixed;
  inset: 0;
  background: rgba(var(--veil-rgb), .6);
  backdrop-filter: blur(18px) saturate(130%);
  -webkit-backdrop-filter: blur(18px) saturate(130%);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 100;
  padding: 20px;
}
.modal {
  width: min(880px, 100%);
  max-height: 90vh;
  overflow-y: auto;
  background: var(--glass-fill-strong) padding-box;
  border: 1px solid var(--line-strong);
  border-radius: var(--r-lg);
  padding: 18px 20px;
  box-shadow: var(--e3);
}
.modal-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-weight: 600;
  font-size: 15px;
  margin-bottom: 12px;
}
.modal-head .x {
  border: none;
  background: transparent;
  color: inherit;
  font-size: 28px;
  line-height: 1;
  cursor: pointer;
  opacity: 0.6;
  padding: 0 4px;
}
.modal-head .x:hover {
  opacity: 1;
}
.recharge-tabs {
  display: flex;
  gap: 8px;
  margin-bottom: 10px;
}
.recharge-tabs .tab {
  padding: 6px 14px;
  border-radius: 8px;
  border: 1px solid var(--line-strong);
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 13px;
  cursor: pointer;
}
.recharge-tabs .tab.on {
  border-color: var(--state-good);
  color: var(--state-good);
  background: var(--state-good-dim);
}
.recharge-tip {
  font-size: 13px;
  opacity: 0.7;
  line-height: 1.7;
  margin: 0 0 14px;
}
.recharge-tip b {
  color: var(--state-wait);
}
.plan-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
  gap: 12px;
}
.plan-card {
  border: 1px solid var(--line);
  border-radius: 12px;
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  background: var(--fill-quiet);
}
.plan-name {
  font-weight: 600;
  font-size: 15px;
}
.plan-price {
  font-size: 20px;
  font-weight: 600;
}
.plan-promo {
  font-size: 11px;
  font-weight: 400;
  opacity: 0.6;
  margin-left: 6px;
}
.plan-credits {
  font-size: 13px;
  opacity: 0.75;
}
.plan-perks {
  margin: 2px 0 6px;
  padding-left: 16px;
  font-size: 13px;
  opacity: 0.7;
  line-height: 1.6;
}
.recharge-note {
  font-size: 13px;
  opacity: 0.6;
  margin: 12px 0 0;
}
/* 实时充值：套餐周期角标 + 轮询呼吸点 + 已支付态 */
.plan-period {
  font-size: 11px;
  opacity: 0.65;
  margin-left: 6px;
  padding: 1px 6px;
  border: 1px solid var(--line-strong);
  border-radius: 999px;
}
.poll-dot {
  display: inline-block;
  width: 7px;
  height: 7px;
  margin-left: 4px;
  border-radius: 50%;
  background: var(--state-wait);
  animation: poll-blink 1.2s ease-in-out infinite;
  vertical-align: middle;
}
@keyframes poll-blink {
  0%, 100% { opacity: 0.25; }
  50% { opacity: 1; }
}
.qr-box.paid {
  opacity: 0.35;
  filter: grayscale(1);
}
.btn.block {
  width: 100%;
  margin-top: auto;
}
.btn.ghost {
  background: transparent;
  border-color: transparent;
  opacity: 0.7;
}
/* 二维码视图 */
.qr-view {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  padding: 8px 0 4px;
}
.qr-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}
.qr-box {
  width: 220px;
  height: 220px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #fff;
  border-radius: 12px;
  padding: 8px;
}
.qr-box :deep(svg) {
  width: 100%;
  height: 100%;
}
.qr-hint {
  font-size: 13px;
  opacity: 0.72;
  line-height: 1.7;
  text-align: center;
  max-width: 420px;
}
.qr-actions {
  display: flex;
  gap: 8px;
}
</style>
