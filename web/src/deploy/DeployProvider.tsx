import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, liveMovedOf, type LiveMoved } from '../api/client'
import { invalidateListings } from '../api/queries'
import type { Instance, User } from '../api/types'
import type { CardState } from '../components/drops/state'
import { DeployContext, type DeployApi, type Pending, type PutRequest } from '../hooks/useDeploy'
import { useDeployFlow, type Phase } from '../hooks/useDeployFlow'
import { useToast } from '../hooks/useToast'
import { checkCollection, folderName, narrowToRoot } from '../lib/checks'
import { collectFromFileList, type Collection } from '../lib/collect'
import { hostOf } from '../lib/drops'
import { formatBytes, formatCount } from '../lib/format'
import LiveMovedDialog from '../components/drop/LiveMovedDialog'
import DeployDialog from './DeployDialog'
import OutcomeDialog from './OutcomeDialog'

const guarded = (p: Phase) => p.name === 'zipping' || p.name === 'uploading' || p.name === 'publishing' || p.name === 'unconfirmed' || p.name === 'unwatched'
const running = (p: Phase) => p.name === 'zipping' || p.name === 'uploading' || p.name === 'publishing'

function percentOf(done: number, total: number): number {
  if (!(total > 0)) return 0
  return Math.max(0, Math.min(100, Math.floor((done / total) * 100)))
}

/**
 * DeployProvider holds the one upload the dashboard runs at a time and everything around it: the
 * folder and zip pickers, the collection waiting in the dialog, the checks, the live region, the
 * toasts, and which card wears which badge. It wraps useDeployFlow, whose guarantees (one run, the
 * unconfirmed and unwatched records) it keeps: a second drop while one runs or an outcome is
 * unresolved is refused with a toast, not queued. It lives in the shell, so an upload and its
 * outcome outlive the page that started it (design 2026-10-17 section 9.5).
 */
export function DeployProvider({ instance, me, children }: { instance: Instance; me: User; children: ReactNode }) {
  const flow = useDeployFlow()
  const toast = useToast()
  const qc = useQueryClient()
  const folderInput = useRef<HTMLInputElement>(null)
  const zipInput = useRef<HTMLInputElement>(null)
  const [pending, setPending] = useState<Pending | null>(null)
  // A retry belongs to the last submitted files, including their note and live base.
  const [held, setHeld] = useState<{ collection: Collection; note?: string; base?: string } | null>(null)
  const [current, setCurrent] = useState<DeployApi['current']>(null)
  const [asked, setAsked] = useState('')
  const [chosen, setChosen] = useState('')
  const [outcomeOpen, setOutcomeOpen] = useState(false)
  // Which offer the dialog is for: another folder starts it afresh (its own address and name), while
  // Use dist narrows the same offer and keeps what the person typed or was given.
  const [offered, setOffered] = useState(0)
  // baseFor is, per drop, the live version the page showed when a new version of it was asked for:
  // what that version is built on (design 2026-11-11 section 6.9).
  const baseFor = useRef(new Map<string, string>())
  // refused is the toast's Publish refused because something was published since.
  const [refused, setRefused] = useState<{ refusal: LiveMoved; url: string; again: () => void; publishing?: boolean } | null>(null)
  void me

  const refuse = useCallback(() => {
    const p = flow.phase
    if (running(p)) toast.show(current?.slug ? `Wait for ${current.slug} to finish` : 'Wait for the upload to finish')
    else toast.show(current?.slug ? `Settle ${current.slug} first` : 'Settle the last upload first')
  }, [flow.phase, current, toast])

  const uploadDraft = useCallback(
    (collection: Collection, slug: string, note?: string) => {
      const base = baseFor.current.get(slug)
      setHeld({ collection, base, note })
      setCurrent({ slug, forSlug: slug, folder: folderName(collection) })
      setAsked(slug)
      setPending(null)
      void flow.start({ collection, slug, retention: '', publish: false, redeploySlug: slug, base, note })
    },
    [flow],
  )

  const offer = useCallback(
    (c: Collection, target: string | null, base?: string) => {
      if (guarded(flow.phase)) {
        refuse()
        return
      }
      if (target && base) baseFor.current.set(target, base)
      const check = checkCollection(c, instance.limits)
      const name = folderName(c)
      if (c.kind === 'files') setChosen(`${name} chosen, ${formatCount(c.files.length, 'file')}, ${formatBytes(c.totalBytes)}`)
      else setChosen(`${name} chosen, ${formatBytes(c.file.size)}`)
      // Dropping onto a card is still a one-step draft. Inside New version, a picker or a
      // page drop fills the same dialog and leaves the note in place until Upload draft.
      if (target && !pending?.forSlug && !check) {
        uploadDraft(c, target)
        return
      }
      const forSlug = pending?.forSlug ?? target
      const filling = pending && pending.forSlug === forSlug && (forSlug !== null || !pending.collection)
      if (!filling) {
        setAsked('')
        setOffered((n) => n + 1)
      }
      setPending({ collection: c, forSlug, check })
    },
    [flow.phase, instance.limits, refuse, pending, uploadDraft],
  )

  const openDialog = useCallback(
    (forSlug: string | null, base?: string) => {
      if (guarded(flow.phase)) {
        refuse()
        return
      }
      if (forSlug) {
        if (base) baseFor.current.set(forSlug, base)
        else baseFor.current.delete(forSlug)
      }
      setAsked('')
      setOffered((n) => n + 1)
      setPending({ collection: null, forSlug, check: null })
    },
    [flow.phase, refuse],
  )
  const newDrop = useCallback(() => openDialog(null), [openDialog])
  const chooseZip = useCallback(() => {
    if (guarded(flow.phase)) {
      refuse()
      return
    }
    zipInput.current?.click()
  }, [flow.phase, refuse])

  function picked(input: HTMLInputElement) {
    // Copy before clearing the input so picking the same folder again still fires change.
    const chosen = input.files ? Array.from(input.files) : []
    input.value = ''
    if (chosen.length === 0) return
    void collectFromFileList(chosen).then((c) => offer(c, null))
  }

  const put = useCallback(
    (req: PutRequest) => {
      // An open dialog with no files yet has nothing to send, whatever was held before it.
      const c = pending ? pending.collection : held?.collection
      if (!c) return
      if ('forSlug' in req) {
        uploadDraft(c, req.forSlug, req.note)
        return
      }
      setHeld({ collection: c, note: req.note })
      setAsked(req.slug)
      setCurrent({ slug: req.slug || null, forSlug: null, folder: folderName(c) })
      setPending(null)
      void flow.start({ collection: c, ...req, publish: req.publish ?? true })
    },
    [pending, held, flow, uploadDraft],
  )

  const applyRoot = useCallback(() => {
    if (!pending?.collection || pending.check?.action.kind !== 'use-root') return
    const inner = pending.check.action.label.replace(/^Use /, '')
    const collection = narrowToRoot(pending.collection, inner)
    setPending({ ...pending, collection, check: checkCollection(collection, instance.limits) })
  }, [pending, instance.limits])

  // Try again puts the same files back with the name the attempt asked for, which is what makes it
  // safe: the server either publishes the one drop of that name or refuses the second attempt.
  const tryAgain = useCallback(() => {
    flow.reset()
    setOutcomeOpen(false)
    const forSlug = current?.forSlug ?? null
    if (held && forSlug) {
      // A version tries again as a version: the same folder, the same drop, no dialog.
      void flow.start({ ...held, slug: forSlug, retention: '', publish: false, redeploySlug: forSlug })
      return
    }
    if (held) setPending({ collection: held.collection, forSlug: null, check: checkCollection(held.collection, instance.limits), initialNote: held.note })
    setCurrent(null)
  }, [flow, held, current, instance.limits])
  const startOver = useCallback(() => {
    flow.reset()
    setHeld(null)
    setPending(null)
    setCurrent(null)
    setAsked('')
    setOutcomeOpen(false)
  }, [flow])

  // The drop that is on screen: the run's own slug, or the one the server answered with, which is
  // the only name a drop with a generated name has.
  const slugOnScreen = flow.phase.name === 'done' ? flow.phase.drop.slug : (current?.slug ?? null)

  // The live region's sentence is derived, not stored: progress at 25% steps, then the outcome,
  // otherwise what was chosen. A derived sentence changes only when its step does.
  let live = chosen
  if (flow.phase.name === 'uploading') {
    const step = Math.floor(percentOf(flow.phase.sent, flow.phase.total) / 25) * 25
    live = `Uploading ${current?.folder ?? 'the folder'}, ${step}%`
  } else if (flow.phase.name === 'done' && flow.phase.deploy.status !== 'ready') {
    live = `${flow.phase.drop.slug} is online at ${hostOf(flow.phase.drop)}`
  }

  // The just-dropped ring: five seconds after a live outcome. `faded` is set by the timer, which is
  // asynchronous, and belongs to the phase it faded, so a new outcome starts with a fresh ring.
  const [faded, setFaded] = useState<Phase | null>(null)
  const dropped = flow.phase.name === 'done' && flow.phase.deploy.status !== 'ready' && faded !== flow.phase ? flow.phase.drop.slug : null

  // The outcome, once per phase: a toast, and the timer that ends the ring.
  const announced = useRef<Phase | null>(null)
  useEffect(() => {
    const p = flow.phase
    if (announced.current === p) return
    announced.current = p
    if (p.name === 'done') {
      const slug = p.drop.slug
      if (p.deploy.status === 'ready') {
        // Publish publishes that deploy and refreshes what shows it.
        const publish = (force = false) => {
          void api<unknown>(`/api/v1/drops/${encodeURIComponent(slug)}/deploys/${encodeURIComponent(p.deploy.id)}/publish${force ? '?force=true' : ''}`, { method: 'POST' }).then(
            () => {
              setRefused(null)
              toast.show(`v${p.deploy.version} of ${slug} is published`)
              return Promise.all([invalidateListings(qc), qc.invalidateQueries({ queryKey: ['drop'] }), qc.invalidateQueries({ queryKey: ['versions'] })])
            },
            (e: Error) => {
              // Something published since this version was started: say who and what, the same
              // dialog every Publish shows (design 2026-11-11 section 6.9).
              const refusal = liveMovedOf(e)
              if (refusal && !force) {
                setRefused({
                  refusal,
                  url: p.drop.url,
                  // Publish anyway shows it is working, so a second press does not send it twice.
                  again: () => {
                    setRefused((r) => (r ? { ...r, publishing: true } : r))
                    publish(true)
                  },
                })
                return
              }
              setRefused(null)
              toast.show(e.message, [], { role: 'alert' })
            },
          )
        }
        toast.show(`Draft v${p.deploy.version} of ${slug}`, [{ label: 'Publish', onClick: () => publish() }])
        return
      }
      toast.show(`${slug} is online`, [
        {
          label: 'Copy address',
          onClick: () => {
            void navigator.clipboard.writeText(p.drop.url).then(
              () => toast.show('Address copied'),
              () => toast.show('Copy did not work'),
            )
          },
        },
        { label: 'Open', onClick: () => window.open(p.drop.url, '_blank', 'noopener') },
      ])
      const t = setTimeout(() => setFaded(p), 5000)
      return () => clearTimeout(t)
    }
    const details = [{ label: 'Details', onClick: () => setOutcomeOpen(true) }]
    if (p.name === 'failed') toast.show(p.message, p.drop ? details : [], { role: 'alert' })
    else if (p.name === 'unconfirmed' || p.name === 'unwatched') {
      toast.show(p.name === 'unwatched' ? 'Still publishing' : 'It is not known whether the upload arrived', details, { role: 'alert' })
    }
  }, [flow.phase, toast, qc])

  const stateOf = useCallback(
    (slug: string | null): CardState | undefined => {
      if (slug !== null && dropped === slug) return { kind: 'dropped' }
      if (slugOnScreen !== slug) return undefined
      const p = flow.phase
      switch (p.name) {
        case 'zipping':
          return { kind: 'uploading', percent: percentOf(p.done, p.total) }
        case 'uploading':
          return { kind: 'uploading', percent: percentOf(p.sent, p.total) }
        case 'publishing':
          return { kind: 'uploading', percent: null }
        case 'failed':
          return { kind: 'failed' }
        case 'unconfirmed':
          return { kind: 'unconfirmed' }
        case 'unwatched':
          return { kind: 'unwatched' }
        case 'done':
          return p.deploy.status === 'ready' ? { kind: 'waiting', version: p.deploy.version } : undefined
        default:
          return undefined
      }
    },
    [slugOnScreen, dropped, flow.phase],
  )

  const value = useMemo<DeployApi>(
    () => ({
      phase: flow.phase,
      current: current ? { ...current, slug: slugOnScreen } : null,
      pending,
      asked,
      newVersion: openDialog,
      newDrop,
      chooseZip,
      offer,
      applyRoot,
      discard: () => setPending(null),
      put,
      tryAgain,
      startOver,
      recheck: flow.recheck,
      resume: flow.resume,
      cancel: flow.cancel,
      canCancel: flow.canCancel,
      stateOf,
      showOutcome: () => setOutcomeOpen(true),
    }),
    [flow, current, slugOnScreen, pending, asked, openDialog, newDrop, chooseZip, offer, applyRoot, put, tryAgain, startOver, stateOf],
  )

  // A refusal before the server's 202 (a taken name, a limit) is answered in the dialog itself: the
  // files stay, the sentence sits under the name, and editing it is the way on. A failure with a
  // drop behind it, or of a new version, is an outcome on the card instead.
  const refusedBefore = flow.phase.name === 'failed' && !flow.phase.drop && current !== null && current.forSlug === null && held !== null
  // The refused dialog is the held folder again, with the server's sentence. A folder offered since
  // is a fresh dialog of its own, so the sentence about the old name does not follow it.
  const refusedDialog = pending === null && refusedBefore && held !== null
  const shown: Pending | null = pending ?? (refusedDialog && held ? { collection: held.collection, forSlug: null, check: null, initialNote: held.note } : null)

  return (
    <DeployContext.Provider value={value}>
      {children}
      <input ref={folderInput} data-testid="folder-input" type="file" className="hidden" {...{ webkitdirectory: '' }} multiple onChange={(e) => picked(e.target)} />
      <input ref={zipInput} data-testid="zip-input" type="file" accept=".zip,application/zip" className="hidden" onChange={(e) => picked(e.target)} />
      <p role="status" className="sr-only">
        {live}
      </p>
      {shown && (
        <DeployDialog
          key={`${refusedDialog ? 'refused' : 'pending'}-${offered}`}
          pending={shown}
          instance={instance}
          initialSlug={asked || undefined}
          refusal={refusedDialog && flow.phase.name === 'failed' ? flow.phase.message : undefined}
          onPut={put}
          onDiscard={() => {
            if (refusedDialog) startOver()
            else setPending(null)
          }}
          onUseRoot={applyRoot}
          onChooseAnother={() => folderInput.current?.click()}
          onChooseZip={chooseZip}
        />
      )}
      <OutcomeDialog
        open={outcomeOpen && !refusedBefore}
        onOpenChange={setOutcomeOpen}
      />
      {refused && (
        <LiveMovedDialog
          refusal={refused.refusal}
          onCancel={() => setRefused(null)}
          onOpenLive={() => {
            setRefused(null)
            window.open(refused.url, '_blank', 'noopener')
          }}
          onPublishAnyway={refused.again}
          publishing={refused.publishing}
        />
      )}
    </DeployContext.Provider>
  )
}
