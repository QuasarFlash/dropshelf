import { ArrowRightLeft, UserCheck, UserX } from 'lucide-react'
import { useEffect, useId, useRef, useState, type KeyboardEvent, type RefObject } from 'react'
import { Link } from 'react-router'
import { detailOf } from '../../api/client'
import { useSetUserDisabled, useTransferAll, useUpdateAdminUser } from '../../api/queries'
import type { AdminUser, User } from '../../api/types'
import { relative } from '../../lib/expiry'
import { formatCount } from '../../lib/format'
import { Slot } from '../Slot'
import Button from '../ui/Button'
import Overlay from '../ui/Overlay'
import { Fact, Facts, Notice, Question, RoleChip, Section, StateWord, YouTag } from './bits'
import { dateWords, disableConsequences, storage } from './words'
import RolesNote from './RolesNote'
import TransferForm from './TransferForm'

type Mode = null | 'transfer' | 'disable'

/**
 * MemberOverlay is one member in the system's overlay (design components/admin.md, Member overlay):
 * their facts, Role with How roles are set unfolding in place, Their drops with Transfer all drops…
 * as a form inside the window, and Disable… or Enable in the foot. Every question is asked inside the
 * window: Disable… turns the foot into its question, and Escape inside a question or the form puts
 * it away and leaves the window open.
 *
 * user is the listing's row, refreshed behind the window after every action, so the facts follow
 * what the server has. onNotice also tells the page, for when the window is closed.
 */
export default function MemberOverlay({
  user,
  me,
  users,
  onClose,
  onNotice,
  returnFocus,
  fallbackFocus,
}: {
  user: AdminUser
  me: User
  users: AdminUser[]
  onClose: () => void
  onNotice: (text: string) => void
  returnFocus: () => HTMLElement | null | undefined
  fallbackFocus: RefObject<HTMLElement | null>
}) {
  const disable = useSetUserDisabled()
  const enable = useUpdateAdminUser()
  const transfer = useTransferAll()
  const [mode, setMode] = useState<Mode>(null)
  const [roles, setRoles] = useState(false)
  const [notice, setNotice] = useState('')
  // A typed address refused before anything is sent: one nobody has, or this member's own.
  const [refused, setRefused] = useState('')
  const ids = useId()
  const titleRef = useRef<HTMLHeadingElement>(null)
  const toggleRef = useRef<HTMLButtonElement>(null)
  const transferRef = useRef<HTMLButtonElement>(null)
  const fieldRef = useRef<HTMLInputElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  // Where the focus goes once the current mode is put away or has done its work.
  const after = useRef<'toggle' | 'transfer' | 'title' | null>(null)
  const self = user.id === me.id
  const off = user.disabledAt !== null

  useEffect(() => {
    if (mode === 'transfer') fieldRef.current?.focus()
    else if (mode === 'disable') cancelRef.current?.focus()
    else if (after.current) {
      const to = after.current === 'toggle' ? toggleRef.current : after.current === 'transfer' ? (transferRef.current ?? titleRef.current) : titleRef.current
      after.current = null
      to?.focus()
    }
  }, [mode])

  function say(text: string) {
    setNotice(text)
    onNotice(text)
  }
  function putAway() {
    after.current = mode === 'disable' ? 'toggle' : 'transfer'
    disable.reset()
    transfer.reset()
    setRefused('')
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

  function doTransfer(email: string) {
    const to = users.find((u) => u.email.toLowerCase() === email.toLowerCase())
    if (!to || to.id === user.id) {
      transfer.reset()
      setRefused(to ? `${to.email} is the member whose drops move. Pick someone else.` : 'No member has that address.')
      return
    }
    setRefused('')
    transfer.mutate(
      { id: user.id, to: to.id },
      {
        onSuccess: (r) => {
          say(`Moved ${formatCount(r.moved.length, 'drop')} from ${user.email} to ${to.email}.`)
          after.current = 'title'
          transfer.reset()
          setMode(null)
        },
      },
    )
  }

  // A transfer that stopped partway has moved the drops before it; the listing behind the window has
  // been read again by the time this shows, so the count left is the server's.
  const transferError = refused
    ? refused
    : transfer.isError
      ? `${detailOf(transfer.error)}${user.stats.drops > 0 ? ` ${formatCount(user.stats.drops, 'drop')} ${user.stats.drops === 1 ? 'is' : 'are'} still with ${user.email}. Transfer again to finish.` : ''}`
      : ''

  let footer
  if (mode === 'disable') {
    footer = (
      <div {...staysOnEscape}>
        <Question title={`Disable ${user.email}?`}>{disableConsequences}</Question>
        {disable.isError && (
          <p role="alert" className="mb-3 text-label text-danger">
            {detailOf(disable.error)}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2 max-[759px]:flex-col-reverse max-[759px]:items-stretch">
          <Button ref={cancelRef} variant="secondary" onClick={putAway}>
            Cancel
          </Button>
          <Button
            variant="danger"
            loading={disable.isPending}
            onClick={() =>
              disable.mutate(
                { id: user.id, disabled: true },
                {
                  onSuccess: () => {
                    say(`${user.email} is disabled. Their drops stay up, and Transfer all moves them to someone else.`)
                    after.current = user.stats.drops > 0 ? 'transfer' : 'title'
                    disable.reset()
                    setMode(null)
                  },
                },
              )
            }
          >
            Disable {user.email}
          </Button>
        </div>
      </div>
    )
  } else {
    footer = (
      <div className="flex flex-wrap items-center gap-2">
        {self ? (
          <p className="text-label text-text-muted">You can't disable yourself. Ask another admin.</p>
        ) : off ? (
          <Button
            ref={toggleRef}
            variant="secondary"
            loading={enable.isPending}
            onClick={() =>
              enable.mutate(
                { id: user.id, body: { disabled: false } },
                {
                  onSuccess: () => {
                    say(`${user.email} is enabled again.`)
                    toggleRef.current?.focus()
                  },
                },
              )
            }
          >
            <UserCheck aria-hidden="true" />
            Enable
          </Button>
        ) : (
          <Button ref={toggleRef} variant="danger" onClick={() => setMode('disable')}>
            <UserX aria-hidden="true" />
            Disable…
          </Button>
        )}
        <Slot name="admin.user.actions" user={user} fallbackFocus={fallbackFocus} />
        {enable.isError && (
          <p role="alert" className="w-full text-label text-danger">
            {detailOf(enable.error)}
          </p>
        )}
      </div>
    )
  }

  return (
    <Overlay
      width="md"
      titleRef={titleRef}
      title={
        <>
          {user.name || user.email}
          {self && <YouTag />}
        </>
      }
      subtitle={user.email}
      headerRight={off ? <StateWord disabled /> : undefined}
      onRequestClose={onClose}
      returnFocus={returnFocus}
      footer={footer}
    >
      <div className="space-y-5">
        <Notice text={notice} className="mb-1" />
        <section aria-label={`About ${user.name || user.email}`}>
          <Facts label={`About ${user.name || user.email}`}>
            <Fact term="Role">
              <span className="inline-flex flex-wrap items-center gap-x-2">
                <RoleChip admin={user.admin} />
                <button type="button" aria-expanded={roles} aria-controls={`${ids}-roles`} onClick={() => setRoles((r) => !r)} className="text-label text-accent-text underline underline-offset-2 hover:text-accent-hover focus-ring">
                  How roles are set
                </button>
              </span>
              {roles && <RolesNote id={`${ids}-roles`} user={user} self={self} />}
            </Fact>
            <Fact term="State">{off && user.disabledAt ? `Disabled since ${dateWords(user.disabledAt)}` : 'Active'}</Fact>
            <Fact term="Drops">
              <span className="inline-flex flex-wrap items-center gap-x-2">
                <span>{formatCount(user.stats.drops, 'drop')}</span>
                <Slot name="admin.user.drops" user={user} />
                {user.stats.drops > 0 && (
                  <Link to={`/admin/drops?owner=${encodeURIComponent(user.email)}`} className="text-label text-accent-text underline underline-offset-2 hover:text-accent-hover focus-ring">
                    See their drops
                  </Link>
                )}
              </span>
            </Fact>
            <Fact term="Live storage">
              <span className="inline-flex flex-wrap items-center gap-x-2">
                <span>{storage(user.stats.liveBytes)}</span>
                <Slot name="admin.user.bytes" user={user} />
              </span>
            </Fact>
            <Fact term="Archive storage">{storage(user.stats.archivedBytes ?? 0)}</Fact>
            <Fact term="Last sign-in">
              <span title={user.lastLoginAt}>{relative(new Date(), new Date(user.lastLoginAt))}</span>
            </Fact>
            <Fact term="First sign-in">{dateWords(user.createdAt)}</Fact>
          </Facts>
        </section>
        <Section
          id={`${ids}-drops`}
          title="Their drops"
          help="Transfer gives every live drop they own to another member, whatever that member's own limits. A transfer that stops partway has moved the drops before it, and running it again finishes the job."
        >
          {mode === 'transfer' ? (
            <div {...staysOnEscape}>
            <TransferForm
              inputRef={fieldRef}
              people={users}
              exclude={[user.email]}
              submitLabel="Transfer all"
              pending={transfer.isPending}
              error={transferError}
              onSubmit={doTransfer}
              onCancel={putAway}
            />
            </div>
          ) : user.stats.drops === 0 ? (
            <p className="text-label text-text-muted">They own no drops.</p>
          ) : (
            <Button ref={transferRef} variant="secondary" onClick={() => setMode('transfer')}>
              <ArrowRightLeft aria-hidden="true" />
              Transfer all drops…
            </Button>
          )}
        </Section>
      </div>
    </Overlay>
  )
}
