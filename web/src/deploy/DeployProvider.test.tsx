import { act, fireEvent, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

vi.mock('../hooks/useDeployFlow', () => ({ useDeployFlow: vi.fn() }))
import { useDeployFlow, type Phase } from '../hooks/useDeployFlow'
import { DeployProvider } from './DeployProvider'
import { useDeploy } from '../hooks/useDeploy'
import type { Collection } from '../lib/collect'
import { Route, Routes } from 'react-router'
import Dashboard from '../pages/Dashboard'
import PageRoute from '../pages/PageRoute'
import { drop, instance, liveDeploy, me } from '../test/fixtures'
import { renderApp } from '../test/render'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

function flow(phase: Phase, over: Partial<ReturnType<typeof useDeployFlow>> = {}) {
  const start = vi.fn(async () => {})
  vi.mocked(useDeployFlow).mockReturnValue({
    phase,
    start,
    recheck: vi.fn(async () => {}),
    resume: vi.fn(async () => {}),
    cancel: vi.fn(),
    reset: vi.fn(),
    canCancel: phase.name === 'zipping' || phase.name === 'uploading',
    ...over,
  })
  return start
}

function stubFetch(own: ReturnType<typeof drop>[] = []) {
  const calls: { method: string; path: string }[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://x')
      const path = url.pathname
      calls.push({ method: init?.method ?? 'GET', path })
      const json = (v: unknown) => new Response(JSON.stringify(v))
      if (path.includes('/api/v1/slugs/')) return json({ available: true })
      if (path === '/api/v1/me') return json(me)
      if (path === '/api/v1/instance') return json(instance)
      if (path === '/api/v1/drops' && !url.searchParams.get('shared')) return json({ items: own })
      if (path === '/api/v1/drops') return json({ items: [] })
      if (path === '/api/v1/me/bookmarks') return json({ items: [] })
      const one = own.find((d) => path === `/api/v1/drops/${d.slug}`)
      if (one) return json(one)
      if (path.endsWith('/deploys')) return json({ items: [] })
      if (path.endsWith('/comments')) return json({ items: [] })
      if (path.endsWith('/publish') && init?.method === 'POST') return json(own[0] ?? drop('lunch'))
      return new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 })
    }),
  )
  return calls
}

const folder = (paths: string[]): Collection => {
  const files = paths.map((path) => ({ path, file: new File(['x'], path.split('/').pop() ?? path) }))
  return { kind: 'files', files, totalBytes: files.length, hasIndex: paths.some((p) => /^([^/]+\/)?index\.html$/.test(p) && (p.split('/').length === 1 || paths.every((q) => q.startsWith(p.split('/')[0] + '/')))) }
}

/** Probe drives the provider from the outside the way a card or the bar would. */
function Probe({ offer, forSlug }: { offer: Collection; forSlug: string | null }) {
  const d = useDeploy()
  const state = d.stateOf('lunch')
  return (
    <div>
      <button type="button" onClick={() => d.offer(offer, forSlug)}>
        Offer
      </button>
      <button type="button" onClick={d.tryAgain}>
        Try again
      </button>
      <p>{`pending:${d.pending ? 'yes' : 'no'} state:${state ? JSON.stringify(state) : 'none'}`}</p>
    </div>
  )
}

test('offering a folder runs the checks and opens the dialog for a new drop', async () => {
  stubFetch()
  flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['portfolio/index.html', 'portfolio/a.css'])} forSlug={null} />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  const dialog = await screen.findByRole('dialog', { name: 'New drop' })
  expect(within(dialog).getByRole('textbox', { name: 'Address' })).toHaveValue('portfolio')
  expect(dialog).toHaveTextContent('2 files')
})

test('offering a folder for a version starts at once as a draft', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  await vi.waitFor(() => expect(start).toHaveBeenCalledWith(expect.objectContaining({ slug: 'lunch', redeploySlug: 'lunch', publish: false })))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

test('a version whose folder fails a check shows the check in the dialog instead', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['portfolio/src/app.js'])} forSlug="lunch" />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('No index.html at the top of portfolio.')
  expect(start).not.toHaveBeenCalled()
})

test('a second offer while uploading is refused with a toast', async () => {
  stubFetch()
  flow({ name: 'uploading', sent: 1, total: 4 })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['index.html'])} forSlug={null} />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  expect(await screen.findByRole('region', { name: 'Notifications' })).toHaveTextContent('Wait for the upload to finish')
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

test('stateOf maps the phase onto the card of the drop being uploaded', async () => {
  stubFetch()
  flow({ name: 'uploading', sent: 1, total: 4 })
  const { rerender } = renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  // The provider learns which drop from the offer that started the run.
  expect(screen.getByText('pending:no state:none')).toBeInTheDocument()
  flow({ name: 'done', deploy: { ...liveDeploy, status: 'ready', version: 6 }, drop: drop('lunch'), warnings: [] })
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  expect(screen.getByText('pending:no state:{"kind":"waiting","version":6}')).toBeInTheDocument()
})

test('a folder picked through the input goes to the dialog, and Publish starts the flow', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <p>page</p>
    </DeployProvider>,
  )
  await userEvent.upload(screen.getByTestId('folder-input'), new File(['<h1>'], 'index.html'))
  const dialog = await screen.findByRole('dialog', { name: 'New drop' })
  expect(dialog).toHaveTextContent('1 file')
  expect(within(dialog).getByRole('textbox', { name: 'Address' })).toHaveValue('')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(start).toHaveBeenCalledWith(expect.objectContaining({ slug: '', retention: 'forever', visibility: 'private', publish: true }))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

// A folder dropped on a card whose index sits one level down is still a new version of that drop:
// fixing the root leaves room for a note before the draft starts.
test('a version whose folder needs Use dist stays a version after the fix', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['app/dist/index.html', 'app/dist/a.css'])} forSlug="lunch" />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  const dialog = await screen.findByRole('dialog', { name: 'New version of lunch' })
  expect(within(dialog).queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument()
  const submit = within(dialog).getByRole('button', { name: 'Upload draft' })
  expect(submit).toBeDisabled()
  await userEvent.type(within(dialog).getByRole('textbox', { name: /Version note/ }), 'Fix navigation')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Use dist' }))
  expect(start).not.toHaveBeenCalled()
  await userEvent.click(submit)
  expect(start).toHaveBeenCalledWith(expect.objectContaining({ slug: 'lunch', redeploySlug: 'lunch', publish: false, note: 'Fix navigation' }))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

test('the next new drop is not prefilled with the last name asked for', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  const { rerender } = renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['Portfolio/index.html'])} forSlug={null} />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  const first = await screen.findByRole('dialog', { name: 'New drop' })
  expect(within(first).getByRole('textbox', { name: 'Address' })).toHaveValue('portfolio')
  await within(first).findByText('Available')
  await userEvent.click(within(first).getByRole('button', { name: 'Publish' }))
  expect(start).toHaveBeenCalledTimes(1)
  // Back to idle (the run finished), then another folder.
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['blog/index.html'])} forSlug={null} />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  const second = await screen.findByRole('dialog', { name: 'New drop' })
  expect(within(second).getByRole('textbox', { name: 'Address' })).toHaveValue('blog')
})

test('New version keeps the note through a zip change and retries with the same base and note', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  function Version() {
    const d = useDeploy()
    return (
      <>
        <button onClick={() => d.newVersion('lunch', 'D4')}>New version</button>
        <button onClick={d.tryAgain}>Retry</button>
      </>
    )
  }
  const tree = () => <DeployProvider instance={instance} me={me}><Version /></DeployProvider>
  const { rerender } = renderApp(tree())
  const open = screen.getByRole('button', { name: 'New version' })
  await userEvent.click(open)
  const dialog = screen.getByRole('dialog', { name: 'New version of lunch' })
  const field = within(dialog).getByRole('textbox', { name: /Version note/ })
  const submit = within(dialog).getByRole('button', { name: 'Upload draft' })
  await userEvent.type(field, 'Added menu')
  expect(submit).toBeDisabled()
  const zip = screen.getByTestId('zip-input')
  const pick = (name: string) => fireEvent.change(zip, { target: { files: [new File(['zip'], name, { type: 'application/zip' })] } })
  pick('menu.zip')
  await within(dialog).findByText('menu')
  pick('update.zip')
  await within(dialog).findByText('update')
  expect(field).toHaveValue('Added menu')
  expect(start).not.toHaveBeenCalled()
  fireEvent.change(field, { target: { value: 'x'.repeat(201) } })
  expect(submit).toBeDisabled()
  fireEvent.change(field, { target: { value: '  Added menu  ' } })
  await userEvent.click(submit)
  expect(start).toHaveBeenCalledWith(expect.objectContaining({ redeploySlug: 'lunch', publish: false, base: 'D4', note: 'Added menu' }))
  const retry = flow({ name: 'failed', message: 'Upload failed', drop: drop('lunch') })
  rerender(tree())
  await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(retry.mock.calls).toEqual(start.mock.calls)
  await userEvent.click(open)
  expect(screen.getByRole('textbox', { name: /Version note/ })).toHaveValue('')
  await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(retry).toHaveBeenCalledTimes(1)
})

test('Try again on a failed version sends the same folder as a version again', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  const { rerender } = renderApp(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  await vi.waitFor(() => expect(start).toHaveBeenCalledTimes(1))
  flow({ name: 'failed', message: 'The archive was refused.', drop: drop('lunch') })
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
  await vi.waitFor(() => expect(vi.mocked(useDeployFlow).mock.results.at(-1)?.value.start).toHaveBeenCalledWith(expect.objectContaining({ redeploySlug: 'lunch', publish: false })))
  expect(screen.queryByRole('dialog', { name: 'New drop' })).not.toBeInTheDocument()
})

test('a draft outcome toast offers Publish, which publishes that deploy', async () => {
  const calls = stubFetch([drop('lunch')])
  flow({ name: 'done', deploy: { ...liveDeploy, id: 'D9', status: 'ready', version: 6 }, drop: drop('lunch'), warnings: [] })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <p>page</p>
    </DeployProvider>,
  )
  const region = await screen.findByRole('region', { name: 'Notifications' })
  await vi.waitFor(() => expect(region).toHaveTextContent('Draft v6 of lunch'))
  await userEvent.click(within(region).getByRole('button', { name: 'Publish' }))
  await vi.waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/drops/lunch/deploys/D9/publish')).toBe(true))
})

test('an upload in progress can be cancelled from its placeholder', async () => {
  stubFetch()
  const cancel = vi.fn()
  flow({ name: 'idle' }, { cancel })
  // A fresh element each time: React skips a rerender handed the very same element object.
  const tree = () => (
    <DeployProvider instance={instance} me={me}>
      <Dashboard page="mine" />
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>
  )
  const { rerender } = renderApp(tree())
  await screen.findByRole('heading', { level: 1 })
  // The provider learns the run from the offer; then the flow reports it uploading.
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  flow({ name: 'uploading', sent: 1, total: 4 }, { cancel, canCancel: true })
  rerender(tree())
  const card = await screen.findByRole('article', { name: /lunch, Uploading/ })
  await userEvent.click(within(card).getByRole('button', { name: 'Cancel upload' }))
  expect(cancel).toHaveBeenCalled()
})

test('the viewer shows a failed version outcome inline under Versions', async () => {
  stubFetch([drop('lunch')])
  const start = flow({ name: 'idle' })
  const { rerender } = renderApp(
    <DeployProvider instance={instance} me={me}>
      <Routes>
        <Route path="/" element={<PageRoute />} />
        <Route path="drops/:slug" element={<PageRoute />} />
      </Routes>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>,
    { route: '/' },
  )
  await screen.findByRole('article', { name: 'lunch.drop.example.com' })
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  await vi.waitFor(() => expect(start).toHaveBeenCalled())
  flow({ name: 'failed', message: 'The archive was refused.', drop: drop('lunch') })
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Routes>
        <Route path="/" element={<PageRoute />} />
        <Route path="drops/:slug" element={<PageRoute />} />
      </Routes>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>,
  )
  const card = await screen.findByRole('article', { name: 'lunch.drop.example.com' })
  await userEvent.click(within(card).getByRole('button', { name: 'Actions for lunch' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Settings' }))
  const dialog = await screen.findByRole('dialog', { name: 'lunch.drop.example.com' })
  await userEvent.click(await within(dialog).findByRole('tab', { name: /Versions/ }))
  // The viewer's toast echo mirrors the toast's words too; the outcome card is the one looked for.
  expect(await within(dialog).findByText('The archive was refused.', { ignore: '[data-toast-echo]' })).toBeInTheDocument()
  expect(within(dialog).getByRole('button', { name: /try again/i })).toBeInTheDocument()
})

// An upload still in the browser's hands shows in the viewer's Versions as an Uploading row with a
// Cancel, the same cancel the card has; once the server has the archive the row says Publishing
// with no Cancel; another drop's upload shows nothing here (design 2026-10-18 section 8).
test('the viewer offers Cancel in Versions while the upload is in the browser, and not after', async () => {
  stubFetch([drop('lunch'), drop('other')])
  const cancel = vi.fn()
  flow({ name: 'idle' }, { cancel })
  const tree = () => (
    <DeployProvider instance={instance} me={me}>
      <Routes>
        <Route path="/" element={<PageRoute />} />
        <Route path="drops/:slug" element={<PageRoute />} />
      </Routes>
      <Probe offer={folder(['dist/index.html'])} forSlug="lunch" />
    </DeployProvider>
  )
  const { rerender } = renderApp(tree(), { route: '/' })
  const card = await screen.findByRole('article', { name: 'lunch.drop.example.com' })
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  flow({ name: 'uploading', sent: 1, total: 4 }, { cancel, canCancel: true })
  rerender(tree())
  await userEvent.click(within(card).getByRole('button', { name: 'Actions for lunch' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Settings' }))
  const dialog = await screen.findByRole('dialog', { name: 'lunch.drop.example.com' })
  // Versions is the viewer panel's second tab.
  await userEvent.click(await within(dialog).findByRole('tab', { name: /Versions/ }))
  const versions = await vi.waitFor(() => {
    const v = dialog.querySelector('[data-section="versions"]')
    if (!(v instanceof HTMLElement)) throw new Error('Versions is not shown yet')
    return v
  })
  expect(within(versions).getByText(/uploading/i)).toBeInTheDocument()
  await userEvent.click(within(versions).getByRole('button', { name: 'Cancel upload' }))
  expect(cancel).toHaveBeenCalled()

  flow({ name: 'publishing' }, { cancel, canCancel: false })
  rerender(tree())
  expect(within(versions).getByText(/publishing/i)).toBeInTheDocument()
  expect(within(versions).queryByRole('button', { name: 'Cancel upload' })).not.toBeInTheDocument()
})

test('another drop\'s upload shows no row in this drop\'s Versions', async () => {
  stubFetch([drop('lunch'), drop('other')])
  flow({ name: 'idle' })
  const tree = () => (
    <DeployProvider instance={instance} me={me}>
      <Routes>
        <Route path="/" element={<PageRoute />} />
        <Route path="drops/:slug" element={<PageRoute />} />
      </Routes>
      <Probe offer={folder(['dist/index.html'])} forSlug="other" />
    </DeployProvider>
  )
  const { rerender } = renderApp(tree(), { route: '/' })
  const card = await screen.findByRole('article', { name: 'lunch.drop.example.com' })
  await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
  flow({ name: 'uploading', sent: 1, total: 4 }, { canCancel: true })
  rerender(tree())
  await userEvent.click(within(card).getByRole('button', { name: 'Actions for lunch' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Settings' }))
  const dialog = await screen.findByRole('dialog', { name: 'lunch.drop.example.com' })
  // Versions is the viewer panel's second tab.
  await userEvent.click(await within(dialog).findByRole('tab', { name: /Versions/ }))
  const versions = await vi.waitFor(() => {
    const v = dialog.querySelector('[data-section="versions"]')
    if (!(v instanceof HTMLElement)) throw new Error('Versions is not shown yet')
    return v
  })
  expect(within(versions).queryByText(/uploading/i)).not.toBeInTheDocument()
  expect(within(versions).queryByRole('button', { name: 'Cancel upload' })).not.toBeInTheDocument()
})

// The just-dropped ring fades five seconds after a live outcome. The provider's own toast must not
// cancel that timer: a toast is not a new outcome.
test('the just-dropped ring fades after five seconds even though the outcome showed a toast', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    stubFetch()
    flow({ name: 'uploading', sent: 1, total: 4 })
    const tree = () => (
      <DeployProvider instance={instance} me={me}>
        <Probe offer={folder(['index.html'])} forSlug="lunch" />
      </DeployProvider>
    )
    const { rerender } = renderApp(tree())
    await userEvent.click(screen.getByRole('button', { name: 'Offer' }))
    flow({ name: 'done', deploy: { ...liveDeploy, status: 'live', version: 6 }, drop: drop('lunch'), warnings: [] })
    rerender(tree())
    expect(screen.getByText(/state:\{"kind":"dropped"\}/)).toBeInTheDocument()
    await act(async () => {
      vi.advanceTimersByTime(5100)
    })
    expect(screen.queryByText(/state:\{"kind":"dropped"\}/)).not.toBeInTheDocument()
  } finally {
    vi.useRealTimers()
  }
})

/** Two folders, so a test can choose another while the dialog is open. */
function TwoFolders() {
  const d = useDeploy()
  return (
    <div>
      <button type="button" onClick={() => d.offer(folder(['lunch-site/index.html']), null)}>
        Offer lunch
      </button>
      <button type="button" onClick={() => d.offer(folder(['team-page/index.html']), null)}>
        Offer team
      </button>
    </div>
  )
}

// Choosing another folder while the dialog is open starts it afresh: the second folder's own
// address, not the first one's.
test('another folder offered while the dialog is open gets its own address', async () => {
  stubFetch()
  flow({ name: 'idle' })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <TwoFolders />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Offer lunch' }))
  const first = await screen.findByRole('dialog', { name: 'New drop' })
  expect(within(first).getByRole('textbox', { name: 'Address' })).toHaveValue('lunch-site')
  // Behind the modal, as the dialog's own Choose another folder is the real door; the offer is the same call.
  fireEvent.click(screen.getByRole('button', { name: 'Offer team', hidden: true }))
  const second = await screen.findByRole('dialog', { name: 'New drop' })
  await vi.waitFor(() => expect(within(second).getByRole('textbox', { name: 'Address' })).toHaveValue('team-page'))
})

test('a new version offered with a base carries it into the flow, and a later offer of that drop keeps it', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  function WithBase() {
    const d = useDeploy()
    return (
      <>
        <button type="button" onClick={() => d.offer(folder(['dist/index.html']), 'lunch', 'D3')}>With base</button>
        <button type="button" onClick={() => d.offer(folder(['dist/index.html']), 'lunch')}>Again</button>
      </>
    )
  }
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <WithBase />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'With base' }))
  await vi.waitFor(() => expect(start).toHaveBeenLastCalledWith(expect.objectContaining({ redeploySlug: 'lunch', base: 'D3' })))
  await userEvent.click(screen.getByRole('button', { name: 'Again' }))
  await vi.waitFor(() => expect(start).toHaveBeenCalledTimes(2))
  expect(start).toHaveBeenLastCalledWith(expect.objectContaining({ redeploySlug: 'lunch', base: 'D3' }))
})

test('a refused Publish from the toast shows who published since, and Publish anyway sends force once', async () => {
  const calls: string[] = []
  const refusal = { title: 'Live version moved on', status: 409, detail: 'v7 was published after this version was started; bring its changes in first',
    live: { deploy: 'D7', version: 7, by: 'B', at: new Date().toISOString() }, root: 'D5', changed: [{ path: 'data.js', change: 'modified' }], yours: ['index.html'] }
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://x')
    calls.push(`${init?.method ?? 'GET'} ${url.pathname}${url.search}`)
    if (url.pathname.endsWith('/publish') && url.search === '?force=true') return new Promise<Response>(() => {})
    if (url.pathname.endsWith('/publish')) return new Response(JSON.stringify(refusal), { status: 409, headers: { 'Content-Type': 'application/problem+json' } })
    if (url.pathname.startsWith('/api/v1/users/')) return new Response(JSON.stringify({ id: 'B', email: 'bob@example.com', name: 'Bob' }))
    return new Response(JSON.stringify({ items: [] }))
  }))
  flow({ name: 'done', deploy: { ...liveDeploy, id: 'D9', status: 'ready', version: 8 }, drop: drop('lunch'), warnings: [] })
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <p>page</p>
    </DeployProvider>,
  )
  const region = await screen.findByRole('region', { name: 'Notifications' })
  await vi.waitFor(() => expect(region).toHaveTextContent('Draft v8 of lunch'))
  await userEvent.click(within(region).getByRole('button', { name: 'Publish' }))
  const dialog = await screen.findByRole('dialog', { name: 'Something was published since' })
  const anyway = within(dialog).getByRole('button', { name: /Publish anyway/ })
  await userEvent.click(anyway)
  await vi.waitFor(() => expect(anyway).toBeDisabled())
  expect(calls.filter((c) => c === 'POST /api/v1/drops/lunch/deploys/D9/publish?force=true')).toHaveLength(1)
})

test('Try again sends the folder on the base it was started from, not one a refused offer named', async () => {
  stubFetch()
  const start = flow({ name: 'idle' })
  function Two() {
    const d = useDeploy()
    return (
      <>
        <button type="button" onClick={() => d.offer(folder(['dist/index.html']), 'lunch', 'D5')}>First</button>
        <button type="button" onClick={() => d.offer(folder(['dist/index.html', 'dist/b.css']), 'lunch', 'D6')}>Second</button>
        <button type="button" onClick={d.tryAgain}>Try again</button>
      </>
    )
  }
  const { rerender } = renderApp(
    <DeployProvider instance={instance} me={me}>
      <Two />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'First' }))
  await vi.waitFor(() => expect(start).toHaveBeenLastCalledWith(expect.objectContaining({ base: 'D5' })))
  flow({ name: 'uploading', sent: 0, total: 1 })
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Two />
    </DeployProvider>,
  )
  // Refused while the first one uploads. The page it came from showed D6 live by then.
  await userEvent.click(screen.getByRole('button', { name: 'Second' }))
  flow({ name: 'failed', message: 'The archive was refused.', drop: drop('lunch') })
  rerender(
    <DeployProvider instance={instance} me={me}>
      <Two />
    </DeployProvider>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
  const again = vi.mocked(useDeployFlow).mock.results.at(-1)?.value.start
  await vi.waitFor(() => expect(again).toHaveBeenCalledTimes(1))
  expect(again).toHaveBeenLastCalledWith(expect.objectContaining({ redeploySlug: 'lunch', base: 'D5' }))
})
