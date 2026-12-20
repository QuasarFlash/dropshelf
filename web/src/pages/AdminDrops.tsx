import { ArrowRightLeft, Clock, Filter, Layers, Trash2, User as UserIcon } from 'lucide-react'
import { useId, useRef, useState, type RefObject } from 'react'
import { Link, useSearchParams } from 'react-router'
import { detailOf } from '../api/client'
import { BatchStopped, useAdminDrops, useAdminUsers, useBulkAdminDrops, useInstance } from '../api/queries'
import type { AdminDropFilters, Drop } from '../api/types'
import AdminPage, { Tools } from '../components/AdminPage'
import DropState from '../components/admin/DropState'
import Segmented from '../components/ui/Segmented'
import { keepLabel } from '../lib/retention'
import DropOverlay from '../components/admin/DropOverlay'
import TransferForm from '../components/admin/TransferForm'
import { Notice, SelectionBar, WhoCanView } from '../components/admin/bits'
import FoldingSearch from '../components/ui/FoldingSearch'
import { barAction, barDanger, dateWords, keptWords, states, stoppedSentence, storage } from '../components/admin/words'
import { fold } from '../components/admin/fold'
import { useSelection } from '../components/admin/useSelection'
import { EmptyState, LoadFailed, SkeletonRows } from '../components/connectors/bits'
import ExpiryMark from '../components/ExpiryMark'
import RetentionSelector from '../components/RetentionSelector'
import Avatar from '../components/ui/Avatar'
import Button from '../components/ui/Button'
import Checkbox from '../components/ui/Checkbox'
import DropPicture from '../components/ui/DropPicture'
import Dialog from '../components/ui/Dialog'
import { Select } from '../components/ui/Input'
import PersonPicker from '../components/ui/PersonPicker'
import { cn } from '../components/ui/cn'
import { useDebounced } from '../hooks/useDebounced'
import { rowKeys } from '../lib/connectors'
import { hostOf } from '../lib/drops'
import { expiryOf } from '../lib/expiry'
import { formatCount } from '../lib/format'

const th = cn(fold.th, fold.sticky)
const td = 'px-2.5 py-2'
// The picture is the first column to go when the table narrows; the phone leaves it out too.
const thumb = '@max-[960px]:hidden'
const drops = (n: number) => formatCount(n, 'drop')

// The values are the route's, which reads them in the configuration's vocabulary: a duration with a
// d suffix and a size in binary units. The labels say the same thing in the system's words; "or
// more" because the route matches at least this large.
const expiring = [
  { value: '', label: 'Any' },
  { value: '7d', label: 'Within 7 days' },
  { value: '30d', label: 'Within 30 days' },
]
const larger = [
  { value: '', label: 'Any' },
  { value: '10MB', label: '10 MB or more' },
  { value: '100MB', label: '100 MB or more' },
  { value: '1GB', label: '1 GB or more' },
]

/** AdminDrops is the admin panel's drops screen. */
export default function AdminDrops() {
  return <AdminPage title="Drops">{(_me, heading, tools) => <Drops heading={heading} tools={tools} />}</AdminPage>
}

/**
 * Drops is every live drop (design components/admin.md, Drops): Expiring, Size and Owner as labelled
 * filters and a search by address, on the admin bar, and a table whose rows hold facts and
 * open the drop's overlay, where transfer, online availability and delete live. Rows can be selected
 * for the same three, one request per drop: Transfer… to one new owner, Stays online… and
 * Delete…, which asks once and names the count.
 *
 * The owner filter is typed as an address, with the member suggestion field, and sent as an id,
 * which is what the route filters by. The address is looked up in the users listing, read only once
 * an owner is typed. An address that matches nobody sends no request: listing everyone's drops in
 * its place would answer a question the reader did not ask. ?owner= in the address fills it in, which
 * is how a member's overlay opens their drops here.
 *
 * There is no summary line over the table. How many drops the filters leave, and whose, is said to
 * screen readers only.
 */
function Drops({ heading, tools }: { heading: RefObject<HTMLHeadingElement | null>; tools: HTMLElement | null }) {
  const [params] = useSearchParams()
  const [state, setState] = useState<keyof typeof states>('all')
  const [expiry, setExpiry] = useState('')
  const [size, setSize] = useState('')
  const [ownerTyped, setOwnerTyped] = useState(() => params.get('owner') ?? '')
  const [searchTyped, setSearchTyped] = useState('')
  const ownerEmail = useDebounced(ownerTyped.trim().toLowerCase(), 250)
  const q = useDebounced(searchTyped.trim(), 250)
  const users = useAdminUsers(ownerTyped.trim() !== '' || ownerEmail !== '')
  const bulk = useBulkAdminDrops()
  const [open, setOpen] = useState<Drop | null>(null)
  const [notice, setNotice] = useState('')
  const [refusal, setRefusal] = useState('')
  // A question is asked about the drops selected when it opened, which the batch then changes. sent is
  // how many the last delete sent, once a refusal has shrunk the question to the drops left.
  const [asking, setAsking] = useState<null | { kind: 'transfer' | 'retention' | 'delete'; drops: Drop[]; sent?: number }>(null)
  const lastOpened = useRef<string | null>(null)
  const expiryId = useId()
  const sizeId = useId()
  const ownerId = useId()

  // undefined is no owner filter, a string the id to send, and null an address with no id yet: one
  // that names nobody, or one still being looked up.
  let owner: string | null | undefined
  if (ownerEmail !== '') owner = users.data ? (users.data.items.find((u) => u.email.toLowerCase() === ownerEmail)?.id ?? null) : null
  const ownerKnown = ownerEmail === '' || typeof owner === 'string'
  const ownerRow = typeof owner === 'string' ? users.data?.items.find((u) => u.id === owner) : undefined

  // Built with only the filters that are set, in a fixed order, so that one set of filters is one
  // cache entry and one address, whichever order they were chosen in.
  const filters: AdminDropFilters = {}
  if (state !== 'all') filters.state = state
  if (expiry) filters.expiring = expiry
  if (size) filters.larger = size
  if (typeof owner === 'string') filters.owner = owner
  if (q) filters.q = q
  const list = useAdminDrops(filters, ownerKnown)
  const items = ownerKnown ? (list.data?.pages.flatMap((p) => p.items) ?? []) : []
  const counts = ownerKnown ? list.data?.pages[0]?.stateCounts : undefined
  const filtered = !!(state !== 'all' || expiry || size || ownerEmail || q)
  // The typed owner is in the scope as well as its id: an address still being looked up shows no rows,
  // and it is a different question from the one the selection was made under.
  const sel = useSelection(
    items.map(selectionKey),
    JSON.stringify({ ...filters, ownerEmail }),
  )
  const chosen = sel.selected.map((s) => items.find((d) => selectionKey(d) === s)).filter((d): d is Drop => !!d)
  const busy = bulk.transfer.isPending || bulk.retention.isPending || bulk.remove.isPending
  // The overlay follows the listing's row while there is one, and keeps the last one seen when a
  // transfer has taken the drop out of a filtered listing.
  const shownDrop = open ? (items.find((d) => selectionKey(d) === selectionKey(open)) ?? open) : null

  const unknownOwner = ownerEmail !== '' && users.isSuccess && owner === null
  const note = unknownOwner
    ? 'No member has that address.'
    : list.data && ownerKnown
      ? `${filtered ? (items.length === 1 ? '1 drop matches' : `${items.length} drops match`) : drops(items.length)}${list.hasNextPage ? ' so far' : ''}${ownerRow ? ` · owned by ${ownerRow.name || ownerRow.email}` : ''}`
      : ''

  function say(text: string) {
    setRefusal('')
    setNotice(text)
  }
  function clearFilters() {
    setState('all')
    setExpiry('')
    setSize('')
    setOwnerTyped('')
    setSearchTyped('')
  }

  return (
    <div>
      <Tools at={tools}>
        <div className="flex w-full min-w-0 flex-wrap items-center justify-between gap-2">
          <div className="max-w-full overflow-x-auto">
            <Segmented
              label="Filter by state"
              value={state}
              options={Object.entries(states).map(([value, label]) => ({ value, label, count: counts?.[value] }))}
              onChange={(value) => {
                setState(value as keyof typeof states)
                if (value === 'archived') setExpiry('')
              }}
            />
          </div>
          <div className="flex flex-wrap items-center gap-2 max-[640px]:w-full">
            <FoldingSearch label="Search addresses" value={searchTyped} onChange={setSearchTyped} fill className="max-[640px]:w-full" />
            <label htmlFor={expiryId} className="flex items-center gap-2 text-xs text-text-muted max-[640px]:flex-1">
              Goes offline
              <Select id={expiryId} disabled={state === 'archived'} className="text-text max-[640px]:flex-1" value={expiry} onChange={(e) => setExpiry(e.target.value)}>
                {expiring.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </Select>
            </label>
            <label htmlFor={sizeId} className="flex items-center gap-2 text-xs text-text-muted max-[640px]:flex-1">
              Size
              <Select id={sizeId} className="text-text max-[640px]:flex-1" value={size} onChange={(e) => setSize(e.target.value)}>
                {larger.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </Select>
            </label>
            <span className="flex items-center gap-2 text-xs text-text-muted max-[640px]:w-full">
              <label htmlFor={ownerId}>Owner</label>
              <PersonPicker id={ownerId} value={ownerTyped} onChange={setOwnerTyped} people={users.data?.items ?? []} placeholder="Anyone" className="w-[124px] text-text max-[640px]:flex-1 [&_input]:h-8" />
            </span>
          </div>
        </div>
      </Tools>
      <p role="status" aria-label="Drops shown" className="sr-only">
        {note}
      </p>
      {ownerEmail !== '' && users.isError && (
        <p role="alert" className="mb-3 text-label text-danger">
          The members could not be read to find that owner. {detailOf(users.error)}
        </p>
      )}
      <Notice text={notice} alert={refusal} className="mb-3" />

      <div>
        {ownerKnown && list.isLoading && <SkeletonRows label="Loading drops" rows={6} />}
        {ownerKnown && list.isError && <LoadFailed what="The drops could not be loaded." detail={detailOf(list.error)} onRetry={() => void list.refetch()} />}
        {unknownOwner && (
          <EmptyState icon={<UserIcon aria-hidden="true" />} title="No member has that address" help="Pick someone from the suggestions, or check the spelling." action={<Button variant="secondary" onClick={() => setOwnerTyped('')}>Clear owner</Button>} />
        )}
        {ownerKnown && list.isSuccess && items.length === 0 &&
          (filtered ? (
            <EmptyState icon={<Filter aria-hidden="true" />} title="No drops match these filters" help="Search looks at drop addresses. Try a wider window or size." action={<Button variant="secondary" onClick={clearFilters}>Clear filters</Button>} />
          ) : (
            <EmptyState icon={<Layers aria-hidden="true" />} title="No drops yet" help="When members drop a folder, it shows up here." />
          ))}
        {items.length > 0 && (
          <div className={fold.open}>
            <table aria-label="Drops" className={fold.table}>
              <thead className={fold.thead}>
                <tr>
                  <th scope="col" className={cn(th, 'w-9 pr-0')}>
                    <Checkbox label="Select all shown" hideLabel checked={sel.all} onCheckedChange={(on) => sel.setAll(on === true)} className="align-middle" />
                  </th>
                  <td aria-hidden="true" className={cn(th, thumb, 'w-[84px]')} />
                  <th scope="col" className={th}>Drop</th>
                  <th scope="col" className={cn(th, 'w-[168px]')}>Owner</th>
                  <th scope="col" className={cn(th, 'w-[128px]')}>State</th>
                  <th scope="col" className={cn(th, 'w-[122px]')}>Who can view</th>
                  <th scope="col" className={cn(th, 'w-[148px]')}>Stays online</th>
                  <th scope="col" className={cn(th, 'w-[88px]')}>Storage</th>
                </tr>
              </thead>
              <tbody className={fold.tbody}>
                {items.map((d) => {
                  const on = sel.has(selectionKey(d))
                  return (
                    <tr key={d.slug} data-selected={on || undefined} className={cn(fold.row, fold.selectable, 'group/drow has-[:focus-visible]:outline-2 has-[:focus-visible]:-outline-offset-2 has-[:focus-visible]:outline-focus data-[selected]:bg-accent-soft')}>
                      <td className={cn('py-2 pr-0 pl-2.5', fold.select)}>
                        <Checkbox label={`Select ${d.slug}`} hideLabel checked={on} onClick={(e) => sel.toggle(selectionKey(d), !on, e.shiftKey)} className="relative z-10 align-middle" />
                      </td>
                      <td className={cn(td, thumb, fold.hide)}>
                        <div className="h-10 w-16 overflow-hidden rounded-sm shadow-[0_0_0_1px_var(--line)]">
                          <DropPicture slug={d.slug} className="aspect-auto h-10" />
                        </div>
                      </td>
                      <td className={cn('min-w-0', td, fold.main)}>
                        <button
                          type="button"
                          data-drop={d.slug}
                          onKeyDown={rowKeys('data-drop')}
                          onClick={() => {
                            lastOpened.current = d.slug
                            setOpen(d)
                          }}
                          // Named by the slug, as its checkbox and the overlay it opens are.
                          aria-label={d.slug}
                          className={cn('block max-w-full truncate text-left font-medium text-text outline-none after:absolute after:inset-0 after:content-[\'\']', !d.name && 'font-mono')}
                        >
                          {/* The name on top, the address under it; the address's suffix shows on hover or focus. A
                              drop with no name leads with its address. */}
                          {d.name || <Address d={d} />}
                        </button>
                        {d.name && (
                          <span className="block truncate font-mono text-xs text-text-muted">
                            <Address d={d} />
                          </span>
                        )}
                      </td>
                      <td className={cn(td, fold.meta)}>
                        <Link to={`/users/${encodeURIComponent(d.owner.id)}`} aria-label={`${d.owner.name || d.owner.email}, profile`} className="relative z-10 inline-flex max-w-full items-center gap-2 text-text-muted hover:text-text hover:underline focus-ring">
                          <Avatar name={d.owner.name} email={d.owner.email} userId={d.owner.id} size={20} className={fold.offPhone} />
                          <span className="truncate font-medium text-text">{d.owner.name || d.owner.email}</span>
                        </Link>
                      </td>
                      <td className={cn(td, fold.end)}><DropState drop={d} /></td>
                      <td className={cn(td, 'whitespace-nowrap', fold.meta)}>
                        <WhoCanView visibility={d.visibility} />
                      </td>
                      <td className={cn(td, fold.meta)}>
                        {d.archivedAt ? (
                          <>
                            <span title={new Date(d.archivedAt).toLocaleString()}>Archived {dateWords(d.archivedAt)}</span>
                            <span className="block text-xs text-text-muted">{keepLabel(d.retention)} on restore</span>
                          </>
                        ) : (
                          <>
                            <ExpiryMark expiry={expiryOf(d)} />
                            <span className={cn('block text-xs text-text-muted', fold.offPhone)}>{keptWords(d.retention)}</span>
                          </>
                        )}
                      </td>
                      <td className={cn(td, 'font-mono text-xs whitespace-nowrap', fold.meta)}>{storage(d.archivedBytes ?? d.currentDeploy?.totalBytes ?? 0)}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        {ownerKnown && list.hasNextPage && (
          <div className="mt-4 flex justify-center">
            <Button variant="secondary" onClick={() => void list.fetchNextPage()} loading={list.isFetchingNextPage}>
              Load more
            </Button>
          </div>
        )}
      </div>

      <SelectionBar count={sel.count} noun="drop" onClear={sel.clear}>
        <button type="button" className={barAction} disabled={busy} onClick={() => setAsking({ kind: 'transfer', drops: chosen })}>
          <ArrowRightLeft aria-hidden="true" />
          Transfer…
        </button>
        {!chosen.some((d) => d.state === 'archived') && (
          <button type="button" className={barAction} disabled={busy} onClick={() => setAsking({ kind: 'retention', drops: chosen })}>
            <Clock aria-hidden="true" />
            Stays online…
          </button>
        )}
        <button type="button" className={cn(barAction, barDanger)} disabled={busy} onClick={() => setAsking({ kind: 'delete', drops: chosen })}>
          <Trash2 aria-hidden="true" />
          Delete…
        </button>
      </SelectionBar>

      {asking?.kind === 'transfer' && (
        <TransferMany
          drops={asking.drops}
          pending={bulk.transfer.isPending}
          serverError={bulk.transfer.error}
          onCancel={() => {
            bulk.transfer.reset()
            setAsking(null)
          }}
          onConfirm={(email, selected) =>
            bulk.transfer.mutate(
              { drops: selected, email },
              {
                onSuccess: () => {
                  setAsking(null)
                  say(selected.length === 1 ? `${selected[0].slug} now belongs to ${email}.` : `${drops(selected.length)} now belong to ${email}.`)
                },
                onError: (e) => {
                  // Only the drops sent count towards done. Each successful transfer changed its revision.
                  if (e instanceof BatchStopped) setAsking({ kind: 'transfer', drops: selected.slice(e.done) })
                },
              },
            )
          }
          fallbackFocus={heading}
        />
      )}
      {asking?.kind === 'retention' && (
        <RetentionMany
          drops={asking.drops}
          sent={asking.sent}
          pending={bulk.retention.isPending}
          serverError={bulk.retention.error}
          onCancel={() => {
            bulk.retention.reset()
            setAsking(null)
          }}
          onConfirm={(retention) => {
            const selected = asking.drops
            bulk.retention.mutate(
              { drops: selected, retention },
              {
                onSuccess: () => {
                  setAsking(null)
                  const one = selected.length === 1
                  const who = one ? selected[0].slug : drops(selected.length)
                  say(retention === 'forever' ? `${who} ${one ? 'is' : 'are'} now kept forever.` : `${who} now ${one ? 'stays' : 'stay'} online for ${keptWords(retention).replace(/^Kept for /, '')}.`)
                },
                onError: (e) => {
                  if (e instanceof BatchStopped) setAsking({ kind: 'retention', drops: selected.slice(e.done), sent: selected.length })
                },
              },
            )
          }}
          fallbackFocus={heading}
        />
      )}
      {asking?.kind === 'delete' && (
        <DeleteMany
          drops={asking.drops}
          sent={asking.sent}
          pending={bulk.remove.isPending}
          serverError={bulk.remove.error}
          onCancel={() => {
            bulk.remove.reset()
            setAsking(null)
          }}
          onConfirm={() => {
            const them = asking.drops
            const slugs = them.map((d) => d.slug)
            setAsking({ kind: 'delete', drops: them })
            bulk.remove.mutate(
              { drops: them },
              {
                onSuccess: () => {
                  setAsking(null)
                  sel.clear()
                  say(slugs.length === 1 ? `${slugs[0]} was deleted.` : `${drops(slugs.length)} were deleted.`)
                },
                onError: (e) => {
                  // The drops before the refusal are gone, so the question shrinks to the ones left and
                  // asking again goes on from the one it stopped at.
                  if (e instanceof BatchStopped) setAsking({ kind: 'delete', drops: them.slice(e.done), sent: them.length })
                },
              },
            )
          }}
          fallbackFocus={heading}
        />
      )}

      {shownDrop && (
        <DropOverlay
          key={shownDrop.slug}
          drop={shownDrop}
          onUpdated={setOpen}
          onClose={() => setOpen(null)}
          onNotice={say}
          onDeleted={(slug) => {
            // The focus goes to the next row, or the one before it, once the window has closed.
            const i = items.findIndex((d) => d.slug === slug)
            lastOpened.current = items[i + 1]?.slug ?? items[i - 1]?.slug ?? null
            setOpen(null)
            say(`${slug} was deleted.`)
          }}
          fallbackFocus={heading}
          returnFocus={() => (lastOpened.current ? document.querySelector<HTMLElement>(`[data-drop="${CSS.escape(lastOpened.current)}"]`) : null) ?? heading.current}
        />
      )}
    </div>
  )
}

function DropList({ label, drops: list }: { label: string; drops: Drop[] }) {
  return (
    <ul aria-label={label} className="max-h-48 overflow-auto font-mono text-xs leading-5">
      {list.map((d) => (
        <li key={d.slug}>{hostOf(d)}</li>
      ))}
    </ul>
  )
}

/**
 * TransferMany gives each selected drop to one new owner, by address, one transfer per drop. A drop
 * the new owner already has is left out. The route answers an address nobody has with its own
 * sentence, at the first drop.
 */
function TransferMany({
  drops: list,
  pending,
  serverError,
  onCancel,
  onConfirm,
  fallbackFocus,
}: {
  drops: Drop[]
  pending: boolean
  serverError: Error | null
  onCancel: () => void
  onConfirm: (email: string, selected: Drop[]) => void
  fallbackFocus: RefObject<HTMLElement | null>
}) {
  const users = useAdminUsers()
  const [local, setLocal] = useState('')
  // How many the last transfer sent: the drops the new owner already had are left out of it.
  const [sent, setSent] = useState(list.length)
  const error = local || (serverError ? stoppedSentence(serverError, sent, (d, n) => (d ? `Moved ${d} of ${drops(n)}.` : 'Nothing was moved.')) : '')
  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) onCancel()
      }}
      title={`Transfer ${drops(list.length)}`}
      description="Each drop goes to the new owner as it is, address, versions and all, whatever their own limits. Its owner can no longer change it."
      fallbackFocus={fallbackFocus}
    >
      <DropList label="Drops to transfer" drops={list} />
      <TransferForm
        people={users.data?.items ?? []}
        exclude={[]}
        submitLabel="Transfer"
        pending={pending}
        error={error}
        onCancel={onCancel}
        onSubmit={(email) => {
          const selected = list.filter((d) => d.owner.email.toLowerCase() !== email.toLowerCase())
          if (selected.length === 0) return setLocal(`${email} already owns ${list.length === 1 ? 'it' : 'all of them'}.`)
          setLocal('')
          setSent(selected.length)
          onConfirm(email, selected)
        }}
      />
    </Dialog>
  )
}

/**
 * RetentionMany changes how long each selected drop is kept, with the drops list's own retention
 * chips. It starts on the length they share, else the instance's default. Each expiry is counted
 * from its save.
 */
function RetentionMany({
  drops: list,
  sent,
  pending,
  serverError,
  onCancel,
  onConfirm,
  fallbackFocus,
}: {
  drops: Drop[]
  sent?: number
  pending: boolean
  serverError: Error | null
  onCancel: () => void
  onConfirm: (retention: string) => void
  fallbackFocus: RefObject<HTMLElement | null>
}) {
  const instance = useInstance()
  const shared = list.every((d) => d.retention === list[0]?.retention) ? list[0]?.retention : undefined
  const [value, setValue] = useState(shared ?? instance.data?.retention.default ?? '')
  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) onCancel()
      }}
      title={`Stays online for ${drops(list.length)}`}
      description="The days count from when you save this change."
      fallbackFocus={fallbackFocus}
    >
      <DropList label="Drops to change" drops={list} />
      {instance.data && (
        <form
          id="retention-many"
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (value) onConfirm(value)
          }}
        >
          <RetentionSelector value={value} onChange={setValue} rules={instance.data.retention} idPrefix="admin-many" />
          {serverError && (
            <p role="alert" className="text-label text-danger">
              {stoppedSentence(serverError, sent ?? list.length, (d, n) => (d ? `Saved ${d} of ${drops(n)}.` : 'Nothing was saved.'))}
            </p>
          )}
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={onCancel}>
              Cancel
            </Button>
            <Button type="submit" loading={pending} disabled={!value}>
              Save
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  )
}

/**
 * DeleteMany asks once for every selected drop, naming the count and each address. After a refusal
 * partway it asks about the drops not yet deleted.
 */
function DeleteMany({
  drops: list,
  sent,
  pending,
  serverError,
  onCancel,
  onConfirm,
  fallbackFocus,
}: {
  drops: Drop[]
  /** sent is how many the last attempt sent, when a refusal has shrunk drops since. */
  sent?: number
  pending: boolean
  serverError: Error | null
  onCancel: () => void
  onConfirm: () => void
  fallbackFocus: RefObject<HTMLElement | null>
}) {
  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) onCancel()
      }}
      title={`Delete ${drops(list.length)}`}
      description="All versions, data and comments will be deleted. The names become available to anyone. This cannot be undone."
      fallbackFocus={fallbackFocus}
      footer={
        <>
          <Button variant="secondary" onClick={onCancel}>
            Cancel
          </Button>
          <Button variant="danger" loading={pending} onClick={onConfirm}>
            Delete {drops(list.length)}
          </Button>
        </>
      }
    >
      <DropList label="Drops to delete" drops={list} />
      {serverError && (
        <p role="alert" className="text-label text-danger">
          {stoppedSentence(serverError, sent ?? list.length, (d, n) => (d ? `Deleted ${d} of ${drops(n)}.` : 'Nothing was deleted.'))}
        </p>
      )}
    </Dialog>
  )
}

/** Address is a drop's slug, with the rest of its address, ".drop.example.com", while its row is hovered or focused. */
function Address({ d }: { d: Drop }) {
  return (
    <>
      {d.slug}
      <span className="hidden group-hover/drow:inline group-focus-within/drow:inline">{hostOf(d).slice(d.slug.length)}</span>
    </>
  )
}

// Reusing an address must never transfer a selection to the new occupant.
function selectionKey(drop: Drop) {
  return `${drop.slug}:${drop.archiveRevision ?? drop.createdAt}`
}
