#!/usr/bin/env node
// 裸 TCP 观测：不做任何客户端缓冲假设，按时间戳记录服务端发来的每一个字节块。
// 目的：确认「长时间沉默期」里到底有没有 keep-alive / 响应头送达。
import fs from 'node:fs'
import tls from 'node:tls'
import net from 'node:net'

const key = fs.readFileSync('.probe.key', 'utf8').trim()
const model = process.argv[2] || 'nim-agent'
const effort = process.argv[3] || 'high'
const maxSec = Number(process.argv[4] || 260)

const body = JSON.stringify({
  model,
  stream: true,
  max_tokens: 8000,
  reasoning_effort: effort,
  messages: [{ role: 'user', content: '请写一篇 800 字散文，主题「雨后的城市」，分段、细节丰富。' }],
})

const req =
  `POST /v1/chat/completions HTTP/1.1\r\n` +
  `Host: model.iepose.cn\r\n` +
  `Authorization: Bearer ${key}\r\n` +
  `Content-Type: application/json\r\n` +
  `Accept: text/event-stream\r\n` +
  `Content-Length: ${Buffer.byteLength(body)}\r\n` +
  `Connection: close\r\n\r\n` +
  body

const t0 = Date.now()
const el = () => String(Date.now() - t0).padStart(7) + 'ms'

const sock = tls.connect({ host: 'model.iepose.cn', port: 443, servername: 'model.iepose.cn' }, () => {
  console.log(`${el()} TCP+TLS 已连接，发送请求`)
  sock.write(req)
})

let buf = ''
let headerDone = false
let bytes = 0
let lines = 0
let pings = 0
let dataLines = 0
const firsts = []

sock.on('data', (d) => {
  bytes += d.length
  if (!headerDone) {
    buf += d.toString('latin1')
    const i = buf.indexOf('\r\n\r\n')
    if (i < 0) return
    const head = buf.slice(0, i)
    console.log(`${el()} 响应头到达：\n${head.split('\r\n').map((l) => '      ' + l).join('\n')}`)
    buf = buf.slice(i + 4)
    headerDone = true
    const rest = d.toString('utf8').slice(buf.length)
    if (rest) handleText(rest)
    return
  }
  handleText(d.toString('utf8'))
})

function handleText(text) {
  buf += text
  let i
  while ((i = buf.indexOf('\n')) >= 0) {
    const line = buf.slice(0, i).replace(/\r$/, '')
    buf = buf.slice(i + 1)
    lines++
    if (line.startsWith(':')) {
      pings++
      console.log(`${el()} ← keep-alive 注释行（第 ${pings} 条）`)
    } else if (line.startsWith('data: ')) {
      dataLines++
      if (dataLines <= 3 || line.startsWith('data: [DONE]')) {
        firsts.push(line)
        console.log(`${el()} ← ${line.slice(0, 90)}`)
      }
    } else if (line.trim()) {
      console.log(`${el()} ← 其它行：${line.slice(0, 90)}`)
    }
  }
}

sock.on('end', () => {
  console.log(`\n${el()} 连接结束。总计 ${bytes} 字节 / ${lines} 行 / ${pings} 条 keep-alive / ${dataLines} 条 data`)
  process.exit(0)
})
sock.on('error', (e) => {
  console.log(`${el()} 连接错误：${e.message}`)
  process.exit(1)
})
setTimeout(() => {
  console.log(`\n${el()} 观测超时（${maxSec}s）主动结束。累计 ${bytes} 字节 / ${pings} 条 keep-alive`)
  sock.destroy()
  process.exit(0)
}, maxSec * 1000)
