#!/usr/bin/env node
// 中转站流式工具调用验收脚本。
//
// 用法：
//   node check-relay.mjs <base> <key> <model> [model...]
//   例：node check-relay.mjs https://model.iepose.cn/v1 sk-xxx wb-u deepseek-v4.1-flash auto
//
// 检查项（与 OpenAI 规范对齐）：
//   1. style=incremental —— 每帧 arguments 只能是「自上一帧以来新增的片段」，
//      不能是「到目前为止的完整 JSON」。判定方法：若某帧的内容以上一次累计值为
//      前缀且更长，说明它在重发前缀（累加快照），直接判 FAIL。
//   2. finish_reason 是 tool_calls
//   3. 各 index 的帧按顺序拼接后 JSON.parse 成功，且字段齐全
//   4. 响应以 data: [DONE] 收尾
//   5. 首帧带 id / type=function / function.name；后续帧不重复 id/name/type
//
// 退出码：全部模型通过 0，否则 1。

const base = (process.argv[2] || '').replace(/\/+$/, '')
const key = process.argv[3] || ''
const models = process.argv.slice(4)

if (!base || !key || models.length === 0) {
  console.error('用法：node check-relay.mjs <base> <key> <model> [model...]')
  process.exit(2)
}

const TOOL = {
  type: 'function',
  function: {
    name: 'get_weather',
    description: '查询指定城市的当前天气',
    parameters: {
      type: 'object',
      properties: {
        city: { type: 'string', description: '城市名，中文' },
        unit: { type: 'string', enum: ['c', 'f'], description: '温度单位' },
      },
      required: ['city'],
    },
  },
}

const MESSAGES = [
  { role: 'system', content: '你必须调用工具来回答问题，不要直接回答。' },
  { role: 'user', content: '北京现在天气怎么样？用摄氏度。请调用 get_weather 工具。' },
]

// 读 SSE：返回 { frames, finishReason, done, text, raw }
async function runOnce(model, forceTool) {
  const body = {
    model,
    stream: true,
    messages: MESSAGES,
    tools: [TOOL],
    stream_options: { include_usage: true },
  }
  if (forceTool) body.tool_choice = { type: 'function', function: { name: 'get_weather' } }

  const res = await fetch(base + '/chat/completions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + key },
    body: JSON.stringify(body),
  })
  if (!res.ok) {
    const t = await res.text().catch(() => '')
    throw new Error(`HTTP ${res.status} ${t.slice(0, 300)}`)
  }

  const frames = [] // { index, id, type, name, args, seq }
  let finishReason = ''
  let done = false
  let text = ''
  let buf = ''
  const reader = res.body.getReader()
  const dec = new TextDecoder()
  let seq = 0
  for (;;) {
    const { value, done: eof } = await reader.read()
    if (eof) break
    buf += dec.decode(value, { stream: true })
    let i
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i).trim()
      buf = buf.slice(i + 1)
      if (!line.startsWith('data:')) continue
      const data = line.slice(5).trim()
      if (data === '[DONE]') {
        done = true
        continue
      }
      let chunk
      try {
        chunk = JSON.parse(data)
      } catch {
        continue
      }
      if (chunk.error) throw new Error('上游错误：' + JSON.stringify(chunk.error).slice(0, 300))
      const choices = chunk.choices || []
      for (const ch of choices) {
        if (ch.finish_reason) finishReason = ch.finish_reason
        const d = ch.delta || {}
        if (typeof d.content === 'string') text += d.content
        for (const tc of d.tool_calls || []) {
          frames.push({
            seq: seq++,
            index: typeof tc.index === 'number' ? tc.index : 0,
            id: tc.id || '',
            type: tc.type || '',
            name: tc.function?.name || '',
            args: tc.function?.arguments ?? '',
          })
        }
      }
    }
  }
  return { frames, finishReason, done, text }
}

// 判断是否在重发前缀（累加快照）。返回第一个异常帧的说明，正常返回 null。
function findCumulative(frames) {
  const acc = new Map()
  for (const f of frames) {
    if (typeof f.args !== 'string' || f.args === '') continue
    const prev = acc.get(f.index) || ''
    if (prev && f.args.length > prev.length && f.args.startsWith(prev)) {
      return `index ${f.index} 第 ${f.seq} 帧重发了前 ${prev.length} 个字符的前缀（累计 ${f.args.length}）`
    }
    acc.set(f.index, prev + f.args)
  }
  return null
}

function checkModel(model, r) {
  const out = []
  const pass = (label, ok, extra = '') => out.push(`${ok ? '✅' : '❌'} ${label}${extra ? '：' + extra : ''}`)

  const argFrames = r.frames.filter((f) => typeof f.args === 'string' && f.args !== '')
  if (r.frames.length === 0) {
    pass('收到工具调用增量帧', false, '整个流里没有任何 tool_calls，模型未触发工具')
    return out
  }

  // 1) 增量 vs 累加
  const cum = findCumulative(r.frames)
  pass('style=incremental', !cum, cum || `${argFrames.length} 个参数帧，无前缀重发`)

  // 2) 首帧 id/type/name，后续帧不重复
  const first = r.frames[0]
  const firstOK = first.id !== '' && first.type === 'function' && first.name !== ''
  pass('首帧带 id/type/name', firstOK, `id=${first.id || '(空)'} type=${first.type || '(空)'} name=${first.name || '(空)'}`)
  const repeated = r.frames.slice(1).filter((f) => f.id || f.name || (f.type && f.type !== ''))
  pass('后续帧不重复 id/name/type', repeated.length === 0, repeated.length ? `${repeated.length} 帧重复` : '干净')

  // 3) 拼接可解析
  const joined = new Map()
  for (const f of r.frames) joined.set(f.index, (joined.get(f.index) || '') + (f.args || ''))
  let parsedOK = true
  const detail = []
  for (const [idx, raw] of [...joined.entries()].sort((a, b) => a[0] - b[0])) {
    let obj = null
    try {
      obj = JSON.parse(raw)
    } catch (e) {
      parsedOK = false
      detail.push(`index ${idx} 解析失败：${e.message}；原始=${raw.slice(0, 120)}`)
      continue
    }
    if (!obj || typeof obj !== 'object') {
      parsedOK = false
      detail.push(`index ${idx} 不是对象：${raw.slice(0, 120)}`)
      continue
    }
    if (!obj.city) {
      parsedOK = false
      detail.push(`index ${idx} 缺少必填字段 city：${raw.slice(0, 120)}`)
      continue
    }
    detail.push(`index ${idx} → ${JSON.stringify(obj)}`)
  }
  pass('拼接结果可解析', parsedOK, detail.join(' | '))

  // 4) finish_reason
  pass('finish_reason 是 tool_calls', r.finishReason === 'tool_calls', r.finishReason || '(未收到)')

  // 5) [DONE]
  pass('收到 [DONE]', r.done, r.done ? 'ok' : '缺失')

  return out
}

let failed = 0
for (const model of models) {
  console.log(`\n=== ${model} ===`)
  let result = null
  let lastErr = null
  try {
    result = await runOnce(model, false)
    // 模型没调工具时，强制一次（tool_choice 指定函数）再判
    if (result.frames.length === 0) {
      const forced = await runOnce(model, true)
      if (forced.frames.length > 0) result = forced
      else result = forced
    }
  } catch (e) {
    lastErr = e
  }
  if (lastErr) {
    console.log(`❌ 请求失败：${lastErr.message}`)
    failed++
    continue
  }
  const lines = checkModel(model, result)
  console.log(lines.map((l) => '  ' + l).join('\n'))
  if (lines.some((l) => l.startsWith('❌'))) failed++
}

console.log('')
if (failed === 0) {
  console.log(`全部通过（${models.length} 个模型）`)
  process.exit(0)
}
console.log(`有 ${failed} / ${models.length} 个模型未通过`)
process.exit(1)
