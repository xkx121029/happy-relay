<script setup lang="ts">
// 厂商徽标：优先用本地打包的官方品牌 SVG（@lobehub/icons-static-svg，随 go:embed 离线可用）；
// 没有官方 logo 的厂商回退到内联简笔标记，再不行用首字母。
// 不依赖外链图片、不受网络影响、也不会被 Cloudflare 拦。
import { computed, ref, watch } from 'vue'
import { detectVendor, monogramOf, vendorByKey } from '../vendor'

const props = withDefaults(
  defineProps<{
    /** 模型名（识别厂商的主依据） */
    name?: string
    /** 渠道名（模型名认不出时的第二依据） */
    provider?: string
    /** 渠道类型（workbuddy 之类） */
    kind?: string
    /** 直接指定厂商 key，跳过识别 */
    vendor?: string
    size?: 'xs' | 'sm' | 'md' | 'lg'
    /** 是否显示厂商名（只在大尺寸下有意义） */
    label?: boolean
  }>(),
  { size: 'sm', label: false },
)

const v = computed(() => (props.vendor ? vendorByKey(props.vendor) : detectVendor(props.name, props.provider, props.kind)))

// 厂商 key → /logos/ 下的官方 SVG 文件名（不含 .svg）；不在表里的保留简笔标记。
const OFFICIAL: Record<string, string> = {
  openai: 'openai',
  anthropic: 'claude-color',
  google: 'gemini-color',
  deepseek: 'deepseek-color',
  qwen: 'qwen-color',
  zhipu: 'zhipu-color',
  moonshot: 'kimi',
  bytedance: 'volcengine-color',
  tencent: 'hunyuan',
  baidu: 'baiducloud-color',
  mistral: 'mistral-color',
  xai: 'xai',
  nvidia: 'nvidia-color',
  iflytek: 'spark',
  minimax: 'minimax-color',
  stepfun: 'stepfun',
  meta: 'meta-color',
  cohere: 'cohere-color',
  perplexity: 'perplexity-color',
  baichuan: 'baichuan-color',
  workbuddy: 'workbuddy-color',
}
const officialSrc = computed(() => OFFICIAL[v.value.key] ? `/logos/${OFFICIAL[v.value.key]}.svg` : '')
const broken = ref(false)
watch(officialSrc, () => { broken.value = false })

// 简笔标记：都以 24×24 为画布、用 currentColor，方便统一涂色。
const GLYPHS: Record<string, string> = {
  openai:
    '<path d="M12 3.2 19 7.2v9.6L12 20.8 5 16.8V7.2z" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/><circle cx="12" cy="12" r="2.5" fill="currentColor"/>',
  anthropic:
    '<g stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><path d="M12 3.8v16.4M4.9 7.9l14.2 8.2M19.1 7.9 4.9 16.1"/></g>',
  google:
    '<path d="M12 2.6l2.1 6.4 6.3 2-6.3 2.1L12 21.4l-2.1-8.3L3.6 11l6.3-2z" fill="currentColor"/>',
  deepseek:
    '<path d="M3.6 14.6c2.6 0 3.6-2.2 5.5-3.4 1.4-.9 3-.6 4.2.5l3 2.6c1.1 1 2.6 1 3.7.1" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/><circle cx="7.4" cy="9.1" r="1.5" fill="currentColor"/>',
  qwen:
    '<path d="M12 3.7l7.1 4.1v8.4L12 20.3 4.9 16.2V7.8z" fill="currentColor" opacity="0.95"/><path d="M9.5 15.3 14.8 8.7" stroke="#fff" stroke-width="1.9" stroke-linecap="round"/>',
  zhipu:
    '<path d="M12 3l2.6 6.4L21 12l-6.4 2.6L12 21l-2.6-6.4L3 12l6.4-2.6z" fill="currentColor"/>',
  moonshot:
    '<path d="M15.7 3.5a8.6 8.6 0 1 0 4.8 12.3 7 7 0 0 1-4.8-12.3z" fill="currentColor"/>',
  bytedance:
    '<g stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M6 8.6v6.8M12 5.6v12.8M18 10.1v3.8"/></g>',
  tencent:
    '<g fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M9.2 8.3a5 5 0 1 1 0 7.4"/><path d="M13.6 6.4a6.5 6.5 0 1 1 0 11.2"/></g>',
  meta:
    '<path d="M3.5 12.5c0-3 1.6-5.1 3.6-5.1 2.4 0 3.6 2.7 5 4.9 1.4 2.2 2.6 3.4 4 3.4 1.7 0 3-1.6 3-4s-1.3-4-3-4c-1.5 0-2.6 1.3-4 3.4" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>',
  mistral:
    '<g fill="currentColor"><rect x="3.6" y="6" width="16.8" height="3" rx="0.6"/><rect x="6.6" y="10.5" width="10.8" height="3" rx="0.6"/><rect x="9.6" y="15" width="4.8" height="3" rx="0.6"/></g>',
  xai: '<g stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M5.2 5.2 18.8 18.8M18.8 5.2 5.2 18.8"/></g>',
  microsoft:
    '<g fill="currentColor"><rect x="4" y="4" width="7" height="7" rx="0.6"/><rect x="13" y="4" width="7" height="7" rx="0.6"/><rect x="4" y="13" width="7" height="7" rx="0.6"/><rect x="13" y="13" width="7" height="7" rx="0.6"/></g>',
  nvidia:
    '<path d="M3.8 11.8c0-4.5 3.7-8.1 8.2-8.1s8.2 3.6 8.2 8.1" fill="none" stroke="currentColor" stroke-width="1.8"/><circle cx="12" cy="13.6" r="2.7" fill="currentColor"/><path d="M4 16h16" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/>',
  iflytek:
    '<path d="M12 3.6l2.5 5.4 5.9.7-4.4 4 1.2 5.8L12 16.6 6.8 19.5 8 13.7l-4.4-4 5.9-.7z" fill="currentColor"/>',
  minimax:
    '<path d="M4.8 18.2V6.6l7.2 7 7.2-7v11.6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>',
  stepfun:
    '<g fill="currentColor"><rect x="4" y="14" width="4.4" height="6" rx="1"/><rect x="9.8" y="10" width="4.4" height="10" rx="1"/><rect x="15.6" y="5.5" width="4.4" height="14.5" rx="1"/></g>',
  cohere:
    '<path d="M15.9 5.7a7.4 7.4 0 1 0 0 12.6" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"/>',
  '01ai':
    '<g stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M5.2 5.4l6 6.7v6.5M18.8 5.4l-6 6.6"/></g>',
  baichuan:
    '<g stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M6.6 5.6v12.8M12 5.6v12.8M17.4 5.6v12.8"/></g>',
  perplexity:
    '<g stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><path d="M12 3.8v16.4M4.7 8.3 12 14l7.3-5.7M4.7 15.7 12 10l7.3 5.7"/></g>',
  workbuddy:
    '<path d="M4.6 6.6 8 17.4l4-8.6 4 8.6 3.4-10.8" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>',
  // 认不出厂商：四点，明确是「未知」而不是某家的 logo
  unknown:
    '<g fill="currentColor"><circle cx="12" cy="7.5" r="1.6"/><circle cx="12" cy="16.5" r="1.6"/><circle cx="7.5" cy="12" r="1.6"/><circle cx="16.5" cy="12" r="1.6"/></g>',
}

const glyph = computed(() => GLYPHS[v.value.key] || '')
const mono = computed(() => monogramOf(props.name || props.provider || v.value.label))
const style = computed(() =>
  officialSrc.value && !broken.value
    ? { background: '#eef1f5', color: '#1f2430' }
    : { background: `linear-gradient(145deg, ${v.value.from}, ${v.value.to})`, color: v.value.ink },
)
</script>

<template>
  <span
    class="vlogo"
    :class="[`vlogo-${props.size}`, { 'is-official': officialSrc && !broken }]"
    :style="style"
    :title="v.label"
  >
    <img
      v-if="officialSrc && !broken"
      :src="officialSrc"
      :alt="v.label"
      loading="lazy"
      @error="broken = true"
    />
    <svg v-else-if="glyph" viewBox="0 0 24 24" aria-hidden="true"><g v-html="glyph" /></svg>
    <span v-else class="vlogo-mono">{{ mono }}</span>
  </span>
  <span v-if="props.label" class="vlogo-label">{{ v.label }}</span>
</template>

<style>
/* 官方 logo 的浅色瓷片底：黑白单色 SVG 在深浅主题下都清晰 */
.vlogo.is-official {
  box-shadow: inset 0 0 0 1px rgba(15, 23, 42, 0.08), 0 1px 2px rgba(0, 0, 0, 0.08);
}
.vlogo.is-official img {
  width: 78%;
  height: 78%;
  object-fit: contain;
  display: block;
}
</style>
