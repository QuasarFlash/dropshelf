import '../../test/extend'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import DataSection from './DataSection'
import type { DropQuery } from '../../api/types'
import { drop, instance } from '../../test/fixtures'
import { renderApp } from '../../test/render'

afterEach(() => vi.unstubAllGlobals())

const on = { ...instance, platform: { ...instance.platform, connectors: { enabled: true } } }
const runs = { runs: 412, cacheHits: 3, errors: 3, avgMs: 180, maxMs: 900, lastRunAt: '2026-10-26T09:00:00Z', asks: 0, asksStopped: 0 }
const q = (over: Partial<DropQuery>): DropQuery => ({ name: 'daily_signups', source: 'sales', state: 'approved', reason: '', cache: '1h', boundTo: [{ kind: 'crew', value: 'sales' }], runs7d: runs, columns: [], viewerParams: [], ...over })

const yaml = `queries:
  # the sales numbers
  daily_signups:
    source: sales
    sql: |
      SELECT day, count(*) AS signups
      FROM signups GROUP BY day

  issues:
    source: tracker
    tool: list_issues
    args: { status: open }
`

function server(queries: DropQuery[]) {
  const calls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    calls.push(url)
    if (url === '/api/v1/drops/sales-dashboard/queries') return new Response(JSON.stringify({ queries }))
    if (url === '/api/v1/connectors') return new Response(JSON.stringify({ sources: [
      { name: 'sales', kind: 'sql', driver: 'postgres', scope: {}, grants: [] },
      { name: 'tracker', kind: 'mcp', driver: 'mcp', scope: {}, grants: [] },
    ] }))
    if (url === '/api/v1/drops/sales-dashboard/deploys/D1/files/_dropshelf/queries.yaml') return new Response(yaml)
    return new Response('{}', { status: 404 })
  }))
  return calls
}

test('Connected sources counts each state while closed, and opens to its queries by source', async () => {
  server([
    q({}),
    q({ name: 'spend', state: 'pending', runs7d: { ...runs, runs: 0, errors: 0 } }),
    q({ name: 'costs', state: 'denied', reason: 'Costs are confidential.' }),
    q({ name: 'issues', source: 'tracker', tool: 'list_issues', state: 'blocked', reason: 'calls tool list_issues, which source tracker no longer allows' }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  const row = await screen.findByRole('button', { name: /Connected sources/ })
  expect(row).toHaveAttribute('aria-expanded', 'false')
  await vi.waitFor(() => expect(row).toHaveTextContent('2 blocked or denied1 waiting for an admin1 running'))
  await userEvent.click(row)
  const sales = await screen.findByRole('region', { name: 'sales' })
  // The source's header: its kind, name, driver and worst state.
  await vi.waitFor(() => expect(sales).toHaveTextContent('salesDatabasePostgresDenied'))
  const chips = within(within(sales).getByRole('list', { name: 'Queries on sales' })).getAllByRole('button')
  expect(chips.map((c) => c.textContent)).toEqual(['daily_signups, Running', 'spend, Waiting', 'costs, Denied'])
  expect(chips[0]).toHaveAttribute('title', 'Running · runs under sales · 412 runs in 7 days, 3 failed. Show the query')
  const tracker = screen.getByRole('region', { name: 'tracker' })
  await vi.waitFor(() => expect(tracker).toHaveTextContent('trackerMCP serverBlocked'))
  expect(within(tracker).getByRole('button', { name: /issues/ })).toHaveAttribute('title', expect.stringContaining('calls list_issues'))
  // A blocked or denied query's reason, in red.
  const section = screen.getByRole('region', { name: 'Data' })
  expect(within(section).getByText(/Costs are confidential\./)).toHaveClass('text-danger')
  expect(within(section).getByText(/no longer allows/)).toHaveTextContent('issues: calls tool list_issues, which source tracker no longer allows')
})

test('a query chip shows and hides its own block of the version’s queries.yaml, read once', async () => {
  const calls = server([q({}), q({ name: 'issues', source: 'tracker', tool: 'list_issues' })])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  await userEvent.click(await screen.findByRole('button', { name: /Connected sources/ }))
  const chip = await screen.findByRole('button', { name: 'daily_signups, Running' })
  expect(calls).not.toContain('/api/v1/drops/sales-dashboard/deploys/D1/files/_dropshelf/queries.yaml')
  await userEvent.click(chip)
  expect(chip).toHaveAttribute('aria-expanded', 'true')
  const block = await screen.findByRole('region', { name: 'The query daily_signups' })
  expect(block).toHaveTextContent('_dropshelf/queries.yamlv4')
  await vi.waitFor(() => expect(block.querySelector('pre')?.textContent).toBe('daily_signups:\n  source: sales\n  sql: |\n    SELECT day, count(*) AS signups\n    FROM signups GROUP BY day'))
  // Another query swaps in its own block from the same file.
  await userEvent.click(screen.getByRole('button', { name: 'issues, Running' }))
  expect(screen.queryByRole('region', { name: 'The query daily_signups' })).not.toBeInTheDocument()
  expect((await screen.findByRole('region', { name: 'The query issues' })).querySelector('pre')?.textContent).toBe('issues:\n  source: tracker\n  tool: list_issues\n  args: { status: open }')
  await userEvent.click(screen.getByRole('button', { name: 'issues, Running' }))
  expect(screen.queryByRole('region', { name: 'The query issues' })).not.toBeInTheDocument()
  expect(calls.filter((c) => c.endsWith('queries.yaml'))).toHaveLength(1)
})

test('absent without queries, without a live version, or with connectors off', async () => {
  server([])
  const a = renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  await vi.waitFor(() => expect(fetch).toHaveBeenCalled())
  await vi.waitFor(() => expect(screen.queryByRole('region', { name: 'Data' })).not.toBeInTheDocument())
  a.unmount()
  server([q({})])
  const b = renderApp(<DataSection drop={drop('sales-dashboard', { currentDeploy: null })} instance={on} />)
  expect(screen.queryByRole('region', { name: 'Data' })).not.toBeInTheDocument()
  b.unmount()
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={instance} />)
  expect(screen.queryByRole('region', { name: 'Data' })).not.toBeInTheDocument()
})

test('a notification’s query opens Connected sources and is ringed', async () => {
  server([q({})])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />, { route: '/drops/sales-dashboard#query-daily_signups' })
  const chip = await screen.findByRole('button', { name: 'daily_signups, Running' })
  expect(chip).toHaveAttribute('data-ringed', 'true')
  await vi.waitFor(() => expect(chip).toHaveFocus())
})

test('a query gone from the live version is named', async () => {
  server([q({})])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />, { route: '/drops/sales-dashboard#query-old_one' })
  expect(await screen.findByText('That query is no longer in the published version.')).toBeInTheDocument()
})

// Saved data and Uploaded assets: each closed row says what it uses of its limit, and opens in place.
test('saved data and uploaded assets each say their size against the limit, and open in place', async () => {
  const MB = 2 ** 20
  const all = { ...instance, platform: { connectors: { enabled: false }, db: { enabled: true, limits: { maxCollectionsPerDrop: 50, maxDocsPerDrop: 10000, maxDocsPerMemberPerDrop: 5000, maxDocBytes: 65536, maxBytesPerDrop: 50 * MB, maxImportBytes: 1 << 20, writesPerMinutePerMember: 300, maxSubscribersPerDrop: 500, maxSubscribersPerMember: 20 } }, assets: { enabled: true } } } as typeof instance
  const asset = (id: string, type: string, size: number) => ({ id, url: `/_dropshelf/assets/${id}`, name: `${id}.bin`, type, size, createdBy: 'B', createdAt: '2026-10-01T00:00:00Z' })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    if (url === '/api/v1/drops/lunch/db') return new Response(JSON.stringify({ docs: 48, bytes: 642 * 1024, collections: [{ name: 'pins', docs: 48, bytes: 642 * 1024, shared: false }] }))
    if (url.startsWith('/api/v1/drops/lunch/assets')) return new Response(JSON.stringify({ items: [asset('a', 'video/mp4', 60 * MB), asset('b', 'image/png', 22 * MB)], next: null, usage: { usedBytes: 82 * MB, maxBytes: 100 * MB, maxFileBytes: 25 * MB } }))
    return new Response('{}', { status: 404 })
  }))
  renderApp(<DataSection drop={drop('lunch')} instance={all} />)
  const saved = await screen.findByRole('button', { name: /Saved data/ })
  await vi.waitFor(() => expect(saved).toHaveTextContent('Saved data642 kB / 50 MB'))
  const files = screen.getByRole('button', { name: /Uploaded assets/ })
  await vi.waitFor(() => expect(files).toHaveTextContent('Uploaded assets82 MB / 100 MB'))
  // Past 80% of the limit the numbers turn amber; the meter is split by type, video first.
  expect(within(files).getByText('82').parentElement).toHaveClass('text-warning')
  const meter = files.querySelector('[title^="82 MB of 100 MB used"]') as HTMLElement
  expect([...meter.children].map((i) => [(i as HTMLElement).className.split(' ').at(-1), (i as HTMLElement).style.width])).toEqual([['bg-accent', '60%'], ['bg-teal-300', '22%']])
  expect(meter).toHaveAttribute('title', '82 MB of 100 MB used. An asset is at most 25 MB.')
  expect(screen.queryByRole('button', { name: /Connected sources/ })).not.toBeInTheDocument()
  expect(screen.queryByRole('listitem', { name: 'pins' })).not.toBeInTheDocument()
  await userEvent.click(saved)
  expect(saved).toHaveAttribute('aria-expanded', 'true')
  expect(await screen.findByRole('listitem', { name: 'pins' })).toBeInTheDocument()
})

test('Ask your drop counts its listings while closed, and groups them under their sources with their asks', async () => {
  server([
    q({ runs7d: { ...runs, asks: 17, asksStopped: 0 }, listing: { name: 'daily_signups', description: 'Sign-ups per day.', note: '', denied: false } }),
    q({ name: 'issues', source: 'tracker', tool: 'list_issues', cache: '', runs7d: { ...runs, asks: 1, asksStopped: 4 }, listing: { name: 'issues', description: 'Open issues.', note: '', denied: false } }),
    q({ name: 'spend', runs7d: { ...runs, asks: 9, asksStopped: 0 }, listing: { name: 'spend', description: 'Spend per day.', note: '', denied: true, deniedReason: 'Not for agents yet.' } }),
    q({ name: 'costs' }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  const row = await screen.findByRole('button', { name: /Ask your drop/ })
  // One chip for the listings an admin stopped and one for those agents can ask, as Connected sources counts its states.
  expect(row).toHaveTextContent('Ask your drop1 stopped by an admin2 listed for agents')
  await userEvent.click(row)
  const body = document.getElementById('data-listed')!
  const sales = await within(body).findByRole('region', { name: 'sales' })
  await vi.waitFor(() => expect(sales).toHaveTextContent(/^salesPostgres/))
  expect(within(sales).getAllByRole('listitem').map((li) => li.getAttribute('aria-label'))).toEqual(['daily_signups', 'spend'])
  expect(within(sales).getByRole('button', { name: /daily_signups/ })).toHaveTextContent('daily_signups17 asks in 7 days')
  // A stopped listing says so on its line, with the admin's reason under it.
  expect(within(sales).getByRole('listitem', { name: 'spend' })).toHaveTextContent('spendStopped9 asks in 7 daysNot for agents yet.')
  const tracker = within(body).getByRole('region', { name: 'tracker' })
  expect(within(tracker).getByRole('button', { name: /issues/ })).toHaveTextContent('issues1 ask in 7 days')
  // What is not listed is not here.
  expect(within(body).queryByText('costs')).not.toBeInTheDocument()

  // An entry opens to the query itself, one at a time: its status, what is known of it, and its block of the file.
  await userEvent.click(within(sales).getByRole('button', { name: /daily_signups/ }))
  const open = await within(sales).findByRole('region', { name: 'The query daily_signups' })
  expect(open).toHaveTextContent('Listed for agents')
  expect(open).toHaveTextContent('Runs in 7 days412, 3 failed')
  expect(open).toHaveTextContent('Cache1h')
  expect(open).toHaveTextContent(/Last run.+ago/)
  expect(open).not.toHaveTextContent('Asks stopped')
  await vi.waitFor(() => expect(open.querySelector('pre')?.textContent).toContain('SELECT day, count(*) AS signups'))
  await userEvent.click(within(sales).getByRole('button', { name: /spend/ }))
  expect(within(sales).queryByRole('region', { name: 'The query daily_signups' })).not.toBeInTheDocument()
  const stopped = await within(sales).findByRole('region', { name: 'The query spend' })
  expect(stopped).toHaveTextContent('Stopped by an adminReasonNot for agents yet.On the pageStill runs')
  // The drop's owner reads it; only an admin changes it.
  expect(within(body).queryByRole('button', { name: /listing/i })).not.toBeInTheDocument()
  // Asks that found no connection to run on are counted, when there are any. A query with no cache time says nothing of one.
  await userEvent.click(within(tracker).getByRole('button', { name: /issues/ }))
  const issues = await within(tracker).findByRole('region', { name: 'The query issues' })
  expect(issues).toHaveTextContent('Toollist_issues')
  expect(issues).toHaveTextContent('Asks stopped4 with no connection')
  expect(issues).not.toHaveTextContent('Cache')
})

test('where its data is, a listed query is a chip tagged Listed that leads to Ask your drop', async () => {
  server([
    q({ listing: { name: 'daily_signups', description: 'Sign-ups per day.', note: '', denied: false } }),
    q({ name: 'spend', listing: { name: 'spend', description: 'Spend per day.', note: '', denied: true } }),
    q({ name: 'costs' }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  await userEvent.click(await screen.findByRole('button', { name: /Connected sources/ }))
  const sales = await screen.findByRole('region', { name: 'sales' })
  expect(within(sales).getByRole('button', { name: /^daily_signups, Running, ?Listed$/ })).not.toHaveAttribute('aria-expanded')
  expect(within(sales).getByRole('button', { name: /^spend, Running, ?Listing stopped$/ })).toBeInTheDocument()
  // One that is not listed opens in place, with no word on a listing.
  await userEvent.click(within(sales).getByRole('button', { name: 'costs, Running' }))
  expect(await within(sales).findByRole('region', { name: 'The query costs' })).not.toHaveTextContent(/Listed for agents|stopped this listing/)

  await userEvent.click(within(sales).getByRole('button', { name: /daily_signups/ }))
  expect(within(sales).queryByRole('region', { name: 'The query daily_signups' })).not.toBeInTheDocument()
  const list = await screen.findByRole('list', { name: 'Queries agents can ask on sales' })
  const entry = within(list).getByRole('button', { name: /daily_signups/ })
  expect(entry).toHaveAttribute('aria-expanded', 'true')
  expect(entry).toHaveAttribute('data-ringed', 'true')
  expect(await within(list).findByRole('region', { name: 'The query daily_signups' })).toBeInTheDocument()
})

test('with no Saved data to sit under, a query on the drop’s own documents is under This drop’s documents, with what it reads in words', async () => {
  server([
    q({}),
    q({ name: 'totals', source: 'documents', boundTo: [], docs: { collection: 'goals', where: [{ field: 'year', op: 'eq', value: '{{year}}' }], groupBy: 'track', count: true } }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  await userEvent.click(await screen.findByRole('button', { name: /Connected sources/ }))
  const docs = await screen.findByRole('region', { name: 'This drop’s documents' })
  // No driver and no "Database": the source is the drop itself.
  expect(docs).toHaveTextContent(/^This drop’s documentsRunning/)
  expect(screen.queryByRole('region', { name: 'documents' })).not.toBeInTheDocument()
  const chip = within(within(docs).getByRole('list', { name: 'Queries on this drop’s documents' })).getByRole('button', { name: /totals/ })
  expect(chip).toHaveAttribute('title', 'Running · reads this drop’s documents · 412 runs in 7 days, 3 failed. Show the query')
  await userEvent.click(chip)
  const shown = await within(docs).findByRole('region', { name: 'The query totals' })
  expect(within(shown).getByText('goals where year = {{year}}, grouped by track, count')).toBeInTheDocument()
  // The other source is as before.
  await vi.waitFor(() => expect(screen.getByRole('region', { name: 'sales' })).toHaveTextContent('salesDatabasePostgresRunning'))
})

// With the drop database on, a query on the drop's own saved data sits with that data, and what
// agents may ask is gathered in a row of its own.
const MB = 2 ** 20
const withDB = { ...instance, platform: { connectors: { enabled: true }, db: { enabled: true, limits: { maxCollectionsPerDrop: 50, maxDocsPerDrop: 10000, maxDocsPerMemberPerDrop: 5000, maxDocBytes: 65536, maxBytesPerDrop: 50 * MB, maxImportBytes: 1 << 20, writesPerMinutePerMember: 300, maxSubscribersPerDrop: 500, maxSubscribersPerMember: 20 } }, assets: { enabled: false } } } as typeof instance
const own = (over: Partial<DropQuery>): DropQuery => q({ name: 'seats_by_day', source: 'documents', boundTo: [], docs: { collection: 'guests', groupBy: 'date', count: true }, ...over })

function serverWithDB(queries: DropQuery[]) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    if (url === '/api/v1/drops/sales-dashboard/queries') return new Response(JSON.stringify({ queries }))
    if (url === '/api/v1/drops/sales-dashboard/db') return new Response(JSON.stringify({ docs: 12, bytes: 2048, collections: [{ name: 'guests', docs: 12, bytes: 2048, shared: false }] }))
    if (url === '/api/v1/connectors') return new Response(JSON.stringify({ sources: [{ name: 'sales', kind: 'sql', driver: 'postgres', scope: {}, grants: [] }] }))
    if (url === '/api/v1/drops/sales-dashboard/deploys/D1/files/_dropshelf/queries.yaml') return new Response(yaml)
    return new Response('{}', { status: 404 })
  }))
}

test('a query on the drop’s own saved data sits under its collection, and Connected sources holds outside sources only', async () => {
  serverWithDB([q({}), own({}), own({ name: 'new_today', docs: { collection: 'arrivals', count: true } })])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={withDB} />)
  // One query runs on a source outside the drop, so one is counted there.
  const src = await screen.findByRole('button', { name: /Connected sources/ })
  await vi.waitFor(() => expect(src).toHaveTextContent('Connected sources1 running'))
  await userEvent.click(src)
  expect(await screen.findByRole('region', { name: 'sales' })).toBeInTheDocument()
  expect(screen.queryByRole('region', { name: 'This drop’s documents' })).not.toBeInTheDocument()
  expect(within(document.getElementById('data-src')!).queryByRole('button', { name: /seats_by_day/ })).not.toBeInTheDocument()

  await userEvent.click(screen.getByRole('button', { name: /Saved data/ }))
  const guests = await screen.findByRole('listitem', { name: 'guests' })
  expect(guests).toHaveTextContent('12 records')
  const chip = within(within(guests).getByRole('list', { name: 'Queries on guests' })).getByRole('button', { name: 'seats_by_day, Running' })
  await userEvent.click(chip)
  expect(within(await within(guests).findByRole('region', { name: 'The query seats_by_day' })).getByText('guests, grouped by date, count')).toBeInTheDocument()
  // A collection only a query names is listed too, with nothing in it yet.
  const arrivals = screen.getByRole('listitem', { name: 'arrivals' })
  expect(arrivals).toHaveTextContent('No records yet')
  expect(within(arrivals).getByRole('button', { name: 'new_today, Running' })).toBeInTheDocument()
})

test('Ask your drop gathers the listed queries of both, and a query on saved data is under its collection there', async () => {
  serverWithDB([
    q({ runs7d: { ...runs, asks: 41, asksStopped: 0 }, listing: { name: 'daily_signups', description: 'Sign-ups per day.', note: '', denied: false } }),
    q({ name: 'costs' }),
    own({ runs7d: { ...runs, asks: 1, asksStopped: 0 }, listing: { name: 'seats_by_day', description: 'Seats per day.', note: '', denied: false } }),
    own({ name: 'names', docs: { collection: 'guests', fields: ['name'] } }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={withDB} />)
  const row = await screen.findByRole('button', { name: /Ask your drop/ })
  expect(row).toHaveTextContent('Ask your drop2 listed for agents')
  await userEvent.click(row)
  const body = document.getElementById('data-listed')!
  expect(within(within(body).getByRole('region', { name: 'sales' })).getByRole('button', { name: /daily_signups/ })).toHaveTextContent('daily_signups41 asks in 7 days')
  const mine = within(body).getByRole('region', { name: 'guests' })
  expect(mine).toHaveTextContent(/^guestsSaved data/)
  expect(within(mine).getByRole('button', { name: /seats_by_day/ })).toHaveTextContent('seats_by_day1 ask in 7 days')

  // Under its collection in Saved data the listed one is tagged and leads here; the other opens in place.
  await userEvent.click(screen.getByRole('button', { name: /Saved data/ }))
  const guests = await screen.findByRole('listitem', { name: 'guests' })
  expect(within(guests).getByRole('button', { name: 'names, Running' })).toHaveAttribute('aria-expanded', 'false')
  await userEvent.click(within(guests).getByRole('button', { name: /^seats_by_day, Running, ?Listed$/ }))
  expect(within(guests).queryByRole('region')).not.toBeInTheDocument()
  const open = await within(document.getElementById('data-listed')!).findByRole('region', { name: 'The query seats_by_day' })
  expect(open).toHaveTextContent('Readsguests, grouped by date, count')
})

test('no Ask your drop row when nothing is listed', async () => {
  serverWithDB([q({}), own({})])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={withDB} />)
  await screen.findByRole('button', { name: /Connected sources/ })
  expect(screen.queryByText('Ask your drop')).not.toBeInTheDocument()
})
