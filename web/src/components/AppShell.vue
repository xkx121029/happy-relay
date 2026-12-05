<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import NavIcon from './NavIcon.vue'
import { ALL_NAV_ITEMS, NAV_GROUPS, type NavItemDef } from '../nav'
import { cycleTheme, panelTitle, prefs, themeLabel, toast } from '../store'

const route = useRoute()
const router = useRouter()
const groups = NAV_GROUPS
const allItems = ALL_NAV_ITEMS

const currentItem = computed(() => allItems.find((i) => i.path === route.path))
const currentGroup = computed(() => groups.find((g) => g.items.some((i) => i.path === route.path))?.name || '')

// 侧栏：桌面默认展开，移动端默认收起；同一状态驱动抽屉
const railOpen = ref(window.innerWidth > 900)
function toggleRail() { railOpen.value = !railOpen.value }

const TAB_PATHS = ['/', '/connect', '/playground', '/providers', '/models']
const tabs = computed(() => TAB_PATHS.map((p) => allItems.find((i) => i.path === p)).filter(Boolean) as NavItemDef[])
const moreItems = computed(() => allItems.filter((i) => !TAB_PATHS.includes(i.path)))
const moreOpen = ref(false)

function go(path: string) {
  moreOpen.value = false
  cmdOpen.value = false
  if (window.innerWidth <= 900) railOpen.value = false
  if (route.path !== path) router.push(path)
}

watch(() => route.path, () => { moreOpen.value = false; cmdOpen.value = false })
watch(moreOpen, (open) => { document.body.style.overflow = open ? 'hidden' : '' })

function toggleTheme() {
  toast(`主题已切换为「${themeLabel(cycleTheme())}」`, 'info')
}

/* ---------------- 全局命令面板（Ctrl / ⌘ + K） ---------------- */
interface CmdItem {
  key: string
  label: string
  desc: string
  icon: string
  group: string
  run: () => void
}
const cmdOpen = ref(false)
const cmdQuery = ref('')
const cmdActive = ref(0)
const cmdInput = ref<HTMLInputElement | null>(null)

const pageItems: CmdItem[] = allItems.map((i) => ({
  key: i.path,
  label: i.label,
  desc: i.desc,
  icon: i.icon,
  group: groups.find((g) => g.items.some((x) => x.path === i.path))?.name || '工具',
  run: () => go(i.path),
}))
const actionItems: CmdItem[] = [
  { key: 'act:theme', label: '切换主题', desc: '深色 / 浅色 / 跟随系统', icon: 'spark', group: '快捷操作', run: toggleTheme },
  { key: 'act:rail', label: '展开 / 收起侧栏', desc: '切换侧栏宽度', icon: 'more', group: '快捷操作', run: toggleRail },
  { key: 'act:refresh', label: '刷新当前页', desc: '重新载入当前视图', icon: 'more', group: '快捷操作', run: () => router.go(0) },
]
const allCmd = [...actionItems, ...pageItems]
const cmdResults = computed(() => {
  const q = cmdQuery.value.trim().toLowerCase()
  if (!q) return allCmd
  return allCmd.filter((i) => `${i.label} ${i.desc} ${i.group}`.toLowerCase().includes(q))
})
watch(cmdQuery, () => { cmdActive.value = 0 })

function openCmd() {
  cmdOpen.value = true
  cmdQuery.value = ''
  cmdActive.value = 0
  nextTick(() => cmdInput.value?.focus())
}
function closeCmd() { cmdOpen.value = false }
function runCmd(item?: CmdItem) {
  if (!item) return
  closeCmd()
  item.run()
}
function onKeydown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault()
    cmdOpen.value ? closeCmd() : openCmd()
    return
  }
  if (!cmdOpen.value) return
  if (e.key === 'Escape') { e.preventDefault(); closeCmd() }
  else if (e.key === 'ArrowDown') { e.preventDefault(); cmdActive.value = Math.min(cmdActive.value + 1, cmdResults.value.length - 1) }
  else if (e.key === 'ArrowUp') { e.preventDefault(); cmdActive.value = Math.max(cmdActive.value - 1, 0) }
  else if (e.key === 'Enter') { e.preventDefault(); runCmd(cmdResults.value[cmdActive.value]) }
}
watch(cmdOpen, (open) => { if (!moreOpen.value) document.body.style.overflow = open ? 'hidden' : '' })
onMounted(() => document.addEventListener('keydown', onKeydown))
onUnmounted(() => {
  document.removeEventListener('keydown', onKeydown)
  document.body.style.overflow = ''
})
</script>

<template>
  <div class="xr-shell" :class="{ 'rail-open': railOpen }">
    <!-- 侧栏：logo / 分组导航 / 底部快捷 -->
    <aside class="xr-rail">
      <a class="xr-logo" href="/" @click.prevent="go('/')">
        <span class="xr-logo-mark">H</span>
        <span class="xr-logo-text">
          {{ panelTitle || 'Happy Relay' }}
          <small>MODEL RELAY</small>
        </span>
      </a>

      <nav class="xr-nav">
        <template v-for="g in groups" :key="g.name">
          <div class="xr-nav-sec"><span>{{ g.name }}</span></div>
          <a
            v-for="item in g.items"
            :key="item.path"
            class="xr-item"
            :class="{ active: route.path === item.path }"
            :title="item.desc"
            href="#"
            @click.prevent="go(item.path)"
          >
            <NavIcon :name="item.icon" />
            <span class="xr-label">{{ item.label }}</span>
          </a>
        </template>
      </nav>

      <div class="xr-rail-foot">
        <button class="xr-item" type="button" :title="`主题：${themeLabel(prefs.theme)}`" @click="toggleTheme">
          <NavIcon name="spark" />
          <span class="xr-label">{{ themeLabel(prefs.theme) }}</span>
        </button>
        <button class="xr-item" type="button" :title="railOpen ? '收起侧栏' : '展开侧栏'" @click="toggleRail">
          <NavIcon name="more" />
          <span class="xr-label">{{ railOpen ? '收起侧栏' : '展开侧栏' }}</span>
        </button>
      </div>
    </aside>

    <!-- 主区 -->
    <div class="xr-main">
      <header class="xr-topbar">
        <button class="xr-icon-btn" type="button" title="菜单" @click="toggleRail">
          <NavIcon name="more" />
        </button>
        <div class="xr-crumb">
          {{ currentItem?.label || '概览' }}
          <small>{{ currentGroup }}</small>
        </div>
        <div class="xr-spacer" />
        <button class="topbar-search" type="button" title="搜索页面与操作 (Ctrl+K)" @click="openCmd">
          <NavIcon name="search" />
          <span>搜索功能</span>
          <kbd class="cmd-kbd">Ctrl K</kbd>
        </button>
        <span class="topbar-status"><span class="status-pulse" />运行中</span>
        <button class="xr-icon-btn" type="button" title="切换主题" @click="toggleTheme">
          <NavIcon name="spark" />
        </button>
      </header>
      <main class="xr-content"><slot /></main>
    </div>

    <!-- 移动端底栏 -->
    <nav class="tabbar">
      <button
        v-for="t in tabs"
        :key="t.path"
        type="button"
        class="tabbar-item"
        :class="{ active: route.path === t.path }"
        @click="go(t.path)"
      >
        <NavIcon :name="t.icon" />
        <span>{{ t.label }}</span>
      </button>
      <button type="button" class="tabbar-item" :class="{ active: moreOpen }" @click="moreOpen = !moreOpen">
        <NavIcon name="more" />
        <span>更多</span>
      </button>
    </nav>

    <!-- 移动端「更多」抽屉 -->
    <Transition name="sheet">
      <div v-if="moreOpen" class="sheet-mask" @click.self="moreOpen = false">
        <div class="sheet">
          <div class="sheet-handle" />
          <div class="sheet-title">全部功能</div>
          <div class="more-grid">
            <button
              v-for="item in moreItems"
              :key="item.path"
              type="button"
              class="more-item"
              :class="{ active: route.path === item.path }"
              @click="go(item.path)"
            >
              <NavIcon :name="item.icon" />
              <span>{{ item.label }}</span>
            </button>
          </div>
          <button class="btn btn-block" style="margin-top: 14px" @click="openCmd">搜索全部功能</button>
          <button class="btn btn-block" style="margin-top: 8px" @click="toggleTheme">
            切换主题（{{ themeLabel(prefs.theme) }}）
          </button>
          <button class="btn btn-block" style="margin-top: 8px" @click="moreOpen = false">关闭</button>
        </div>
      </div>
    </Transition>

    <!-- 全局命令面板 -->
    <Teleport to="body">
      <Transition name="cmd">
        <div v-if="cmdOpen" class="cmd-mask" @click.self="closeCmd">
          <div class="cmd-box" role="dialog" aria-label="命令面板">
            <div class="cmd-search">
              <NavIcon name="search" />
              <input
                ref="cmdInput"
                v-model="cmdQuery"
                type="text"
                placeholder="搜索页面、功能或操作…"
                autocomplete="off"
                spellcheck="false"
                @keydown.down.prevent="cmdActive = Math.min(cmdActive + 1, cmdResults.length - 1)"
                @keydown.up.prevent="cmdActive = Math.max(cmdActive - 1, 0)"
              />
              <kbd class="cmd-kbd">ESC</kbd>
            </div>
            <div class="cmd-list">
              <template v-if="cmdResults.length">
                <button
                  v-for="(item, idx) in cmdResults"
                  :key="item.key"
                  type="button"
                  class="cmd-item"
                  :class="{ hi: idx === cmdActive }"
                  @mouseenter="cmdActive = idx"
                  @click="runCmd(item)"
                >
                  <span class="cmd-ic"><NavIcon :name="item.icon" /></span>
                  <span class="cmd-meta">
                    <b>{{ item.label }}</b>
                    <small>{{ item.desc }}</small>
                  </span>
                  <span class="cmd-kbd">{{ item.group }}</span>
                </button>
              </template>
              <div v-else class="cmd-empty">没有匹配的功能，换个关键词试试</div>
            </div>
            <div class="cmd-foot">
              <span><kbd class="cmd-kbd">↑↓</kbd> 选择</span>
              <span><kbd class="cmd-kbd">↵</kbd> 打开</span>
              <span><kbd class="cmd-kbd">esc</kbd> 关闭</span>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
