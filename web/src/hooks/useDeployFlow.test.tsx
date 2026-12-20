import { act, fireEvent, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

vi.mock('../lib/zip', () => ({ zipFiles: vi.fn() }))
vi.mock('../api/client', async (orig) => {
  const mod = await orig<typeof import('../api/client')>()
  return { ...mod, upload: vi.fn(), api: vi.fn() }
})

import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { api, upload, ApiError, UploadUnresolved } from '../api/client'
import { keys } from '../api/queries'
import type { Deploy, DeployAccepted, Drop, User } from '../api/types'
import { zipFiles } from '../lib/zip'
import { summarize } from '../lib/collect'
import { useDeployFlow } from './useDeployFlow'

// The hook invalidates the drops query when a deploy finishes, so it needs a QueryClient around it.
// One client per test, held here so a test can watch what the flow does to the cache.
let client: QueryClient
const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>

const files = summarize([{ path: 'index.html', file: new File(['x'], 'index.html') }])
const drop: Drop = { name: null, description: null, slug: 'lunch', type: 'site', url: 'https://lunch.drop.example.com', owner: { id: 'A', email: 'a', name: 'A' }, visibility: 'public', role: 'owner' as const, social: { likes: 0, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 }, retention: '7d', expiresAt: null, currentDeploy: null, waitingVersion: null, createdAt: '', updatedAt: '' }
const pending: Deploy = { id: 'D', version: 1, status: 'pending', fileCount: 0, totalBytes: 0, source: 'web', createdAt: '' }
const live: Deploy = { ...pending, status: 'live', fileCount: 1, totalBytes: 1, drop }
const accepted: DeployAccepted = { deploy: pending, drop, queries: [] }
// The signed-in reader, whom the shell has always loaded by the time a deploy runs. The drop above
// is owned by A, so this is its owner.
const me: User = { id: 'A', email: 'a', name: 'A', admin: false, bio: '', avatarUrl: null }

/** deferred is a promise the test settles by hand, so each phase can be observed while it is on. */
function deferred<T>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((ok, no) => {
    resolve = ok
    reject = no
  })
  return { promise, resolve, reject }
}

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })
  vi.mocked(zipFiles).mockImplementation(async (_files, opts) => {
    opts?.onProgress?.({ done: 1, total: 1 })
    return new Blob(['zip'], { type: 'application/zip' })
  })
})
afterEach(() => vi.resetAllMocks())

test('runs zipping, uploading and publishing, then reports the live drop', async () => {
  vi.mocked(upload).mockImplementation(async (opts) => {
    opts.onProgress?.(50, 100)
    return accepted
  })
  vi.mocked(api).mockResolvedValueOnce(pending).mockResolvedValueOnce(live)
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  const done = result.current.phase
  if (done.name === 'done') {
    expect(done.drop.slug).toBe('lunch')
    expect(done.deploy.status).toBe('live')
    expect(done.warnings).toEqual([])
  }
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops?type=site&slug=lunch&retention=7d')
  expect(vi.mocked(api).mock.calls[0][0]).toBe('/api/v1/deploys/D?wait=25s')
  // Task 8's list is showing the drops this deploy just changed, and the drop's own detail, which is
  // keyed apart from the lists and describes the deploy this one has replaced.
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drops'] })
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drop', 'lunch'] })
  // And the drop's version list, which the viewer shows: a new version is on it from now on.
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['versions', 'lunch'] })
})

// The three phases are the deliverable, so each one is observed while it is the one that is on: a
// count while zipping, a percentage while uploading, and Cancel offered by the first two only.
test('names each phase while it is running and offers cancel for the first two only', async () => {
  const zip = deferred<Blob>()
  let zipProgress: ((p: { done: number; total: number }) => void) | undefined
  vi.mocked(zipFiles).mockImplementation((_files, opts) => {
    zipProgress = opts?.onProgress
    return zip.promise
  })
  const sent = deferred<DeployAccepted>()
  let uploadProgress: ((sent: number, total: number) => void) | undefined
  vi.mocked(upload).mockImplementation((opts) => {
    uploadProgress = opts.onProgress
    return sent.promise
  })
  const poll = deferred<Deploy>()
  vi.mocked(api).mockReturnValue(poll.promise)

  const many = summarize([1, 2, 3, 4].map((n) => ({ path: `${n}.html`, file: new File(['x'], `${n}.html`) })))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  act(() => void result.current.start({ collection: many, slug: '', retention: '7d', publish: true }))

  await waitFor(() => expect(result.current.phase).toEqual({ name: 'zipping', done: 0, total: 4 }))
  expect(result.current.canCancel).toBe(true)
  act(() => zipProgress?.({ done: 3, total: 4 }))
  expect(result.current.phase).toEqual({ name: 'zipping', done: 3, total: 4 })

  act(() => zip.resolve(new Blob([new Uint8Array(1000)])))
  await waitFor(() => expect(result.current.phase).toEqual({ name: 'uploading', sent: 0, total: 1000 }))
  expect(result.current.canCancel).toBe(true)
  act(() => uploadProgress?.(400, 1000))
  expect(result.current.phase).toEqual({ name: 'uploading', sent: 400, total: 1000 })

  act(() => sent.resolve(accepted))
  await waitFor(() => expect(result.current.phase.name).toBe('publishing'))
  // The server owns the deploy from its 202 on, so there is nothing left to call back.
  expect(result.current.canCancel).toBe(false)

  act(() => poll.resolve(live))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
})

test('a zip collection skips zipping and a redeploy posts to the drop', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  const zip = { kind: 'zip' as const, file: new File(['pk'], 's.zip', { type: 'application/zip' }) }
  await act(() => result.current.start({ collection: zip, slug: 'lunch', retention: '', publish: true, redeploySlug: 'lunch' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(zipFiles).not.toHaveBeenCalled()
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops/lunch/deploys')
})

// A folder with nothing at its root is published all the same, and the warning rides along to the
// result card so it is still on screen once the drop is live.
test('a folder with no index.html carries the warning through to the result', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue(live)
  const noIndex = summarize([{ path: 'about.html', file: new File(['x'], 'about.html') }])
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: noIndex, slug: '', retention: '', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(result.current.phase).toMatchObject({ warnings: [expect.stringContaining('index.html')] })
  // Neither an empty slug nor an empty retention is sent as a parameter: the server picks both.
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops?type=site')
})

test('a failed deploy reports the server error', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue({ ...pending, status: 'failed', error: '5,412 files exceeds the limit of 5,000' })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('failed'))
  expect(result.current.phase).toMatchObject({ message: '5,412 files exceeds the limit of 5,000' })
})

// A deploy of this drop that landed while this one was publishing takes the drop over. The drop is
// live either way, so this is the result card with a sentence about it and not a failure.
test('a deploy that was superseded while publishing is still a live drop', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue({ ...live, status: 'superseded' })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(result.current.phase).toMatchObject({ warnings: [expect.stringContaining('replaced')] })
})

// A status this dashboard has never heard of still ends the flow: polling on for a state that will
// never be pending again would leave Publishing on screen for good.
test('a status this dashboard does not know ends the flow rather than polling on', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue({ ...pending, status: 'quarantined' as Deploy['status'] })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('failed'))
  expect(result.current.phase).toMatchObject({ message: expect.stringContaining('quarantined') })
  expect(vi.mocked(api)).toHaveBeenCalledTimes(1)
})

// A poll answer this flow cannot read is not the server saying the deploy did not go live. Reading a
// missing status as a failure announces an outcome out of an answer nobody could read, which is the
// same mistake the acceptance check above removes, one step later: so it is asked again, and then
// reported as watching stopped, which is the phase that claims nothing.
test('a poll answer that is not a deploy stops watching rather than claiming a failure', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue({})
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'), { timeout: 5000 })
  expect(result.current.phase).toMatchObject({
    // The deploy the 202 named, not the answer that could not be read: that id is still how the
    // reader goes and looks.
    deploy: { id: 'D', status: 'pending' },
    reason: expect.stringContaining('could not read as a deploy'),
  })
  expect(vi.mocked(api).mock.calls.length).toBeGreaterThan(1)
})

test('a zip that fails reports its own error and never uploads', async () => {
  vi.mocked(zipFiles).mockRejectedValue(new Error('The zip worker failed.'))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  expect(result.current.phase).toMatchObject({ name: 'failed', message: 'The zip worker failed.' })
  expect(upload).not.toHaveBeenCalled()
})

test('cancel during zipping returns to idle and stops the worker', async () => {
  let signal: AbortSignal | undefined
  vi.mocked(zipFiles).mockImplementation((_files, opts) => {
    signal = opts?.signal
    return new Promise((_, reject) => opts?.signal?.addEventListener('abort', () => reject(new DOMException('x', 'AbortError'))))
  })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  let p!: Promise<void>
  act(() => {
    p = result.current.start({ collection: files, slug: '', retention: '7d', publish: true })
  })
  await waitFor(() => expect(result.current.phase.name).toBe('zipping'))
  expect(result.current.canCancel).toBe(true)
  act(() => result.current.cancel())
  await p
  expect(signal?.aborted).toBe(true)
  // waitFor rather than a plain assertion: start resolves in the same continuation that sets the
  // phase, so awaiting it resumes this test before React has committed that render.
  await waitFor(() => expect(result.current.phase.name).toBe('idle'))
  expect(upload).not.toHaveBeenCalled()
})

// The ordinary cancel, with bytes still to send: the server spools the whole archive before it
// creates a row, so nothing can have been accepted and idle is the truth. The client is what decides
// which kind of cancel this was, and its own tests hold both.
test('cancel during upload returns to idle without an error', async () => {
  vi.mocked(upload).mockImplementation((opts) => new Promise((_, reject) => opts.signal?.addEventListener('abort', () => reject(new DOMException('x', 'AbortError')))))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  let p!: Promise<void>
  act(() => {
    p = result.current.start({ collection: files, slug: '', retention: '7d', publish: true })
  })
  await waitFor(() => expect(result.current.phase.name).toBe('uploading'))
  expect(result.current.canCancel).toBe(true)
  act(() => result.current.cancel())
  await p
  await waitFor(() => expect(result.current.phase.name).toBe('idle'))
  expect(api).not.toHaveBeenCalled()
})

// The upload is the one request this dashboard cannot lose to a mis-aimed drop: the browser's own
// default for a dropped file is to navigate to it, which takes the page and the upload with it.
test('while a deploy is in flight a stray drop on the page cannot navigate it away', async () => {
  vi.mocked(upload).mockImplementation((opts) => new Promise((_, reject) => opts.signal?.addEventListener('abort', () => reject(new DOMException('x', 'AbortError')))))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  const dataTransfer = { types: ['Files'] }
  // dispatchEvent answers false for an event whose default was prevented.
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(true)
  let p!: Promise<void>
  act(() => {
    p = result.current.start({ collection: files, slug: '', retention: '7d', publish: true })
  })
  await waitFor(() => expect(result.current.phase.name).toBe('uploading'))
  expect(fireEvent.dragOver(document.body, { dataTransfer })).toBe(false)
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(false)
  // A drag of anything else is left alone, because dropping text on a page is not a navigation.
  expect(fireEvent.drop(document.body, { dataTransfer: { types: ['text/plain'] } })).toBe(true)
  act(() => result.current.cancel())
  await p
  await waitFor(() => expect(result.current.phase.name).toBe('idle'))
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(true)
})

// Publishing cannot be cancelled, but a reader who navigates away is done with this flow: the poll
// stops rather than long-polling on behind a page nobody is watching.
test('unmounting stops the flow', async () => {
  let signal: AbortSignal | undefined
  vi.mocked(upload).mockImplementation((opts) => {
    signal = opts.signal
    return new Promise((_, reject) => opts.signal?.addEventListener('abort', () => reject(new DOMException('x', 'AbortError'))))
  })
  const { result, unmount } = renderHook(() => useDeployFlow(), { wrapper })
  act(() => void result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('uploading'))
  unmount()
  expect(signal?.aborted).toBe(true)
})

// Nothing in the dashboard starts a second deploy while one is running, which is exactly why the
// hook must not fall apart if something does: the older run is stopped and cannot report anything.
test('a second start supersedes the first', async () => {
  const first = deferred<DeployAccepted>()
  let firstSignal: AbortSignal | undefined
  vi.mocked(upload)
    .mockImplementationOnce((opts) => {
      firstSignal = opts.signal
      return first.promise
    })
    .mockImplementationOnce(async () => accepted)
  vi.mocked(api).mockResolvedValue(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  act(() => void result.current.start({ collection: files, slug: 'one', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('uploading'))
  await act(() => result.current.start({ collection: files, slug: 'two', retention: '7d', publish: true }))
  expect(firstSignal?.aborted).toBe(true)
  // The first run rejects with its abort after the second has already finished, and its handler must
  // not put the flow back to idle over the second run's result.
  act(() => first.reject(new DOMException('x', 'AbortError')))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[1][0].path).toBe('/api/v1/drops?type=site&slug=two&retention=7d')
})

test('reset stops a running deploy and clears the phase', async () => {
  let signal: AbortSignal | undefined
  vi.mocked(upload).mockImplementation((opts) => {
    signal = opts.signal
    return new Promise((_, reject) => opts.signal?.addEventListener('abort', () => reject(new DOMException('x', 'AbortError'))))
  })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  let p!: Promise<void>
  act(() => {
    p = result.current.start({ collection: files, slug: '', retention: '7d', publish: true })
  })
  await waitFor(() => expect(result.current.phase.name).toBe('uploading'))
  act(() => result.current.reset())
  await p
  expect(signal?.aborted).toBe(true)
  expect(result.current.phase.name).toBe('idle')
})

// The three ways of never reading the answer to an upload. The server can accept an archive and
// begin publishing before the 202 arrives, so none of them is a failure and none is a cancellation:
// each lands in `unconfirmed`, which then asks the server about the drop rather than guessing.

// Case one, a lost response. It used to say "The upload did not reach the server" and enter failed,
// which invited a retry that would have created a second drop.
//
// What the lookup answers is recorded as an observation and not as a verdict: a drop of that name is
// there whether this upload created it or the server refused this upload because it was already
// there, and the phase carries the drop rather than a conclusion about it.
test('a lost upload answer is unconfirmed and carries what the lookup saw', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockResolvedValue(drop)
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'present' } }))
  expect(result.current.phase).toMatchObject({
    accepted: false,
    slug: 'lunch',
    redeploy: false,
    reason: expect.stringContaining('lost before its answer arrived'),
    // whose is unknown here because nothing has loaded the reader: the two tests below are the two
    // answers that are available when the shell has.
    lookup: { state: 'present', drop: { slug: 'lunch' }, whose: 'unknown' },
  })
  expect(vi.mocked(api).mock.calls[0][0]).toBe('/api/v1/drops/lunch')
  // The list is what the deploy left behind whether or not this page read the 202, so it is
  // refreshed either way: on the home screen it is on the same page as the card.
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drops'] })
})

// A 404 is what is there now and nothing more. The server prepares the archive before it records the
// drop, so this same answer comes back for a deploy that is landing, and the phase records the
// absence rather than reading it as an archive that never arrived.
test('no drop of that name is recorded as an absence, not as an upload that never arrived', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Not Found', status: 404 }))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'missing' } }))
})

// The one thing a lookup does settle, and it settles it in one direction only. A drop this upload
// created is owned by whoever is signed in, so a drop owned by anybody else was not created by this
// upload: nothing of the reader's is published under that name.
test('a drop of that name owned by somebody else is marked as theirs', async () => {
  client.setQueryData(keys.me, me)
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockResolvedValue({ ...drop, owner: { id: 'B', email: 'b', name: 'Bo' } })
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ lookup: { state: 'present', whose: 'theirs' } }))
})

// The reader's own drop of that name settles nothing: it can be this upload's, or one from last
// week that the server refused this upload for.
test('a drop of that name owned by the reader is marked as yours and settles nothing', async () => {
  client.setQueryData(keys.me, me)
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockResolvedValue(drop)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ lookup: { state: 'present', whose: 'yours' } }))
})

// Anything but a 404 is this browser failing to ask, which is not an answer about the deploy and is
// not folded into either outcome.
test('a lookup that could not be answered leaves the question open', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockRejectedValue(new TypeError('Failed to fetch'))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'failed' } }))
  expect(result.current.phase).toMatchObject({ lookup: { reason: expect.stringContaining('Failed to fetch') } })
})

// A deploy that asked for no name has none to look up, so nothing is asked of the server and the
// list is the only place it can be recognised. This is the case the retry would have doubled.
test('a deploy with a generated name has nothing to look up and asks nothing', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'skipped' }, slug: '' }))
  expect(api).not.toHaveBeenCalled()
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drops'] })
})

// Case two, a malformed response. A 202 is an explicit acceptance whatever its body holds, so the
// deploy exists: that is the one thing this phase can assert, and it used to enter failed instead.
test('an unreadable acceptance is an acceptance, and the phase says so', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The server accepted the upload, and its answer could not be read.', true))
  vi.mocked(api).mockResolvedValue(drop)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'present' } }))
  expect(result.current.phase).toMatchObject({ accepted: true })
})

// Case three, an abort inside the window. Cancel still aborts the request, and the client decides
// what that means from whether the body was fully sent; the flow reports the answer rather than
// claiming a cancellation. A cancel with bytes still to send is unchanged and is covered above.
test('a cancel after the archive was sent is unconfirmed rather than idle', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The upload was cancelled after the whole archive had been sent.', false))
  vi.mocked(api).mockResolvedValue(drop)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unconfirmed'))
  expect(result.current.phase).toMatchObject({ reason: expect.stringContaining('cancelled after the whole archive') })
})

// A redeploy names a drop that is there whether or not the archive landed, so looking it up would
// answer a different question and is not asked. What the phase carries instead is the redeploy flag,
// which is what lets the card offer a second attempt: a redeploy cannot become a second drop, and
// the server refuses one outright while a deploy of it is in progress. The drop detail is
// invalidated, because the update screen's own description of what that address serves is now stale.
test('a redeploy with no answer skips the lookup and refreshes the drop it was for', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '', publish: true, redeploySlug: 'lunch' }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', redeploy: true, slug: 'lunch', lookup: { state: 'skipped' } }))
  expect(api).not.toHaveBeenCalled()
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drops'] })
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['drop', 'lunch'] })
  // And the drop's version list, which the viewer shows: a new version is on it from now on.
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['versions', 'lunch'] })
})

// recheck is the way out of the phase and it is not a second upload: it asks the same question
// again, which is what the card's Check again offers.
test('recheck asks about the drop again and never uploads twice', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  vi.mocked(api).mockRejectedValueOnce(new TypeError('Failed to fetch'))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })

  // Nothing to recheck from an idle screen, so nothing is asked of the server.
  await act(() => result.current.recheck())
  expect(result.current.phase.name).toBe('idle')
  expect(api).not.toHaveBeenCalled()

  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'failed' } }))

  vi.mocked(api).mockResolvedValueOnce(drop)
  await act(() => result.current.recheck())
  await waitFor(() => expect(result.current.phase).toMatchObject({ name: 'unconfirmed', lookup: { state: 'present' } }))
  expect(upload).toHaveBeenCalledTimes(1)
  expect(vi.mocked(api)).toHaveBeenCalledTimes(2)
})

// A status the server chose is an answer and stays a failure: it is the deploy not existing, which
// is the one thing an unresolved upload is not.
test('a refusal the server wrote is still a failure', async () => {
  vi.mocked(upload).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Slug taken', status: 409, detail: 'Another live drop uses this name.' }))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'x', retention: '7d', publish: true }))
  expect(result.current.phase).toMatchObject({ name: 'failed', message: 'Another live drop uses this name.' })
  expect(api).not.toHaveBeenCalled()
})

// The card for an unconfirmed upload is the only record this browser has that an archive went out
// with no answer, so a mis-aimed drop while it is up must not navigate the page away and take that
// with it, which is what would send the reader back to a form with no reason not to deploy again.
test('a stray drop cannot navigate away the card that holds an unconfirmed upload', async () => {
  vi.mocked(upload).mockRejectedValue(new UploadUnresolved('The connection to the server was lost before its answer arrived.', false))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  const dataTransfer = { types: ['Files'] }
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unconfirmed'))
  // dispatchEvent answers false for an event whose default was prevented.
  expect(fireEvent.dragOver(document.body, { dataTransfer })).toBe(false)
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(false)
  act(() => result.current.reset())
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(true)
})

// A poll that could not be answered says nothing about the deploy: the server owns it and is most
// likely still writing objects, so the flow asks again instead of declaring a failure.
test('a poll that fails once is retried', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api)
    .mockRejectedValueOnce(new ApiError({ type: 'about:blank', title: 'Bad Gateway', status: 502 }))
    .mockResolvedValueOnce(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(api)).toHaveBeenCalledTimes(2)
})

// A poll nobody could answer is not the server saying the deploy failed. The server has owned the
// deploy since it answered 202, so the flow stops watching and says so, keeping the id and the drop
// it was given: the deploy is whatever it is, and the reader can still go and look.
test('a poll that keeps failing stops watching rather than claiming a failure', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockRejectedValue(new TypeError('Failed to fetch'))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'))
  expect(result.current.phase).toMatchObject({
    deploy: { id: 'D', status: 'pending' },
    drop: { slug: 'lunch' },
    reason: expect.stringContaining('Failed to fetch'),
  })
  expect(vi.mocked(api).mock.calls.length).toBeGreaterThan(1)
})

// A problem document is an answer to the request and not a hiccup, so it is not repeated: a session
// that has ended will have ended on the fourth attempt too. It is still not an answer about the
// deploy, so this ends the same way, watching stopped rather than a failure announced.
test('a poll refused with a problem document is not retried and still claims no outcome', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Unauthorized', status: 401, detail: 'Your session has ended.' }))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'))
  expect(result.current.phase).toMatchObject({ deploy: { id: 'D' }, reason: 'Your session has ended.' })
  expect(vi.mocked(api)).toHaveBeenCalledTimes(1)
})

// Losing sight of a deploy is recoverable, and recovering means watching the deploy that was already
// accepted rather than uploading the files a second time.
test('resume watches the same deploy again and reports the drop it finds', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockRejectedValueOnce(new ApiError({ type: 'about:blank', title: 'Unauthorized', status: 401, detail: 'Your session has ended.' }))
  const noIndex = summarize([{ path: 'about.html', file: new File(['x'], 'about.html') }])
  const { result } = renderHook(() => useDeployFlow(), { wrapper })

  // Nothing to resume from an idle screen, so nothing is asked of the server.
  await act(() => result.current.resume())
  expect(result.current.phase.name).toBe('idle')
  expect(api).not.toHaveBeenCalled()

  await act(() => result.current.start({ collection: noIndex, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'))
  // The warnings this deploy collected are carried through, so whichever page resumes can render the
  // result exactly as it would have if the poll had never been interrupted.
  expect(result.current.phase).toMatchObject({ warnings: [expect.stringContaining('index.html')] })

  vi.mocked(api).mockResolvedValueOnce(live)
  await act(() => result.current.resume())
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(result.current.phase).toMatchObject({ drop: { slug: 'lunch' }, warnings: [expect.stringContaining('index.html')] })
  expect(vi.mocked(api).mock.calls[1][0]).toBe('/api/v1/deploys/D?wait=25s')
  // The archive was posted once: resume is not a second upload.
  expect(upload).toHaveBeenCalledTimes(1)
})

// The card for a deploy this browser lost sight of holds the only copy of an id the server has
// already accepted, so a mis-aimed drop while it is up must not navigate the page away and take that
// id with it. The three running phases are covered above; this is the fourth thing worth keeping.
test('a stray drop cannot navigate away the card that holds an unwatched deploy id', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Unauthorized', status: 401, detail: 'Your session has ended.' }))
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  const dataTransfer = { types: ['Files'] }
  await act(() => result.current.start({ collection: files, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'))
  // dispatchEvent answers false for an event whose default was prevented.
  expect(fireEvent.dragOver(document.body, { dataTransfer })).toBe(false)
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(false)
  act(() => result.current.reset())
  expect(fireEvent.drop(document.body, { dataTransfer })).toBe(true)
})

// The warnings live in the phase, which is React state, and watch appends to the array it is given.
// Resuming twice into a superseded deploy is what shows the difference: with the array shared, the
// second resume finds the first one's warning already there and reports it twice.
test('resume does not write into the warnings held in the phase it was rendered with', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Unauthorized', status: 401, detail: 'Your session has ended.' }))
  const noIndex = summarize([{ path: 'about.html', file: new File(['x'], 'about.html') }])
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: noIndex, slug: '', retention: '7d', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('unwatched'))
  const held = result.current.phase.name === 'unwatched' ? result.current.phase.warnings : []
  expect(held).toHaveLength(1)

  vi.mocked(api).mockResolvedValueOnce({ ...live, status: 'superseded' })
  await act(() => result.current.resume())
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(result.current.phase).toMatchObject({ warnings: [expect.stringContaining('index.html'), expect.stringContaining('already replaced')] })
  // The array the card was rendered with is untouched, so a second look at that same card would not
  // start from a warning the first look appended.
  expect(held).toHaveLength(1)
})

// The query string is the whole of what the two new controls do, so each is asserted as the
// parameter it becomes rather than as a value that was passed along.
test('a restricted draft asks for both parameters, and the defaults ask for neither', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', visibility: 'restricted', publish: false }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops?type=site&slug=lunch&retention=7d&visibility=restricted&publish=false')

  // public and publish are the server's own defaults, so asking for them explicitly would be a
  // different request that says the same thing.
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', visibility: 'public', publish: true }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[1][0].path).toBe('/api/v1/drops?type=site&slug=lunch&retention=7d')
})

test('both upload routes carry a version note without changing the other parameters', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  const note = 'Café & tea + lunch #2'
  const opts = { collection: files, slug: 'lunch', retention: '7d', publish: false, note }
  await act(() => result.current.start(opts))
  await act(() => result.current.start({ ...opts, redeploySlug: 'lunch', base: 'D1' }))
  const paths = vi.mocked(upload).mock.calls.map(([req]) => req.path)
  expect(paths).toEqual([
    '/api/v1/drops?type=site&slug=lunch&retention=7d&note=Caf%C3%A9+%26+tea+%2B+lunch+%232&publish=false',
    '/api/v1/drops/lunch/deploys?publish=false&base=D1&note=Caf%C3%A9+%26+tea+%2B+lunch+%232',
  ])
})

test('a redeploy kept as a draft says so in the query, and a published one sends nothing', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValue(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: '', retention: '', publish: false, redeploySlug: 'lunch votes' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops/lunch%20votes/deploys?publish=false')

  await act(() => result.current.start({ collection: files, slug: '', retention: '', publish: true, redeploySlug: 'lunch votes' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[1][0].path).toBe('/api/v1/drops/lunch%20votes/deploys')
})

// ready is a deploy that finished and was not published. It is an outcome and not a failure, so the
// flow stops on it the way it stops on live, and the card is what tells the two apart.
test('a deploy that finishes as a draft ends the watch in done, not in failed', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  const ready: Deploy = { ...pending, status: 'ready', fileCount: 1, totalBytes: 1, drop }
  vi.mocked(api).mockResolvedValue(ready)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: false }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  const done = result.current.phase
  if (done.name === 'done') {
    expect(done.deploy.status).toBe('ready')
    // The superseded warning is not a draft's: nothing replaced it, because it never went live.
    expect(done.warnings).toEqual([])
  }
})

// A description does not travel on create (the body is the zip): it is a PATCH right after the
// 202, and a refused PATCH is a warning on the outcome, not a failed deploy (design 2026-10-18
// section 2). The name travels as a query parameter, an empty one included, since "" is "none".
test('a name goes in the query, a description is a PATCH after the 202, and a refused PATCH is a warning', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api).mockResolvedValueOnce(drop).mockResolvedValueOnce(pending).mockResolvedValueOnce(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true, name: 'Team lunch', description: 'Where we eat' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[0][0].path).toBe('/api/v1/drops?type=site&slug=lunch&retention=7d&name=Team+lunch')
  expect(vi.mocked(api).mock.calls[0]).toEqual(['/api/v1/drops/lunch', { method: 'PATCH', body: { description: 'Where we eat' } }])
  if (result.current.phase.name === 'done') expect(result.current.phase.warnings).toEqual([])

  vi.mocked(api).mockReset()
  vi.mocked(api).mockRejectedValueOnce(new ApiError({ type: 'about:blank', title: 'Invalid description', status: 400, detail: 'The description is longer than 1000 characters.' })).mockResolvedValueOnce(pending).mockResolvedValueOnce(live)
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true, name: '', description: 'x' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(upload).mock.calls[1][0].path).toBe('/api/v1/drops?type=site&slug=lunch&retention=7d&name=')
  if (result.current.phase.name === 'done') expect(result.current.phase.warnings).toEqual(['The description was not saved: The description is longer than 1000 characters.'])

  // A prefilled description the person cleared is "" and is sent, so the page's does not fill it.
  vi.mocked(api).mockReset()
  vi.mocked(api).mockResolvedValueOnce(drop).mockResolvedValueOnce(pending).mockResolvedValueOnce(live)
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', publish: true, description: '' }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(api).mock.calls[0]).toEqual(['/api/v1/drops/lunch', { method: 'PATCH', body: { description: '' } }])
})

// People asked for under Restricted are added once the drop exists, one request each, and a refused
// one is a warning naming the address: the drop is online either way.
test('invites are added after the 202, one each, and a refused one is a warning', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  vi.mocked(api)
    .mockResolvedValueOnce({})
    .mockRejectedValueOnce(new ApiError({ type: 'about:blank', title: 'Not a member', status: 422, detail: 'No member has that address.' }))
    .mockResolvedValueOnce(pending)
    .mockResolvedValueOnce(live)
  const { result } = renderHook(() => useDeployFlow(), { wrapper })
  await act(() => result.current.start({ collection: files, slug: 'lunch', retention: '7d', visibility: 'restricted', publish: true, invites: { emails: ['kari@example.com', 'nobody@example.com'], role: 'editor' } }))
  await waitFor(() => expect(result.current.phase.name).toBe('done'))
  expect(vi.mocked(api).mock.calls[0]).toEqual(['/api/v1/drops/lunch/people', { method: 'POST', body: { email: 'kari@example.com', role: 'editor' } }])
  expect(vi.mocked(api).mock.calls[1]).toEqual(['/api/v1/drops/lunch/people', { method: 'POST', body: { email: 'nobody@example.com', role: 'editor' } }])
  if (result.current.phase.name === 'done') expect(result.current.phase.warnings).toEqual(['nobody@example.com was not added: No member has that address.'])
})
