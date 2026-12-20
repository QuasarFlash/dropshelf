import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import { Route, Routes } from 'react-router'
import AdminUsers from './AdminUsers'
import type { AdminUser, Instance, User } from '../api/types'
import { renderApp } from '../test/render'

afterEach(() => vi.unstubAllGlobals())

const instance = {
  version: 't',
  baseURL: 'https://drop.example.com',
  types: ['site'],
  authProvider: 'oidc',
  baseDomain: 'drop.example.com',
  retention: { default: '7d', presets: ['7d'], maxCustom: '365d', allowForever: true },
  limits: { maxZipBytes: 1, maxFiles: 1, maxFileBytes: 1, maxTotalBytes: 1, maxDropsPerUser: 100, maxLiveBytesPerUser: 5 * 2 ** 30 },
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
  stats: { drops: 3, liveBytes: 1536 },
}
const carol: AdminUser = { ...bob, id: 'CAROL', email: 'carol@example.com', name: 'Carol', stats: { drops: 0, liveBytes: 0 } }
// The signed-in admin is in the listing, as they are on a real instance, so the check that their own
// overlay offers no Disable has a row to fail on.
const self: AdminUser = { ...bob, id: 'ADMIN', email: 'admin@example.com', name: 'Admin', admin: true, stats: { drops: 0, liveBytes: 0 } }

function server(caller: User = me, opts: { transferFailsAfter?: number; refuse?: string; users?: AdminUser[] } = {}) {
  const patches: { id: string; body: unknown }[] = []
  const transfers: { url: string; body: unknown }[] = []
  const calls: string[] = []
  let users = opts.users ?? [self, bob, carol]
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input).replace(/^https?:\/\/[^/]+/, '')
      const method = init?.method ?? 'GET'
      calls.push(`${method} ${url}`)
      if (url === '/api/v1/instance') return new Response(JSON.stringify(instance))
      if (url === '/api/v1/me') return new Response(JSON.stringify(caller))
      if (url === '/api/v1/admin/users' && method === 'GET') return new Response(JSON.stringify({ items: users }))
      const patch = url.match(/^\/api\/v1\/admin\/users\/([A-Z]+)$/)
      if (patch && method === 'PATCH') {
        const id = patch[1]
        if (id === opts.refuse) return new Response(JSON.stringify({ title: 'Conflict', status: 409, detail: 'This is the last enabled admin.' }), { status: 409 })
        const body = JSON.parse(init?.body as string) as { disabled: boolean }
        patches.push({ id, body })
        users = users.map((u) => (u.id === id ? { ...u, disabledAt: body.disabled ? '2026-09-25T00:00:00Z' : null } : u))
        return new Response(JSON.stringify(users.find((u) => u.id === id)))
      }
      const tr = url.match(/^\/api\/v1\/admin\/users\/([A-Z]+)\/transfer$/)
      if (tr && method === 'POST') {
        transfers.push({ url, body: JSON.parse(init?.body as string) })
        // As the route does: one drop at a time, and a failure partway answers with the error after
        // the drops before it have already moved.
        const n = opts.transferFailsAfter
        if (n !== undefined) {
          users = [self, { ...bob, stats: { drops: 3 - n, liveBytes: 512 } }, { ...carol, stats: { drops: n, liveBytes: 1024 } }]
          return new Response(JSON.stringify({ title: 'Service unavailable', status: 503, detail: 'The store could not be reached.' }), { status: 503 })
        }
        const from = users.find((u) => u.id === tr[1])
        users = users.map((u) => (u.id === tr[1] ? { ...u, stats: { drops: 0, liveBytes: 0 } } : u))
        return new Response(JSON.stringify({ moved: Array.from({ length: from?.stats.drops ?? 0 }, (_, i) => `d${i}`) }))
      }
      return new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 })
    }),
  )
  return { patches, transfers, calls }
}

function render() {
  renderApp(
    <Routes>
      <Route path="/admin/users" element={<AdminUsers />} />
      <Route path="/admin/drops" element={<p>Drops of {new URLSearchParams(window.location.search).get('owner')}</p>} />
    </Routes>,
    { route: '/admin/users' },
  )
}

const bobRow = () => screen.findByRole('row', { name: /bob@example.com/ })
// What an action did is a toast. While a window is open the page behind it, the toast's region with
// it, is hidden from assistive technology, so the region is looked up with hidden.
const toasted = (text: string | RegExp) => waitFor(() => expect(screen.getByRole('region', { name: 'Notifications', hidden: true })).toHaveTextContent(text))

async function openBob() {
  await userEvent.click(within(await bobRow()).getByRole('button', { name: 'Bob' }))
  return screen.findByRole('dialog', { name: 'Bob' })
}

test('lists members with what they hold, and the counts on Show rather than on a line of their own', async () => {
  server()
  render()
  const row = await bobRow()
  expect(within(row).getByText('3')).toBeInTheDocument()
  // Decimal, as every other size on the dashboard is, and never "0 B" for an empty account.
  expect(within(row).getByText('1.5 kB')).toBeInTheDocument()
  // An active member's state is the usual case and shows nothing; only Disabled is said.
  expect(within(row).queryByText('Disabled')).not.toBeInTheDocument()
  expect(within(row).getByText('Member')).toBeInTheDocument()
  expect(within(await screen.findByRole('row', { name: /carol@example.com/ })).getByText('0 MB')).toBeInTheDocument()
  const own = await screen.findByRole('row', { name: /admin@example.com/ })
  expect(within(own).getByText('You')).toBeInTheDocument()
  expect(within(own).getAllByText('Admin')).toHaveLength(2)
  // The rows hold facts and one way in: no action buttons.
  expect(within(row).queryByRole('button', { name: /Disable|Transfer/ })).not.toBeInTheDocument()
  const show = screen.getByRole('group', { name: 'Show' })
  expect(within(show).getAllByRole('button').map((b) => b.textContent)).toEqual(['Everyone 3', 'Admins 1', 'Disabled 0'])
  expect(within(show).getByRole('button', { name: /Everyone/ })).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByRole('status', { name: 'Members shown' })).toHaveTextContent('')
  expect(screen.queryByText(/3 members/)).not.toBeInTheDocument()
})

test('Show and search narrow the members in the browser', async () => {
  const { calls } = server()
  render()
  await bobRow()
  const reads = calls.length
  // The search is folded to an icon until it is opened, as on the dashboard.
  await userEvent.click(screen.getByRole('button', { name: 'Search members' }))
  await userEvent.type(screen.getByRole('searchbox', { name: 'Search members' }), 'car')
  expect(screen.queryByRole('row', { name: /bob@example.com/ })).not.toBeInTheDocument()
  expect(screen.getByRole('status', { name: 'Members shown' })).toHaveTextContent('1 member matches "car"')
  await userEvent.clear(screen.getByRole('searchbox', { name: 'Search members' }))
  await userEvent.type(screen.getByRole('searchbox', { name: 'Search members' }), 'zzz')
  expect(screen.getByText('No members match "zzz"')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Clear search' }))
  await userEvent.click(within(screen.getByRole('group', { name: 'Show' })).getByRole('button', { name: /Admins/ }))
  expect(screen.getByRole('row', { name: /admin@example.com/ })).toBeInTheDocument()
  expect(screen.queryByRole('row', { name: /bob@example.com/ })).not.toBeInTheDocument()
  expect(calls.length).toBe(reads)
})

test('the member overlay disables after asking in its foot, and re-enables without asking', async () => {
  const { patches } = server()
  render()
  const overlay = await openBob()
  expect(within(overlay).getByText('First sign-in')).toBeInTheDocument()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Disable…' }))
  expect(within(overlay).getByText('Disable bob@example.com?')).toBeInTheDocument()
  expect(within(overlay).getByText(/re-enable them from Admin/)).toBeInTheDocument()
  expect(within(overlay).getByRole('button', { name: 'Cancel' })).toHaveFocus()
  // Escape puts the question away before it closes the window.
  await userEvent.keyboard('{Escape}')
  expect(within(overlay).queryByText('Disable bob@example.com?')).not.toBeInTheDocument()
  expect(within(overlay).getByRole('button', { name: 'Disable…' })).toHaveFocus()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Disable…' }))
  await userEvent.click(within(overlay).getByRole('button', { name: 'Disable bob@example.com' }))
  await waitFor(() => expect(patches[0]).toEqual({ id: 'BOB', body: { disabled: true } }))
  await toasted(/bob@example.com is disabled\. Their drops stay up/)
  expect(within(overlay).getByText(/Disabled since/)).toBeInTheDocument()

  // Re-enabling needs no confirmation: it takes nothing away from anyone.
  await userEvent.click(within(overlay).getByRole('button', { name: 'Enable' }))
  await waitFor(() => expect(patches[1]).toEqual({ id: 'BOB', body: { disabled: false } }))
  await toasted('bob@example.com is enabled again.')
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(within(await bobRow()).queryByText('Disabled')).not.toBeInTheDocument()
  expect(within(await bobRow()).getByRole('button', { name: 'Bob' })).toHaveFocus()
})

test('your own overlay says why it offers no Disable, and roles are explained rather than changed', async () => {
  server()
  render()
  await userEvent.click(within(await screen.findByRole('row', { name: /admin@example.com/ })).getByRole('button', { name: 'Admin' }))
  const overlay = await screen.findByRole('dialog', { name: /Admin/ })
  expect(within(overlay).getByText("You can't disable yourself. Ask another admin.")).toBeInTheDocument()
  expect(within(overlay).queryByRole('button', { name: 'Disable…' })).not.toBeInTheDocument()
  const how = within(overlay).getByRole('button', { name: 'How roles are set' })
  expect(how).toHaveAttribute('aria-expanded', 'false')
  await userEvent.click(how)
  expect(how).toHaveAttribute('aria-expanded', 'true')
  expect(within(overlay).getByText(/remove admin@example.com from auth.admins.emails/)).toBeInTheDocument()
  expect(within(overlay).queryByRole('combobox', { name: /role/i })).not.toBeInTheDocument()
})

test('transfer all, inside the overlay, resolves the address to a member and moves everything to them', async () => {
  const { transfers } = server()
  render()
  const overlay = await openBob()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all drops…' }))
  const field = within(overlay).getByLabelText('Email of the new owner')
  expect(field).toHaveFocus()

  // An address nobody has is refused here, before anything is sent.
  await userEvent.type(field, 'nobody@example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all' }))
  expect(await within(overlay).findByText('No member has that address.')).toBeInTheDocument()
  expect(transfers).toHaveLength(0)

  await userEvent.clear(field)
  await userEvent.type(field, 'Carol@Example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all' }))
  await waitFor(() => expect(transfers).toEqual([{ url: '/api/v1/admin/users/BOB/transfer', body: { to: 'CAROL' } }]))
  await toasted('Moved 3 drops from bob@example.com to carol@example.com.')
  expect(await within(overlay).findByText('They own no drops.')).toBeInTheDocument()
})

test('a transfer that fails partway says how many are left, and the listing behind it is right', async () => {
  server(me, { transferFailsAfter: 2 })
  render()
  const overlay = await openBob()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all drops…' }))
  await userEvent.type(within(overlay).getByLabelText('Email of the new owner'), 'carol@example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all' }))
  expect(await within(overlay).findByText('The store could not be reached. 1 drop is still with bob@example.com. Transfer again to finish.')).toBeInTheDocument()

  await userEvent.click(within(overlay).getByRole('button', { name: 'Close' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(within(await bobRow()).getByText('1')).toBeInTheDocument()
  expect(within(await bobRow()).getByText('512 B')).toBeInTheDocument()
  const carolRow = await screen.findByRole('row', { name: /carol@example.com/ })
  expect(within(carolRow).getByText('2')).toBeInTheDocument()
})

test("the member's own address is refused with its own sentence, not as an unknown one", async () => {
  const { transfers } = server()
  render()
  const overlay = await openBob()
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all drops…' }))
  await userEvent.type(within(overlay).getByLabelText('Email of the new owner'), 'bob@example.com')
  await userEvent.click(within(overlay).getByRole('button', { name: 'Transfer all' }))
  expect(await within(overlay).findByText('bob@example.com is the member whose drops move. Pick someone else.')).toBeInTheDocument()
  expect(within(overlay).queryByText('No member has that address.')).not.toBeInTheDocument()
  expect(transfers).toHaveLength(0)
})

test('See their drops opens Drops filtered to the member', async () => {
  server()
  render()
  const overlay = await openBob()
  expect(within(overlay).getByRole('link', { name: 'See their drops' })).toHaveAttribute('href', '/admin/drops?owner=bob%40example.com')
})

test('selected members are disabled one request each after one question, and Escape clears the selection', async () => {
  const { patches } = server()
  render()
  await bobRow()
  await userEvent.click(screen.getByRole('checkbox', { name: 'Select all shown' }))
  const bar = screen.getByRole('region', { name: 'Selection' })
  expect(screen.getByRole('status', { name: 'Selection count' })).toHaveTextContent('3 members selected')
  // Nobody selected is disabled yet, so Enable is not offered; a role is never a batch action.
  expect(within(bar).queryByRole('button', { name: 'Enable' })).not.toBeInTheDocument()
  expect(within(bar).queryByRole('button', { name: /role/i })).not.toBeInTheDocument()
  await userEvent.click(within(bar).getByRole('button', { name: 'Disable…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Disable 2 members' })
  expect(within(dialog).getByText("You can't disable yourself, so you are left out.")).toBeInTheDocument()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Disable 2 members' }))
  await waitFor(() => expect(patches).toEqual([{ id: 'BOB', body: { disabled: true } }, { id: 'CAROL', body: { disabled: true } }]))
  expect(await screen.findByText(/2 members are disabled/)).toBeInTheDocument()
  expect(within(await bobRow()).getByText('Disabled')).toBeInTheDocument()

  // The selection stands for a second action; Escape clears it.
  expect(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Enable' })).toBeInTheDocument()
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('region', { name: 'Selection' })).not.toBeInTheDocument()
  expect(screen.getByRole('status', { name: 'Selection count' })).toHaveTextContent('')
})

test('a batch stops at the first refusal and names it', async () => {
  const { patches } = server(me, { refuse: 'CAROL' })
  render()
  await userEvent.click(within(await bobRow()).getByRole('checkbox', { name: 'Select bob@example.com' }))
  await userEvent.click(within(await screen.findByRole('row', { name: /carol@example.com/ })).getByRole('checkbox', { name: 'Select carol@example.com' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Disable…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Disable 2 members' })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Disable 2 members' }))
  expect(await within(dialog).findByRole('alert')).toHaveTextContent('Disabled 1 of 2 members. It stopped at carol@example.com: This is the last enabled admin.')
  expect(patches).toEqual([{ id: 'BOB', body: { disabled: true } }])
})

test('a refused Enable stays in the notice and never opens the Disable question with it', async () => {
  const { patches } = server(me, { refuse: 'CAROL', users: [self, bob, { ...carol, disabledAt: '2026-09-25T00:00:00Z' }] })
  render()
  await userEvent.click(within(await bobRow()).getByRole('checkbox', { name: 'Select bob@example.com' }))
  await userEvent.click(within(await screen.findByRole('row', { name: /carol@example.com/ })).getByRole('checkbox', { name: 'Select carol@example.com' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Enable' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Nobody was enabled. It stopped at carol@example.com: This is the last enabled admin.')

  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Disable…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Disable 1 member' })
  expect(within(dialog).queryByRole('alert')).not.toBeInTheDocument()
  expect(patches).toEqual([])
})

test('the drops of selected members go to one new owner, never to one of them', async () => {
  const { transfers } = server()
  render()
  await userEvent.click(within(await bobRow()).getByRole('checkbox', { name: 'Select bob@example.com' }))
  await userEvent.click(within(screen.getByRole('region', { name: 'Selection' })).getByRole('button', { name: 'Transfer all drops…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Transfer all drops of 1 member' })
  await userEvent.type(within(dialog).getByLabelText('Email of the new owner'), 'bob@example.com')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Transfer all' }))
  expect(await within(dialog).findByRole('alert')).toHaveTextContent('bob@example.com is one of the members whose drops move.')
  await userEvent.clear(within(dialog).getByLabelText('Email of the new owner'))
  await userEvent.type(within(dialog).getByLabelText('Email of the new owner'), 'carol@example.com')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Transfer all' }))
  await waitFor(() => expect(transfers).toEqual([{ url: '/api/v1/admin/users/BOB/transfer', body: { to: 'CAROL' } }]))
  await toasted('Moved every drop of 1 member to carol@example.com.')
})

test('a member who is not an admin gets the page that is not there, and no admin request is made', async () => {
  const { calls } = server({ ...me, id: 'BOB', email: 'bob@example.com', admin: false })
  render()
  expect(await screen.findByRole('heading', { level: 1, name: 'Page not found' })).toBeInTheDocument()
  expect(calls.filter((c) => c.includes('/api/v1/admin/'))).toEqual([])
})

test('an owner with only archived drops still has storage and can transfer all', async () => {
  server(me, { users: [{ ...bob, stats: { drops: 1, archivedDrops: 1, liveBytes: 0, archivedBytes: 4096 } }] })
  render()
  const overlay = await openBob()
  expect(within(overlay).getByText('Archive storage')).toBeVisible()
  expect(within(overlay).getByText('4.1 kB')).toBeVisible()
  expect(within(overlay).getByRole('button', { name: 'Transfer all drops…' })).toBeEnabled()
})
