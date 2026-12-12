import { Check, CircleAlert, KeyRound, Plug, Plus, RefreshCw, Sparkles, Terminal } from 'lucide-react'
import { useEffect, useId, useRef, useState, type FormEvent, type RefObject } from 'react'
import { Link } from 'react-router'
import { ApiError, detailOf } from '../../api/client'
import { useCreateToken, useInstance, useRevokeToken, useTokens } from '../../api/queries'
import type { Instance, NewToken, Token } from '../../api/types'
import ExpiryMark from '../ExpiryMark'
import Button from '../ui/Button'
import { buttonClass } from '../ui/buttonClass'
import { cn } from '../ui/cn'
import CopyButton from '../ui/CopyButton'
import Dialog from '../ui/Dialog'
import { Input } from '../ui/Input'
import { expiryOf, relative } from '../../lib/expiry'
import { dateFormat, lifetimeLabel, msOf } from '../../lib/retention'
import { day, dayFormat } from './day'
import { useOpenConnect } from '../connect/openConnect'
import { Dot, Row, Rows, SectionHead, Tile, emptyRow } from './rows'

// The lifetimes worth offering. They are a starting point rather than a rule: the instance's ceiling
// clips them and the instance's own default joins them, in lifetimes() below.
const choices = ['7d', '30d', '90d', '365d']

/**
 * lifetimes are the expiry choices this instance will actually honour. The server caps a longer
 * expiresIn silently and answers with the shorter expiresAt, so a choice above maxTTL is not an
 * error the reader can learn from: it is a token that expires sooner than the one they asked for,
 * with nothing on screen having said so. Clipping the list is what stands between them and that.
 *
 * Every lifetime here goes through msOf, because a token TTL is not held to the whole days retention
 * is: internal/config asks only that these two are positive and that the default is not above the
 * ceiling, so a ceiling of 732h and a default of 12h both reach this page as Go durations. Read as
 * milliseconds they compare with the four choices like anything else, which is why a ceiling in
 * hours still offers the whole-day choices under it and a sub-day default sorts first.
 *
 * Two rules follow. An instance whose ceiling is under every choice still has to offer something,
 * and the one lifetime it certainly honours is the ceiling itself. And the instance's own default is
 * always in the list, because the tiles start on it: a default matching no tile is a control that
 * shows no lifetime and submits one, which is the mismatch the retention selector already spent a
 * round closing. The server refuses a config whose defaultTTL is above its maxTTL, so adding the
 * default cannot widen the ceiling.
 */
function lifetimes(rules: Instance['tokens']): string[] {
  const max = msOf(rules.maxTTL)
  const under = choices.filter((c) => msOf(c) <= max)
  const offered = under.length > 0 ? under : [rules.maxTTL]
  if (!offered.includes(rules.defaultTTL)) offered.push(rules.defaultTTL)
  // In order of length. A lifetime msOf cannot read makes this comparator answer NaN, which sort
  // treats as a tie rather than as an ordering, so such a value keeps its insertion position
  // instead of sorting anywhere in particular. That is a statement about what would happen and
  // not about what does: the only two values that reach here are the instance's ceiling and its
  // default, and the parser reads every shape internal/config can emit for either, so a conforming
  // server cannot produce one. If that ever stops being true, the fix is a total ordering here and
  // not a comment.
  return offered.sort((a, b) => msOf(a) - msOf(b))
}

// The lifetimes are a segmented control (design-system.html, Segmented control) built from radios:
// the track holds them, the chosen one is a raised surface. The radio inside is sr-only, so the focus
// ring is drawn from its focus.
const track = 'flex w-full max-w-[520px] gap-0.5 rounded-md bg-sunken p-0.5 shadow-[inset_0_0_0_1px_var(--line)]'
const tile =
  'flex h-7 min-w-0 flex-1 cursor-pointer items-center justify-center rounded-inner px-2 text-label font-medium whitespace-nowrap text-text-muted transition-colors duration-[120ms] hover:text-text has-[:checked]:bg-surface has-[:checked]:text-text has-[:checked]:shadow-[var(--e1),0_0_0_1px_var(--line)] dark:has-[:checked]:bg-raised has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-focus motion-reduce:transition-none'

// The create panel rises 6px into place over 220ms as it opens, as Profile's parts do on arrival.
// Nothing moves with reduced motion.
const rise = 'animate-in fade-in slide-in-from-bottom-1.5 fill-mode-both duration-[220ms] ease-v2 motion-reduce:animate-none'

/** Where the focus goes after a revoke: the row now at the revoked row's place in the same list. */
type After = { id: string; app: boolean; index: number }

/**
 * TokenLists is the two lists of the Connections page that hold a member's own credentials
 * (design/components/tokens.md): the apps an agent signed in from and the tokens a member made, as
 * two-line rows split on oauth, a token created on demand with a lifetime the instance allows, and
 * the plaintext copied in the one moment it exists. heading is the page's title, where the focus
 * goes when nothing better survives.
 *
 * A token is the only credential this dashboard ever shows the reader, so three things are
 * deliberate. The plaintext is on screen once and there is no second chance to read it, which is the
 * server's behaviour and not a limitation of this page; Copy token is the primary button and Close
 * asks once when nothing was copied. Screen readers hear that the token exists and must be copied,
 * never the secret itself. And every row says when its token expires in words rather than only as a
 * date, so a credential that stopped working last month does not read as one that is still live.
 */
export default function TokenLists({ heading }: { heading: RefObject<HTMLHeadingElement | null> }) {
  const instance = useInstance()
  const openConnect = useOpenConnect()
  const tokens = useTokens()
  const create = useCreateToken()
  const revoke = useRevokeToken()
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('')
  const [nameMissing, setNameMissing] = useState(false)
  const [expiresIn, setExpiresIn] = useState<string | null>(null)
  const [fresh, setFresh] = useState<NewToken | null>(null)
  const [copied, setCopied] = useState(false)
  const [guard, setGuard] = useState(false)
  const [said, setSaid] = useState('')
  const [notice, setNotice] = useState('')
  const [revoking, setRevoking] = useState<Token | null>(null)
  const ids = { name: useId(), nameHint: useId(), nameError: useId(), when: useId(), ceiling: useId(), tokens: useId(), apps: useId(), panel: useId(), fresh: useId() }

  const createButton = useRef<HTMLButtonElement>(null)
  const nameInput = useRef<HTMLInputElement>(null)
  const copyButton = useRef<HTMLButtonElement>(null)
  const guardCancel = useRef<HTMLButtonElement>(null)
  const rowButtons = useRef(new Map<string, HTMLButtonElement>())
  const revokeFallback = useRef<HTMLElement | null>(null)

  // A control that the next render puts on screen, to be focused once it is there: the panel's Name
  // when it opens, Copy token when the token arrives, Create token when either closes.
  const pendingFocus = useRef<RefObject<HTMLElement | null> | null>(null)
  // The revoked row, until the list without it is on screen.
  const after = useRef<After | null>(null)

  const items = tokens.data?.items
  // Both run after every render, because what they wait for arrives with a render of its own: the
  // panel or the new token mounting, and the list coming back without the revoked row. A revoke's
  // hook refetches before the dialog closes, but the commit with the new rows can still come later.
  useEffect(() => {
    const target = pendingFocus.current
    if (!target) return
    pendingFocus.current = null
    ;(target.current ?? heading.current)?.focus()
  })
  useEffect(() => {
    const gone = after.current
    if (!gone || !items || items.some((t) => t.id === gone.id)) return
    after.current = null
    const list = items.filter((t) => Boolean(t.oauth) === gone.app)
    const next = list[Math.min(gone.index, list.length - 1)]
    const target = (next && rowButtons.current.get(next.id)) || heading.current
    // The dialog restores the focus when it finishes closing, and its opener went with the row, so
    // it falls back to this. Focusing now as well covers a dialog that has already closed.
    revokeFallback.current = target
    target?.focus()
  })

  const rules = instance.data?.tokens
  const options = rules ? lifetimes(rules) : []
  const selected = expiresIn ?? rules?.defaultTTL ?? ''
  const now = new Date()
  const personal = items?.filter((t) => !t.oauth) ?? []
  const apps = items?.filter((t) => t.oauth) ?? []
  const ready = tokens.data !== undefined
  // The form's bounds are the instance's, so nothing offers to create a token before they arrive.
  // Opening a form against a guessed default would offer a lifetime this instance may cap without a
  // word.
  const canCreate = rules !== undefined
  const empty = ready && personal.length === 0 && !open && !fresh
  const taken = name.trim() !== '' && personal.find((t) => t.name.toLowerCase() === name.trim().toLowerCase())

  function openPanel() {
    setOpen(true)
    setNotice('')
    pendingFocus.current = nameInput
  }

  function closePanel() {
    setOpen(false)
    setName('')
    setNameMissing(false)
    setExpiresIn(null)
    create.reset()
    pendingFocus.current = createButton
  }

  function submit(e: FormEvent) {
    e.preventDefault()
    const trimmed = name.trim()
    // Create token is never disabled for an empty name: a button that does nothing explains nothing.
    if (trimmed === '') {
      setNameMissing(true)
      nameInput.current?.focus()
      return
    }
    create.mutate(
      { name: trimmed, expiresIn: selected },
      {
        onSuccess: (t) => {
          setFresh(t)
          setCopied(false)
          setGuard(false)
          setOpen(false)
          setName('')
          setExpiresIn(null)
          setNotice('')
          // The moment, not the secret: the sentence is what a screen reader hears, and the focus on
          // Copy token is what they do next. The plaintext is there to read, not read out.
          setSaid(`Token ${t.name} created. It is shown once, so copy it now.`)
          pendingFocus.current = copyButton
        },
      },
    )
  }

  // Shown once means kept nowhere after: the page's copy goes, and the mutation's answer, which holds
  // the same plaintext, is reset so the cache lets go of it too.
  function closeFresh() {
    setFresh(null)
    create.reset()
    setGuard(false)
    setSaid('')
    pendingFocus.current = createButton
  }

  function done() {
    if (copied) {
      closeFresh()
      return
    }
    // Once, in place, never a second dialog: the token is still on screen beside the question.
    setGuard(true)
    pendingFocus.current = guardCancel
  }

  // One close for Cancel, for Escape and for a revoke that worked, so a refusal cannot follow the
  // dialog to the next token: Cancel is a button and does not go through onOpenChange, so a reset
  // written there alone would leave the last error under the dialog the reader opens next.
  function closeRevoke() {
    revoke.reset()
    setRevoking(null)
  }

  function startRevoke(t: Token) {
    revokeFallback.current = heading.current
    setRevoking(t)
  }

  function confirmRevoke(t: Token) {
    const app = Boolean(t.oauth)
    const label = t.oauth?.client ?? t.name
    const list = (items ?? []).filter((x) => Boolean(x.oauth) === app)
    const ended = (already: boolean) => {
      after.current = { id: t.id, app, index: list.findIndex((x) => x.id === t.id) }
      if (fresh?.id === t.id) closeFresh()
      setNotice(`${label} was ${already ? 'already ' : ''}${app ? 'signed out' : 'revoked'}.`)
      closeRevoke()
    }
    revoke.mutate(t.id, {
      onSuccess: () => ended(false),
      onError: (err) => {
        // Already gone is the goal met, not an error. The list is read again so the row goes too.
        if (err instanceof ApiError && err.status === 404) {
          void tokens.refetch()
          ended(true)
        }
      },
    })
  }

  const createAction = (
    <Button ref={createButton} variant="secondary" size="sm" onClick={openPanel}>
      <Plus aria-hidden="true" />
      Create token
    </Button>
  )

  const showApps = ready && (apps.length > 0 || instance.data?.mcp.oauth === true)
  // One pointer to Connect, on the apps list, or on the tokens where an agent needs a token. It is
  // an agent action, so it takes the iris button and the plug.
  // It opens Connect your agent over this page; outside the app shell the address does the same over Home.
  const connectLink = openConnect ? (
    <button type="button" onClick={openConnect} aria-haspopup="dialog" className={buttonClass({ variant: 'ai', size: 'sm' })}>
      <Plug aria-hidden="true" />
      Connect an agent
    </button>
  ) : (
    <Link to="/connect" className={buttonClass({ variant: 'ai', size: 'sm' })}>
      <Plug aria-hidden="true" />
      Connect an agent
    </Link>
  )

  return (
    <>
      {/* Always in the page, empty or not: a live region has to be there before its content changes
          or the change is never announced. */}
      <p role="status" className="sr-only">
        {said}
      </p>
      <p role="status" className={cn('text-label text-text-muted', notice && 'mt-8')}>
        {notice}
      </p>

      {tokens.isPending && <Skeleton />}
      {/* The read has retries off, so the reason is on screen at once and asking again is the
          reader's own move rather than something they wait behind. */}
      {tokens.isError && (
        <div className="mt-8 flex flex-col items-start gap-3 rounded-card bg-danger-soft p-4">
          <p role="alert" className="text-label text-danger">
            <b className="font-semibold">The tokens could not be loaded.</b> {detailOf(tokens.error)}
          </p>
          <Button variant="secondary" size="sm" onClick={() => void tokens.refetch()}>
            <RefreshCw aria-hidden="true" />
            Try again
          </Button>
        </div>
      )}

      {/* Shown while agent sign-in is on, and whenever a sign-in exists even if it has since been
          turned off, so an app can always be signed out from here. */}
      {showApps && (
        <section aria-labelledby={ids.apps} className="mt-8">
          <SectionHead id={ids.apps} title="Signed-in apps" count={apps.length}>
            {connectLink}
          </SectionHead>
          {apps.length > 0 ? (
            <Rows labelledBy={ids.apps} first="App" second="Last used" last="Signed in until">
              {apps.map((t) => {
                if (!t.oauth) return null
                const client = t.oauth.client
                // A sign-in renews its own hour-long token, so the date that means anything is when
                // renewing stops, not when the current token runs out. Its prefix is not shown for
                // the same reason: the token behind it is replaced every hour.
                const until = day(t.oauth.renewsUntil)
                return (
                  <Row
                    key={t.id}
                    label={client}
                    tile={/\bcli\b/i.test(client) ? <Tile><Terminal /></Tile> : <Tile ai><Sparkles /></Tile>}
                    line2={<span>{`Signed in ${day(t.createdAt)}`}</span>}
                    {...used(t, now)}
                    ends={until}
                    endsNarrow={`Signed in until ${until}`}
                  >
                    <Button ref={(el) => setRowButton(rowButtons.current, t.id, el)} variant="ghost" size="sm" aria-label={`Sign out ${client}`} onClick={() => startRevoke(t)}>
                      Sign out
                    </Button>
                  </Row>
                )
              })}
            </Rows>
          ) : (
            <p className={emptyRow}>No apps are signed in.</p>
          )}
        </section>
      )}

      {ready && (
        <section aria-labelledby={ids.tokens} className="mt-8">
          <SectionHead id={ids.tokens} title="Tokens" count={personal.length}>
            {instance.data && !showApps && connectLink}
            {canCreate && !open && !fresh && createAction}
          </SectionHead>

          {open && rules && (
            <form onSubmit={submit} noValidate aria-labelledby={ids.panel} className={cn('@container mb-4 grid gap-5 rounded-card bg-surface p-5 shadow-[0_0_0_1px_var(--line),var(--e1)]', rise)}>
              <h3 id={ids.panel} className="text-base font-semibold">
                New token
              </h3>
              <div className="max-w-[360px] min-w-0">
                <label htmlFor={ids.name} className="mb-1.5 block text-label font-medium">
                  Name
                </label>
                {/* maxLength counts UTF-16 code units and the server counts 64 runes, so this is a
                    soft guard for the ordinary case and the server has the last word: its 400 is
                    what the reader sees for a name this attribute let through. */}
                <Input
                  ref={nameInput}
                  id={ids.name}
                  value={name}
                  onChange={(e) => {
                    setName(e.target.value)
                    setNameMissing(false)
                  }}
                  maxLength={64}
                  autoComplete="off"
                  placeholder="ci, laptop, release-bot"
                  invalid={nameMissing}
                  aria-describedby={nameMissing ? `${ids.nameError} ${ids.nameHint}` : ids.nameHint}
                  className="w-full"
                />
                {nameMissing && (
                  <p id={ids.nameError} className="mt-1.5 text-xs text-danger">
                    Give the token a name, such as ci or laptop.
                  </p>
                )}
                {/* Names need not be unique, so one already in use is a hint and not a refusal. */}
                <p id={ids.nameHint} className="mt-1.5 text-xs text-text-muted">
                  {taken ? `You already have a token called ${taken.name}. A different name helps tell them apart.` : 'What uses it, so you can tell tokens apart later.'}
                </p>
              </div>
              <fieldset aria-describedby={`${ids.when} ${ids.ceiling}`} className="min-w-0">
                <legend className="mb-1.5 text-label font-medium">Expires in</legend>
                <div className={track}>
                  {options.map((c) => (
                    <label key={c} className={tile}>
                      <input type="radio" name={`${ids.panel}-ttl`} value={c} checked={selected === c} onChange={() => setExpiresIn(c)} className="sr-only" />
                      {lifetimeLabel(c)}
                    </label>
                  ))}
                </div>
                {/* Always rendered: a live region has to be in the page before its text changes. */}
                <p id={ids.when} aria-live="polite" className="mt-2 text-label font-medium">
                  {`Expires ${dayFormat.format(new Date(now.getTime() + msOf(selected)))}`}
                </p>
                <p id={ids.ceiling} className="mt-0.5 text-xs text-text-muted">
                  {`Every token expires. This instance allows up to ${lifetimeLabel(rules.maxTTL)}.`}
                </p>
              </fieldset>
              {create.isError && (
                <p role="alert" className="flex items-start gap-2 rounded-md bg-danger-soft px-3 py-2.5 text-label text-danger">
                  <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                  {`The token was not created. ${detailOf(create.error)}`}
                </p>
              )}
              <div className="flex flex-wrap justify-end gap-2">
                <Button variant="secondary" onClick={closePanel}>
                  Cancel
                </Button>
                <Button type="submit" loading={create.isPending}>
                  Create token
                </Button>
              </div>
            </form>
          )}

          {fresh && (
            <div aria-labelledby={ids.fresh} className="mb-4 grid gap-4 rounded-card bg-success-soft p-5">
              <div className="flex items-start gap-3">
                <span aria-hidden="true" className="grid size-8 shrink-0 place-items-center rounded-full bg-surface text-success shadow-e1">
                  <Check className="size-4" />
                </span>
                <div className="min-w-0">
                  <h3 id={ids.fresh} className="text-base font-semibold break-words">{`Token ${fresh.name} created`}</h3>
                  <p className="mt-0.5 text-label text-text-muted">Copy this token now. dropshelf can't show it again.</p>
                </div>
              </div>
              <div className="flex flex-wrap items-stretch gap-2">
                <code role="group" aria-label={`New token ${fresh.name}, shown once`} className="flex min-h-8 min-w-0 flex-[1_1_300px] items-center rounded-md bg-surface px-3 py-1.5 font-mono text-xs leading-[18px] break-all text-text shadow-[inset_0_0_0_1px_var(--line)]">
                  {fresh.token}
                </code>
                <CopyButton ref={copyButton} text={fresh.token} label="Copy token" variant="primary" onCopied={(ok) => ok && setCopied(true)} />
              </div>
              <div className="flex flex-wrap items-center justify-between gap-3">
                {/* The expiry the server granted, which is not always the one that was asked for: a
                    longer expiresIn is capped silently, and this answer is the authority on what the
                    reader actually got. */}
                <p className="min-w-0 flex-[1_1_260px] text-label text-text-muted">
                  {`Expires ${dateFormat.format(new Date(fresh.expiresAt))}. Store it as `}
                  <code className="rounded-sm bg-surface px-[5px] py-px font-mono text-xs font-medium text-text">DROPSHELF_TOKEN</code> where the script runs.
                </p>
                {!guard && (
                  <Button variant="secondary" onClick={done}>
                    Close
                  </Button>
                )}
              </div>
              {guard && (
                <div role="alert" className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-warning-soft p-3 text-label text-warning">
                  <p className="min-w-0 flex-[1_1_260px]">You haven't copied this token. Once closed, it can't be shown again.</p>
                  <div className="flex gap-2">
                    <Button
                      ref={guardCancel}
                      variant="secondary"
                      size="sm"
                      onClick={() => {
                        setGuard(false)
                        pendingFocus.current = copyButton
                      }}
                    >
                      Cancel
                    </Button>
                    <Button variant="ghost" size="sm" onClick={closeFresh}>
                      Close anyway
                    </Button>
                  </div>
                </div>
              )}
            </div>
          )}

          {personal.length > 0 && (
            <Rows labelledBy={ids.tokens} first="Token" second="Last used" last="Expires">
              {personal.map((t) => (
                <Row
                  key={t.id}
                  label={t.name}
                  mono
                  fresh={fresh?.id === t.id}
                  tile={
                    <Tile>
                      <KeyRound />
                    </Tile>
                  }
                  line2={
                    <>
                      <code className="font-mono text-xs text-text">odp_{t.prefix}</code>
                      <Dot />
                      <span>{`Created ${day(t.createdAt)}`}</span>
                    </>
                  }
                  {...used(t, now)}
                  // A token has no retention policy, only the lifetime the server gave it, and
                  // expiryOf reads the half-period rule out of the retention it is given. An empty
                  // one leaves the two absolute thresholds, 48 hours and 24 hours, which are the ones
                  // that mean anything about a credential.
                  ends={<ExpiryMark expiry={expiryOf({ expiresAt: t.expiresAt, retention: '' }, now)} />}
                >
                  {/* Every row action names its object, so a screen reader is not read a column of
                      identical Revokes. It says "Revoke token ci" where the confirming button in the
                      dialog says "Revoke ci": two buttons under one name, with the dialog open, is a
                      confirmation nothing tells apart from the thing it confirms. */}
                  <Button ref={(el) => setRowButton(rowButtons.current, t.id, el)} variant="danger" size="sm" aria-label={`Revoke token ${t.name}`} onClick={() => startRevoke(t)}>
                    Revoke
                  </Button>
                </Row>
              ))}
            </Rows>
          )}
          {empty && <p className={emptyRow}>No tokens yet.</p>}
        </section>
      )}

      <RevokeDialog token={revoking} now={now} pending={revoke.isPending} error={revoke.isError && !(revoke.error instanceof ApiError && revoke.error.status === 404) ? detailOf(revoke.error) : ''} fallback={revokeFallback} onCancel={closeRevoke} onConfirm={confirmRevoke} />
    </>
  )
}

function setRowButton(map: Map<string, HTMLButtonElement>, id: string, el: HTMLButtonElement | null) {
  if (el) map.set(id, el)
  else map.delete(id)
}

/** used is a row's Last used, in its column and in the folded line. */
function used(t: Token, now: Date) {
  const last = t.lastUsedAt ? relative(now, new Date(t.lastUsedAt)) : 'Never used'
  return { second: last, secondNarrow: last === 'Never used' ? last : `Last used ${last}` }
}

/** Skeleton holds three rows' place while the list loads, so the page does not jump when it lands. */
function Skeleton() {
  const bar = 'block rounded-sm bg-sunken'
  return (
    <div className="mt-8">
      <p role="status" className="sr-only">
        Loading tokens
      </p>
      <div aria-hidden="true" className="overflow-hidden rounded-card shadow-[0_0_0_1px_var(--line)]">
        {[38, 30, 44].map((w, i) => (
          <div key={w} className={cn('flex h-[60px] items-center gap-3.5 px-3.5', i > 0 && 'border-t border-line')}>
            <span className={cn(bar, 'size-9 rounded-md')} />
            <span className="min-w-0 flex-1">
              <span className={cn(bar, 'h-3.5')} style={{ width: `${w}%` }} />
              <span className={cn(bar, 'mt-2 h-3')} style={{ width: `${w + 12}%` }} />
            </span>
            <span className={cn(bar, 'h-7 w-16')} />
          </div>
        ))}
      </div>
    </div>
  )
}

/**
 * RevokeDialog confirms a revoke, or a sign-out for an app, and repeats what tells the entry apart
 * (the prefix, or when it was signed in, and when it was last used), so the reader confirms the
 * right one. A refusal says the entry still works.
 */
function RevokeDialog({
  token,
  now,
  pending,
  error,
  fallback,
  onCancel,
  onConfirm,
}: {
  token: Token | null
  now: Date
  pending: boolean
  error: string
  fallback: RefObject<HTMLElement | null>
  onCancel: () => void
  onConfirm: (t: Token) => void
}) {
  const client = token?.oauth?.client
  const verb = client ? 'Sign out' : 'Revoke'
  const label = client ?? token?.name ?? ''
  const used = token?.lastUsedAt ? relative(now, new Date(token.lastUsedAt)) : 'Never used'
  return (
    <Dialog
      open={token !== null}
      onOpenChange={(o) => {
        if (!o) onCancel()
      }}
      title={`${verb} ${label}`}
      description={client ? `${client} is signed out at once and has to sign in again to use dropshelf.` : "Anything using this token stops working at once. This can't be undone."}
      fallbackFocus={fallback}
    >
      {token && (
        <p className="text-label text-text-muted">
          {client ? `Signed in ${day(token.createdAt)}` : <code className="font-mono text-xs text-text">odp_{token.prefix}</code>}
          {' · '}
          {used === 'Never used' ? used : `Last used ${used}`}
        </p>
      )}
      {error && (
        <p role="alert" className="flex items-start gap-2 rounded-md bg-danger-soft px-3 py-2.5 text-label text-danger">
          <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>{`${label} was not ${client ? 'signed out, so it is still signed in' : 'revoked, so it still works'}. ${error}`}</span>
        </p>
      )}
      <div className="flex justify-end gap-2">
        <Button variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
        <Button variant="danger" loading={pending} onClick={() => token && onConfirm(token)}>
          {`${verb} ${label}`}
        </Button>
      </div>
    </Dialog>
  )
}
