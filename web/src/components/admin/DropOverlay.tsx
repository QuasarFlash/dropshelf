import DropState from './DropState'
import ArchiveDialog from '../drops/ArchiveDialog'
import { keepLabel } from '../../lib/retention'
import { Archive, ArchiveRestore, ArrowRightLeft, ExternalLink, Trash2 } from 'lucide-react'
import { useEffect, useId, useRef, useState, type KeyboardEvent, type RefObject } from 'react'
import { Link } from 'react-router'
import { detailOf } from '../../api/client'
import { useAdminUsers, useDeleteDrop, useInstance, useTransferDrop, useUpdateRetention } from '../../api/queries'
import type { Drop } from '../../api/types'
import { hostOf } from '../../lib/drops'
import { expiryOf } from '../../lib/expiry'
import ExpiryMark from '../ExpiryMark'
import RetentionSelector from '../RetentionSelector'
import { Slot } from '../Slot'
import Avatar from '../ui/Avatar'
import Button from '../ui/Button'
import { buttonClass } from '../ui/buttonClass'
import Overlay from '../ui/Overlay'
import { Fact, Facts, Notice, Question, Section, WhoCanView } from './bits'
import { keptWords, storage } from './words'
import TransferForm from './TransferForm'

type Mode = null | 'transfer' | 'delete'

/**
 * DropOverlay is one drop in the system's overlay (design components/admin.md, Drop overlay): its
 * facts, Owner with Transfer… as a form inside the window, Stays online with the retention
 * chips and its own Save, and Delete drop… in the foot, beside Open in the viewer and Open website.
 * Delete turns the foot into its question; a deploy in flight refuses it there, with the server's
 * sentence.
 *
 * drop is the listing's row while it is in the listing, and the last one seen when a transfer has
 * taken it out of a filtered listing, so the window stays on the drop it was opened for.
 */
export default function DropOverlay({
  drop,
  onClose,
  onDeleted,
  onUpdated,
  onNotice,
  returnFocus,
  fallbackFocus,
}: {
  drop: Drop
  onClose: () => void
  onDeleted: (slug: string) => void
  onUpdated: (drop: Drop) => void
  onNotice: (text: string) => void
  returnFocus: () => HTMLElement | null | undefined
  fallbackFocus: RefObject<HTMLElement | null>
}) {
  const instance = useInstance()
  const users = useAdminUsers()
  const transfer = useTransferDrop()
  const update = useUpdateRetention(drop.slug)
  const [confirmed, setConfirmed] = useState<Drop>()
  const [change, setChange] = useState<Drop>()
  const del = useDeleteDrop(drop.slug, { confirmed })
  const archived = drop.state === 'archived'
  const [mode, setMode] = useState<Mode>(null)
  const [notice, setNotice] = useState('')
  const [keep, setKeep] = useState(drop.retention)
  const [savedAs, setSavedAs] = useState(drop.retention)
  const ids = useId()
  const titleRef = useRef<HTMLHeadingElement>(null)
  const transferRef = useRef<HTMLButtonElement>(null)
  const deleteRef = useRef<HTMLButtonElement>(null)
  const fieldRef = useRef<HTMLInputElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  const after = useRef<'transfer' | 'delete' | null>(null)
  const host = hostOf(drop)

  // The retention on the server moved (a save here, or another admin's): the chips follow it.
  if (drop.retention !== savedAs) {
    setSavedAs(drop.retention)
    setKeep(drop.retention)
  }

  useEffect(() => {
    if (mode === 'transfer') fieldRef.current?.focus()
    else if (mode === 'delete') cancelRef.current?.focus()
    else if (after.current) {
      ;(after.current === 'transfer' ? transferRef.current : deleteRef.current)?.focus()
      after.current = null
    }
  }, [mode])

  function say(text: string) {
    setNotice(text)
    onNotice(text)
  }
  function putAway() {
    after.current = mode === 'delete' ? 'delete' : 'transfer'
    transfer.reset()
    del.reset()
    setMode(null)
  }

  // Escape inside the open question or form puts it away, and the window stays; Close always closes.
  const staysOnEscape = {
    'data-escape-stays': '',
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        putAway()
      }
    },
  }

  const footer =
    mode === 'delete' ? (
      <div {...staysOnEscape}>
        <Question title={`Delete ${drop.slug}?`}>
          {confirmed?.state === 'archived' ? 'This permanently deletes every version, saved data and comments. Anyone can use ' : 'The drop will stop working within a minute. Anyone can use '}
          <span className="font-mono">{host}</span> afterwards. This cannot be undone.
        </Question>
        {del.isError && (
          <p role="alert" className="mb-3 text-label text-danger">
            {detailOf(del.error)}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2 max-[759px]:flex-col-reverse max-[759px]:items-stretch">
          <Button ref={cancelRef} variant="secondary" onClick={putAway}>
            Cancel
          </Button>
          <Button variant="danger" loading={del.isPending} onClick={() => del.mutate(undefined, { onSuccess: () => onDeleted(drop.slug) })}>
            Delete {drop.slug}
          </Button>
        </div>
      </div>
    ) : (
      <div className="flex flex-wrap items-center gap-2 max-[759px]:flex-col max-[759px]:items-stretch">
        <Button ref={deleteRef} variant="danger" onClick={() => { setConfirmed(drop); setMode('delete') }}>
          <Trash2 aria-hidden="true" />
          Delete drop…
        </Button>
        <Slot name="admin.drop.actions" slug={drop.slug} fallbackFocus={fallbackFocus} />
        <span className="flex-1 max-[759px]:hidden" />
        {drop.archiveRevision && (
          <Button variant="secondary" onClick={() => setChange(drop)}>
            {archived ? <ArchiveRestore aria-hidden="true" /> : <Archive aria-hidden="true" />}
            {archived ? 'Restore…' : 'Archive…'}
          </Button>
        )}
        {!archived && <Link to={`/drops/${encodeURIComponent(drop.slug)}`} className={buttonClass({ variant: 'secondary' })}>
          Open in the viewer
        </Link>}
        {!archived && <a href={drop.url} target="_blank" rel="noopener noreferrer" className={buttonClass({ variant: 'secondary' })}>
          <ExternalLink aria-hidden="true" />
          Open website
        </a>}
      </div>
    )

  const changed = keep !== '' && keep !== drop.retention
  return (
    <Overlay
      width="md"
      titleRef={titleRef}
      titleClassName="font-mono"
      title={drop.slug}
      subtitle={drop.name ? `${drop.name} · ${host}` : host}
      onRequestClose={onClose}
      returnFocus={returnFocus}
      footer={footer}
    >
      <div className="space-y-5">
        <Notice text={notice} className="mb-1" />
        <section aria-label={`About ${drop.slug}`}>
          <Facts label={`About ${drop.slug}`}>
            <Fact term="Owner">
              <Link to={`/users/${encodeURIComponent(drop.owner.id)}`} className="inline-flex items-center gap-1.5 font-medium hover:underline focus-ring">
                <Avatar name={drop.owner.name} email={drop.owner.email} userId={drop.owner.id} size={20} />
                {drop.owner.name || drop.owner.email}
              </Link>
              <span className="block text-xs text-text-muted">{drop.owner.email}</span>
            </Fact>
            <Fact term="State"><DropState drop={drop} /></Fact>
            <Fact term="Who can view">
              <WhoCanView visibility={drop.visibility} />
            </Fact>
            {archived ? (
              <>
                <Fact term="Archived on">{drop.archivedAt && new Date(drop.archivedAt).toLocaleString('en-GB')}</Fact>
                <Fact term="Automatic deletion">{drop.archiveExpiresAt ? new Date(drop.archiveExpiresAt).toLocaleString('en-GB') : 'Off'}</Fact>
                <Fact term="On restore">{keepLabel(drop.retention)}</Fact>
              </>
            ) : (
              <Fact term="Stays online">
                <ExpiryMark expiry={expiryOf(drop)} />
                <span className="block text-xs text-text-muted">{keptWords(drop.retention)}</span>
              </Fact>
            )}
            <Fact term={archived ? 'Archive storage' : 'Storage'}>{storage(drop.archivedBytes ?? drop.currentDeploy?.totalBytes ?? 0)}</Fact>
          </Facts>
        </section>
        <Section
          id={`${ids}-owner`}
          title="Owner"
          help={`Transfer gives this drop to another member as it is, address, versions and all, whatever their own limits. ${drop.owner.email} can no longer change it.`}
        >
          {mode === 'transfer' ? (
            <div {...staysOnEscape}>
            <TransferForm
              inputRef={fieldRef}
              people={users.data?.items ?? []}
              exclude={[drop.owner.email]}
              submitLabel="Transfer"
              pending={transfer.isPending}
              error={transfer.isError ? detailOf(transfer.error) : ''}
              onSubmit={(email) =>
                transfer.mutate(
                  { drop, email },
                  {
                    onSuccess: (d) => {
                      onUpdated(d)
                      say(`${drop.slug} now belongs to ${d.owner.email}.`)
                      after.current = 'transfer'
                      transfer.reset()
                      setMode(null)
                    },
                  },
                )
              }
              onCancel={putAway}
            />
            </div>
          ) : (
            <Button ref={transferRef} variant="secondary" onClick={() => setMode('transfer')}>
              <ArrowRightLeft aria-hidden="true" />
              Transfer…
            </Button>
          )}
        </Section>
        {!archived && (
          <Section id={`${ids}-availability`} title="Stays online" help="The days count from when you save this change.">
            {instance.data && (
              <form
                className="grid gap-3"
                onSubmit={(e) => {
                  e.preventDefault()
                  if (!changed) return
                  const v = keep
                  update.mutate(v, { onSuccess: (d) => {
                    onUpdated(d)
                    say(v === 'forever' ? `${drop.slug} is now kept forever.` : `${drop.slug} now stays online for ${keptWords(v).replace(/^Kept for /, '')}.`)
                  } })
                }}
              >
                <RetentionSelector value={keep} onChange={setKeep} rules={instance.data.retention} idPrefix={`${ids}-ret`} />
                {update.isError && (
                  <p role="alert" className="text-label text-danger">
                    {detailOf(update.error)}
                  </p>
                )}
                <div className="flex justify-end">
                  <Button type="submit" variant="secondary" loading={update.isPending} disabled={!changed}>
                    Save
                  </Button>
                </div>
              </form>
            )}
          </Section>
        )}
        {change && <ArchiveDialog admin action={change.state === 'archived' ? 'restore' : 'archive'} drop={change} onClose={() => setChange(undefined)} onDone={onClose} />}
      </div>
    </Overlay>
  )
}
