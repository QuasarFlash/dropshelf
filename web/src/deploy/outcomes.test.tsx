import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

// This file drives the dashboard through the real useDeployFlow, because what it covers belongs to
// the page and the hook together: what is on screen after each outcome, and the doors out of it.
// Only the two things jsdom cannot do are faked, the zip worker and the XMLHttpRequest upload;
// api() is the real one over a stubbed fetch, so the poll really goes through the client.
vi.mock('../lib/zip', () => ({ zipFiles: vi.fn() }))
vi.mock('../api/client', async (orig) => {
  const mod = await orig<typeof import('../api/client')>()
  return { ...mod, upload: vi.fn() }
})

import { ApiError, UploadUnresolved, upload } from '../api/client'
import type { Deploy, DeployAccepted } from '../api/types'
import { zipFiles } from '../lib/zip'
import Dashboard from '../pages/Dashboard'
import { DeployProvider } from './DeployProvider'
import { drop as mkDrop, instance, me } from '../test/fixtures'
import { renderApp } from '../test/render'

const drop = mkDrop('lunch', { currentDeploy: null })
const pending: Deploy = { id: 'dep_7', version: 1, status: 'pending', fileCount: 0, totalBytes: 0, source: 'web', createdAt: '' }
const accepted: DeployAccepted = { deploy: pending, drop, queries: [] }
const live: Deploy = { ...pending, status: 'live', fileCount: 1, totalBytes: 4, drop: mkDrop('lunch') }

/** poll is what the stubbed fetch answers for the deploy the upload was given. */
let poll: () => Promise<Response>
/** lookup answers GET /api/v1/drops/lunch, which is how an upload with no answer is settled. */
let lookup: () => Promise<Response>
/** listing answers the own listing, which the page shows. */
let listing: () => unknown[]

beforeEach(() => {
  poll = () => Promise.reject(new TypeError('Failed to fetch'))
  lookup = () => Promise.resolve(new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 }))
  listing = () => []
  vi.mocked(zipFiles).mockResolvedValue(new Blob(['zip'], { type: 'application/zip' }))
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://x')
      const path = url.pathname
      const json = (v: unknown) => Promise.resolve(new Response(JSON.stringify(v)))
      if (path === '/api/v1/me') return json(me)
      if (path === '/api/v1/instance') return json(instance)
      if (path === '/api/v1/drops' && !url.searchParams.get('shared')) return json({ items: listing() })
      if (path === '/api/v1/drops') return json({ items: [] })
      if (path === '/api/v1/me/bookmarks') return json({ items: [] })
      if (path.includes('/api/v1/slugs/')) return json({ available: true })
      if (path === `/api/v1/deploys/${pending.id}`) return poll()
      if (path === `/api/v1/drops/${drop.slug}`) return lookup()
      return Promise.resolve(new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 }))
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.resetAllMocks()
  localStorage.clear()
})

/** choose picks one file through the folder input and lands on the dialog. */
async function choose() {
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Dashboard page="mine" />
    </DeployProvider>,
  )
  await screen.findByRole('heading', { level: 1 })
  await userEvent.upload(screen.getByTestId('folder-input'), new File(['<h1>'], 'index.html'))
  return screen.findByRole('dialog', { name: 'New drop' })
}

/** named fills the name in, so the upload has something the lookup can ask about. */
async function named(dialog: HTMLElement, slug: string) {
  await userEvent.type(within(dialog).getByRole('textbox', { name: 'Address' }), slug)
  expect(await within(dialog).findByText('Available')).toBeInTheDocument()
}

const lost = () => new UploadUnresolved('The connection to the server was lost before its answer arrived.', false)

test('a live deploy shows progress on the placeholder, then the toast with Copy address and Open', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  poll = () => Promise.resolve(new Response(JSON.stringify(live)))
  const dialog = await choose()
  await named(dialog, 'lunch')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  const toast = await screen.findByRole('region', { name: 'Notifications' })
  await waitFor(() => expect(toast).toHaveTextContent('lunch is online'))
  expect(within(toast).getByRole('button', { name: 'Copy address' })).toBeInTheDocument()
  expect(within(toast).getByRole('button', { name: 'Open' })).toBeInTheDocument()
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

// The likeliest refusal is a name the server took, and it is answered by changing the name in the
// same dialog: the files stay, the sentence sits under the field, and the way on is to edit.
test('a refused name stays in the dialog with the server sentence under the field', async () => {
  vi.mocked(upload).mockRejectedValue(new ApiError({ type: 'about:blank', title: 'Slug taken', status: 409, detail: 'Another live drop uses this name.' }))
  const dialog = await choose()
  await named(dialog, 'lunch')
  await userEvent.type(within(dialog).getByRole('textbox', { name: /Version note/ }), 'First menu')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  const again = await screen.findByRole('dialog', { name: 'New drop' })
  expect(await within(again).findByRole('alert')).toHaveTextContent('Another live drop uses this name.')
  expect(within(again).getByRole('textbox', { name: 'Address' })).toHaveValue('lunch')
  expect(again).toHaveTextContent('1 file')
  expect(within(again).getByRole('textbox', { name: /Version note/ })).toHaveValue('First menu')

  // Another folder from there is a fresh dialog: its own address, and no refusal of the old name.
  const team = new File(['<h1>'], 'index.html')
  Object.defineProperty(team, 'webkitRelativePath', { value: 'team-page/index.html' })
  // The input sits behind the modal; the dialog's Choose another folder is what opens it.
  await userEvent.setup({ pointerEventsCheck: 0 }).upload(screen.getByTestId('folder-input'), team)
  const fresh = await screen.findByRole('dialog', { name: 'New drop' })
  await waitFor(() => expect(within(fresh).getByRole('textbox', { name: 'Address' })).toHaveValue('team-page'))
  expect(within(fresh).getByRole('textbox', { name: /Version note/ })).toHaveValue('')
  expect(within(fresh).queryByText('Another live drop uses this name.')).not.toBeInTheDocument()
})

test('an upload with no answer and no drop shows Not confirmed on the placeholder, and its card offers the safe doors', async () => {
  vi.mocked(upload).mockRejectedValue(lost())
  const dialog = await choose()
  await named(dialog, 'lunch')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  const card = await screen.findByRole('article', { name: /lunch, Not confirmed/ })
  await userEvent.click(within(card).getByRole('button', { name: 'Not confirmed' }))
  const outcome = await screen.findByRole('dialog', { name: 'Not confirmed' })
  const said = within(outcome).getByRole('alert')
  expect(said).toHaveTextContent('It is not known whether the upload arrived')
  expect(said).toHaveTextContent('No drop called lunch answered just now, which does not settle it either')
  expect(said).toHaveTextContent('Try again puts these files back in the form with lunch as the name')
  expect(within(outcome).getByRole('button', { name: /check again/i })).toBeInTheDocument()
  // Try again reopens the dialog with the same files and the name it asked for, which is the whole
  // of why a second attempt is safe.
  await userEvent.click(within(outcome).getByRole('button', { name: /try again/i }))
  const back = await screen.findByRole('dialog', { name: 'New drop' })
  expect(within(back).getByRole('textbox', { name: 'Address' })).toHaveValue('lunch')
  expect(back).toHaveTextContent('1 file')
  expect(upload).toHaveBeenCalledTimes(1)
})

test('an upload with no answer and a generated name points at the list and offers no retry', async () => {
  vi.mocked(upload).mockRejectedValue(lost())
  const dialog = await choose()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  const card = await screen.findByRole('article', { name: /Not confirmed/ })
  await userEvent.click(within(card).getByRole('button', { name: 'Not confirmed' }))
  const outcome = await screen.findByRole('dialog', { name: 'Not confirmed' })
  expect(within(outcome).getByRole('alert')).toHaveTextContent('This deploy asked for no name')
  expect(within(outcome).queryByRole('button', { name: /try again/i })).not.toBeInTheDocument()
  await userEvent.click(within(outcome).getByRole('button', { name: /start over/i }))
  await waitFor(() => expect(screen.queryByRole('article')).not.toBeInTheDocument())
})

test('a lost poll shows Still publishing and Check again resumes it', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  const dialog = await choose()
  await named(dialog, 'lunch')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  // Three retries with a growing pause, so this waits longer than the default second.
  const card = await screen.findByRole('article', { name: /lunch, Still publishing/ }, { timeout: 8000 })
  await userEvent.click(within(card).getByRole('button', { name: 'Still publishing' }))
  const outcome = await screen.findByRole('dialog', { name: 'Still publishing' })
  expect(within(outcome).getByRole('alert')).toHaveTextContent(pending.id)
  poll = () => Promise.resolve(new Response(JSON.stringify(live)))
  await userEvent.click(within(outcome).getByRole('button', { name: /check again/i }))
  await waitFor(() => expect(screen.getByRole('region', { name: 'Notifications' })).toHaveTextContent('lunch is online'))
  expect(upload).toHaveBeenCalledTimes(1)
}, 10000)

test('a failed deploy shows Upload failed and Details opens the reason', async () => {
  vi.mocked(upload).mockResolvedValue(accepted)
  poll = () => Promise.resolve(new Response(JSON.stringify({ ...pending, status: 'failed', error: 'The archive had no index.html.', drop })))
  listing = () => [drop]
  const dialog = await choose()
  await named(dialog, 'lunch')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  const toast = await screen.findByRole('region', { name: 'Notifications' })
  await waitFor(() => expect(toast).toHaveTextContent('The archive had no index.html.'))
  // The drop is in the listing, so its own card wears the badge rather than a placeholder.
  expect(await screen.findByRole('article', { name: 'lunch.drop.example.com' })).toHaveTextContent('Upload failed')
  await userEvent.click(within(toast).getByRole('button', { name: 'Details' }))
  const outcome = await screen.findByRole('dialog', { name: 'The upload failed' })
  expect(within(outcome).getByRole('alert')).toHaveTextContent('The archive had no index.html.')
})

