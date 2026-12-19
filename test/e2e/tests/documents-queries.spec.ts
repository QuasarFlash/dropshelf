import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, request, test, type APIRequestContext, type Browser, type Page } from '@playwright/test'
import { login } from '../lib/auth'
import { createDrop, deleteDropIfPresent, write } from '../lib/drops'
import { baseURL, dropURL } from '../lib/urls'
import { runId, zipDir } from '../lib/zip'

const slug = `e2e-${runId}-lunch-votes`
const description = `How many votes each lunch place has, run ${runId}.`

/**
 * site is a drop whose page saves one vote per member and shows the totals. The totals come from a
 * query on the drop's own documents, which the drop also lists for agents.
 */
function site(): Buffer {
  const page = `<!doctype html><meta charset="utf-8"><title>lunch votes</title>
<button data-place="Pho">Vote Pho</button> <button data-place="Tacos">Vote Tacos</button>
<p id="state">loading</p><ul id="totals"></ul>
<script type="module">
  import dropshelf from '/_dropshelf/dropshelf.js'
  const me = await dropshelf.me()
  const votes = dropshelf.db.collection('votes')
  async function draw() {
    try {
      const rows = (await dropshelf.connect('documents').run('totals')).objects()
      document.getElementById('totals').replaceChildren(...rows.map((r) => {
        const li = document.createElement('li')
        li.textContent = r.place + ': ' + r.count
        return li
      }))
      document.getElementById('state').textContent = rows.length + ' places'
    } catch (e) {
      document.getElementById('state').textContent = e.status + ' ' + (e.detail ?? e.message)
    }
  }
  for (const b of document.querySelectorAll('button')) {
    b.onclick = async () => {
      await votes.put(me.id, { place: b.dataset.place })
      await draw()
    }
  }
  await draw()
</script>`
  const queries = `queries:
  totals:
    collection: votes
    group_by: place
    count: true
    order_by: place
    listed: true
    description: ${description}
    note: One vote per member.
`
  return zipDir(mkdtempSync(join(tmpdir(), 'e2e-docs-queries-')), { 'index.html': page, '_dropshelf/queries.yaml': queries })
}

/** Every page this file opens, closed with its context when the file ends, whatever the tests did. */
const opened: Page[] = []

async function signedIn(browser: Browser, email: string): Promise<Page> {
  const page = await (await browser.newContext()).newPage()
  opened.push(page)
  await login(page, email)
  return page
}

/** asAgent runs fn with a request context that has the token and no session, and disposes of it. */
async function asAgent<T>(token: string, fn: (agent: APIRequestContext) => Promise<T>): Promise<T> {
  const agent = await request.newContext({ extraHTTPHeaders: { Authorization: `Bearer ${token}` } })
  try {
    return await fn(agent)
  } finally {
    await agent.dispose()
  }
}

// A member publishes a drop that lists a query on its own documents. People vote on its page, and
// another member's agent, with nothing but that member's token, gets the totals the page shows.
test.describe.serial('a query on the drop’s own documents', () => {
  const tokenIds: string[] = []

  test.afterAll(async ({ browser }) => {
    await deleteDropIfPresent(browser, slug)
    if (tokenIds.length) {
      const admin = await signedIn(browser, 'admin@example.com')
      for (const id of tokenIds) {
        const res = await write(admin.request, 'DELETE', `/api/v1/admin/tokens/${id}`)
        expect([204, 404]).toContain(res.status())
      }
    }
    for (const page of opened) await page.context().close()
  })

  test('the page shows the totals of the votes it saves', async ({ browser }) => {
    const user = await signedIn(browser, 'user@example.com')
    await createDrop(user.request, slug, site(), 'retention=1d')
    await user.goto(dropURL(slug) + '/')
    await expect(user.locator('#state')).toHaveText('0 places')
    await user.getByRole('button', { name: 'Vote Pho' }).click()
    await expect(user.locator('#totals li')).toHaveText(['Pho: 1'])
  })

  test("another member votes, and their agent gets the page's totals", async ({ browser }) => {
    const viewer = await signedIn(browser, 'viewer@example.com')
    await viewer.goto(dropURL(slug) + '/')
    await expect(viewer.locator('#totals li')).toHaveText(['Pho: 1'])
    await viewer.getByRole('button', { name: 'Vote Tacos' }).click()
    await expect(viewer.locator('#totals li')).toHaveText(['Pho: 1', 'Tacos: 1'])
    await viewer.getByRole('button', { name: 'Vote Pho' }).click()
    await expect(viewer.locator('#totals li'), 'a member has one vote, and changed it').toHaveText(['Pho: 2'])

    const minted = await write(viewer.request, 'POST', '/api/v1/tokens', { name: `e2e documents ${runId}` })
    expect(minted.status(), await minted.text()).toBe(201)
    const got = await minted.json()
    tokenIds.push(got.id)
    // The agent has the token and no session: a request context of its own, with no cookies.
    await asAgent(got.token, async (agent) => {
      const found = await agent.get(`${baseURL}/api/v1/listed-queries?drop=${slug}`)
      expect(found.status(), await found.text()).toBe(200)
      expect((await found.json()).matches).toMatchObject([{ query: 'totals', kind: 'documents', source: 'documents', availability: 'ready', description, inputs: [] }])

      const asked = await agent.post(`${baseURL}/api/v1/drops/${slug}/queries/totals/ask`, { headers: { 'Content-Type': 'application/json' }, data: {} })
      expect(asked.status(), await asked.text()).toBe(200)
      const answer = await asked.json()
      expect(answer.complete).toBe(true)
      expect(answer.note).toBe('One vote per member.')
      expect(answer.result.columns).toEqual([{ name: 'place', type: 'string' }, { name: 'count', type: 'int' }])
      expect(answer.result.rows, 'the agent gets the totals the page shows').toEqual([['Pho', 2]])
    })
  })

  // The lunch demo lists the seats its page saves. A seat stays between runs, so the member leaves
  // the table first when they hold one. Another member's agent then sees the count go up by the
  // one seat, and gets the number the page shows.
  test('the lunch demo answers how many hold a seat today, as its page shows', async ({ browser }) => {
    const user = await signedIn(browser, 'user@example.com')
    const minted = await write(user.request, 'POST', '/api/v1/tokens', { name: `e2e lunch ${runId}` })
    expect(minted.status(), await minted.text()).toBe(201)
    const got = await minted.json()
    tokenIds.push(got.id)

    const viewer = await signedIn(browser, 'viewer@example.com')
    await viewer.goto(dropURL('demo-lunch') + '/')
    const join = viewer.locator('#join')
    await expect(join).toBeEnabled()
    if ((await join.textContent()) === 'Leave the table') {
      await join.click()
      await expect(join).toHaveText('Join without spinning')
    }
    const today = await viewer.evaluate(() => {
      const parts = new Intl.DateTimeFormat('en-US', { timeZone: 'America/Los_Angeles', year: 'numeric', month: '2-digit', day: '2-digit' }).formatToParts(new Date())
      const f = Object.fromEntries(parts.map(({ type, value }) => [type, value]))
      return [f.year, f.month, f.day].join('-')
    })
    await asAgent(got.token, async (agent) => {
      const seats = async () => {
        const asked = await agent.post(`${baseURL}/api/v1/drops/demo-lunch/queries/seats_by_day/ask`, { headers: { 'Content-Type': 'application/json' }, data: {} })
        expect(asked.status(), await asked.text()).toBe(200)
        const answer = await asked.json()
        expect(answer.result.columns.map((c: { name: string }) => c.name)).toEqual(['date', 'count'])
        return (answer.result.rows.find((r: [string, number]) => r[0] === today)?.[1] as number | undefined) ?? 0
      }
      const before = await seats()
      await expect(join).toBeEnabled()
      await join.click()
      await expect(join).toHaveText('Leave the table')
      const after = await seats()
      expect(after, 'the seat the member took is counted').toBe(before + 1)
      // The page fills the table with six demo guests until two members hold a seat.
      await expect(viewer.locator('#pool')).toContainText(`${after >= 2 ? after : after + 6} at the table`)
    })
  })

  test('the admins’ list shows what the query reads, under the drop’s own documents', async ({ browser }) => {
    const admin = await signedIn(browser, 'admin@example.com')
    await admin.goto(`${baseURL}/admin/connectors/queries?source=documents&drop=${slug}`)
    const table = admin.getByRole('table', { name: 'Queries' })
    await table.getByRole('button', { name: 'totals', exact: true }).first().click()
    const dialog = admin.getByRole('dialog', { name: 'totals' })
    await expect(dialog.getByRole('region', { name: 'What totals reads' })).toHaveText('votes, grouped by place, count, ordered by place')
    await expect(dialog.getByRole('region', { name: 'Listed for agents' }).getByText(description)).toBeVisible()
    // In the list, the source cell names the collection over the kind of source.
    await admin.keyboard.press('Escape')
    const row = table.getByRole('row').filter({ has: admin.getByRole('button', { name: 'totals', exact: true }) }).first()
    await expect(row).toContainText('votes')
    await expect(row).toContainText('Documents')
  })

  test('the owner sees the query under its collection, and opens it under Ask your drop', async ({ browser }) => {
    const user = await signedIn(browser, 'user@example.com')
    await user.goto(`${baseURL}/drops/${slug}#settings`)
    const data = user.locator('[data-section="data"]')
    // The drop reads no outside source, so nothing is connected.
    await expect(data.getByRole('button', { name: /Ask your drop/ })).toContainText('1 listed for agents')
    await expect(data.getByRole('button', { name: /Connected sources/ })).toHaveCount(0)

    // Under Saved data the query sits with the collection it reads, marked Listed, and leads to its entry.
    await data.getByRole('button', { name: /Saved data/ }).click()
    const votes = data.getByRole('listitem', { name: 'votes', exact: true })
    await votes.getByRole('button', { name: /totals.*Listed/ }).click()
    const entry = data.getByRole('region', { name: 'votes', exact: true }).getByRole('button', { name: /totals/ })
    await expect(entry).toHaveAttribute('aria-expanded', 'true')
    const open = data.getByRole('region', { name: 'The query totals' })
    await expect(open).toContainText('Listed for agents')
    await expect(open).toContainText('votes, grouped by place, count, ordered by place')
    await expect(open.locator('pre')).toContainText('collection: votes')
    await expect(votes.getByRole('region')).toHaveCount(0)
  })
})
