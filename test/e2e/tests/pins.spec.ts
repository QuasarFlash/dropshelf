import { expect, test, type APIRequestContext, type Locator, type Page } from '@playwright/test'
import { login } from '../lib/auth'
import { baseURL } from '../lib/urls'
import { fixtureDir, runId, zipDir } from '../lib/zip'

const slug = `e2e-${runId}-pins`

const write = (req: APIRequestContext, method: 'POST' | 'DELETE', path: string, data?: Buffer, contentType = 'application/json') =>
  req.fetch(`${baseURL}${path}`, { method, headers: { 'Content-Type': contentType, Origin: baseURL }, data })

const page = (body: string) => `<!doctype html><html><head><meta charset="utf-8"><title>pins</title></head><body style="font:16px system-ui;padding:24px">${body}</body></html>`
const v1 = page('<p id="march" style="padding:8px">March</p><p id="churn" style="padding:8px">Churn</p>')
const v2 = page('<p id="march" style="padding:8px">March</p><p id="active" style="padding:8px">Active users</p>')

/** The catcher and pins are in a closed shadow root. Press the element's centre to pick,
 * or just down and right from that point to press the marker whose tip is there. */
async function pressInFrame(p: Page, selector: string, name = slug, touch = false, offset = 0) {
  const box = (await p.frameLocator(`iframe[title="${name} website"]`).locator(selector).boundingBox())!
  const x = box.x + box.width / 2 + offset
  const y = box.y + box.height / 2 + offset
  if (touch) await p.touchscreen.tap(x, y)
  else await p.mouse.click(x, y)
}

/**
 * pickInFrame picks an element once picking is on. The hint shows the moment the dashboard starts
 * picking, and the page hears of it a message later, so a click in between reaches the page instead
 * (harmless on this fixture, and too quick for a person). The click is repeated until the spot is
 * attached.
 */
async function pickInFrame(p: Page, selector: string, name = slug, touch = false) {
  const chip = p.getByRole('button', { name: 'Remove the spot' })
  await expect(async () => {
    await pressInFrame(p, selector, name, touch)
    await expect(chip).toBeVisible({ timeout: 1_000 })
  }).toPass({ timeout: 15_000 })
}

async function liveVersion(req: APIRequestContext, name = slug) {
  return (await (await req.get(`${baseURL}/api/v1/drops/${name}`)).json()).currentDeploy
}

/**
 * Design 2026-10-24 phase 2 end to end: a colleague pins two comments on the live drop with the comment
 * box's pin icon (section 16), the owner deploys a version without one of the two elements, and the thread says that pin's
 * spot is gone while the other pin is still found. The stack's two accounts play the parts, as in
 * comments.spec.ts. The drop host adds the pin script to the framed page, so this runs the real
 * injection, the handshake, picking and matching.
 *
 * Chromium and Firefox only, like the rest of the suite by default. WebKit counts drop.localhost and
 * its subdomains as different sites, so it sends no visitor cookie to the drop's frame on this stack
 * and the frame lands on the sign-in page; the pin script itself runs in WebKit in test/pins.
 */
test('a pinned comment, a deploy, and the spot that went', async ({ browser }) => {
  test.setTimeout(180_000)
  const ownerContext = await browser.newContext()
  const colleagueContext = await browser.newContext()
  const owner = await ownerContext.newPage()
  const colleague = await colleagueContext.newPage()
  try {
    await login(owner, 'user@example.com')
    const created = await write(owner.request, 'POST', `/api/v1/drops?type=site&slug=${slug}`, zipDir(fixtureDir, { 'index.html': v1 }), 'application/zip')
    expect(created.status()).toBe(202)
    await expect.poll(async () => (await liveVersion(owner.request))?.status, { timeout: 60_000 }).toBe('live')

    await login(colleague, 'admin@example.com')
    await colleague.goto(`/drops/${slug}`)
    const viewer = colleague.getByRole('dialog', { name: new RegExp(slug) })
    const pin = viewer.getByRole('button', { name: 'Pin to page' })
    const box = viewer.getByRole('textbox', { name: 'Add a comment' })
    const hint = viewer.getByText('Click the part you mean · Esc to stop')
    // The comment box shows Change request and Pin to page once it is clicked into; closed, it is one
    // line with only Post.
    await expect(pin).toHaveCount(0)
    await box.click()
    // Usable once the pin script in the frame has answered the handshake.
    await expect(pin).toHaveAttribute('aria-disabled', 'false', { timeout: 15_000 })
    // The pin icon picks a spot; a pick ends picking and attaches it to the comment. A box opens
    // beside the spot and takes the focus. It is one draft with the panel's box, which shows the spot
    // as a chip, and here the comment is written and posted from the panel.
    const atSpot = viewer.getByRole('dialog', { name: 'Comment on the page' }).getByRole('textbox', { name: 'Your comment' })
    await pin.click()
    await expect(hint).toBeVisible()
    await pickInFrame(colleague, '#march')
    await expect(hint).not.toBeVisible()
    await expect(pin).toHaveCount(0)
    await expect(atSpot).toBeFocused()
    await box.click()
    await colleague.keyboard.type('Make March blue')
    await expect(atSpot).toHaveValue('Make March blue')
    await viewer.getByRole('button', { name: 'Post' }).click()
    // The comment's number, #1, is its pin's button (design system 1.29.0). The pin drawn in the frame
    // lives in a closed shadow root this suite cannot read; the checks after the deploy prove the frame
    // located both pins.
    await expect(viewer.getByRole('button', { name: 'Show #1 on the page' })).toBeVisible()

    await box.click()
    await expect(pin).toHaveAttribute('data-state', 'off')
    await pin.click()
    await expect(hint).toBeVisible()
    await pickInFrame(colleague, '#churn')
    await expect(atSpot).toBeFocused()
    await box.click()
    await colleague.keyboard.type('Churn looks wrong')
    await viewer.getByRole('button', { name: 'Post' }).click()
    await expect(viewer.getByRole('button', { name: 'Show #2 on the page' })).toBeVisible()

    // The owner deploys a version without the churn figure.
    // A new version names the version it was built on: the live one (design 2026-11-11 section 6.9).
    const base = (await liveVersion(owner.request))?.id
    const redeployed = await write(owner.request, 'POST', `/api/v1/drops/${slug}/deploys?base=${base}`, zipDir(fixtureDir, { 'index.html': v2 }), 'application/zip')
    expect(redeployed.status()).toBe(202)
    await expect.poll(async () => (await liveVersion(owner.request))?.version, { timeout: 60_000 }).toBe(2)

    await colleague.goto(`/drops/${slug}`)
    const churn = viewer.locator('li', { hasText: 'Churn looks wrong' })
    await expect(churn.getByText('Its spot is no longer on the page.')).toBeVisible({ timeout: 15_000 })
    await expect(churn.getByRole('button', { name: 'Show #2 on the page' })).toHaveCount(0)
    const march = viewer.locator('li', { hasText: 'Make March blue' })
    await expect(march.getByRole('button', { name: 'Show #1 on the page' })).toBeVisible()
    await expect(march.getByText('Its spot is no longer on the page.')).toHaveCount(0)
  } finally {
    const gone = await write(owner.request, 'DELETE', `/api/v1/drops/${slug}`).catch(() => null)
    await ownerContext.close()
    await colleagueContext.close()
    expect(gone && [204, 404].includes(gone.status()), `cleanup of ${slug} answered ${gone?.status() ?? 'no response'}`).toBeTruthy()
  }
})

// March's pin hangs below the short line, in the gap before Churn. Keeping the spots on
// opposite sides of the page makes the same card open to the right and then to the left.
const grouped = page('<p id="march" style="line-height:16px;margin-bottom:32px;margin-right:50%">March</p><p id="churn" style="padding:8px;margin-left:50%">Churn</p>')

for (const input of ['mouse', 'touch']) {
  test(`a grouped pin keeps one draft and opens one thread at both spots by ${input}`, async ({ browser }) => {
    const name = `e2e-${runId}-pins-${input}`
    const touch = input === 'touch'
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, hasTouch: touch })
    const p = await context.newPage()
    const viewer = p.getByRole('dialog', { name: new RegExp(name) })
    const press = (control: Locator) => touch ? control.tap() : control.click()
    const pressSpot = (selector: string, offset = 0) => pressInFrame(p, selector, name, touch, offset)
    try {
      // The account menu login waits for is hidden on narrow screens.
      await login(p, 'user@example.com')
      if (touch) await p.setViewportSize({ width: 390, height: 740 })
      const created = await write(p.request, 'POST', `/api/v1/drops?type=site&slug=${name}`, zipDir(fixtureDir, { 'index.html': grouped }), 'application/zip')
      expect(created.status()).toBe(202)
      await expect.poll(async () => (await liveVersion(p.request, name))?.status, { timeout: 60_000 }).toBe('live')
      await p.goto(`/drops/${name}`)

      const details = viewer.getByRole('complementary', { name: 'Details' })
      const composer = touch ? details : viewer.getByRole('dialog', { name: 'Comment on the page' })
      const box = composer.getByRole('textbox', { name: touch ? 'Add a comment' : 'Your comment' })
      const change = composer.getByRole('button', { name: 'Change request' })
      const tools = viewer.getByRole('toolbar', { name: 'Drop tools' })
      await press(tools.getByRole('button', { name: 'Pin a comment' }))
      await pickInFrame(p, '#march', name, touch)
      await box.fill('Match the labels')
      const figure = p.frameLocator(`iframe[title="${name} website"]`).locator('#march')
      if (!touch) {
        // Refreshing the chip in the open panel must not take focus from the floating box.
        await figure.evaluate((el) => { el.textContent = 'March revised' })
        await expect(viewer.getByText('"March revised"')).toBeVisible()
        await expect(box).toBeFocused()
        await figure.evaluate((el) => { el.textContent = 'March' })
      }
      await press(change)
      const add = composer.getByRole('button', { name: 'Add another spot' })
      await expect(add).toBeVisible()
      await press(add)
      await expect(tools.getByText('1 spot')).toBeVisible()
      // The phone sheet would cover the lower spots. The desktop sidebar can stay open.
      await expect(details).toBeVisible({ visible: !touch })
      await pressSpot('#churn')
      await expect(tools.getByText('2 spots')).toBeVisible()
      await press(tools.getByRole('button', { name: 'Undo selection' }))
      await expect(tools.getByText('1 spot')).toBeVisible()
      await pressSpot('#churn')
      await expect(tools.getByText('2 spots')).toBeVisible()
      await press(tools.getByRole('button', { name: 'Done selecting' }))
      await expect(composer).toBeVisible()
      await expect(box).toHaveValue('Match the labels')
      if (touch) {
        // With the composer at the bottom of the sheet, new controls must come into view.
        await expect(box).toBeFocused()
        await box.evaluate((el) => el.closest('form')!.scrollIntoView({ block: 'end', behavior: 'instant' }))
        await figure.evaluate((el) => { el.style.visibility = 'hidden' })
        const warning = composer.getByRole('status').filter({ hasText: 'no longer on the page' })
        await expect(warning).toBeInViewport({ ratio: 1 })
        await expect(composer.getByRole('button', { name: 'Post' })).toBeDisabled()
        await figure.evaluate((el) => { el.style.visibility = '' })
        await expect(warning).toHaveCount(0)
      }

      // Remove March through its × outside the element. Only Churn should remain, so
      // pressing the Churn element away from its pin empties the selection.
      const words = 'Match the labels on both figures'
      await box.fill(words)
      await press(composer.getByRole('button', { name: 'Edit spots' }))
      await expect(tools.getByText('2 spots')).toBeVisible()
      await expect(details).toBeVisible({ visible: !touch })
      await pressSpot('#march', 13)
      await expect(tools.getByText('1 spot')).toBeVisible()
      await pressSpot('#churn', -12)
      await expect(tools.getByText('0 spots')).toBeVisible()

      // Cancelling restores both spots and the latest draft.
      await press(tools.getByRole('button', { name: 'Cancel selection' }))
      await expect(composer).toBeVisible()
      await expect(box).toHaveValue(words)
      await expect(change).toHaveAttribute('aria-pressed', 'true')
      await expect(composer.getByText('2 spots')).toBeVisible()
      await press(composer.getByRole('button', { name: touch ? 'Post' : 'Send' }))

      const thread = viewer.locator('li[data-comment-id]')
      await expect(thread.getByText(words)).toBeVisible()
      await p.reload()
      await expect(thread).toHaveCount(1)
      await expect(thread.getByText('2 spots')).toBeVisible()
      await expect(thread.getByRole('button', { name: 'Show #1 on the page' })).toBeVisible()
      for (const selector of ['#march', '#churn']) {
        // A tap must bring the sheet back to Comments each time. A click also opens the card.
        if (touch) await viewer.getByRole('tab', { name: /^Versions/ }).tap()
        await expect(async () => {
          await pressSpot(selector, 9)
          await expect(thread).toHaveAttribute('data-highlight', 'true', { timeout: 1_000 })
        }).toPass({ timeout: 15_000 })
        await expect(thread.getByText(words)).toBeVisible()
        if (!touch) {
          const card = viewer.getByRole('dialog', { name: /^Comment 1 from / })
          await expect(card.getByText(words)).toBeVisible()
          // Measure after the opening animation. The 26px pin starts at the picked centre.
          await expect(card.getByRole('button', { name: 'Send' })).not.toHaveAttribute('aria-disabled', 'true')
          const spot = (await p.frameLocator(`iframe[title="${name} website"]`).locator(selector).boundingBox())!
          const pinX = spot.x + spot.width / 2
          const panel = (await card.boundingBox())!
          const gap = selector === '#march' ? panel.x - (pinX + 26) : pinX - (panel.x + panel.width)
          expect(Math.abs(gap - 8)).toBeLessThanOrEqual(1)
          await p.keyboard.press('Escape')
          await expect(card).toHaveCount(0)
        }
      }
    } finally {
      const gone = await write(p.request, 'DELETE', `/api/v1/drops/${name}`).catch(() => null)
      await context.close()
      expect(gone && [204, 404].includes(gone.status()), `cleanup of ${name} answered ${gone?.status() ?? 'no response'}`).toBeTruthy()
    }
  })
}

test('two grouped comments keep their own spots as live figures change or disappear', async ({ browser }) => {
  test.setTimeout(180_000)
  const name = `e2e-${runId}-pins-live`
  // The centre of a pin is below its line, so only the red × can remove the spot there.
  const figures = page(`
    <style>p { line-height: 16px; margin: 0 0 32px }</style>
    <p id="total">Total 12,650</p><p id="goal">Goal</p>
    <p id="estimate">Estimate</p><p id="cost">Cost</p>
    <p id="margin">Margin</p><p id="profit">Profit</p>
  `)
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } })
  const p = await context.newPage()
  const frame = p.frameLocator(`iframe[title="${name} website"]`)
  const viewer = p.getByRole('dialog', { name: new RegExp(name) })
  const tools = viewer.getByRole('toolbar', { name: 'Drop tools' })
  const composer = viewer.getByRole('dialog', { name: 'Comment on the page' })
  const box = composer.getByRole('textbox', { name: 'Your comment' })
  const press = (selector: string, offset = 0) => pressInFrame(p, selector, name, false, offset)
  const total = (value: string) => frame.locator('#total').evaluate((el, text) => { el.textContent = text }, value)
  const pick = async (selector: string) => {
    await expect(async () => {
      await press(selector)
      await expect(box).toBeVisible({ timeout: 1_000 })
    }).toPass({ timeout: 15_000 })
  }
  const add = async (selector: string) => {
    await composer.getByRole('button', { name: 'Add another spot' }).click()
    await expect(tools.getByText('1 spot')).toBeVisible()
    // The toolbar appears before the frame receives the message to start picking.
    // Wait for its overlay to cover this spot before issuing the single click.
    await expect.poll(() => frame.locator(selector).evaluate((el) => {
      const r = el.getBoundingClientRect()
      return document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2)?.localName
    })).toBe('dropshelf-pins')
    await press(selector)
    await expect(tools.getByText('2 spots')).toBeVisible()
    await tools.getByRole('button', { name: 'Done selecting' }).click()
    await expect(composer.getByText('2 spots')).toBeVisible()
  }
  const send = async () => {
    const submit = composer.getByRole('button', { name: 'Send' })
    await expect(submit).not.toHaveAttribute('aria-disabled', 'true')
    await submit.click()
    await expect(composer).toHaveCount(0)
  }
  try {
    await login(p, 'user@example.com')
    const created = await write(p.request, 'POST', `/api/v1/drops?type=site&slug=${name}`, zipDir(fixtureDir, { 'index.html': figures }), 'application/zip')
    expect(created.status()).toBe(202)
    await expect.poll(async () => (await liveVersion(p.request, name))?.status, { timeout: 60_000 }).toBe('live')
    await p.goto(`/drops/${name}`)
    await viewer.getByRole('button', { name: 'Hide panel' }).click()
    await expect(viewer.getByRole('textbox', { name: 'Add a comment' })).toHaveCount(0)

    // The figure updates twice on the same node. Only the last value will match on reload.
    const first = 'Compare the total with the goal'
    await total('Total 12,400')
    await tools.getByRole('button', { name: 'Pin a comment' }).click()
    await pick('#total')
    await box.fill(first)
    await total('Total 12,500')
    await composer.getByRole('button', { name: 'Add another spot' }).click()
    await expect(tools.getByText('1 spot')).toBeVisible()
    await press('#total', 13)
    await expect(tools.getByText('0 spots')).toBeVisible()
    await tools.getByRole('button', { name: 'Undo selection' }).click()
    await expect(tools.getByText('1 spot')).toBeVisible()
    await tools.getByRole('button', { name: 'Cancel selection' }).click()
    await expect(box).toHaveValue(first)
    await add('#goal')
    await total('Total 12,650')
    await send()

    // Even with no surviving pin and the sidebar closed the draft can be recovered.
    const second = 'Show these as percentages'
    const missing = composer.getByRole('status').filter({ hasText: 'no longer on the page' })
    await tools.getByRole('button', { name: 'Pin a comment' }).click()
    await pick('#estimate')
    await box.fill(second)
    await frame.locator('#estimate').evaluate((el) => el.remove())
    await expect(missing).toBeVisible()
    await expect(box).toHaveValue(second)
    await composer.getByRole('button', { name: 'Replace missing spot' }).click()
    await pick('#margin')
    await expect(missing).toHaveCount(0)
    await add('#cost')
    await frame.locator('#cost').evaluate((el) => el.remove())
    await expect(missing).toBeVisible()
    await composer.getByRole('button', { name: 'Remove missing spot' }).click()
    await expect(missing).toHaveCount(0)
    await expect(box).toHaveValue(second)
    await add('#profit')
    await send()

    await p.reload()
    const { items } = await (await p.request.get(`${baseURL}/api/v1/drops/${name}/comments`)).json()
    expect(items).toHaveLength(2)
    expect(items).toContainEqual(expect.objectContaining({ body: first, anchor: expect.objectContaining({ selector: '#total', text: 'Total 12,650' }) }))
    for (const [number, body, spots] of [[1, first, ['#total', '#goal']], [2, second, ['#margin', '#profit']]] as const) {
      const card = viewer.getByRole('dialog', { name: new RegExp(`^Comment ${number} from `) })
      for (const selector of spots) {
        await expect(async () => {
          await press(selector, 13)
          await expect(card.getByText(body)).toBeVisible({ timeout: 1_000 })
        }).toPass({ timeout: 15_000 })
        await expect(card.getByText('2 spots')).toBeVisible()
        await p.keyboard.press('Escape')
        await expect(card).toHaveCount(0)
      }
    }
  } finally {
    const gone = await write(p.request, 'DELETE', `/api/v1/drops/${name}`).catch(() => null)
    await context.close()
    expect(gone && [204, 404].includes(gone.status()), `cleanup of ${name} answered ${gone?.status() ?? 'no response'}`).toBeTruthy()
  }
})

const atSlug = `e2e-${runId}-pins-at`

/** A drop of two pages: the front page links to the second, and both have something to pin. */
const front = page('<p id="march" style="padding:8px;width:240px">March</p><p style="padding:8px"><a id="more" href="/about/">About</a></p>')
const about = page('<p id="team" style="padding:8px">The team</p>')

/**
 * Writing and reading at the pin, end to end: a comment is written in the box that opens beside the
 * picked spot with the panel closed, read and answered in the card that opens at its pin, and the
 * comment in the sidebar points at its pin. A page change takes the spot and keeps the words.
 *
 * The markers are drawn in the frame, in a closed shadow root this suite cannot read, so a marker is
 * reached by where it is: its tip is on the spot that was clicked, the middle of the element.
 */
test('a comment written at the spot, answered at the pin, and kept across a page change', async ({ browser }) => {
  test.setTimeout(180_000)
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } })
  const p = await context.newPage()
  const frame = p.frameLocator(`iframe[title="${atSlug} website"]`)
  /** The spot a click on the element lands on, where its marker's tip is. */
  const spotOf = async (selector: string) => {
    const b = (await frame.locator(selector).boundingBox())!
    return { x: b.x + b.width / 2, y: b.y + b.height / 2 }
  }
  try {
    await login(p, 'user@example.com')
    const created = await write(p.request, 'POST', `/api/v1/drops?type=site&slug=${atSlug}`, zipDir(fixtureDir, { 'index.html': front, 'about/index.html': about }), 'application/zip')
    expect(created.status()).toBe(202)
    await expect.poll(async () => (await (await p.request.get(`${baseURL}/api/v1/drops/${atSlug}`)).json()).currentDeploy?.status, { timeout: 60_000 }).toBe('live')

    await p.goto(`/drops/${atSlug}`)
    const viewer = p.getByRole('dialog', { name: new RegExp(atSlug) })
    const sidebarBox = viewer.getByRole('textbox', { name: 'Add a comment' })
    const pinTool = viewer.getByRole('button', { name: 'Pin a comment' })
    /** The header's button opens and closes the panel. */
    const togglePanel = (to: 'Show panel' | 'Hide panel') => viewer.getByRole('button', { name: to }).click()
    await expect(sidebarBox).toBeVisible()
    // Usable once the pin script in the frame has answered the handshake.
    await expect(pinTool).toBeEnabled({ timeout: 15_000 })

    // The panel closed, a spot is picked from the toolbar: the box opens beside it and takes the
    // focus, and the panel stays closed.
    await togglePanel('Hide panel')
    await expect(sidebarBox).toHaveCount(0)
    const atSpot = viewer.getByRole('dialog', { name: 'Comment on the page' })
    await pinTool.click()
    await expect(viewer.getByText('Click the part you mean · Esc to stop')).toBeVisible()
    await expect(async () => {
      const at = await spotOf('#march')
      await p.mouse.click(at.x, at.y)
      await expect(atSpot).toBeVisible({ timeout: 1_000 })
    }).toPass({ timeout: 15_000 })
    const words = atSpot.getByRole('textbox', { name: 'Your comment' })
    await expect(words).toBeFocused()
    await expect(sidebarBox).toHaveCount(0)
    await p.keyboard.type('Make March blue')
    // Send takes no press for a moment after the box appears, so one aimed at the page does not post.
    const send = atSpot.getByRole('button', { name: 'Send' })
    await expect(send).not.toHaveAttribute('aria-disabled', 'true')
    await send.click()
    await expect(atSpot).toHaveCount(0)

    // The numbered pin is on the page: pointing at it opens the card with the comment, still with the
    // panel closed.
    const card = viewer.getByRole('dialog', { name: /^Comment 1 from / })
    const march = await spotOf('#march')
    await expect(async () => {
      await p.mouse.move(march.x + 40, march.y + 60)
      await p.mouse.move(march.x + 9, march.y + 9, { steps: 4 })
      await expect(card).toBeVisible({ timeout: 1_500 })
    }).toPass({ timeout: 15_000 })
    await expect(card.getByText('Make March blue')).toBeVisible()
    await expect(sidebarBox).toHaveCount(0)

    // A reply from the card. The pointer crosses to the card, which keeps it open.
    const reply = card.getByRole('textbox', { name: /^Reply to / })
    await reply.click()
    await p.keyboard.type('On it')
    const sendReply = card.getByRole('button', { name: 'Send' })
    await expect(sendReply).not.toHaveAttribute('aria-disabled', 'true')
    await sendReply.click()
    await expect(card.getByRole('list', { name: 'Replies' }).getByText('On it')).toBeVisible()
    // Esc closes the card and not the drop.
    await p.keyboard.press('Escape')
    await expect(card).toHaveCount(0)
    await expect(viewer).toBeVisible()

    // The panel has the comment with its chip, and the reply.
    await togglePanel('Show panel')
    const comment = viewer.locator('li', { hasText: 'Make March blue' }).first()
    await expect(comment.getByRole('button', { name: 'Show #1 on the page' })).toBeVisible()
    await expect(comment.getByText('On it')).toBeVisible()

    // The sidebar points at the pin: with the pointer on the comment its marker stands out. The
    // marker cannot be read, so this is seen as its patch of the page: still while nothing points at
    // it, and changed once the comment is pointed at. The panel took room from the stage, so the spot
    // is asked for again.
    const shown = await spotOf('#march')
    const patch = { x: shown.x - 6, y: shown.y - 6, width: 44, height: 44 }
    await p.mouse.move(shown.x + 300, shown.y + 300)
    let plain = await p.screenshot({ clip: patch })
    await expect(async () => {
      const again = await p.screenshot({ clip: patch })
      const still = again.equals(plain)
      plain = again
      expect(still).toBe(true)
    }).toPass({ timeout: 10_000 })
    await comment.getByText('Make March blue').hover()
    await expect.poll(async () => (await p.screenshot({ clip: patch })).equals(plain), { timeout: 10_000 }).toBe(false)

    // A page change keeps what was typed: a spot is picked and words written at it, then a link in
    // the page is followed. The spot went with its page; the panel opens on Comments with the words
    // and no spot.
    await togglePanel('Hide panel')
    await expect(sidebarBox).toHaveCount(0)
    await pinTool.click()
    await expect(async () => {
      const at = await spotOf('#more')
      await p.mouse.click(at.x, at.y + 30)
      await expect(atSpot).toBeVisible({ timeout: 1_000 })
    }).toPass({ timeout: 15_000 })
    await expect(atSpot.getByRole('textbox', { name: 'Your comment' })).toBeFocused()
    await p.keyboard.type('Half a thought')
    const link = await spotOf('#more')
    await p.mouse.click(link.x, link.y)
    await expect(frame.locator('#team')).toBeVisible({ timeout: 15_000 })
    await expect(atSpot).toHaveCount(0)
    await expect(sidebarBox).toHaveValue('Half a thought')
    await expect(viewer.getByRole('button', { name: 'Remove the spot' })).toHaveCount(0)
  } finally {
    const gone = await write(p.request, 'DELETE', `/api/v1/drops/${atSlug}`).catch(() => null)
    await context.close()
    expect(gone && [204, 404].includes(gone.status()), `cleanup of ${atSlug} answered ${gone?.status() ?? 'no response'}`).toBeTruthy()
  }
})
