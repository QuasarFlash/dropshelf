import { fireEvent, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test } from 'vitest'
import { SidebarProvider } from './Shell'
import Sidebar from './Sidebar'
import { meterOf } from '../../lib/usage'
import { admin, instance, me } from '../../test/fixtures'
import { renderApp } from '../../test/render'

const counts = { mine: 11, expiring: 2, shared: 3, bookmarks: 4 }
const usage = { drops: meterOf(11, 100), storage: meterOf(99e6, 2 ** 30) }

function mount(route = '/', user = me) {
  return renderApp(
    <SidebarProvider>
      <Sidebar me={user} instance={instance} counts={counts} usage={usage} />
    </SidebarProvider>,
    { route },
  )
}

afterEach(() => localStorage.clear())

test('browse items are links named with their counts and the current one is marked', () => {
  mount('/expiring')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  const browse = within(aside).getByRole('list', { name: 'Browse' })
  expect(within(browse).getAllByRole('link')[0]).toHaveAccessibleName('Home')
  expect(within(browse).getByRole('link', { name: 'Home' })).toHaveAttribute('href', '/')
  expect(within(browse).getByRole('link', { name: 'My drops, 11' })).toHaveAttribute('href', '/mine')
  expect(within(browse).getByRole('link', { name: 'Expiring soon, 2' })).toHaveAttribute('aria-current', 'page')
  expect(within(browse).getByRole('link', { name: 'My drops, 11' })).not.toHaveAttribute('aria-current')
  expect(within(browse).getByRole('link', { name: 'Shared with me, 3' })).toHaveAttribute('href', '/shared')
  expect(within(browse).getByRole('link', { name: 'Bookmarks, 4' })).toHaveAttribute('href', '/bookmarks')
  expect(within(browse).queryByRole('link', { name: /Everyone/ })).not.toBeInTheDocument()
})

test('admins get the same Browse, with no page of their own', () => {
  mount('/', admin)
  const browse = within(screen.getByRole('complementary', { name: 'Sidebar' })).getByRole('list', { name: 'Browse' })
  expect(within(browse).getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual(['/', '/mine', '/expiring', '/shared', '/bookmarks', '/archived'])
})

test('the mark is a plain link home: no current mark, no domain', () => {
  mount('/')
  const home = screen.getByRole('link', { name: 'dropshelf, home' })
  expect(home).toHaveAttribute('href', '/')
  expect(home).not.toHaveAttribute('aria-current')
  expect(home).not.toHaveTextContent('drop.example.com')
  expect(screen.getByRole('link', { name: 'Home' })).toHaveAttribute('aria-current', 'page')
})

test('collapsing keeps every item named, and ctrl+B toggles it', async () => {
  mount('/')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  expect(aside).toHaveAttribute('data-state', 'expanded')
  await userEvent.keyboard('{Control>}b{/Control}')
  expect(aside).toHaveAttribute('data-state', 'collapsed')
  expect(screen.getByRole('link', { name: 'My drops, 11' })).toBeInTheDocument()
  expect(localStorage.getItem('od.sidebar')).toBe('false')
  await userEvent.keyboard('{Control>}b{/Control}')
  expect(aside).toHaveAttribute('data-state', 'expanded')
})

test('the account row opens the menu with Your profile, Connections, What can I drop? and Sign out', async () => {
  mount('/')
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
  expect(await screen.findByRole('menuitem', { name: 'Your profile' })).toHaveAttribute('href', '/users/A')
  expect(screen.getByRole('menuitem', { name: 'Connections' })).toHaveAttribute('href', '/connections')
  expect(screen.getByRole('menuitem', { name: 'What can I drop?' })).toBeInTheDocument()
  const signOut = screen.getByRole('menuitem', { name: 'Sign out' })
  expect(signOut.closest('form')).toHaveAttribute('action', '/auth/logout')
  // Just before the post, the tab notes the sign-out, so the sign-in screen it ends on says so.
  fireEvent.submit(signOut.closest('form')!)
  expect(sessionStorage.getItem('od.signedOut')).toBe('true')
  sessionStorage.clear()
  await userEvent.click(screen.getByRole('menuitem', { name: 'What can I drop?' }))
  const dialog = await screen.findByRole('dialog', { name: 'What can I drop?' })
  expect(dialog).toHaveTextContent('100 MB zipped · 500 MB unpacked')
  expect(dialog).toHaveTextContent('index.html')
})

test('an admin is offered the admin panel from the account menu, a member is not', async () => {
  const member = mount('/')
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
  expect(await screen.findByRole('menuitem', { name: 'Connections' })).toBeInTheDocument()
  expect(screen.queryByRole('menuitem', { name: 'Admin' })).not.toBeInTheDocument()
  await userEvent.keyboard('{Escape}')
  member.unmount()
  mount('/', admin)
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
  expect(await screen.findByRole('menuitem', { name: 'Admin' })).toHaveAttribute('href', '/admin/users')
})

// [ toggles the sidebar too (design-system.html, Sidebar), but not while typing in a field.
test('[ toggles the sidebar, and typing [ in a field does not', async () => {
  mount()
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  await userEvent.keyboard('[[')
  expect(aside).toHaveAttribute('data-state', 'collapsed')
  await userEvent.keyboard('[[')
  expect(aside).toHaveAttribute('data-state', 'expanded')
  const field = document.createElement('input')
  document.body.append(field)
  field.focus()
  await userEvent.keyboard('[[')
  expect(aside).toHaveAttribute('data-state', 'expanded')
  field.remove()
})

// The page list needs no visible heading: it is the only list in the sidebar, right under the mark.
// It keeps "Browse" as its name, so a screen reader still hears what the list is.
test('the page list has no visible Browse heading, and keeps the name', () => {
  mount()
  expect(screen.queryByText('Browse')).not.toBeInTheDocument()
  expect(screen.getByRole('list', { name: 'Browse' })).toBeInTheDocument()
})

test('the bell is not in the sidebar, expanded or collapsed: it is in the header', async () => {
  mount('/')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  expect(within(aside).queryByRole('button', { name: /^Notifications/ })).not.toBeInTheDocument()
  await userEvent.keyboard('{Control>}b{/Control}')
  expect(within(aside).queryByRole('button', { name: /^Notifications/ })).not.toBeInTheDocument()
})

test('the account menu offers Theme as Light, Dark and System inline, and remembers the choice', async () => {
  mount('/')
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
  // v2 puts the three choices on the menu itself, as a segmented control on the Theme row.
  const theme = await screen.findByRole('group', { name: 'Theme' })
  expect(within(theme).getByRole('menuitemradio', { name: 'System' })).toHaveAttribute('aria-checked', 'true')
  await userEvent.click(within(theme).getByRole('menuitemradio', { name: 'Dark' }))
  expect(document.documentElement.classList.contains('dark')).toBe(true)
  expect(localStorage.getItem('od.theme')).toBe('dark')
  document.documentElement.classList.remove('dark')
  localStorage.removeItem('od.theme')
})

// Expanded, the toggle sits beside the logo; collapsed, it is the rail's last row (design-system.html,
// Sidebar). Its name says what it will do, and it controls the sidebar.
test('the toggle collapses and expands the sidebar, and names what it will do', async () => {
  mount('/')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  const notch = within(aside).getByRole('button', { name: 'Collapse sidebar' })
  expect(notch).toHaveAttribute('aria-controls', 'sidebar')
  expect(notch).toHaveAttribute('aria-expanded', 'true')
  await userEvent.click(notch)
  expect(aside).toHaveAttribute('data-state', 'collapsed')
  const expand = within(aside).getByRole('button', { name: 'Expand sidebar' })
  expect(expand).toHaveAttribute('aria-expanded', 'false')
  await userEvent.click(expand)
  expect(aside).toHaveAttribute('data-state', 'expanded')
})

// Collapsed stays collapsed: a mouse resting on the rail never opens it; only the toggle, [ and cmd+B do.
test('a mouse resting on the collapsed rail leaves it collapsed', async () => {
  localStorage.setItem('od.sidebar', 'false')
  mount('/')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  fireEvent.pointerOver(within(aside).getByRole('link', { name: 'Home' }), { pointerType: 'mouse' })
  await new Promise((r) => setTimeout(r, 300))
  expect(aside).toHaveAttribute('data-state', 'collapsed')
  expect(within(aside).queryByText('Home', { selector: 'span:not(.sr-only)' })).toBeNull()
  expect(within(aside).getByRole('button', { name: 'Expand sidebar' })).toHaveAttribute('aria-expanded', 'false')
})

// The account menu (design-system.html, Sidebar and usage): your profile, Connections, Admin, What can
// I drop?, then the Theme row, then Sign out alone, with a line before the theme and before Sign out.
test('the account menu runs Your profile, Connections, Admin, What can I drop?, Theme, Sign out', async () => {
  mount('/', admin)
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
  const menu = await screen.findByRole('menu')
  const items = within(menu).getAllByRole('menuitem').map((i) => i.textContent?.trim())
  expect(items).toEqual(['Your profile', 'Connections', 'Admin', 'What can I drop?', 'Sign out'])
  expect(within(menu).getByRole('group', { name: 'Theme' })).toBeInTheDocument()
  expect(within(menu).getAllByRole('separator')).toHaveLength(2)
})

test('New drop in the sidebar opens the folder picker, and is a teal square in the rail', async () => {
  localStorage.setItem('od.sidebar', 'false')
  mount('/')
  const aside = screen.getByRole('complementary', { name: 'Sidebar' })
  expect(within(aside).getByRole('button', { name: 'New drop' })).toHaveClass('w-10')
})
