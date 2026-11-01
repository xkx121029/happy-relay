#!/usr/bin/env node
// 修正 wb-u 的思考能力上报：它是聚合模型（主 deepseek + hy3 系故障转移），
// 而 hy3 系思考恒开，所以不能再对外承诺 off 档。
// 只提交可编辑字段，其余（id/时间戳/只读快照）由服务端维护。
import fs from 'node:fs'
const token = fs.readFileSync('.adminkey', 'utf8').trim()
const base = 'https://model.iepose.cn'
const NAME = 'wb-u'
const dry = !process.argv.includes('--apply')

const H = { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token }

const list = await (await fetch(`${base}/open/v1/models?all=1`, { headers: H })).json()
const cur = list.find((m) => m.name === NAME)
if (!cur) throw new Error('没找到模型 ' + NAME)

console.log('当前 config：', JSON.stringify(cur.config))
console.log('当前上报：', JSON.stringify(cur.reasoning))

const config = {
  ...cur.config,
  // 去掉 off：聚合里含 hy3 系（思考恒开），客户端传 off 也关不掉。
  reasoning_levels: ['low', 'medium', 'high'],
  reasoning_default: 'medium',
}

const payload = {
  name: cur.name,
  upstream_name: cur.upstream_name,
  capability: cur.capability,
  config,
  enabled: cur.enabled,
  remark: cur.remark,
  inputs: cur.inputs,
}

console.log('\n提交 payload：')
console.log(JSON.stringify(payload, null, 2))

if (dry) {
  console.log('\n[dry-run] 加 --apply 才会真写')
  process.exit(0)
}

const res = await fetch(`${base}/open/v1/models/${cur.id}`, {
  method: 'PUT',
  headers: H,
  body: JSON.stringify(payload),
})
const txt = await res.text()
console.log('\nHTTP', res.status)
console.log(txt.slice(0, 600))

// 复核：重新拉一次，确认 inputs 没丢、思考能力已改
const after = (await (await fetch(`${base}/open/v1/models?all=1`, { headers: H })).json()).find((m) => m.name === NAME)
console.log('\n复核 config：', JSON.stringify(after.config))
console.log('复核 inputs 数：', after.inputs.length)
console.log('复核上报：', JSON.stringify(after.reasoning))
