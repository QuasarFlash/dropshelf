import { Check, CircleX, Database, Filter, Search } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router'
import { detailOf } from '../../api/client'
import { useBulkConnectors, useDecideQuery, useQueryApprovals, useSources } from '../../api/connectors'
import { BatchStopped, useMe } from '../../api/queries'
import type { GrantRef, QueryApproval, QueryFilters, QueryStateName } from '../../api/types'
import { useDebounced } from '../../hooks/useDebounced'
import { relative } from '../../lib/expiry'
import { bindingCell, bindingSentence, kindWord, plural, queryKey, refKey, rowKeys, runsWith, sortGrants } from '../../lib/connectors'
import { grantKindUI } from '../../lib/extend'
import Button from '../ui/Button'
import Checkbox from '../ui/Checkbox'
import Dialog from '../ui/Dialog'
import { Input, Select, Textarea } from '../ui/Input'
import { SelectionBar } from '../admin/bits'
import { fold } from '../admin/fold'
import { useSelection } from '../admin/useSelection'
import { barAction, stoppedSentence } from '../admin/words'
import { cn } from '../ui/cn'
import Segmented from '../ui/Segmented'
import { EmptyState, KindTile, LoadFailed, Opt, SkeletonRows } from './bits'
import { NoteMark } from './GrantsTab'
import QueryOverlay from './QueryOverlay'
import StateChip from './StateChip'

const th = 'whitespace-nowrap px-3 py-2 font-medium'
const num = 'whitespace-nowrap px-3 py-1.5 text-right font-mono text-label tabular-nums'
const states: { value: '' | QueryStateName; word: string }[] = [
  { value: '', word: 'All' },
  { value: 'pending', word: 'Waiting' },
  { value: 'blocked', word: 'Blocked' },
  { value: 'denied', word: 'Denied' },
  { value: 'approved', word: 'Approved' },
]
const rank: Record<QueryStateName, number> = { pending: 0, blocked: 1, approved: 2, denied: 2 }

/** order puts what needs an admin first, Waiting then Blocked, then the most recently run. */
function order(a: QueryApproval, b: QueryApproval): number {
  return rank[a.state] - rank[b.state] || (b.stats7d.lastRunAt ?? '').localeCompare(a.stats7d.lastRunAt ?? '')
}

/**
 * QueriesTab is every query of every drop, across sources: its source with the kind's icon and word,
 * its state, what it runs under and its last seven days, waiting ones first with Approve and Deny at
 * hand. A query that calls an MCP server names its tool, and that it runs with each visitor's own
 * access. On a source's page (fixed) it is that source's queries, with no Source column or filter.
 * Every filter is in the address; &open=drop/source/hash opens a query's overlay. A source is named
 * in the address and sent to the server by id.
 *
 * Queries can be selected for the decisions their routes take one at a time (design
 * components/connectors.md, Selection): Approve, for the waiting ones among them, as each waiting
 * row offers it, and Deny… with one optional reason for those not denied yet. A blocked query is
 * never approved: the server refuses it.
 */
export default function QueriesTab({ fixed }: { fixed?: string }) {
  const sources = useSources(true, true)
  const [params, setParams] = useSearchParams()
  const decide = useDecideQuery()
  const bulk = useBulkConnectors()
  const [denyingMany, setDenyingMany] = useState<QueryApproval[] | null>(null)
  const [notice, setNotice] = useState<{ text: string; alert?: boolean } | null>(null)
  const sourceName = fixed ?? params.get('source') ?? ''
  const source = sources.data?.find((s) => s.name === sourceName)
  // The drop filter is sent once the typing pauses, so a slug being typed is one request and not
  // one for each letter. The server matches any part of a slug.
  const dropText = useDebounced((params.get('drop') ?? '').trim(), 250)
  const filters: QueryFilters = {
    state: (params.get('state') as QueryStateName | null) ?? undefined,
    source: source?.id,
    under: params.get('under') ?? undefined,
    drop: dropText || undefined,
  }
  const ready = !sourceName || !!source
  const list = useQueryApprovals(filters, ready)
  const me = useMe()
  // Rows keep their place until the filters change, so a decision never moves the row under the
  // pointer, and a query decided out of the filter (approved under Waiting) stays, showing what was
  // decided, with its window open. seen is every row last read; decided is what this admin did.
  const [decided, setDecided] = useState<Record<string, Partial<QueryApproval>>>({})
  const filterKey = JSON.stringify(filters)
  const [placed, setPlaced] = useState<{ data: unknown; filters: string; keys: string[]; seen: Record<string, QueryApproval> }>({ data: undefined, filters: '', keys: [], seen: {} })
  let now = placed
  // Adjusted while rendering when an answer or the filters change, as React advises for state derived from props.
  // While new filters load, the list still holds the last filters' answer: the rows stay as they
  // are until the new answer is in, or it would be taken for the new filters' own.
  if (!list.isPlaceholderData && (placed.data !== list.data || placed.filters !== filterKey)) {
    const fresh = (list.data?.pages.flatMap((p) => p.items) ?? []).slice().sort(order)
    const seen = { ...placed.seen, ...Object.fromEntries(fresh.map((q) => [queryKey(q), q])) }
    const keys = placed.filters === filterKey ? [...placed.keys, ...fresh.map(queryKey).filter((k) => !placed.keys.includes(k))] : fresh.map(queryKey)
    now = { data: list.data, filters: filterKey, keys, seen }
    setPlaced(now)
  }
  const items = useMemo(() => {
    const fresh = new Set((list.data?.pages.flatMap((p) => p.items) ?? []).map(queryKey))
    return now.keys.flatMap((k) => {
      const q = now.seen[k]
      if (!q) return []
      return [fresh.has(k) ? q : { ...q, ...decided[k] }]
    })
  }, [now, list.data, decided])
  const filtered = !!(filters.state || (!fixed && sourceName) || filters.under || filters.drop)
  const counted = (sources.data ?? []).filter((s) => !fixed || s.name === fixed)
  const counts: Partial<Record<QueryStateName, number>> = {
    pending: counted.reduce((n, s) => n + (s.usage?.waiting ?? 0), 0),
    blocked: counted.reduce((n, s) => n + (s.usage?.blocked ?? 0), 0),
  }
  const kindOf = (q: QueryApproval) => (q.docs ? 'documents' : (sources.data?.find((s) => s.id === q.source.id)?.kind ?? (q.tool ? 'mcp' : 'sql')))
  // Grants are a database's: an MCP server's own page has nothing to run under.
  const noGrants = !!fixed && source?.kind === 'mcp'

  const bindings = useMemo(() => {
    if (source) return [...sortGrants(source.grants).map((g) => ({ kind: g.kind, value: g.value }) as GrantRef), { kind: 'role' } as GrantRef]
    const seen = new Map<string, GrantRef>()
    for (const q of items) for (const r of q.boundTo) seen.set(refKey(r), r)
    return sortGrants([...seen.values()])
  }, [source, items])

  const setFilter = (k: string, v: string) => {
    const p = new URLSearchParams(params)
    if (v) p.set(k, v)
    else p.delete(k)
    // A new filter closes the overlay; opening one is a filter of its own.
    if (k !== 'open') p.delete('open')
    p.delete('focus')
    setParams(p)
  }
  const sel = useSelection(items.map(queryKey), filterKey)
  const chosen = sel.selected.map((k) => items.find((q) => queryKey(q) === k)).filter((q): q is QueryApproval => !!q)
  const toApprove = chosen.filter((q) => q.state === 'pending')
  const toDeny = chosen.filter((q) => q.state !== 'denied')
  const queries = (n: number) => plural(n, 'query', 'queries')

  // What this admin decided stays on the rows until the filters change, as for one decision.
  function mark(them: QueryApproval[], state: 'approved' | 'denied', reason: string) {
    const at = new Date().toISOString()
    setDecided((d) => ({ ...d, ...Object.fromEntries(them.map((q) => [queryKey(q), { state, reason, decidedBy: me.data?.email, decidedAt: at }])) }))
  }
  function decideMany(them: QueryApproval[], approve: boolean, reason = '') {
    setNotice(null)
    bulk.decide.mutate(
      { queries: them, approve, reason },
      {
        onSuccess: () => {
          mark(them, approve ? 'approved' : 'denied', reason)
          setDenyingMany(null)
          setNotice({ text: `${approve ? 'Approved' : 'Denied'} ${them.length === 1 ? `${them[0].name} on ${them[0].drop.slug}` : queries(them.length)}. Their owners and editors are told.` })
        },
        onError: (e) => {
          if (e instanceof BatchStopped) mark(them.slice(0, e.done), approve ? 'approved' : 'denied', reason)
          if (approve) setNotice({ text: stoppedSentence(e, them.length, (d, n) => (d ? `Approved ${d} of ${queries(n)}.` : 'Nothing was approved.')), alert: true })
        },
      },
    )
  }

  const openKey = params.get('open')
  const open = openKey ? items.find((q) => queryKey(q) === openKey) : undefined

  async function approve(q: QueryApproval) {
    setNotice(null)
    try {
      await decide.mutateAsync({ q: { drop: q.drop.id, source: q.source.id, hash: q.hash }, approve: true })
      setDecided((d) => ({ ...d, [queryKey(q)]: { state: 'approved', decidedBy: me.data?.email, decidedAt: new Date().toISOString(), reason: '' } }))
      setNotice({ text: `Approved ${q.name} on ${q.drop.slug}. Its owner and editors are told.` })
    } catch (e) {
      setNotice({ text: `${q.name} could not be approved. ${detailOf(e as Error)}`, alert: true })
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-3">
        <Segmented
          label="State"
          value={filters.state ?? ''}
          onChange={(v) => setFilter('state', v)}
          options={states.map((s) => ({ value: s.value, label: s.word, count: s.value && counts[s.value] ? counts[s.value] : undefined }))}
        />
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {!fixed && (
            <Select aria-label="Source" value={sourceName} onChange={(e) => setFilter('source', e.target.value)}>
              <option value="">Source: Any</option>
              {(sources.data ?? []).map((s) => (
                <option key={s.id} value={s.name}>{`Source: ${s.builtIn ? kindWord(s.kind) : s.name}`}</option>
              ))}
            </Select>
          )}
          {!noGrants && <Select aria-label="Runs under" value={filters.under ?? ''} onChange={(e) => setFilter('under', e.target.value)}>
            <option value="">Runs under: Any</option>
            {bindings.map((r) => (
              <option key={refKey(r)} value={refKey(r)}>
                {`Runs under: ${r.kind === 'role' ? 'Role' : r.kind === 'email' ? r.value : grantKindUI(r.kind).short(r.value ?? '')}`}
              </option>
            ))}
          </Select>}
          <div className="relative">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-faint" aria-hidden="true" />
            <Input aria-label="Filter by drop" placeholder="Filter by drop" className="w-[220px] pl-8" value={params.get('drop') ?? ''} onChange={(e) => setFilter('drop', e.target.value)} />
          </div>
        </div>
      </div>
      <p className="text-label text-text-muted">{list.data ? (filtered ? `${plural(items.length, 'query', 'queries')} ${items.length === 1 ? 'matches' : 'match'}` : plural(items.length, 'query', 'queries')) : ''}</p>
      <p role={notice?.alert ? 'alert' : 'status'} className={cn('text-label empty:hidden', notice?.alert && 'text-danger')}>
        {notice?.text}
      </p>
      {(list.isPending || !ready) && !list.isError && <SkeletonRows label="Loading queries" rows={5} />}
      {list.isError && <LoadFailed what="The queries could not be loaded." onRetry={() => void list.refetch()} />}
      {list.data && items.length === 0 &&
        (filtered ? (
          <EmptyState icon={<Filter aria-hidden="true" />} title="No queries match these filters" action={<Button variant="secondary" onClick={() => setParams(new URLSearchParams())}>Clear filters</Button>} />
        ) : (
          <EmptyState icon={<Database aria-hidden="true" />} title="No queries yet" help="They appear once a drop that reads a source is deployed." />
        ))}
      {items.length > 0 && (
        <div className={fold.wrap}>
          <table aria-label="Queries" className={cn(fold.table, 'min-w-4xl')}>
            <thead className={fold.thead}>
              <tr>
                <th scope="col" className="w-10 py-2 pr-0 pl-3">
                  <Checkbox label="Select all shown" hideLabel checked={sel.all} onCheckedChange={(on) => sel.setAll(on === true)} />
                </th>
                <th scope="col" className={th}>Query</th>
                {!fixed && <th scope="col" className={th}>Source</th>}
                <th scope="col" className={th}>State</th>
                <th scope="col" className={th}>Runs under</th>
                <th scope="col" className={`${th} text-right`}>Runs, 7 d</th>
                <th scope="col" className={`${th} text-right`}>Errors, 7 d</th>
                <th scope="col" className={th}>Last run</th>
                <th scope="col" className={th}>
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody className={fold.tbody}>
              {items.map((q) => {
                const st = q.stats7d
                const k = queryKey(q)
                const why = q.state === 'blocked' || q.state === 'denied' ? q.reason : ''
                const kind = kindOf(q)
                const role = q.boundTo.some((r) => r.kind === 'role')
                const access = q.tool ? runsWith(sources.data?.find((s) => s.id === q.source.id)) : null
                const under = q.docs ? 'Runs for whoever may open the drop' : access ? `Runs with ${access.sentence}` : role ? "Runs with the role's full access" : `Runs under ${bindingSentence(q.boundTo)}`
                return (
                  <tr key={k} data-selected={sel.has(k) || undefined} className={cn(fold.row, fold.selectable, 'data-[selected]:bg-accent-soft')}>
                    <td className={cn('py-1.5 pr-0 pl-3', fold.select)}>
                      <Checkbox label={`Select ${q.name} on ${q.drop.slug}`} hideLabel checked={sel.has(k)} onClick={(e) => sel.toggle(k, !sel.has(k), e.shiftKey)} className="relative z-10" />
                    </td>
                    <td className={cn('max-w-[320px] px-3 py-1.5 @max-[720px]:order-first @max-[720px]:max-w-none', fold.main)}>
                      <span className="flex items-center gap-1">
                        <button type="button" data-query={k} onKeyDown={rowKeys('data-query')} onClick={() => setFilter('open', k)} className="truncate font-mono text-label font-medium outline-none after:absolute after:inset-0 after:content-[''] focus-visible:after:outline-2 focus-visible:after:-outline-offset-2 focus-visible:after:outline-focus">
                          {q.name}
                        </button>
                        {q.note && <NoteMark name={`${q.name} on ${q.drop.slug}`} note={q.note} onOpen={() => setParams(new URLSearchParams({ ...Object.fromEntries(params), open: k, focus: 'note' }))} />}
                      </span>
                      <span className="block truncate text-xs text-text-muted">
                        on <span className="font-mono">{q.drop.slug}</span>
                        {q.tool && (
                          <>
                            , calls <span className="font-mono">{q.tool}</span>
                          </>
                        )}
                      </span>
                      {why && <span className="block truncate text-xs text-text-muted">{why}</span>}
                    </td>
                    {!fixed && (
                      <td className={cn('px-3 py-1.5', fold.meta)}>
                        <span className="flex items-center gap-2">
                          <KindTile kind={kind} />
                          <span className="min-w-0">
                            {/* The built-in source has no name anyone chose: a query on it names the collection it reads. */}
                            <span className="block truncate font-mono text-label">{q.docs ? q.docs.collection : q.source.name}</span>
                            <span className="block text-xs text-text-muted @max-[720px]:inline">{kindWord(kind)}</span>
                          </span>
                        </span>
                      </td>
                    )}
                    <td className={cn('px-3 py-1.5', fold.end)}>
                      <StateChip state={q.state} row />
                    </td>
                    <td className={cn('max-w-[180px] px-3 py-1.5 text-label', fold.hide)}>
                      <span className="sr-only">{under}</span>
                      {q.docs ? (
                        <span aria-hidden="true" title={under}>
                          <span className="block truncate">Whoever opens the drop</span>
                        </span>
                      ) : access ? (
                        <span aria-hidden="true" title={under}>
                          <span className="block truncate">{access.who}</span>
                          <span className="block text-xs text-text-muted">{access.how}</span>
                        </span>
                      ) : (
                        <span aria-hidden="true" className="flex items-center gap-1 truncate" title={under}>
                          {q.boundTo.length === 1 && <KindIcon kind={q.boundTo[0].kind} />}
                          <span className="truncate">{bindingCell(q.boundTo)}</span>
                        </span>
                      )}
                    </td>
                    <td className={cn(num, fold.meta)}>
                      {st.runs}
                      <span className={fold.onPhone}> {st.runs === 1 ? 'run' : 'runs'}, 7 d</span>
                    </td>
                    <td className={cn(num, st.errors > 0 ? cn(fold.meta, 'text-danger @max-[720px]:text-danger') : fold.hide)}>
                      {st.errors}
                      <span className={fold.onPhone}> {st.errors === 1 ? 'error' : 'errors'}</span>
                    </td>
                    <td className={cn('px-3 py-1.5 text-label whitespace-nowrap text-text-muted', fold.meta)}>{st.lastRunAt ? <span title={st.lastRunAt}>{relative(new Date(), new Date(st.lastRunAt))}</span> : <span className="text-faint">Never</span>}</td>
                    <td className={cn('relative z-10 px-3 py-1.5 whitespace-nowrap', q.state === 'pending' ? cn(fold.meta, '@max-[720px]:mt-2 @max-[720px]:basis-full') : fold.hide)}>
                      {q.state === 'pending' && (
                        <span className="flex gap-1.5">
                          <Button size="sm" aria-label={`Approve ${q.name} on ${q.drop.slug}`} disabled={decide.isPending} onClick={() => void approve(q)}>
                            Approve
                          </Button>
                          <Button size="sm" variant="secondary" aria-label={`Deny ${q.name} on ${q.drop.slug}…`} onClick={() => setParams(new URLSearchParams({ ...Object.fromEntries(params), open: k, focus: 'deny' }))}>
                            Deny…
                          </Button>
                        </span>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <SelectionBar count={sel.count} noun="query" plural="queries" onClear={sel.clear}>
        {toApprove.length > 0 && (
          <button type="button" className={barAction} disabled={bulk.decide.isPending} onClick={() => decideMany(toApprove, true)}>
            <Check aria-hidden="true" />
            Approve
          </button>
        )}
        {toDeny.length > 0 && (
          <button
            type="button"
            className={barAction}
            disabled={bulk.decide.isPending}
            onClick={() => {
              // Approve shares this mutation and leaves its refusal on it, in the notice; the question opens clean.
              bulk.decide.reset()
              setDenyingMany(toDeny)
            }}
          >
            <CircleX aria-hidden="true" />
            Deny…
          </button>
        )}
      </SelectionBar>
      {denyingMany && (
        <DenyMany
          queries={denyingMany}
          pending={bulk.decide.isPending}
          error={bulk.decide.error}
          onCancel={() => {
            bulk.decide.reset()
            setDenyingMany(null)
          }}
          onConfirm={(reason) => decideMany(denyingMany, false, reason)}
        />
      )}
      {list.hasNextPage && (
        <Button variant="secondary" loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
          Load more
        </Button>
      )}
      {open && (
        <QueryOverlay
          key={openKey}
          query={open}
          sources={sources.data ?? []}
          items={items}
          focus={params.get('focus') as 'note' | 'deny' | null}
          onOpen={(q) => setFilter('open', queryKey(q))}
          onDecided={(q, state, reason) => setDecided((d) => ({ ...d, [queryKey(q)]: { state, reason, decidedBy: me.data?.email, decidedAt: new Date().toISOString() } }))}
          returnFocus={() => document.querySelector<HTMLElement>(`[data-query="${CSS.escape(openKey ?? '')}"]`)}
          onClose={() => {
            const p = new URLSearchParams(params)
            p.delete('open')
            p.delete('focus')
            setParams(p)
          }}
        />
      )}
    </div>
  )
}

/** KindIcon is a registered kind's icon beside a binding, nothing for a person or the role. */
function KindIcon({ kind }: { kind: string }) {
  const Icon = grantKindUI(kind).icon
  return Icon ? <Icon className="size-3.5 shrink-0" aria-hidden="true" /> : null
}

/**
 * DenyMany denies the selected queries that are not denied yet, with one optional reason, which the
 * drops' owners and editors see. One request per query, in order, stopping at a refusal.
 */
function DenyMany({ queries, pending, error, onCancel, onConfirm }: { queries: QueryApproval[]; pending: boolean; error: Error | null; onCancel: () => void; onConfirm: (reason: string) => void }) {
  const [reason, setReason] = useState('')
  const reasonId = useId()
  const over = [...reason.trim()].length > 500
  const n = plural(queries.length, 'query', 'queries')
  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) onCancel()
      }}
      icon={<CircleX aria-hidden="true" />}
      title={`Deny ${n}`}
      description="A denied query stops serving its drop. The drops' owners and editors are told, with the reason."
      footer={
        <>
          <Button variant="secondary" onClick={onCancel}>
            Cancel
          </Button>
          <Button variant="danger" loading={pending} disabled={over} onClick={() => onConfirm(reason.trim())}>
            Deny {n}
          </Button>
        </>
      }
    >
      <ul aria-label="Queries to deny" className="max-h-40 overflow-auto font-mono text-label">
        {queries.map((q) => (
          <li key={queryKey(q)}>
            {q.name} <span className="text-text-muted">on {q.drop.slug}</span>
          </li>
        ))}
      </ul>
      <div className="grid gap-1.5">
        <label htmlFor={reasonId} className="text-label font-medium">
          Reason
          <Opt />
        </label>
        <Textarea id={reasonId} rows={3} className="w-full" value={reason} invalid={over} onChange={(e) => setReason(e.target.value)} />
        {over && <p className="text-xs text-danger">Use 500 characters or fewer.</p>}
      </div>
      {error && (
        <p role="alert" className="text-label text-danger">
          {stoppedSentence(error, queries.length, (d, t) => (d ? `Denied ${d} of ${plural(t, 'query', 'queries')}.` : 'Nothing was denied.'))}
        </p>
      )}
    </Dialog>
  )
}
