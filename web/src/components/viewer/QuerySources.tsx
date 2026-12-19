import { useQuery } from '@tanstack/react-query'
import { ChevronDown, ChevronUp, Database, FileCode, Files, Server } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { ApiError, detailOf, problemOf } from '../../api/client'
import { useMemberSources } from '../../api/connections'
import type { useDropQueries } from '../../api/connectors'
import type { Drop, DropQuery, QueryStateName } from '../../api/types'
import { bindingCell, driverName, plural } from '../../lib/connectors'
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

/** asksIn7d is how often members' agents asked a listed query, and how many asks found no connection to run on. */
function asksIn7d(q: DropQuery): string {
  const stopped = q.runs7d.asksStopped ? `, ${q.runs7d.asksStopped} stopped with no connection` : ''
  return `${plural(q.runs7d.asks, 'ask')} in 7 days${stopped}`
}

/** whoRuns is whose access or which grant a query runs under, for its tooltip. */
function whoRuns(q: DropQuery): string {
  if (q.docs) return 'reads this drop’s documents'
  if (q.tool) return `calls ${q.tool}`
  return `runs under ${bindingCell(q.boundTo)}`
}

/**
 * QuerySources is the body of the Connected sources row (design explorations/data-section-explorations.html,
 * Connected sources 4): the live version's queries grouped by source. Each source is a header with
 * its kind's icon, its name, its driver and its worst state; its queries are chips with a state dot,
 * each of which shows or hides that query's own block of the version's queries.yaml. A blocked or
 * denied query's reason follows in red. A notification's query (#query-name) is ringed.
 */
export default function QuerySources({ drop, queries, wanted }: { drop: Drop; queries: ReturnType<typeof useDropQueries>; wanted?: string }) {
  const sources = useMemberSources(true)
  const [shown, setShown] = useState<string | null>(null)
  const file = useQueriesFile(drop.slug, drop.currentDeploy?.id, shown !== null)
  const ringRef = useRef<HTMLButtonElement>(null)
  // The ringed query comes into view once the list has loaded, as a comment a notification opened does.
  useEffect(() => {
    if (!queries.data || !ringRef.current) return
    ringRef.current.scrollIntoView?.({ block: 'center' })
    ringRef.current.focus({ preventScroll: true })
  }, [queries.data, wanted])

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
  const list = queries.data
  const names = [...new Set(list.map((q) => q.source))]
  const broken = list.filter((q) => q.state === 'blocked' || q.state === 'denied')
  const version = drop.currentDeploy?.version
  // 16px between sources, so each one's chips read as its own and not the next one's.
  return (
    <div className="grid gap-4">
      {wanted && !list.some((q) => q.name === wanted) && <p className="text-label text-text-muted">That query is no longer in the published version.</p>}
      {names.map((name) => {
        const qs = list.filter((q) => q.source === name)
        const src = sources.data?.find((s) => s.name === name)
        // The built-in source is the drop itself: it has no driver, and its name says nothing.
        const own = qs.some((q) => !!q.docs)
        const title = own ? docsSourceName : name
        const mcp = !own && (src ? src.kind === 'mcp' : qs.some((q) => !!q.tool))
        const worst = stateLook[worstState(qs)]
        const open = qs.find((q) => q.name === shown)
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
            <ul aria-label={`Queries on ${own ? 'this drop’s documents' : name}`} className="flex flex-wrap gap-1 pl-[30px]">
              {qs.map((q) => {
                const ringed = q.name === wanted
                const look = stateLook[q.state]
                const expanded = shown === q.name
                const Chevron = expanded ? ChevronUp : ChevronDown
                const runs = q.runs7d.runs ? `${plural(q.runs7d.runs, 'run')} in 7 days${q.runs7d.errors ? `, ${q.runs7d.errors} failed` : ''}` : 'no runs in 7 days'
                return (
                  <li key={q.name}>
                    <button
                      ref={ringed ? ringRef : undefined}
                      type="button"
                      id={`query-${q.name}`}
                      data-ringed={ringed || undefined}
                      aria-expanded={expanded}
                      aria-controls={expanded ? `query-yaml-${q.name}` : undefined}
                      title={`${look.word} · ${whoRuns(q)} · ${runs}${q.tool ? ` · tool ${q.tool}` : ''}. ${expanded ? 'Hide' : 'Show'} the query`}
                      onClick={() => setShown(expanded ? null : q.name)}
                      className={cn(
                        'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-sm bg-sunken px-2 font-mono text-xs font-medium text-text transition-colors duration-[120ms] hover:bg-press focus-ring aria-expanded:bg-press',
                        ringed && 'outline-2 -outline-offset-2 outline-focus',
                      )}
                    >
                      <span aria-hidden="true" className={cn('size-1.5 shrink-0 rounded-full', look.dot)} />
                      {q.name}
                      <span className="sr-only">{`, ${look.word}`}</span>
                      <Chevron aria-hidden="true" className="size-3 text-faint" />
                    </button>
                  </li>
                )
              })}
            </ul>
            {open && (
              <div id={`query-yaml-${open.name}`} role="region" aria-label={`The query ${open.name}`} className="mt-0.5 mb-1 grid gap-1.5 rounded-md bg-sunken px-2.5 pt-2 pb-2.5 shadow-[inset_0_0_0_1px_var(--line)]">
                <span className="flex items-center gap-1.5">
                  <FileCode aria-hidden="true" className="size-[13px] text-faint" />
                  <span className="font-mono text-xs font-medium">_dropshelf/queries.yaml</span>
                  {version !== undefined && <span className="ml-auto font-mono text-xs text-text-muted">v{version}</span>}
                </span>
                {open.docs && <p className="text-xs break-words whitespace-pre-wrap text-text">{docsText(open.docs)}</p>}
                <YamlBody file={file} name={open.name} />
                {open.listing && (
                  <p className="text-xs text-text-muted">
                    {open.listing.denied
                      ? `An admin stopped this listing${open.listing.deniedReason ? `: ${open.listing.deniedReason}` : '.'} The page still runs the query. ${asksIn7d(open)}.`
                      : `Listed for agents: ${asksIn7d(open)}.`}
                  </p>
                )}
              </div>
            )}
          </section>
        )
      })}
      {broken.map((q) => (
        <p key={q.name} className="text-xs text-danger">
          <span className="font-mono">{q.name}</span>: {q.reason || (q.state === 'denied' ? 'denied by an admin, with no reason given' : 'blocked')}
        </p>
      ))}
    </div>
  )
}

function YamlBody({ file, name }: { file: ReturnType<typeof useQueriesFile>; name: string }) {
  if (file.isPending) return <p role="status" className="text-xs text-text-muted">Loading the query</p>
  if (file.isError) return <p role="alert" className="text-xs text-danger">The query file could not be loaded. {detailOf(file.error)}</p>
  const block = queryBlock(file.data, name)
  if (block === undefined) return <p className="text-xs text-text-muted">This query was not found in the version's file.</p>
  return <pre className="m-0 overflow-x-auto font-mono text-xs/[18px] whitespace-pre text-text">{block}</pre>
}
