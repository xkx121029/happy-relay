#!/usr/bin/env node
// 思考等级界面的视觉核对：卡片徽标 / 编辑弹窗三态 + 恒开开关 / 调试台下拉。
// 本地实例：RELAY_ADDR=127.0.0.1:8798 RELAY_ADMIN_PASSWORD=uicheck123
import { chromium } from 'file:///C:/Users/linch/.workbuddy/binaries/node/workspace/node_modules/playwright-core/index.mjs'

const base = process.argv[2] || 'http://127.0.0.1:8798'
const PW = 'uicheck123'
const exe = 'C:/Users/linch/AppData/Local/ms-playwright/chromium-1244/chrome-win64/chrome.exe'
const out = []
const ok = (name, cond, extra = '') => out.push(`${cond ? 'PASS' : 'FAIL'} ${name}${extra ? ' · ' + extra : ''}`)

const browser = await chromium.launch({ executablePath: exe, headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: 1 })
const errors = []
page.on('pageerror', (e) => errors.push('pageerror: ' + e.message))
page.on('console', (m) => {
  if (m.type() === 'error') errors.push('console: ' + m.text())
})

// 面板锁屏要连点图标 10 次才出密码框；直接把密码写进 localStorage 跳过这一步。
await page.addInitScript((pw) => localStorage.setItem('relay.admin.password', pw), PW)

async function unlock() {
  // 兜底：万一 localStorage 方式失效，走 10 连点 + 密码。
  if ((await page.locator('.lock-logo').count()) && (await page.locator('.sidebar').count()) === 0) {
    for (let i = 0; i < 10; i++) await page.locator('.lock-logo').click()
    const pw = page.locator('.lock-form input[type=password]')
    await pw.waitFor({ timeout: 5000 })
    await pw.fill(PW)
    await page.locator('.lock-form button[type=submit]').click()
    await page.waitForTimeout(900)
  }
  await page.waitForSelector('.sidebar', { timeout: 15000 })
}

await page.goto(base + '/models', { waitUntil: 'domcontentloaded' })
await page.waitForTimeout(900)
await unlock()
await page.waitForSelector('.model-card', { timeout: 15000 })
await page.waitForTimeout(700)

// 引导弹窗可能挡路
const skip = page.locator('.modal-mask button', { hasText: '稍后再说' })
if (await skip.count()) {
  await skip.first().click()
  await page.waitForTimeout(300)
}

const cards = await page.locator('.model-card').count()
ok('模型卡片渲染', cards > 0, `${cards} 张`)

// ---------- 徽标 ----------
const badges = await page.locator('.mc-think').allInnerTexts()
ok('思考徽标出现', badges.length > 0, badges.join(' | '))
const hasAlways = await page.locator('.mc-think.is-always').count()
ok('恒开徽标有独立样式', hasAlways > 0, `${hasAlways} 个 .is-always`)
const alwaysText = await page.locator('.mc-think.is-always').first().innerText().catch(() => '')
ok('恒开徽标文案不重复「思考思考」', !/思考\s*思考/.test(alwaysText), JSON.stringify(alwaysText))

await page.screenshot({ path: 'ui-reasoning-cards-dark.png' })

// ---------- 浅色主题 ----------
await page.evaluate(() => (document.documentElement.dataset.theme = 'light'))
await page.waitForTimeout(400)
await page.screenshot({ path: 'ui-reasoning-cards-light.png' })
await page.evaluate(() => (document.documentElement.dataset.theme = 'dark'))
await page.waitForTimeout(300)

// ---------- 编辑弹窗：wb-u 手动指定 + 恒开 ----------
const wbu = page.locator('.model-card').filter({ hasText: 'wb-u' }).first()
await wbu.locator('button', { hasText: '编辑' }).first().click()
await page.waitForTimeout(800)

const dlg = page.locator('.modal, .modal-mask .modal').first()
await page.waitForSelector('.rsn-mode', { timeout: 8000 })
const manualBtn = page.locator('.rsn-mode', { hasText: '手动指定' })
ok('三态切换存在', (await page.locator('.rsn-mode').count()) === 3)
ok('回显为手动指定（有覆盖配置）', (await manualBtn.getAttribute('class'))?.includes('active') === true)

// 恒开勾选框应回显为勾上
const chipTexts = await page.locator('.rsn-chip').allInnerTexts()
ok('恒开开关渲染', chipTexts.some((t) => t.includes('思考恒开')), chipTexts.join(' / '))
const alwaysChip = page.locator('.rsn-chip', { hasText: '思考恒开（关不掉）' }).first()
ok('恒开开关回显为已勾', await alwaysChip.locator('input[type=checkbox]').isChecked())
await page.screenshot({ path: 'ui-reasoning-dialog-dark.png' })

// 恒开时「关闭」档必须置灰且不可选（留着它等于骗人）
const offChip = page.locator('.rsn-levels .rsn-chip.off')
ok('恒开时「关闭」档被置灰', (await offChip.count()) === 1)
const offBox = offChip.locator('input[type=checkbox]')
ok('「关闭」档不可再勾', await offBox.isDisabled(), `checked=${await offBox.isChecked()}`)
ok('「关闭」档处于未勾选', !(await offBox.isChecked()))

// 默认档位下拉也不该出现「关闭」
const opts = await page.locator('.field select.select').first().locator('option').allInnerTexts().catch(() => [])
ok('默认档位下拉不含「关闭」', !opts.some((t) => t.includes('关闭')), opts.join(' / '))

await page.keyboard.press('Escape')
await page.waitForTimeout(500)

// ---------- 调试台：思考等级下拉 ----------
await page.goto(base + '/playground', { waitUntil: 'domcontentloaded' })
await page.waitForTimeout(1500)
await unlock()
// 「对话参数」默认折叠，思考等级在里面，得先展开
const params = page.locator('details.pg-params summary')
if (await params.count()) {
  await params.first().click()
  await page.waitForTimeout(400)
}
const bodyText = await page.locator('body').innerText().catch(() => '')
ok('调试台有「思考等级」入口', bodyText.includes('思考等级'))
const rsnSel = page.locator('details.pg-params select').last()
const rsnOpts = await rsnSel.locator('option').allInnerTexts().catch(() => [])
ok('档位下拉按模型能力列出', rsnOpts.length > 1, rsnOpts.join(' / '))
ok('调试台说明恒开不可调', bodyText.includes('思考恒开') || bodyText.includes('无法调整'), '')
await page.screenshot({ path: 'ui-reasoning-playground.png', fullPage: false })

ok('无前端运行期报错', errors.length === 0, errors.slice(0, 2).join(' ; '))

console.log(out.join('\n'))
console.log(`\n${out.filter((l) => l.startsWith('PASS')).length}/${out.length} 通过`)
await browser.close()
process.exit(out.some((l) => l.startsWith('FAIL')) ? 1 : 0)
