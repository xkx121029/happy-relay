// 构建后清理 webdist 里的历史产物。
//
// 背景：vite.config.ts 里 emptyOutDir 被关掉了（沙箱下 Vite 自己清空会走 safe-delete 超时），
// 于是每构建一次就多留一整套带新 hash 的 chunk，旧 chunk 从不消失。实测反复构建后
// 目录能涨到 12MB（每个视图 ~20 份历史副本），而 go:embed all:webdist 会把这些
// 死文件一起打进二进制。这个脚本按「index.html 引用闭包」把没人引用的文件删掉。
//
// 只用文件名字面量匹配：vite 的产物名带内容 hash，全局唯一，不需要解析 JS 语法。

import { readdirSync, readFileSync, statSync, unlinkSync, existsSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'api', 'webdist')
const assetDir = join(root, 'assets')

if (!existsSync(assetDir)) {
  console.log('[prune-dist] 产物目录不存在，跳过')
  process.exit(0)
}

const existing = new Set(readdirSync(assetDir))
const nameRe = /([A-Za-z0-9_.-]+\.(?:js|css))/g

// 入口 HTML 里出现的资源即种子。
const seeds = new Set()
for (const m of readFileSync(join(root, 'index.html'), 'utf8').matchAll(nameRe)) {
  if (existing.has(m[1])) seeds.add(m[1])
}

// 广度优先跟到所有被间接引用的 chunk。
const live = new Set()
const queue = [...seeds]
while (queue.length) {
  const name = queue.pop()
  if (live.has(name)) continue
  live.add(name)
  const path = join(assetDir, name)
  if (!existsSync(path)) continue
  const body = readFileSync(path, 'utf8')
  for (const m of body.matchAll(nameRe)) {
    const cand = m[1]
    if (existing.has(cand) && !live.has(cand)) queue.push(cand)
  }
}

let removed = 0
let freed = 0
for (const name of existing) {
  if (live.has(name)) continue
  const path = join(assetDir, name)
  try {
    freed += statSync(path).size
    unlinkSync(path)
    removed++
  } catch (e) {
    console.warn('[prune-dist] 删除失败', name, e.message)
  }
}

console.log(
  `[prune-dist] 保留 ${live.size} 个 / 删除 ${removed} 个（释放 ${(freed / 1048576).toFixed(2)} MB）`,
)
