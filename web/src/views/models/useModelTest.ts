// 模型的连通性测试：整模测试 + 指定上游测试。
// 两者都是「就地更新一条状态」，所以共用一份 readonly 快照式 state。
import { ref } from 'vue'
import { api, type Model, type ModelInput } from '../../api'
import { providers, toast } from '../../store'

export function useModelTest() {
  // ---------- 一键连通测试 ----------
  // 走调试台入口对模型发一条最小请求，验证「对外模型 → 上游 → 密钥」整条链路，
  // 并回显实际命中的渠道与耗时。仅支持 chat（image 会真实出图、花钱，留去调试台试）。
  const testResults = ref<
    Record<string, { state: 'running' | 'ok' | 'fail'; ms?: number; provider?: string; error?: string }>
  >({})

  async function testModel(m: Model) {
    const cur = testResults.value[m.name]
    if (cur?.state === 'running') return
    if (m.capability !== 'chat') {
      toast('一键测试目前只支持文本模型，其他能力请去调试台手动试', 'error')
      return
    }
    testResults.value = { ...testResults.value, [m.name]: { state: 'running' } }
    const started = performance.now()
    try {
      const res = await api.playgroundChat({
        model: m.name,
        stream: false,
        messages: [{ role: 'user', content: 'ping' }],
        max_tokens: 8,
      })
      testResults.value = {
        ...testResults.value,
        [m.name]: {
          state: 'ok',
          ms: Math.round(performance.now() - started),
          provider: res?.provider || '',
        },
      }
    } catch (e: any) {
      testResults.value = {
        ...testResults.value,
        [m.name]: {
          state: 'fail',
          ms: Math.round(performance.now() - started),
          error: e.message || '测试失败',
        },
      }
    }
  }

  function testTip(m: Model): string {
    const r = testResults.value[m.name]
    if (!r) return '发一条 ping 验证整条链路'
    if (r.state === 'running') return '测试中…'
    if (r.state === 'ok') return `命中 ${r.provider || '上游'} · ${r.ms} ms`
    return r.error || '测试失败'
  }

  // ---------- 指定上游测试：上游列里的每个 chip 可单独点击测连通 ----------
  // 跳过调度/熔断/画像直打该渠道，逐上游排查「哪个号不通」。
  const upTestResults = ref<
    Record<string, { state: 'running' | 'ok' | 'fail'; ms?: number; error?: string }>
  >({})

  function upTestKey(m: Model, inp: ModelInput): string {
    return `${m.id}:${inp.provider_id}:${inp.upstream_name}`
  }

  function upTestState(m: Model, inp: ModelInput) {
    return upTestResults.value[upTestKey(m, inp)]
  }

  function inputLabel(inp: ModelInput): string {
    const pname = providers.value.find((p) => p.id === inp.provider_id)?.name || `#${inp.provider_id}`
    return inp.upstream_name ? `${pname} · ${inp.upstream_name}` : pname
  }

  function upTestTip(m: Model, inp: ModelInput): string {
    const r = upTestState(m, inp)
    const label = inputLabel(inp)
    if (!r) return `单独测试上游「${label}」`
    if (r.state === 'running') return `正在测试「${label}」…`
    if (r.state === 'ok') return `「${label}」测试通过（${r.ms} ms）`
    return `「${label}」测试失败：${r.error || '未知错误'}`
  }

  async function testUpstream(m: Model, inp: ModelInput) {
    const key = upTestKey(m, inp)
    if (upTestResults.value[key]?.state === 'running') return
    upTestResults.value = { ...upTestResults.value, [key]: { state: 'running' } }
    const started = performance.now()
    try {
      await api.testModelUpstream(m.id, inp.provider_id)
      const ms = Math.round(performance.now() - started)
      upTestResults.value = { ...upTestResults.value, [key]: { state: 'ok', ms } }
      toast(`「${inputLabel(inp)}」测试通过（${ms} ms）`, 'success')
    } catch (e: any) {
      const ms = Math.round(performance.now() - started)
      upTestResults.value = {
        ...upTestResults.value,
        [key]: { state: 'fail', ms, error: e.message || '测试失败' },
      }
      toast(`「${inputLabel(inp)}」测试失败：${e.message || '未知错误'}`, 'error')
    }
  }

  return {
    testResults,
    testModel,
    testTip,
    upTestResults,
    upTestKey,
    upTestState,
    upTestTip,
    inputLabel,
    testUpstream,
  }
}
