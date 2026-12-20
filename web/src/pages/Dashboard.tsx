import Archived from './Archived'
import { Archive, Bookmark, Filter, Hourglass, Search, UserCheck, Users } from 'lucide-react'
import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { Link, useNavigate } from 'react-router'
import { detailOf } from '../api/client'
import { useAllBookmarks, useArchivedDrops, useBulkDrops, useDrops, useInstance, useMe, useOwnDrops, useSharedDrops } from '../api/queries'
import type { Drop, Instance, Me, User, Visibility } from '../api/types'
import DropGrid from '../components/drops/DropGrid'
import DropList, { type Sort } from '../components/drops/DropList'
import SelectionBar from '../components/drops/SelectionBar'
import Toolbar, { type Chip } from '../components/drops/Toolbar'
import { cardStateOf, type CardState, type OpenWhere } from '../components/drops/state'
import { visibilityWord } from '../components/drops/visibility'
import { PAGES, type PageKey } from '../components/shell/pages'
import Button from '../components/ui/Button'
import { buttonClass } from '../components/ui/buttonClass'
import { cn } from '../components/ui/cn'
import Dialog from '../components/ui/Dialog'
import EmptyState from '../components/ui/EmptyState'
import { useDeploy } from '../hooks/useDeploy'
import { FolderDropProvider } from '../deploy/FolderDropProvider'
import { useFolderDrop } from '../hooks/useFolderDrop'
import { useDebounced } from '../hooks/useDebounced'
import { useKey } from '../hooks/useKey'
import { useStored } from '../hooks/useStored'
import { useToast } from '../hooks/useToast'
import { hostOf } from '../lib/drops'
import { isExpiring } from '../lib/expiry'
import { formatCount } from '../lib/format'
import { daysOf } from '../lib/retention'
import { sortDrops, type SortKey } from '../lib/sort'
import FolderOverlay from '../deploy/FolderOverlay'
import { formatLimit } from '../lib/format'
import DropHero from '../deploy/DropHero'
import PendingCard from '../deploy/PendingCard'
import Viewer from '../components/viewer/Viewer'

type View = 'grid' | 'list'

/** expiring is the Expiring soon page's filter: every own drop at warning or danger, soonest first. */
function expiring(drops: Drop[], now: Date): Drop[] {
  return drops.filter((d) => isExpiring(d, now))
}

/** extendTo is the retention Extend sets: a month when the instance offers it, else its default. */
function extendTo(instance: Instance): string {
  return instance.retention.presets.includes('30d') ? '30d' : instance.retention.default
}

/**
 * Targets wraps the grid or list with what makes the reader's own cards and rows targets for a new
 * version: the drag state and the bind handlers from the drop-target provider, and the V key on a
 * focused card or row of theirs, which opens New version for that drop.
 */
function Targets({ me, render, baseOf }: { me: User; render: (targets: { possible: boolean; over: string | null }, bind: (slug: string) => Record<string, unknown>) => ReactNode; baseOf: (slug: string) => string | undefined }) {
  const { dragging, over, bind } = useFolderDrop()
  const deploy = useDeploy()
  useKey('v', () => {
    const active = document.activeElement
    const host = active?.closest<HTMLElement>('[data-own-slug]')
    const slug = host?.dataset.ownSlug
    if (slug) deploy.newVersion(slug, baseOf(slug))
  })
  void me
  return <>{render({ possible: dragging, over }, (slug) => ({ ...bind(slug), 'data-own-slug': slug }))}</>
}

/**
 * Dashboard is the one dashboard page, by Browse item (design 2026-10-17 section 7): the title row
 * with the count, the drop zone bar on Home and My drops, the toolbar, a note line, and the drops
 * as a grid of cards or the list, with selection on My drops and Expiring soon. Home pages through
 * the server; the other four read their whole listing and filter and sort it here.
 */
export default function Dashboard({ page, viewerSlug }: { page: PageKey; viewerSlug?: string }) {
  const me = useMe()
  const instance = useInstance()
  if (me.isPending || instance.isPending) {
    return (
      <p role="status" className="text-text-muted">
        Loading
      </p>
    )
  }
  if (me.isError || instance.isError) {
    return (
      <p role="alert" className="text-danger">
        Your account could not be loaded.
      </p>
    )
  }
  // Keyed by page, so each page starts fresh: its own default sort, no search, no filter and nothing
  // selected. Grid or list is the reader's preference and stays, since it is stored, not page state.
  return <Page key={page} page={page} me={me.data} instance={instance.data} viewerSlug={viewerSlug} />
}

function Page({ page, me, instance, viewerSlug }: { page: PageKey; me: Me; instance: Instance; viewerSlug?: string }) {
  const p = PAGES[page]
  const navigate = useNavigate()
  const toast = useToast()
  const [q, setQ] = useState('')
  // Each page has its default order: newest update first, and soonest to go offline on Expiring soon.
  const sortDefault: SortKey = page === 'archived' ? 'archived' : page === 'expiring' ? 'expires' : 'updated'
  const [sort, setSort] = useState<Sort>({ key: sortDefault, desc: false })
  const sortActive = sort.key !== sortDefault || sort.desc
  const [view, setView] = useStored<View>('od.view', 'grid', { read: (r) => (r === '"grid"' ? 'grid' : r === '"list"' ? 'list' : undefined), write: (v) => JSON.stringify(v) })
  const [chip, setChip] = useState('all')
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [deleting, setDeleting] = useState(false)
  const bulk = useBulkDrops()
  const deploy = useDeploy()
  // The selection belongs to the page and the view it was made in.
  const [madeIn, setMadeIn] = useState(`${page}:${view}`)
  if (madeIn !== `${page}:${view}`) {
    setMadeIn(`${page}:${view}`)
    setSelected(new Set())
  }

  // One listing per page. All five hooks are called, because a hook cannot be called conditionally,
  // and only the page's own is enabled.
  const own = useOwnDrops(page === 'mine' || page === 'expiring' || page === 'home')
  const archives = useArchivedDrops(page === 'archived')
  const shared = useSharedDrops(page === 'shared')
  const marks = useAllBookmarks(page === 'bookmarks')
  // Home's search is the server's: the words go out once the typing pauses, trimmed and lowercased
  // the way the browser-side filter reads them, so one search is one request and one cache entry.
  const homeQ = useDebounced(q.trim().toLowerCase(), 250)
  const home = useDrops(true, homeQ, page === 'home')
  const whole = page === 'archived' ? archives : page === 'mine' || page === 'expiring' ? own : page === 'shared' ? shared : page === 'bookmarks' ? marks : null
  const listing = whole ?? home
  const now = useMemo(() => new Date(), [])

  const base = useMemo(() => {
    if (page === 'home') return home.data?.pages.flatMap((pg) => pg.items) ?? []
    const all = whole?.data ?? []
    return page === 'expiring' ? expiring(all, now) : all
  }, [page, whole?.data, home.data, now])

  // Sorting Home by anything but its own order needs every page of it.
  const { hasNextPage: homeMore, isFetchingNextPage: homeFetching, fetchNextPage: homeNext } = home
  useEffect(() => {
    if (page === 'home' && sortActive && homeMore && !homeFetching) void homeNext()
  }, [page, sortActive, homeMore, homeFetching, homeNext])

  // Search and the chips are applied here on the whole listings; Home's search is the server's.
  const shown = useMemo(() => {
    let out = base
    if (q && page === 'archived') out = out.filter((d) => [d.name, d.url].some((v) => v?.toLowerCase().includes(q.trim().toLowerCase())))
    else if (q && page !== 'home') out = out.filter((d) => d.slug.includes(q.trim().toLowerCase()))
    if ((page === 'mine' || page === 'archived') && chip !== 'all') out = out.filter((d) => d.visibility === chip)
    // Home is paged by the server in its own order, newest update first, which is the default. Any
    // other order needs every drop, so Home then loads the rest (below) and sorts them here.
    return page === 'home' && !sortActive ? out : sortDrops(out, sort.key, me.id, now, sort.desc)
  }, [base, q, page, chip, sort, sortActive, me.id, now])
  // baseOf is the live version a card shows, what a new version dropped on it is built on.
  const baseOf = (slug: string) => shown.find((d) => d.slug === slug)?.currentDeploy?.id

  // Which card wears which badge: the one upload's state, keyed by its drop.
  const states = useMemo<Record<string, CardState>>(() => {
    const out: Record<string, CardState> = {}
    for (const d of base) {
      // This session's upload, or the server's waiting version, which every session and device sees.
      // Cards and rows show it on your own drops.
      const s = cardStateOf(d, deploy.stateOf(d.slug))
      if (s) out[d.slug] = s
    }
    return out
  }, [base, deploy])
  const selectable = page === 'mine' || page === 'expiring'
  // The drop zone is on Home and My drops (design/components/drop-zone.md): the bar, the N key, the
  // placeholder card and the phone's Choose a zip.
  const dropZone = page === 'mine' || page === 'home'
  const chips: Chip[] | undefined =
    page === 'mine' || page === 'archived'
      ? [
          { value: 'all', label: 'All', count: base.length },
          ...(['public', 'restricted', 'private'] as const).map((v) => ({ value: v, label: visibilityWord[v], count: base.filter((d) => d.visibility === v).length })),
        ].filter((c) => c.value !== 'private' || (instance.visibility?.allowPrivate ?? false) || c.count > 0)
      : undefined

  useKey('Escape', () => setSelected(new Set()), { enabled: selected.size > 0 })
  useKey('n', () => deploy.newDrop(), { enabled: dropZone })

  function onSort(key: SortKey) {
    setSort((s) => (s.key === key ? { key, desc: !s.desc } : { key, desc: false }))
  }

  function open(slug: string, where: OpenWhere) {
    const hash = where === 'overview' ? '' : `#${where}`
    void navigate(`/drops/${encodeURIComponent(slug)}${hash}`, { state: { page } })
  }

  // Keep filtered rows selected, but forget rows that left the active listing.
  const slugs = [...selected].filter((slug) => base.some((d) => d.slug === slug))
  if (whole?.isSuccess && selected.size !== slugs.length) {
    setSelected(new Set(slugs))
    if (!slugs.length) setDeleting(false)
  }
  const busy = bulk.extend.isPending || bulk.setVisibility.isPending || bulk.remove.isPending
  // Extend and visibility leave the selection standing, so a second action can follow; a delete
  // takes the rows with it, so it clears.
  const refused = (e: Error) => toast.show(detailOf(e), [], { role: 'alert' })
  // Extend is a month from today, only for drops that gain by it: a drop kept forever stays so and a
  // drop with more than a month left keeps it. The toast names what it left alone.
  function extendSelected() {
    const month = extendTo(instance)
    const until = Date.now() + daysOf(month) * 86400_000
    const foreverOnes: string[] = []
    const longOnes: string[] = []
    const toExtend: string[] = []
    for (const slug of slugs) {
      const d = base.find((x) => x.slug === slug)
      if (!d) continue
      if (d.expiresAt === null || d.retention === 'forever') foreverOnes.push(slug)
      else if (new Date(d.expiresAt).getTime() > until) longOnes.push(slug)
      else toExtend.push(slug)
    }
    const notes = [...foreverOnes.map((s) => `${s} is kept forever`), ...longOnes.map((s) => `${s} already has more than a month`)]
    const said = (n: number) => [n > 0 ? `${formatCount(n, 'drop')} extended` : 'Nothing to extend', ...notes].join(' · ')
    if (toExtend.length === 0) {
      toast.show(said(0))
      return
    }
    bulk.extend.mutate({ slugs: toExtend, retention: month }, { onSuccess: () => toast.show(said(toExtend.length)), onError: refused })
  }
  function setVisibilitySelected(v: Visibility) {
    bulk.setVisibility.mutate({ slugs, visibility: v }, { onSuccess: () => toast.show(`${formatCount(slugs.length, 'drop')} set to ${visibilityWord[v]}`), onError: refused })
  }
  function deleteSelected() {
    bulk.remove.mutate(
      { slugs },
      {
        onSuccess: () => {
          setDeleting(false)
          setSelected(new Set())
          toast.show(`${formatCount(slugs.length, 'drop')} deleted`)
        },
        onError: refused,
      },
    )
  }

  // An upload with no drop in the listing yet (a new drop on its way, or one whose outcome is
  // unresolved) stands first as a placeholder; once the drop is listed, its own card wears the badge.
  const cur = deploy.current
  const pendingState = cur && deploy.phase.name !== 'idle' && deploy.phase.name !== 'done' && !base.some((d) => d.slug === cur.slug) ? deploy.stateOf(cur.slug) : undefined
  const pendingCard = dropZone && cur && pendingState ? <PendingCard slug={cur.slug} state={pendingState} folder={cur.folder} onOpen={deploy.showOutcome} onCancel={deploy.canCancel ? deploy.cancel : undefined} /> : null

  const matches = (n: number, words: string) => `${n === 1 ? '1 drop matches' : `${n} drops match`} “${words}”`
  // A search's count is its own listing's total, in the words the server searched for. While the
  // answer is out, the cards on screen are the last search's, so the note says so rather than
  // pairing their count with the new words.
  const homeMatched = home.data?.pages[0]?.total
  const note =
    page === 'home'
      ? home.isPlaceholderData
        ? 'Searching…'
        : homeMatched === undefined
          ? formatCount(shown.length, 'drop')
          : homeQ
            ? matches(homeMatched, homeQ)
            : formatCount(homeMatched, 'drop')
      : q
        ? matches(shown.length, q)
        : formatCount(shown.length, 'drop')

  let results: ReactNode
  if (listing.isPending) {
    results = (
      <p role="status" className="text-sm text-text-muted">
        Loading drops
      </p>
    )
  } else if (listing.isError) {
    results = (
      <div className="space-y-2 rounded-card bg-danger-soft p-4">
        <p role="alert" className="text-sm text-danger">
          The drops could not be loaded. {detailOf(listing.error)}
        </p>
        <Button variant="outline" onClick={() => void listing.refetch()}>
          Try again
        </Button>
      </div>
    )
  } else if (page === 'archived') {
    if (shown.length) results = <Archived drops={shown} view={view} />
    else if (base.length) results = <EmptyState icon={<Filter />} title="No drops match these filters" text="" action={<Button variant="outline" onClick={() => { setQ(''); setChip('all') }}>Clear filters</Button>} />
    else results = <EmptyState icon={<Archive />} title="No archived drops" text="Archive a drop from its menu in My drops." action={<Link to="/mine" className={buttonClass({ variant: 'outline' })}>Go to My drops</Link>} />
  } else if (shown.length === 0 && q && !pendingCard) {
    results = (
      <EmptyState
        icon={<Search />}
        title={`No drops match “${q}”`}
        text={page === 'mine' ? 'Search looks at drop names.' : 'Search looks at drop names and addresses.'}
        action={
          <Button variant="outline" onClick={() => setQ('')}>
            Clear search
          </Button>
        }
      />
    )
  } else if (shown.length === 0 && page === 'mine' && chip !== 'all') {
    results = (
      <EmptyState
        icon={<Filter />}
        title="No drops match this filter"
        text={`${visibilityWord[chip as Visibility] ?? 'This filter'} has nothing here right now.`}
        action={
          <Button variant="outline" onClick={() => setChip('all')}>
            Clear filter
          </Button>
        }
      />
    )
  } else if (shown.length === 0 && dropZone && !pendingCard) {
    results = <DropHero onNewDrop={deploy.newDrop} onChooseZip={deploy.chooseZip} />
  } else if (shown.length === 0 && pendingCard) {
    results = <DropGrid drops={[]} me={me} page={page} states={states} pending={pendingCard} onOpen={open} />
  } else if (shown.length === 0) {
    results =
      page === 'expiring' ? (
        <EmptyState
          icon={<Hourglass />}
          title="Nothing expires this week"
          text="Your drops are all set for more than seven days, or kept forever."
          action={
            <Link to="/mine" className={buttonClass({ variant: 'secondary' })}>
              See your drops
            </Link>
          }
        />
      ) : page === 'shared' ? (
        <EmptyState icon={<UserCheck />} title="Nothing shared with you yet" text="When a colleague shares a drop with you, it shows up here." />
      ) : page === 'bookmarks' ? (
        <EmptyState icon={<Bookmark />} title="No bookmarks yet" text="Bookmark a drop to find it here." />
      ) : (
        <EmptyState icon={<Users />} title="No drops yet" text="Nobody has dropped anything on this instance yet." />
      )
  } else if (view === 'list') {
    results = (
      <Targets
        baseOf={baseOf}
        me={me}
        render={(targets, bind) => (
          <>
            {pendingCard && <div className="mb-3 max-w-xs">{pendingCard}</div>}
            <DropList drops={shown} me={me} page={page} states={states} sort={sort} onSort={onSort} selectable={selectable} selected={selected} onSelect={setSelected} onOpen={open} dragTargets={targets} bind={bind} />
          </>
        )}
      />
    )
  } else {
    results = <Targets me={me} baseOf={baseOf} render={(targets, bind) => <DropGrid drops={shown} me={me} page={page} states={states} pending={pendingCard} onOpen={open} dragTargets={targets} bind={bind} />} />
  }

  return (
    <FolderDropProvider
      enabled={dropZone || page === 'expiring' || !!deploy.pending}
      pending={deploy.pending}
      onDrop={(c, target) => deploy.offer(c, target, target ? baseOf(target) : undefined)}
    >
      {/* No page shows a title or description (design 1.35.0, as Home since 1.15.0): the header and
          the sidebar already say where you are, so the page's content leads. The heading stays for
          screen readers and as the focus target after navigation. */}
      <div className={cn('flex items-center justify-between gap-3', dropZone && 'mb-4 sm:mb-0')}>
        <div className="sr-only">
          <h1 tabIndex={-1} className="outline-none">
            {p.title}
          </h1>
        </div>
        {/* The phone's drop bar, laid out like the bar: the button on the left, the rule on the right. */}
        {dropZone && (
          <>
            <Button variant="outline" size="sm" onClick={deploy.chooseZip} className="shrink-0 sm:hidden">
              Choose a zip
            </Button>
            <p className="min-w-0 text-right text-xs text-text-muted sm:hidden">
              <span className="whitespace-nowrap">index.html at the top ·</span> <span className="whitespace-nowrap">up to {formatLimit(instance.limits.maxZipBytes)}</span>
            </p>
          </>
        )}
      </div>
      {/* No drop bar at the top (v2): New drop is in the sidebar, and while a folder is dragged over
          the page the panel shows where it goes. */}
      {dropZone && <FolderOverlay limit={formatLimit(instance.limits.maxZipBytes)} />}
      <Toolbar archived={page === 'archived'} chips={chips} chip={chip} onChip={setChip} q={q} onQ={setQ} sort={sort.key} sortActive={sortActive} onSort={(k) => setSort({ key: k, desc: false })} view={view} onView={setView} />
      {/* The count is said to screen readers only: the sidebar already shows each page's number, so
          the page does not repeat it in a line of its own. A search still announces its matches. */}
      <p role="status" aria-label="Results" className="sr-only">
        {!listing.isPending && !listing.isError && note}
      </p>
      <div className="mt-4">{results}</div>
      {page === 'home' && !sortActive && home.hasNextPage && (
        <div className="mt-4">
          <Button variant="outline" onClick={() => void home.fetchNextPage()} loading={home.isFetchingNextPage}>
            Load more
          </Button>
        </div>
      )}
      {viewerSlug && <Viewer slug={viewerSlug} order={shown.map((d) => d.slug)} page={page} me={me} instance={instance} />}
      {selected.size > 0 && <SelectionBar allowPrivate={instance.visibility?.allowPrivate ?? false} count={selected.size} onExtend={extendSelected} onVisibility={setVisibilitySelected} onDelete={() => setDeleting(true)} onClear={() => setSelected(new Set())} busy={busy} />}
      <Dialog
        open={deleting}
        onOpenChange={(o) => {
          if (!o) setDeleting(false)
        }}
        title={`Delete ${formatCount(slugs.length, 'drop')}`}
        description="This cannot be undone. Each address stops working within a minute, and the names become available to anyone."
        footer={
          <>
            <Button variant="outline" onClick={() => setDeleting(false)}>
              Cancel
            </Button>
            <Button variant="danger" loading={bulk.remove.isPending} onClick={deleteSelected}>
              Delete {formatCount(slugs.length, 'drop')}
            </Button>
          </>
        }
      >
        <ul className="max-h-60 overflow-auto font-mono text-label">
          {slugs.map((s) => {
            const d = shown.find((x) => x.slug === s) ?? base.find((x) => x.slug === s)
            return <li key={s}>{d ? hostOf(d) : s}</li>
          })}
        </ul>
        {bulk.remove.isError && (
          <p role="alert" className="text-sm text-danger">
            {detailOf(bulk.remove.error)}
          </p>
        )}
      </Dialog>
    </FolderDropProvider>
  )
}

