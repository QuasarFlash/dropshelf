import { Archive, ArchiveRestore, CalendarClock, Trash2 } from 'lucide-react'
import { useEffect, useId, useRef, useState, type KeyboardEvent, type RefObject } from 'react'
import { useNavigate } from 'react-router'
import { detailOf } from '../../api/client'
import { useArchiveAction, type ArchiveAction } from '../../api/queries'
import type { Drop } from '../../api/types'
import { useToast } from '../../hooks/useToast'
import { hostOf } from '../../lib/drops'
import { formatCount } from '../../lib/format'
import { keepLabel } from '../../lib/retention'
import Button from '../ui/Button'
import Dialog from '../ui/Dialog'
import { Input } from '../ui/Input'
import { visibilityWord } from './visibility'

const stamp = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'medium' })
const icons = { archive: Archive, restore: ArchiveRestore, delete: Trash2 }
const labels = { archive: 'Archive', restore: 'Restore', delete: 'Delete forever' }

export default function ArchiveDialog({ drop: initialDrop, action, onClose, onDone, fallbackFocus, admin: inAdmin = false, inline = false }: {
  drop: Drop
  action: ArchiveAction
  onClose: () => void
  onDone?: () => void
  fallbackFocus?: RefObject<HTMLElement | null>
  admin?: boolean
  inline?: boolean
}) {
  // A background refetch can replace the drop at this address during confirmation.
  const [drop] = useState(initialDrop)
  const id = useId()
  const [typed, setTyped] = useState('')
  const [now] = useState(() => Date.now())
  const cancel = useRef<HTMLButtonElement>(null)
  useEffect(() => { cancel.current?.focus() }, [])
  const navigate = useNavigate()
  const toast = useToast()
  const { slug, archivedDeploy, waitingVersion, archiveMaxAgeDays: days } = drop
  const name = drop.name || slug
  const own = drop.role === 'owner'
  const deleting = action === 'delete'
  const Icon = icons[action]
  const mutation = useArchiveAction(drop, (result) => {
    onClose()
    onDone?.()
    if (action === 'archive') {
      const when = result?.archiveExpiresAt
      const view = own
        ? { label: 'View archived', onClick: () => void navigate('/archived') }
        : { label: 'View in Admin', onClick: () => void navigate('/admin/drops') }
      toast.show(`${name} archived${when ? ` · Deletes ${stamp.format(new Date(when))}` : ''}`, inAdmin ? [] : [view])
    } else if (action === 'restore') {
      toast.show(`${name} restored`, [{ label: 'View drop', onClick: () => void navigate(`/drops/${encodeURIComponent(slug)}`) }])
    } else toast.show(`${name} deleted`)
  })

  function cancelOnEscape(event: KeyboardEvent<HTMLButtonElement>) {
    if (inline && event.key === 'Escape' && !mutation.isPending) {
      event.stopPropagation()
      onClose()
    }
  }

  const buttons = (
    <>
      <Button ref={inline ? cancel : undefined} variant="secondary" disabled={mutation.isPending} onClick={onClose} onKeyDown={cancelOnEscape}>
        Cancel
      </Button>
      <Button
        variant={deleting ? 'danger' : 'primary'}
        disabled={!drop.archiveRevision || (deleting && typed !== slug)}
        loading={mutation.isPending}
        onClick={() => mutation.mutate(action)}
        onKeyDown={cancelOnEscape}
      >
        {labels[action]}
      </Button>
    </>
  )
  const archive = action === 'archive' && (
    <>
      <p>
        {drop.currentDeploy ? 'This drop will go offline.' : `This draft will move to ${own ? 'Archived' : 'its owner’s archive'}.`}{' '}
        Its address stays reserved. You can restore it from {own ? 'Archived' : 'Admin → Drops'} with its versions, data and comments.
      </p>
      {!!days && (
        <p className="flex gap-2 rounded-md bg-warning-soft p-3 text-warning">
          <CalendarClock aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>Restore within <b>{formatCount(days, 'day')}</b> to avoid permanent deletion. If you archive now, the deadline is {stamp.format(new Date(now + days * 86400000))}.</span>
        </p>
      )}
    </>
  )
  const error = mutation.isError && <p role="alert" className="text-danger">{detailOf(mutation.error)}</p>

  if (inline && action === 'archive') {
    return (
      <div
        role="group"
        aria-label={`Confirm archiving ${slug}`}
        data-escape-stays
        className="grid gap-2.5 bg-sunken p-3 text-label animate-in fade-in slide-in-from-bottom-1 duration-200 motion-reduce:animate-none"
      >
        <div className="grid gap-1">
          <h3 className="flex items-center gap-1.5 font-semibold">
            <Archive aria-hidden="true" className="size-4" />
            Archive this drop?
          </h3>
          <code className="font-mono text-xs text-text-muted [overflow-wrap:anywhere]">{hostOf(drop)}</code>
        </div>
        {archive}
        {error}
        <div className="grid grid-cols-2 gap-1.5">{buttons}</div>
      </div>
    )
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => { if (!open && !mutation.isPending) onClose() }}
      fallbackFocus={fallbackFocus}
      icon={<Icon />}
      title={deleting ? `Delete ${name} forever?` : `${labels[action]} ${name}?`}
      description={hostOf(drop)}
      footer={buttons}
    >
      <div className="grid gap-3.5 text-label text-text">
        {archive}
        {!drop.archiveRevision && <p role="alert">Version details are unavailable. Refresh the page and try again.</p>}
        {action === 'restore' && drop.archiveRevision && (
          <>
            <p>{archivedDeploy
              ? `Version ${archivedDeploy.version} will go back online at the same address.${waitingVersion ? ` Draft v${waitingVersion.version} stays unpublished.` : ''}`
              : 'This drop will return to its owner’s list as an unpublished draft. Its address will stay reserved.'}</p>
            <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2.5 rounded-card bg-sunken p-3 [&_dd]:text-right [&_dd]:font-medium [&_dt]:text-text-muted">
              {drop.archiveExpiresAt && <><dt>Restore before</dt><dd>{stamp.format(new Date(drop.archiveExpiresAt))}</dd></>}
              {archivedDeploy && <><dt>Who can view</dt><dd>{visibilityWord[drop.visibility]}</dd></>}
              <dt>{archivedDeploy ? 'Stays online' : 'Kept for'}</dt><dd>{keepLabel(drop.retention)}</dd>
            </dl>
          </>
        )}
        {deleting && (
          <>
            <p>This will permanently delete the drop, its versions, data and comments. Anyone can use its address afterwards. This cannot be undone.</p>
            <div className="grid gap-1.5">
              <label htmlFor={id}>Type <code className="font-mono">{slug}</code> to confirm</label>
              <Input id={id} autoComplete="off" autoCapitalize="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />
            </div>
          </>
        )}
        {error}
      </div>
    </Dialog>
  )
}
