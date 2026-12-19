import { ChevronLeft, ChevronRight } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { detailOf } from '../../api/client'
import { useDecideQuery, useListingDenial, useQueryNote, useRecheck } from '../../api/connectors'
import type { ConnectorSource, QueryApproval } from '../../api/types'
import { relative } from '../../lib/expiry'
import { NOTE_MAX, bindingSentence, listWords, mcpConfigOf, noteLength, plural, queryKey, refKey, runsWith, shortMs, sourcePath, whoName } from '../../lib/connectors'
import { policyUI } from '../../lib/extend'
import Button from '../ui/Button'
import CopyButton from '../ui/CopyButton'
import { Textarea } from '../ui/Input'
import Overlay from '../ui/Overlay'
import { Note, Opt } from './bits'
import { impactSentence } from './impact'
import NoteField from './NoteField'
import StateChip from './StateChip'
import { docsText } from '../viewer/queryBlock'

const UNCHECKED = 'could not be checked'
const day = (iso: string) => new Date(iso).toLocaleDateString([], { day: 'numeric', month: 'short' })

type Pending = null | { then: () => void }

/**
 * Listed is what a drop tells members' agents of a query it lists for them, how often they asked
 * it, and the admin's switch for the listing alone: the query and the drop's page are not touched.
 */
function Listed({ query: q, signsIn }: { query: QueryApproval; signsIn: boolean }) {
  const ids = useId()
  const change = useListingDenial()
  const [denying, setDenying] = useState(false)
  const [reason, setReason] = useState('')
  const [failure, setFailure] = useState('')
  const reasonRef = useRef<HTMLTextAreaElement>(null)
  const denyRef = useRef<HTMLButtonElement>(null)
  // The reason takes the focus when it opens, and gives it back to its button when Escape closes it:
  // the button is not mounted until the reason is gone.
  const escaped = useRef(false)
  useEffect(() => {
    if (denying) reasonRef.current?.focus()
    else if (escaped.current) denyRef.current?.focus()
    escaped.current = false
  }, [denying])
  const l = q.listing
  if (!l) return null

  async function set(deny: boolean) {
    setFailure('')
    try {
      // By the name the live version gives it: the row keeps the name the query first had.
      await change.mutateAsync({ slug: q.drop.slug, name: l!.name, deny, reason: reason.trim() })
      setDenying(false)
      setReason('')
    } catch (e) {
      setFailure(`The listing of ${q.name} could not be ${deny ? 'denied' : 'allowed'}. ${detailOf(e as Error)}`)
    }
  }

  return (
    <section aria-labelledby={`${ids}-listed`} className="space-y-2">
      <h3 id={`${ids}-listed`} className="text-label font-semibold">
        Listed for agents
      </h3>
      {l.denied && (
        <>
          <p className="text-sm">An admin stopped this listing. Members' agents no longer find it or ask it. The drop's page runs the query as before.</p>
          {l.deniedReason ? <blockquote className="rounded-card bg-sunken px-3.5 py-2.5 text-sm">{l.deniedReason}</blockquote> : <p className="text-label text-text-muted">No reason was given.</p>}
        </>
      )}
      <dl className="grid grid-cols-[minmax(0,160px)_minmax(0,1fr)] gap-x-6 gap-y-1.5 text-label [&_dt]:text-text-muted">
        <dt>Description</dt>
        <dd>{l.description}</dd>
        {l.note && (
          <>
            <dt>Note</dt>
            <dd className="whitespace-pre-wrap">{l.note}</dd>
          </>
        )}
        <dt>Asks, last 7 days</dt>
        <dd className="font-mono tabular-nums">{q.stats7d.asks}</dd>
        {signsIn && (
          <>
            <dt>Stopped, no connection</dt>
            <dd className="font-mono tabular-nums">{q.stats7d.asksStopped}</dd>
          </>
        )}
      </dl>
      {failure && (
        <Note tone="danger" role="alert">
          <p>{failure}</p>
        </Note>
      )}
      {denying ? (
        <div className="grid gap-1.5">
          <label htmlFor={`${ids}-listing-reason`} className="text-label font-medium">
            Reason
            <Opt />
          </label>
          <Textarea
            ref={reasonRef}
            id={`${ids}-listing-reason`}
            rows={3}
            className="w-full"
            value={reason}
            data-escape-stays=""
            onChange={(e) => setReason(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                e.preventDefault()
                escaped.current = true
                setDenying(false)
              }
            }}
          />
          <p className="text-xs text-text-muted">The drop's owner and editors see this.</p>
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={() => setDenying(false)}>
              Cancel
            </Button>
            <Button variant="danger" loading={change.isPending} disabled={[...reason.trim()].length > 500} onClick={() => void set(true)}>
              Deny listing
            </Button>
          </div>
        </div>
      ) : l.denied ? (
        <Button size="sm" variant="secondary" loading={change.isPending} onClick={() => void set(false)}>
          Allow listing
        </Button>
      ) : (
        <Button ref={denyRef} size="sm" variant="secondary" onClick={() => setDenying(true)}>
          Deny listing…
        </Button>
      )}
    </section>
  )
}

/**
 * QueryOverlay is one query in a drop (design connectors.md, Query overlay): its state and why, the
 * decision at hand, the admins' note with its own Save, the SQL, its last seven days, what the drop
 * tells members' agents of it when it is listed for them, and what it runs under. Previous and Next walk the table's order, so a queue of waiting queries is quick to work
 * through; the window stays open after a decision. Leaving with an unsaved note asks first.
 */
export default function QueryOverlay({
  query: q,
  sources,
  items,
  focus,
  onOpen,
  onClose,
  onDecided,
  returnFocus,
}: {
  query: QueryApproval
  sources: ConnectorSource[]
  items: QueryApproval[]
  focus: 'note' | 'deny' | null
  onOpen: (q: QueryApproval) => void
  onClose: () => void
  onDecided: (q: QueryApproval, state: 'approved' | 'denied', reason: string) => void
  returnFocus?: () => HTMLElement | null | undefined
}) {
  const ids = useId()
  const navigate = useNavigate()
  const decide = useDecideQuery()
  const saveNote = useQueryNote()
  const recheck = useRecheck()
  const source = sources.find((s) => s.id === q.source.id)
  const [denying, setDenying] = useState(focus === 'deny')
  const [reason, setReason] = useState('')
  const [note, setNote] = useState(q.note)
  const [savedNote, setSavedNote] = useState(q.note)
  const [noteStatus, setNoteStatus] = useState('')
  const [noteError, setNoteError] = useState('')
  const [pending, setPending] = useState<Pending>(null)
  const [failure, setFailure] = useState('')
  const [checked, setChecked] = useState('')
  const reasonRef = useRef<HTMLTextAreaElement>(null)
  const noteRef = useRef<HTMLTextAreaElement>(null)
  const saveRef = useRef<HTMLButtonElement>(null)
  const denyRef = useRef<HTMLButtonElement>(null)
  const noteDirty = note.trim() !== savedNote.trim()
  const i = items.findIndex((x) => queryKey(x) === queryKey(q))

  useEffect(() => {
    if (denying) reasonRef.current?.focus()
  }, [denying])
  useEffect(() => {
    if (pending) saveRef.current?.focus()
  }, [pending])
  useEffect(() => {
    if (noteStatus !== 'Saved') return
    const t = setTimeout(() => setNoteStatus(''), 4000)
    return () => clearTimeout(t)
  }, [noteStatus])

  /** leave asks first while the note has unsaved changes, then does what was asked. */
  const leave = (then: () => void) => {
    if (pending) {
      setPending(null)
      noteRef.current?.focus()
      return
    }
    if (noteDirty) setPending({ then })
    else then()
  }

  // ← and → walk the table's order, as Previous and Next do, unless a field is being typed in.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
      const t = e.target as HTMLElement | null
      if (t?.closest('input, textarea, select, [role="region"]')) return
      const to = items[i + (e.key === 'ArrowRight' ? 1 : -1)]
      if (!to) return
      e.preventDefault()
      leave(() => onOpen(to))
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  })
  async function storeNote(): Promise<boolean> {
    setNoteError('')
    if (noteLength(note) > NOTE_MAX) return false
    try {
      const r = await saveNote.mutateAsync({ q: { drop: q.drop.id, source: q.source.id, hash: q.hash }, note })
      setSavedNote(r.note)
      setNote(r.note)
      setNoteStatus(r.note ? 'Saved' : 'Note removed.')
      return true
    } catch (e) {
      setNoteError(detailOf(e as Error))
      return false
    }
  }

  async function act(approve: boolean) {
    setFailure('')
    try {
      await decide.mutateAsync({ q: { drop: q.drop.id, source: q.source.id, hash: q.hash }, approve, reason: approve ? undefined : reason.trim() })
      onDecided(q, approve ? 'approved' : 'denied', approve ? '' : reason.trim())
      setDenying(false)
      setReason('')
    } catch (e) {
      setFailure(`${q.name} could not be ${approve ? 'approved' : 'denied'}. ${detailOf(e as Error)}`)
    }
  }

  const grantOf = (r: { id?: string }) => (r.id ? source?.grants.find((g) => g.id === r.id) : undefined)
  const holding = q.boundTo.filter((r) => {
    const g = grantOf(r)
    return g ? policyUI(g.policy).holds : false
  })
  const sentence = (() => {
    switch (q.state) {
      case 'pending': {
        const names = (holding.length ? holding : q.boundTo).map(whoName)
        const grants = names.length > 1 ? `the grants it runs under, ${listWords(names)} on ${q.source.name}, hold it for an admin` : `the grant it runs under, ${names[0] ?? ''} on ${q.source.name}, holds it for an admin`
        return `Waiting since ${relative(new Date(), new Date(q.decidedAt)).replace(/ ago$/, '')}, since ${grants}. It runs on the drop's preview addresses until it is approved.`
      }
      case 'approved':
        if (q.docs && !q.decidedBy) return 'Approved automatically: it reads the drop’s own documents, which whoever may open the drop may read.'
        if (q.decidedBy) return `Approved by ${q.decidedBy}, ${relative(new Date(), new Date(q.decidedAt))}.`
        if (q.boundTo.some((r) => r.kind === 'role')) return 'Approved automatically: an admin deployed it with the role\'s full access.'
        if (holding.length) return `Approved ${day(q.decidedAt)}.`
        return `Approved automatically: the grant of ${listWords(q.boundTo.map(whoName))} on ${q.source.name} is open.`
      case 'denied':
        return `Denied by ${q.decidedBy || 'an admin'}, ${day(q.decidedAt)}.`
      case 'blocked':
        return `Blocked ${day(q.decidedAt)}. It ${q.reason}.`
    }
  })()
  const firstGrant = q.boundTo.find((r) => r.kind !== 'role')
  const grantLink = firstGrant && grantOf(firstGrant)
    ? { to: `${sourcePath(q.source.name, 'grants')}?${new URLSearchParams({ open: `${q.source.name}/${refKey(firstGrant)}` })}`, text: `Edit the grant of ${whoName(firstGrant)}` }
    : { to: sourcePath(q.source.name, 'grants'), text: `See the grants on ${q.source.name}` }
  const st = q.stats7d

  return (
    <Overlay
      width="md"
      title={q.name}
      titleClassName="font-mono"
      subtitle={
        <>
          on{' '}
          <a href={`/drops/${encodeURIComponent(q.drop.slug)}`} className="font-mono underline-offset-2 hover:underline">
            {q.drop.slug}
          </a>{' '}
          ·{' '}
          {q.docs ? (
            'this drop’s documents'
          ) : (
            <>
              source <span className="font-mono">{q.source.name}</span>
            </>
          )}
        </>
      }
      headerRight={
        <>
          <Button size="icon-sm" variant="ghost" aria-label="Previous query" disabled={i <= 0} onClick={() => leave(() => onOpen(items[i - 1]))}>
            <ChevronLeft aria-hidden="true" />
          </Button>
          <Button size="icon-sm" variant="ghost" aria-label="Next query" disabled={i < 0 || i >= items.length - 1} onClick={() => leave(() => onOpen(items[i + 1]))}>
            <ChevronRight aria-hidden="true" />
          </Button>
        </>
      }
      onRequestClose={() => leave(onClose)}
      returnFocus={returnFocus}
      onOpenAutoFocus={(e) => {
        // The window's content is mounted by now, so its fields can take the focus.
        if (focus === 'note') {
          e.preventDefault()
          noteRef.current?.focus()
        } else if (focus === 'deny') {
          e.preventDefault()
          reasonRef.current?.focus()
        }
      }}
    >
      <div className="space-y-6">
        <section className="space-y-2.5">
          <StateChip state={q.state} />
          <p className="text-sm">{sentence}</p>
          {q.state === 'denied' &&
            (q.reason ? <blockquote className="rounded-card bg-sunken px-3.5 py-2.5 text-sm">{q.reason}</blockquote> : <p className="text-label text-text-muted">No reason was given.</p>)}
          {q.state === 'blocked' && !q.reason.startsWith(UNCHECKED) && (
            <>
              <p className="text-label text-text-muted">The grant the query runs under no longer covers it. Widen that grant, have someone the grants cover deploy it again, or deny it.</p>
              <Link to={grantLink.to} onClick={(e) => {
                if (noteDirty) {
                  e.preventDefault()
                  setPending({ then: () => navigate(grantLink.to) })
                }
              }} className="inline-block text-label font-medium text-accent-text underline-offset-2 hover:underline focus-ring">
                {grantLink.text}
              </Link>
            </>
          )}
          {q.state === 'blocked' && q.reason.startsWith(UNCHECKED) && (
            <div className="flex items-center gap-2">
              <Button size="sm" variant="secondary" aria-label={`Check the queries on ${q.source.name} again`} loading={recheck.isPending} onClick={() => recheck.mutate(q.source.id, { onSuccess: (r) => setChecked(`Checked again. ${impactSentence(r.impact)}`) })}>
                Check again
              </Button>
              <p role="status" className="text-label">
                {checked}
              </p>
            </div>
          )}
        </section>

        <section className="space-y-2">
          {failure && (
            <Note tone="danger" role="alert">
              <p>{failure}</p>
            </Note>
          )}
          {denying ? (
            <div className="grid gap-1.5">
              <label htmlFor={`${ids}-reason`} className="text-label font-medium">
                Reason
                <Opt />
              </label>
              <Textarea
                ref={reasonRef}
                id={`${ids}-reason`}
                rows={3}
                className="w-full"
                value={reason}
                data-escape-stays=""
                onChange={(e) => setReason(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Escape') {
                    e.preventDefault()
                    setDenying(false)
                    denyRef.current?.focus()
                  }
                }}
              />
              <p className="text-xs text-text-muted">The drop's owner and editors see this.</p>
              <div className="flex justify-end gap-2">
                <Button variant="secondary" onClick={() => setDenying(false)}>
                  Cancel
                </Button>
                <Button variant="danger" loading={decide.isPending} disabled={[...reason.trim()].length > 500} onClick={() => void act(false)}>
                  Deny query
                </Button>
              </div>
            </div>
          ) : (
            <div className="flex flex-wrap gap-2">
              {(q.state === 'pending' || q.state === 'denied') && (
                <Button loading={decide.isPending} onClick={() => void act(true)}>
                  Approve
                </Button>
              )}
              {q.state !== 'denied' && (
                <Button ref={denyRef} variant="secondary" onClick={() => setDenying(true)}>
                  Deny…
                </Button>
              )}
            </div>
          )}
          {q.state === 'blocked' && <p className="text-xs text-text-muted">Deny it to keep it off after its grant is widened. Approve is not offered: the server refuses it for a blocked query.</p>}
        </section>

        <section className="space-y-2">
          <NoteField inputRef={noteRef} value={note} onChange={setNote} disabled={saveNote.isPending} hint="Why this query is here. Only admins see it; the drop's owner and editors never do." />
          {pending ? (
            <div className="flex flex-wrap items-center justify-end gap-2 rounded-card bg-warning-soft px-3.5 py-2.5">
              <p className="mr-auto text-label">Your note is not saved.</p>
              <Button
                ref={saveRef}
                size="sm"
                loading={saveNote.isPending}
                onClick={async () => {
                  const then = pending.then
                  if (await storeNote()) {
                    setPending(null)
                    then()
                  }
                }}
              >
                Save note
              </Button>
              <Button
                size="sm"
                variant="secondary"
                onClick={() => {
                  const then = pending.then
                  setPending(null)
                  setNote(savedNote)
                  then()
                }}
              >
                Discard
              </Button>
            </div>
          ) : (
            <div className="flex items-center justify-end gap-2">
              <p role="status" className="mr-auto text-xs text-text-muted">
                {noteDirty ? 'Unsaved changes' : noteStatus}
              </p>
              <Button size="sm" variant="secondary" aria-label={`Save the note of ${q.name}`} loading={saveNote.isPending} disabled={!noteDirty || noteLength(note) > NOTE_MAX} onClick={() => void storeNote()}>
                Save note
              </Button>
            </div>
          )}
          {noteError && (
            <Note tone="danger" role="alert">
              <p>The note could not be saved. {noteError} Your words are kept; save again.</p>
            </Note>
          )}
        </section>

        {q.tool && (
          <section className="space-y-1">
            <h3 className="text-label font-semibold">Tool</h3>
            <p className="text-sm">
              Calls <code className="font-mono">{q.tool}</code> on the MCP server {q.source.name}.
            </p>
          </section>
        )}
        {q.docs && (
          <section className="space-y-1">
            <h3 className="text-label font-semibold">Reads</h3>
            <p role="region" aria-label={`What ${q.name} reads`} className="rounded-md bg-sunken px-3.5 py-3 text-sm break-words whitespace-pre-wrap shadow-[inset_0_0_0_1px_var(--line)]">
              {docsText(q.docs)}
            </p>
          </section>
        )}
        <section className="space-y-2" hidden={!!q.tool || !!q.docs}>
          <div className="flex items-center justify-between">
            <h3 className="text-label font-semibold">SQL</h3>
            <CopyButton text={q.sql} label="Copy" />
          </div>
          {/* A region that scrolls sideways takes the focus, so the keyboard can scroll it (WCAG 2.1.1). */}
          {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
          <pre role="region" aria-label={`SQL of ${q.name}`} tabIndex={0} className="overflow-x-auto rounded-md bg-sunken px-3.5 py-3 font-mono text-xs leading-5 text-text shadow-[inset_0_0_0_1px_var(--line)] focus-ring">
            {q.sql}
          </pre>
        </section>

        <section className="space-y-2">
          <h3 className="text-label font-semibold">Last 7 days</h3>
          <dl className="grid grid-cols-[minmax(0,160px)_minmax(0,1fr)] gap-x-6 gap-y-1.5 text-label [&_dd]:font-mono [&_dd]:tabular-nums [&_dt]:text-text-muted">
            <dt>Runs</dt>
            <dd className="tabular-nums">{st.runs}</dd>
            <dt>Cache hits</dt>
            <dd className="tabular-nums">{st.cacheHits}</dd>
            <dt>Errors</dt>
            <dd className="tabular-nums">{st.errors}</dd>
            <dt>Average</dt>
            <dd>{st.runs ? shortMs(st.avgMs) : 'No runs'}</dd>
            <dt>Slowest</dt>
            <dd>{st.runs ? shortMs(st.maxMs) : 'No runs'}</dd>
            <dt>Last run</dt>
            <dd>{st.lastRunAt ? `${relative(new Date(), new Date(st.lastRunAt))}` : 'Never'}</dd>
            {st.lastError && (
              <>
                <dt>Last error</dt>
                <dd className="text-xs text-danger">{st.lastError}</dd>
              </>
            )}
          </dl>
        </section>

        {/* The key remounts it for the next query, so a half-written reason is not carried over. */}
        <Listed key={queryKey(q)} query={q} signsIn={!!q.tool && !!source && mcpConfigOf(source).auth !== 'none'} />

        <section className="space-y-1 text-label">
          {q.docs ? null : q.tool ? (
            <p>
              <span className="text-text-muted">Runs with: </span>
              {runsWith(source).sentence}
            </p>
          ) : (
            <p>
              <span className="text-text-muted">Runs under: </span>
              {bindingSentence(q.boundTo)}
            </p>
          )}
          {q.deployedBy && (
            <p>
              <span className="text-text-muted">Deployed by: </span>
              {q.deployedBy}
            </p>
          )}
          {q.state === 'pending' && holding.length > 1 && <p className="text-xs text-text-muted">{`${plural(holding.length, 'grant')} hold it; each must stop holding it before it runs on its own.`}</p>}
        </section>
      </div>
    </Overlay>
  )
}
