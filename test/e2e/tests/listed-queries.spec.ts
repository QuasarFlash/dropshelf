import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, request, test, type APIRequestContext, type Browser, type Page } from '@playwright/test'
import { login } from '../lib/auth'
import { createDrop, deleteDropIfPresent, write } from '../lib/drops'
import { baseURL, dropURL } from '../lib/urls'
import { runId, zipDir } from '../lib/zip'

// Named for this run, as in connectors.spec.ts: the source stays behind with its run in its name,
// since a source a kept version reads cannot be deleted, and the drop is deleted.
const source = `e2e-${runId}-lq`
const slug = `e2e-${runId}-listed-board`
const description = `Sign-ups per channel, run ${runId}.`

/** site is a drop whose page draws one bar per channel from a query it also lists for agents. */
function site(): Buffer {
  const page = `<!doctype html><meta charset="utf-8"><title>signups</title>
<p id="state">loading</p><div id="chart"></div>
<script type="module">
  import dropshelf from '/_dropshelf/dropshelf.js'
  try {
    const rows = (await dropshelf.connect('${source}').run('signups')).objects()
    document.getElementById('chart').innerHTML = rows.map((r) => '<div class="bar" style="width:' + r.signups + 'px">' + r.channel + '</div>').join('')
    document.getElementById('state').textContent = rows.length + ' bars'
  } catch (e) {
    document.getElementById('state').textContent = e.status + ' ' + (e.detail ?? e.message)
  }
</script>`
  const queries = `queries:
  signups:
    source: ${source}
    sql: SELECT channel, sum(signups) AS signups FROM marketing.daily_signups GROUP BY channel ORDER BY channel
    listed: true
    description: ${description}
    note: Counts are final after two days.
`
  return zipDir(mkdtempSync(join(tmpdir(), 'e2e-listed-')), { 'index.html': page, '_dropshelf/queries.yaml': queries })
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

/** listedSection opens the query's window on the admins' Queries list and answers its section for agents. */
async function listedSection(admin: Page) {
  await admin.goto(`${baseURL}/admin/connectors/sources/${source}/queries`)
  await admin.getByRole('table', { name: 'Queries' }).getByRole('button', { name: 'signups', exact: true }).click()
  return admin.getByRole('dialog', { name: 'signups' }).getByRole('region', { name: 'Listed for agents' })
}

// A member lists a query of their drop. Another member's agent, with nothing but that member's
// token, finds it and gets the page's answer. An admin then stops the listing, and the page goes on
// drawing its chart.
test.describe.serial('listed queries', () => {
  let token = ''
  let tokenId = ''

  test.afterAll(async ({ browser }) => {
    await deleteDropIfPresent(browser, slug)
    if (tokenId) {
      const admin = await signedIn(browser, 'admin@example.com')
      const res = await write(admin.request, 'DELETE', `/api/v1/admin/tokens/${tokenId}`)
      expect([204, 404]).toContain(res.status())
    }
    for (const page of opened) await page.context().close()
  })

  test('a member publishes a drop that lists a query, and its window says so', async ({ browser }) => {
    const admin = await signedIn(browser, 'admin@example.com')
    const made = await write(admin.request, 'POST', '/api/v1/admin/connectors', {
      name: source,
      driver: 'postgres',
      config: { host: 'warehouse', port: 5432, database: 'warehouse', user: 'dropshelf_reader', sslmode: 'disable' },
      secret: 'reader',
      grants: [{ kind: 'email', value: 'user@example.com', all: true }],
    })
    expect(made.status(), await made.text()).toBe(201)

    const user = await signedIn(browser, 'user@example.com')
    await createDrop(user.request, slug, site(), 'retention=1d')
    await user.goto(dropURL(slug) + '/')
    await expect(user.locator('#state')).toHaveText(/^\d+ bars$/)

    const section = await listedSection(admin)
    await expect(section.getByText(description)).toBeVisible()
    await expect(section.getByText('Counts are final after two days.')).toBeVisible()
    await expect(section.getByRole('button', { name: 'Deny listing…' })).toBeVisible()
  })

  test("another member's agent finds the query and gets the page's answer", async ({ browser }) => {
    const viewer = await signedIn(browser, 'viewer@example.com')
    const minted = await write(viewer.request, 'POST', '/api/v1/tokens', { name: `e2e listed ${runId}` })
    expect(minted.status(), await minted.text()).toBe(201)
    const got = await minted.json()
    token = got.token
    tokenId = got.id
    // What the page draws for this member: one bar per channel, as wide as its sign-ups.
    await viewer.goto(dropURL(slug) + '/')
    await expect(viewer.locator('#state')).toHaveText(/^\d+ bars$/)
    const drawn = await viewer.locator('#chart .bar').evaluateAll((bars) => bars.map((b) => [b.textContent, parseInt((b as HTMLElement).style.width, 10)]))

    // The agent has the token and no session: a request context of its own, with no cookies.
    await asAgent(token, async (agent) => {

      const found = await agent.get(`${baseURL}/api/v1/listed-queries?question=${encodeURIComponent(`sign-ups channel ${runId}`)}`)
      expect(found.status(), await found.text()).toBe(200)
      const match = (await found.json()).matches.find((m: { drop: { slug: string } }) => m.drop.slug === slug)
      expect(match, 'the search finds this run\'s query').toBeTruthy()
      expect(match).toMatchObject({ query: 'signups', kind: 'sql', availability: 'ready', description })

      const asked = await agent.post(`${baseURL}/api/v1/drops/${slug}/queries/signups/ask`, { headers: { 'Content-Type': 'application/json' }, data: {} })
      expect(asked.status(), await asked.text()).toBe(200)
      const answer = await asked.json()
      expect(answer.complete).toBe(true)
      expect(answer.description).toBe(description)
      expect(answer.note).toBe('Counts are final after two days.')
      expect(answer.drop.slug).toBe(slug)
      expect(answer.result.columns.map((c: { name: string }) => c.name)).toEqual(['channel', 'signups'])
      expect(answer.result.rows.length).toBeGreaterThan(0)
      expect(answer.result.rows, 'the agent gets the rows the page drew').toEqual(drawn)
    })
  })

  // The counters are written every thirty seconds, so the window is opened again until the ask shows.
  test('the ask is counted apart from the runs', async ({ browser }) => {
    test.setTimeout(120_000)
    const admin = await signedIn(browser, 'admin@example.com')
    await expect(async () => {
      const section = await listedSection(admin)
      await expect(section.locator('dt', { hasText: 'Asks, last 7 days' }).locator('+ dd')).toHaveText('1', { timeout: 2000 })
    }).toPass({ timeout: 90_000, intervals: [5000] })
  })

  test('an admin denies the listing: the ask is a 404, and the page still draws its chart', async ({ browser }) => {
    const admin = await signedIn(browser, 'admin@example.com')
    const section = await listedSection(admin)
    await section.getByRole('button', { name: 'Deny listing…' }).click()
    await section.getByLabel(/^Reason/).fill('Not for agents yet.')
    await section.getByRole('button', { name: 'Deny listing', exact: true }).click()
    await expect(section.getByRole('button', { name: 'Allow listing' })).toBeVisible()
    await expect(section.getByText('Not for agents yet.')).toBeVisible()

    await asAgent(token, async (agent) => {
      const asked = await agent.post(`${baseURL}/api/v1/drops/${slug}/queries/signups/ask`, { headers: { 'Content-Type': 'application/json' }, data: {} })
      expect(asked.status(), await asked.text()).toBe(404)
      const found = await agent.get(`${baseURL}/api/v1/listed-queries?drop=${slug}`)
      expect((await found.json()).matches).toEqual([])
    })

    const viewer = await signedIn(browser, 'viewer@example.com')
    await viewer.goto(dropURL(slug) + '/')
    await expect(viewer.locator('#state')).toHaveText(/^\d+ bars$/)
    await expect(viewer.locator('#chart .bar').first()).toBeVisible()
  })
})
