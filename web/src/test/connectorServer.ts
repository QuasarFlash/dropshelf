import { vi } from 'vitest'
import type { CatalogRelation, ConnectorSource, ConnectorSourceInput, Impact, Me, QueryApproval, SourceGrant, SourceMember, SourceTool } from '../api/types'
import { admin, instance } from './fixtures'

/** sales is a Postgres source with three grants, the one most tests start from. */
export function salesSource(over: Partial<ConnectorSource> = {}): ConnectorSource {
  return {
    id: 'SRC1',
    name: 'sales',
    kind: 'sql',
    driver: 'postgres',
    config: { host: 'db.internal', port: 5432, database: 'sales', user: 'dropshelf_reader', sslmode: 'verify-full' } as unknown as ConnectorSource['config'],
    secret: 'set',
    grants: [
      { id: 'G1', kind: 'everyone', value: '', all: false, scope: [{ schema: 'reference' }], policy: 'open', visibility: 'any' },
      { id: 'G2', kind: 'crew', value: 'data-analytics', all: true, policy: 'held', visibility: 'any', note: 'The analysts run the board pack.' },
      { id: 'G3', kind: 'email', value: 'kari@example.com', all: false, scope: [{ schema: 'marketing' }, { schema: 'sales', table: 'revenue' }], policy: 'open', visibility: 'restricted' },
    ],
    grantsVersion: 3,
    cacheDefault: '15m',
    cacheMin: '1m',
    timeout: '30s',
    maxRows: 10000,
    maxBytes: 5 * 2 ** 20,
    maxConcurrent: 4,
    createdAt: '2026-10-01T10:00:00Z',
    updatedAt: '2026-10-12T10:00:00Z',
    usage: {
      grants: 3,
      drops: 2,
      waiting: 1,
      errorsDay: 0,
      grantQueries: [
        { id: 'G1', kind: 'everyone', queries: 0 },
        { id: 'G2', kind: 'crew', value: 'data-analytics', queries: 4 },
        { id: 'G3', kind: 'email', value: 'kari@example.com', queries: 1 },
      ],
    },
    ...over,
  }
}

/** tickets is an MCP server members sign in to, which takes every tool that says it only reads. */
export function mcpSource(over: Partial<ConnectorSource> = {}, config: Record<string, unknown> = {}): ConnectorSource {
  return salesSource({
    id: 'MCP1',
    name: 'tickets',
    kind: 'mcp',
    driver: 'mcp',
    config: { url: 'https://mcp.example.com/mcp', auth: 'oauth', allow: 'readonly', tools: [], drops: 'any', access: 'shared', ...config } as unknown as ConnectorSource['config'],
    secret: '',
    grants: [],
    grantsVersion: 0,
    connections: 2,
    usage: { grants: 0, drops: 1, waiting: 0, blocked: 1, errorsDay: 0, grantQueries: [] },
    ...over,
  })
}

export const members: SourceMember[] = [
  { id: 'K', name: 'Kari Nordmann', email: 'kari@example.com', state: 'connected', connectedAt: '2026-11-02T10:00:00Z' },
  { id: 'O', name: 'Ola Hansen', email: 'ola@example.com', state: 'needs_reauth', connectedAt: '2026-10-20T10:00:00Z', lastError: 'The sign-in ran out.' },
]

export const tools: SourceTool[] = [
  { name: 'whoami', description: 'Who you are.', readOnly: true, writes: false },
  { name: 'notes', description: 'Notes.', readOnly: false, writes: true },
  { name: 'create_note', description: 'Adds a note.', readOnly: false, writes: true },
]

export const catalog: CatalogRelation[] = [
  { schema: 'marketing', name: 'signups', columns: [], view: false },
  { schema: 'marketing', name: 'costs', columns: [], view: false },
  { schema: 'sales', name: 'revenue', columns: [], view: false },
  { schema: 'sales', name: 'orders', columns: [], view: false },
  { schema: 'reporting', name: 'revenue_by_month', columns: [], view: true, dependsOn: ['sales.orders'] },
  { schema: 'reference', name: 'countries', columns: [], view: false },
]

export function approval(over: Partial<QueryApproval> = {}): QueryApproval {
  return {
    drop: { id: 'DROP1', slug: 'sales-dashboard' },
    source: { id: 'SRC1', name: 'sales' },
    name: 'daily_signups',
    hash: 'H1',
    sql: 'SELECT day, count(*) FROM marketing.signups WHERE day >= :from GROUP BY day',
    state: 'pending',
    reason: '',
    note: '',
    decidedAt: '2026-10-25T08:00:00Z',
    deployedBy: 'kari@example.com',
    boundTo: [{ id: 'G2', kind: 'crew', value: 'data-analytics' }],
    stats7d: { runs: 412, cacheHits: 30, errors: 3, avgMs: 180, maxMs: 2400, lastRunAt: '2026-10-26T09:00:00Z', asks: 0, asksStopped: 0 },
    ...over,
  }
}

export type Call = { method: string; url: string; body: unknown }

type Options = {
  me?: Me
  enabled?: boolean
  sources?: ConnectorSource[]
  queries?: QueryApproval[]
  /** impact answers every dry run and every grant save, unless a test sets it per call. */
  impact?: Impact
  /** conflict makes the next grants save answer 409 Grants changed. */
  conflict?: boolean
  /** recheckError makes every grants save answer that its re-check failed. */
  recheckError?: boolean
  /** restricted makes the next grants save answer the restricted-only 409 with these drops. */
  restricted?: string[]
  /** listingRefused makes the server refuse a change to a listing's denial. */
  listingRefused?: boolean
  test?: { ok: boolean; error?: string; relations?: number; covered?: number; roleWider?: boolean }
  /** members answers an MCP server's Members tab. */
  members?: SourceMember[]
  /** tools is what an MCP server offers; null answers that the admin is not connected. */
  tools?: SourceTool[] | null
}

const noImpact: Impact = { blocked: 0, restored: 0, unchecked: 0, drops: 0 }

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { 'Content-Type': 'application/json' } })
const problem = (status: number, title: string, detail: string, drops?: string[]) => json({ type: 'about:blank', title, status, detail, ...(drops ? { drops } : {}) }, status)

/**
 * connectorServer stubs fetch with the connector routes the admin page, the Data section and the bell
 * use, over a small store a test can read back: every call with its body is in calls, and the
 * sources and queries change as the server's would.
 */
export function connectorServer(opts: Options = {}) {
  const calls: Call[] = []
  const state = {
    sources: opts.sources ?? [salesSource()],
    queries: opts.queries ?? [approval()],
    conflict: opts.conflict ?? false,
    restricted: opts.restricted,
  }
  const inst = { ...instance, platform: { ...instance.platform, connectors: { enabled: opts.enabled ?? true } } }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input).replace(/^https?:\/\/[^/]+/, '')
      const method = init?.method ?? 'GET'
      const body = init?.body ? JSON.parse(init.body as string) : undefined
      calls.push({ method, url, body })
      const [path, qs = ''] = url.split('?')
      const params = new URLSearchParams(qs)
      if (path === '/api/v1/instance') return json(inst)
      if (path === '/api/v1/me') return json(opts.me ?? admin)
      if (path === '/api/v1/admin/users') {
        return json({ items: [{ id: 'K', email: 'kari@example.com', name: 'Kari Nordmann' }, { id: 'O', email: 'ola@example.com', name: 'Ola Hansen' }] })
      }
      if (path === '/api/v1/admin/connectors' && method === 'GET') return json({ sources: state.sources })
      if (path === '/api/v1/admin/connectors' && method === 'POST') {
        const b = body as ConnectorSourceInput
        if (state.sources.some((s) => s.name === b.name)) return problem(409, 'Name taken', 'Another source has that name.')
        const created = salesSource({ id: `SRC${state.sources.length + 1}`, name: b.name ?? '', driver: b.driver ?? 'postgres', config: (b.config ?? {}) as ConnectorSource['config'], grants: [], grantsVersion: 0, usage: undefined })
        state.sources = [...state.sources, { ...created, usage: { grants: 0, drops: 0, waiting: 0, errorsDay: 0, grantQueries: [] } }]
        return json(created, 201)
      }
      if (path === '/api/v1/admin/connectors/test') {
        const t = opts.test ?? { ok: true, relations: 214, covered: 40, roleWider: true }
        return json({ ok: t.ok, error: t.error ?? '', relations: t.relations ?? 0, covered: t.covered ?? 0, roleWider: t.roleWider ?? false })
      }
      const m = path.match(/^\/api\/v1\/admin\/connectors\/([^/]+)(\/(catalog|recheck|test|members))?$/)
      if (m) {
        const src = state.sources.find((s) => s.id === m[1])
        if (!src) return problem(404, 'Not found', '')
        if (m[3] === 'catalog') return json({ relations: catalog })
        if (m[3] === 'recheck') return json({ impact: opts.impact ?? noImpact })
        if (m[3] === 'members') return json({ members: opts.members ?? members })
        if (m[3] === 'test') return opts.tools === null ? problem(409, 'Not connected', 'Connect to it first.') : json({ ok: true, tools: opts.tools ?? tools })
        if (method === 'GET') return json(src)
        if (method === 'DELETE') {
          if ((src.usage?.drops ?? 0) > 0) return problem(409, 'Source in use', 'Kept versions of these drops read this source: sales-dashboard, q3-report. Delete those versions or drops first.', ['sales-dashboard', 'q3-report'])
          state.sources = state.sources.filter((s) => s !== src)
          return new Response(null, { status: 204 })
        }
        if (method === 'PATCH') {
          const b = body as ConnectorSourceInput
          if (params.get('dryRun') === 'true') return json({ impact: opts.impact ?? noImpact })
          if (b.grants) {
            if (b.grantsVersion !== src.grantsVersion) {
              return problem(409, 'Grants changed', "Another admin changed this source's grants since you read them. Reload them and save again.")
            }
            if (state.conflict) {
              // Another admin saved first: the version moved and data-analytics' note changed.
              state.conflict = false
              state.sources = state.sources.map((x) =>
                x === src ? { ...x, grantsVersion: x.grantsVersion + 1, grants: x.grants.map((g) => (g.value === 'data-analytics' ? { ...g, note: 'Changed by B' } : g)) } : x,
              )
              return problem(409, 'Grants changed', "Another admin changed this source's grants since you read them. Reload them and save again.")
            }
            if (state.restricted) {
              const drops = state.restricted
              state.restricted = undefined
              return problem(409, 'Used by public drops', `Queries in the live versions of these drops run under this grant, and everyone may see them. Make those drops restricted or private first, or deploy those queries under another grant: ${drops.join(', ')}.`, drops)
            }
          }
          const next: ConnectorSource = {
            ...src,
            ...(b.grants ? { grants: b.grants as SourceGrant[], grantsVersion: src.grantsVersion + 1 } : {}),
            ...(b.config ? { config: b.config as ConnectorSource['config'] } : {}),
            ...(b.maxRows !== undefined ? { maxRows: b.maxRows } : {}),
            ...(b.cacheDefault !== undefined ? { cacheDefault: b.cacheDefault } : {}),
            ...(b.cacheMin !== undefined ? { cacheMin: b.cacheMin } : {}),
            ...(b.timeout !== undefined ? { timeout: b.timeout } : {}),
            ...(b.maxBytes !== undefined ? { maxBytes: b.maxBytes } : {}),
            ...(b.maxConcurrent !== undefined ? { maxConcurrent: b.maxConcurrent } : {}),
          }
          if (next.usage && b.grants) next.usage = { ...next.usage, grants: b.grants.length }
          state.sources = state.sources.map((s) => (s === src ? next : s))
          const { usage: _usage, ...answer } = next
          if (b.grants && opts.recheckError) return json({ ...answer, impact: null, recheckError: 'The grants are saved, but their queries could not be checked again. Check again from the Grants tab.' })
          return json({ ...answer, impact: b.grants ? (opts.impact ?? noImpact) : null })
        }
      }
      if (path === '/api/v1/admin/queries') {
        let items = state.queries
        const st = params.get('state')
        if (st) items = items.filter((q) => q.state === st)
        const source = params.get('source')
        if (source) items = items.filter((q) => q.source.id === source)
        const drop = params.get('drop')
        if (drop) items = items.filter((q) => q.drop.slug.includes(drop))
        const under = params.get('under')
        if (under) items = items.filter((q) => q.boundTo.some((r) => (r.value ? `${r.kind}:${r.value}` : r.kind) === under))
        return json({ items })
      }
      const qm = path.match(/^\/api\/v1\/admin\/queries\/([^/]+)\/([^/]+)\/([^/]+)\/(approve|deny|note)$/)
      if (qm) {
        const q = state.queries.find((x) => x.drop.id === qm[1] && x.source.id === qm[2] && x.hash === qm[3])
        if (!q) return problem(404, 'Not found', '')
        if (qm[4] === 'note') {
          const note = String((body as { note: string }).note).trim()
          if (note.length > 500) return problem(400, 'Invalid note', 'A note is at most 500 characters.')
          state.queries = state.queries.map((x) => (x === q ? { ...x, note } : x))
          return json({ note })
        }
        if (qm[4] === 'approve' && q.state === 'blocked') {
          return problem(409, 'Blocked by its grants', 'The grant the query runs under no longer covers it. Widen that grant, have someone the grants cover deploy it again, or deny it.')
        }
        const next = qm[4] === 'approve' ? 'approved' : 'denied'
        state.queries = state.queries.map((x) => (x === q ? { ...x, state: next, reason: qm[4] === 'deny' ? ((body as { reason?: string }).reason ?? '') : '', decidedBy: 'admin@example.com' } : x))
        return new Response(null, { status: 204 })
      }
      const lm = path.match(/^\/api\/v1\/admin\/drops\/([^/]+)\/queries\/([^/]+)\/listing-denial$/)
      if (lm && (method === 'PUT' || method === 'DELETE')) {
        const q = state.queries.find((x) => x.drop.slug === decodeURIComponent(lm[1]) && x.listing?.name === decodeURIComponent(lm[2]))
        if (!q?.listing) return problem(404, 'Not found', '')
        if (opts.listingRefused) return problem(400, 'Invalid reason', 'A reason is at most 500 characters.')
        const reason = method === 'PUT' ? String((body as { reason?: string } | undefined)?.reason ?? '').trim() : ''
        const listing = { name: q.listing.name, description: q.listing.description, note: q.listing.note, denied: method === 'PUT', ...(reason ? { deniedReason: reason } : {}) }
        state.queries = state.queries.map((x) => (x === q ? { ...x, listing } : x))
        return new Response(null, { status: 204 })
      }
      return problem(404, 'Not found', `no route for ${method} ${url}`)
    }),
  )
  return { calls, state, find: (method: string, prefix: string) => calls.filter((c) => c.method === method && c.url.startsWith(prefix)) }
}
