import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import { Route, Routes } from 'react-router'
import AdminDrops from './AdminDrops'
import type { AdminUser, Instance, Drop, User } from '../api/types'
import { renderApp } from '../test/render'

afterEach(() => vi.unstubAllGlobals())

const instance = {
  version: 't',
  baseURL: 'https://drop.example.com',
  types: ['site'],
  authProvider: 'oidc',
  baseDomain: 'drop.example.com',
  retention: { default: '7d', presets: ['7d'], maxCustom: '365d', allowForever: true },
  limits: { maxZipBytes: 1, maxFiles: 1, maxFileBytes: 1, maxTotalBytes: 1, maxDropsPerUser: 100, maxLiveBytesPerUser: 0 },
  tokens: { defaultTTL: '90d', maxTTL: '365d' },
  deploy: { keepHistory: 5, keepDrafts: 5 },
  visibility: { allowPrivate: true },
  social: { maxCommentBytes: 4096 },
  profiles: { maxAvatarBytes: 1, maxBioBytes: 1 },
  platform: { connectors: { enabled: false }, db: { enabled: false }, assets: { enabled: false } },
  mcp: { url: 'https://drop.example.com/mcp', oauth: true },
  features: ['connectors'],
} satisfies Instance
const me: User = { id: 'ADMIN', email: 'admin@example.com', name: 'Admin', admin: true, bio: '', avatarUrl: null }
const bob: AdminUser = {
  id: 'BOB',
  email: 'bob@example.com',
  name: 'Bob',
  admin: false,
  disabledAt: null,
  createdAt: '2026-01-01T00:00:00Z',
  lastLoginAt: '2026-09-01T00:00:00Z',
  stats: { drops: 1, liveBytes: 2048 },
}
const carol: AdminUser = { ...bob, id: 'CAROL', email: 'carol@example.com', name: 'Carol Berg', stats: { drops: 0, liveBytes: 0 } }
const soon = new Date(Date.now() + 3 * 86_400_000 + 3_600_000).toISOString()
const lunch: Drop = {
  name: null,
  description: null,
  slug: 'lunch',
  state: 'online', archiveRevision: 'original',
  type: 'site',
  url: 'https://lunch.drop.example.com',
  owner: { id: 'BOB', email: 'bob@example.com', name: 'Bob' },
  visibility: 'public', role: 'owner',
  social: { likes: 0, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 },
  retention: '7d',
  expiresAt: soon,
  currentDeploy: { id: 'D', version: 1, status: 'live', fileCount: 3, totalBytes: 2048, source: 'web', createdAt: '2026-09-20T00:00:00Z' },
  waitingVersion: null,
  createdAt: '2026-09-20T00:00:00Z',
  updatedAt: '2026-09-20T00:00:00Z',
}

const notes: Drop = { ...lunch, slug: 'notes', archiveRevision: 'second', url: 'https://notes.drop.example.com', visibility: 'restricted', retention: 'forever', expiresAt: null }

function server(opts: { deleteRefused?: boolean; refuseDeleteOnce?: string; refuseTransferOnce?: string; refuseRetentionOnce?: string; drops?: Drop[]; oldReplica?: boolean; replaceNotes?: boolean } = {}) {
  const lists: string[] = []
  const transfers: { url: string; body: unknown }[] = []
  const lifetimes: { slug: string; body: unknown }[] = []
  const deletes: string[] = []
  let drops = opts.drops ?? [lunch, notes]
  let refuseDelete = opts.refuseDeleteOnce
  let refuseTransfer = opts.refuseTransferOnce
  let refuseRetention = opts.refuseRetentionOnce
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input).replace(/^https?:\/\/[^/]+/, '')
      const method = init?.method ?? 'GET'
      if (url === '/api/v1/instance') return new Response(JSON.stringify(instance))
      if (url === '/api/v1/me') return new Response(JSON.stringify(me))
      if (url === '/api/v1/admin/users') return new Response(JSON.stringify({ items: [bob, carol] }))
      if (url.startsWith('/api/v1/admin/drops') && method === 'GET') {
        lists.push(url)
        if (opts.oldReplica && url.includes('state=archived')) return new Response(JSON.stringify({ items: [{ ...lunch, state: undefined, archiveRevision: undefined }] }))
        if (opts.replaceNotes && transfers.length) drops = drops.map((d) => d.slug === 'notes' ? { ...d, name: 'Replacement', archiveRevision: 'replacement' } : d)
        return new Response(JSON.stringify({ items: drops, stateCounts: { all: 21, online: 7, unpublished: 2, archived: 12 } }))
      }
      const tr = url.match(/^\/api\/v1\/admin\/drops\/([a-z]+)\/owner$/)
      if (tr && method === 'PUT') {
        const body = JSON.parse(init?.body as string) as { email: string; revision: string }
        transfers.push({ url, body })
        if (drops.find((d) => d.slug === tr[1])?.archiveRevision !== body.revision) return Response.json({ status: 409, detail: 'The drop changed.' }, { status: 409 })
        if (tr[1] === refuseTransfer) {
          refuseTransfer = undefined
          return new Response(JSON.stringify({ title: 'Deploy in progress', status: 409, detail: 'Wait for the current deploy to finish.' }), { status: 409 })
        }
        drops = drops.map((d) => (d.slug === tr[1] ? { ...d, archiveRevision: `moved-${d.archiveRevision}`, owner: { id: 'CAROL', email: body.email, name: 'Carol Berg' } } : d))
        return new Response(JSON.stringify(drops.find((d) => d.slug === tr[1])))
      }
      if (url === '/api/v1/drops/lunch/archive?revision=seen' && method === 'DELETE') {
        deletes.push('lunch')
        drops = drops.filter((d) => d.slug !== 'lunch')
        return new Response(null, { status: 204 })
      }
      const retention = url.match(/^\/api\/v1\/admin\/drops\/([a-z]+)\/retention$/)
      if (retention && method === 'PUT') {
        const slug = retention[1]
        const body = JSON.parse(init?.body as string) as { retention: string; revision: string }
        lifetimes.push({ slug, body })
        if (slug === refuseRetention || drops.find((d) => d.slug === slug)?.archiveRevision !== body.revision) {
          refuseRetention = undefined
          return Response.json({ status: 409, detail: 'Refresh and try again.' }, { status: 409 })
        }
        drops = drops.map((d) => (d.slug === slug ? { ...d, archiveRevision: 'updated', retention: body.retention, expiresAt: body.retention === 'forever' ? null : d.expiresAt } : d))
        return Response.json(drops.find((d) => d.slug === slug))
      }
      const one = url.match(/^\/api\/v1\/admin\/drops\/([a-z]+)\?revision=(?:original|second)$/)
      if (one && method === 'DELETE') {
        if (opts.deleteRefused || one[1] === refuseDelete) {
          refuseDelete = undefined
          return new Response(JSON.stringify({ title: 'Deploy in progress', status: 409, detail: 'Wait for the current deploy to finish.' }), { status: 409 })
        }
        deletes.push(one[1])
        drops = drops.filter((d) => d.slug !== one[1])
        return new Response(null, { status: 204 })
      }
      return new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 })
    }),
  )
  return { lists, transfers, lifetimes, deletes }
}

function render(route = '/admin/drops') {
  renderApp(
    <Routes>
      <Route path="/admin/drops" element={<AdminDrops />} />
    </Routes>,
    { route },
  )
}

const lunchRow = () => screen.findByRole('row', { name: /lunch/ })
// What an action did is a toast. While a window is open the page behind it, the toast's region with
// it, is hidden from assistive technology, so the region is looked up with hidden.
const toasted = (text: string | RegExp) => waitFor(() => expect(screen.getByRole('region', { name: 'Notifications', hidden: true })).toHaveTextContent(text))
async function openLunch() {
  await userEvent.click(within(await lunchRow()).getByRole('button', { name: 'lunch' }))
  return screen.findByRole('dialog', { name: 'lunch' })
}

test('lists every drop in the system\'s words and sends the filters in the configuration vocabulary', async () => {
  const { lists } = server()
  render()
  const row = await lunchRow()
  expect(within(row).getByText('Bob')).toBeInTheDocument()
  // The API's public is shown as Organization.
  expect(within(row).getByText('Organization')).toBeInTheDocument()
  expect(within(row).queryByText('Public')).not.toBeInTheDocument()
  expect(within(row).getByText('Kept for 7 days')).toBeInTheDocument()
  expect(within(row).getByText('2 kB')).toBeInTheDocument()
  expect(within(await screen.findByRole('row', { name: /notes/ })).getByText('Kept forever')).toBeInTheDocument()
  // The row holds facts and one way in: no action buttons.
  expect(within(row).queryByRole('button', { name: /Transfer|Delete/ })).not.toBeInTheDocument()
  expect(lists[0]).toBe('/api/v1/admin/drops')

  await userEvent.selectOptions(screen.getByLabelText('Goes offline'), 'Within 7 days')
  await waitFor(() => expect(lists.at(-1)).toBe('/api/v1/admin/drops?expiring=7d'))
  await userEvent.selectOptions(screen.getByLabelText('Size'), '100 MB or more')
  await waitFor(() => expect(lists.at(-1)).toBe('/api/v1/admin/drops?expiring=7d&larger=100MB'))

  // The owner is typed as an address and sent as the member's id, which is what the route filters by.
  await userEvent.type(screen.getByRole('combobox', { name: 'Owner' }), 'bob@example.com')
  await waitFor(() => expect(lists.at(-1)).toBe('/api/v1/admin/drops?expiring=7d&larger=100MB&owner=BOB'))
  expect(await screen.findByText(/owned by Bob/)).toBeInTheDocument()

  // An address nobody has is said so, and no listing is asked for in its place.
  const asked = lists.length
  await userEvent.clear(screen.getByRole('combobox', { name: 'Owner' }))
  await userEvent.type(screen.getByRole('combobox', { name: 'Owner' }), 'nobody@example.com')
  expect(await screen.findByText('No member has that address.')).toBeInTheDocument()
  expect(screen.queryByRole('row', { name: /lunch/ })).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Clear owner' }))

  // The search is folded to an icon until it is opened, as on the dashboard.
  await userEvent.click(screen.getByRole('button', { name: 'Search addresses' }))
  await userEvent.type(screen.getByRole('searchbox', { name: 'Search addresses' }), 'lun')
  await waitFor(() => expect(lists.at(-1)).toBe('/api/v1/admin/drops?expiring=7d&larger=100MB&q=lun'))
  expect(lists.slice(asked).some((u) => u.includes('owner='))).toBe(false)
})

test('an owner in the address fills in the Owner filter', async () => {
  const { lists } = server()
  render('/admin/drops?owner=bob%40example.com')
  await waitFor(() => expect(lists.at(-1)).toBe('/api/v1/admin/drops?owner=BOB'))
  expect(screen.getByRole('combobox', { name: 'Owner' })).toHaveValue('bob@example.com')
})

test('the drop overlay transfers to the address of the new owner, inside the window', async () => {
  const { transfers } = server()
  render()
  const overlay = await openLunch()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer…' }))
  const field = within(overlay).getByRole('combobox', { name: 'Email of the new owner' })
  expect(field).toHaveFocus()
  // "b" is in Bob's name and in Carol Berg's, but Bob owns the drop.
  await userEvent.type(field, 'b')
  const options = await within(overlay).findAllByRole('option')
  expect(options.map((o) => o.textContent)).toEqual(['Carol Bergcarol@example.com'])
  await userEvent.keyboard('{ArrowDown}{Enter}')
  expect(field).toHaveValue('carol@example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer' }))
  await waitFor(() => expect(transfers).toEqual([{ url: '/api/v1/admin/drops/lunch/owner', body: { email: 'carol@example.com', revision: 'original' } }]))
  await toasted('lunch now belongs to carol@example.com.')
  expect(within(overlay).getByRole('button', { name: 'Transfer…' })).toHaveFocus()
})

test('online availability saves only after a change, from the overlay', async () => {
  const { lifetimes } = server()
  render()
  const overlay = await openLunch()
  const save = within(overlay).getByRole('button', { name: 'Save' })
  expect(save).toBeDisabled()
  await userEvent.click(within(overlay).getByRole('radio', { name: 'Forever' }))
  await userEvent.click(save)
  await waitFor(() => expect(lifetimes).toEqual([{ slug: 'lunch', body: { retention: 'forever', revision: 'original' } }]))
  await toasted('lunch is now kept forever.')
})

test('delete asks in the foot, shows a refusal there, and Escape puts the question away', async () => {
  server({ deleteRefused: true })
  render()
  const overlay = await openLunch()
  expect(within(overlay).getByRole('link', { name: 'Open in the viewer' })).toHaveAttribute('href', '/drops/lunch')
  expect(within(overlay).getByRole('link', { name: 'Open website' })).toHaveAttribute('href', 'https://lunch.drop.example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Delete drop…' }))
  expect(within(overlay).getByText('Delete lunch?')).toBeInTheDocument()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Delete lunch' }))
  expect(await within(overlay).findByText('Wait for the current deploy to finish.')).toBeInTheDocument()
  within(overlay).getByRole('button', { name: 'Cancel' }).focus()
  await userEvent.keyboard('{Escape}')
  expect(within(overlay).queryByText('Delete lunch?')).not.toBeInTheDocument()
  expect(screen.getByRole('dialog', { name: 'lunch' })).toBeInTheDocument()
})

test('a deleted drop closes its overlay, says so, and gives the focus to the next row', async () => {
  const { deletes } = server()
  render()
  const overlay = await openLunch()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Delete drop…' }))
  await userEvent.click(within(overlay).getByRole('button', { name: 'Delete lunch' }))
  await waitFor(() => expect(deletes).toEqual(['lunch']))
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(await screen.findByText('lunch was deleted.')).toBeInTheDocument()
  await waitFor(() => expect(screen.getByRole('button', { name: 'notes' })).toHaveFocus())
})

test('selected drops are deleted after one question that names the count', async () => {
  const { deletes } = server()
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  expect(screen.getByRole('status', { name: 'Selection count' })).toHaveTextContent('2 drops selected')
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Delete…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Delete 2 drops' })
  expect(within(dialog).getByText('lunch.drop.example.com')).toBeInTheDocument()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Delete 2 drops' }))
  await waitFor(() => expect(deletes).toEqual(['lunch', 'notes']))
  expect(await screen.findByText('2 drops were deleted.')).toBeInTheDocument()
  expect(screen.queryByRole('region', { name: 'Selection' })).not.toBeInTheDocument()
})

test('selected drops go to one new owner, and their online availability changes together', async () => {
  const { transfers, lifetimes } = server()
  render()
  await userEvent.click(within(await lunchRow()).getByRole('checkbox', { name: 'Select lunch' }))
  await userEvent.click(within(await screen.findByRole('row', { name: /notes/ })).getByRole('checkbox', { name: 'Select notes' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Transfer…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Transfer 2 drops' })
  await userEvent.type(within(dialog).getByLabelText('Email of the new owner'), 'carol@example.com')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Transfer' }))
  await waitFor(() => expect(transfers.map((t) => t.url)).toEqual(['/api/v1/admin/drops/lunch/owner', '/api/v1/admin/drops/notes/owner']))
  expect(await screen.findByText('2 drops now belong to carol@example.com.')).toBeInTheDocument()

  // The new owner's drops have new revisions, so they must be selected again.
  expect(screen.queryByRole('region', { name: 'Selection' })).toBeNull()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Stays online…' }))
  const ret = await screen.findByRole('dialog', { name: 'Stays online for 2 drops' })
  await userEvent.click(within(ret).getByRole('radio', { name: '7 days' }))
  await userEvent.click(within(ret).getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(lifetimes).toEqual([{ slug: 'lunch', body: { retention: '7d', revision: 'moved-original' } }, { slug: 'notes', body: { retention: '7d', revision: 'moved-second' } }]))
  expect(await screen.findByText('2 drops now stay online for 7 days.')).toBeInTheDocument()
})

test('saving a partial batch again leaves the completed lifetimes alone', async () => {
  const { lifetimes } = server({ refuseRetentionOnce: 'notes' })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Stays online…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Stays online for 2 drops' })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
  const left = await screen.findByRole('dialog', { name: 'Stays online for 1 drop' })
  expect(within(left).getByRole('alert')).toHaveTextContent('Saved 1 of 2 drops.')
  await userEvent.click(within(left).getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(lifetimes.map((d) => d.slug)).toEqual(['lunch', 'notes', 'notes']))
})

test('a batch delete that stops partway asks again about the drops left, and asking again finishes', async () => {
  const { deletes } = server({ refuseDeleteOnce: 'notes' })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Delete…' }))
  await userEvent.click(within(await screen.findByRole('dialog', { name: 'Delete 2 drops' })).getByRole('button', { name: 'Delete 2 drops' }))
  // lunch is gone, so the question is about notes alone, and the sentence counts the two that were sent.
  const left = await screen.findByRole('dialog', { name: 'Delete 1 drop' })
  expect(within(left).getByRole('alert')).toHaveTextContent('Deleted 1 of 2 drops. It stopped at notes: Wait for the current deploy to finish.')
  expect(within(left).queryByText('lunch.drop.example.com')).not.toBeInTheDocument()
  await userEvent.click(within(left).getByRole('button', { name: 'Delete 1 drop' }))
  await waitFor(() => expect(deletes).toEqual(['lunch', 'notes']))
  expect(await screen.findByText('notes was deleted.')).toBeInTheDocument()
})

test('a stopped batch transfer retries only the drops left, skipping those the new owner already had', async () => {
  const plans: Drop = { ...lunch, slug: 'plans', url: 'https://plans.drop.example.com', owner: { id: 'CAROL', email: 'carol@example.com', name: 'Carol Berg' } }
  const { transfers } = server({ drops: [plans, lunch, notes], refuseTransferOnce: 'notes' })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Transfer…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Transfer 3 drops' })
  await userEvent.type(within(dialog).getByLabelText('Email of the new owner'), 'carol@example.com')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Transfer' }))
  expect(await within(dialog).findByRole('alert')).toHaveTextContent('Moved 1 of 2 drops. It stopped at notes: Wait for the current deploy to finish.')
  expect(transfers.map((t) => t.url)).toEqual(['/api/v1/admin/drops/lunch/owner', '/api/v1/admin/drops/notes/owner'])
  const left = await screen.findByRole('dialog', { name: 'Transfer 1 drop' })
  expect(within(left).getByRole('listitem')).toHaveTextContent('notes.drop.example.com')
  await userEvent.click(within(left).getByRole('button', { name: 'Transfer' }))
  expect(await screen.findByText('notes now belongs to carol@example.com.')).toBeInTheDocument()
  expect(transfers.slice(2)).toEqual([{ url: '/api/v1/admin/drops/notes/owner', body: { email: 'carol@example.com', revision: 'second' } }])
})

test('an owner still being looked up is a new scope, so the selection does not come back with the rows', async () => {
  server()
  render()
  await userEvent.click(within(await lunchRow()).getByRole('checkbox', { name: 'Select lunch' }))
  expect(screen.getByRole('status', { name: 'Selection count' })).toHaveTextContent('1 drop selected')
  await userEvent.type(screen.getByRole('combobox', { name: 'Owner' }), 'nobody@example.com')
  expect(await screen.findByText('No member has that address.')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Clear owner' }))
  expect(within(await lunchRow()).getByRole('checkbox', { name: 'Select lunch' })).not.toBeChecked()
  expect(screen.queryByRole('region', { name: 'Selection' })).not.toBeInTheDocument()
})

// The name leads the row and the address follows it, its suffix only on hover or focus; a drop with no
// name leads with its address.
test('a row shows the name, then the address with its suffix kept for hover', async () => {
  server({ drops: [{ ...lunch, name: 'Lunch vote' }] })
  render()
  const row = await lunchRow()
  const button = within(row).getByRole('button', { name: 'lunch' })
  expect(button).toHaveTextContent(/^Lunch vote$/)
  const address = button.nextElementSibling as HTMLElement
  expect(address).toHaveTextContent('lunch.drop.example.com')
  expect(address.querySelector('span')).toHaveClass('hidden', 'group-hover/drow:inline')
})

const archived: Drop = {
  ...lunch, state: 'archived', archiveRevision: 'seen', currentDeploy: null,
  archivedDeploy: lunch.currentDeploy!, archivedAt: lunch.createdAt, archivedBytes: 4096, expiresAt: null,
}

test('state counts come from the entire result and archived clears the expiry filter', async () => {
  const { lists } = server({ drops: [archived, notes] })
  render()
  const row = await lunchRow()
  expect(within(row).getByText('Archived', { exact: true })).toBeVisible()
  expect(within(row).getByText('4.1 kB')).toBeVisible()
  const expiry = screen.getByRole('combobox', { name: 'Goes offline' })
  await userEvent.selectOptions(expiry, '7d')
  await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Size' }), '10MB')
  const filters = screen.getByRole('group', { name: 'Filter by state' })
  await userEvent.click(within(filters).getByRole('button', { name: /Archived 12/ }))
  await waitFor(() => expect(lists.at(-1)).toContain('state=archived'))
  expect(lists.at(-1)).toContain('larger=10MB')
  expect(lists.at(-1)).not.toContain('expiring')
  expect(expiry).toBeDisabled()
  expect(expiry).toHaveValue('')
})

test('an archive offers restoration, its deadline and deletion without live actions', async () => {
  server({ drops: [archived] })
  render()
  const overlay = await openLunch()
  expect(within(overlay).queryByText('Open website')).toBeNull()
  expect(within(overlay).queryByText('Open in the viewer')).toBeNull()
  expect(within(overlay).getByText('Automatic deletion')).toBeVisible()
  expect(within(overlay).getByText('Off')).toBeVisible()
  expect(within(overlay).queryByRole('button', { name: 'Save' })).toBeNull()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Restore…' }))
  expect(await screen.findByRole('dialog', { name: 'Restore lunch?' })).toHaveTextContent('Version 1')
})

test('a mixed selection allows transfer and delete but no online lifetime', async () => {
  const { deletes } = server({ drops: [archived, notes] })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  expect(screen.queryByRole('button', { name: 'Stays online…' })).toBeNull()
  expect(screen.getByRole('button', { name: 'Transfer…' })).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete 2 drops' }))
  await waitFor(() => expect(deletes).toEqual(['lunch', 'notes']))
})

test('an older listing without revisions cannot trigger retention writes', async () => {
  const { lifetimes } = server({ drops: [{ ...lunch, archiveRevision: undefined }] })
  render()
  const overlay = await openLunch()
  await userEvent.click(within(overlay).getByRole('radio', { name: 'Forever' }))
  await userEvent.click(within(overlay).getByRole('button', { name: 'Save' }))
  expect(await within(overlay).findByRole('alert')).toHaveTextContent('Refresh the page')
  await userEvent.keyboard('{Escape}')
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Stays online…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Stays online for 1 drop' })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
  expect(await within(dialog).findByRole('alert')).toHaveTextContent('Refresh the page')
  expect(lifetimes).toEqual([])
})

test('an older server cannot put active drops into the Archived filter', async () => {
  server({ oldReplica: true })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('button', { name: /Archived 12/ }))
  expect(await screen.findByRole('alert')).toHaveTextContent('This server could not filter drops by state.')
  expect(screen.queryByRole('checkbox', { name: 'Select lunch' })).toBeNull()
})

test('a refresh drops a reused address from the selection', async () => {
  server({ replaceNotes: true })
  render()
  await lunchRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select notes' }))
  const overlay = await openLunch()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer…' }))
  await userEvent.type(within(overlay).getByRole('combobox'), 'carol@example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer' }))
  await screen.findByText('Replacement')
  await userEvent.keyboard('{Escape}')
  expect(await screen.findByRole('checkbox', { name: 'Select notes' })).not.toBeChecked()
})
