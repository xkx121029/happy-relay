<script setup lang="ts">
// 管理面板锁屏：未解锁时替换整个后台外壳。
// 入口手势：连点 sk- 图标 10 次（下同）唤出密码框，避免入口按钮直白暴露。
import { computed, onMounted, ref } from 'vue'
import {
  adminProtected,
  adminSource,
  adminUnlocked,
  adminLockedNow,
  tryUnlock,
} from '../adminLock'
import { panelTitle } from '../store'

const NEED_CLICKS = 10
const WINDOW_MS = 2500

const clicks = ref(0)
const armed = ref(false)
const password = ref('')
const remember = ref(true)
const busy = ref(false)
const errorMsg = ref('')
const lastClick = ref(0)

const sourceText = computed(() =>
  adminSource.value === 'env' ? '密码由环境变量 RELAY_ADMIN_PASSWORD 指定' : '密码在设置页配置',
)

function onLogoClick() {
  if (armed.value) return
  const now = Date.now()
  clicks.value = now - lastClick.value > WINDOW_MS ? 1 : clicks.value + 1
  lastClick.value = now
  if (clicks.value >= NEED_CLICKS) {
    clicks.value = 0
    armed.value = true
    errorMsg.value = ''
  }
}

async function submit() {
  if (!password.value || busy.value) return
  busy.value = true
  errorMsg.value = ''
  try {
    const ok = await tryUnlock(password.value, remember.value)
    if (!ok) {
      errorMsg.value = '密码不对，再试一次'
      password.value = ''
      return
    }
    armed.value = false
    password.value = ''
  } catch {
    errorMsg.value = '校验请求失败，检查网络或服务是否在线'
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  adminLockedNow.value = adminProtected.value && !adminUnlocked.value
})
</script>

<template>
  <div class="lock">
    <div class="lock-glow lock-glow-a" />
    <div class="lock-glow lock-glow-b" />
    <div class="lock-card">
      <div class="lock-badge">HAPPY RELAY</div>
      <!-- sk- 图标：连点 10 次唤出密码 -->
      <button
        class="lock-logo"
        :class="{ armed }"
        title="管理面板入口"
        @click="onLogoClick"
      >
        <span>sk-</span>
      </button>

      <h1>{{ panelTitle }}</h1>
      <p class="muted">管理面板已锁定</p>

      <template v-if="!armed">
        <p class="hint">连点上方图标 10 次，输入管理员密码即可进入</p>
        <div class="click-track" v-if="clicks > 0">
          <span
            v-for="i in 10"
            :key="i"
            class="click-dot"
            :class="{ on: i <= clicks }"
          />
          <span class="click-count">还差 {{ 10 - clicks }} 下</span>
        </div>
        <p v-else class="hint subtle">出于安全考虑，入口不直接暴露</p>
      </template>

      <form v-else class="lock-form" @submit.prevent="submit">
        <input
          v-model="password"
          class="input"
          type="password"
          placeholder="管理员密码"
          autocomplete="current-password"
          autofocus
        />
        <label class="lock-remember">
          <span class="rbox" :class="{ checked: remember }" />
          <input v-model="remember" type="checkbox" hidden />
          <span>记住本浏览器（长期保留，免重复输入）</span>
        </label>
        <div v-if="errorMsg" class="lock-error">{{ errorMsg }}</div>
        <button class="btn btn-primary btn-block" type="submit" :disabled="busy || !password">
          {{ busy ? '校验中…' : '进入管理面板 →' }}
        </button>
        <button class="btn btn-ghost btn-block" type="button" @click="armed = false">取消</button>
        <div class="hint">{{ sourceText }}</div>
      </form>
    </div>
  </div>
</template>

<style scoped>
.lock {
  position: relative;
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: var(--s6);
  background: var(--bg);
  color: var(--text);
  overflow: hidden;
}
.lock-glow {
  position: absolute;
  border-radius: 50%;
  filter: blur(80px);
  pointer-events: none;
  opacity: .5;
}
.lock-glow-a {
  width: 420px; height: 420px;
  top: -140px; left: -100px;
  background: radial-gradient(circle, rgba(124,108,255,.55), transparent 70%);
}
.lock-glow-b {
  width: 380px; height: 380px;
  bottom: -160px; right: -80px;
  background: radial-gradient(circle, rgba(34,211,238,.32), transparent 70%);
}
.lock-card {
  position: relative;
  width: min(420px, 100%);
  text-align: center;
  background: var(--glass-fill-strong) padding-box, var(--glass-stroke) border-box, linear-gradient(var(--bg-elev), var(--bg-elev)) padding-box;
  border: 1px solid transparent;
  border-radius: var(--r-xl);
  padding: 38px 32px 32px;
  box-shadow: var(--glass-shadow), var(--glass-inset);
  backdrop-filter: var(--glass-blur);
  -webkit-backdrop-filter: var(--glass-blur);
}
.lock-badge {
  display: inline-block;
  padding: 4px 12px;
  border-radius: var(--r-full);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: .16em;
  color: var(--accent-text);
  background: var(--accent-dim);
  margin-bottom: 20px;
}
.lock-logo {
  width: 68px;
  height: 68px;
  margin: 0 auto 18px;
  border-radius: 20px;
  border: 1px solid var(--border-strong);
  background: var(--brand-grad);
  color: #fff;
  font: 700 21px/1 ui-monospace, SFMono-Regular, Menlo, monospace;
  cursor: pointer;
  user-select: none;
  transition: transform .15s ease, box-shadow .2s ease;
  box-shadow: 0 14px 32px -10px color-mix(in srgb, var(--accent) 70%, transparent);
}
.lock-logo:hover { transform: translateY(-2px); }
.lock-logo:active { transform: scale(.94); }
.lock-logo.armed { box-shadow: 0 0 0 4px var(--accent-dim), 0 14px 32px -10px color-mix(in srgb, var(--accent) 70%, transparent); }
h1 { margin: 0 0 6px; font-size: 20px; font-weight: 600; letter-spacing: -.02em; color: var(--text); }
.muted { color: var(--text-dim); margin: 0 0 22px; font-size: 13px; }
.hint { color: var(--text-mute); font-size: 13px; margin: 14px 0 0; line-height: 1.7; }
.hint.subtle { opacity: .7; }
.click-track { display: flex; align-items: center; justify-content: center; gap: 5px; margin-top: 16px; flex-wrap: wrap; }
.click-dot { width: 8px; height: 8px; border-radius: 50%; background: var(--surface-3); border: 1px solid var(--border); transition: all .18s; }
.click-dot.on { background: var(--accent); border-color: var(--accent); box-shadow: 0 0 8px var(--accent); }
.click-count { margin-left: 8px; font-size: 13px; color: var(--text-mute); }
.lock-form { display: flex; flex-direction: column; gap: 11px; text-align: left; margin-top: 4px; }
.lock-remember { display: flex; align-items: center; gap: 9px; font-size: 13px; color: var(--text-dim); cursor: pointer; }
.rbox { width: 16px; height: 16px; flex: none; border-radius: 5px; border: 1px solid var(--border-strong); background: var(--surface-2); display: grid; place-items: center; transition: all .16s; }
.rbox.checked { background: var(--accent); border-color: var(--accent); }
.rbox.checked::after { content: ""; width: 8px; height: 5px; border-left: 2px solid #fff; border-bottom: 2px solid #fff; transform: rotate(-45deg) translate(1px,-1px); }
.lock-error { color: var(--danger); font-size: 13px; }
</style>
