// 模型编辑弹窗：表单状态、折叠区、校验与保存。
// 这块是页面里最重的逻辑（原来 ~400 行），抽出来后页面只剩「打开 / 保存 / 删除」。
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { api, type Model, type ModelInput, type Provider, type VideoPreset } from '../../api'
import { models, providers, state, toast } from '../../store'
import { reasoningLevelLabel, reasoningSummary, REASONING_LEVELS } from '../../reasoning'
import { prettyJSON } from '../../utils'
import { blankForm, buildModelPayload, formFromModel, isSpecEmpty, type ModelForm } from './types'

export function useModelEditor(onSaved: () => Promise<void> | void) {
  const editing = ref(false)
  const saving = ref(false)

  const form = reactive<ModelForm>(blankForm(providers.value[0]?.id ?? 0))

  const capabilities = computed(
    () =>
      state.meta?.capabilities || [
        { value: 'chat', label: '文本对话' },
        { value: 'image', label: '图片生成' },
        { value: 'video', label: '视频生成' },
        { value: 'embedding', label: '文本向量' },
      ],
  )

  const presets = computed<VideoPreset[]>(() => state.meta?.video_presets || [])

  // editingSpec 是正在编辑的模型当前被识别出的思考能力，用于回显判定依据。
  const editingSpec = computed(() => models.value.find((m) => m.id === form.id)?.reasoning)

  // 默认档位的可选项跟着「支持的档位」走，避免选出模型不接受的档。
  const defaultLevelOptions = computed(() => {
    const allowed =
      form.reasoningMode === 'manual' && form.reasoningLevels.length
        ? form.reasoningLevels
        : editingSpec.value?.levels || REASONING_LEVELS.map((l) => l.id)
    // 声明恒开后 off 不可能生效，别让它出现在默认值里。
    return REASONING_LEVELS.filter(
      (l) => allowed.includes(l.id) && !(form.reasoningAlwaysOn && l.id === 'off'),
    ).map((l) => ({ id: l.id, label: reasoningLevelLabel(l.id) }))
  })

  // 勾上「恒开」就把 off 从选择里摘掉：留着它只会让人以为还能关。
  watch(
    () => form.reasoningAlwaysOn,
    (on) => {
      if (!on) return
      form.reasoningLevels = form.reasoningLevels.filter((l) => l !== 'off')
      if (form.reasoningDefault === 'off') form.reasoningDefault = ''
    },
  )

  // currentContext 展示该模型当前生效的上下文窗口：
  // 优先用表单里填写的值，其次是模型库探测值（都没填时后端还会按模型名推断）。
  const currentContext = computed(() => {
    const typed = Number(form.context_length)
    if (typed > 0) return Math.round(typed)
    return models.value.find((m) => m.id === form.id)?.catalog_context_length || 0
  })

  const boundProviders = computed<Provider[]>(() =>
    form.inputs
      .map((i) => providers.value.find((p) => p.id === i.provider_id))
      .filter((p): p is Provider => !!p),
  )

  const hasTemplateProvider = computed(() => boundProviders.value.some((p) => p.kind === 'template'))
  const needChat = computed(() => hasTemplateProvider.value && form.capability === 'chat')
  const needImage = computed(() => hasTemplateProvider.value && form.capability === 'image')
  const needVideo = computed(() => form.capability === 'video')

  // ---------- 编辑弹窗：进阶区块折叠 ----------
  // 只有「名字 + 渠道」是必经路径；路由 / 思考 / 限费 / 模板默认收起，
  // 摘要行实时显示当前配置，用户不用展开也知道里面是什么状态。
  const folds = reactive({ route: false, reasoning: false, limits: false, template: false })
  const folded = (key: keyof typeof folds) => `ef-fold-h${folds[key] ? ' open' : ''}`

  const hasTemplates = computed(
    () =>
      needChat.value ||
      needImage.value ||
      needVideo.value ||
      (presets.value.length > 0 && form.capability === 'video'),
  )

  const reasoningFoldSummary = computed(() => {
    if (form.reasoningMode === 'off') return '不支持思考'
    if (form.reasoningMode === 'manual')
      return `手动 · ${form.reasoningLevels.length} 个档位${form.reasoningDefault ? ' · 默认 ' + reasoningLevelLabel(form.reasoningDefault) : ''}`
    return `自动识别 · ${reasoningSummary(editingSpec.value) || '未识别出思考能力'}`
  })

  const limitsFoldSummary = computed(() => {
    const parts: string[] = []
    if (form.system_prompt.trim()) parts.push('系统提示')
    if (form.defaultsText.trim() && form.defaultsText.trim() !== '{}') parts.push('默认参数')
    if (Number(form.rpm) > 0 || Number(form.tpm) > 0) parts.push('限流')
    if (
      Number(form.price_in) > 0 ||
      Number(form.price_out) > 0 ||
      Number(form.price_image) > 0 ||
      Number(form.price_cache_read) > 0 ||
      Number(form.price_cache_write) > 0
    )
      parts.push('计费')
    return parts.length ? parts.join(' · ') : '未配置'
  })

  const strategyText = (s: string): string =>
    ({ failover: '主备切换', round_robin: '轮询', random: '随机', weighted: '加权轮转' })[s] || s

  const tierLabelByValue = (v: string): string => ({ light: '轻量', standard: '标准', pro: '强力' })[v] || v

  const routeFoldSummary = computed(() => {
    const parts: string[] = [strategyText(form.route_strategy)]
    if (form.tier) parts.push(tierLabelByValue(form.tier))
    if (Number(form.context_length) > 0) parts.push(`上下文 ${form.context_length}`)
    return parts.join(' · ')
  })

  // 校验失败时：展开对应折叠区 → 滚动定位 → 聚焦到出错字段。
  const nameEl = ref<HTMLInputElement | null>(null)
  const upstreamEl = ref<HTMLElement | null>(null)
  const defaultsEl = ref<HTMLTextAreaElement | null>(null)

  function focusField(el: HTMLElement | null) {
    nextTick(() => {
      el?.scrollIntoView({ block: 'center', behavior: 'smooth' })
      if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement)
        el.focus({ preventScroll: true })
    })
  }

  function resetFolds() {
    // 右栏默认全展开：配置项一眼可见，想要清爽可以手动收起。
    folds.route = true
    folds.reasoning = true
    folds.limits = true
    folds.template = true
  }

  function ensureSpecs() {
    if (hasTemplateProvider.value && form.capability === 'chat' && !form.config.chat) form.config.chat = {}
    if (hasTemplateProvider.value && form.capability === 'image' && !form.config.image) form.config.image = {}
    if (form.capability === 'video') {
      if (!form.config.video) form.config.video = {}
      if (!form.config.video_query) form.config.video_query = {}
    }
  }

  watch([hasTemplateProvider, () => form.capability], ensureSpecs)

  function addInput() {
    if (!providers.value.length) {
      toast('请先在「渠道」里创建上游', 'error')
      return
    }
    const used = new Set(form.inputs.map((i) => i.provider_id))
    const next = providers.value.find((p) => !used.has(p.id)) || providers.value[0]
    form.inputs.push({ provider_id: next.id, upstream_name: '', input_modalities: [] })
  }

  function moveInput(index: number, delta: number) {
    const target = index + delta
    if (target < 0 || target >= form.inputs.length) return
    const arr = form.inputs
    const tmp = arr[index]
    arr[index] = arr[target]
    arr[target] = tmp
  }

  function onProviderChange(input: ModelInput) {
    // 换了渠道，上游模型名一般也要换，交给用户重新选。
    input.upstream_name = ''
  }

  function openCreate() {
    if (!providers.value.length) {
      toast('请先在「渠道」里创建上游', 'error')
      return
    }
    Object.assign(form, blankForm(providers.value[0]?.id ?? 0))
    form.config = { chat: {}, image: {}, video: {}, video_query: {} }
    ensureSpecs()
    resetFolds()
    editing.value = true
  }

  function openEdit(m: Model) {
    Object.assign(form, formFromModel(m, { prettyJSON }))
    ensureSpecs()
    resetFolds()
    editing.value = true
  }

  async function save() {
    const built = buildModelPayload(form, {
      needChat: needChat.value,
      needImage: needImage.value,
      needVideo: needVideo.value,
    })
    if (!built.ok) {
      if (built.focus === 'name') focusField(nameEl.value)
      else if (built.focus === 'upstream') focusField(upstreamEl.value)
      else {
        folds.limits = true
        focusField(defaultsEl.value)
      }
      toast(built.reason, 'error')
      return
    }
    saving.value = true
    try {
      await api.saveModel(built.payload)
      toast('模型已保存')
      editing.value = false
      await onSaved()
    } catch (e: any) {
      toast(e.message || '保存失败', 'error')
    } finally {
      saving.value = false
    }
  }

  return {
    editing,
    saving,
    form,
    capabilities,
    presets,
    editingSpec,
    defaultLevelOptions,
    currentContext,
    boundProviders,
    hasTemplateProvider,
    needChat,
    needImage,
    needVideo,
    folds,
    folded,
    hasTemplates,
    reasoningFoldSummary,
    limitsFoldSummary,
    routeFoldSummary,
    nameEl,
    upstreamEl,
    defaultsEl,
    focusField,
    addInput,
    moveInput,
    onProviderChange,
    openCreate,
    openEdit,
    save,
    ensureSpecs,
    strategyText,
    tierLabelByValue,
    isSpecEmpty,
  }
}
