import { useQuery } from '@tanstack/react-query'
import { ArrowUpRight, ChevronDown, ChevronUp, Database, FileCode, Files, Server } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { ApiError, detailOf, problemOf } from '../../api/client'
import { useMemberSources } from '../../api/connections'
import type { useDropQueries } from '../../api/connectors'
import type { Drop, DropQuery, QueryStateName } from '../../api/types'
import { bindingCell, driverName, plural } from '../../lib/connectors'
import { relative } from '../../lib/expiry'
import Badge from '../ui/Badge'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import { docsSourceName, docsText, queryBlock } from './queryBlock'

const enc = encodeURIComponent

/** The API's four states in the words and tones the Data section uses: blocked and denied are red. */
const stateLook: Record<QueryStateName, { word: string; tone: 'success' | 'warning' | 'danger'; dot: string }> = {
  approved: { word: 'Running', tone: 'success', dot: 'bg-success' },
  pending: { word: 'Waiting', tone: 'warning', dot: 'bg-warning' },
  denied: { word: 'Denied', tone: 'danger', dot: 'bg-danger' },
  blocked: { word: 'Blocked', tone: 'danger', dot: 'bg-danger' },
}

/** worstState is the state a source's header shows: its worst query's. */
function worstState(qs: DropQuery[]): QueryStateName {
  for (const s of ['blocked', 'denied', 'pending'] as const) if (qs.some((q) => q.state === s)) return s
  return 'approved'
}

/**
 * useQueriesFile is the version's _dropshelf/queries.yaml, read once and only when a query is first
 * shown. The endpoint answers the file as a download, so it is read as text rather than through api().
 */
function useQueriesFile(slug: string, deployId: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: ['queriesFile', slug, deployId],
    enabled: enabled && !!deployId,
    retry: false,
    staleTime: Infinity,
    queryFn: async ({ signal }) => {
      const res = await fetch(`/api/v1/drops/${enc(slug)}/deploys/${enc(deployId ?? '')}/files/_dropshelf/queries.yaml`, { credentials: 'same-origin', signal })
      if (!res.ok) throw new ApiError(await problemOf(res))
      return res.text()
    },
  })
}

/** whoRuns is whose access or which grant a query runs under, for its tooltip. */
function whoRuns(q: DropQuery): string {
  if (q.docs) return 'reads this drop’s documents'
  if (q.tool) return `calls ${q.tool}`
  return `runs under ${bindingCell(q.boundTo)}`
}

/**
 * QueryList is some of a drop's queries as chips with a state dot, each of which shows or hides
 * that query's own block of the version's queries.yaml. A query listed for agents is tagged Listed,
 * and its chip leads to its entry under Ask your drop, which is where it opens. A blocked or denied query's reason follows in red. A notification's query
 * (#query-name) is ringed and comes into view. Connected sources draws one per source, and Saved
 * data one per collection. Whoever draws several holds which query is shown, so one is open at a
 * time across them.
 */
export function QueryList({ drop, queries, wanted, label, shown, onShown, onListed }: { drop: Drop; queries: DropQuery[]; wanted?: string; label: string; shown: string | null; onShown: (name: string | null) => void; onListed: (name: string) => void }) {
  const open = queries.find((q) => q.name === shown)
  const file = useQueriesFile(drop.slug, drop.currentDeploy?.id, open !== undefined)
  const ringRef = useRef<HTMLButtonElement>(null)
  const ringed = queries.some((q) => q.name === wanted && !q.listing)
  // The ringed query comes into view once it is drawn, as a comment a notification opened does.
  useEffect(() => {
    if (!ringed || !ringRef.current) return
    ringRef.current.scrollIntoView?.({ block: 'center' })
    ringRef.current.focus({ preventScroll: true })
  }, [ringed, wanted])
  const broken = queries.filter((q) => q.state === 'blocked' || q.state === 'denied')
  const version = drop.currentDeploy?.version
  return (
    <>
      <ul aria-label={label} className="flex flex-wrap gap-1">
        {queries.map((q) => {
          // A listed query is opened under Ask your drop, where everything agents can ask is. Here
          // it is tagged, and its chip leads there.
          const listed = !!q.listing
          const ring = q.name === wanted && !listed
          const look = stateLook[q.state]
          const expanded = shown === q.name
          const Chevron = expanded ? ChevronUp : ChevronDown
          const runs = q.runs7d.runs ? `${plural(q.runs7d.runs, 'run')} in 7 days${q.runs7d.errors ? `, ${q.runs7d.errors} failed` : ''}` : 'no runs in 7 days'
          return (
            <li key={q.name}>
              <button
                ref={ring ? ringRef : undefined}
                type="button"
                id={listed ? undefined : `query-${q.name}`}
                data-ringed={ring || undefined}
                aria-expanded={listed ? undefined : expanded}
                aria-controls={expanded && !listed ? `query-yaml-${q.name}` : undefined}
                title={`${look.word} · ${whoRuns(q)} · ${runs}${q.tool ? ` · tool ${q.tool}` : ''}. ${listed ? 'Show it under Ask your drop' : `${expanded ? 'Hide' : 'Show'} the query`}`}
                onClick={() => (listed ? onListed(q.name) : onShown(expanded ? null : q.name))}
                className={cn(
                  'inline-flex h-6 cursor-pointer items-center gap-1.5 overflow-hidden rounded-sm bg-sunken px-2 font-mono text-xs font-medium text-text transition-colors duration-[120ms] hover:bg-press focus-ring aria-expanded:bg-press',
                  listed && 'gap-2 pr-0',
                  ring && 'outline-2 -outline-offset-2 outline-focus',
                )}
              >
                <span aria-hidden="true" className={cn('size-1.5 shrink-0 rounded-full', look.dot)} />
                {q.name}
                <span className="sr-only">{`, ${look.word}${q.listing ? ', ' : ''}`}</span>
                {/* A split chip: the second part, past a hairline, says the query opens elsewhere. */}
                {q.listing && (
                  <span className={cn('inline-flex h-full items-center gap-[3px] pr-1.5 pl-[7px] font-sans text-[11px] font-medium shadow-[inset_1px_0_0_var(--line-strong)]', q.listing.denied ? 'text-danger' : 'text-text-muted')}>
                    {q.listing.denied ? 'Listing stopped' : 'Listed'}
                    <ArrowUpRight aria-hidden="true" className="size-[11px]" />
                  </span>
                )}
                {!listed && <Chevron aria-hidden="true" className="size-3 text-faint" />}
              </button>
            </li>
          )
        })}
      </ul>
      {open && <QueryBlock q={open} file={file} version={version} />}
      {broken.map((q) => (
        <p key={q.name} className="text-xs text-danger">
          <span className="font-mono">{q.name}</span>: {q.reason || (q.state === 'denied' ? 'denied by an admin, with no reason given' : 'blocked')}
        </p>
      ))}
    </>
  )
}

/**
 * QuerySources is the body of the Connected sources row (design explorations/data-section-explorations.html,
 * Connected sources 4): the queries the live version runs on sources outside the drop, grouped by
 * source. Each source is a header with its kind's icon, its name, its driver and its worst state,
 * and its queries as a QueryList. A query on the drop's own saved data is not here: it sits with
 * the collection it reads, under Saved data.
 */
export default function QuerySources({ drop, queries, list, wanted, wantedGone, onListed }: { drop: Drop; queries: ReturnType<typeof useDropQueries>; list: DropQuery[]; wanted?: string; wantedGone?: boolean; onListed: (name: string) => void }) {
  const sources = useMemberSources(true)
  const [shown, setShown] = useState<string | null>(null)
  if (queries.isPending) {
    return (
      <>
        <p role="status" className="sr-only">
          Loading queries
        </p>
        <div aria-hidden="true" className="h-12 rounded-md bg-sunken" />
      </>
    )
  }
  if (queries.isError) {
    return (
      <div className="grid justify-items-start gap-2">
        <p className="text-label text-danger">The queries could not be loaded.</p>
        <Button size="sm" variant="secondary" onClick={() => void queries.refetch()}>
          Try again
        </Button>
      </div>
    )
  }
  const names = [...new Set(list.map((q) => q.source))]
  // 16px between sources, so each one's chips read as its own and not the next one's.
  return (
    <div className="grid gap-4">
      {wantedGone && <p className="text-label text-text-muted">That query is no longer in the published version.</p>}
      {names.map((name) => {
        const qs = list.filter((q) => q.source === name)
        const src = sources.data?.find((s) => s.name === name)
        // A query on the drop's own saved data is drawn here only where the instance shows no
        // Saved data to put it under. Its source's name says nothing, so its title is in words.
        const own = qs.some((q) => !!q.docs)
        const title = own ? docsSourceName : name
        const mcp = !own && (src ? src.kind === 'mcp' : qs.some((q) => !!q.tool))
        const worst = stateLook[worstState(qs)]
        return (
          <section key={name} aria-label={title} className="grid gap-1.5">
            <div className="flex items-center gap-2 pt-0.5">
              <span aria-hidden="true" className="grid size-[22px] shrink-0 place-items-center rounded-sm bg-sunken text-text-muted shadow-[inset_0_0_0_1px_var(--line)]">
                {own ? <Files className="size-[13px]" /> : mcp ? <Server className="size-[13px]" /> : <Database className="size-[13px]" />}
              </span>
              <b className="min-w-0 truncate text-label font-medium">{title}</b>
              {/* The icon's word for a screen reader, unless the driver or the title already says it. */}
              {!own && !(mcp && src) && <span className="sr-only">{mcp ? 'MCP server' : 'Database'}</span>}
              {src && !own && <span className="shrink-0 font-mono text-xs whitespace-nowrap text-text-muted">{driverName(src.driver)}</span>}
              <Badge tone={worst.tone} className="ml-auto">
                {worst.word}
              </Badge>
            </div>
            <div className="grid gap-1.5 pl-[30px]">
              <QueryList drop={drop} queries={qs} wanted={wanted} label={`Queries on ${own ? 'this drop’s documents' : name}`} shown={shown} onShown={setShown} onListed={onListed} />
            </div>
          </section>
        )
      })}
    </div>
  )
}

/** QueryBlock is one query opened where its data is: its block of the version's queries.yaml, with what it reads in words when that is the drop's own data. */
function QueryBlock({ q, file, version }: { q: DropQuery; file: ReturnType<typeof useQueriesFile>; version?: number }) {
  return (
    <div id={`query-yaml-${q.name}`} role="region" aria-label={`The query ${q.name}`} className="mt-0.5 mb-1 grid gap-1.5 rounded-md bg-sunken px-2.5 pt-2 pb-2.5 shadow-[inset_0_0_0_1px_var(--line)]">
      <FileLine version={version} />
      {q.docs && <p className="text-xs break-words whitespace-pre-wrap text-text">{docsText(q.docs)}</p>}
      <YamlBody file={file} name={q.name} />
    </div>
  )
}

function FileLine({ version }: { version?: number }) {
  return (
    <span className="flex items-center gap-1.5">
      <FileCode aria-hidden="true" className="size-[13px] text-faint" />
      <span className="font-mono text-xs font-medium">_dropshelf/queries.yaml</span>
      {version !== undefined && <span className="ml-auto font-mono text-xs text-text-muted">v{version}</span>}
    </span>
  )
}

/**
 * Inspector is a listed query opened under Ask your drop: its status, then what is known of it as
 * labelled values, then its block of the version's queries.yaml, wrapped so a long line is read
 * without scrolling sideways. A stopped listing leads with the admin's reason. The asks are on the
 * entry's own line, so they are not said again here.
 */
function Inspector({ q, file, version }: { q: DropQuery; file: ReturnType<typeof useQueriesFile>; version?: number }) {
  const stopped = q.listing?.denied
  const r = q.runs7d
  return (
    <div id={`query-yaml-${q.name}`} role="region" aria-label={`The query ${q.name}`} className="mb-1.5 grid gap-2.5 rounded-b-md bg-sunken p-2.5 shadow-[inset_0_0_0_1px_var(--line)]">
      <Badge tone={stopped ? 'danger' : 'ai'} className="justify-self-start">
        {stopped ? 'Stopped by an admin' : 'Listed for agents'}
      </Badge>
      <dl className="m-0 grid grid-cols-[92px_minmax(0,1fr)] gap-x-2 gap-y-1 text-xs [&_dd]:m-0 [&_dd]:min-w-0 [&_dd]:break-words [&_dt]:text-faint">
        {stopped && (
          <>
            <dt>Reason</dt>
            <dd>{q.listing?.deniedReason || 'None given'}</dd>
            <dt>On the page</dt>
            <dd>Still runs</dd>
          </>
        )}
        {q.docs && (
          <>
            <dt>Reads</dt>
            <dd>{docsText(q.docs)}</dd>
          </>
        )}
        {q.tool && (
          <>
            <dt>Tool</dt>
            <dd className="font-mono">{q.tool}</dd>
          </>
        )}
        <dt>Runs in 7 days</dt>
        <dd className="font-mono tabular-nums">{`${r.runs}, ${r.errors} failed`}</dd>
        {r.asksStopped > 0 && (
          <>
            <dt>Asks stopped</dt>
            <dd>
              <span className="font-mono tabular-nums">{r.asksStopped}</span> with no connection
            </dd>
          </>
        )}
        {r.lastRunAt && (
          <>
            <dt>Last run</dt>
            <dd title={r.lastRunAt}>{relative(new Date(), new Date(r.lastRunAt))}</dd>
          </>
        )}
        {q.cache && (
          <>
            <dt>Cache</dt>
            <dd className="font-mono">{q.cache}</dd>
          </>
        )}
      </dl>
      <div className="grid gap-1.5">
        <FileLine version={version} />
        <YamlBody file={file} name={q.name} wrap />
      </div>
    </div>
  )
}

/**
 * AskQueries is the body of the Ask your drop row, in the shapes of its neighbours: every query the
 * live version offers to members' agents, grouped under where its data is (a collection of the
 * drop's saved data, or an outside source with its driver), with one column of how often each was
 * asked in seven days. One whose listing an admin stopped says so, with the reason under it. An
 * entry opens to an Inspector, one at a time. A notification's query (#query-name) is opened,
 * ringed and brought into view.
 */
export function AskQueries({ drop, list, own, wanted }: { drop: Drop; list: DropQuery[]; own: DropQuery[]; wanted?: string }) {
  const sources = useMemberSources(true)
  const [shown, setShown] = useState<string | null>(list.some((q) => q.name === wanted) ? (wanted ?? null) : null)
  const file = useQueriesFile(drop.slug, drop.currentDeploy?.id, shown !== null)
  const ringRef = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (!ringRef.current) return
    ringRef.current.scrollIntoView?.({ block: 'center' })
    ringRef.current.focus({ preventScroll: true })
  }, [wanted])
  const saved = (q: DropQuery) => own.includes(q) && !!q.docs
  const groupOf = (q: DropQuery) => (saved(q) ? `saved:${q.docs?.collection}` : `source:${q.source}`)
  const groups = [...new Set(list.map(groupOf))]
  return (
    <div className="grid gap-1.5">
      <div aria-hidden="true" className="flex justify-between pr-[30px] text-[11px] font-medium text-faint">
        <span>Query</span>
        <span>Asks, 7 d</span>
      </div>
      {groups.map((g) => {
        const qs = list.filter((q) => groupOf(q) === g)
        const first = qs[0]
        const isSaved = saved(first)
        const src = sources.data?.find((s) => s.name === first.source)
        const docsSource = !isSaved && !!first.docs
        const mcp = !isSaved && !docsSource && (src ? src.kind === 'mcp' : !!first.tool)
        const title = isSaved ? (first.docs?.collection ?? '') : docsSource ? docsSourceName : first.source
        const kind = isSaved ? 'Saved data' : docsSource ? '' : src ? driverName(src.driver) : mcp ? 'MCP server' : 'Database'
        return (
          <section key={g} aria-label={title}>
            <div className="flex items-center gap-2 pt-0.5 pb-1">
              <span aria-hidden="true" className="grid size-[22px] shrink-0 place-items-center rounded-sm bg-sunken text-text-muted shadow-[inset_0_0_0_1px_var(--line)]">
                {isSaved || docsSource ? <Files className="size-[13px]" /> : mcp ? <Server className="size-[13px]" /> : <Database className="size-[13px]" />}
              </span>
              <b className="min-w-0 truncate text-xs font-medium">{title}</b>
              {kind && <span className="shrink-0 text-[11px] whitespace-nowrap text-text-muted">{kind}</span>}
            </div>
            <ul aria-label={`Queries agents can ask on ${title}`}>
              {qs.map((q) => {
                const stopped = q.listing?.denied
                const ring = q.name === wanted
                const expanded = shown === q.name
                const Chevron = expanded ? ChevronUp : ChevronDown
                return (
                  <li key={q.name} aria-label={q.name}>
                    <button
                      ref={ring ? ringRef : undefined}
                      type="button"
                      id={`query-${q.name}`}
                      data-ringed={ring || undefined}
                      aria-expanded={expanded}
                      aria-controls={expanded ? `query-yaml-${q.name}` : undefined}
                      onClick={() => setShown(expanded ? null : q.name)}
                      className={cn(
                        'grid min-h-[30px] w-full cursor-pointer grid-cols-[minmax(0,1fr)_auto_12px] items-center gap-2.5 rounded-sm pr-2 pl-[30px] text-left transition-colors duration-[120ms] hover:bg-hover focus-ring',
                        expanded && 'rounded-b-none bg-press hover:bg-press',
                        ring && 'outline-2 -outline-offset-2 outline-focus',
                      )}
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <span title={q.name} className="min-w-0 truncate font-mono text-[12.5px] font-medium text-text">
                          {q.name}
                        </span>
                        {stopped && <span className="inline-flex shrink-0 items-center gap-[5px] text-[11px] font-medium whitespace-nowrap text-danger before:size-1.5 before:rounded-full before:bg-current before:content-['']">Stopped</span>}
                      </span>
                      <span title={`${plural(q.runs7d.asks, 'ask')} by agents in 7 days`} className={cn('min-w-[3ch] text-right font-mono text-xs tabular-nums', stopped ? 'text-text-muted' : 'font-semibold text-text')}>
                        {q.runs7d.asks}
                        <span className="sr-only">{` ${q.runs7d.asks === 1 ? 'ask' : 'asks'} in 7 days`}</span>
                      </span>
                      <Chevron aria-hidden="true" className="size-3 text-faint" />
                    </button>
                    {stopped && q.listing?.deniedReason && !expanded && <p className="pr-2 pb-1 pl-[30px] text-xs text-text-muted">{q.listing.deniedReason}</p>}
                    {expanded && <Inspector q={q} file={file} version={drop.currentDeploy?.version} />}
                  </li>
                )
              })}
            </ul>
          </section>
        )
      })}
    </div>
  )
}

function YamlBody({ file, name, wrap }: { file: ReturnType<typeof useQueriesFile>; name: string; wrap?: boolean }) {
  if (file.isPending) return <p role="status" className="text-xs text-text-muted">Loading the query</p>
  if (file.isError) return <p role="alert" className="text-xs text-danger">The query file could not be loaded. {detailOf(file.error)}</p>
  const block = queryBlock(file.data, name)
  if (block === undefined) return <p className="text-xs text-text-muted">This query was not found in the version's file.</p>
  return <pre className={cn('m-0 font-mono text-xs/[18px] text-text', wrap ? 'break-words whitespace-pre-wrap' : 'overflow-x-auto whitespace-pre')}>{block}</pre>
}
