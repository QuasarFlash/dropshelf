import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from './client'
import { BatchStopped, inOrder } from './queries'
import type { CatalogRelation, ConnectorSource, ConnectorSourceInput, ConnectorTest, DropQuery, Impact, Page, QueryApproval, QueryFilters, SourceSaved } from './types'

const enc = encodeURIComponent

/**
 * The connector reads share the 'admin' prefix with the rest of the admin panel, and 'connectors'
 * under it, so a grant save, which changes the sources' counts, the grants and the queries' states
 * at once, can refresh the whole page with one key.
 */
export const connectorKeys = {
  all: ['admin', 'connectors'] as const,
  sources: ['admin', 'connectors', 'sources'] as const,
  source: (id: string) => ['admin', 'connectors', 'source', id] as const,
  catalog: (id: string) => ['admin', 'connectors', 'catalog', id] as const,
  queries: (f: QueryFilters) => ['admin', 'connectors', 'queries', f] as const,
  dropQueries: (slug: string) => ['dropQueries', slug] as const,
}

/** useSources is every source with its usage. retry is off: the page shows a failure with Try again. */
export function useSources(enabled = true, withBuiltIn = false) {
  return useQuery({
    queryKey: connectorKeys.sources,
    enabled,
    retry: false,
    queryFn: () => api<{ sources: ConnectorSource[] }>('/api/v1/admin/connectors').then((r) => r.sources),
    // The built-in source, which reads each drop's own documents, is nothing an admin sets up: the
    // lists that manage sources leave it out. The Queries list asks for it, to filter by it.
    select: withBuiltIn ? undefined : managed,
  })
}

const managed = (sources: ConnectorSource[]) => sources.filter((s) => !s.builtIn)

/** useCatalog is what a source's role can read, for a grant's scope tree. */
export function useCatalog(id: string | undefined) {
  return useQuery({
    queryKey: connectorKeys.catalog(id ?? ''),
    enabled: !!id,
    retry: false,
    queryFn: () => api<{ relations: CatalogRelation[] }>(`/api/v1/admin/connectors/${enc(id ?? '')}/catalog`).then((r) => r.relations),
  })
}

/** useCreateSource adds a source. */
export function useCreateSource() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: ConnectorSourceInput) => api<ConnectorSource>('/api/v1/admin/connectors', { method: 'POST', body }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/**
 * useUpdateSource changes a source: its connection and limits from the source's page, or its whole
 * grant list (with grantsVersion, and moves) from the grant overlay. The answer carries the impact of
 * a grant change. Every connector read is refreshed after it, since a grant save re-checks queries.
 */
export function useUpdateSource() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, body }: { id: string; body: ConnectorSourceInput }) => api<SourceSaved>(`/api/v1/admin/connectors/${enc(id)}`, { method: 'PATCH', body }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/** grantsDryRun asks what saving grants would do, and saves nothing. */
export function grantsDryRun(id: string, body: Pick<ConnectorSourceInput, 'grants'>, signal?: AbortSignal) {
  return api<{ impact: Impact }>(`/api/v1/admin/connectors/${enc(id)}?dryRun=true`, { method: 'PATCH', body, signal }).then((r) => r.impact)
}

/** useDeleteSource deletes a source no kept version reads. */
export function useDeleteSource() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api<void>(`/api/v1/admin/connectors/${enc(id)}`, { method: 'DELETE' }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/**
 * useTestFields is Test connection on the fields as typed: a new source's, or an added one's laid over
 * it (source), whose stored credential is used when none is typed. It stores nothing.
 */
export function useTestFields() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ source, body }: { source?: string; body: ConnectorSourceInput }) =>
      api<ConnectorTest>(`/api/v1/admin/connectors/test${source ? `?source=${enc(source)}` : ''}`, { method: 'POST', body }),
    // A test of a saved source reads its catalog afresh on the server, so the tree reads it again.
    onSuccess: (_r, { source }) => (source ? qc.invalidateQueries({ queryKey: connectorKeys.catalog(source) }) : undefined),
  })
}

/** useRecheck is Check again: the source's queries re-checked against its grants now. */
export function useRecheck() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api<{ impact: Impact; recheckError?: string }>(`/api/v1/admin/connectors/${enc(id)}/recheck`, { method: 'POST', body: {} }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/** useQueryApprovals pages the queries, filtered. A new filter keeps the last answer on screen. */
export function useQueryApprovals(f: QueryFilters, enabled = true) {
  return useInfiniteQuery({
    queryKey: connectorKeys.queries(f),
    enabled,
    retry: false,
    placeholderData: keepPreviousData,
    initialPageParam: '',
    getNextPageParam: (last: Page<QueryApproval>) => last.nextCursor || undefined,
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams()
      for (const [k, v] of Object.entries(f)) if (v) p.set(k, v)
      if (pageParam) p.set('cursor', pageParam)
      const qs = p.toString()
      return api<Page<QueryApproval>>(`/api/v1/admin/queries${qs ? `?${qs}` : ''}`)
    },
  })
}

type QueryKey = { drop: string; source: string; hash: string }
const queryPath = (q: QueryKey) => `/api/v1/admin/queries/${enc(q.drop)}/${enc(q.source)}/${enc(q.hash)}`

/** useDecideQuery approves a query, or denies it with an optional reason. */
export function useDecideQuery() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ q, approve, reason }: { q: QueryKey; approve: boolean; reason?: string }) =>
      api<void>(`${queryPath(q)}/${approve ? 'approve' : 'deny'}`, { method: 'POST', body: approve ? {} : { reason: reason ?? '' } }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/** useQueryNote saves the admins' note on a query, apart from its decision. */
export function useQueryNote() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ q, note }: { q: QueryKey; note: string }) => api<{ note: string }>(`${queryPath(q)}/note`, { method: 'PUT', body: { note } }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/**
 * useListingDenial stops a listed query being offered to members' agents, or offers it again. The
 * denial is the drop's and the query's name's, so it is addressed by slug and name.
 */
export function useListingDenial() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ slug, name, deny, reason }: { slug: string; name: string; deny: boolean; reason?: string }) =>
      api<void>(`/api/v1/admin/drops/${enc(slug)}/queries/${enc(name)}/listing-denial`, deny ? { method: 'PUT', body: { reason: reason ?? '' } } : { method: 'DELETE' }),
    onSettled: () => qc.invalidateQueries({ queryKey: connectorKeys.all }),
  })
}

/** useDropQueries is a drop's live queries for its Data section. */
export function useDropQueries(slug: string, enabled = true) {
  return useQuery({
    queryKey: connectorKeys.dropQueries(slug),
    enabled,
    retry: false,
    queryFn: () => api<{ queries: DropQuery[] }>(`/api/v1/drops/${enc(slug)}/queries`).then((r) => r.queries),
  })
}

/** Rechecked is one source's answer to Check again, with its name. */
export type Rechecked = { name: string; impact: Impact; recheckError?: string }

/**
 * RecheckStopped is a batch Check again that a refusal ended. It is a BatchStopped, so it reads as
 * one, and it carries what the sources before the refusal answered, which were checked all the same.
 */
export class RecheckStopped extends BatchStopped {
  readonly rechecked: Rechecked[]
  constructor(stop: BatchStopped, rechecked: Rechecked[]) {
    super(stop.done, stop.item, stop.refusal)
    this.name = 'RecheckStopped'
    this.rechecked = rechecked
  }
}

type QueryRef = { name: string; drop: { id: string; slug: string }; source: { id: string }; hash: string }

/**
 * useBulkConnectors is the Connectors section's selection bars: Check again and delete on Sources, and
 * approve or deny on Queries, one request per source or query over the routes their overlays use.
 * Every connector read is refreshed afterwards, whether or not the batch finished.
 */
export function useBulkConnectors() {
  const qc = useQueryClient()
  const refresh = () => qc.invalidateQueries({ queryKey: connectorKeys.all })
  const recheck = useMutation({
    mutationFn: async ({ sources }: { sources: { id: string; name: string }[] }) => {
      const rechecked: Rechecked[] = []
      try {
        await inOrder(
          sources,
          (s) => s.name,
          async (s) => rechecked.push({ name: s.name, ...(await api<{ impact: Impact; recheckError?: string }>(`/api/v1/admin/connectors/${enc(s.id)}/recheck`, { method: 'POST', body: {} })) }),
        )
      } catch (e) {
        throw e instanceof BatchStopped ? new RecheckStopped(e, rechecked) : e
      }
      return rechecked
    },
    onSettled: refresh,
  })
  const removeSources = useMutation({
    mutationFn: ({ sources }: { sources: { id: string; name: string }[] }) =>
      inOrder(sources, (s) => s.name, (s) => api<void>(`/api/v1/admin/connectors/${enc(s.id)}`, { method: 'DELETE' })),
    onSettled: refresh,
  })
  const decide = useMutation({
    mutationFn: ({ queries, approve, reason }: { queries: QueryRef[]; approve: boolean; reason?: string }) =>
      inOrder(
        queries,
        (q) => `${q.name} on ${q.drop.slug}`,
        (q) => api<void>(`${queryPath({ drop: q.drop.id, source: q.source.id, hash: q.hash })}/${approve ? 'approve' : 'deny'}`, { method: 'POST', body: approve ? {} : { reason: reason ?? '' } }),
      ),
    onSettled: refresh,
  })
  return { recheck, removeSources, decide }
}
