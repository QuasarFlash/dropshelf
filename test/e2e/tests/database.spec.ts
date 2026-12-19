import { expect, test, type Page } from '@playwright/test'
import { login } from '../lib/auth'
import { viewer } from '../lib/deploy'
import { createDrop, deleteDropIfPresent } from '../lib/drops'
import { control, dropURL } from '../lib/urls'
import { runId } from '../lib/zip'

// Named for this run like every other slug the suite creates, so a board left behind by an
// interrupted run is never the one a later run deploys over or asks its questions on.
const slug = `e2e-${runId}-all-hands`
// The starter includes example questions. Clearing stored records brings back these same totals.
const sampleStats = '4 open · 2 answered · 31 votes'

// The all-hands board is the platform's showcase: two members ask and vote live, names come from the
// server, the ownership rule keeps a member off a colleague's question, an admin moderates, and a
// wipe on the dashboard clears their questions.
test.describe.serial('the drop database', () => {
  test.afterAll(async ({ browser }) => { await deleteDropIfPresent(browser, slug) })

  const card = (page: Page, text: string) => page.locator(`li[data-question="${text}"]`)
  // Each tab's own name comes from me(); the other tab can only show it through users().
  const nameOf = async (page: Page) =>
    ((await page.locator('#whoami-name').textContent()) ?? '').replace('Asking as ', '').replace(' · admin', '')

  test('two members ask and vote live, and the ownership rule holds on the server', async ({ browser }) => {
    const adminCtx = await browser.newContext()
    const admin = await adminCtx.newPage()
    await login(admin, 'admin@example.com')
    // Publish the same starter a member downloads from the gallery.
    const starter = await admin.request.get(dropURL('demo-all-hands') + '/starter.zip')
    expect(starter.ok()).toBe(true)
    await createDrop(admin.request, slug, await starter.body(), 'retention=1d')

    const userCtx = await browser.newContext()
    const user = await userCtx.newPage()
    await login(user, 'user@example.com')

    await admin.goto(dropURL(slug) + '/')
    await user.goto(dropURL(slug) + '/')
    for (const page of [admin, user]) {
      await expect(page.locator('#live')).toHaveAttribute('data-state', 'live')
      await expect(page.getByRole('status')).toHaveText(sampleStats)
    }
    const adminName = await nameOf(admin)
    const userName = await nameOf(user)
    expect(adminName).not.toBe('')
    expect(userName).not.toBe(adminName)

    const roadmap = 'What is on the roadmap for next quarter?'
    await admin.getByLabel('Your question').fill(roadmap)
    await admin.getByRole('button', { name: /Ask question/ }).click()
    // The asker's name on the other tab is the server's, looked up by createdBy.
    await expect(card(user, roadmap).locator('.asker .name')).toHaveText(adminName)
    await expect(card(admin, roadmap).locator('.asker .name')).toHaveText('You')

    // Both upvote; each tab shows two votes and two faces.
    await card(user, roadmap).getByRole('button', { name: /^Upvote/ }).click()
    await card(admin, roadmap).getByRole('button', { name: /^Upvote/ }).click()
    for (const page of [admin, user]) {
      await expect(card(page, roadmap)).toHaveAttribute('data-votes', '2')
      await expect(card(page, roadmap).locator('.voters .av')).toHaveCount(2)
    }

    // The two real questions follow the higher-scoring examples, in vote order.
    const parking = 'Can we get more bike parking?'
    await user.getByLabel('Your question').fill(parking)
    await user.getByRole('button', { name: /Ask question/ }).click()
    await expect(card(user, parking)).toBeVisible()
    for (const page of [admin, user]) {
      await page.getByRole('tab', { name: /Top/ }).click()
      await expect(page.locator('#list li').first()).toHaveClass(/\blead\b/)
      await expect(page.locator('#list li').filter({ hasNotText: '· Sample' }).locator('.text')).toHaveText([roadmap, parking])
      await expect(page.getByRole('status')).toHaveText('6 open · 2 answered · 33 votes')
    }

    // The member sees no moderation on a colleague's question, and the server refuses it anyway.
    await expect(card(user, roadmap).getByRole('button', { name: 'Mark answered' })).toHaveCount(0)
    const id = await card(user, roadmap).getAttribute('data-id')
    const refused = await user.request.patch(`${dropURL(slug)}/_dropshelf/db/questions/${id}`, {
      headers: { 'Content-Type': 'application/json', Origin: dropURL(slug) },
      data: { answered: true },
    })
    expect(refused.status()).toBe(403)
    // One ballot per member, under the member's own id: a document stuffed in under any other id
    // counts for nothing, and a colleague's ballot is theirs alone.
    const drop = dropURL(slug)
    const write = { 'Content-Type': 'application/json', Origin: drop }
    const stuffed = await user.request.post(`${drop}/_dropshelf/db/upvotes`, { headers: write, data: { qs: [id] } })
    expect(stuffed.status()).toBe(201)
    const me = await (await user.request.get(`${drop}/_dropshelf/me`)).json()
    const ballots = (await (await user.request.get(`${drop}/_dropshelf/db/upvotes`)).json()).items as Array<{ id: string; createdBy: string }>
    const adminBallot = ballots.find((b) => b.id === b.createdBy && b.createdBy !== me.id)
    expect(adminBallot).toBeDefined()
    const taken = await user.request.put(`${drop}/_dropshelf/db/upvotes/${adminBallot!.id}`, { headers: write, data: { qs: [] } })
    expect(taken.status()).toBe(403)

    // Taking a vote back rewrites only the member's own ballot; the other member's vote stays. The
    // stuffed document is still there: events arrive in order, so once this later change shows, the
    // stuffed one has been seen too, and a page that counted it would show 2.
    await card(user, roadmap).getByRole('button', { name: /^Remove your upvote/ }).click()
    for (const page of [admin, user]) await expect(card(page, roadmap)).toHaveAttribute('data-votes', '1')
    await user.request.delete(`${drop}/_dropshelf/db/upvotes/${(await stuffed.json()).id}`, { headers: { Origin: drop } })

    // The admin moderates; both tabs move the question to Answered.
    await card(admin, roadmap).getByRole('button', { name: 'Mark answered' }).click()
    for (const page of [admin, user]) {
      await expect(page.getByRole('status')).toHaveText('5 open · 3 answered · 32 votes')
      await page.getByRole('tab', { name: /Answered/ }).click()
      await expect(card(page, roadmap)).toHaveAttribute('data-answered', 'true')
    }

    // A fresh list says what both tabs say.
    const qs = await (await admin.request.get(`${dropURL(slug)}/_dropshelf/db/questions`)).json()
    expect((qs.items as Array<{ text: string; answered: boolean }>).map((q) => [q.text, q.answered]).sort())
      .toEqual([[parking, false], [roadmap, true]])
    const ups = await (await admin.request.get(`${dropURL(slug)}/_dropshelf/db/upvotes`)).json()
    expect((ups.items as Array<{ qs: string[] }>).flatMap((v) => v.qs)).toEqual([id])

    // Clearing a collection, from Saved data, a collapsed row under Data in the viewer's Settings.
    await admin.goto(`/drops/${slug}#settings`)
    const v = viewer(admin, slug)
    const saved = v.getByRole('button', { name: /Saved data/ })
    await saved.click()
    const row = v.getByRole('listitem', { name: 'questions' })
    await row.getByRole('button', { name: 'Clear questions' }).click()
    await admin.getByRole('dialog', { name: 'Clear questions' }).getByRole('button', { name: 'Clear questions' }).click()
    // The drop's queries read questions, so the emptied collection stays in the list with them,
    // and with nothing to export or clear. The two ballots in upvotes are all that is saved.
    await expect(row).toContainText('No records yet')
    await expect(row.getByRole('button', { name: 'Clear questions' })).toHaveCount(0)
    // The collections themselves: a collection's own queries are a list inside its item.
    await expect(v.getByRole('list', { name: 'Collections' }).locator('> li')).toHaveCount(2)
    await expect(v.getByRole('listitem', { name: 'upvotes' })).toContainText('2 records')
    // The wipe resets the tab's stream, and sync re-lists after a random pause of up to ten seconds,
    // which is what keeps a wipe from being one simultaneous burst of lists. A ballot's vote on a
    // question that is gone counts for nothing. The member's tab comes to the front first, since a
    // browser delays the timers of a page in the background, and the wait allows the full pause,
    // the list and slack for a slow runner (Firefox on a CI runner ran past fifteen seconds).
    await user.bringToFront()
    await expect(user.getByRole('status')).toHaveText(sampleStats, { timeout: 25_000 })

    // Clearing the last collection leaves nothing saved. No query reads upvotes, so it leaves the
    // list, and the collection the queries read is all that is shown.
    await admin.bringToFront()
    await v.getByRole('listitem', { name: 'upvotes' }).getByRole('button', { name: 'Clear upvotes' }).click()
    await admin.getByRole('dialog', { name: 'Clear upvotes' }).getByRole('button', { name: 'Clear upvotes' }).click()
    await expect(v.getByRole('listitem', { name: 'upvotes' })).toHaveCount(0)
    await expect(v.getByRole('list', { name: 'Collections' }).locator('> li')).toHaveCount(1)
    await expect(row).toContainText('No records yet')

    await adminCtx.close()
    await userCtx.close()
  })

  test('the routes are same-origin only and a sibling cannot read them', async ({ page }) => {
    await login(page, 'user@example.com')
    const questions = `${dropURL(slug)}/_dropshelf/db/questions`
    // The server refuses a sibling outright: the browser marks a request from another drop
    // same-site, and the platform answers only same-origin requests. The same request without that
    // header is answered, so the refusal is the header's.
    expect((await page.request.get(questions, { headers: { 'Sec-Fetch-Site': 'same-site' } })).status()).toBe(403)
    expect((await page.request.get(questions)).status()).toBe(200)
    // And from a page on a sibling host, with the shared cookie sent, the answer is unreadable.
    await page.goto(dropURL('nothing-here') + '/')
    const outcome = await page.evaluate(async (url) => {
      try {
        const res = await fetch(url, { credentials: 'include' })
        return `readable ${res.status}`
      } catch {
        return 'blocked'
      }
    }, questions)
    expect(outcome).toBe('blocked')
  })

  // An owner reads a collection through the control plane, changes a document and imports it back,
  // and the open tab shows the change without a reload, because the import resets its stream.
  test('an import reaches an open tab without a reload', async ({ browser }) => {
    const ctx = await browser.newContext()
    const page = await ctx.newPage()
    await login(page, 'admin@example.com')
    await page.goto(dropURL(slug) + '/')
    await expect(page.locator('#live')).toHaveAttribute('data-state', 'live')
    const before = `Imported question ${Date.now()}?`
    await page.getByLabel('Your question').fill(before)
    await page.getByRole('button', { name: /Ask question/ }).click()
    await expect(card(page, before)).toBeVisible()

    const list = await page.request.get(`/api/v1/drops/${slug}/db/questions/docs?where=${encodeURIComponent(`text:eq:${before}`)}`)
    expect(list.status()).toBe(200)
    const { items } = await list.json()
    expect(items).toHaveLength(1)
    const [doc] = items
    const after = before.replace('Imported', 'Renamed')
    const res = await page.request.post(`/api/v1/drops/${slug}/db/questions/import`, {
      headers: { 'Content-Type': 'application/x-ndjson', Origin: control.origin },
      data: JSON.stringify({ ...doc, text: after }) + '\n',
    })
    expect(res.status()).toBe(200)
    expect((await res.json()).replaced).toBe(1)

    // The reset re-lists after a random pause of up to ten seconds, as for a wipe.
    await expect(card(page, after)).toBeVisible({ timeout: 15_000 })
    await expect(card(page, before)).toHaveCount(0)
    await ctx.close()
  })
})
