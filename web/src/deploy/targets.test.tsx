import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

vi.mock('../hooks/useDeployFlow', () => ({ useDeployFlow: vi.fn() }))
vi.mock('../lib/collect', async (orig) => {
  const mod = await orig<typeof import('../lib/collect')>()
  return { ...mod, collectFromDataTransfer: vi.fn(async () => ({ kind: 'files', files: [{ path: 'dist/index.html', file: new File(['x'], 'index.html') }], totalBytes: 1, hasIndex: true })) }
})

import { useDeployFlow, type Phase } from '../hooks/useDeployFlow'
import Dashboard from '../pages/Dashboard'
import { DeployProvider } from './DeployProvider'
import { drop, instance, me, theirs } from '../test/fixtures'
import { renderApp } from '../test/render'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

function flow(phase: Phase) {
  const start = vi.fn(async () => {})
  vi.mocked(useDeployFlow).mockReturnValue({ phase, start, recheck: vi.fn(async () => {}), resume: vi.fn(async () => {}), cancel: vi.fn(), reset: vi.fn(), canCancel: false })
  return start
}

function serve() {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://x')
      const json = (v: unknown) => new Response(JSON.stringify(v))
      if (url.pathname === '/api/v1/me') return json(me)
      if (url.pathname === '/api/v1/instance') return json(instance)
      if (url.pathname === '/api/v1/drops' && !url.searchParams.get('shared')) return json({ items: [drop('lunch'), theirs('report')] })
      if (url.pathname === '/api/v1/drops') return json({ items: [] })
      if (url.pathname === '/api/v1/me/bookmarks') return json({ items: [] })
      return json({ title: 'Not found', status: 404 })
    }),
  )
}

const files = { types: ['Files'], items: [], files: [] }

async function mount(view: 'grid' | 'list' = 'grid') {
  if (view === 'list') localStorage.setItem('od.view', '"list"')
  renderApp(
    <DeployProvider instance={instance} me={me}>
      <Dashboard page="mine" />
    </DeployProvider>,
  )
  await screen.findByRole('heading', { level: 1 })
  return view === 'grid' ? screen.findByRole('article', { name: 'lunch.drop.example.com' }) : screen.findByRole('row', { name: 'lunch.drop.example.com' })
}

test('while a folder is dragged my cards are targets and the one under the pointer says so, never a colleague', async () => {
  serve()
  flow({ name: 'idle' })
  const mine = await mount()
  const theirsCard = screen.getByRole('article', { name: 'report.drop.example.com' })
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  expect(mine).toHaveAttribute('data-drag', 'possible')
  expect(theirsCard).not.toHaveAttribute('data-drag')
  fireEvent.dragEnter(mine, { dataTransfer: files })
  expect(mine).toHaveAttribute('data-drag', 'over')
  expect(mine).toHaveTextContent('Drop for a new version of lunch')
  fireEvent.dragEnter(theirsCard, { dataTransfer: files })
  expect(theirsCard).not.toHaveAttribute('data-drag')
})

test('dropping on my card starts a new version without the dialog', async () => {
  serve()
  const start = flow({ name: 'idle' })
  const mine = await mount()
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  fireEvent.drop(mine, { dataTransfer: files })
  await waitFor(() => expect(start).toHaveBeenCalledWith(expect.objectContaining({ redeploySlug: 'lunch', publish: false })))
  expect(screen.queryByRole('dialog', { name: 'New drop' })).not.toBeInTheDocument()
})

test('dropping on my row in the list does the same', async () => {
  serve()
  const start = flow({ name: 'idle' })
  const row = await mount('list')
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  fireEvent.dragEnter(row, { dataTransfer: files })
  expect(row).toHaveAttribute('data-drag', 'over')
  fireEvent.drop(row, { dataTransfer: files })
  await waitFor(() => expect(start).toHaveBeenCalledWith(expect.objectContaining({ redeploySlug: 'lunch', publish: false })))
})

test('V on a focused card of mine opens New version, and N opens New drop', async () => {
  serve()
  flow({ name: 'idle' })
  const mine = await mount()
  const folderInput = screen.getByTestId('folder-input') as HTMLInputElement
  const click = vi.spyOn(folderInput, 'click').mockImplementation(() => {})
  within(mine).getByRole('link', { name: 'lunch.drop.example.com' }).focus()
  await userEvent.keyboard('v')
  const dialog = await screen.findByRole('dialog', { name: 'New version of lunch' })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Choose a folder' }))
  expect(click).toHaveBeenCalledTimes(1)
  await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  const theirsCard = screen.getByRole('article', { name: 'report.drop.example.com' })
  within(theirsCard).getByRole('link', { name: 'report.drop.example.com' }).focus()
  await userEvent.keyboard('v')
  expect(click).toHaveBeenCalledTimes(1)
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  // N opens New drop with no folder yet: the dialog asks for one in place, so the picker waits.
  document.body.focus()
  await userEvent.keyboard('n')
  expect(click).toHaveBeenCalledTimes(1)
  expect(await screen.findByRole('dialog', { name: 'New drop' })).toBeInTheDocument()
})
