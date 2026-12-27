// Opens every story at phone, tablet and laptop width in every sans font; fails on content crossing an overlay's
// or bordered box's edge, a page that scrolls sideways, or play errors.
// ASSERT_PLAYS=all checks play exceptions on all stories (width-change replay still requires the assert-play tag).
import { chromium } from 'playwright'

const base = process.env.STORYBOOK_URL ?? 'http://localhost:6006'
const widths = [375, 768, 1280]
const fonts = ['system', 'inter']
const only = process.argv[2]
const assertAllPlays = process.env.ASSERT_PLAYS === 'all'

const index = await (await fetch(`${base}/index.json`)).json()
const stories = Object.values(index.entries).filter(
  (e) => e.type === 'story' && !e.tags.includes('skip-layout') && (!only || e.id.includes(only)),
)

const browser = await chromium.launch()
const failures = []
const jobs = [...stories]

// The decorator builds a fresh QueryClient on every render, so a font switch refetches.
async function settle(page, inflight) {
  const until = Date.now() + 10000
  while (inflight.size && Date.now() < until) await page.waitForTimeout(50)
  await page.evaluate(() => document.fonts.ready.then(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))))
}

async function switchFont(page, font) {
  await page.evaluate(
    (font) =>
      new Promise((resolve) => {
        const channel = window.__STORYBOOK_ADDONS_CHANNEL__
        channel.once('storyRendered', resolve)
        channel.emit('updateGlobals', { globals: { font } })
        setTimeout(resolve, 10000)
      }),
    font,
  )
}

// Storybook catches a failed play function and only says so on its channel, which it assigns once.
function hearPlayFailures() {
  window.__playFailures = []
  let channel
  Object.defineProperty(window, '__STORYBOOK_ADDONS_CHANNEL__', {
    configurable: true,
    get: () => channel,
    set(next) {
      channel = next
      next.on('playFunctionThrewException', (e) => window.__playFailures.push(e?.message ?? String(e)))
      next.on('storyFinished', () => (window.__playsFinished = (window.__playsFinished ?? 0) + 1))
    },
  })
}
// replay runs an assert-play story's play function again, so its assertions see the current width.
async function replay(page, storyId, inflight) {
  const before = await page.evaluate(() => window.__playsFinished ?? 0)
  await page.evaluate((id) => window.__STORYBOOK_ADDONS_CHANNEL__.emit('forceRemount', { storyId: id }), storyId)
  await page.waitForFunction((n) => (window.__playsFinished ?? 0) > n, before, { timeout: 15000 }).catch(() => {})
  await settle(page, inflight)
}

async function worker() {
  const inflight = new Set()
  const openPage = async () => {
    const p = await browser.newPage()
    await p.addInitScript(hearPlayFailures)
    // A story's saved prefs (rail widths, collapsed panes) would otherwise reshape the next story on this page.
    await p.addInitScript(() => {
      if (window.top === window) localStorage.clear()
    })
    p.on('request', (r) => r.resourceType() !== 'eventsource' && inflight.add(r))
    p.on('requestfinished', (r) => inflight.delete(r))
    p.on('requestfailed', (r) => inflight.delete(r))
    return p
  }
  let page = await openPage()
  for (let story = jobs.shift(); story; story = jobs.shift()) {
    let errors = []
    const onError = (e) => errors.push(String(e))
    page.on('pageerror', onError)
    const assertsPlay = assertAllPlays || story.tags.includes('assert-play')
    inflight.clear()
    try {
      await page.setViewportSize({ width: widths[0], height: 900 })
      await page.goto(`${base}/iframe.html?id=${story.id}&viewMode=story&globals=font:${fonts[0]}`)
      await page.waitForSelector('#storybook-root > *, [role=dialog]', { timeout: 15000 }).catch(() => {})
      await page.waitForLoadState('networkidle')
      await page.waitForFunction(() => (window.__playsFinished ?? 0) > 0, null, { timeout: 15000 }).catch(() => {})
      await page.waitForTimeout(300)
      for (const font of fonts) {
        if (font !== fonts[0]) {
          await page.setViewportSize({ width: widths[0], height: 900 })
          await switchFont(page, font)
          await page.waitForSelector('#storybook-root > *, [role=dialog]', { timeout: 15000 }).catch(() => {})
          await settle(page, inflight)
        }
        for (const width of widths) {
          if (width !== widths[0]) {
            await page.setViewportSize({ width, height: 900 })
            await settle(page, inflight)
            if (story.tags.includes('assert-play')) await replay(page, story.id, inflight)
          }
          const problems = await page.evaluate((asserts) => {
            const out = []
            const doc = document.documentElement
            if (doc.scrollWidth > window.innerWidth + 1) out.push(`page scrolls horizontally (${doc.scrollWidth}px > ${window.innerWidth}px)`)
            const overlay = '[role=dialog], [role=alertdialog], [role=menu], [role=listbox], [data-slot=popover-content]'
            const drawsEdges = (st) => parseFloat(st.borderLeftWidth) > 0 && parseFloat(st.borderRightWidth) > 0 && !/transparent|rgba\(.*, 0\)$/.test(st.borderLeftColor)
            const boxes = new Set(document.querySelectorAll(overlay))
            for (const el of document.querySelectorAll('#storybook-root *')) if (drawsEdges(getComputedStyle(el))) boxes.add(el)
            const describe = (el) => {
              const text = (el.textContent ?? '').trim().replace(/\s+/g, ' ').slice(0, 50)
              return `<${el.tagName.toLowerCase()}${el.className && typeof el.className === 'string' ? ` class="${el.className.slice(0, 60)}"` : ''}>${text ? ` "${text}"` : ''}`
            }
            const boxOf = (el) => {
              for (let p = el.parentElement; p; p = p.parentElement) if (boxes.has(p)) return p
            }
            const placedIn = (el, box) => {
              for (let p = el; p && p !== box; p = p.parentElement) if (getComputedStyle(p).position === 'absolute') return true
              return false
            }
            const clippedIn = (el, box, b) => {
              for (let p = el.parentElement; p && p !== box; p = p.parentElement) {
                if (!/(hidden|auto|scroll|clip)/.test(getComputedStyle(p).overflowX)) continue
                const pr = p.getBoundingClientRect()
                if (pr.right <= b.right + 1 && pr.left >= b.left - 1) return true
              }
              return false
            }
            const reported = new Set()
            for (const box of boxes) {
              const b = box.getBoundingClientRect()
              const isOverlay = box.matches(overlay)
              if (isOverlay && (b.right > window.innerWidth + 1 || b.left < -1)) out.push(`${describe(box)} leaves the viewport`)
              if (b.width === 0 || b.height === 0 || (!isOverlay && /(auto|scroll)/.test(getComputedStyle(box).overflowX))) continue
              for (const el of box.querySelectorAll('*')) {
                if (reported.has(el.parentElement)) {
                  reported.add(el)
                  continue
                }
                if (boxOf(el) !== box || el.parentElement?.closest('svg')) continue
                const r = el.getBoundingClientRect()
                if (r.width === 0 || r.height === 0) continue
                const style = getComputedStyle(el)
                if (style.position === 'fixed' || el.tagName === 'LEGEND' || !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue
                if (r.right <= b.right + 1 && r.left >= b.left - 1) continue
                if ((!isOverlay && placedIn(el, box)) || clippedIn(el, box, b)) continue
                reported.add(el)
                out.push(`${describe(el)} overflows ${describe(box).slice(0, 40)} by ${Math.round(Math.max(r.right - b.right, b.left - r.left))}px`)
              }
            }
            for (const message of asserts ? (window.__playFailures ?? []) : []) out.push(`play function threw: ${message.split('\n')[0].slice(0, 200)}`)
            window.__playFailures = []
            return [...new Set(out)].slice(0, 5)
          }, assertsPlay)
          for (const p of [...errors.map((e) => `uncaught: ${e}`), ...problems]) failures.push(`${story.id} @${width}px ${font}: ${p}`)
          errors = []
        }
      }
    } catch (e) {
      failures.push(`${story.id}: ${e instanceof Error ? e.message.split('\n')[0] : String(e)}`)
      if (page.isClosed()) page = await openPage()
    } finally {
      inflight.clear()
      if (!page.isClosed()) page.off('pageerror', onError)
    }
  }
  await page.close()
}

await Promise.all(Array.from({ length: Number(process.env.WORKERS ?? 6) }, worker))
failures.sort()

await browser.close()
if (failures.length) {
  console.error(failures.join('\n'))
  console.error(`\n${failures.length} layout problem(s) across ${stories.length} stories`)
  process.exit(1)
}
console.log(`${stories.length} stories × ${widths.length} widths × ${fonts.length} fonts: no overflow`)
