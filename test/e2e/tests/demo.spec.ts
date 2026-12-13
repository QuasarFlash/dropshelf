import { expect, test } from '@playwright/test'
import { login } from '../lib/auth'
import { createDrop, deleteDropIfPresent } from '../lib/drops'
import { baseURL, dropURL } from '../lib/urls'
import { runId } from '../lib/zip'

test('a dashboard drop link switches the viewer in place and Back restores it', async ({ page, context }) => {
  await login(page, 'user@example.com')
  await page.goto('/drops/demo-welcome')
  const welcome = page.frameLocator('iframe[title="demo-welcome website"]')
  const quiz = welcome.getByRole('link', { name: /Road trip USA/ })
  const url = baseURL + '/drops/demo-quiz'
  await expect(quiz).toHaveAttribute('href', url)
  await expect(page.getByRole('button', { name: 'Pin a comment' })).toBeEnabled()
  await quiz.click()
  await expect(page).toHaveURL(url)
  const game = page.frameLocator('iframe[title="demo-quiz website"]')
  await expect(game.getByRole('heading', { level: 1 })).toContainText('Road trip USA')
  await expect(game.locator('#ranks li').first()).toBeVisible()
  await expect(page.getByRole('link', { name: 'Open website' })).toHaveAttribute('href', dropURL('demo-quiz'))
  expect(context.pages()).toHaveLength(1)
  await page.goBack()
  await expect(page).toHaveURL(baseURL + '/drops/demo-welcome')
  await expect(quiz).toBeVisible()
})

test('related demos link to the right dashboard pages', async ({ page }) => {
  await login(page, 'user@example.com')
  // Keep the expected links independent of the catalogue. An omitted entry
  // makes the page silently hide the link, including those built by scripts.
  const destinations = {
    signups: ['incident'],
    issues: ['incident', 'signups'],
    incident: ['map', 'issues', 'signups', 'review'],
    deploys: ['incident'],
  }
  for (const [site, targets] of Object.entries(destinations)) {
    await page.goto(dropURL('demo-' + site) + '/')
    if (site === 'issues') await page.getByRole('button', { name: /TV-81/ }).click()
    const links = page.locator('a[target="_top"]:not([data-demo="welcome"])')
    await expect(links, site).toHaveCount(targets.length)
    for (const target of targets) {
      await expect(page.locator(`a[target="_top"][href="${baseURL}/drops/demo-${target}"]`), site).toBeVisible()
    }
  }
})

test('an editor can continue a quiz and a member can confirm a new game', async ({ page, browser }) => {
  const slug = `e2e-${runId}-quiz`
  await login(page, 'admin@example.com')
  const host = await browser.newPage()
  try {
    const starter = await page.request.get(dropURL('demo-quiz') + '/starter.zip')
    expect(starter.ok()).toBe(true)
    await createDrop(page.request, slug, await starter.body(), 'retention=1d')
    await login(host, 'user@example.com')
    await host.goto(dropURL(slug) + '/')
    await host.getByRole('button', { name: /San Francisco/ }).click()
    await expect(host.locator('#hint')).toContainText('Answer locked')
    await host.goto('about:blank')

    await page.clock.install()
    await page.goto(dropURL(slug) + '/')
    await expect(page.locator('#room')).toContainText('Hosted by user')
    await expect(page.locator('#advance')).toBeHidden()
    await page.clock.fastForward(130_000)
    await page.getByRole('button', { name: 'Reveal answer' }).click()
    await expect(page.locator('#hint')).toContainText('Marin County')
    // Match the server clock again. The editor now hosts the next round.
    await page.clock.setSystemTime(new Date())
    await page.reload()
    await page.getByRole('button', { name: 'Next question' }).click()
    await expect(page.locator('#question')).toContainText('Grand Canyon')
    await host.clock.install()
    await host.goto(dropURL(slug) + '/')
    await expect(host.locator('#room')).toContainText('Hosted by admin')
    await expect(host.locator('.mine .points')).toHaveText('100 pts')

    // After five minutes without a host action a member can start over, losing the scores.
    await host.clock.fastForward(310_000)
    const start = host.getByRole('button', { name: 'Start a new game' })
    await start.click()
    const restart = host.getByRole('dialog', { name: 'Start a new game?' })
    await expect(restart).toContainText('Everyone’s score will reset to zero')
    await restart.getByRole('button', { name: 'Cancel' }).click()
    await expect(host.locator('.mine .points')).toHaveText('100 pts')
    await expect(host.locator('#question')).toContainText('Grand Canyon')
    await start.click()
    await restart.getByRole('button', { name: 'Start game' }).click()
    await expect(host.locator('.mine .points')).toHaveText('0 pts')
    await expect(host.locator('#room')).toContainText('You’re hosting')
    await expect(page.locator('#question')).toContainText('Golden Gate Bridge')
  } finally {
    await host.close()
    await deleteDropIfPresent(browser, slug)
  }
})

test('the photo wall renews its streams after a cache restore without BroadcastChannel', async ({ page }) => {
  await login(page, 'user@example.com')
  await page.addInitScript(() => { Object.defineProperty(window, 'BroadcastChannel', { value: undefined }) })
  const streams: string[] = []
  page.on('request', (request) => {
    const collection = new URL(request.url()).pathname.match(/^\/_dropshelf\/db\/(\w+)\/_events$/)
    if (collection) streams.push(collection[1])
  })
  await page.goto(dropURL('demo-photo-wall') + '/')
  await expect(page.locator('#live')).toHaveAttribute('data-state', 'live')
  // The runtime reuses streams until the last listener unsubscribes.
  for (let i = 0; i < 2; i++) {
    streams.length = 0
    await page.evaluate(() => {
      window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }))
      window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
    })
    await expect.poll(() => [...streams].sort()).toEqual(['board', 'edits', 'notes', 'photos'])
  }
})

// The dex stack installs the demos (make compose-dex runs dropshelf-server demo install), so this file
// exercises the installed gallery with both connectors enabled.
test.describe.serial('the demo drops', () => {
  // The stack is kept between runs, so each run asks a question of its own and deletes it after.
  const question = `Will the demo e2e run ${Date.now()} pass?`
  const card = (page: import('@playwright/test').Page) => page.locator(`li[data-question="${question}"]`)

  test('the gallery shows the member, guides, demos and starter kits', async ({ page }) => {
    await login(page, 'user@example.com')
    await page.goto(dropURL('demo-welcome') + '/')
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Welcome to dropshelf')
    await expect(page.locator('#user')).toHaveAttribute('title', 'user')
    await expect(page.getByRole('link', { name: /Platform guide/ })).toHaveAttribute('href', baseURL + '/docs/platform.md')
    await expect(page.getByRole('link', { name: /Agents guide/ })).toHaveAttribute('href', baseURL + '/docs/agents.md')
    const cards = page.getByRole('region', { name: 'Demos' }).getByRole('link')
    await expect(cards).toHaveCount(12)
    await page.getByRole('searchbox', { name: 'Find a demo' }).fill('photo')
    await expect(cards).toHaveCount(1)
    await expect(cards).toHaveAttribute('href', baseURL + '/drops/demo-photo-wall')
    await page.getByRole('button', { name: 'Take a tour' }).click()
    const guide = page.getByRole('dialog')
    await expect(guide.getByRole('link', { name: /All-hands/ })).toHaveAttribute('href', baseURL + '/drops/demo-all-hands')
    await guide.getByRole('button', { name: 'Close' }).click()
    await page.getByRole('button', { name: 'Build your own' }).click()
    await guide.getByLabel('Start from a demo').selectOption({ label: 'Road trip USA' })
    await expect(guide.getByRole('link', { name: /Open demo/ })).toHaveAttribute('href', baseURL + '/drops/demo-quiz')
    await expect(guide.getByRole('link', { name: /Download ZIP/ })).toHaveAttribute('href', dropURL('demo-quiz') + '/starter.zip')
    const starter = await page.request.get(dropURL('demo-quiz') + '/starter.zip')
    expect(starter.ok()).toBe(true)
    expect((await starter.body()).subarray(0, 2).toString()).toBe('PK')
    await expect(guide.getByRole('textbox')).toHaveValue(/quiz/i)
  })

  test('the data demos read the warehouse and switch from sample issues to the tracker', async ({ page }) => {
    await login(page, 'user@example.com')
    await page.goto(dropURL('demo-signups') + '/')
    await expect(page.locator('#source')).toContainText('demo-warehouse')
    await page.getByRole('button', { name: 'Warehouse' }).click()
    await expect(page.locator('#origin')).toContainText('Original signup counts')
    await page.goto(dropURL('demo-issues') + '/')
    await expect(page.locator('#results')).toContainText('TV-81')
    await page.getByRole('button', { name: 'MCP tracker' }).click()
    await expect(page.locator('#results')).toContainText('SHELF-142')
  })

  test('a member asks and upvotes on the Q&A board', async ({ page }) => {
    await login(page, 'user@example.com')
    await page.goto(dropURL('demo-all-hands') + '/')
    await expect(page.locator('#live')).toHaveAttribute('data-state', 'live')
    await expect(page.locator('#whoami-name')).toHaveText('Asking as user')
    await page.getByLabel('Your question').fill(question)
    await page.getByRole('button', { name: /Ask question/ }).click()
    await expect(card(page).locator('.asker .name')).toHaveText('You')
    await card(page).getByRole('button', { name: /^Upvote/ }).click()
    await expect(card(page)).toHaveAttribute('data-votes', '1')
    // The asker may withdraw or close their own question; the buttons are theirs.
    await expect(card(page).getByRole('button', { name: 'Delete' })).toBeVisible()
  })

  test('an admin moderates the board', async ({ page }) => {
    await login(page, 'admin@example.com')
    await page.goto(dropURL('demo-all-hands') + '/')
    await page.getByRole('tab', { name: /Newest/ }).click()
    await expect(card(page).locator('.asker .name')).toHaveText('user')
    await card(page).getByRole('button', { name: 'Mark answered' }).click()
    await page.getByRole('tab', { name: /Answered/ }).click()
    await expect(card(page)).toHaveAttribute('data-answered', 'true')
    // Delete asks twice, and a second click within 400 ms of the first is taken for a double-click
    // and ignored, so the confirmation waits past that.
    await card(page).getByRole('button', { name: 'Delete' }).click()
    await page.waitForTimeout(500)
    await card(page).getByRole('button', { name: 'Confirm delete' }).click()
    await expect(card(page)).toHaveCount(0)
  })

  test('the photo wall opens on this month, and a member pins a photo and unpins it again', async ({ page }) => {
    // A 1x1 transparent PNG.
    const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', 'base64')
    await login(page, 'user@example.com')
    await page.goto(dropURL('demo-photo-wall') + '/')
    const [month, year] = new Date().toLocaleDateString('en-US', {
      timeZone: 'America/Los_Angeles', year: 'numeric', month: '2-digit',
    }).split('/')
    await expect(page).toHaveURL(`${dropURL('demo-photo-wall')}/#${year}-${month}`)
    await expect(page.locator('#live')).toHaveAttribute('data-state', 'live')
    const cards = page.locator('.card:not(.falling)')
    await expect(cards).not.toHaveCount(0)
    const before = await cards.count()

    // Both tabs must have connections left for the upload as well as the live board.
    const second = await page.context().newPage()
    await second.goto(page.url())
    await expect(second.locator('#live')).toHaveAttribute('data-state', 'live')
    const otherCards = second.locator('.card:not(.falling)')
    await expect(otherCards).toHaveCount(before)

    // Identify this upload by its asset id, even if this member already has photos on the wall.
    const assets = dropURL('demo-photo-wall') + '/_dropshelf/assets'
    const upload = page.waitForResponse(r => r.url() === assets && r.request().method() === 'POST')
    await page.locator('#file').setInputFiles({ name: 'dot.png', mimeType: 'image/png', buffer: png })
    const { id } = await (await upload).json()
    await expect(cards).toHaveCount(before + 1)
    await expect(otherCards).toHaveCount(before + 1)
    const mine = page.locator(`figure[data-key="f-${id}"]`)
    await expect(mine.locator('.name')).toContainText('(you)')
    await expect(mine.locator('img')).toHaveAttribute('src', /\/_dropshelf\/assets\/|^blob:/)

    // A click opens it big, with its controls; Remove asks twice. A hovered photo lifts above the rest,
    // and a new one lands mid-view, so the pointer leaves whatever it rests on first.
    await page.mouse.move(0, 0)
    await mine.click()
    const box = page.getByRole('dialog', { name: 'Photo' })
    await box.getByRole('button', { name: 'Remove' }).click()
    const removal = page.waitForResponse(r => r.url() === assets + '/' + id && r.request().method() === 'DELETE')
    await box.getByRole('button', { name: 'Remove for good?' }).click()
    expect((await removal).ok()).toBe(true)
    await expect(cards).toHaveCount(before)
    await expect(otherCards).toHaveCount(before)
    await second.close()
  })
})
