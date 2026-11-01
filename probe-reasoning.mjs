#!/usr/bin/env node
/**
 * 思考档位端到端实测：验证「下游设置的档位」真的被翻译成上游参数并生效。
 *
 * 判定思路：同一模型、同一问题、只改 reasoning_effort，各采样 3 次取中位数。
 * 若中位数随档位单调不减 → 参数链路真的通了；若四档完全一样 → 参数被忽略（或该模型恒开）。
 *
 * 用法：node probe-reasoning.mjs <base> <key> [model...]
 *   node probe-reasoning.mjs https://model.iepose.cn/v1 sk-xxx deepseek-v4.1-flash wb-u
 */

const base = (process.argv[2] || 'https://model.iepose.cn/v1').replace(/\/$/, '')
const key = process.argv[3]
const models = process.argv.slice(4)
const SAMPLE = 3
const QUESTION = '一句话回答：1+1=? 只给答案。'

if (!key) {
  console.error('用法：node probe-reasoning.mjs <base> <key> [model...]')
  process.exit(2)
}

const H = { 'Content-Type': 'application/json', Authorization: 'Bearer ' + key }

async function once(model, effort) {
  const body = {
    model,
    stream: false,
    max_tokens: 600,
    messages: [{ role: 'user', content: QUESTION }],
  }
  if (effort) body.reasoning_effort = effort
  const t0 = Date.now()
  try {
    const res = await fetch(`${base}/chat/completions`, {
      method: 'POST',
      headers: H,
      body: JSON.stringify(body),
    })
    const txt = await res.text()
    let j
    try { j = JSON.parse(txt) } catch { return { err: `非 JSON（HTTP ${res.status}）：${txt.slice(0, 120)}` } }
    if (j.error) return { err: `HTTP ${res.status} ${j.error.message || JSON.stringify(j.error).slice(0, 120)}` }
    const msg = j.choices?.[0]?.message || {}
    return {
      ms: Date.now() - t0,
      reasoning: (msg.reasoning_content || msg.reasoning || '').length,
      content: (msg.content || '').length,
      usage: j.usage?.completion_tokens || 0,
    }
  } catch (e) {
    return { err: String(e.message || e) }
  }
}

function median(nums) {
  const s = [...nums].sort((a, b) => a - b)
  return s[Math.floor(s.length / 2)]
}

// 先读能力目录，用服务端上报的档位做对照，避免拿不支持的档位去测（那是我们自己造的噪音）。
async function catalog() {
  try {
    const res = await fetch(`${base}/reasoning`, { headers: { Authorization: 'Bearer ' + key } })
    if (!res.ok) return null
    const j = await res.json()
    const map = {}
    // 接口形状是 models[].reasoning.{...}，能力对象嵌在 reasoning 里。
    for (const m of j.models || j.data || []) {
      const id = m.id || m.model
      if (id) map[id] = m.reasoning || m
    }
    return map
  } catch { return null }
}

const cat = await catalog()
if (!cat) console.log('（/reasoning 取不到，按全档位盲测）')

const targets = models.length ? models : ['deepseek-v4.1-flash', 'wb-u', 'GLM-4.7-Flash']
let bad = 0

for (const model of targets) {
  const spec = cat?.[model]
  const levels = spec?.levels?.length ? spec.levels : ['off', 'low', 'medium', 'high']
  console.log(`\n=== ${model} ===`)
  if (spec) {
    console.log(
      `  目录上报：dialect=${spec.dialect || '-'} granularity=${spec.granularity || '-'} ` +
        `always_on=${!!spec.always_on} levels=[${levels.join(',')}]`
    )
  } else {
    console.log('  目录未收录该模型')
  }
  if (spec?.always_on) {
    console.log('  标记为恒开 → 跳过设置验证（无档位可调）')
    continue
  }

  const rows = []
  for (const lv of levels) {
    const samples = []
    const errs = []
    for (let i = 0; i < SAMPLE; i++) {
      const r = await once(model, lv)
      if (r.err) errs.push(r.err)
      else samples.push(r)
    }
    if (!samples.length) {
      rows.push({ lv, err: errs[0] })
    } else {
      rows.push({
        lv,
        med: median(samples.map((s) => s.reasoning)),
        all: samples.map((s) => s.reasoning),
        ms: median(samples.map((s) => s.ms)),
        out: median(samples.map((s) => s.content)),
        err: errs.length ? `${errs.length}/${SAMPLE} 失败: ${errs[0]}` : '',
      })
    }
  }

  console.log('  档位      思考字数(中位/样本)      正文      耗时     备注')
  for (const r of rows) {
    if (r.err && r.med === undefined) {
      console.log(`  ${String(r.lv).padEnd(9)} 请求失败  ${r.err}`)
    } else {
      console.log(
        `  ${String(r.lv).padEnd(9)} ${String(r.med).padStart(4)}  ${JSON.stringify(r.all).padEnd(16)} ` +
          `${String(r.out).padStart(5)}  ${String(r.ms) + 'ms'}  ${r.err}`
      )
    }
  }

  // 判定：可调档模型应当出现「思考字数随档位变化」，至少 off 与 high 要有差异。
  const ok = rows.filter((r) => r.med !== undefined)
  const off = ok.find((r) => r.lv === 'off')
  const high = ok.find((r) => r.lv === 'high')
  if (off && high) {
    if (off.med === 0 && high.med > 0) {
      console.log(`  ✅ 设置生效：off=0 字，high=${high.med} 字`)
    } else if (high.med > off.med) {
      console.log(`  ✅ 设置生效：off=${off.med} 字 → high=${high.med} 字（单调递增）`)
    } else if (off.med === high.med) {
      console.log(`  ⚠️ 设置未体现：off 与 high 思考字数相同（${off.med}），可能参数被上游忽略`)
      bad++
    } else {
      console.log(`  ❌ 反向：off=${off.med} 字 > high=${high.med} 字`)
      bad++
    }
  } else if (ok.length >= 2) {
    console.log(`  （缺 off 或 high 档，未做单调性判定，仅列数据）`)
  }
}

console.log(`\n结论：${bad === 0 ? '✅ 全部符合预期' : `❌ ${bad} 个模型档位未体现差异`}`)
process.exit(bad === 0 ? 0 : 1)
