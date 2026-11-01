#!/usr/bin/env node
// 「大 max_tokens + 长输出」路径实测：量首字节耗时、chunk 间隔、空闲期是否有 keep-alive、能否跑完。
// 用法：node probe-long.mjs <key> [model]
import fs from 'node:fs'

const key = fs.readFileSync('.probe.key', 'utf8').trim()
const base = 'https://model.iepose.cn/v1'
const model = process.argv[2] || 'deepseek-v4.1-flash'
const H = { 'Content-Type': 'application/json', Authorization: 'Bearer ' + key }

const LONG = '请写一篇 800 字左右的散文，主题是「雨后的城市」，要求分段、细节丰富、不要列表。'

async function nonStream(effort) {
  const body = { model, stream: false, max_tokens: 8000, messages: [{ role: 'user', content: LONG }] }
  if (effort) body.reasoning_effort = effort
  const t0 = Date.now()
  const res = await fetch(`${base}/chat/completions`, { method: 'POST', headers: H, body: JSON.stringify(body) })
  const txt = await res.text()
  const ms = Date.now() - t0
  let j
  try { j = JSON.parse(txt) } catch { return { ms, err: `HTTP ${res.status} 非 JSON: ${txt.slice(0, 100)}` } }
  if (j.error) return { ms, err: `HTTP ${res.status} ${j.error.message}` }
  const m = j.choices?.[0]?.message || {}
  return { ms, out: (m.content || '').length, reasoning: (m.reasoning_content || '').length, fin: j.choices?.[0]?.finish_reason }
}

async function stream(effort) {
  const body = { model, stream: true, max_tokens: 8000, messages: [{ role: 'user', content: LONG }] }
  if (effort) body.reasoning_effort = effort
  const t0 = Date.now()
  const res = await fetch(`${base}/chat/completions`, { method: 'POST', headers: H, body: JSON.stringify(body) })
  if (!res.ok || !res.body) return { err: `HTTP ${res.status}` }

  const reader = res.body.getReader()
  const dec = new TextDecoder()
  let buf = ''
  let ttfb = 0
  let firstData = 0
  let lastAt = t0
  let maxGap = 0
  let pings = 0
  let chunks = 0
  let chars = 0
  let reasoning = 0
  let done = false
  let truncated = ''

  for (;;) {
    const { value, done: fin } = await reader.read()
    if (fin) break
    const now = Date.now()
    if (!ttfb) ttfb = now - t0
    const gap = now - lastAt
    if (gap > maxGap) maxGap = gap
    lastAt = now
    buf += dec.decode(value, { stream: true })
    // 逐行解析，同时统计 keep-alive 注释行
    let idx
    while ((idx = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, idx)
      buf = buf.slice(idx + 1)
      if (line.startsWith(':')) { pings++; continue }
      if (!line.startsWith('data: ')) continue
      const data = line.slice(6)
      if (data === '[DONE]') { done = true; continue }
      try {
        const j = JSON.parse(data)
        const d = j.choices?.[0]?.delta || {}
        if (d.reasoning_content) reasoning += d.reasoning_content.length
        if (d.content) { chars += d.content.length; if (!firstData) firstData = now - t0 }
        if (j.choices?.[0]?.finish_reason) truncated = j.choices[0].finish_reason
        chunks++
      } catch { /* 半行 */ }
    }
  }
  return { ms: Date.now() - t0, ttfb, firstData, maxGap, pings, chunks, chars, reasoning, done, fin: truncated }
}

const fmt = (o) =>
  o.err
    ? `❌ ${o.err}`
    : `耗时 ${o.ms}ms | TTFB ${o.ttfb ?? '-'}ms | 首个正文 ${o.firstData ?? '-'}ms | 最大间隔 ${o.maxGap ?? '-'}ms` +
      ` | ping ${o.pings ?? '-'} | 帧 ${o.chunks ?? '-'} | 思考 ${o.reasoning ?? '-'} 字 | 正文 ${o.chars ?? o.out} 字` +
      ` | finish ${o.fin} | ${o.done === false ? '无[DONE]' : '[DONE]'}`

console.log(`\n=== ${model} 非流式·大 max_tokens ===`)
console.log(' ', fmt(await nonStream()))

console.log(`\n=== ${model} 流式·大 max_tokens ===`)
console.log(' ', fmt(await stream()))

console.log(`\n=== ${model} 流式·high 思考（长时间无输出场景） ===`)
console.log(' ', fmt(await stream('high')))
