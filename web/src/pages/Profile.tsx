import { Camera, Layers, Pencil, Plus, Quote, Search, Trash2, Upload } from 'lucide-react'
import { useId, useMemo, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { flushSync } from 'react-dom'
import { Link, useNavigate, useParams } from 'react-router'
import { ApiError, detailOf } from '../api/client'
import { useInstance, useMe, useRemoveAvatar, useUpdateBio, useUploadAvatar, useUser, useUserDrops } from '../api/queries'
import type { Profile as ProfileT, User } from '../api/types'
import NotFound from '../components/NotFound'
import PhotoCrop from '../components/profile/PhotoCrop'
import DropGrid from '../components/drops/DropGrid'
import DropList from '../components/drops/DropList'
import Toolbar from '../components/drops/Toolbar'
import { cardStateOf, type CardState, type OpenWhere } from '../components/drops/state'
import Avatar from '../components/ui/Avatar'
import Badge from '../components/ui/Badge'
import Button from '../components/ui/Button'
import { buttonClass } from '../components/ui/buttonClass'
import TitleCount from '../components/ui/TitleCount'
import { cn } from '../components/ui/cn'
import EmptyState from '../components/ui/EmptyState'
import { Textarea } from '../components/ui/Input'
import * as Menu from '../components/ui/Menu'
import Tooltip from '../components/ui/Tooltip'
import { useDebounced } from '../hooks/useDebounced'
import { useStored } from '../hooks/useStored'
import { charsOver, formatCount, titleCountName } from '../lib/format'
import { firstName } from '../lib/people'

/**
 * capOf is the upload limit as a sentence, rounded down. Rounding down is the whole point: this line
 * is a promise about what the server will take, and a cap of 2097152 bytes read back as "2.1 MB"
 * would be a promise the server breaks with a 413 on a file of exactly that size. Decimal units,
 * which is what formatBytes and the deploy limits already mean by MB.
 */
function capOf(bytes: number): string {
  return bytes >= 1_000_000 ? `${Math.floor(bytes / 1_000_000)} MB` : `${Math.floor(bytes / 1000)} kB`
}

// The header's parts rise 6px into place on arrival, a few tens of milliseconds apart, and the bio's
// box does the same when it opens. Nothing moves with reduced motion.
const rise = 'animate-in fade-in slide-in-from-bottom-1.5 fill-mode-both duration-[320ms] ease-v2 motion-reduce:animate-none'

const NO_SELECTION = new Set<string>()

// The round button on the photo (design-system.html, Profile: .prof .ph), 30px on --raised at --e2 to
// the eye and 44px to a finger: on a touch screen an invisible ring widens it.
const photoButton =
  "absolute -right-0.5 -bottom-0.5 grid size-[30px] place-items-center rounded-full bg-raised text-text shadow-[var(--e2),0_0_0_1px_var(--line)] transition-colors duration-[120ms] hover:bg-sunken focus-ring disabled:opacity-60 data-[state=open]:bg-sunken [@media(pointer:coarse)]:after:absolute [@media(pointer:coarse)]:after:-inset-1.5 [@media(pointer:coarse)]:after:rounded-full [@media(pointer:coarse)]:after:content-['']"

/**
 * Profile is one member's page (design/components/profile.md): the person at full scale, with their
 * picture, name, the facts the profile answer carries and their bio, then their drops as this reader
 * may see them. On the reader's own page nothing is a form until they ask: the button on the photo
 * opens the file chooser, or a menu of Upload photo and Remove photo once there is an uploaded photo
 * to remove; a chosen file opens the crop step before it is sent. Edit bio turns the bio into its box
 * in place.
 *
 * Bookmarks are never shown here, and never asked for. They are private, and the privacy is the
 * server's: /api/v1/me/bookmarks reads the member off the session and never off a parameter.
 *
 * The member's drops come from /api/v1/users/{id}/drops rather than from the caller's own list
 * filtered here, because visibility is the server's decision: that route answers with what the asking
 * member may see, which is not what the owner may see. Nothing is filtered in this browser.
 *
 * The uploaded picture wins over the identity provider's, and initials stand in when there is
 * neither. The picture's URL is always the server's own avatarUrl, hash and all; it is never built
 * here, because only the server knows whether there is a picture and which version of it is current.
 */
export default function Profile() {
  const { id = '' } = useParams()
  const user = useUser(id)
  const me = useMe()
  const instance = useInstance()

  if (user.isPending || me.isPending || instance.isPending) return <HeaderSkeleton />
  if (user.isError && user.error instanceof ApiError && user.error.status === 404) {
    return <NotFound what="member" />
  }
  if (user.isError) return <p role="alert" className="text-label text-danger">This profile could not be loaded. {detailOf(user.error)}</p>
  if (me.isError || instance.isError) return <p role="alert" className="text-label text-danger">Your account could not be loaded.</p>

  const u = user.data
  return (
    <div>
      {/* Keyed by the member, so walking from one profile to another never carries an open editor or
          a half-typed bio across. */}
      <Identity key={u.id} u={u} own={u.id === me.data.id} maxBio={instance.data.profiles.maxBioBytes} maxAvatar={instance.data.profiles.maxAvatarBytes} />
      <MemberDrops key={`drops-${u.id}`} u={u} me={me.data} />
    </div>
  )
}

/** HeaderSkeleton holds the header's place while the three requests land, so the page does not jump. */
function HeaderSkeleton() {
  return (
    <div role="status" className="flex items-center gap-6 pt-3 pb-8 max-sm:gap-4">
      <span className="sr-only">Loading</span>
      <span aria-hidden="true" className="size-24 shrink-0 rounded-full bg-sunken max-sm:size-20" />
      <span aria-hidden="true" className="grid min-w-0 flex-1 gap-3">
        <span className="h-8 w-64 max-w-full rounded-sm bg-sunken" />
        <span className="h-4 w-80 max-w-full rounded-sm bg-sunken" />
      </span>
    </div>
  )
}

/**
 * Identity is the header (design-system.html, Profile): the picture at 96px in a surface ring, beside
 * it the name at the display size with an Admin pill for an admin, the email in a muted line, and
 * under the email the bio in a sunken box led by a faint quote mark. On the reader's own page it also
 * holds the picture menu, and a pencil in the bio's box that turns it into its editor in place.
 */
function Identity({ u, own, maxBio, maxAvatar }: { u: ProfileT; own: boolean; maxBio: number; maxAvatar: number }) {
  const nameId = useId()
  const bioId = useId()
  const ruleId = useId()
  const updateBio = useUpdateBio()
  const upload = useUploadAvatar()
  const remove = useRemoveAvatar()
  const file = useRef<HTMLInputElement>(null)
  const box = useRef<HTMLTextAreaElement>(null)
  const editButton = useRef<HTMLButtonElement>(null)
  // The file being cropped, between choosing it and uploading it.
  const [chosen, setChosen] = useState<File | null>(null)
  // null means the bio is shown, not edited. Anything else is the box's text, the empty string included.
  const [draft, setDraft] = useState<string | null>(null)

  const picture = u.avatarUrl ?? u.picture
  // Counted in bytes and trimmed first, because that is how the server counts and what it stores.
  const typed = (draft ?? '').trim()
  const over = charsOver(typed, maxBio)
  const changed = draft !== null && typed !== u.bio
  const tooLong = over > 0

  // Opening renders the box before the focus call, which flushSync guarantees from an event handler.
  function edit() {
    flushSync(() => setDraft(u.bio))
    const el = box.current
    if (el) {
      el.focus()
      el.setSelectionRange(el.value.length, el.value.length)
    }
  }
  function close() {
    flushSync(() => setDraft(null))
    editButton.current?.focus()
  }
  function save(e: FormEvent) {
    e.preventDefault()
    if (!changed || tooLong) return
    // The hook waits for the profile to be read again, so the bio shown afterwards is the server's.
    updateBio.mutate(typed, { onSuccess: () => close() })
  }

  // A chosen file goes to the crop step first. The value is cleared afterwards so that choosing the
  // same file twice opens it twice: a file input fires no change event when the file has not changed.
  function chooseFile(e: ChangeEvent<HTMLInputElement>) {
    const f = e.target.files?.[0]
    if (f) {
      upload.reset()
      setChosen(f)
    }
    e.target.value = ''
  }
  const rule = `PNG, JPEG or WebP, up to ${capOf(maxAvatar)}.`

  let bio = null
  if (own && draft !== null) {
    bio = (
      <form onSubmit={save} noValidate className={cn('grid min-w-0 gap-2', rise)}>
        <label htmlFor={bioId} className="sr-only">
          Bio
        </label>
        <Textarea
          id={bioId}
          ref={box}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Escape' && !updateBio.isPending) {
              e.stopPropagation()
              close()
            }
          }}
          rows={4}
          invalid={tooLong}
          aria-describedby={tooLong ? `${bioId}-count` : undefined}
          placeholder="A line or two on what you work on"
          className="block w-full"
        />
        {/* Nothing is counted while the bio fits. Past the cap, the line says how many characters to
            take out; the cap itself is in bytes, as the server counts, but characters are what a
            reader can remove. */}
        {tooLong && (
          <p id={`${bioId}-count`} role="alert" className="text-xs text-danger">
            This bio is {over === 1 ? '1 character' : `${over} characters`} too long.
          </p>
        )}
        {updateBio.isError && (
          <p role="alert" className="text-label text-danger">
            {detailOf(updateBio.error)}
          </p>
        )}
        <div className="flex justify-end gap-1.5">
          <Button variant="ghost" size="sm" onClick={close} disabled={updateBio.isPending}>
            Cancel
          </Button>
          <Button type="submit" size="sm" disabled={!changed || tooLong} loading={updateBio.isPending}>
            Save bio
          </Button>
        </div>
      </form>
    )
  } else if (u.bio) {
    bio = (
      // The box keeps the bio apart from the facts above it; the quote mark is decoration only. Edit bio
      // is the pencil at the box's top right, where it neither moves with the text nor wraps with it.
      <div className="flex items-start gap-3 rounded-card bg-sunken py-3 pr-2.5 pl-4">
        <Quote aria-hidden="true" className="mt-[3px] size-4 shrink-0 text-faint" />
        <p className="min-w-0 flex-1 text-sm whitespace-pre-wrap break-words">{u.bio}</p>
        {own && (
          <Tooltip label="Edit bio">
            <Button ref={editButton} variant="ghost" size="icon-sm" aria-label="Edit bio" onClick={edit} className="-my-1">
              <Pencil aria-hidden="true" />
            </Button>
          </Tooltip>
        )}
      </div>
    )
  } else if (own) {
    bio = (
      <Button ref={editButton} variant="secondary" size="sm" onClick={edit}>
        <Plus aria-hidden="true" />
        Add a bio
      </Button>
    )
  }

  return (
    // The column starts low enough that a name and email alone sit level with the photo's middle; a
    // bio under them then grows the column downwards instead of pushing the name up.
    <section aria-labelledby={nameId} className="flex items-start gap-6 pt-3 pb-8 max-sm:gap-4">
      <div className={cn('relative w-24 shrink-0 max-sm:w-20', rise)}>
        <Avatar name={u.name} email={u.email} src={picture ?? null} size={96} className="shadow-[0_0_0_4px_var(--surface),0_0_0_5px_var(--line)]" />
        {own && (
          <>
            {u.avatarUrl ? (
              <Menu.Root>
                <Menu.Trigger asChild>
                  <button type="button" aria-label="Change photo" title="Change photo" className={photoButton}>
                    <Camera aria-hidden="true" className="size-4" />
                  </button>
                </Menu.Trigger>
                <Menu.Content align="start" className="w-64">
                  {/* Disabled while the PUT is in flight: a second choice in that window would be a
                      second overlapping upload. */}
                  <Menu.Item disabled={upload.isPending} aria-describedby={ruleId} onSelect={() => file.current?.click()}>
                    <Upload aria-hidden="true" className="size-4" />
                    Upload photo
                  </Menu.Item>
                  <Menu.Item disabled={remove.isPending} onSelect={() => remove.mutate()}>
                    <Trash2 aria-hidden="true" className="size-4" />
                    Remove photo
                  </Menu.Item>
                  {/* The types and the size are the server's own, read from the instance answer, so
                      this line cannot drift into offering an upload the server would refuse. */}
                  <p id={ruleId} className="mt-1 border-t border-line px-2 pt-2 pb-1 text-xs text-text-muted">
                    {rule}
                  </p>
                </Menu.Content>
              </Menu.Root>
            ) : (
              // With no uploaded photo there is nothing to remove, so the button opens the file
              // chooser itself rather than a menu of one item. The identity provider's picture is not
              // this member's to remove either. The rule is said in the crop step.
              <button
                type="button"
                aria-label="Upload photo"
                title="Upload photo"
                aria-describedby={ruleId}
                disabled={upload.isPending}
                onClick={() => file.current?.click()}
                className={photoButton}
              >
                <Camera aria-hidden="true" className="size-4" />
                <span id={ruleId} className="sr-only">
                  {rule}
                </span>
              </button>
            )}
            <input ref={file} type="file" aria-label="Choose a photo" accept="image/png,image/jpeg,image/webp" tabIndex={-1} className="hidden" disabled={upload.isPending} onChange={chooseFile} />
            {chosen && (
              <PhotoCrop
                key={`${chosen.name}-${chosen.lastModified}-${chosen.size}`}
                file={chosen}
                maxBytes={maxAvatar}
                pending={upload.isPending}
                error={upload.isError ? detailOf(upload.error) : null}
                onCancel={() => setChosen(null)}
                onSave={(f) => upload.mutate(f, { onSuccess: () => setChosen(null) })}
              />
            )}
          </>
        )}
      </div>
      <div className={cn('min-w-0 flex-1 pt-4 delay-50 max-sm:pt-2.5', rise)}>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <h1 id={nameId} tabIndex={-1} className="min-w-0 text-[28px] leading-[34px] font-semibold tracking-[-.022em] break-words outline-none max-sm:text-xl max-sm:leading-7">
            {u.name || u.email}
          </h1>
          {u.admin && <Badge tone="accent">Admin</Badge>}
        </div>
        <p className="mt-1 min-w-0 text-sm break-all text-text-muted">
          <a href={`mailto:${u.email}`} className="rounded-sm text-text-muted no-underline hover:text-text hover:underline hover:underline-offset-3 focus-ring">
            {u.email}
          </a>
        </p>
        {bio && <div className="mt-4 max-w-[640px]">{bio}</div>}
        {upload.isPending && (
          <p role="status" className="mt-2 text-xs text-text-muted">
            Uploading your photo
          </p>
        )}
        {/* An upload refused while cropping is said in the crop step, which stays open for another try. */}
        {upload.isError && !chosen && (
          <p role="alert" className="mt-2 text-label text-danger">
            {detailOf(upload.error)}
          </p>
        )}
        {remove.isError && (
          <p role="alert" className="mt-2 text-label text-danger">
            {detailOf(remove.error)}
          </p>
        )}
      </div>
    </section>
  )
}

/**
 * MemberDrops is the member's drops as this reader may see them, under a section heading so the page
 * keeps one h1, with the toolbar's right half: search (the route's q, which matches addresses) and
 * Grid or List, the same choice as the dashboard's. The route keeps its own order and has no sort.
 * It answers with what the asking member may see, which is why a member with restricted drops can
 * read as empty here, and the sentence says which of the two it is.
 */
function MemberDrops({ u, me }: { u: ProfileT; me: User }) {
  const headingId = useId()
  const navigate = useNavigate()
  const own = u.id === me.id
  const [q, setQ] = useState('')
  const [view, setView] = useStored<'grid' | 'list'>('od.view', 'grid', { read: (r) => (r === '"grid"' ? 'grid' : r === '"list"' ? 'list' : undefined), write: (v) => JSON.stringify(v) })
  // The words go out once the typing pauses, trimmed and lowercased, so one search is one request.
  const words = useDebounced(q.trim().toLowerCase(), 250)
  const drops = useUserDrops(u.id, words)
  const items = useMemo(() => drops.data?.pages.flatMap((p) => p.items) ?? [], [drops.data])
  // A waiting version is the server's to say, and shows on the reader's own cards and rows.
  const states = useMemo(() => {
    const out: Record<string, CardState> = {}
    for (const d of items) {
      const s = d.owner.id === me.id ? cardStateOf(d, undefined) : undefined
      if (s) out[d.slug] = s
    }
    return out
  }, [items, me.id])
  // Your own profile reads like your own pages (the live version on a row's second line), a
  // colleague's like Home (the owner chip there).
  const page = own ? 'mine' : 'home'

  function open(slug: string, where: OpenWhere) {
    void navigate(`/drops/${encodeURIComponent(slug)}${where === 'overview' ? '' : `#${where}`}`, { state: { page } })
  }

  const note = drops.isPlaceholderData
    ? 'Searching…'
    : words
      ? `${items.length === 1 ? '1 drop matches' : `${items.length} drops match`} “${words}”`
      : formatCount(items.length, 'drop')

  let results
  if (drops.isPending) {
    results = (
      <p role="status" className="text-label text-text-muted">
        Loading drops
      </p>
    )
  } else if (drops.isError) {
    results = (
      <div className="space-y-2 rounded-card bg-danger-soft p-4">
        <p role="alert" className="text-label text-danger">
          The drops could not be loaded. {detailOf(drops.error)}
        </p>
        <Button variant="secondary" size="sm" onClick={() => void drops.refetch()}>
          Try again
        </Button>
      </div>
    )
  } else if (items.length === 0 && words) {
    results = (
      <EmptyState
        icon={<Search />}
        title={`No drops match “${words}”`}
        text="Search looks at drop addresses."
        action={
          <Button variant="secondary" onClick={() => setQ('')}>
            Clear search
          </Button>
        }
      />
    )
  } else if (items.length === 0 && own) {
    results = (
      <EmptyState
        icon={<Layers />}
        title="You have no drops yet."
        text="Drop a folder on My drops and it shows up here too."
        action={
          <Link to="/mine" className={cn(buttonClass({ variant: 'secondary' }), 'no-underline')}>
            Go to My drops
          </Link>
        }
      />
    )
  } else if (items.length === 0) {
    results = <EmptyState icon={<Layers />} title={`${firstName(u)} has no drops you can see.`} text="Private drops, and drops shared with other people only, don't show here." />
  } else if (view === 'list') {
    results = (
      <DropList
        drops={items}
        me={me}
        page={page}
        states={states}
        selectable={false}
        selected={NO_SELECTION}
        onSelect={() => {}}
        onOpen={open}
      />
    )
  } else {
    results = <DropGrid drops={items} me={me} page={page} states={states} onOpen={open} />
  }

  return (
    <section aria-labelledby={headingId}>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        {/* The count sits in the heading, after a divider: on a colleague's page it is what this reader
            may see, not all they own. The heading's name says it in words, "Drops, 12 you can see". */}
        <h2 id={headingId} aria-label={titleCountName('Drops', u.dropCount, own ? '' : ' you can see')} className="text-base font-semibold tracking-[-.008em]">
          <TitleCount title="Drops" count={u.dropCount} className="gap-2.5" countClassName="text-xs" />
        </h2>
        {/* No tools for a member with nothing to search or lay out. */}
        {(u.dropCount > 0 || q !== '') && (
          <div className="max-sm:w-full">
            <Toolbar q={q} onQ={setQ} view={view} onView={setView} />
          </div>
        )}
      </div>
      {/* The count is said to screen readers only: the heading already shows it once. */}
      <p role="status" aria-label="Results" className="sr-only">
        {!drops.isPending && !drops.isError && note}
      </p>
      {results}
      {drops.hasNextPage && (
        <div className="mt-4">
          <Button variant="secondary" onClick={() => void drops.fetchNextPage()} loading={drops.isFetchingNextPage}>
            Load more
          </Button>
        </div>
      )}
    </section>
  )
}
