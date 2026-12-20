import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import { DeployContext, useDeploy, type DeployApi } from '../hooks/useDeploy'
import { drop, instance, liveDeploy, me, theirs } from '../test/fixtures'
import { renderApp } from '../test/render'
import Dashboard from './Dashboard'
import DropMenu from '../components/drops/DropMenu'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

const active = drop('museum', { archiveRevision: 'before', archiveMaxAgeDays: 30 })
const archived = drop('museum', {
  state: 'archived', archivedAt: '2026-12-20T09:00:00Z', archiveExpiresAt: '2027-01-19T09:00:00Z',
  archiveRevision: 'after', archivedBytes: 1234, archivedDeploy: active.currentDeploy!, currentDeploy: null, expiresAt: null,
})

function serve(items = [archived]) {
  let moved = false
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://x')
    if (url.pathname === '/api/v1/me') return Response.json(me)
    if (url.pathname === '/api/v1/instance') return Response.json(instance)
    if (init?.method === 'DELETE') return new Response(null, { status: 204 })
    if (url.pathname.endsWith('/archive')) { moved = true; return Response.json(archived) }
    if (url.pathname.endsWith('/restore')) return Response.json(active)
    return Response.json({ items: url.searchParams.get('state') === 'archived' ? items : moved ? [] : [active] })
  })
  vi.stubGlobal('fetch', fetcher)
  return fetcher
}

test('the owner confirms the time limit and sends the revision they saw', async () => {
  const fetcher = serve()
  renderApp(<Dashboard page="mine" />)
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for museum' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Archive…' }))
  const dialog = await screen.findByRole('dialog')
  expect(dialog).toHaveTextContent('30 days')
  expect(dialog).toHaveTextContent(/reserved/)
  await userEvent.click(within(dialog).getByRole('button', { name: 'Archive' }))
  await waitFor(() => expect(fetcher).toHaveBeenCalledWith('/api/v1/drops/museum/archive', expect.objectContaining({ method: 'POST', body: '{"revision":"before"}' })))
})

test('an editor has no archive action', async () => {
  renderApp(<DropMenu drop={theirs('museum', { role: 'editor' })} me={me} onOpen={() => {}} />)
  await userEvent.click(screen.getByRole('button', { name: 'Actions for museum' }))
  expect(await screen.findByRole('menuitem', { name: 'Settings' })).toBeVisible()
  expect(screen.queryByText('Archive…')).toBeNull()
})

test('the archive uses two unlabelled icons with accessible names, no menu, and checks the address', async () => {
  const fetcher = serve()
  renderApp(<Dashboard page="archived" />)
  const card = await screen.findByRole('article')
  const restore = within(card).getByRole('button', { name: 'Restore museum' })
  expect(restore.textContent).toBe('')
  expect(within(card).queryByRole('button', { name: /Actions/ })).toBeNull()
  restore.focus()
  await userEvent.keyboard('{Enter}')
  expect(await screen.findByRole('dialog')).toHaveTextContent('30 days')
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(restore).toHaveFocus())
  await userEvent.click(within(card).getByRole('button', { name: 'Delete museum forever' }))
  const del = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete forever' })
  await userEvent.type(screen.getByRole('textbox'), 'Museum')
  expect(del).toBeDisabled()
  await userEvent.clear(screen.getByRole('textbox'))
  await userEvent.type(screen.getByRole('textbox'), 'museum')
  await userEvent.click(del)
  await waitFor(() => expect(fetcher).toHaveBeenCalledWith('/api/v1/drops/museum/archive?revision=after', expect.objectContaining({ method: 'DELETE' })))
})

test('list view restores a draft without publishing it', async () => {
  const fetcher = serve([{ ...archived, archivedDeploy: undefined }])
  renderApp(<Dashboard page="archived" />)
  await screen.findByRole('article')
  await userEvent.click(screen.getByRole('button', { name: 'List' }))
  const list = await screen.findByRole('table', { name: 'Archived drops' })
  await userEvent.click(within(list).getByRole('button', { name: 'Restore museum' }))
  const dialog = await screen.findByRole('dialog')
  expect(dialog).toHaveTextContent('unpublished draft')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Restore' }))
  await waitFor(() => expect(fetcher).toHaveBeenCalledWith('/api/v1/drops/museum/restore', expect.objectContaining({ method: 'POST', body: '{"revision":"after"}' })))
})

test('background updates cannot replace the drop in an open confirmation', async () => {
  const fetcher = serve()
  const menu = (revision: string) => <DropMenu drop={{ ...active, archiveRevision: revision }} me={me} onOpen={() => {}} />
  const { rerender } = renderApp(menu('original'))
  await userEvent.click(screen.getByRole('button', { name: 'Actions for museum' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Archive…' }))
  const modal = await screen.findByRole('dialog')
  rerender(menu('replacement'))
  await userEvent.click(within(modal).getByRole('button', { name: 'Archive' }))
  await waitFor(() => expect(fetcher).toHaveBeenCalledWith('/api/v1/drops/museum/archive', expect.objectContaining({ body: '{"revision":"original"}' })))
})

test('an archived drop leaves the bulk selection', async () => {
  serve()
  localStorage.setItem('od.view', '"list"')
  renderApp(<Dashboard page="mine" />)
  await userEvent.click(await screen.findByRole('checkbox', { name: 'Select museum' }))
  await userEvent.click(screen.getByRole('button', { name: 'Actions for museum' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Archive…' }))
  await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Archive' }))
  await waitFor(() => expect(screen.queryByRole('checkbox', { name: 'Select museum' })).toBeNull())
  expect(screen.queryByRole('region', { name: 'Selection' })).toBeNull()
})

function DashboardWithDraft({ page }: { page: 'mine' | 'home' }) {
  const draft = { ...liveDeploy, id: 'D2', status: 'ready' as const, version: 5 }
  const deploy: DeployApi = {
    ...useDeploy(),
    current: { slug: active.slug, forSlug: active.slug, folder: active.slug },
    phase: { name: 'done', deploy: draft, drop: active, warnings: [] },
    stateOf: (slug) => slug === active.slug ? { kind: 'waiting', version: draft.version } : undefined,
  }
  return <DeployContext.Provider value={deploy}><Dashboard page={page} /></DeployContext.Provider>
}

test.each(['mine', 'home'] as const)('archiving a finished draft on %s leaves no upload placeholder', async (page) => {
  serve()
  renderApp(<DashboardWithDraft page={page} />)
  expect(await screen.findByText('Draft v5')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Actions for museum' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Archive…' }))
  await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Archive' }))
  expect(await screen.findByRole('heading', { name: 'Put your first drop online' })).toBeVisible()
  expect(screen.queryByText('On its way')).toBeNull()
  expect(screen.queryByText('Draft v5')).toBeNull()
})
