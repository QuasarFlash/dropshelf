import { keepPreviousData, type InfiniteData, type QueryClient, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api, detailOf, problemOf } from './client'
import { toggled, type ReactionName } from '../lib/reactions'
import { useToast } from '../hooks/useToast'
import type { AdminDropFilters, AdminUser, Anchor, Comment, Owner, Drop, DropDB, DropAssetsPage, DropPatch, Instance, Me, NewToken, NotificationPage, Page, Person, Profile, Role, Settings, SlugAvailability, Token, User, Version, Visibility } from './types'

export const keys = {
  me: ['me'] as const,
  // Their own root, so a profile save (which invalidates me) does not refetch the bell.
  notifications: ['notifications'] as const,
  unread: ['notifications', 'unread'] as const,
  notificationList: ['notifications', 'list'] as const,
  unreadComments: ['notifications', 'unread-comments'] as const,
  instance: ['instance'] as const,
  drops: (all: boolean, q: string, shared = false) => ['drops', all, q, shared] as const,
  drop: (slug: string) => ['drop', slug] as const,
  dropDB: (slug: string) => ['dropDB', slug] as const,
  dropAssets: (slug: string) => ['dropAssets', slug] as const,
  tokens: ['tokens'] as const,
  slug: (slug: string) => ['slug', slug] as const,
  versions: (slug: string) => ['versions', slug] as const,
  people: (slug: string) => ['people', slug] as const,
  comments: (slug: string) => ['comments', slug] as const,
  mentionable: (slug: string, q: string) => ['mentionable', slug, q] as const,
  invitable: (slug: string, q: string) => ['invitable', slug, q] as const,
  invitableMembers: (q: string) => ['invitable-members', q] as const,
  bookmarks: ['bookmarks'] as const,
  // The whole listings the dashboard pages read, under the prefixes every mutation already
  // invalidates: a write to any drop refreshes them with the paged listings.
  ownDrops: ['drops', 'own'] as const,
  sharedDrops: ['drops', 'shared'] as const,
  allBookmarks: ['bookmarks', 'all'] as const,
  user: (id: string) => ['user', id] as const,
  userDrops: (id: string, q: string) => ['userDrops', id, q] as const,
  // The admin panel's three reads share the 'admin' prefix, so a write that changes what an admin
  // sees can invalidate the whole panel's listings with one key where that is the honest answer.
  adminUsers: ['admin', 'users'] as const,
  adminDrops: (f: AdminDropFilters) => ['admin', 'drops', f] as const,
  settings: ['admin', 'settings'] as const,
}

const enc = encodeURIComponent

export function useMe() {
  return useQuery({ queryKey: keys.me, queryFn: () => api<Me>('/api/v1/me'), retry: false, staleTime: 30_000 })
}

/**
 * useInstance reads the instance settings the shell and every later form depend on. retry is off, as
 * it is for useMe and for the same two reasons: the shell blocks on this answer, so each retry behind
 * the default growing delay is another second of Loading rather than an error the reader can act on,
 * and a 401 here is a lost session, which no number of retries recovers. The reader retries by hand
 * from the failure screen instead.
 */
export function useInstance() {
  return useQuery({ queryKey: keys.instance, queryFn: () => api<Instance>('/api/v1/instance'), retry: false, staleTime: Infinity })
}

/**
 * useDrops pages the list the home screen is mostly made of. retry is off, for the reason its
 * neighbours above have one: while a retry is pending the query stays pending, so three attempts
 * behind the default growing delay are about seven seconds of "Loading drops" and no reason on
 * screen. The answers this actually fails with are a 401, which is a lost session that no number of
 * retries recovers, a 400 for a cursor the store did not issue, and a 503 from the store, and the
 * list puts all three in front of the reader with a Try again rather than making them wait.
 *
 * enabled is how the list asks this and nothing else. DropsList shows one of three listings and the
 * three hooks are all called, because a hook cannot be called conditionally, so the two that are not
 * the chosen one are switched off here rather than left to fire a request whose answer is discarded.
 */
export function useDrops(all: boolean, q: string, enabled = true, shared = false) {
  return useInfiniteQuery({
    queryKey: keys.drops(all, q, shared),
    retry: false,
    enabled,
    // A new q keeps the last answer on screen until its own arrives, so typing never empties the page.
    placeholderData: keepPreviousData,
    queryFn: ({ pageParam }) => {
      const params = new URLSearchParams()
      if (all) params.set('all', 'true')
      if (shared) params.set('shared', 'true')
      if (q) params.set('q', q)
      if (pageParam) params.set('cursor', pageParam)
      const qs = params.toString()
      return api<Page<Drop>>('/api/v1/drops' + (qs ? `?${qs}` : ''))
    },
    initialPageParam: '',
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  })
}

/**
 * useDrop reads one drop by name, which is what the update screen is gated on. retry is off for the
 * same reason again, and one more of its own: the likeliest failure here is a 404, for a name that
 * was never a drop or for one that has just been deleted, and repeating that request three times
 * only delays the sentence that says so.
 */
export function useDrop(slug: string) {
  return useQuery({ queryKey: keys.drop(slug), queryFn: () => api<Drop>(`/api/v1/drops/${enc(slug)}`), retry: false })
}

/**
 * whole reads a cursor-paged listing to its end, 200 at a time, which is the most the server gives
 * in one page. The dashboard shows a member's own drops, the drops shared with them and their
 * bookmarks whole: it sorts and filters them in the browser, and the sidebar counts them, and a
 * member has at most the per-user limit of drops, so this is one request in the common case.
 */
async function whole(path: string, params: Record<string, string> = {}): Promise<Drop[]> {
  const items: Drop[] = []
  let cursor = ''
  for (;;) {
    const qs = new URLSearchParams({ limit: '200', ...params })
    if (cursor) qs.set('cursor', cursor)
    const page = await api<Page<Drop>>(`${path}?${qs}`)
    items.push(...page.items)
    if (!page.nextCursor) return items
    cursor = page.nextCursor
  }
}

/** useOwnDrops is every drop the reader owns, which My drops, Expiring soon and the usage card read. */
export function useOwnDrops(enabled = true) {
  return useQuery({ queryKey: keys.ownDrops, queryFn: () => whole('/api/v1/drops'), retry: false, enabled })
}

/** useSharedDrops is every drop shared with the reader as a viewer or an editor. */
export function useSharedDrops(enabled = true) {
  return useQuery({ queryKey: keys.sharedDrops, queryFn: () => whole('/api/v1/drops', { shared: 'true' }), retry: false, enabled })
}

/** useAllBookmarks is every drop the reader bookmarked. It takes no id: the route reads the member off the session. */
export function useAllBookmarks(enabled = true) {
  return useQuery({ queryKey: keys.allBookmarks, queryFn: () => whole('/api/v1/me/bookmarks'), retry: false, enabled })
}

/**
 * useBulkDrops is the selection bar's three actions over several drops: one request per drop, in
 * order, stopping at the first refusal with its sentence, because the API has no batch route and a
 * refusal in the middle is worth knowing about by name. Every listing is invalidated afterwards
 * whether or not every drop was reached, so what the reader sees is what the server has.
 */
export function useBulkDrops() {
  const qc = useQueryClient()
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: ['drops'] }), qc.invalidateQueries({ queryKey: ['drop'] }), qc.invalidateQueries({ queryKey: ['admin'] })])
  const each = async (slugs: string[], one: (slug: string) => Promise<unknown>) => {
    for (const slug of slugs) await one(slug)
  }
  const extend = useMutation({
    mutationFn: ({ slugs, retention }: { slugs: string[]; retention: string }) => each(slugs, (slug) => dropRequest.retention(slug, retention)),
    onSettled: refresh,
  })
  const setVisibility = useMutation({
    mutationFn: ({ slugs, visibility }: { slugs: string[]; visibility: Visibility }) => each(slugs, (slug) => dropRequest.visibility(slug, visibility)),
    onSettled: refresh,
  })
  const remove = useMutation({
    mutationFn: ({ slugs }: { slugs: string[] }) => each(slugs, dropRequest.remove),
    onSettled: refresh,
  })
  return { extend, setVisibility, remove }
}

/** The ordinary drop list makes one request per selected drop. */
const dropRequest = {
  retention: (slug: string, retention: string) => api<Drop>(`/api/v1/drops/${enc(slug)}`, { method: 'PATCH', body: { retention } }),
  visibility: (slug: string, visibility: Visibility) => api<Drop>(`/api/v1/drops/${enc(slug)}`, { method: 'PATCH', body: { visibility } }),
  remove: (slug: string) => api<void>(`/api/v1/drops/${enc(slug)}`, { method: 'DELETE' }),
}

/**
 * useSlugAvailability answers the name field as it is typed into. retry is off: the default is three
 * attempts with 1s, 2s and 4s of backoff while status stays pending, which under a field being typed
 * into means about seven seconds of an indicator that says nothing at all, and by then the reader has
 * usually typed something else and this answer is about the wrong name. The form treats a failed
 * check as "not known" rather than as a refusal, because an unavailable name is an answer the server
 * gives with a 200 and the server has the last word on a name either way.
 */
export function useSlugAvailability(slug: string, enabled: boolean) {
  return useQuery({
    queryKey: keys.slug(slug),
    queryFn: () => api<SlugAvailability>(`/api/v1/slugs/${enc(slug)}`),
    enabled,
    retry: false,
    staleTime: 5_000,
  })
}

// A deploy is not read through TanStack Query. The one thing that watches a deploy is the flow in
// hooks/useDeployFlow, which is a sequence rather than a subscription: it zips, uploads, and only
// then has an id to poll, it has to stop polling the moment the reader cancels or leaves, and its
// retry policy is about one long poll that could not be answered rather than about a query key. A
// useDeploy hook here would be a second way to do that with no consumer, so there is none.

/**
 * useTokens reads every token the caller has. retry is off, for the reason its neighbours above have
 * one: a query stays pending while a retry is pending, so three attempts behind the default growing
 * delay are about seven seconds of "Loading tokens" with nothing on screen to act on. The answers
 * this actually fails with are a 401, which is a lost session that no number of retries recovers, and
 * a 503 from the store, and the page puts both in front of the reader with a Try again instead.
 *
 * There is no paging here and it is not an omission: the server never sets nextCursor on this route
 * and TokenRepo.ListByUser takes no limit, so items is the whole list by construction.
 */
export function useTokens() {
  return useQuery({ queryKey: keys.tokens, queryFn: () => api<Page<Token>>('/api/v1/tokens'), retry: false })
}

/**
 * useUpdateRetention changes one drop's retention. The answer is the updated drop, and every cache
 * that holds it is invalidated rather than written: the lists, the admin panel's listing, which an
 * admin changes retention from as well, and the drop detail, which is keyed differently and would
 * otherwise go on showing the old retention and expiry under an open detail screen. Invalidating rather than calling setQueryData with the answer costs one read and buys two
 * things: the server stays the single source of truth for the expiry it derived from the policy, and
 * a detail read that was already in flight when the PATCH answered cannot land afterwards and put
 * the pre-update drop back, because the invalidation supersedes it.
 *
 * onSuccess awaits both, which is deliberate and is behaviour the dialog above it depends on: the
 * mutation stays pending through the refetch, so the dialog is still up with Save disabled until the
 * list behind it is right, rather than closing onto a row that still shows the retention and expiry
 * the reader has just changed.
 */
export function useUpdateRetention(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (retention: string) => api<Drop>(`/api/v1/drops/${enc(slug)}`, { method: 'PATCH', body: { retention } }),
    onSuccess: async () => {
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['drops'] }),
        qc.invalidateQueries({ queryKey: keys.drop(slug) }),
        qc.invalidateQueries({ queryKey: ['admin', 'drops'] }),
      ])
    },
  })
}

/**
 * useUpdateDrop changes any subset of a drop's retention, name and visibility with one PATCH. On a
 * rename every entry keyed by the old name is removed rather than invalidated, because a refetch of
 * any of them answers 404, and the caller navigates to the new name. Everything else is invalidated,
 * for the reasons useUpdateRetention gives.
 *
 * The detail is not the only one of those entries, which is what makes this a removal of five keys
 * and not one: the versions, the people and the comments are keyed by name too, so a cache that
 * kept them would hand the old name's history, invitations and thread to whoever opened
 * /drops/<old name> next, and after a rename that address is free for a different drop entirely.
 * The two availability answers go for the matching reason: the old name has just become free and
 * the new one has just been taken, so both cached answers now say the opposite of the truth to the
 * next name field that asks.
 */
export function useUpdateDrop(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (patch: DropPatch) => api<Drop>(`/api/v1/drops/${enc(slug)}`, { method: 'PATCH', body: patch }),
    onSuccess: async (drop) => {
      if (drop.slug !== slug) {
        qc.removeQueries({ queryKey: keys.drop(slug) })
        qc.removeQueries({ queryKey: keys.versions(slug) })
        qc.removeQueries({ queryKey: keys.people(slug) })
        qc.removeQueries({ queryKey: keys.comments(slug) })
        qc.removeQueries({ queryKey: keys.slug(slug) })
        qc.removeQueries({ queryKey: keys.slug(drop.slug) })
      }
      await Promise.all([qc.invalidateQueries({ queryKey: ['drops'] }), qc.invalidateQueries({ queryKey: keys.drop(drop.slug) })])
    },
  })
}

/**
 * useDropVersions reads every deploy of one drop, newest first. retry is off for the reason its
 * neighbours have one: the likeliest failure is a 404 for a drop that has gone, and repeating it
 * only delays the sentence that says so.
 */
export function useDropVersions(slug: string) {
  return useQuery({ queryKey: keys.versions(slug), queryFn: () => api<Page<Version>>(`/api/v1/drops/${enc(slug)}/deploys`), retry: false })
}

/**
 * usePublishVersion makes one version live. The drop detail and the versions list both change: the
 * drop now serves a different deploy, and in the history the live mark has moved and the version it
 * moved from is superseded. There is no body, and the request still declares application/json,
 * which api does for every method that is not a read; see the note on it in client.ts.
 */
/**
 * invalidateListings refreshes every listing a drop's card or row appears in: the drop listings
 * (Home, the reader's own, shared, Home's count) and the bookmarks, where the reader's own drops wear
 * the same badges. A publish or an upload changes what those say.
 */
export function invalidateListings(qc: QueryClient) {
  return Promise.all([qc.invalidateQueries({ queryKey: ['drops'] }), qc.invalidateQueries({ queryKey: ['bookmarks'] })])
}

export function usePublishVersion(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    // force publishes a draft over what was published since it was started (design 2026-11-11 section 6.6).
    mutationFn: ({ id, force = false }: { id: string; force?: boolean }) =>
      api<Drop>(`/api/v1/drops/${enc(slug)}/deploys/${enc(id)}/publish${force ? '?force=true' : ''}`, { method: 'POST' }),
    onSuccess: async () => {
      await Promise.all([
        qc.invalidateQueries({ queryKey: keys.drop(slug) }),
        qc.invalidateQueries({ queryKey: keys.versions(slug) }),
        invalidateListings(qc),
      ])
    },
  })
}

/**
 * usePeople reads who a drop is shared with, each with a role. enabled is the caller's, because only
 * the owner and admins may read it: the route answers 403 to anyone else, and asking anyway would put
 * a refusal on screen under a drop the reader can read perfectly well.
 */
export function usePeople(slug: string, enabled: boolean) {
  return useQuery({ queryKey: keys.people(slug), queryFn: () => api<Page<Person>>(`/api/v1/drops/${enc(slug)}/people`), retry: false, enabled })
}

/**
 * useAddPerson adds an address or changes its role: the route is one idempotent upsert. A role left
 * out keeps an existing person's role and makes a new one a viewer.
 */
export function useAddPerson(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { email: string; role?: Role }) => api<Person>(`/api/v1/drops/${enc(slug)}/people`, { method: 'POST', body: v }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.people(slug) }),
  })
}

export function useRemovePerson(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (email: string) => api<void>(`/api/v1/drops/${enc(slug)}/people/${enc(email)}`, { method: 'DELETE' }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.people(slug) }),
  })
}

/**
 * useDeleteDrop deletes one drop. The lists are invalidated, and the drop's own detail entry is
 * removed rather than invalidated: a refetch of a name that is gone answers 404, so there is nothing
 * to refresh it with. Update reads exactly that entry, which is how a drop deleted from the list
 * would otherwise still have a page behind it, rendered from a cache nothing was going to correct.
 * The thread goes with it for the same reason a rename drops it: the name can be taken again, and a
 * kept entry would show the deleted drop's comments under whatever is deployed there next.
 *
 * The admin panel is invalidated whole: its drops listing held the row, and its users listing counts
 * the owner's live drops and bytes, both of which a delete lowers.
 */
export function useDeleteDrop(slug: string, opts: { onDeleted?: () => void; confirmed?: Drop } = {}) {
  const qc = useQueryClient()
  const { onDeleted } = opts
  return useMutation({
    mutationFn: () => opts.confirmed ? removeDrop(opts.confirmed) : api<void>(`/api/v1/drops/${enc(slug)}`, { method: 'DELETE' }),
    onSuccess: async () => {
      // Whoever shows the drop leaves it first (the viewer closes): removing the drop from the cache
      // unmounts what reads it, a callback passed to mutate with it, and the viewer would stay on the
      // address to say there is no such drop.
      onDeleted?.()
      qc.removeQueries({ queryKey: keys.drop(slug) })
      qc.removeQueries({ queryKey: keys.comments(slug) })
      await Promise.all([qc.invalidateQueries({ queryKey: ['drops'] }), qc.invalidateQueries({ queryKey: ['admin'] })])
    },
  })
}

/**
 * A reaction is one PUT or DELETE answered with a 204 and nothing else, so every cache that shows the
 * drop is invalidated rather than patched: the count is the server's to say, since two people can
 * like at once and an optimistic guess would show a number nobody else's screen agrees with.
 *
 * Neither request carries a body, and neither needs one: the routes take no body, and the CSRF rule
 * the session is checked by is about the media type rather than about content, which api() declares
 * for a PUT whether or not there is anything to send. Sending {} instead would satisfy that rule and
 * misdescribe the request.
 *
 * The keys are every listing a drop can appear in, and the count has to agree across all of them: the
 * home list, the drop's own page, a member's profile listing and the caller's own bookmarks, which is
 * a listing of whole drop representations and so carries a like count of its own.
 */
/**
 * dropCaches is every cache entry that holds a whole drop representation, and so every entry whose
 * copy of this drop is wrong the moment a reaction or a comment lands on it: the home list, the
 * drop's own page, the caller's bookmarks, and a member's profile listing. The bookmarks belong here
 * even for a like, because that route answers with drop representations and each of them carries a
 * like count.
 *
 * It is one function rather than four lines copied into four hooks, because the failure a missing key
 * causes is silent: a row and a page showing different numbers for the same drop, with nothing on
 * screen to say which is stale.
 */
function dropCaches(qc: QueryClient, slug: string) {
  return [
    qc.invalidateQueries({ queryKey: ['drops'] }),
    qc.invalidateQueries({ queryKey: keys.drop(slug) }),
    qc.invalidateQueries({ queryKey: keys.bookmarks }),
    qc.invalidateQueries({ queryKey: ['userDrops'] }),
  ]
}

export function useSetLike(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (on: boolean) => api<void>(`/api/v1/drops/${enc(slug)}/like`, { method: on ? 'PUT' : 'DELETE' }),
    onSuccess: () => Promise.all(dropCaches(qc, slug)),
  })
}

/**
 * useSetBookmark invalidates the same four keys. A bookmark is private to the member who made it and
 * appears in nobody else's answer, so nothing shared moves here; what moves is bookmarkedByMe on
 * every listing that carries this drop, and the caller's own bookmarks listing, which the drop has
 * just joined or left.
 */
export function useSetBookmark(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (on: boolean) => api<void>(`/api/v1/drops/${enc(slug)}/bookmark`, { method: on ? 'PUT' : 'DELETE' }),
    onSuccess: () => Promise.all(dropCaches(qc, slug)),
  })
}

/**
 * useComments pages one drop's threads by their latest activity, newest first (order=activity: a
 * reply brings its thread back to the top), each thread's replies oldest first. retry is off for the reason its neighbours have
 * one: the likeliest failure is a 404 for a drop that has gone or was never visible, and repeating it
 * three times behind a growing delay only postpones the sentence that says so.
 */
export function useComments(slug: string) {
  return useInfiniteQuery({
    queryKey: keys.comments(slug),
    retry: false,
    queryFn: ({ pageParam }) => api<Page<Comment>>(`/api/v1/drops/${enc(slug)}/comments?order=activity` + (pageParam ? `&cursor=${enc(pageParam)}` : '')),
    initialPageParam: '',
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  })
}

/**
 * useAddComment posts one comment. The thread is invalidated, and so is every cache that holds the
 * drop: the comment count lives on the drop representation, so a list holding this drop now has a
 * number in it that is one short. Nothing renders that number yet, and the invalidation is here
 * anyway, because a cache left knowingly wrong is a bug waiting for its first reader.
 */
export function useAddComment(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    // A reply names the top-level comment it answers; a comment names nothing.
    // A pinned comment carries the anchor the pin script wrote (design 2026-10-24 section 5.2).
    // A change request asks for a fix rather than conversation (design 2026-10-24 section 15).
    // Mentions are the ids of the people the comment tags (design 2026-10-24 section 17).
    mutationFn: ({ body, parentId, anchor, changeRequest, mentions }: { body: string; parentId?: string; anchor?: Anchor; changeRequest?: boolean; mentions?: string[] }) =>
      api<Comment>(`/api/v1/drops/${enc(slug)}/comments`, {
        method: 'POST',
        body: { body, ...(parentId ? { parentId } : {}), ...(anchor ? { anchor } : {}), ...(changeRequest ? { changeRequest } : {}), ...(mentions?.length ? { mentions } : {}) },
      }),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: keys.comments(slug) }), ...dropCaches(qc, slug)]),
  })
}

/**
 * useMentionable is the @ list for a comment box: the people who can open the drop whose name or
 * email holds q (design 2026-10-24 section 17). It asks only while the list is open, and keeps the
 * last answer on screen while the next one loads, so the list does not flicker as you type.
 */
export function useMentionable(slug: string, q: string, enabled: boolean) {
  return useQuery({
    queryKey: keys.mentionable(slug, q),
    queryFn: () => api<{ items: Owner[] }>(`/api/v1/drops/${enc(slug)}/mentionable?q=${encodeURIComponent(q)}`),
    select: (p) => p.items,
    enabled,
    placeholderData: keepPreviousData,
    staleTime: 30_000,
  })
}

/**
 * useInvitable is the invite field's suggestions: active members the owner or an admin may add to
 * the drop, whose name or email holds q. Unlike the @ list it is not limited to people who can open
 * the drop already, so a restricted drop can be shared by name. Same keep-the-last-answer behaviour.
 */
export function useInvitable(slug: string, q: string, enabled: boolean) {
  return useQuery({
    queryKey: keys.invitable(slug, q),
    queryFn: () => api<{ items: Owner[] }>(`/api/v1/drops/${enc(slug)}/invitable?q=${encodeURIComponent(q)}`),
    select: (p) => p.items,
    enabled,
    placeholderData: keepPreviousData,
    staleTime: 30_000,
  })
}

/** useInvitableMembers is the publish dialog's invite suggestions, before the drop exists: active members but the caller. */
export function useInvitableMembers(q: string, enabled: boolean) {
  return useQuery({
    queryKey: keys.invitableMembers(q),
    queryFn: () => api<{ items: Owner[] }>(`/api/v1/invitable?q=${encodeURIComponent(q)}`),
    select: (p) => p.items,
    enabled,
    placeholderData: keepPreviousData,
    staleTime: 30_000,
  })
}

/**
 * useUnreadCount is the bell's number, the whole unread count the notifications page carries beside
 * a one-item page. It polls every minute and on window focus by itself (the client turns window
 * refetching off by default), and only the bell reads it, so the shell's me never refetches on a
 * timer.
 */
export function useUnreadCount() {
  return useQuery({
    queryKey: keys.unread,
    queryFn: () => api<NotificationPage>('/api/v1/me/notifications?limit=1'),
    select: (p) => p.unread,
    refetchInterval: 60_000,
    refetchOnWindowFocus: true,
    retry: false,
  })
}

/**
 * useUnreadChangeRequests is how many of the unread lines are change requests, from the same page and
 * poll as useUnreadCount: while it is above zero the bell's dot is amber.
 */
export function useUnreadChangeRequests() {
  return useQuery({
    queryKey: keys.unread,
    queryFn: () => api<NotificationPage>('/api/v1/me/notifications?limit=1'),
    select: (p) => p.unreadChangeRequests,
    refetchInterval: 60_000,
    refetchOnWindowFocus: true,
    retry: false,
  })
}

// The notification kinds that are a comment someone wrote: a new one, a change request, a reply, a mention.
const commentKinds = new Set(['comment', 'change_request', 'reply', 'mention'])

/**
 * useUnreadComments is the reader's unread comment lines, which put a dot on a drop's comment count
 * (design system 1.23.0). It reads the newest hundred lines only while the bell has anything unread,
 * on the bell's own cadence, and under the notifications key, so marking lines read anywhere clears
 * the dots too.
 */
export function useUnreadComments() {
  const unread = useUnreadCount().data ?? 0
  return useQuery({
    queryKey: keys.unreadComments,
    queryFn: () => api<NotificationPage>('/api/v1/me/notifications?limit=100'),
    select: (p) => p.items.filter((n) => !n.read && commentKinds.has(n.kind)),
    enabled: unread > 0,
    refetchInterval: 60_000,
    retry: false,
  })
}

/** useNotifications is the bell's list, read only while it is open. */
export function useNotifications(enabled: boolean) {
  return useQuery({ queryKey: keys.notificationList, queryFn: () => api<NotificationPage>('/api/v1/me/notifications?limit=20'), enabled, retry: false })
}

/** useMarkNotificationsRead marks some read by id, or all of them. */
export function useMarkNotificationsRead() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { ids: string[] } | { all: true }) => api<void>('/api/v1/me/notifications/read', { method: 'POST', body: v }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.notifications }),
  })
}

/**
 * useResolveComment resolves a top-level comment, or reopens it when resolved is false (design
 * 2026-10-24 section 4.1). The thread and every cache holding the drop are invalidated, because the
 * unresolved count lives on the drop representation.
 */
export function useResolveComment(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, resolved }: { id: string; resolved: boolean }) =>
      api<Comment>(`/api/v1/drops/${enc(slug)}/comments/${enc(id)}/resolved`, { method: resolved ? 'PUT' : 'DELETE' }),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: keys.comments(slug) }), ...dropCaches(qc, slug)]),
  })
}

/**
 * useEditComment changes the author's own comment or reply: its body, its mentions and, on a top-level
 * comment, whether it is a change request. The answer replaces the comment in the cached thread at
 * once, so the edited text shows the moment the box closes, and the thread and every cache holding
 * the drop are then read again, since the open change request count lives on the drop.
 */
export function useEditComment(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, body, changeRequest, mentions }: { id: string; body: string; changeRequest?: boolean; mentions: string[] }) =>
      api<Comment>(`/api/v1/drops/${enc(slug)}/comments/${enc(id)}`, {
        method: 'PATCH',
        body: { body, mentions, ...(changeRequest !== undefined ? { changeRequest } : {}) },
      }),
    onSuccess: (saved) => {
      const before = qc.getQueryData<InfiniteData<Page<Comment>>>(keys.comments(slug))
      if (before) {
        const pages = before.pages.map((p) => ({
          ...p,
          items: p.items.map((c) => (c.id === saved.id ? saved : { ...c, replies: c.replies.map((r) => (r.id === saved.id ? saved : r)) })),
        }))
        qc.setQueryData<InfiniteData<Page<Comment>>>(keys.comments(slug), { ...before, pages })
      }
      return Promise.all([qc.invalidateQueries({ queryKey: keys.comments(slug) }), ...dropCaches(qc, slug)])
    },
  })
}

// The drops whose comment thread owes a reload, per client: set by a reaction that was refused or
// that cancelled a read in flight, and paid by the last reaction of the queue to settle.
const reloadOwed = new WeakMap<QueryClient, Set<string>>()

/**
 * useReact adds or takes back the signed-in member's emoji on a comment or reply (design 2026-11-09).
 * The thread shows it at once: the cached pages are rewritten the way the server will answer, and a
 * refused one is put back, that reaction alone, with the reason in a toast. The requests for one drop
 * run one after another (one mutation scope), so two quick presses reach the server in the order they
 * were made. A reaction the server took needs no fresh read: the thread already shows what it holds.
 *
 * Reads in flight: a refresh is cancelled so it cannot paint over the reaction, and a Load more is
 * left to finish, since cancelling it would lose the page; the reaction is put back on top as soon as
 * that page lands. Either way, and after a refusal, the thread owes a reload, which the last reaction
 * in the queue starts once it settles, without waiting for it. No drop cache is touched: no drop
 * answer carries reactions.
 */
export function useReact(slug: string, me: Owner) {
  const qc = useQueryClient()
  const toast = useToast()
  const key = keys.comments(slug)
  const mutationKey = ['react', slug]
  const owed = () => {
    let set = reloadOwed.get(qc)
    if (!set) reloadOwed.set(qc, (set = new Set()))
    return set
  }
  const rewrite = (commentId: string, emoji: ReactionName, on: boolean) => {
    const before = qc.getQueryData<InfiniteData<Page<Comment>>>(key)
    if (!before) return false
    let changed = false
    const pages = before.pages.map((p) => ({
      ...p,
      items: p.items.map((c) => {
        const next = toggled(c, commentId, emoji, on, me)
        if (next !== c) changed = true
        return next
      }),
    }))
    if (changed) qc.setQueryData<InfiniteData<Page<Comment>>>(key, { ...before, pages })
    return changed
  }
  // A Load more still on its way finishes first (a refetch would cancel it), then the thread is read.
  const reload = async () => {
    if (qc.getQueryCache().find({ queryKey: key })?.state.fetchStatus === 'fetching') await qc.refetchQueries({ queryKey: key }, { cancelRefetch: false })
    await qc.invalidateQueries({ queryKey: key })
  }
  return useMutation({
    mutationKey,
    scope: { id: `react:${slug}` },
    mutationFn: ({ commentId, emoji, on }: { commentId: string; emoji: ReactionName; on: boolean }) =>
      api<void>(`/api/v1/drops/${enc(slug)}/comments/${enc(commentId)}/reactions/${enc(emoji)}`, { method: on ? 'PUT' : 'DELETE' }),
    onMutate: async ({ commentId, emoji, on }) => {
      const state = qc.getQueryCache().find({ queryKey: key })?.state
      const fetching = state?.fetchStatus === 'fetching'
      const loadingMore = fetching && (state?.fetchMeta as { fetchMore?: unknown } | null | undefined)?.fetchMore != null
      if (fetching && !loadingMore) await qc.cancelQueries({ queryKey: key })
      const ctx = { changed: rewrite(commentId, emoji, on), raced: fetching, failed: false }
      // The page a Load more brings is added to the pages it started from, without this reaction: put
      // it back on top the moment the page lands, unless the server has refused it by then.
      if (loadingMore) {
        void qc.refetchQueries({ queryKey: key }, { cancelRefetch: false }).then(() => {
          if (!ctx.failed) rewrite(commentId, emoji, on)
        })
      }
      return ctx
    },
    onError: (e, { commentId, emoji, on }, ctx) => {
      if (ctx) ctx.failed = true
      if (ctx?.changed) rewrite(commentId, emoji, !on)
      toast.show(detailOf(e), [], { role: 'alert' })
    },
    onSettled: (_data, error, _vars, ctx) => {
      if (error || ctx?.raced) owed().add(slug)
      if (qc.isMutating({ mutationKey }) > 1 || !owed().has(slug)) return
      owed().delete(slug)
      void reload()
    },
  })
}

export function useDeleteComment(slug: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api<void>(`/api/v1/drops/${enc(slug)}/comments/${enc(id)}`, { method: 'DELETE' }),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: keys.comments(slug) }), ...dropCaches(qc, slug)]),
  })
}

/**
 * useUser reads one member's profile. retry is off for the reason its neighbours have one, and one of
 * its own: the likeliest failure is a 404 for an id that was never a member, and the page answers
 * that with a sentence rather than with three more requests.
 */
export function useUser(id: string) {
  return useQuery({ queryKey: keys.user(id), queryFn: () => api<Profile>(`/api/v1/users/${enc(id)}`), retry: false })
}

/**
 * useUserDrops pages one member's drops as the caller may see them, with the same q filter the list
 * has. The visibility is the server's: /api/v1/users/{id}/drops filters by who is asking, so this is
 * a different route from /api/v1/drops rather than the same answer narrowed here. Filtering a
 * member's own listing in the browser would mean the browser had been handed drops it may not see,
 * and no amount of client code can un-send that.
 */
export function useUserDrops(id: string, q: string, enabled = true) {
  return useInfiniteQuery({
    queryKey: keys.userDrops(id, q),
    retry: false,
    enabled,
    // A new q keeps this member's last answer on screen until its own arrives, so typing never
    // empties the page. Only this member's: another member's drops are never shown in their place.
    placeholderData: (prev: InfiniteData<Page<Drop>, string> | undefined, prevQuery) => (prevQuery?.queryKey[1] === id ? prev : undefined),
    queryFn: ({ pageParam }) => {
      const params = new URLSearchParams()
      if (q) params.set('q', q)
      if (pageParam) params.set('cursor', pageParam)
      const qs = params.toString()
      return api<Page<Drop>>(`/api/v1/users/${enc(id)}/drops` + (qs ? `?${qs}` : ''))
    },
    initialPageParam: '',
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  })
}

/**
 * useBookmarks pages the caller's own bookmarks. It takes no member id, and that is the point rather
 * than an omission: /api/v1/me/bookmarks reads the id off the session and never off a parameter, so
 * there is no argument to this hook that could ask for somebody else's, and a caller who wanted to
 * would have to write a second hook against a route that does not exist. Bookmarks are private, and
 * this is where the client half of that is kept honest.
 */
export function useBookmarks(enabled = true) {
  return useInfiniteQuery({
    queryKey: keys.bookmarks,
    retry: false,
    enabled,
    queryFn: ({ pageParam }) => api<Page<Drop>>('/api/v1/me/bookmarks' + (pageParam ? `?cursor=${enc(pageParam)}` : '')),
    initialPageParam: '',
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  })
}

/**
 * useUpdateBio writes the caller's own bio. The answer is the updated member, and both caches that
 * hold it are invalidated: /me, which the shell and the header render, and that member's profile
 * entry, which is the page the form is on.
 */
export function useUpdateBio() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (bio: string) => api<User>('/api/v1/me', { method: 'PATCH', body: { bio } }),
    onSuccess: (u) => Promise.all([qc.invalidateQueries({ queryKey: keys.me }), qc.invalidateQueries({ queryKey: keys.user(u.id) })]),
  })
}

/**
 * useUploadAvatar sends the file's own bytes with the file's own type. It goes through fetch rather
 * than the api helper because the body is not JSON: api() serialises whatever it is given and
 * declares application/json, which would hand the server a base64-ish string under a type the sniff
 * would refuse. The zip upload has the same problem and answers it with XMLHttpRequest, because it
 * needs upload progress; an avatar is a couple of hundred kilobytes and needs none, so this is the
 * plainer half of the same idea. What it does reuse is the refusal: problemOf is the parser api() and
 * upload() both read a failed answer with, so a 413 reads the same here as it does anywhere else.
 *
 * The server sniffs the bytes and refuses a body that is not what the type says, which is why nothing
 * here rewrites file.type: the file's own type is the honest claim to make about it.
 */
export function useUploadAvatar() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (file: File) => {
      const res = await fetch('/api/v1/me/avatar', {
        method: 'PUT',
        headers: { 'Content-Type': file.type, Accept: 'application/json' },
        body: file,
        credentials: 'same-origin',
      })
      if (!res.ok) throw new ApiError(await problemOf(res))
      return (await res.json()) as User
    },
    onSuccess: (u) => Promise.all([qc.invalidateQueries({ queryKey: keys.me }), qc.invalidateQueries({ queryKey: keys.user(u.id) })]),
  })
}

/**
 * useRemoveAvatar clears the caller's picture. The answer is a 204 with no member in it, so there is
 * no id to key the second invalidation by and every profile entry is invalidated instead: the caller
 * may be looking at their own page under either address, and one stale entry would go on showing a
 * picture whose URL the server no longer serves.
 */
export function useRemoveAvatar() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => api<void>('/api/v1/me/avatar', { method: 'DELETE' }),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: keys.me }), qc.invalidateQueries({ queryKey: ['user'] })]),
  })
}

/**
 * useCreateToken makes a token. Its answer holds the one plaintext copy of the secret, so the mutation
 * is dropped from the cache as soon as nothing observes it (gcTime 0): once the page resets it after
 * Done, the secret is gone rather than kept for the default five minutes.
 */
export function useCreateToken() {
  const qc = useQueryClient()
  return useMutation({
    gcTime: 0,
    mutationFn: (body: { name: string; expiresIn?: string }) => api<NewToken>('/api/v1/tokens', { method: 'POST', body }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.tokens }),
  })
}

export function useRevokeToken() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api<void>(`/api/v1/tokens/${enc(id)}`, { method: 'DELETE' }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.tokens }),
  })
}

/**
 * useSetUserDisabled is the member overlay's Disable, sent once the question in its foot is answered.
 * The users listing is invalidated beside the drop lists, because it is the one screen that shows
 * whether a member is disabled, and the overlay sits on it.
 */
export function useSetUserDisabled() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, disabled }: { id: string; disabled: boolean }) => api<unknown>(`/api/v1/admin/users/${enc(id)}`, { method: 'PATCH', body: { disabled } }),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: ['drops'] }), qc.invalidateQueries({ queryKey: keys.adminUsers })]),
  })
}

/**
 * useAdminUsers reads every member with what they hold. The route answers the
 * whole list rather than a page, so there is no cursor here. retry is off for the reason its
 * neighbours have one: the answers this fails with are a 403 and a 503, and the page puts both on
 * screen with a Try again rather than making the reader wait behind three attempts.
 *
 * enabled is for the drops screen, which reads the listing only to turn a typed owner address into
 * an id, and so only once one has been typed.
 */
export function useAdminUsers(enabled = true) {
  return useQuery({ queryKey: keys.adminUsers, queryFn: () => api<Page<AdminUser>>('/api/v1/admin/users'), retry: false, enabled })
}

/**
 * useAdminDrops pages all drops with the admin panel's filters. An empty filter is left out of
 * the query rather than sent blank, because the server reads a blank expiring or larger as a value it
 * cannot parse. enabled is the caller's, for a filter the page cannot turn into a request yet: an
 * owner address that matches no member has no id to send, and listing everyone's drops in its place
 * would answer a question nobody asked.
 */
export function useAdminDrops(filters: AdminDropFilters, enabled = true) {
  return useInfiniteQuery({
    queryKey: keys.adminDrops(filters),
    retry: false,
    enabled,
    queryFn: async ({ pageParam }) => {
      const params = new URLSearchParams()
      for (const [k, v] of Object.entries(filters)) if (v) params.set(k, v)
      if (pageParam) params.set('cursor', pageParam)
      const qs = params.toString()
      const page = await api<Page<Drop> & { stateCounts?: Record<string, number> }>('/api/v1/admin/drops' + (qs ? `?${qs}` : ''))
      // An older server ignores the state filter. Never let a batch action use those rows.
      if (filters.state && (!page.stateCounts || page.items.some((d) => d.state !== filters.state))) {
        throw new Error('This server could not filter drops by state. Refresh the page and try again.')
      }
      return page
    },
    initialPageParam: '',
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  })
}

/** useSettings reads what this instance runs with, as the replica that answers sees it. */
export function useSettings() {
  return useQuery({ queryKey: keys.settings, queryFn: () => api<Settings>('/api/v1/admin/settings'), retry: false })
}

/**
 * useUpdateAdminUser re-enables a member, from the member overlay's Enable. Disabling goes through
 * useSetUserDisabled instead, after the question in the overlay's foot. The drop lists are invalidated
 * beside the users listing because a re-enabled owner's drops are the same rows under a member who
 * can now act on them.
 */
export function useUpdateAdminUser() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, body }: { id: string; body: { disabled: boolean } }) =>
      api<AdminUser>(`/api/v1/admin/users/${enc(id)}`, { method: 'PATCH', body }),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: keys.adminUsers }), qc.invalidateQueries({ queryKey: ['drops'] })]),
  })
}

/**
 * useTransferDrop gives one drop to the member with an address. Every cache that names the drop's
 * owner is now wrong: the admin and member drop lists, the drop's own page, both members' profile
 * listings, and the users listing, whose live drops and bytes have moved from one row to another.
 */
export function useTransferDrop() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ drop, email }: { drop: Drop; email: string }) => transferReviewed(drop, email),
    onSuccess: (drop) =>
      Promise.all([
        qc.invalidateQueries({ queryKey: ['admin'] }),
        qc.invalidateQueries({ queryKey: ['drops'] }),
        qc.invalidateQueries({ queryKey: keys.drop(drop.slug) }),
        qc.invalidateQueries({ queryKey: ['userDrops'] }),
      ]),
  })
}

export function useAdminRetention(drop: Drop) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (retention: string) => retainReviewed(drop, retention),
    onSettled: () => refreshOwners(qc),
  })
}

/**
 * useTransferAll moves every live drop one member owns to another, which is offboarding. It
 * invalidates what useTransferDrop does, for every drop at once. The answer is the slugs moved.
 *
 * The invalidation is on settled, not on success: the route moves one drop at a time and a failure
 * partway answers with the error after the drops before it have already moved, so a refusal is no
 * evidence that nothing changed. onSettled leaves the error on the mutation for the dialog to show,
 * and the listings behind it are re-read either way.
 */
export function useTransferAll() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, to }: { id: string; to: string }) => api<{ moved: string[] }>(`/api/v1/admin/users/${enc(id)}/transfer`, { method: 'POST', body: { to } }),
    onSettled: () => refreshOwners(qc),
  })
}

/**
 * refreshOwners re-reads every cache that names a drop's owner or counts a member's drops: the admin
 * listings, the drop lists, every drop's own page and the members' profile listings. A transfer, a
 * disable and a batch over drops all change some of them, and a batch that stopped partway has
 * changed them as well, so the callers run it on settled.
 */
function refreshOwners(qc: QueryClient) {
  return Promise.all([
    qc.invalidateQueries({ queryKey: ['admin'] }),
    qc.invalidateQueries({ queryKey: ['drops'] }),
    qc.invalidateQueries({ queryKey: ['drop'] }),
    qc.invalidateQueries({ queryKey: ['userDrops'] }),
  ])
}

export function useDropDB(slug: string, enabled: boolean) {
  return useQuery({ queryKey: keys.dropDB(slug), queryFn: () => api<DropDB>(`/api/v1/drops/${enc(slug)}/db`), enabled, retry: false })
}

export function useWipeCollection(slug: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (collection: string) => api<null>(`/api/v1/drops/${enc(slug)}/db/${enc(collection)}`, { method: 'DELETE' }),
    onSuccess: () => client.invalidateQueries({ queryKey: keys.dropDB(slug) }),
  })
}

/** useDropAssets pages through a drop's uploaded assets, newest first, with the drop's usage on every page. */
export function useDropAssets(slug: string, enabled = true) {
  return useInfiniteQuery({
    queryKey: keys.dropAssets(slug),
    enabled,
    retry: false,
    queryFn: ({ pageParam }) => api<DropAssetsPage>(`/api/v1/drops/${enc(slug)}/assets` + (pageParam ? `?after=${enc(pageParam)}` : '')),
    initialPageParam: '',
    getNextPageParam: (last) => last.next ?? undefined,
  })
}

export function useDeleteDropAsset(slug: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api<null>(`/api/v1/drops/${enc(slug)}/assets/${enc(id)}`, { method: 'DELETE' }),
    // Settled rather than succeeded: a 404 is a file someone else deleted first, and the list drops it too.
    onSettled: () => client.invalidateQueries({ queryKey: keys.dropAssets(slug) }),
  })
}


/**
 * BatchStopped is a batch that a refusal ended: how many items went through before it, the item it
 * stopped at, and the refusal itself. The batch hooks below throw it, so a screen can say "2 of 5
 * moved" and name the one the server refused, with its sentence, rather than only the sentence.
 */
export class BatchStopped extends Error {
  readonly done: number
  readonly item: string
  readonly refusal: Error
  constructor(done: number, item: string, refusal: Error) {
    super(refusal.message)
    this.name = 'BatchStopped'
    this.done = done
    this.item = item
    this.refusal = refusal
  }
}

/**
 * inOrder runs one request per item, in order, and stops at the first refusal, which it throws as a
 * BatchStopped naming the item. There is no batch route in the API: this is useBulkDrops' pattern,
 * one request each, so every item goes through the same checks and refusals as when it is done alone.
 * The answer is how many went through.
 */
export async function inOrder<T>(items: T[], name: (item: T) => string, one: (item: T) => Promise<unknown>): Promise<number> {
  let done = 0
  for (const item of items) {
    try {
      await one(item)
    } catch (e) {
      throw new BatchStopped(done, name(item), e instanceof Error ? e : new Error(String(e)))
    }
    done++
  }
  return done
}

/**
 * useBulkAdminUsers is the admin users screen's selection bar: disable, enable, and transfer all of
 * each member's drops to one new owner, over the same routes as one member's overlay, one request per
 * member. Every listing that counts a member's drops or state is refreshed afterwards, whether or not
 * the batch finished, so what the screen shows is what the server has.
 */
export function useBulkAdminUsers() {
  const qc = useQueryClient()
  const refresh = () => refreshOwners(qc)
  const setDisabled = useMutation({
    mutationFn: ({ users, disabled }: { users: Owner[]; disabled: boolean }) =>
      inOrder(users, (u) => u.email, (u) => api<AdminUser>(`/api/v1/admin/users/${enc(u.id)}`, { method: 'PATCH', body: { disabled } })),
    onSettled: refresh,
  })
  const transferAll = useMutation({
    mutationFn: ({ from, to }: { from: Owner[]; to: string }) =>
      inOrder(from, (u) => u.email, (u) => api<{ moved: string[] }>(`/api/v1/admin/users/${enc(u.id)}/transfer`, { method: 'POST', body: { to } })),
    onSettled: refresh,
  })
  return { setDisabled, transferAll }
}

/**
 * useBulkAdminDrops is the admin drops screen's selection bar: transfer to one new owner, online
 * availability and delete, one request per reviewed drop over the routes its overlay uses.
 */
export function useBulkAdminDrops() {
  const qc = useQueryClient()
  const refresh = () => refreshOwners(qc)
  const transfer = useMutation({
    mutationFn: ({ drops, email }: { drops: Drop[]; email: string }) =>
      inOrder(drops, (d) => d.slug, (d) => transferReviewed(d, email)),
    onSettled: refresh,
  })
  const retention = useMutation({
    mutationFn: ({ drops, retention }: { drops: Drop[]; retention: string }) =>
      inOrder(drops, (d) => d.slug, (d) => retainReviewed(d, retention)),
    onSettled: refresh,
  })
  const remove = useMutation({
    mutationFn: ({ drops }: { drops: Drop[] }) => inOrder(drops, (d) => d.slug, removeDrop),
    onSettled: refresh,
  })
  return { transfer, retention, remove }
}

export function useArchivedDrops(enabled = true) {
  return useQuery({
    queryKey: ['drops', 'archived'],
    // An older replica may ignore the state filter during a rolling upgrade.
    queryFn: async () => (await whole('/api/v1/drops', { state: 'archived' })).filter((d) => d.state === 'archived'),
    retry: false,
    enabled,
  })
}

export type ArchiveAction = 'archive' | 'restore' | 'delete'

function reviewedRevision(d: Drop) {
  if (!d.archiveRevision) throw new Error('Refresh the page and try again.')
  return d.archiveRevision
}

function transferReviewed(drop: Drop, email: string) {
  const revision = reviewedRevision(drop)
  return api<Drop>(`/api/v1/admin/drops/${enc(drop.slug)}/owner`, { method: 'PUT', body: { email, revision } })
}

function retainReviewed(drop: Drop, retention: string) {
  const revision = reviewedRevision(drop)
  return api<Drop>(`/api/v1/admin/drops/${enc(drop.slug)}/retention`, { method: 'PUT', body: { retention, revision } })
}

function removeDrop(drop: Drop) {
  const path = drop.state === 'archived' ? `drops/${enc(drop.slug)}/archive` : `admin/drops/${enc(drop.slug)}`
  return api<void>(`/api/v1/${path}?revision=${enc(reviewedRevision(drop))}`, { method: 'DELETE' })
}

export function useArchiveAction(drop: Drop, onDone: (result: Drop | void) => void) {
  const qc = useQueryClient()
  const { slug, archiveRevision: revision } = drop
  return useMutation<Drop | void, Error, ArchiveAction>({
    mutationFn: (action) => {
      if (!revision) throw new Error('Refresh the page and try again.')
      if (action === 'delete') return removeDrop(drop)
      return api<Drop>(`/api/v1/drops/${enc(slug)}/${action}`, { method: 'POST', body: { revision } })
    },
    onSuccess: (result) => {
      onDone(result)
      if (drop.state === 'archived') {
        qc.setQueryData<Drop[]>(['drops', 'archived'], (list) => list?.filter((d) => d.slug !== slug))
      }
      for (const key of [keys.drop, keys.dropDB, keys.dropAssets, keys.people, keys.comments, keys.versions, keys.slug]) {
        qc.removeQueries({ queryKey: key(slug) })
      }
    },
    onSettled: async () => {
      await Promise.all([
        invalidateListings(qc),
        qc.invalidateQueries({ queryKey: ['admin'] }),
        qc.invalidateQueries({ queryKey: ['userDrops'] }),
        qc.invalidateQueries({ queryKey: keys.user(drop.owner.id) }),
        qc.invalidateQueries({ queryKey: keys.notifications }),
      ])
    },
  })
}
