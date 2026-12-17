import { test, expect, type Frame, type Page } from '@playwright/test'

// The pin script (internal/serve/pins_assets/pins.js) against the stand-in dashboard in dash/ and the
// drop fixtures in drop/, served by server.mjs (design 2026-10-24 sections 6 and 14). Pages load with
// ?od-test=1, which opens the script's shadow root so a test can measure pins where they are drawn.

declare global {
  interface Window {
    // The stand-in dashboard's recorder, dash/index.html.
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    dash: any
  }
}

const DROP = 'http://127.0.0.1:7112'

type Spot = { selector: string; tag: string; text: string; point?: { x: number; y: number } }
type Spec = Spot & { id: string; number?: number; resolved?: boolean; additional?: Spot[] }
const spec = (s: Spec) => ({ number: 1, resolved: false, ...s })

function withTest(path: string) {
  const [p, hash] = path.split('#')
  return p + (p.includes('?') ? '&' : '?') + 'od-test=1' + (hash === undefined ? '' : '#' + hash)
}

async function open(page: Page, path: string): Promise<Frame> {
  if (!page.url().startsWith('http://localhost:7111')) await page.goto('/')
  await page.evaluate((p) => window.dash.open(p), withTest(path))
  await expect.poll(() => page.evaluate(() => window.dash.ready), { timeout: 3_000 }).not.toBeNull()
  return page.frames().find((f) => f.url().startsWith(DROP))!
}

const pins = (page: Page, list: Spec[]) => page.evaluate((l) => window.dash.pins(l), list.map(spec))
const located = (page: Page) => page.evaluate(() => window.dash.located as { id: string; found: boolean; visible: boolean }[] | null)

/** The page coordinates of an element inside the frame's centre, for a click the page cannot see coming. */
async function centre(page: Page, frame: Frame, selector: string) {
  const box = (await frame.locator(selector).first().boundingBox())!
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 }
}

/**
 * How far each pin is from where it belongs, after two animation frames: a marker sits inside its
 * element's top right corner, 4px in from the right edge and 4px below the top.
 */
function drift(frame: Frame, selectors: Record<string, string>) {
  return frame.evaluate(async (sels) => {
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    let worst = 0
    for (const [id, sel] of Object.entries(sels)) {
      const d = host.shadowRoot!.querySelector(`.pin[data-id="${id}"]`)
      if (!d) return Infinity
      const e = document.querySelector(sel)!.getBoundingClientRect()
      const p = d.getBoundingClientRect()
      worst = Math.max(worst, Math.abs(p.right - (e.right - 4)), Math.abs(p.top - (e.top + 4)))
    }
    return worst
  }, selectors)
}

test('handshake answers within 2 seconds with the page key', async ({ page }) => {
  await open(page, '/')
  const ready = await page.evaluate(() => window.dash.ready)
  expect(ready.groups).toBe(true)
  expect(ready.path).toBe('/')
  expect(ready.width).toBe(900)
  expect(ready.height).toBeGreaterThan(1800)
  expect(await page.evaluate(() => window.dash.readyMs)).toBeLessThan(2_000)
})

test('page keys', async ({ page }) => {
  await open(page, '/index.html')
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/')
  const frame = await open(page, '/spa#/a')
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/spa#/a')
  await frame.locator('#to-b').click()
  await expect.poll(() => page.evaluate(() => window.dash.navigated)).toContain('/spa#/b')
  await frame.locator('#push').click()
  await expect.poll(() => page.evaluate(() => window.dash.navigated)).toContain('/spa/other')
})

test('a page key keeps a name that only ends in index.html, and a dashboard address with a path still answers', async ({ page }) => {
  await open(page, '/reindex.html')
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/reindex.html')
  await open(page, '/pathy')
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/pathy')
})

test('a page key that would be over 1024 bytes leaves out its route', async ({ page }) => {
  await open(page, '/spa#/' + 'x'.repeat(1100))
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/spa')
})

test('pins and the outline never widen the page', async ({ page }) => {
  const frame = await open(page, '/')
  const before = await frame.evaluate(() => document.documentElement.scrollWidth)
  // The last pin's spot is the bottom right corner of the page, where a marker hanging from it would
  // reach past the page: it is held inside instead.
  await pins(page, [
    { id: 'main', selector: 'body > main', tag: 'main', text: '' },
    { id: 'title', selector: '#title', tag: 'b', text: 'Sales dashboard' },
    { id: 'corner', selector: 'body > main', tag: 'main', text: '', point: { x: 1, y: 1 } },
  ])
  await expect.poll(async () => (await located(page))?.map((r) => r.visible)).toEqual([true, true, true])
  const height = await frame.evaluate(() => document.documentElement.scrollHeight)
  await page.evaluate(() => window.dash.mode(true))
  const box = (await frame.locator('main').boundingBox())!
  await page.mouse.move(box.x + box.width - 3, box.y + 3)
  await frame.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))
  expect(await frame.evaluate(() => document.documentElement.scrollWidth)).toBe(before)
  expect(await frame.evaluate(() => document.documentElement.scrollHeight)).toBe(height)
})

test('over text a caret sits between the characters, and a pick there hangs the pin from the foot of the line', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.mode(true))
  const shadow = () => frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const c = host.shadowRoot!.querySelector('.caret') as HTMLElement
    const r = c.getBoundingClientRect()
    return { shown: getComputedStyle(c).display !== 'none', x: r.left + r.width / 2, top: r.top, bottom: r.bottom }
  })
  // Into the word "campaign": the caret falls on a boundary between two of its letters, on its line.
  const f = (await page.locator('#f').boundingBox())!
  const word = await frame.evaluate(() => {
    const t = document.querySelector('.legend')!.firstChild as Text
    const i = t.data.indexOf('campaign')
    const range = document.createRange()
    const edges: number[] = []
    for (let k = i; k <= i + 8; k++) {
      range.setStart(t, k)
      range.setEnd(t, k)
      edges.push(range.getBoundingClientRect().left)
    }
    const line = document.querySelector('.legend')!.getClientRects()[0]
    return { edges, top: line.top, bottom: line.bottom, x: (edges[3] + edges[4]) / 2 + 1 }
  })
  await page.mouse.move(f.x + word.x, f.y + (word.top + word.bottom) / 2)
  await expect.poll(async () => (await shadow()).shown).toBe(true)
  const c = await shadow()
  expect(Math.min(...word.edges.map((e) => Math.abs(e - c.x)))).toBeLessThan(1.5)
  // Away from any text, below the chart's labels, there is no caret.
  const bar = await centre(page, frame, '.bar >> nth=3')
  await page.mouse.move(bar.x, bar.y)
  await expect.poll(async () => (await shadow()).shown).toBe(false)

  await page.mouse.move(f.x + word.x, f.y + (word.top + word.bottom) / 2)
  await expect.poll(async () => (await shadow()).shown).toBe(true)
  const at = await shadow()
  await page.mouse.click(f.x + word.x, f.y + (word.top + word.bottom) / 2)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  expect((await shadow()).shown).toBe(false)
  const tip = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const r = host.shadowRoot!.querySelector('.draft')!.getBoundingClientRect()
    return { x: r.left, y: r.top }
  })
  expect(Math.abs(tip.x - at.x)).toBeLessThan(1.5)
  expect(Math.abs(tip.y - at.bottom)).toBeLessThan(1.5)
})

test('a pin with a point has its tip on that spot of its element, at any width', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [{ id: 'mar', selector: '#chart > div:nth-of-type(3)', tag: 'div', text: 'Mar', point: { x: 0.25, y: 0.75 } }])
  await expect.poll(async () => (await located(page))?.[0]?.visible).toBe(true)
  const off = () => frame.evaluate(async () => {
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const p = host.shadowRoot!.querySelector('.pin')!.getBoundingClientRect()
    const e = document.querySelector('#chart > div:nth-of-type(3)')!.getBoundingClientRect()
    return Math.max(Math.abs(p.left - (e.left + 0.25 * e.width)), Math.abs(p.top - (e.top + 0.75 * e.height)))
  })
  expect(await off()).toBeLessThan(1)
  await page.evaluate(() => (document.querySelector('#f') as HTMLIFrameElement).style.width = '600px')
  await expect.poll(off).toBeLessThan(1)
})

test('the outline jumps to the first element hovered and glides to the next', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.mode(true))
  const gap = (sel: string) => frame.evaluate(async (q) => {
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const o = host.shadowRoot!.querySelector('.outline')!.getBoundingClientRect()
    const e = document.querySelector(q)!.getBoundingClientRect()
    return Math.abs(o.left - e.left) + Math.abs(o.top - e.top)
  }, sel)
  // Two elements in the page's flow: between a sticky element and one in the flow the outline jumps.
  const jan = await centre(page, frame, '.bar >> nth=0')
  await page.mouse.move(jan.x, jan.y)
  expect(await gap('#chart > div:nth-of-type(1)')).toBeLessThan(1)
  const legend = await centre(page, frame, '.legend')
  await page.mouse.move(legend.x, legend.y)
  expect(await gap('.legend')).toBeGreaterThan(1)
  await expect.poll(() => gap('.legend')).toBeLessThan(1)

  // On a sticky header the outline follows the element every frame, so it does not glide there:
  // from the title to Q3 it is in place at once.
  const title = await centre(page, frame, '#title')
  await page.mouse.move(title.x, title.y)
  expect(await gap('#title')).toBeLessThan(1)
  const q3 = await centre(page, frame, 'header > span')
  await page.mouse.move(q3.x, q3.y)
  expect(await gap('header > span')).toBeLessThan(1)
})

test('a pick on an element with a very long id still gives a selector the server takes', async ({ page }) => {
  const frame = await open(page, '/long')
  await page.evaluate(() => window.dash.mode(true))
  const p = await centre(page, frame, 'p')
  await page.mouse.click(p.x, p.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  const { selector } = (await page.evaluate(() => window.dash.picked))[0].anchor
  expect(selector).toBe('body > main > p')
})

test('a pin whose element leaves the page is reported as not found', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [{ id: 'deep', selector: '#deep', tag: 'p', text: 'Footnote far down the page' }])
  await expect.poll(async () => (await located(page))?.[0]?.found).toBe(true)
  await frame.evaluate(() => document.getElementById('deep')!.remove())
  await expect.poll(async () => (await located(page))?.[0]?.found).toBe(false)
})

test('picking returns a short selector and the text, and the click does not reach the page', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.mode(true))
  const bar = await centre(page, frame, '.bar >> nth=2')
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  const { anchor, at } = (await page.evaluate(() => window.dash.picked))[0]
  expect(anchor).toMatchObject({ path: '/', selector: '#chart > div:nth-of-type(3)', tag: 'div', text: 'Mar', width: 900 })
  expect(anchor.box.x).toBeGreaterThan(0)
  expect(anchor.box.x + anchor.box.w).toBeLessThanOrEqual(1)
  expect(anchor.box.y).toBeGreaterThan(0)
  const f = (await page.locator('#f').boundingBox())!
  expect(Math.abs(at.left - (bar.x - f.x))).toBeLessThan(2)
  expect(Math.abs(at.top - (bar.y - f.y))).toBeLessThan(2)
  // The click landed in the middle of the bar, below its text, and the draft pin's tip, its top left
  // corner, is there.
  expect(anchor.point.x).toBeCloseTo(0.5, 1)
  expect(anchor.point.y).toBeCloseTo(0.5, 1)
  const tip = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const r = host.shadowRoot!.querySelector('.draft')!.getBoundingClientRect()
    return { x: r.left, y: r.top }
  })
  expect(Math.abs(tip.x - (bar.x - f.x))).toBeLessThan(2)
  expect(Math.abs(tip.y - (bar.y - f.y))).toBeLessThan(2)
  expect(await frame.evaluate(() => document.body.dataset.clicked)).toBeUndefined()

  // A pick ends picking (design 2026-10-24 section 16): the picked element stays selected, in light
  // teal with a draft pin that pulses once, and the next click reaches the page instead of picking again.
  const selection = (sel: string) => frame.evaluate((q) => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const o = host.shadowRoot!.querySelector('.outline') as HTMLElement
    const d = host.shadowRoot!.querySelector('.draft') as HTMLElement | null
    const r = o.getBoundingClientRect()
    const e = document.querySelector(q)!.getBoundingClientRect()
    return { shown: getComputedStyle(o).display !== 'none', selected: o.classList.contains('sel'), draft: !!d && getComputedStyle(d).display !== 'none', off: Math.abs(r.top - e.top) + Math.abs(r.right - e.right) }
  }, sel)
  expect(await selection('.bar:nth-of-type(3)')).toEqual({ shown: true, selected: true, draft: true, off: 0 })
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(() => frame.evaluate(() => document.body.dataset.clicked)).toBe('1')
  expect(await page.evaluate(() => window.dash.picked.length)).toBe(1)
  // A change to the thread's pins keeps the selection.
  await pins(page, [])
  await frame.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))
  expect((await selection('.bar:nth-of-type(3)')).shown).toBe(true)

  // od:mode on picks anew, and drops the old selection.
  await page.evaluate(() => window.dash.mode(true))
  await expect.poll(async () => (await selection('.bar:nth-of-type(3)')).selected).toBe(false)
  const legend = await centre(page, frame, '.legend')
  await page.mouse.click(legend.x, legend.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(2)
  expect((await page.evaluate(() => window.dash.picked))[1].anchor).toMatchObject({ selector: 'body > main > p', tag: 'p', text: 'Sales and campaign months' })
  expect(await selection('.legend')).toEqual({ shown: true, selected: true, draft: true, off: 0 })

  // od:mode off drops the selection.
  await page.evaluate(() => window.dash.mode(false))
  await expect.poll(async () => (await selection('.legend')).shown).toBe(false)
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(() => frame.evaluate(() => document.body.dataset.clicked)).toBe('2')
})

const v1Pins: Spec[] = [
  { id: 'bar', selector: '#chart > div:nth-of-type(3)', tag: 'div', text: 'Mar' },
  { id: 'kpi', selector: 'body > main > div:nth-of-type(3)', tag: 'div', text: 'Churn 212' },
  { id: 'legend', selector: 'body > main > p', tag: 'p', text: 'Sales and campaign months' },
  { id: 'title', selector: '#title', tag: 'b', text: 'Sales dashboard' },
  { id: 'deep', selector: '#deep', tag: 'p', text: 'Footnote far down the page' },
  // A stale selector, but its text is on exactly one visible element of its tag.
  { id: 'moved', selector: 'body > main > p:nth-of-type(9)', tag: 'p', text: 'Sales and campaign months' },
  // The script's own host is never a match.
  { id: 'ours', selector: 'dropshelf-pins', tag: 'dropshelf-pins', text: '' },
]

test('after a deploy the moved elements are found and the replaced one is not', async ({ page }) => {
  const found = async () => Object.fromEntries((await located(page))!.map((r) => [r.id, r.found]))
  await open(page, '/')
  await pins(page, v1Pins)
  await expect.poll(found).toEqual({ bar: true, kpi: true, legend: true, title: true, deep: true, moved: true, ours: false })
  await open(page, '/?v=2')
  await pins(page, v1Pins)
  await expect.poll(found).toEqual({ bar: true, kpi: false, legend: true, title: true, deep: true, moved: true, ours: false })
})

test('pins stay on their element after scroll, resize and a DOM insertion, and a click on one is reported', async ({ page }) => {
  const frame = await open(page, '/')
  const sels = { bar: '#chart > div:nth-of-type(3)', legend: 'body > main > p', deep: '#deep' }
  await pins(page, v1Pins.filter((p) => p.id in sels))
  await expect.poll(() => drift(frame, sels)).toBeLessThanOrEqual(1)

  const tip = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const r = host.shadowRoot!.querySelector('.pin[data-id="bar"]')!.getBoundingClientRect()
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
  })
  const f = (await page.locator('#f').boundingBox())!
  await page.mouse.click(f.x + tip.x, f.y + tip.y)
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: false }])

  await frame.evaluate(() => scrollBy(0, 300))
  await expect.poll(() => drift(frame, sels)).toBeLessThanOrEqual(1)
  await page.evaluate(() => window.dash.width(600))
  await expect.poll(() => drift(frame, sels)).toBeLessThanOrEqual(1)
  await frame.evaluate(() => {
    const d = document.createElement('div')
    d.style.height = '120px'
    d.textContent = 'inserted'
    document.querySelector('main')!.prepend(d)
  })
  await expect.poll(() => drift(frame, sels)).toBeLessThanOrEqual(1)
})

test('a pin on a sticky header stays with the header', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, v1Pins.filter((p) => p.id === 'title'))
  await expect.poll(() => drift(frame, { title: '#title' })).toBeLessThanOrEqual(1)
  for (const y of [200, 400, 600]) {
    await frame.evaluate((dy) => scrollTo(0, dy), y)
    await expect.poll(() => drift(frame, { title: '#title' })).toBeLessThanOrEqual(1)
  }
})

test('focus scrolls to a pin and rings it, and a resolved pin is grey and keeps its number', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [{ id: 'deep', selector: '#deep', tag: 'p', text: 'Footnote far down the page' }, { id: 'bar', resolved: true, selector: '#chart > div:nth-of-type(3)', tag: 'div', text: 'Mar' }])
  await page.evaluate(() => window.dash.focus('deep'))
  await expect.poll(() => frame.evaluate(() => scrollY)).toBeGreaterThan(500)
  const look = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const pin = (id: string) => host.shadowRoot!.querySelector(`.pin[data-id="${id}"]`)!
    const draft = getComputedStyle(host.shadowRoot!.querySelector('.draft')!).backgroundColor
    return { ringed: pin('deep').classList.contains('act'), number: pin('bar').textContent, grey: getComputedStyle(pin('bar').querySelector('.g')!).backgroundColor, draft }
  })
  // Grey, never green: green means done. The unsent spot is the lighter teal.
  expect(look).toEqual({ ringed: true, number: '1', grey: 'rgb(148, 163, 184)', draft: 'rgb(45, 212, 191)' })
})

test('M and Esc reach the dashboard, and not from a field', async ({ page }) => {
  const frame = await open(page, '/form')
  await frame.locator('#para').click()
  await page.keyboard.press('m')
  await page.keyboard.press('Escape')
  await frame.locator('#field').click()
  await page.keyboard.press('m')
  await page.keyboard.press('Escape')
  await page.waitForTimeout(200)
  expect(await page.evaluate(() => window.dash.keys)).toEqual(['m', 'Escape'])
})

test('messages from another origin or another window are ignored', async ({ page }) => {
  const frame = await open(page, '/forged')
  // The stranger's frame and the page itself have both posted od:mode and od:pins by now.
  await frame.locator('#stranger').waitFor()
  await page.waitForTimeout(500)
  const target = await centre(page, frame, '#target')
  await page.mouse.click(target.x, target.y)
  await expect.poll(() => frame.evaluate(() => document.body.dataset.clicked)).toBe('yes')
  expect(await page.evaluate(() => window.dash.picked)).toEqual([])
  const ids = await page.evaluate(() => window.dash.all.filter((m: { type: string }) => m.type === 'od:located').flatMap((m: { results: { id: string }[] }) => m.results.map((r) => r.id)))
  expect(ids).toEqual([])
  // Nor do they highlight, track or move the focus: with a real pin from the dashboard, the forged
  // od:highlight, od:track and od:refocus for it, sent again now, do nothing.
  await pins(page, [{ id: 'real', selector: '#target', tag: 'p', text: 'Click me' }])
  await expect.poll(() => marker(frame, 'real')).not.toBeNull()
  await frame.evaluate(() => (window as unknown as { forge: () => void }).forge())
  await page.waitForTimeout(300)
  expect((await marker(frame, 'real'))!.emph).toBe(false)
  expect(await page.evaluate(() => window.dash.rects)).toEqual([])
  expect(await page.evaluate(() => window.dash.presses)).toBe(0)
  expect(await focusedMarker(frame)).toBeNull()
})

test("the drop's own dropshelf-pins element is not ours", async ({ page }) => {
  const frame = await open(page, '/own-element')
  const names = await frame.evaluate(() => ({
    ours: [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!.localName,
    theirs: document.getElementById('theirs')!.shadowRoot!.textContent,
  }))
  expect(names.ours).toMatch(/^dropshelf-pins-[a-z0-9]+$/)
  expect(names.theirs).toBe("the page's own")

  await pins(page, [{ id: 't', selector: '#target', tag: 'p', text: 'A paragraph to pin' }, { id: 'theirs', selector: '#theirs', tag: 'dropshelf-pins', text: '' }])
  await expect.poll(async () => (await located(page))?.map((r) => [r.id, r.found])).toEqual([['t', true], ['theirs', true]])
  // The pin is drawn above the page's own full-page layer at z-index 99999.
  const onTop = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const r = host.shadowRoot!.querySelector('.pin[data-id="t"]')!.getBoundingClientRect()
    return document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) === host
  })
  expect(onTop).toBe(true)
  // Picking goes past the script's own host to whatever the page has on top.
  await page.evaluate(() => window.dash.mode(true))
  const target = await centre(page, frame, '#target')
  await page.mouse.click(target.x, target.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.map((p: { anchor: { selector: string } }) => p.anchor.selector))).toEqual(['#cover'])
})

test("a meta CSP of script-src 'none' does not stop the script", async ({ page }) => {
  await open(page, '/strict-none')
  expect((await page.evaluate(() => window.dash.ready)).path).toBe('/strict-none')
})

test('a pin on a header made fixed by a class keeps up with it', async ({ page }) => {
  const frame = await open(page, '/stuck')
  await pins(page, [{ id: 'title', selector: '#title', tag: 'b', text: 'Sales dashboard' }])
  await expect.poll(() => drift(frame, { title: '#title' })).toBeLessThanOrEqual(1)
  // The first scroll adds the class; the second only scrolls, with the header now fixed.
  for (const y of [600, 1200]) {
    await frame.evaluate((dy) => scrollTo(0, dy), y)
    await expect.poll(() => drift(frame, { title: '#title' })).toBeLessThanOrEqual(1)
  }
})

test('a dashboard on another port of the same host still answers', async ({ page }) => {
  await page.goto('http://localhost:7114/')
  await page.evaluate(() => window.dash.open('/form?od-test=1'))
  await expect.poll(() => page.evaluate(() => window.dash.ready), { timeout: 3_000 }).not.toBeNull()
})

test('a pin inside an inner scroll container follows it', async ({ page }) => {
  const frame = await open(page, '/scroller')
  await pins(page, [{ id: 'three', selector: '#three', tag: 'p', text: 'Three' }])
  await expect.poll(() => drift(frame, { three: '#three' })).toBeLessThanOrEqual(1)
  await frame.evaluate(() => { document.getElementById('box')!.scrollTop = 80 })
  await expect.poll(() => drift(frame, { three: '#three' })).toBeLessThanOrEqual(1)
})

// ---- links that leave the drop ----
const STRANGER = 'http://127.0.0.1:7113'

test('a link that leaves the drop opens in a new tab, an ordinary one, and the frame stays where it was', async ({ page }) => {
  const frame = await open(page, '/links')
  const [tab] = await Promise.all([page.waitForEvent('popup'), frame.locator('#out').click()])
  await tab.waitForURL(STRANGER + '/away')
  expect(frame.url()).toContain('/links')
  expect(await tab.evaluate(() => window.opener)).toBeNull()
  // A tab that inherited the frame's sandbox could not show a dialog: confirm() would answer false at once.
  tab.once('dialog', (d) => void d.accept())
  expect(await tab.evaluate(() => confirm('still here?'))).toBe(true)
})

test('a page in the frame saves a file it made', async ({ page }) => {
  const frame = await open(page, '/links')
  const [file] = await Promise.all([page.waitForEvent('download'), frame.locator('#save').click()])
  expect(file.suggestedFilename()).toBe('votes.csv')
})

test('a click on markup inside such a link, and a link that asks for the whole tab, open a new tab too', async ({ page }) => {
  const frame = await open(page, '/links')
  const [first] = await Promise.all([page.waitForEvent('popup'), frame.locator('#inner').click()])
  await first.waitForURL(STRANGER + '/nested')
  const [second] = await Promise.all([page.waitForEvent('popup'), frame.locator('#top').click()])
  await second.waitForURL(STRANGER + '/top')
  expect(page.url()).toBe('http://localhost:7111/')
  expect(frame.url()).toContain('/links')
})

test('a _top link asks the viewer to open a drop only on its own dashboard and when it offers drop links', async ({ page }) => {
  const frame = await open(page, '/links')
  const link = frame.locator('#top')
  const url = new URL('/drops/lunch-votes', page.url()).href
  const requests = () => page.evaluate(() => window.dash.all.filter((m: { type: string }) => m.type === 'od:open-drop'))
  await link.evaluate((a, href) => a.setAttribute('href', href), url)

  // The stand-in starts with the handshake of an older viewer.
  const [tab] = await Promise.all([page.waitForEvent('popup'), link.click()])
  await expect(tab).toHaveURL(url)
  await tab.close()
  expect(await requests()).toEqual([])

  await page.evaluate(() => {
    window.dash.ready = null
    window.dash.send({ type: 'od:hello', groups: true, dropLinks: true })
  })
  await expect.poll(() => page.evaluate(() => window.dash.ready)).not.toBeNull()
  await link.click()
  const expected = [{ type: 'od:open-drop', slug: 'lunch-votes' }]
  await expect.poll(requests).toEqual(expected)
  expect(page.context().pages()).toHaveLength(1)
  expect(frame.url()).toContain('/links')

  const away = STRANGER + '/drops/lunch-votes'
  await link.evaluate((a, href) => a.setAttribute('href', href), away)
  const [other] = await Promise.all([page.waitForEvent('popup'), link.click()])
  await other.waitForURL(away)
  expect(await requests()).toEqual(expected)
})

test('a _top link the viewer cannot follow still opens in a new tab', async ({ page }) => {
  const frame = await open(page, '/links')
  const link = frame.locator('#top')
  const offerLinks = async (dropLinks: boolean) => {
    await page.evaluate((dropLinks) => {
      window.dash.ready = null
      window.dash.send({ type: 'od:hello', groups: true, dropLinks })
    }, dropLinks)
    await expect.poll(() => page.evaluate(() => window.dash.ready)).not.toBeNull()
  }
  const expectNewTab = async (slug: string) => {
    const url = new URL('/drops/' + slug, page.url()).href
    await link.evaluate((a, href) => a.setAttribute('href', href), url)
    const [tab] = await Promise.all([page.waitForEvent('popup'), link.click()])
    await expect(tab).toHaveURL(url)
    await tab.close()
  }

  await offerLinks(false)
  await expectNewTab('team-quiz')
  await offerLinks(true)
  const current = new URL(frame.url()).hostname.split('.')[0]
  for (const slug of [current, 'a--b', '-quiz', 'quiz-', 'a'.repeat(54)]) await expectNewTab(slug)
  // An older viewer may still advertise links on a browser without user activation.
  await frame.evaluate(() => { Object.defineProperty(navigator, 'userActivation', { value: undefined }) })
  await expectNewTab('team-quiz')
  expect(await page.evaluate(() => window.dash.all.some((m: { type: string }) => m.type === 'od:open-drop'))).toBe(false)
})

test('a link to another page of the drop, and a link the page handles itself, are left alone', async ({ page }) => {
  let tabs = 0
  page.on('popup', () => tabs++)
  const frame = await open(page, '/links')
  await frame.locator('#handled').click()
  await expect.poll(() => frame.evaluate(() => document.body.dataset.handled)).toBe('yes')
  await frame.locator('#in').click()
  await expect.poll(() => page.frames().some((f) => f.url().startsWith(DROP + '/form'))).toBe(true)
  expect(tabs).toBe(0)
})

test("a page the drop frames itself keeps its links: only the dashboard's frame is changed", async ({ page }) => {
  let tabs = 0
  page.on('popup', () => tabs++)
  await open(page, '/nest')
  const inner = page.frames().find((f) => f.url().startsWith(DROP + '/links'))!
  await inner.locator('#out').click()
  await expect.poll(() => page.frames().some((f) => f.url() === STRANGER + '/away')).toBe(true)
  expect(tabs).toBe(0)
})

// ---- markers are buttons, and wear a ring when pointed at ----

const BAR: Spec = { id: 'bar', number: 3, selector: '#chart > div:nth-of-type(3)', tag: 'div', text: 'Mar' }
const DEEP: Spec = { id: 'deep', number: 4, selector: '#deep', tag: 'p', text: 'Footnote far down the page' }
const TITLE: Spot = { selector: '#title', tag: 'b', text: 'Sales dashboard', point: { x: 0.2, y: 0.5 } }
const MARCH: Spot = { selector: BAR.selector, tag: BAR.tag, text: BAR.text, point: { x: 0.5, y: 0.5 } }
const groupMode = (page: Page, on: boolean, spots: Spot[]) =>
  page.evaluate((mode) => window.dash.send({ type: 'od:mode', group: true, ...mode }), { on, spots })

const draftLabels = (page: Page) =>
  page.evaluate(() => window.dash.all.filter((m: { type: string }) => m.type === 'od:draft').at(-1)?.spots)

test('a removed draft spot cannot move to a sibling with the same text', async ({ page }) => {
  const frame = await open(page, '/')
  await frame.locator('#title').evaluate((el) => { el.innerHTML = '<button>Vote</button><button>Vote</button>' })
  const buttons = [1, 2].map((n) => ({ selector: `#title > button:nth-of-type(${n})`, tag: 'button', text: 'Vote' }))
  await groupMode(page, false, buttons)
  await expect(frame.locator('.draft:visible')).toHaveCount(2)
  await frame.locator('#title button').first().evaluate((el) => el.remove())
  await expect.poll(() => draftLabels(page)).toEqual([
    { selector: buttons[0].selector, text: null }, { selector: buttons[1].selector, text: 'Vote' },
  ])
  await groupMode(page, true, buttons)
  await expect(frame.getByRole('button', { name: 'Remove spot' })).toHaveCount(1)
})

test('a draft follows a label updated by changing visibility', async ({ page }) => {
  const frame = await open(page, '/')
  const title = frame.locator('#title')
  await title.evaluate((el) => { el.innerHTML = '<span>March</span><span hidden>April</span>' })
  await groupMode(page, false, [{ ...TITLE, text: 'March' }])
  await expect.poll(() => draftLabels(page)).toEqual([{ selector: '#title', text: 'March' }])
  await title.evaluate((el) => el.querySelectorAll('span').forEach((span) => { span.hidden = !span.hidden }))
  await expect.poll(() => draftLabels(page)).toEqual([{ selector: '#title', text: 'April' }])
})

test('a live draft follows the selected node through edits, undo and a missing spot', async ({ page }) => {
  const frame = await open(page, '/')
  const title = frame.locator('#title')
  await groupMode(page, false, [TITLE])
  await page.evaluate(() => window.dash.track('draft'))
  await expect(frame.locator('.draft:visible')).toHaveCount(1)
  await title.evaluate((el) => { el.textContent = 'Live total' })
  await expect.poll(() => draftLabels(page)).toEqual([{ selector: '#title', text: 'Live total' }])
  await groupMode(page, true, [TITLE, MARCH])
  const remove = frame.getByRole('button', { name: 'Remove spot' })
  await expect(remove).toHaveCount(2)
  await groupMode(page, true, [MARCH])
  await expect(remove).toHaveCount(1)
  await groupMode(page, true, [TITLE, MARCH])
  await expect(remove).toHaveCount(2)
  await groupMode(page, false, [TITLE])
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', inView: true })
  const previous = (await lastRect(page))!.rect
  await title.evaluate((el) => el.remove())
  await expect.poll(() => draftLabels(page)).toEqual([{ selector: '#title', text: null }])
  await expect(frame.locator('.draft:visible')).toHaveCount(0)
  expect((await lastRect(page))!.rect).toEqual(previous)
  await page.evaluate(() => window.dash.mode(false))
  await expect.poll(() => lastRect(page)).toMatchObject({ rect: null })
})

test('a viewer without grouping still gets a single pick with Shift held', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => {
    window.dash.send({ type: 'od:hello' })
    window.dash.mode(true)
  })
  const bar = await centre(page, frame, BAR.selector)
  await page.keyboard.down('Shift')
  await page.mouse.click(bar.x, bar.y)
  await page.keyboard.up('Shift')
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  await expect(frame.locator('.draft')).toBeVisible()
  await expect(frame.locator('.catch')).toBeHidden()
})

test('Shift-click starts a group and further picks wait for the dashboard to toggle its pins', async ({ page }) => {
  const frame = await open(page, '/')
  const bar = await centre(page, frame, BAR.selector)
  const title = await centre(page, frame, '#title')
  await page.evaluate(() => window.dash.mode(true))
  await page.keyboard.down('Shift')
  await page.mouse.click(bar.x, bar.y)
  await page.keyboard.up('Shift')
  await page.mouse.click(title.x, title.y)
  const picks = () => page.evaluate(() => window.dash.picked)
  await expect.poll(picks).toMatchObject([{ shift: true, anchor: { selector: BAR.selector } }, { anchor: { selector: '#title' } }])
  expect((await picks())[1]).not.toHaveProperty('shift')
  await groupMode(page, true, [MARCH, TITLE])
  const remove = frame.getByRole('button', { name: 'Remove spot' })
  await expect(remove).toHaveCount(2)
  await expect(frame.locator('.outline.sel')).toHaveCount(2)
  await page.mouse.click(bar.x - 8, bar.y)
  await expect.poll(async () => (await picks())[2]?.anchor.selector).toBe(BAR.selector)
  await expect(remove).toHaveCount(2)
  await groupMode(page, true, [TITLE])
  await expect(remove).toHaveCount(1)
  await remove.press('Enter')
  await expect.poll(async () => (await picks())[3]?.anchor.selector).toBe(TITLE.selector)
  await groupMode(page, true, [])
  await expect(remove).toHaveCount(0)
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(async () => (await picks())[4]?.anchor.selector).toBe(BAR.selector)
  expect(await frame.evaluate(() => document.body.dataset.clicked)).toBeUndefined()
})

test('the red remove pin stays at the draft point and targets its spot even over a neighbour', async ({ page }) => {
  const frame = await open(page, '/')
  const march = { ...MARCH, point: { x: 0.95, y: 0.5 } }
  await pins(page, [BAR])
  const saved = frame.getByRole('button', { name: 'Comment 3' })
  await groupMode(page, false, [march])
  const draft = frame.locator('.draft:visible')
  await expect(draft).toBeVisible()
  const original = (await draft.boundingBox())!
  await groupMode(page, true, [march])
  const remove = frame.getByRole('button', { name: 'Remove spot' })
  await expect(remove).toBeVisible()
  expect(await remove.boundingBox()).toEqual(original)
  await expect(remove.locator('svg')).toBeVisible()
  await expect(remove.locator('.g')).toHaveCSS('background-color', 'rgb(194, 38, 30)')
  await expect(saved).toHaveText('3')
  // The teardrop's tip is on March but its centre lies on April.
  const april = (await frame.locator('#chart > div:nth-of-type(4)').boundingBox())!
  expect(original.x + original.width / 2).toBeGreaterThan(april.x)
  await remove.click()
  await expect.poll(() => page.evaluate(() => window.dash.picked)).toMatchObject([{ anchor: { selector: march.selector } }])
  expect(await page.evaluate(() => window.dash.clicked)).toEqual([])
  await groupMode(page, false, [march])
  await expect(remove).toHaveCount(0)
  expect(await draft.boundingBox()).toEqual(original)
  await expect(saved).toBeVisible()
})

test('Shift-click from a single or grouped draft picks without dismissing it or activating the page', async ({ page }) => {
  const frame = await open(page, '/')
  const bar = await centre(page, frame, BAR.selector)
  const title = await centre(page, frame, '#title')
  await page.evaluate(() => window.dash.mode(true))
  await page.mouse.click(title.x, title.y)
  await expect(frame.locator('.draft:visible')).toHaveCount(1)
  await page.evaluate(() => window.dash.track('draft'))
  for (const count of [1, 2]) {
    if (count === 2) {
      await groupMode(page, false, [TITLE, MARCH])
      await expect(frame.locator('.draft:visible')).toHaveCount(2)
    }
    // Focus is in the dashboard's composer when Shift goes down.
    await page.evaluate(() => document.body.appendChild(document.createElement('textarea')).focus())
    await page.keyboard.down('Shift')
    await page.mouse.click(bar.x, bar.y)
    await page.keyboard.up('Shift')
    await expect.poll(() => page.evaluate((i) => window.dash.picked[i], count)).toMatchObject({ shift: true, anchor: { selector: BAR.selector } })
    expect(await page.evaluate(() => window.dash.presses)).toBe(0)
    expect(await frame.evaluate(() => document.body.dataset.clicked)).toBeUndefined()
  }
  await page.evaluate(() => window.dash.mode(false))
  await expect(frame.locator('.outline.sel:visible')).toHaveCount(0)
  await frame.locator(BAR.selector).click()
  await expect.poll(() => frame.evaluate(() => document.body.dataset.clicked)).toBe('1')
})

test('Shift-clicking a link from a draft adds the spot without opening the link', async ({ page }) => {
  const frame = await open(page, '/links')
  await page.evaluate(() => window.dash.mode(true))
  const from = await centre(page, frame, '#handled')
  await page.mouse.click(from.x, from.y)
  await expect(frame.locator('.draft:visible')).toHaveCount(1)
  await frame.locator('#in').click({ modifiers: ['Shift'] })
  await expect.poll(() => page.evaluate(() => window.dash.picked[1])).toMatchObject({ shift: true, anchor: { selector: '#in' } })
  expect(page.context().pages()).toHaveLength(1)
  expect(frame.url()).toContain('/links')
})

test.describe('group picker on touch screens', () => {
  test.use({ hasTouch: true })
  test('taps pick one spot each, even over an existing marker, until navigation', async ({ page }) => {
    const frame = await open(page, '/')
    await pins(page, [BAR])
    await expect(frame.getByRole('button', { name: 'Comment 3' })).toBeVisible()
    const at = await middle(page, frame, 'bar')
    await groupMode(page, true, [TITLE])
    await expect(frame.locator('.outline.sel:visible')).toHaveCount(1)
    await page.touchscreen.tap(at.x, at.y)
    await page.touchscreen.tap(at.x, at.y)
    await expect.poll(() => page.evaluate(() => window.dash.picked)).toMatchObject([{ anchor: { selector: BAR.selector } }, { anchor: { selector: BAR.selector } }])
    await frame.getByRole('button', { name: 'Remove spot' }).tap()
    await expect.poll(() => page.evaluate(() => window.dash.picked[2]?.anchor.selector)).toBe(TITLE.selector)
    expect(await page.evaluate(() => window.dash.clicked)).toEqual([])
    await frame.evaluate(() => { location.hash = '#/next' })
    await expect(frame.locator('.outline.sel:visible')).toHaveCount(0)
    await page.touchscreen.tap(at.x, at.y)
    await expect.poll(() => frame.evaluate(() => document.body.dataset.clicked)).toBe('1')
  })
})

/** What a marker looks like where it is drawn: its classes, its box, its ring, and its glyph's transform. */
function marker(frame: Frame, id: string) {
  return frame.evaluate((pinId) => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const pin = host.shadowRoot!.querySelector(`.pin[data-id="${pinId}"]`)
    if (!pin) return null
    const r = pin.getBoundingClientRect()
    const g = pin.querySelector('.g')
    const gs = g ? getComputedStyle(g) : null
    return {
      tag: pin.localName, emph: pin.classList.contains('emph'), shadow: getComputedStyle(pin).boxShadow,
      box: [r.left, r.top, r.width, r.height].map((v) => Math.round(v * 10) / 10),
      transform: gs?.transform ?? null, origin: gs?.transformOrigin ?? null,
    }
  }, id)
}
/** The page coordinates of a marker's middle. */
async function middle(page: Page, frame: Frame, id: string) {
  const m = (await marker(frame, id))!
  const f = (await page.locator('#f').boundingBox())!
  return { x: f.x + m.box[0] + m.box[2] / 2, y: f.y + m.box[1] + m.box[3] / 2 }
}
const hover = (page: Page) => page.evaluate(() => window.dash.hover as string | null | undefined)
/** Every od:hover the dashboard was sent, in order. */
const hovers = (page: Page) => page.evaluate(() => window.dash.all.filter((m: { type: string }) => m.type === 'od:hover').map((m: { id: string | null }) => m.id) as (string | null)[])

test('a marker is a 26px teardrop with a thin white edge drawn inside it, and the draft pin has its shape', async ({ page }) => {
  const frame = await open(page, '/form')
  await pins(page, [{ id: 'para', number: 3, selector: '#para', tag: 'p', text: 'A paragraph' }])
  await expect(frame.getByRole('button', { name: 'Comment 3' })).toBeVisible()
  const look = await frame.evaluate(() => {
    const root = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!.shadowRoot!
    const of = (el: Element) => {
      const s = getComputedStyle(el)
      // The edge is a shadow inside the shape, so it is as thin on a screen of one pixel to the point.
      return { tip: s.borderTopLeftRadius, round: s.borderBottomRightRadius, border: s.borderTopWidth, edge: /inset/.test(s.boxShadow) && /rgb\(255, 255, 255\)/.test(s.boxShadow) }
    }
    const g = root.querySelector('.pin .g')!
    const r = g.getBoundingClientRect()
    return { pin: of(g), draft: of(root.querySelector('.draft')!), size: [r.width, r.height], line: getComputedStyle(root.querySelector('.pin')!).lineHeight }
  })
  const shape = { tip: '4px', round: '13px', border: '0px', edge: true }
  expect(look).toEqual({ pin: shape, draft: shape, size: [26, 26], line: '26px' })
})

test('a marker is a button named for its number, and Tab reaches it', async ({ page, browserName }) => {
  const frame = await open(page, '/form')
  await pins(page, [{ id: 'para', number: 3, selector: '#para', tag: 'p', text: 'A paragraph' }])
  await expect(frame.getByRole('button', { name: 'Comment 3' })).toBeVisible()
  expect((await marker(frame, 'para'))!.tag).toBe('button')
  await frame.locator('#field').focus()
  // Safari keeps Tab for fields unless Option is held.
  await page.keyboard.press(browserName === 'webkit' ? 'Alt+Tab' : 'Tab')
  await expect(frame.getByRole('button', { name: 'Comment 3' })).toBeFocused()
})

test('hovering a marker reports it, and leaving reports null', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  expect(await hover(page)).toBeUndefined()
  const at = await middle(page, frame, 'bar')
  await page.mouse.move(at.x, at.y)
  await expect.poll(() => hover(page)).toBe('bar')
  await page.mouse.move(at.x + 200, at.y + 200)
  await expect.poll(() => hover(page)).toBeNull()
  // Said once each, and only on a change.
  expect(await hovers(page)).toEqual(['bar', null])
})

test("the keyboard's focus counts as the pointer does, and a step from one marker to the next says each once", async ({ page, browserName }) => {
  const frame = await open(page, '/form')
  await pins(page, [
    { id: 'field', number: 1, selector: '#field', tag: 'input', text: '' },
    { id: 'para', number: 2, selector: '#para', tag: 'p', text: 'A paragraph' },
  ])
  await expect.poll(() => marker(frame, 'para')).not.toBeNull()
  // Safari keeps Tab for fields unless Option is held.
  const tab = browserName === 'webkit' ? 'Alt+Tab' : 'Tab'
  await frame.locator('#field').focus()
  await page.keyboard.press(tab)
  await expect.poll(() => hover(page)).toBe('field')
  expect((await marker(frame, 'field'))!.emph).toBe(true)
  await page.keyboard.press(tab)
  await expect.poll(() => hover(page)).toBe('para')
  await page.keyboard.press('Shift+' + tab)
  await expect.poll(() => hover(page)).toBe('field')
  await page.keyboard.press('Shift+' + tab)
  await expect.poll(() => hover(page)).toBeNull()
  // No null between two markers: the dashboard would close its card and open it again.
  expect(await hovers(page)).toEqual(['field', 'para', 'field', null])
})

test('a hovered marker that goes takes its hover along', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  const at = await middle(page, frame, 'bar')
  await page.mouse.move(at.x, at.y)
  await expect.poll(() => hover(page)).toBe('bar')
  await pins(page, [])
  await expect.poll(() => hover(page)).toBeNull()
  expect(await hovers(page)).toEqual(['bar', null])
})

test('a highlight emphasises its marker and never scrolls', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR, DEEP])
  await expect.poll(() => marker(frame, 'deep')).not.toBeNull()
  await page.evaluate(() => window.dash.highlight('deep'))
  await expect.poll(async () => (await marker(frame, 'deep'))!.emph).toBe(true)
  expect((await marker(frame, 'bar'))!.emph).toBe(false)
  expect(await frame.evaluate(() => scrollY)).toBe(0)
  await page.evaluate(() => window.dash.highlight(null))
  await expect.poll(async () => (await marker(frame, 'deep'))!.emph).toBe(false)
  expect(await frame.evaluate(() => scrollY)).toBe(0)
})

test("the emphasis is a ring around the marker, at once: nothing grows or moves, with or without reduced motion", async ({ page }) => {
  for (const reducedMotion of ['no-preference', 'reduce'] as const) {
    await page.emulateMedia({ reducedMotion })
    const frame = await open(page, '/')
    await pins(page, [BAR])
    await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
    const before = (await marker(frame, 'bar'))!
    expect(before.shadow).not.toContain('rgb(94, 234, 212)')
    await page.evaluate(() => window.dash.highlight('bar'))
    await expect.poll(async () => (await marker(frame, 'bar'))!.emph).toBe(true)
    // No transition to wait out: the ring is there in the same frame, and the glyph never transforms.
    const during = (await marker(frame, 'bar'))!
    expect(during.shadow).toContain('rgb(94, 234, 212)')
    expect(during.transform).toBe('none')
    expect(during.box).toEqual(before.box)
    expect(await frame.evaluate(() => {
      const root = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!.shadowRoot!
      const g = getComputedStyle(root.querySelector('.pin .g')!)
      return [g.transitionDuration, getComputedStyle(root.querySelector('.pin')!).transitionDuration]
    })).toEqual(['0s', '0s'])
  }
})

test('the draft pin does not emphasise', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.mode(true))
  const bar = await centre(page, frame, '.bar >> nth=2')
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  // The draft pin hangs to the bottom right of the click.
  await page.mouse.move(bar.x + 10, bar.y + 10)
  await page.waitForTimeout(400)
  const draft = await frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const d = host.shadowRoot!.querySelector('.draft')!
    return { emph: d.classList.contains('emph'), transform: getComputedStyle(d).transform, shown: getComputedStyle(d).display }
  })
  expect(draft).toEqual({ emph: false, transform: 'none', shown: 'block' })
  expect(await hover(page)).toBeUndefined()
})

test('a tap emphasises once and settles', async ({ browser }) => {
  const context = await browser.newContext({ hasTouch: true, baseURL: 'http://localhost:7111' })
  const page = await context.newPage()
  try {
    const frame = await open(page, '/')
    await pins(page, [BAR])
    await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
    // Record whether the marker was ever emphasised, since the tap's emphasis is over quickly.
    await frame.evaluate(() => {
      const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
      const pin = host.shadowRoot!.querySelector('.pin[data-id="bar"]')!
      const w = window as unknown as { sawEmph: boolean }
      w.sawEmph = false
      new MutationObserver(() => {
        if (pin.classList.contains('emph')) w.sawEmph = true
      }).observe(pin, { attributes: true, attributeFilter: ['class'] })
    })
    await frame.getByRole('button', { name: 'Comment 3' }).tap()
    await expect.poll(() => frame.evaluate(() => (window as unknown as { sawEmph: boolean }).sawEmph)).toBe(true)
    await page.waitForTimeout(600)
    expect((await marker(frame, 'bar'))!.emph).toBe(false)
    expect(await page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: false }])
    // A touch is not a hover.
    expect(await hover(page)).toBeUndefined()
  } finally {
    await context.close()
  }
})

// ---- where a marker is, a press on the page, and a click from the keyboard ----

type Rect = { left: number; top: number; width: number; height: number }
type Report = { id: string; rect: Rect | null; inView: boolean }
const rects = (page: Page) => page.evaluate(() => window.dash.rects as Report[])
const lastRect = async (page: Page) => (await rects(page)).at(-1) ?? null
/** The box of a marker, or of the draft pin, measured where it is drawn; null while it is not there. */
function measured(frame: Frame, id: string, index = 0) {
  return frame.evaluate(({ pinId, index }) => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    const el = host.shadowRoot!.querySelectorAll(pinId === 'draft' ? '.draft' : `.pin[data-id="${pinId}"]`)[index]
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { left: r.left, top: r.top, width: r.width, height: r.height }
  }, { pinId: id, index })
}
const near = (a: Rect | null, b: Rect | null) => !!a && !!b && (['left', 'top', 'width', 'height'] as const).every((k) => Math.abs(a[k] - b[k]) <= 0.5)
function focusedMarker(frame: Frame) {
  return frame.evaluate(() => {
    const host = [...document.documentElement.children].find((c) => c.shadowRoot?.querySelector('.pins'))!
    return (host.shadowRoot!.activeElement as HTMLElement | null)?.dataset.id ?? null
  })
}

test('a restored group tracks an in-view draft marker and can return to a single spot', async ({ page }) => {
  const frame = await open(page, '/')
  await groupMode(page, false, [MARCH, { selector: '#deep', tag: 'p', text: '', point: { x: 0, y: 1 } }])
  await page.evaluate(() => window.dash.track('draft'))
  await expect(frame.locator('.draft:visible')).toHaveCount(2)
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', inView: true })
  expect(near((await lastRect(page))!.rect, await measured(frame, 'draft'))).toBe(true)
  await groupMode(page, true, [TITLE])
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', rect: null })
  await groupMode(page, false, [TITLE])
  await expect(frame.locator('.draft:visible')).toHaveCount(1)
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'draft'))).toBe(true)
  await page.evaluate(() => window.dash.mode(false))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', rect: null })
})

test('a group card follows the hovered or focused marker until a click holds it in place', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [{ ...DEEP, point: { x: 0.5, y: 1 }, additional: [TITLE, MARCH] }])
  const markers = frame.getByRole('button', { name: 'Comment 4' })
  const tracks = async (index: number) => near((await lastRect(page))?.rect ?? null, await measured(frame, 'deep', index))
  await markers.nth(1).hover()
  await expect.poll(() => hover(page)).toBe('deep')
  await page.evaluate(() => window.dash.track('deep'))
  await expect.poll(() => tracks(1)).toBe(true)
  await markers.nth(2).hover()
  await expect.poll(() => tracks(2)).toBe(true)
  await page.mouse.move(0, 0)
  await markers.nth(1).focus()
  await expect.poll(() => tracks(1)).toBe(true)
  await page.keyboard.press('Enter')
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'deep', key: true }])
  await markers.nth(2).hover()
  await page.evaluate(() => window.dash.track('deep'))
  await expect.poll(async () => (await rects(page)).length).toBeGreaterThanOrEqual(4)
  expect(await tracks(1)).toBe(true)
  await page.evaluate(() => window.dash.track(null))
  await page.mouse.move(0, 0)
  await markers.nth(2).hover()
  await page.evaluate(() => window.dash.track('deep'))
  await expect.poll(() => tracks(2)).toBe(true)
})

test('group markers share a number, hover and focus but track and refocus the clicked spot', async ({ page }) => {
  const frame = await open(page, '/')
  const group = { ...BAR, additional: [TITLE] }
  await pins(page, [group])
  const markers = frame.getByRole('button', { name: 'Comment 3' })
  await expect(markers).toHaveText(['3', '3'])
  const title = (await frame.locator('#title').boundingBox())!
  const second = (await markers.nth(1).boundingBox())!
  expect(second.x).toBeCloseTo(title.x + 0.2 * title.width, 0)
  expect(second.y).toBeCloseTo(title.y + 0.5 * title.height, 0)
  await markers.first().hover()
  await expect.poll(() => hover(page)).toBe('bar')
  await expect(frame.locator('.pin.emph')).toHaveCount(2)
  await page.mouse.move(0, 0)
  await expect(frame.locator('.pin.emph')).toHaveCount(0)
  await markers.nth(1).focus()
  await expect(frame.locator('.pin.emph')).toHaveCount(2)
  await page.keyboard.press('Enter')
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: true }])
  await page.evaluate(() => window.dash.track('bar'))
  const tracks = async (index: number) => near((await lastRect(page))?.rect ?? null, await measured(frame, 'bar', index))
  await expect.poll(() => tracks(1)).toBe(true)
  await pins(page, [{ ...group, resolved: true }])
  await expect(frame.locator('.pin.done')).toHaveCount(2)
  await frame.evaluate(() => scrollTo(0, 60))
  await page.evaluate(() => {
    document.body.appendChild(document.createElement('textarea')).focus()
    window.dash.refocus('bar')
  })
  await expect(markers.nth(1)).toBeFocused()
  expect(await tracks(1)).toBe(true)
  await markers.first().click()
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: true }, { id: 'bar', key: false }])
  // The dashboard already tracks this comment and therefore need not ask again.
  await expect.poll(() => tracks(0)).toBe(true)
})

test('a group with repeated labels keeps just the direct match after a removal', async ({ page }) => {
  const frame = await open(page, '/')
  await frame.evaluate(() => {
    for (const id of ['first', 'second']) {
      const el = document.createElement('button')
      el.id = id
      el.textContent = 'Book'
      document.body.prepend(el)
    }
  })
  const button = { selector: '#first', tag: 'button', text: 'Book' }
  await pins(page, [{ ...button, id: 'pair', number: 7, additional: [{ ...button, selector: '#second' }] }])
  const both = frame.getByRole('button', { name: 'Comment 7' })
  await expect(both).toHaveCount(2)
  await frame.locator('#first').evaluate((el) => el.remove())
  await expect(both).toHaveCount(1)
})

test('a group reports one location and keeps the remaining marker until every spot is gone', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [{ ...BAR, additional: [TITLE] }])
  const result = (found: boolean, visible: boolean) => [{ id: 'bar', found, visible }]
  await expect.poll(() => located(page)).toEqual(result(true, true))
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'bar', inView: true })
  await frame.locator(BAR.selector).evaluate((el) => el.remove())
  await expect(frame.locator('.pin')).toHaveCount(1)
  expect(await located(page)).toEqual(result(true, true))
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'bar'))).toBe(true)
  await frame.evaluate(() => { document.getElementById('title')!.hidden = true })
  await expect.poll(() => located(page)).toEqual(result(true, false))
  await frame.evaluate(() => document.getElementById('title')!.remove())
  await expect.poll(() => located(page)).toEqual(result(false, false))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'bar', rect: null })
})

test('tracking a posted marker reports its box once, then on change', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  expect(await rects(page)).toEqual([])
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  const first = (await rects(page))[0]
  expect(Object.keys(first).sort()).toEqual(['id', 'inView', 'rect', 'type'])
  expect(first.id).toBe('bar')
  expect(first.inView).toBe(true)
  expect(near(first.rect, await measured(frame, 'bar'))).toBe(true)
  // Nothing moves, so nothing more is said.
  await page.waitForTimeout(300)
  expect((await rects(page)).length).toBe(1)
  // The page's own scroll moves the marker in the frame's viewport.
  await frame.evaluate(() => scrollTo(0, 40))
  await expect.poll(async () => (await lastRect(page))!.rect!.top).toBeCloseTo(first.rect!.top - 40, 0)
  expect((await lastRect(page))!.rect!.left).toBeCloseTo(first.rect!.left, 0)
})

test("tracking the draft reports the draft pin's box, not the pointer's", async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.mode(true))
  const f = (await page.locator('#f').boundingBox())!
  // Into the word "campaign", where the pin hangs from the foot of the line and not from the pointer.
  const word = await frame.evaluate(() => {
    const t = document.querySelector('.legend')!.firstChild as Text
    const range = document.createRange()
    const i = t.data.indexOf('campaign')
    range.setStart(t, i + 3)
    range.setEnd(t, i + 4)
    const r = range.getBoundingClientRect()
    return { x: r.left + r.width / 2, y: r.top + 2 }
  })
  await page.mouse.move(f.x + word.x, f.y + word.y)
  await page.mouse.click(f.x + word.x, f.y + word.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  await page.evaluate(() => window.dash.track('draft'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  const got = (await rects(page))[0]
  expect(got.id).toBe('draft')
  expect(near(got.rect, await measured(frame, 'draft'))).toBe(true)
  expect(got.rect!.width).toBe(26)
  expect(Math.abs(got.rect!.top - word.y)).toBeGreaterThan(4)
  // Picking again takes the draft pin away, which is said, and the next pick's pin is reported
  // without being asked for again: only the dashboard says what is tracked.
  await page.evaluate(() => window.dash.mode(true))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', rect: null, inView: false })
  const bar = await centre(page, frame, '.bar >> nth=2')
  await page.mouse.click(bar.x, bar.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(2)
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'draft'))).toBe(true)
  // With nothing picked there is no draft pin, and nothing more to say.
  await page.evaluate(() => window.dash.mode(false))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'draft', rect: null, inView: false })
  const n = (await rects(page)).length
  await frame.evaluate(() => scrollTo(0, 60))
  await page.waitForTimeout(300)
  expect((await rects(page)).length).toBe(n)
})

test('a marker scrolled out reports inView false, and true when it is back', async ({ page }) => {
  const frame = await open(page, '/')
  // The paragraph starts in view, above 1500px of padding; its text, and this pin, are at its foot.
  await pins(page, [{ ...DEEP, point: { x: 0.1, y: 0.99 } }])
  await expect.poll(() => marker(frame, 'deep')).not.toBeNull()
  await page.evaluate(() => window.dash.track('deep'))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'deep', inView: false })
  expect((await lastRect(page))!.rect).not.toBeNull()
  await frame.evaluate(() => scrollTo(0, document.documentElement.scrollHeight))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'deep', inView: true })
  await frame.evaluate(() => scrollTo(0, 0))
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'deep', inView: false })
})

test('tracking follows a sticky header and an inner scroller', async ({ page }) => {
  let frame = await open(page, '/')
  await pins(page, [{ id: 'title', selector: '#title', tag: 'b', text: 'Sales dashboard' }])
  await expect.poll(() => marker(frame, 'title')).not.toBeNull()
  await page.evaluate(() => window.dash.track('title'))
  await expect.poll(async () => (await rects(page)).length).toBeGreaterThan(0)
  for (const y of [200, 600]) {
    await frame.evaluate((dy) => scrollTo(0, dy), y)
    await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'title'))).toBe(true)
    expect((await lastRect(page))!.inView).toBe(true)
  }
  frame = await open(page, '/scroller')
  await page.evaluate(() => { window.dash.rects.length = 0 })
  await pins(page, [{ id: 'three', selector: '#three', tag: 'p', text: 'Three' }])
  await expect.poll(() => marker(frame, 'three')).not.toBeNull()
  await page.evaluate(() => window.dash.track('three'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  const before = (await lastRect(page))!.rect!
  await frame.evaluate(() => { document.getElementById('box')!.scrollTop = 80 })
  await expect.poll(async () => (await lastRect(page))!.rect!.top).toBeCloseTo(before.top - 80, 0)
  expect(near((await lastRect(page))!.rect, await measured(frame, 'three'))).toBe(true)
})

test('the reported box does not change while the marker is emphasised', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  await page.evaluate(() => window.dash.highlight('bar'))
  await expect.poll(async () => (await marker(frame, 'bar'))!.emph).toBe(true)
  await page.waitForTimeout(400)
  expect((await rects(page)).length).toBe(1)
})

test('untracking stops the reports', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  await page.evaluate(() => window.dash.track(null))
  await frame.evaluate(() => scrollTo(0, 40))
  await page.waitForTimeout(300)
  expect((await rects(page)).length).toBe(1)
})

test('a page change stops the reports, after saying the marker is gone', async ({ page }) => {
  const frame = await open(page, '/spa#/a')
  await pins(page, [{ id: 'go', selector: '#to-b', tag: 'a', text: '' }])
  await expect.poll(() => marker(frame, 'go')).not.toBeNull()
  await page.evaluate(() => window.dash.track('go'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  // The marker sits on the link, so the route is changed as the page's own script would.
  await frame.evaluate(() => { location.hash = '#/b' })
  await expect.poll(() => page.evaluate(() => window.dash.navigated)).toContain('/spa#/b')
  await expect.poll(() => lastRect(page)).toEqual({ type: 'od:rect', id: 'go', rect: null, inView: false })
  const n = (await rects(page)).length
  // The same pin sent for the new page is not tracked: the dashboard asks again if it wants it.
  await pins(page, [{ id: 'go', selector: '#to-b', tag: 'a', text: '' }])
  await expect.poll(() => marker(frame, 'go')).not.toBeNull()
  await page.waitForTimeout(300)
  expect((await rects(page)).length).toBe(n)
})

test('a tracked marker that goes and comes back is reported gone, then where it is', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR, DEEP])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  await pins(page, [DEEP])
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'bar', rect: null })
  await pins(page, [BAR, DEEP])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'bar'))).toBe(true)
  // The same when the page hides the element and shows it again.
  await frame.evaluate(() => { (document.querySelector('#chart > div:nth-of-type(3)') as HTMLElement).style.display = 'none' })
  await expect.poll(() => lastRect(page)).toMatchObject({ id: 'bar', rect: null, inView: false })
  await frame.evaluate(() => { (document.querySelector('#chart > div:nth-of-type(3)') as HTMLElement).style.display = '' })
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'bar'))).toBe(true)
})

test('a marker asked for before its pin arrives is reported once it is drawn', async ({ page }) => {
  const frame = await open(page, '/')
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(() => lastRect(page)).toEqual({ type: 'od:rect', id: 'bar', rect: null, inView: false })
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await expect.poll(async () => near((await lastRect(page))!.rect, await measured(frame, 'bar'))).toBe(true)
})

test('a page change ends a highlight', async ({ page }) => {
  const frame = await open(page, '/spa#/a')
  const go: Spec = { id: 'go', selector: 'body > nav', tag: 'nav', text: '' }
  await pins(page, [go])
  await expect.poll(() => marker(frame, 'go')).not.toBeNull()
  await page.evaluate(() => window.dash.highlight('go'))
  await expect.poll(async () => (await marker(frame, 'go'))!.emph).toBe(true)
  await frame.evaluate(() => { location.hash = '#/b' })
  await expect.poll(() => page.evaluate(() => window.dash.navigated)).toContain('/spa#/b')
  await pins(page, [go])
  await expect.poll(() => marker(frame, 'go')).not.toBeNull()
  expect((await marker(frame, 'go'))!.emph).toBe(false)
})

test('a press while picking is not reported, and a touch that scrolls is not a press', async ({ page, browser }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  await page.evaluate(() => window.dash.mode(true))
  const legend = await centre(page, frame, '.legend')
  await page.mouse.click(legend.x, legend.y)
  await expect.poll(() => page.evaluate(() => window.dash.picked.length)).toBe(1)
  expect(await page.evaluate(() => window.dash.presses)).toBe(0)

  // A finger that goes down and is taken over by a scroll (pointercancel) says nothing; one that
  // goes down and up is a press.
  const context = await browser.newContext({ hasTouch: true, baseURL: 'http://localhost:7111' })
  const touch = await context.newPage()
  try {
    const tf = await open(touch, '/')
    await pins(touch, [BAR])
    await expect.poll(() => marker(tf, 'bar')).not.toBeNull()
    await touch.evaluate(() => window.dash.track('bar'))
    await expect.poll(async () => (await rects(touch)).length).toBe(1)
    const fire = (types: string[]) => tf.evaluate((list) => {
      const el = document.querySelector('.legend')!
      for (const type of list) el.dispatchEvent(new PointerEvent(type, { pointerId: 7, pointerType: 'touch', bubbles: true, composed: true }))
    }, types)
    await fire(['pointerdown', 'pointercancel'])
    await touch.waitForTimeout(200)
    expect(await touch.evaluate(() => window.dash.presses)).toBe(0)
    await fire(['pointerdown', 'pointerup'])
    await expect.poll(() => touch.evaluate(() => window.dash.presses)).toBe(1)
  } finally {
    await context.close()
  }
})

test('a press on the page is reported only while tracking, and a press on a marker is not', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  const legend = await centre(page, frame, '.legend')
  await page.mouse.click(legend.x, legend.y)
  await page.waitForTimeout(200)
  expect(await page.evaluate(() => window.dash.presses)).toBe(0)
  await page.evaluate(() => window.dash.track('bar'))
  await expect.poll(async () => (await rects(page)).length).toBe(1)
  await page.mouse.click(legend.x, legend.y)
  await expect.poll(() => page.evaluate(() => window.dash.presses)).toBe(1)
  const at = await middle(page, frame, 'bar')
  await page.mouse.click(at.x, at.y)
  await expect.poll(() => page.evaluate(() => window.dash.clicked.length)).toBe(1)
  expect(await page.evaluate(() => window.dash.presses)).toBe(1)
})

test('a click from the keyboard says so', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR])
  await expect.poll(() => marker(frame, 'bar')).not.toBeNull()
  await frame.getByRole('button', { name: 'Comment 3' }).focus()
  await page.keyboard.press('Enter')
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: true }])
  const at = await middle(page, frame, 'bar')
  await page.mouse.click(at.x, at.y)
  await expect.poll(() => page.evaluate(() => window.dash.clicked)).toEqual([{ id: 'bar', key: true }, { id: 'bar', key: false }])
})

test('refocus puts the focus on the marker, without scrolling to it', async ({ page }) => {
  const frame = await open(page, '/')
  await pins(page, [BAR, DEEP])
  await expect.poll(() => marker(frame, 'deep')).not.toBeNull()
  expect(await focusedMarker(frame)).toBeNull()
  // The focus starts in the dashboard, as it does after Esc in what it drew beside the marker.
  await page.evaluate(() => {
    const b = document.body.appendChild(document.createElement('button'))
    b.focus()
  })
  expect(await frame.evaluate(() => document.hasFocus())).toBe(false)
  await page.evaluate(() => window.dash.refocus('bar'))
  await expect.poll(() => focusedMarker(frame)).toBe('bar')
  // It is the keyboard's focus in every way: the frame has it, the marker is emphasised and said so.
  expect(await frame.evaluate(() => document.hasFocus())).toBe(true)
  await expect.poll(async () => (await marker(frame, 'bar'))!.emph).toBe(true)
  await expect.poll(() => hover(page)).toBe('bar')
  await page.evaluate(() => window.dash.refocus('deep'))
  await expect.poll(() => focusedMarker(frame)).toBe('deep')
  expect(await frame.evaluate(() => scrollY)).toBe(0)
  // A pin that is not there changes nothing.
  await page.evaluate(() => window.dash.refocus('nobody'))
  await page.waitForTimeout(200)
  expect(await focusedMarker(frame)).toBe('deep')
})
