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

test('a listed query tells its owner how often agents asked it, and when an admin stopped the listing', async () => {
  server([
    q({ runs7d: { ...runs, asks: 17, asksStopped: 0 }, listing: { name: 'daily_signups', description: 'Sign-ups per day.', note: '', denied: false } }),
    q({ name: 'issues', source: 'tracker', tool: 'list_issues', runs7d: { ...runs, asks: 1, asksStopped: 4 }, listing: { name: 'issues', description: 'Open issues.', note: '', denied: false } }),
    q({ name: 'spend', runs7d: { ...runs, asks: 9, asksStopped: 0 }, listing: { name: 'spend', description: 'Spend per day.', note: '', denied: true, deniedReason: 'Not for agents yet.' } }),
    q({ name: 'costs' }),
  ])
  renderApp(<DataSection drop={drop('sales-dashboard')} instance={on} />)
  await userEvent.click(await screen.findByRole('button', { name: /Connected sources/ }))
  const sales = await screen.findByRole('region', { name: 'sales' })
  await userEvent.click(await within(sales).findByRole('button', { name: /daily_signups/ }))
  expect(await within(sales).findByText('Listed for agents: 17 asks in 7 days.')).toBeInTheDocument()
  await userEvent.click(within(sales).getByRole('button', { name: /spend/ }))
  expect(await within(sales).findByText('An admin stopped this listing: Not for agents yet. The page still runs the query. 9 asks in 7 days.')).toBeInTheDocument()
  // The drop's owner reads it; only an admin changes it.
  expect(within(sales).queryByRole('button', { name: /listing/i })).not.toBeInTheDocument()
  await userEvent.click(within(sales).getByRole('button', { name: /costs/ }))
  expect(within(sales).queryByText(/Listed for agents|stopped this listing/)).not.toBeInTheDocument()
  // Asks that found no connection to run on are counted beside the asks, when there are any.
  const tracker = screen.getByRole('region', { name: 'tracker' })
  await userEvent.click(within(tracker).getByRole('button', { name: /issues/ }))
  expect(await within(tracker).findByText('Listed for agents: 1 ask in 7 days, 4 stopped with no connection.')).toBeInTheDocument()
})

test('a query on the drop’s own documents sits under This drop’s documents, with what it reads in words', async () => {
  server([
    q({}),
    q({
      name: 'totals',
      source: 'documents',
      boundTo: [],
      docs: { collection: 'goals', where: [{ field: 'year', op: 'eq', value: '{{year}}' }], groupBy: 'track', count: true },
      runs7d: { ...runs, asks: 5, asksStopped: 0 },
      listing: { name: 'totals', description: 'Goals per track.', note: '', denied: false },
    }),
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
  expect(await within(docs).findByText('Listed for agents: 5 asks in 7 days.')).toBeInTheDocument()
  // The other source is as before.
  await vi.waitFor(() => expect(screen.getByRole('region', { name: 'sales' })).toHaveTextContent('salesDatabasePostgresRunning'))
})
