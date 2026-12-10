// ============================================================================
// 建模套件 · 从「模型库候选」到「对外模型」的单一算法源
// ----------------------------------------------------------------------------
// 聚合（把同一模型在 N 个渠道上的写法收敛成一个对外模型，绑定多上游做故障转移）
// 这件事以前只写在 Models.vue 的快速建模里，模型库页要做同样的判断时只能抄一遍。
// 抄一遍的代价不是代码量，而是**两个页面给出不同的聚合结果**——用户在库里看到的
// 「可聚合 12 个」和模型页算出的「可聚合 9 个」对不上，比没有这个功能更糟。
//
// 所以这里只放算法，不放状态：
//   · aggregateGroups()  模型库 + 渠道 + 已有模型 → 聚合族列表（含「已存在·可补齐」判断）
//   · groupInputs()      聚合族 → 模型的上游输入列表（顺序即优先级）
//   · mergedInputs()     往已有模型上补齐上游，保留用户原有顺序
//   · aggregatePayload() 聚合族 → 新建对外模型的请求体
//   · singlePayload()    单条库条目 → 对外模型（明细视图的「建模」）
// ============================================================================

import type { CatalogModel, Model, ModelInput, Provider } from './api'
import { displayModelName, detectVendor, normalizeModelId } from './vendor'

/** 聚合族里的一条上游：一个「渠道 + 上游模型名」组合。 */
export interface AggregateUpstream {
  provider_id: number
  provider_name: string
  provider_kind: string
  /** 上游模型名，调用时必须原样透传，不要用归一化后的名字 */
  upstream_name: string
  input_modalities: string[]
  output_modalities: string[]
  context_length: number
}

/** 聚合族：一个建议的对外模型，以及它在各渠道上的全部上游。 */
export interface AggregateGroup {
  /** 稳定键：能力 + 归一化模型名，用于 v-for key 与选中状态 */
  key: string
  /** 建议的对外模型名（最干净的写法） */
  name: string
  capability: string
  /** 厂商 key，交给 VendorLogo 上色 */
  vendor: string
  upstreams: AggregateUpstream[]
  /** 已有同名对外模型时指向它，聚合动作退化为「补齐上游」 */
  existing?: Model
  /** 已有模型还缺几条上游；没 existing 时等于 upstreams.length */
  missing: number
  contextMax: number
  contextMin: number
  /** 默认是否勾选（只勾有明确收益的族） */
  selected: boolean
}

/**
 * nameScore 越小越「干净」：没有组织前缀、没有版本尾巴、名字短的优先当对外名。
 * 例：meta/llama-3.1-70b-instruct（120.22） < llama-3.1-70b-instruct（20.18） < llama-3.1-70b（10.11）
 */
export function nameScore(name: string): number {
  let s = 0
  if (name.includes('/')) s += 100
  if (/-(instruct|chat|preview|latest)$/i.test(name)) s += 20
  return s + name.length / 100
}

/** 一个族里是否出现了「同名但模态不一致」的上游（聚合前要提示）。 */
export function modalityConflict(g: AggregateGroup): boolean {
  if (g.upstreams.length < 2) return false
  const sig = (u: AggregateUpstream) => [...(u.input_modalities || [])].sort().join(',')
  return new Set(g.upstreams.map(sig)).size > 1
}

/**
 * 把模型库候选按「能力 + 归一化模型名」聚合成族。
 *
 * 只统计**渠道启用 + 条目可用**的组合：禁用的渠道聚合进来只会让对外模型
 * 多一条永远失败的上游，反而拉低成功率。
 */
export function aggregateGroups(
  catalog: CatalogModel[],
  providers: Provider[],
  models: Model[],
): AggregateGroup[] {
  const enabledProviders = new Map(providers.filter((p) => p.enabled).map((p) => [p.id, p]))
  const buckets = new Map<string, AggregateGroup>()

  for (const c of catalog) {
    if (!c.enabled) continue
    const p = enabledProviders.get(c.provider_id)
    if (!p) continue
    const normalized = normalizeModelId(c.model_id)
    if (!normalized) continue
    const key = `${c.capability}::${normalized}`

    let g = buckets.get(key)
    if (!g) {
      g = {
        key,
        name: displayModelName(c.model_id),
        capability: c.capability,
        vendor: detectVendor(c.model_id, p.name, p.kind).key,
        upstreams: [],
        missing: 0,
        contextMax: 0,
        contextMin: 0,
        selected: false,
      }
      buckets.set(key, g)
    }
    if (nameScore(c.model_id) < nameScore(g.name)) g.name = displayModelName(c.model_id)

    if (!g.upstreams.some((u) => u.provider_id === c.provider_id && u.upstream_name === c.model_id)) {
      g.upstreams.push({
        provider_id: c.provider_id,
        provider_name: p.name,
        provider_kind: p.kind,
        upstream_name: c.model_id,
        input_modalities: c.input_modalities || [],
        output_modalities: c.output_modalities || [],
        context_length: c.context_length || 0,
      })
    }
  }

  // 已存在的同名对外模型：标记出来，聚合时只补上游、不重复创建。
  const byName = new Map(models.map((m) => [m.name.toLowerCase(), m]))
  for (const g of buckets.values()) {
    g.existing = byName.get(g.name.toLowerCase())
    g.missing = g.existing
      ? g.upstreams.filter(
          (u) =>
            !g.existing!.inputs?.some(
              (i) => i.provider_id === u.provider_id && i.upstream_name === u.upstream_name,
            ),
        ).length
      : g.upstreams.length
    const ctx = g.upstreams.map((u) => u.context_length).filter((n) => n > 0)
    g.contextMax = ctx.length ? Math.max(...ctx) : 0
    g.contextMin = ctx.length ? Math.min(...ctx) : 0
    // 默认只勾「多上游聚合」和「已有同名模型但缺上游」这两种有明确收益的；
    // 单上游模型默认不建——一口气生成几十个单上游模型等于把模型页塞满。
    // 「已完整」的族一律不预勾：聚合过一次之后还留着勾选，条上会显示
    // 「已选 6 族 · 将变更 4 个」，用户会怀疑按钮算错了。
    const changeable = !g.existing || g.missing > 0
    g.selected =
      changeable && g.capability === 'chat' && (g.upstreams.length >= 2 || (!!g.existing && g.missing > 0))
  }

  return [...buckets.values()].sort(
    (a, b) => b.upstreams.length - a.upstreams.length || a.name.localeCompare(b.name),
  )
}

/** 聚合族 → 上游输入列表。顺序 = 用户看到的渠道顺序 = 故障转移优先级。 */
export function groupInputs(g: AggregateGroup): ModelInput[] {
  return g.upstreams.map((u) => ({
    provider_id: u.provider_id,
    upstream_name: u.upstream_name,
    input_modalities: u.input_modalities,
    output_modalities: u.output_modalities,
  }))
}

/** 往已有模型上补齐上游：保留用户已有顺序与权重，只把缺的接在末尾。 */
export function mergedInputs(existing: Model, g: AggregateGroup): ModelInput[] {
  const inputs = [...(existing.inputs || [])]
  for (const u of g.upstreams) {
    if (!inputs.some((i) => i.provider_id === u.provider_id && i.upstream_name === u.upstream_name)) {
      inputs.push({
        provider_id: u.provider_id,
        upstream_name: u.upstream_name,
        input_modalities: u.input_modalities,
        output_modalities: u.output_modalities,
      })
    }
  }
  return inputs
}

/** 聚合族 → 新建对外模型的请求体（failover：第一条优先，失败换下一条）。 */
export function aggregatePayload(g: AggregateGroup): Partial<Model> {
  return {
    id: 0,
    name: g.name,
    upstream_name: g.upstreams[0]?.upstream_name || '',
    capability: g.capability,
    enabled: true,
    remark: '',
    inputs: groupInputs(g),
    config: {
      route_strategy: 'failover',
      context_length: g.contextMax,
    },
  } as Partial<Model>
}

/** 单条库条目 → 对外模型。对外名默认用干净写法，可传入自定义名。 */
export function singlePayload(c: CatalogModel, name?: string): Partial<Model> {
  return {
    id: 0,
    name: (name || displayModelName(c.model_id)).trim(),
    upstream_name: c.model_id,
    capability: c.capability,
    enabled: true,
    remark: '',
    inputs: [
      {
        provider_id: c.provider_id,
        upstream_name: c.model_id,
        input_modalities: c.input_modalities || [],
        output_modalities: c.output_modalities || [],
      },
    ],
    config: {
      route_strategy: 'failover',
      context_length: c.context_length || 0,
    },
  } as Partial<Model>
}

/** 聚合族的「收益」文案：让用户知道点下去会发生什么。 */
export function groupOutcome(g: AggregateGroup): 'create' | 'fill' | 'complete' {
  if (!g.existing) return 'create'
  return g.missing > 0 ? 'fill' : 'complete'
}
