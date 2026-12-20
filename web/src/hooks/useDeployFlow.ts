import { useCallback, useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError, UploadUnresolved, api, upload } from '../api/client'
import { invalidateListings, keys } from '../api/queries'
import { isDeploy, isDrop } from '../api/types'
import type { Deploy, Drop, Role, User, Visibility } from '../api/types'
import type { Collection } from '../lib/collect'
import { zipFiles } from '../lib/zip'

/**
 * DropLookup is what asking the server about this name answered. Each state is an observation and
 * not a verdict, because a lookup cannot establish what became of this upload in either direction,
 * and the first version of this phase read it as though it could:
 *
 * - A drop of that name being there is not proof the upload was received. Any authenticated member
 *   may read any drop (internal/api/drops.go, the trust model of spec section 10), so the drop can
 *   be somebody else's; and a lost 409 for a name that was already taken is followed by a lookup
 *   that finds exactly that drop. So `present` says a drop of that name answered, and no more.
 * - A 404 is not proof the archive never arrived. internal/deploy prepares the archive before it
 *   records the drop, so a lookup can land in the window between the two, and a deploy that is on
 *   its way looks exactly like one that never started. So `missing` says nothing of that name
 *   answered at the moment it was asked, and no more. Held beside a 202 that was read it does say
 *   more, because that status is written after the rows are committed: the drop existed, so a 404
 *   after it is a drop that has gone. That inference belongs to the pair and not to this state,
 *   which is why it is drawn in the card rather than here.
 *
 * `whose` is the one thing a lookup does settle, and only in one direction. A drop this upload
 * created is owned by whoever is signed in, so a drop owned by somebody else was not created by this
 * upload, which means nothing of the reader's is published under that name. `yours` settles nothing:
 * the drop can be the one this upload created or one the reader made last week, which is the one the
 * server would have refused this upload for. `unknown` is nobody being signed in as far as this
 * browser can see, which the shell makes impossible in practice and which is reported as itself
 * rather than guessed at.
 *
 * `skipped` is the two uploads a lookup cannot speak to at all. A deploy that asked for no name has
 * none to look up, because the server generates one, so the drops list is the only place it can be
 * recognised. A redeploy has a name, and the drop of that name is there whether or not the archive
 * landed, so looking it up would answer a different question from the one being asked.
 */
export type DropLookup =
  | { state: 'skipped' }
  | { state: 'looking' }
  | { state: 'present'; drop: Drop; whose: 'yours' | 'theirs' | 'unknown' }
  | { state: 'missing' }
  | { state: 'failed'; reason: string }

/**
 * Phase is what this flow knows. Two of its endings are not the server saying anything, and they are
 * deliberately separate from the one that is:
 *
 * - `failed` is the server saying so, a terminal status with the reason it recorded. It is also
 *   every refusal before the deploy existed at all, a zip that could not be built and an upload the
 *   server answered with a status of its own.
 * - `unconfirmed` is this browser never reading the answer to the upload. The server can accept an
 *   archive and begin publishing before the 202 is read, so a lost answer, an unreadable 202 and a
 *   cancel after the whole archive was sent all leave the same question, and none of them is a
 *   failure or a cancellation this browser can assert. The phase carries what was asked for and what
 *   looking the drop up answered, and `recheck` asks again.
 * - `unwatched` is the same thing one step later: a deploy whose 202 was read and whose polling then
 *   stopped. The id and the drop are known there, which is why it is a different phase, and `resume`
 *   watches that same deploy again.
 */
export type Phase =
  | { name: 'idle' }
  | { name: 'zipping'; done: number; total: number }
  | { name: 'uploading'; sent: number; total: number }
  | { name: 'publishing' }
  | { name: 'done'; deploy: Deploy; drop: Drop; warnings: string[] }
  | { name: 'failed'; message: string; drop?: Drop }
  | { name: 'unconfirmed'; reason: string; accepted: boolean; slug: string; redeploy: boolean; lookup: DropLookup; warnings: string[] }
  | { name: 'unwatched'; deploy: Deploy; drop: Drop; warnings: string[]; reason: string }

export type StartOptions = {
  collection: Collection
  slug: string
  retention: string
  visibility?: Visibility
  publish: boolean
  redeploySlug?: string
  /** base is the version a new version is built on: the live one the page showed (design 2026-11-11 section 6.9). */
  base?: string
  /** The version's optional, one-line note, set only at upload. */
  note?: string
  /** name is sent as it is, "" included ("" is none); undefined leaves the page's title to the server. */
  name?: string
  /** description is a PATCH after the 202: the create's body is the zip and its query is no place for a sentence. */
  description?: string
  /** invites are people added to a new drop after the 202, one request each, with the access they get. */
  invites?: { emails: string[]; role: Role }
}

// One poll's own budget. The server bounds it by server.timeouts.longPollMax, 60s by default, and
// answers with whatever state the deploy is in when the wait is over, so this is the length of a
// single request and not a deadline for the deploy.
const POLL_WAIT = '25s'
// The pause between two polls. A server that answers a waiting request at once while the deploy is
// still pending is the case this is for: a draining replica does exactly that, so the connection
// closes inside its drain window, and without a pause the browser would poll as fast as the network
// allows. 250ms is what the server's own poll loop uses.
const POLL_PAUSE_MS = 250
// How many times a poll that could not be answered is repeated before the flow stops watching.
const POLL_RETRIES = 3

/**
 * isAbort recognises a cancellation by name rather than by class. A cancelled fetch rejects with the
 * DOMException of whichever realm implements fetch, which under the tests is Node's and not jsdom's,
 * and instanceof does not hold across realms.
 */
function isAbort(e: unknown): boolean {
  return (e as { name?: unknown } | undefined)?.name === 'AbortError'
}

function messageOf(e: unknown): string {
  if (e instanceof ApiError) return e.problem.detail || e.problem.title
  const message = (e as { message?: unknown } | undefined)?.message
  return typeof message === 'string' && message !== '' ? message : String(e)
}

/**
 * transient says whether asking again could plausibly answer. A problem document the server wrote
 * about this deploy is an answer: a 404 for a deploy that does not exist and a 401 for a session
 * that has ended will say the same thing on the fourth attempt. A 5xx, a gateway that answered with
 * something else, and a request that never reached the server are all worth repeating.
 */
function transient(e: unknown): boolean {
  if (e instanceof ApiError) return e.status === 0 || e.status >= 500
  return true
}

function abortError(): DOMException {
  return new DOMException('The deploy was cancelled', 'AbortError')
}

/**
 * Lifetimes are the two a single run has, and they are two because the work a reader can cancel and
 * the question that cancel raises cannot share a controller.
 *
 * `work` is the zip, the upload and the poll: what Cancel ends. `ask` is asking the server what it
 * already has, and it has to outlive the cancel, because a cancel after the whole archive was sent
 * is precisely when that question needs asking. Handing the lookup the controller that was just
 * aborted made the request fail before it was sent, which run read as a cancellation and reported as
 * an idle screen, losing the only record that an archive had gone out unanswered.
 *
 * Both end together everywhere that this run stops mattering: a newer run, a reset, and the unmount.
 */
type Lifetimes = { work: AbortController; ask: AbortController }

function halt(life: Lifetimes | null) {
  life?.work.abort()
  life?.ask.abort()
}

/** pause waits, or rejects at once if the flow is cancelled while it does. */
function pause(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(abortError())
      return
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    function onAbort() {
      clearTimeout(timer)
      reject(abortError())
    }
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

/** redeployPath is a new version's upload: a draft unless asked to go live, built on base when the page knows it. */
function redeployPath(slug: string, { publish, base, note }: StartOptions): string {
  const params = new URLSearchParams()
  if (!publish) params.set('publish', 'false')
  if (base) params.set('base', base)
  if (note) params.set('note', note)
  const q = params.toString()
  return `/api/v1/drops/${encodeURIComponent(slug)}/deploys${q ? `?${q}` : ''}`
}

function newDropPath({ slug, retention, visibility, publish, name, note }: StartOptions): string {
  // The dashboard deploys a dropped folder as a site; the type is required on
  // create and fixed from then on (design 2026-10-02 section 4.4).
  const params = new URLSearchParams({ type: 'site' })
  // Each is left out when it is the server's own default: the server generates a name, applies the
  // instance's default retention, makes a drop public and publishes the deploy, and sending a value
  // that says the same thing is not the same request. publish is the one parameter that is only ever
  // sent to say no, because there is nothing to ask for when the answer is yes.
  if (slug) params.set('slug', slug)
  if (retention) params.set('retention', retention)
  if (visibility && visibility !== 'public') params.set('visibility', visibility)
  if (name !== undefined) params.set('name', name)
  if (note) params.set('note', note)
  if (!publish) params.set('publish', 'false')
  const qs = params.toString()
  return '/api/v1/drops' + (qs ? `?${qs}` : '')
}

/**
 * useDeployFlow drives spec 11's three phases. Zipping and uploading share one controller, so Cancel
 * ends whichever is running; publishing is not cancellable because the server has owned the deploy
 * since it answered 202 and there is no call to make it stop, so the hook keeps polling until the
 * deploy is terminal. Both of a run's lifetimes are aborted when the hook unmounts, which is the one
 * case where the poll is dropped: nothing is left to show the answer to.
 *
 * Watching a deploy can also stop without the deploy stopping, and that is the `unwatched` phase and
 * `resume`: publishing is the one part of the flow that carries on at the server whatever this
 * browser manages to read, so the flow keeps what it was given and offers to look again.
 *
 * Cancel is honest about how little it can promise once the archive is out. It aborts the request
 * either way, but the server takes an upload and starts publishing before the browser has read the
 * 202, so a cancel after the last byte was sent is not a cancellation of anything: it lands in
 * `unconfirmed` with `recheck`, the same shape as `unwatched` one step earlier. A cancel with bytes
 * still to send is the ordinary one and still returns to idle, because the server spools the whole
 * archive before it creates a row.
 *
 * That is why a run has two lifetimes rather than one controller: the cancel that raises the
 * question must not be the thing that stops it being asked. See Lifetimes above.
 */
export function useDeployFlow() {
  const [phase, setPhase] = useState<Phase>({ name: 'idle' })
  const ctl = useRef<Lifetimes | null>(null)
  const qc = useQueryClient()

  useEffect(
    () => () => {
      halt(ctl.current)
      // Cleared as well as aborted: the run's own handlers land a microtask later, and the guard
      // below is what stops them writing a phase into a hook nobody is rendering any more.
      ctl.current = null
    },
    [],
  )

  // The phases a stray drop must not be allowed to destroy: the three running ones, and the two
  // whose cards hold the only record this browser has of an archive the server may already own.
  // `unwatched` holds a deploy id nothing else has a copy of, and `unconfirmed` holds the fact that
  // an upload went out with no answer, which is what stops the reader sending it a second time.
  const guarded =
    phase.name === 'zipping' ||
    phase.name === 'uploading' ||
    phase.name === 'publishing' ||
    phase.name === 'unconfirmed' ||
    phase.name === 'unwatched'
  useEffect(() => {
    if (!guarded) return
    // In each of those phases, neither page that runs a deploy shows a drop target, and the browser's
    // own default for a file dropped anywhere else is to navigate to it, which takes the page and
    // whatever it was holding with it. dragover has to be prevented as well, because its default is
    // what allows the drop at all. A drag that carries no files keeps its default, since dropping
    // text on a page is not a navigation.
    const stop = (e: DragEvent) => {
      if (Array.from(e.dataTransfer?.types ?? []).includes('Files')) e.preventDefault()
    }
    document.addEventListener('dragover', stop)
    document.addEventListener('drop', stop)
    return () => {
      document.removeEventListener('dragover', stop)
      document.removeEventListener('drop', stop)
    }
  }, [guarded])

  /**
   * run owns the run's lifetimes, the phase guard and the two exits every task shares: a cancel,
   * which leaves nothing on screen, and a refusal, which is a failure with its own sentence. Both
   * start and resume go through it, so neither can leave a run going behind the other's phase.
   *
   * A cancel reaching this catch means the cancelled work had nothing to report. The one thing a
   * cancel does leave to report, an archive that was fully sent, is reported by the task itself: it
   * has its own lifetime for asking the server, so it never arrives here.
   */
  const run = useCallback(async (task: (life: Lifetimes, set: (p: Phase) => void) => Promise<void>) => {
    // Nothing in the dashboard starts a second deploy while one is running, and if something does
    // the older one is stopped rather than left uploading beside it. Every write is guarded by
    // ctl.current === life, so the run that has just been superseded cannot report anything: its
    // abort arrives as a rejection one microtask later, by which time this run owns the phase.
    halt(ctl.current)
    const life: Lifetimes = { work: new AbortController(), ask: new AbortController() }
    ctl.current = life
    const set = (p: Phase) => {
      if (ctl.current === life) setPhase(p)
    }
    try {
      await task(life, set)
    } catch (e) {
      // A cancel is not a failure, and it is the one exit that leaves nothing on screen.
      if (isAbort(e)) set({ name: 'idle' })
      else set({ name: 'failed', message: messageOf(e) })
    } finally {
      // Only if this run still owns it: a newer run has already put its own lifetimes here, and
      // clearing those would leave its Cancel with nothing to abort.
      if (ctl.current === life) ctl.current = null
    }
  }, [])

  /**
   * watch follows a deploy the server has accepted until it says what became of it. It has three
   * endings and only a cancel leaves through the caller: the deploy is a live drop, the server
   * refused it, or this browser could not read it, which is `unwatched` and says nothing about the
   * deploy. A problem document is an answer to the request and is not repeated; a transport failure,
   * a 5xx and a gateway that answered with something else are worth asking again about.
   */
  const watch = useCallback(
    async (accepted: { deploy: Deploy; drop: Drop }, given: string[], signal: AbortSignal, set: (p: Phase) => void) => {
      // Copied on entry, because the superseded warning below is appended to it and resume hands
      // this the array off the phase it was rendered with, which is React state.
      const warnings = [...given]
      set({ name: 'publishing' })
      let deploy = accepted.deploy
      let failures = 0
      while (deploy.status === 'pending') {
        try {
          const answer = await api<unknown>(`/api/v1/deploys/${encodeURIComponent(deploy.id)}?wait=${POLL_WAIT}`, { signal })
          // An answer this flow cannot read is not an answer about the deploy, so it is thrown into
          // the same arm as a request that never arrived: asked again, and then reported as watching
          // stopped. Reading a missing status as a deploy that did not go live would be the same
          // mistake in the other direction, announcing a failure the server never declared.
          if (!isDeploy(answer)) throw new Error('The server answered with something this page could not read as a deploy.')
          deploy = answer
          failures = 0
        } catch (e) {
          if (isAbort(e)) throw e
          failures++
          if (!transient(e) || failures > POLL_RETRIES) {
            // The deploy is the server's and it is being published whether or not this browser can
            // still watch, so the id and the drop are kept and no outcome is claimed.
            set({ name: 'unwatched', deploy, drop: deploy.drop ?? accepted.drop, warnings, reason: messageOf(e) })
            return
          }
          await pause(POLL_PAUSE_MS * failures, signal)
          continue
        }
        if (deploy.status === 'pending') await pause(POLL_PAUSE_MS, signal)
      }
      // The deploy is terminal, so whatever the reader does next is looking at a changed list, and
      // at a drop whose current deploy is no longer the one the detail cache holds. The detail is
      // keyed differently from the lists, so it is invalidated by name alongside them: without it
      // the update page goes on reading the drop as it was before this deploy, which is how a
      // retried first deploy that has just gone live ends up under a sentence saying nothing is
      // serving. The name comes off the 202, which carries the drop for a new deploy and an update
      // alike, so one key covers both. Both are invalidated for every terminal status, including a
      // failure: this flow does not know what the server recorded against the drop, and the cost of
      // being wrong the other way is a page describing a deploy that is gone.
      void invalidateListings(qc)
      void qc.invalidateQueries({ queryKey: keys.drop(accepted.drop.slug) })
      // The viewer's version list too: a new version is on it now, a draft or live.
      void qc.invalidateQueries({ queryKey: keys.versions(accepted.drop.slug) })
      if (deploy.status === 'live' || deploy.status === 'ready' || deploy.status === 'superseded') {
        // ready is a deploy that finished and was not published, which is the draft the form's
        // unticked Publish now asks for. It is an outcome and not a failure, so it ends the same way
        // live does; the card is what tells the two apart, because only it knows what to offer next.
        if (deploy.status === 'superseded') warnings.push('Another deploy of this drop has already replaced this one, so the drop serves the newer version.')
        // The drop on the poll's answer is the one the server built from the flip; the 202's own copy
        // is the fallback for a status that carries none.
        set({ name: 'done', deploy, drop: deploy.drop ?? accepted.drop, warnings })
      } else {
        // failed carries the server's own sentence. Anything else is a status this dashboard does not
        // know: the loop above ends on it rather than polling for a pending it will never see again,
        // and it is reported as it stands.
        set({ name: 'failed', message: deploy.error || `The version was not published. The server reported it as ${deploy.status}.`, drop: deploy.drop ?? accepted.drop })
      }
    },
    [qc],
  )

  /**
   * reconcile asks the server what it has under the name this upload asked for, and records the
   * answer as an observation. It settles nothing on its own: DropLookup says what each answer does
   * and does not establish, and the card is written from that rather than from a conclusion drawn
   * here. The drops list is refreshed either way, because it is the record a deploy leaves whether
   * or not this page read the 202, and on the home screen it is on the same page as the card.
   *
   * The one conclusion drawn here is whose the drop is, from the signed-in reader the shell has
   * already loaded. It is read from the cache rather than requested, because every page that runs a
   * deploy renders inside a shell that blocks on that answer, so it is there; and if it is not, the
   * answer is `unknown` and the card says less rather than something it made up.
   */
  const reconcile = useCallback(
    async (
      base: { reason: string; accepted: boolean; slug: string; redeploy: boolean; warnings: string[] },
      signal: AbortSignal,
      set: (p: Phase) => void,
    ) => {
      const phase = (lookup: DropLookup): Phase => ({ name: 'unconfirmed', ...base, lookup })
      void invalidateListings(qc)
      // The update screen reads the drop it is bound to and describes what it is serving, so that
      // read is stale from here on for a redeploy: the archive may already be a deploy of it.
      if (base.slug !== '') {
        void qc.invalidateQueries({ queryKey: keys.drop(base.slug) })
        void qc.invalidateQueries({ queryKey: keys.versions(base.slug) })
      }
      if (base.slug === '' || base.redeploy) {
        set(phase({ state: 'skipped' }))
        return
      }
      set(phase({ state: 'looking' }))
      try {
        const answer = await api<unknown>(`/api/v1/drops/${encodeURIComponent(base.slug)}`, { signal })
        // A 200 whose body is not a drop is not an answer about the name, so it goes to the failed
        // arm as itself. Without this the owner is read off it anyway and the reader is given a type
        // error as the reason the name could not be checked, which is a true state described by a
        // sentence about the wrong thing.
        if (!isDrop(answer)) throw new Error('The server answered with something this page could not read as a drop.')
        const me = qc.getQueryData<User>(keys.me)
        set(phase({ state: 'present', drop: answer, whose: me ? (me.id === answer.owner.id ? 'yours' : 'theirs') : 'unknown' }))
      } catch (e) {
        if (isAbort(e)) throw e
        // A 404 is the server answering the question that was asked, which is what is there now, and
        // that is all it is recorded as. Anything else is this browser failing to ask, or failing to
        // read what came back, and is reported as that rather than folded into either observation.
        if (e instanceof ApiError && e.status === 404) set(phase({ state: 'missing' }))
        else set(phase({ state: 'failed', reason: messageOf(e) }))
      }
    },
    [qc],
  )

  const start = useCallback(
    (o: StartOptions) =>
      run(async ({ work, ask }, set) => {
        const warnings: string[] = []
        if (o.collection.kind === 'files' && !o.collection.hasIndex) warnings.push('No index.html at the top level, so the site root answers 404.')
        let body: Blob
        if (o.collection.kind === 'zip') {
          body = o.collection.file
        } else {
          const total = o.collection.files.length
          set({ name: 'zipping', done: 0, total })
          body = await zipFiles(o.collection.files, { signal: work.signal, onProgress: (p) => set({ name: 'zipping', done: p.done, total: p.total }) })
        }
        set({ name: 'uploading', sent: 0, total: body.size })
        const path = o.redeploySlug ? redeployPath(o.redeploySlug, o) : newDropPath(o)
        let accepted
        try {
          accepted = await upload({ path, body, signal: work.signal, onProgress: (sent, total) => set({ name: 'uploading', sent, total }) })
        } catch (e) {
          // An upload with no answer is not a failure and not a cancellation, and it is the one exit
          // from this task that does not go through run's catch: run turns an abort into idle and
          // everything else into a failure, and both of those are claims this does not get to make.
          if (e instanceof UploadUnresolved) {
            // The asking lifetime, never the cancelled one: this is the exit a cancel after the
            // last byte takes, and the lookup has to be a request that can still be made.
            await reconcile(
              { reason: e.message, accepted: e.accepted, slug: o.redeploySlug || o.slug, redeploy: Boolean(o.redeploySlug), warnings },
              ask.signal,
              set,
            )
            return
          }
          throw e
        }
        // The description is a second write; its failure is a warning on the outcome, never a failed
        // deploy: the drop is online either way (design 2026-10-18 section 2).
        if (o.description !== undefined && !o.redeploySlug) {
          try {
            await api<unknown>(`/api/v1/drops/${encodeURIComponent(accepted.drop.slug)}`, { method: 'PATCH', body: { description: o.description } })
          } catch (e) {
            warnings.push(`The description was not saved: ${messageOf(e)}`)
          }
        }
        // The people asked for in the dialog, added the same way the viewer's Invite adds them. Each is
        // its own request, and a refusal is a warning that names the address: the drop is online anyway.
        if (o.invites && !o.redeploySlug) {
          for (const email of o.invites.emails) {
            try {
              await api<unknown>(`/api/v1/drops/${encodeURIComponent(accepted.drop.slug)}/people`, { method: 'POST', body: { email, role: o.invites.role } })
            } catch (e) {
              warnings.push(`${email} was not added: ${messageOf(e)}`)
            }
          }
        }
        await watch(accepted, warnings, work.signal, set)
      }),
    [reconcile, run, watch],
  )

  /**
   * recheck asks about the drop again from the card on screen. It is the way out of `unconfirmed`
   * and, like `resume`, it is not a second upload: the archive was sent, and what is missing is the
   * answer.
   */
  const recheck = useCallback(async () => {
    if (phase.name !== 'unconfirmed') return
    const { reason, accepted, slug, redeploy, warnings } = phase
    await run((life, set) => reconcile({ reason, accepted, slug, redeploy, warnings }, life.ask.signal, set))
  }, [phase, reconcile, run])

  /**
   * resume watches the deploy on screen again. It is the way out of `unwatched` and it is not a
   * second upload: the archive was accepted, so what is missing is the answer, not the files. From
   * any other phase there is nothing to resume and it does nothing.
   */
  const resume = useCallback(async () => {
    if (phase.name !== 'unwatched') return
    const { deploy, drop, warnings } = phase
    await run((life, set) => watch({ deploy, drop }, warnings, life.work.signal, set))
  }, [phase, run, watch])

  // Cancel ends the work and leaves the asking alone. Nothing offers a Cancel in a phase where a
  // question is outstanding, and if something did, cancelling the question would be cancelling the
  // one thing that can still tell the reader what the server has.
  const cancel = useCallback(() => {
    ctl.current?.work.abort()
  }, [])

  // reset is Deploy another and Try again. It stops a run as well, so that a reset from a phase
  // this hook does not offer a Cancel in cannot leave one running behind an idle screen.
  const reset = useCallback(() => {
    halt(ctl.current)
    setPhase({ name: 'idle' })
  }, [])

  const canCancel = phase.name === 'zipping' || phase.name === 'uploading'
  return { phase, start, recheck, resume, cancel, reset, canCancel }
}
