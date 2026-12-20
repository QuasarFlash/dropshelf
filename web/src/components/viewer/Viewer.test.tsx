import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { Route, Routes } from 'react-router'
import type { Drop as DropT, Person, User, Version } from '../../api/types'
import PageRoute from '../../pages/PageRoute'
import { bob, drop as mkDrop, inHours, instance, me } from '../../test/fixtures'
import { renderApp } from '../../test/render'
import type { PinKey, Picked } from './usePinBridge'

// The pin bridge stands in for the frame: a test says whether the pin script answered, and plays
// what the frame would send. Its functions are stable, as the real ones are.
const bridge = vi.hoisted(() => ({
  available: true as boolean | null,
  groups: true,
  modes: [] as boolean[],
  picked: null as ((p: Picked) => void) | null,
  key: null as ((k: PinKey) => void) | null,
  clicked: null as ((id: string, key?: boolean) => void) | null,
  press: null as (() => void) | null,
  hover: (() => {}) as (id: string | null) => void,
  bump: () => {},
  inView: true,
  refocused: [] as string[],
  highlights: [] as (string | null)[],
  located: new Map<string, { found: boolean; visible?: boolean }>(),
  navigated: null as (() => void) | null,
  openDrop: null as ((slug: string) => void) | null,
  pins: [] as { id: string; resolved: boolean }[][],
  tracks: [] as (string | null)[],
  rect: { left: 10, top: 10, width: 26, height: 26 } as { left: number; top: number; width: number; height: number } | null,
}))
vi.mock('./usePinBridge', async () => {
  const { useCallback, useState } = await import('react')
  const fns = {
    draftTexts: new Map(),
    highlight: (id: string | null) => void bridge.highlights.push(id),
    refocus: (id: string) => void bridge.refocused.push(id),
    onPress: (fn: (() => void) | null) => void (bridge.press = fn),
    setMode: (on: boolean) => bridge.modes.push(on),
    setPins: (p: { id: string; resolved: boolean }[]) => void bridge.pins.push(p),
    focus: () => {},
    onPicked: (fn: ((p: Picked) => void) | null) => void (bridge.picked = fn),
    onClicked: (fn: ((id: string, key?: boolean) => void) | null) => void (bridge.clicked = fn),
    onKey: (fn: ((k: PinKey) => void) | null) => void (bridge.key = fn),
    onNavigated: (fn: (() => void) | null) => void (bridge.navigated = fn),
    onOpenDrop: (fn: ((slug: string) => void) | null) => void (bridge.openDrop = fn),
    onFrameLoad: () => {},
  }
  const located = bridge.located
  return {
    // What is tracked is state, as in the real bridge, so asking for it draws what is placed by it.
    usePinBridge: (_f: unknown, _u: string, enabled: boolean) => {
      const [id, setId] = useState<string | null>(null)
      const track = useCallback((v: string | null) => {
        bridge.tracks.push(v)
        setId(v)
      }, [])
      const [hovered, setHovered] = useState<string | null>(null)
      const [, setN] = useState(0)
      bridge.hover = setHovered
      bridge.bump = () => setN((n) => n + 1)
      return { ...fns, track, tracked: enabled && id ? { id, rect: bridge.rect, inView: bridge.inView } : null, hovered, available: enabled ? bridge.available : false, groups: enabled && bridge.groups, path: '/', located }
    },
  }
})

/** The viewport's width as the viewer asks for it: at least 760px, or under it. */
function viewport(wide: boolean) {
  const heard = new Set<() => void>()
  const state = { wide }
  vi.stubGlobal('matchMedia', (q: string) => ({
    get matches() {
      return q === '(min-width: 760px)' ? state.wide : false
    },
    addEventListener: (_: string, fn: () => void) => heard.add(fn),
    removeEventListener: (_: string, fn: () => void) => heard.delete(fn),
  }))
  return (next: boolean) => {
    state.wide = next
    act(() => heard.forEach((fn) => fn()))
  }
}

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  bridge.available = true
  bridge.groups = true
  bridge.modes = []
  bridge.pins = []
  bridge.tracks = []
  bridge.refocused = []
  bridge.highlights = []
  bridge.located.clear()
  bridge.inView = true
})

const alice = { id: me.id, email: me.email, name: me.name }
const liveV: Version = { id: 'D3', version: 3, status: 'live', fileCount: 3, totalBytes: 1500, source: 'web', createdAt: '2026-09-14T10:00:00Z', createdBy: alice, purged: false, live: true, previewUrl: 'https://v3--lunch.preview.example.com' }
const waitingV: Version = { ...liveV, id: 'D4', version: 4, status: 'ready', live: false, createdAt: '2026-09-15T10:00:00Z', previewUrl: 'https://v4--lunch.preview.example.com' }
const oldV: Version = { ...liveV, id: 'D2', version: 2, status: 'superseded', live: false, createdAt: '2026-09-13T10:00:00Z', previewUrl: 'https://v2--lunch.preview.example.com' }
const lunch = mkDrop('lunch', { currentDeploy: { id: 'D3', version: 3, status: 'live', fileCount: 3, totalBytes: 1500, source: 'web', createdAt: '2026-09-14T10:00:00Z' } })
const other = mkDrop('other')

type Call = { method: string; url: string; body?: Record<string, unknown> }

function server(opts: { drops?: DropT[]; user?: User; versions?: Version[]; people?: Person[]; comments?: unknown[]; holdPost?: Promise<void>; mentionable?: unknown[]; invitable?: unknown[] } = {}) {
  const calls: Call[] = []
  const drops = new Map((opts.drops ?? [lunch, other]).map((d) => [d.slug, d]))
  let versions = opts.versions ?? [liveV, oldV]
  const people = opts.people ?? []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), 'http://x')
      const url = u.pathname
      const method = init?.method ?? 'GET'
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ method, url, body })
      const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status })
      if (url === '/api/v1/instance') return json(instance)
      if (url === '/api/v1/me') return json(opts.user ?? me)
      if (url === '/api/v1/drops' && !u.searchParams.get('shared')) return json({ items: [...drops.values()] })
      if (url === '/api/v1/drops') return json({ items: [] })
      if (url === '/api/v1/me/bookmarks') return json({ items: [] })
      if (url === '/api/v1/slugs/dinner') return json({ available: true })
      const m = url.match(/^\/api\/v1\/drops\/([^/]+)(\/.*)?$/)
      if (!m) return json({ title: 'Not found', status: 404 }, 404)
      const slug = decodeURIComponent(m[1])
      const rest = m[2] ?? ''
      const d = drops.get(slug)
      if (!d) return json({ title: 'Not found', status: 404 }, 404)
      if (rest === '/comments' && method === 'POST' && opts.holdPost) await opts.holdPost
      if (rest === '/comments') return json({ items: opts.comments ?? [] })
      if (rest === '/like') return new Response(null, { status: 204 })
      if (rest === '/deploys') return json({ items: versions })
      if (rest === '/people' && method === 'POST') {
        const added = { email: body.email, role: body.role ?? 'viewer', user: null, addedAt: '2026-11-07T00:00:00Z' }
        people.push(added)
        return json(added)
      }
      if (rest === '/people') return json({ items: people })
      if (rest === '/mentionable') return json({ items: opts.mentionable ?? [] })
      if (rest === '/invitable') return json({ items: opts.invitable ?? [] })
      const publish = rest.match(/^\/deploys\/([^/]+)\/publish$/)
      if (publish && method === 'POST') {
        versions = versions.map((v) => (v.id === publish[1] ? { ...v, live: true, status: 'live' } : v.live ? { ...v, live: false, status: 'superseded' } : v))
        return json(d)
      }
      if (rest === '' && method === 'PATCH') {
        const next = { ...d, ...body, url: body.slug ? `https://${body.slug}.drop.example.com` : d.url }
        drops.delete(slug)
        drops.set(next.slug, next)
        return json(next)
      }
      if (rest === '' && method === 'DELETE') {
        drops.delete(slug)
        return new Response(null, { status: 204 })
      }
      if (rest === '') return json(d)
      return json({ title: 'Not found', status: 404 }, 404)
    }),
  )
  return calls
}

function mount(route = '/drops/lunch') {
  return renderApp(
    <Routes>
      <Route path="/" element={<PageRoute />} />
      <Route path="mine" element={<PageRoute />} />
      <Route path="drops/:slug" element={<PageRoute />} />
    </Routes>,
    { route },
  )
}

const dialog = () => screen.findByRole('dialog', { name: 'lunch.drop.example.com' })

test('is a modal dialog named by the address with the website framed when public', async () => {
  server()
  mount()
  const d = await dialog()
  expect(d).toHaveAttribute('aria-modal', 'true')
  const frame = within(d).getByTitle('lunch website')
  expect(frame).toHaveAttribute('src', 'https://lunch.drop.example.com')
  // A new tab a drop opens is an ordinary tab, and a file it saves is saved, as from the drop's own
  // address; the frame itself still cannot move the dashboard's tab.
  expect(frame).toHaveAttribute('sandbox', 'allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-downloads')
  expect(frame.getAttribute('sandbox')).not.toContain('allow-top-navigation')
  expect(within(d).getByRole('link', { name: 'Open website' })).toHaveAttribute('href', 'https://lunch.drop.example.com')
  expect(within(d).getByRole('group', { name: 'Width' })).toBeInTheDocument()
})

test('following a drop link switches both the website and the panel in the current viewer', async () => {
  server()
  mount()
  await dialog()
  act(() => bridge.openDrop?.('other'))
  const next = await screen.findByRole('dialog', { name: 'other.drop.example.com' })
  expect(within(next).getByTitle('other website')).toHaveAttribute('src', other.url)
  expect(within(next).getByRole('link', { name: 'Open website' })).toHaveAttribute('href', other.url)
  expect(screen.queryByTitle('lunch website')).not.toBeInTheDocument()
})

// The address bar: Reload outside the box on the left, Copy address inside it on the right, copying
// what the box shows.
// v2 (design-system.html, Viewer header and panel): Close, then one address bar with who can view
// (its icon and word), the address, Reload and Copy address. The address shows nowhere else in the
// viewer, and there are no previous and next buttons.
test('the address bar holds who can view, the address, Reload and Copy address, which copies it', async () => {
  server()
  const writeText = vi.fn(() => Promise.resolve())
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
  mount()
  const d = await dialog()
  const header = d.querySelector('header') as HTMLElement
  const field = within(header).getByRole('heading', { name: 'lunch.drop.example.com' }).parentElement as HTMLElement
  // Who can view is its icon and word; the API's public is shown as Organization.
  expect(within(field).getByRole('button', { name: 'Organization. Change who can view' }).querySelector('svg')).not.toBeNull()
  expect(within(field).getByRole('button', { name: 'Reload' })).toBeInTheDocument()
  expect(within(header).queryByRole('button', { name: /Previous|Next/ })).not.toBeInTheDocument()
  expect(within(header).getByRole('button', { name: 'Hide panel' })).toHaveAttribute('aria-pressed', 'true')
  expect(within(d).getAllByRole('button', { name: 'Copy address' })).toHaveLength(1)
  expect(within(d).queryByText('https://lunch.drop.example.com')).not.toBeInTheDocument()
  await userEvent.click(within(field).getByRole('button', { name: 'Copy address' }))
  expect(writeText).toHaveBeenCalledWith('https://lunch.drop.example.com')
})

test('who can view in the header opens Settings at Who can view, and is a label for readers', async () => {
  server()
  const owner = mount()
  let d = await dialog()
  await userEvent.click(within(d).getByRole('button', { name: 'Organization. Change who can view' }))
  await waitFor(() => expect(d.querySelector('[data-section="access"]')).toHaveFocus())
  expect(within(d).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
  owner.unmount()
  server({ drops: [mkDrop('lunch', { owner: bob, role: null }), other] })
  mount()
  d = await dialog()
  expect(within(d).queryByRole('button', { name: /Change who can view/ })).not.toBeInTheDocument()
  expect(within(d.querySelector('header') as HTMLElement).getByText('Organization')).toBeInTheDocument()
})

// The drop's host sees the reader's sign-in in a frame from the dashboard (checked on
// the local stack 2026-10-19), so restricted and private drops are framed like public ones. Only a
// drop with nothing published has no website to show, and gets its picture and Open website instead.
test('restricted and private drops are framed like public ones', async () => {
  for (const visibility of ['restricted', 'private'] as const) {
    server({ drops: [mkDrop('lunch', { visibility }), other] })
    const view = mount()
    const d = await dialog()
    expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://lunch.drop.example.com')
    view.unmount()
  }
})

test('a drop with nothing published shows its picture and Open website instead of a frame', async () => {
  server({ drops: [mkDrop('lunch', { currentDeploy: null }), other] })
  mount()
  const d = await dialog()
  expect(within(d).queryByTitle('lunch website')).not.toBeInTheDocument()
  // One in the header, one on the stage where the frame would have been.
  expect(within(d).getAllByRole('link', { name: 'Open website' })).toHaveLength(2)
  expect(d).toHaveTextContent('Nothing is published yet.')
})

// A draft has an address of its own, so it can be looked at before anything is published. There is
// no published page to go back to, so the banner's button closes the preview instead.
test('a draft of a drop with nothing published previews in the frame', async () => {
  server({ drops: [mkDrop('lunch', { currentDeploy: null, waitingVersion: { id: 'D4', version: 4 } }), other], versions: [waitingV] })
  mount()
  const d = await dialog()
  const need = await within(d).findByRole('region', { name: 'Needs you' })
  await userEvent.click(await within(need).findByRole('link', { name: 'Preview' }))
  expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://v4--lunch.preview.example.com')
  expect(d).not.toHaveTextContent('Nothing is published yet.')
  expect(within(d).queryByRole('button', { name: 'Back to published' })).not.toBeInTheDocument()
  await userEvent.click(within(d).getByRole('button', { name: 'Close preview' }))
  expect(within(d).queryByTitle('lunch website')).not.toBeInTheDocument()
  expect(d).toHaveTextContent('Nothing is published yet.')
})

// The panel's tabs (design-system.html, Tabs): Comments, Versions and Settings, free buttons with no
// track, the open one a --press chip; Comments and Versions carry their counts. The name, byline
// and reactions sit above them.
test('the panel tabs are Comments, Versions and Settings, with counts', async () => {
  server()
  mount('/drops/lunch#comments')
  const d = await dialog()
  const list = within(d).getByRole('tablist', { name: 'Panel' })
  expect(within(list).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Comments 0', 'Versions 2', 'Settings'])
  const comments = within(list).getByRole('tab', { name: /^Comments/ })
  expect(comments).toHaveClass('data-[state=active]:bg-press')
  expect(comments.querySelector('svg')).toBeNull()
  expect(within(d.querySelector('header') as HTMLElement).getByRole('button', { name: 'Reload' })).toBeInTheDocument()
})

test('Comments has the reactions above the tabs and the comments; the comment door focuses the box', async () => {
  server()
  mount('/drops/lunch#comments')
  const d = await dialog()
  expect(within(d).getByRole('tab', { name: /^Comments/ })).toHaveAttribute('aria-selected', 'true')
  expect(within(d).getByRole('button', { name: 'Like lunch, 0 likes' })).toBeInTheDocument()
  expect(within(d).getByRole('button', { name: 'Bookmark lunch' })).toBeInTheDocument()
  expect(await within(d).findByRole('heading', { name: 'Comments, 0' })).toBeInTheDocument()
  await waitFor(() => expect(within(d).getByRole('textbox', { name: 'Add a comment' })).toHaveFocus())
})

test('Settings appears for the owner and an editor, not for a viewer', async () => {
  server()
  const own = mount()
  expect(within(await dialog()).getByRole('tab', { name: 'Settings' })).toBeInTheDocument()
  own.unmount()
  server({ drops: [mkDrop('lunch', { owner: bob, role: 'editor' }), other] })
  const editor = mount()
  expect(within(await dialog()).getByRole('tab', { name: 'Settings' })).toBeInTheDocument()
  editor.unmount()
  server({ drops: [mkDrop('lunch', { owner: bob, role: null }), other] })
  mount()
  const d = await dialog()
  expect(within(d).queryByRole('tab', { name: 'Settings' })).not.toBeInTheDocument()
  expect(within(d).queryByText(/is a draft|left$/)).not.toBeInTheDocument()
})

test('the needs-you card offers Publish for a draft version and Extend under 7 days', async () => {
  const calls = server({ drops: [{ ...lunch, waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV, oldV] })
  const first = mount()
  const d = await dialog()
  const need = await within(d).findByRole('region', { name: 'Needs you' })
  expect(need).toHaveTextContent('Draft v4')
  // A draft is grey; time running out is amber.
  expect(need).toHaveClass('bg-sunken')
  expect(within(need).getByRole('link', { name: 'Preview' })).toHaveAttribute('href', 'https://v4--lunch.preview.example.com')
  expect(need.querySelectorAll('a svg, button svg')).toHaveLength(0)
  await userEvent.click(within(need).getByRole('button', { name: 'Publish v4' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.endsWith('/deploys/D4/publish'))).toBe(true))
  first.unmount()
  const more = server({ drops: [mkDrop('lunch', { expiresAt: inHours(24 * 5 + 2), currentDeploy: lunch.currentDeploy }), other] })
  mount()
  const d2 = await dialog()
  const need2 = await within(d2).findByRole('region', { name: 'Needs you' })
  expect(need2).toHaveTextContent('5 days left')
  expect(need2).toHaveClass('bg-warning-soft')
  // The actions sit on the right, the filled one last.
  expect(within(need2).getAllByRole('button').map((b) => b.textContent)).toEqual(['Other lengths', 'Extend 1 month'])
  // Words only: the card's actions carry no icons.
  expect(need2.querySelectorAll('button svg')).toHaveLength(0)
  await userEvent.click(within(need2).getByRole('button', { name: 'Extend 1 month' }))
  await waitFor(() => expect(more.some((c) => c.method === 'PATCH' && c.body?.retention === '30d')).toBe(true))
  await userEvent.click(within(need2).getByRole('button', { name: 'Other lengths' }))
  expect(within(d2).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
})

test('keys: Escape closes to the page, arrows move through the order, S opens Settings, letters in the comment box do nothing else', async () => {
  server()
  mount()
  const d = await dialog()
  await userEvent.keyboard('{ArrowRight}')
  expect(await screen.findByRole('dialog', { name: 'other.drop.example.com' })).toBeInTheDocument()
  await userEvent.keyboard('{ArrowLeft}')
  await dialog()
  await userEvent.keyboard('s')
  expect(within(await dialog()).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
  await userEvent.keyboard('v')
  expect(within(await dialog()).getByRole('tab', { name: /^Versions/ })).toHaveAttribute('aria-selected', 'true')
  await userEvent.click(within(await dialog()).getByRole('tab', { name: /^Comments/ }))
  const box = await within(await dialog()).findByRole('textbox', { name: 'Add a comment' })
  await userEvent.type(box, 's')
  expect(box).toHaveValue('s')
  expect(within(await dialog()).getByRole('tab', { name: /^Comments/ })).toHaveAttribute('aria-selected', 'true')
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(screen.getByRole('heading', { level: 1, name: 'Home' })).toBeInTheDocument()
  void d
})

test('#versions lands on Versions with both folds opened, and New version and Publish are there', async () => {
  const calls = server({ versions: [liveV, oldV] })
  mount('/drops/lunch#versions')
  const d = await dialog()
  expect(within(d).getByRole('tab', { name: /^Versions/ })).toHaveAttribute('aria-selected', 'true')
  // Arriving at the versions opens both folds, so an earlier version's Publish is in sight.
  const versions = await within(d).findByRole('list', { name: 'Versions' })
  // The tab says it: no "Versions 2" heading over the timeline.
  expect(within(d).queryByRole('heading', { name: /Versions/ })).not.toBeInTheDocument()
  expect(within(versions).getByRole('button', { name: /^\d+ earlier versions?$/ })).toHaveAttribute('aria-expanded', 'true')
  expect(within(versions).getByRole('button', { name: 'Publish version v2' })).toBeInTheDocument()
  expect(within(d).getByRole('button', { name: 'New version' })).toBeInTheDocument()
  await userEvent.click(within(versions).getByRole('button', { name: 'Publish version v2' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.endsWith('/deploys/D2/publish'))).toBe(true))
})

// v2 (design-system.html, Drop settings): sections divided by hairlines, with no boxes; a section's
// heading carries its current value at the right, so Stays online has no helper line.
test('Settings sections are divided by hairlines, with no boxes and no helper line under Stays online', async () => {
  server({ drops: [mkDrop('lunch', { expiresAt: inHours(24 * 20), currentDeploy: lunch.currentDeploy }), other] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  for (const name of ['Details', 'Who can view']) {
    expect(within(d).getByRole('heading', { name })).toHaveClass('text-label', 'font-semibold')
    expect(within(d).getByRole('region', { name }).querySelector('.bg-muted')).toBeNull()
  }
  const keep = await within(d).findByRole('radiogroup', { name: 'Stays online' })
  const section = keep.closest('[data-section="keep"]') as HTMLElement
  expect(section).toHaveTextContent(/Until/)
  expect(section).not.toHaveTextContent(/goes offline after|until someone deletes it/i)
})

test('Settings: Stays online saves on change, Who can view patches the visibility, and Settings has no footer', async () => {
  const calls = server()
  mount('/drops/lunch#settings')
  const d = await dialog()
  const keep = await within(d).findByRole('radiogroup', { name: 'Stays online' })
  await userEvent.click(within(keep).getByRole('radio', { name: '7 days' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.body?.retention === '7d')).toBe(true))
  await userEvent.click(within(d).getByRole('radio', { name: /Restricted/ }))
  await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.body?.visibility === 'restricted')).toBe(true))
  // Delete is still available when the server does not supply an archive revision.
  expect(within(d).queryByRole('button', { name: 'Change address or delete…' })).not.toBeInTheDocument()
  expect(within(d).getByRole('textbox', { name: 'Address' })).toBeInTheDocument()
  expect(within(d).queryByRole('button', { name: 'Archive' })).not.toBeInTheDocument()
  expect(within(d).getByRole('heading', { name: 'Delete this drop' })).toBeInTheDocument()
})

test('Settings groups Archive above Delete and confirms one action at a time in place', async () => {
  server({ drops: [{ ...lunch, archiveRevision: 'reviewed' }, other] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const actions = within(await within(d).findByRole('group', { name: 'Drop actions' }))
  expect(actions.getAllByRole('heading').map((heading) => heading.textContent)).toEqual(['Archive this drop', 'Delete this drop'])
  await userEvent.click(actions.getByRole('button', { name: 'Archive' }))
  const archive = actions.getByRole('group', { name: 'Confirm archiving lunch' })
  expect(archive).toHaveTextContent('lunch.drop.example.com')
  expect(archive).toHaveTextContent('This drop will go offline')
  expect(within(archive).getByRole('button', { name: 'Cancel' })).toHaveFocus()
  expect(actions.queryByText('Delete this drop')).not.toBeInTheDocument()
  expect(actions.queryByRole('button', { name: 'Delete…' })).not.toBeInTheDocument()
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(actions.getByRole('button', { name: 'Archive' })).toHaveFocus())
  await userEvent.click(actions.getByRole('button', { name: 'Delete…' }))
  expect(actions.getByRole('textbox', { name: 'Type lunch to confirm' })).toHaveFocus()
  expect(actions.queryByText('Archive this drop')).not.toBeInTheDocument()
  expect(actions.queryByRole('button', { name: 'Archive' })).not.toBeInTheDocument()
  await userEvent.click(actions.getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(actions.getByRole('button', { name: 'Delete…' })).toHaveFocus())
  expect(actions.getAllByRole('heading').map((heading) => heading.textContent)).toEqual(['Archive this drop', 'Delete this drop'])
})

// Address (design system 1.16.0): the name is checked as you type, Change address asks once, and the
// viewer follows the new address. Delete lists what goes and waits until the drop's name is typed.
test('Changing the address in Details asks once and follows the new name; Delete waits for the typed name', async () => {
  const calls = server()
  mount('/drops/lunch#settings')
  const d = await dialog()
  // The address sits in Details, under the name, and is saved with the one Save.
  const field = await within(d).findByRole('textbox', { name: 'Address' })
  expect(field).toHaveValue('lunch')
  const save = within(d).getByRole('button', { name: 'Save' })
  expect(save).toBeDisabled()
  await userEvent.clear(field)
  await userEvent.type(field, 'dinner')
  expect(await within(d).findByText('Available')).toBeInTheDocument()
  await userEvent.click(save)
  const ask = within(d).getByRole('group', { name: 'Confirm the new address' })
  expect(ask).toHaveTextContent('lunch.drop.example.com stops working at once')
  expect(calls.some((c) => c.method === 'PATCH' && c.body?.slug)).toBe(false)
  await userEvent.click(within(ask).getByRole('button', { name: 'Save and change to dinner' }))
  const d2 = await screen.findByRole('dialog', { name: 'dinner.drop.example.com' })
  await userEvent.click(within(d2).getByRole('tab', { name: 'Settings' }))
  await userEvent.click(await within(d2).findByRole('button', { name: 'Delete…' }))
  const confirm = within(d2).getByRole('form', { name: 'Confirm deleting dinner' })
  // One line, no list of what goes: the sections above already say what the drop holds.
  expect(confirm).toHaveTextContent('This cannot be undone.')
  expect(confirm).not.toHaveTextContent(/versions?\b/)
  expect(within(confirm).getByText('dinner', { selector: 'code' })).toBeInTheDocument()
  const forever = within(confirm).getByRole('button', { name: 'Delete forever' })
  expect(forever).toBeDisabled()
  await userEvent.type(within(confirm).getByRole('textbox', { name: 'Type dinner to confirm' }), 'dinne')
  expect(forever).toBeDisabled()
  await userEvent.type(within(confirm).getByRole('textbox', { name: 'Type dinner to confirm' }), 'r')
  await userEvent.click(forever)
  await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.url === '/api/v1/drops/dinner')).toBe(true))
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  // The viewer closes rather than staying on the deleted address to say there is no such drop.
  await new Promise((r) => setTimeout(r, 50))
  expect(screen.queryByRole('dialog', { name: 'Drop not found' })).not.toBeInTheDocument()
})

test('a name the reader may not see is the same answer as a name that is gone', async () => {
  server()
  mount('/drops/secret')
  // Not found, not an error: the window is named by its heading, and nothing is in --danger.
  const d = await screen.findByRole('dialog', { name: 'Drop not found' })
  expect(within(d).getByRole('heading', { name: 'Drop not found' })).toBeInTheDocument()
  expect(d).toHaveTextContent('There’s no drop called secret that you can see. It may have been deleted, expired or renamed, or it hasn’t been shared with you.')
  expect(within(d).queryByRole('alert')).not.toBeInTheDocument()
  // Close first in its header, then the address that was asked for.
  expect(within(d).getAllByRole('button')[0]).toHaveAccessibleName('Close')
  expect(d).toHaveTextContent('secret.drop.example.com')
  // No address chip and no Go back in the window: its one action closes it to the page behind.
  expect(within(d).queryByRole('button', { name: 'Go back' })).not.toBeInTheDocument()
  await userEvent.click(within(d).getByRole('button', { name: 'Back to Home' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
})

test('a drop that could not be loaded is still an error, in an alert', async () => {
  server()
  const real = globalThis.fetch
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (new URL(String(input), 'http://x').pathname === '/api/v1/drops/broken') {
      return new Response(JSON.stringify({ title: 'Internal Server Error', status: 500, detail: 'The store is down.' }), { status: 500 })
    }
    return real(input, init)
  }))
  mount('/drops/broken')
  expect(await screen.findByRole('alert')).toHaveTextContent('This drop could not be loaded. The store is down.')
  expect(screen.queryByRole('heading', { name: 'Drop not found' })).not.toBeInTheDocument()
})

// The page stays behind the viewer: what was searched is still searched, the arrows walk the order
// on screen, and closing gives the focus back to the card that opened it. Your drops, where the
// search is the browser's; Home's search is the server's, which this fake does not run.
test('opening a card keeps the page behind it, and closing returns focus to that card', async () => {
  server({ drops: [lunch, other, mkDrop('lunar')] })
  mount('/mine')
  await screen.findAllByRole('article')
  await userEvent.keyboard('/')
  await userEvent.type(screen.getByRole('searchbox', { name: 'Search drops' }), 'lun')
  expect(screen.getAllByRole('article')).toHaveLength(2)
  const link = within(screen.getByRole('article', { name: 'lunch.drop.example.com' })).getByRole('link', { name: 'lunch.drop.example.com' })
  await userEvent.click(link)
  await dialog()
  // The order on screen is the sorted one: by name on equal times, lunar before lunch.
  await userEvent.keyboard('{ArrowLeft}')
  expect(await screen.findByRole('dialog', { name: 'lunar.drop.example.com' })).toBeInTheDocument()
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(screen.getByRole('searchbox', { name: 'Search drops' })).toHaveValue('lun')
  expect(screen.getAllByRole('article')).toHaveLength(2)
  expect(within(screen.getByRole('article', { name: 'lunar.drop.example.com' })).getByRole('link', { name: 'lunar.drop.example.com' })).toHaveFocus()
})

// After a mouse or touch the focus is not put back on the card: a focused card wears its hover look
// and would read as still chosen once the viewer has gone.
test('closing after a pointer leaves no card focused', async () => {
  server({ drops: [lunch, other] })
  mount('/mine')
  await screen.findAllByRole('article')
  document.documentElement.dataset.input = 'pointer'
  try {
    await userEvent.click(within(screen.getByRole('article', { name: 'lunch.drop.example.com' })).getByRole('link', { name: 'lunch.drop.example.com' }))
    await dialog()
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(document.activeElement?.closest('article')).toBeNull()
  } finally {
    delete document.documentElement.dataset.input
  }
})

// A named drop's card is labelled by its name, not its address, so the way back is found by address
// another way: closing still lands on the card that opened the viewer.
test('closing returns focus to a named drop’s card', async () => {
  server({ drops: [mkDrop('lunch', { name: 'Lunch vote' }), other] })
  mount('/mine')
  await screen.findAllByRole('article')
  await userEvent.click(within(screen.getByRole('article', { name: 'Lunch vote' })).getByRole('link', { name: 'Lunch vote' }))
  await dialog()
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  expect(within(screen.getByRole('article', { name: 'Lunch vote' })).getByRole('link', { name: 'Lunch vote' })).toHaveFocus()
})

// Above the tabs, the name leads, then the description. The name is renamed in Settings, so there is
// no pencil, even for its owner. A drop without a name shows its address.
test('the panel shows the name and the description above the tabs, with no pencil', async () => {
  server({ drops: [mkDrop('lunch', { name: 'Lunch vote', description: 'Where we eat' }), other] })
  mount()
  const d = await dialog()
  expect(within(d).getByRole('heading', { level: 3, name: 'Lunch vote' })).toBeInTheDocument()
  expect(within(d).getByText('Where we eat')).toBeInTheDocument()
  expect(within(d).queryByRole('button', { name: 'Edit name' })).not.toBeInTheDocument()
})

test('a drop without a name shows its address, and a colleague gets no offer to add a description', async () => {
  server({ drops: [mkDrop('lunch', { owner: bob, role: null }), other] })
  mount()
  const d = await dialog()
  expect(within(d).getByRole('heading', { level: 3, name: 'lunch' })).toBeInTheDocument()
  expect(within(d).queryByRole('button', { name: 'Edit name' })).not.toBeInTheDocument()
  expect(within(d).queryByText(/No description yet/)).not.toBeInTheDocument()
})

// Who can view: Private, Restricted and Organization, in that order. Private shows nothing more;
// sharing it brings back the invite field and the people, kept all along.
test('Who can view runs Private, Restricted, Organization, and a private drop shows no invite field or people', async () => {
  const calls = server({ drops: [mkDrop('lunch', { visibility: 'private' }), other], people: [{ email: 'bob@example.com', role: 'viewer', user: bob, addedAt: '2026-10-01T00:00:00Z' }] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const who = await within(d).findByRole('group', { name: 'Who can view' })
  expect(within(who).getAllByRole('radio').map((r) => r.closest('label')?.textContent)).toEqual(['Private', 'Restricted', 'Organization'])
  expect(within(who).getByRole('radio', { name: 'Private' })).toBeChecked()
  expect(within(d).queryByRole('combobox', { name: /Emails to invite/ })).not.toBeInTheDocument()
  expect(within(d).queryByRole('list', { name: 'People with access' })).not.toBeInTheDocument()
  await userEvent.click(within(who).getByRole('radio', { name: 'Restricted' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.body?.visibility === 'restricted')).toBe(true))
  expect(await within(d).findByRole('combobox', { name: /Emails to invite/ })).toBeInTheDocument()
  expect(within(within(d).getByRole('list', { name: 'People with access' })).getByRole('button', { name: 'Access for bob@example.com: Can view' })).toBeInTheDocument()
})

// A person's role is the app's own menu: Can view and Can edit with a check on the current one, then
// Remove access after a line.
test('a person\'s access menu changes their role and removes them', async () => {
  const calls = server({ drops: [mkDrop('lunch', { visibility: 'restricted' }), other], people: [{ email: 'bob@example.com', role: 'viewer', user: bob, addedAt: '2026-10-01T00:00:00Z' }] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const list = await within(d).findByRole('list', { name: 'People with access' })
  await userEvent.click(await within(list).findByRole('button', { name: 'Access for bob@example.com: Can view' }))
  expect(await screen.findByRole('menuitemradio', { name: 'Can view' })).toHaveAttribute('aria-checked', 'true')
  await userEvent.click(screen.getByRole('menuitemradio', { name: 'Can edit' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/people' && c.body?.role === 'editor')).toBe(true))
  // The mock server appends rather than updates, so the list may hold Bob twice now.
  await userEvent.click(within(list).getAllByRole('button', { name: /^Access for bob@example.com/ })[0])
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Remove access' }))
  await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.url === '/api/v1/drops/lunch/people/bob%40example.com')).toBe(true))
})

// The invite field: the role sits inside the field, members are suggested as you
// type from the invite list (on a restricted drop too, where none of them can open it yet), Invite waits until every entry is an address, and each one is added with the chosen role.
test('the invite field suggests colleagues, waits for valid addresses, and adds each with its role', async () => {
  const kari = { id: 'K', name: 'Kari Nordmann', email: 'kari@example.com' }
  const calls = server({ drops: [mkDrop('lunch', { visibility: 'restricted' }), other], invitable: [kari] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const field = await within(d).findByRole('combobox', { name: /Emails to invite/ })
  const invite = within(d).getByRole('button', { name: 'Share' })
  expect(invite).toBeDisabled()
  await userEvent.type(field, 'ka')
  expect(within(d).getByRole('button', { name: 'Access for the people you invite: Can view' })).toBeInTheDocument()
  await userEvent.click(await within(d).findByRole('option', { name: /Kari Nordmann/ }))
  // A picked colleague becomes a pill with its own remove button, and the field is free again.
  const pills = within(d).getByRole('list', { name: 'Addresses to invite' })
  expect(within(pills).getByRole('button', { name: 'Remove kari@example.com' })).toBeInTheDocument()
  expect(field).toHaveValue('')
  await userEvent.type(field, 'oops')
  expect(invite).toBeDisabled()
  await userEvent.type(field, '{Backspace}{Backspace}{Backspace}{Backspace}ola@example.com')
  // The role is the app's own menu, not the browser's: the current role carries the check.
  await userEvent.click(within(d).getByRole('button', { name: /^Access for the people you invite/ }))
  expect(await screen.findByRole('menuitemradio', { name: 'Can view' })).toHaveAttribute('aria-checked', 'true')
  await userEvent.click(screen.getByRole('menuitemradio', { name: 'Can edit' }))
  expect(within(d).getByRole('button', { name: 'Access for the people you invite: Can edit' })).toBeInTheDocument()
  await userEvent.click(invite)
  await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/people').map((c) => c.body)).toEqual([{ email: 'kari@example.com', role: 'editor' }, { email: 'ola@example.com', role: 'editor' }]))
  await waitFor(() => expect(field).toHaveValue(''))
})

test('Escape with suggestions open closes them and keeps the viewer', async () => {
  const kari = { id: 'K', name: 'Kari Nordmann', email: 'kari@example.com' }
  server({ drops: [mkDrop('lunch', { visibility: 'restricted' }), other], invitable: [kari] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const field = await within(d).findByRole('combobox', { name: /Emails to invite/ })
  await userEvent.type(field, 'ka')
  await within(d).findByRole('option', { name: /Kari Nordmann/ })
  await userEvent.keyboard('{Escape}')
  expect(within(d).queryByRole('option', { name: /Kari Nordmann/ })).not.toBeInTheDocument()
  expect(screen.getByRole('dialog')).toBeInTheDocument()
  expect(field).toHaveValue('ka')
})

test('a comma turns an entry into a pill, a wrong one blocks Share until its pill is removed', async () => {
  server({ drops: [mkDrop('lunch', { visibility: 'restricted' }), other] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const field = await within(d).findByRole('combobox', { name: /Emails to invite/ })
  const invite = within(d).getByRole('button', { name: 'Share' })
  await userEvent.type(field, 'ola@example.com, nope,')
  const pills = within(d).getByRole('list', { name: 'Addresses to invite' })
  expect(within(pills).getAllByRole('listitem').map((li) => li.textContent).filter(Boolean)).toEqual(['ola@example.com', 'nope'])
  expect(invite).toBeDisabled()
  await userEvent.click(within(pills).getByRole('button', { name: 'Remove nope' }))
  expect(invite).toBeEnabled()
  // Backspace in an empty field takes the last pill back out.
  await userEvent.type(field, '{Backspace}')
  expect(within(pills).queryByRole('button', { name: 'Remove ola@example.com' })).not.toBeInTheDocument()
})

// A space closes an address too, typed or pasted; a name can still be typed with its space to search.
test('a space after an address turns it into a pill, and a name with a space stays in the field', async () => {
  server({ drops: [mkDrop('lunch', { visibility: 'restricted' }), other] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const field = await within(d).findByRole('combobox', { name: /Emails to invite/ })
  expect(field).toHaveAttribute('placeholder', 'Add people by name or email')
  await userEvent.type(field, 'ola@example.com kari@example.com ')
  const pills = within(d).getByRole('list', { name: 'Addresses to invite' })
  expect(within(pills).getAllByRole('listitem').map((li) => li.textContent).filter(Boolean)).toEqual(['ola@example.com', 'kari@example.com'])
  await userEvent.type(field, 'Kari Nord')
  expect(field).toHaveValue('Kari Nord')
})

// Escape in the reply box closes the box, not the viewer: the dialog's own Escape would otherwise
// run first, on the document, and take the draft with it.
test('Escape in a reply box closes the box and keeps the viewer', async () => {
  const comment = { id: 'C1', author: bob, body: 'Lunch?', createdAt: '2026-10-01T00:00:00Z', parentId: null, replies: [], mentions: [], reactions: [], version: null, resolved: null, via: null }
  server({ comments: [comment] })
  mount()
  const d = await dialog()
  await userEvent.click(await within(d).findByRole('button', { name: 'Reply to Bob Berg' }))
  await userEvent.type(within(d).getByRole('textbox', { name: 'Reply to Bob Berg' }), 'draft{Escape}')
  expect(within(d).queryByRole('textbox', { name: 'Reply to Bob Berg' })).not.toBeInTheDocument()
  expect(screen.getByRole('dialog', { name: 'lunch.drop.example.com' })).toBeInTheDocument()
})

// A refetch of the drop is not a new door: the focus stays where the reader put it.
test('a refetch of the drop leaves the focus where the reader put it', async () => {
  const calls = server()
  mount('/drops/lunch#keep')
  const d = await dialog()
  const week = await within(d).findByRole('radio', { name: '7 days' })
  await waitFor(() => expect(d.querySelector('[data-section="keep"]')).toHaveFocus())
  await userEvent.click(week)
  await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.body?.retention === '7d')).toBe(true))
  await waitFor(() => expect(calls.filter((c) => c.method === 'GET' && c.url === '/api/v1/drops/lunch').length).toBeGreaterThan(1))
  await new Promise((r) => setTimeout(r, 120))
  expect(document.activeElement).toBe(within(d).getByRole('radio', { name: '7 days' }))
})

// A door works every time, also after the reader has moved between the tabs by hand.
test('Add one opens Settings at the name, and again after the reader went back to Comments', async () => {
  server({ drops: [mkDrop('lunch', { name: 'Lunch vote' }), other] })
  mount()
  const d = await dialog()
  await userEvent.click(within(d).getByRole('button', { name: /Add one/ }))
  expect(within(d).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
  await waitFor(() => expect(within(d).getByRole('textbox', { name: 'Name' })).toHaveFocus())
  await userEvent.click(within(d).getByRole('tab', { name: /^Comments/ }))
  await userEvent.click(within(d).getByRole('button', { name: /Add one/ }))
  expect(within(d).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
})

// Who owns the drop and when it changed are under the name in the panel, not in the header. The
// reader's own role is not there: an editor finds it under Who can view.
test('the panel names the owner under the name, without the reader\'s role', async () => {
  server({ drops: [mkDrop('lunch', { owner: bob, role: 'editor' }), other] })
  mount()
  const d = await dialog()
  const owner = within(d).getByRole('link', { name: 'Bob Berg' })
  expect(owner).toHaveAttribute('href', '/users/B')
  // The owner line comes after the description.
  const line = owner.parentElement as HTMLElement
  expect(line.previousElementSibling?.tagName).toBe('P')
  expect(line).not.toHaveTextContent(/Editor|Viewer/)
  expect(d.querySelector('header')).not.toHaveTextContent(/Bob|Editor/)
})

// An editor may not change who can view, and may not read the people list, so Who can view shows
// the line and the two people the reader knows of: the owner and themself, read only.
test('Who can view shows an editor the owner and themself, read only, without asking for the people', async () => {
  const calls = server({ drops: [mkDrop('lunch', { owner: bob, role: 'editor', visibility: 'restricted' }), other] })
  mount('/drops/lunch#settings')
  const d = await dialog()
  const list = await within(d).findByRole('list', { name: 'People with access' })
  const rows = within(list).getAllByRole('listitem')
  expect(rows.map((r) => r.textContent)).toEqual([expect.stringMatching(/^Bob Berg.*Owner$/), expect.stringMatching(/^You.*Can edit$/)])
  expect(within(d).getByText(/Only the owner or an admin changes who can view it/)).toBeInTheDocument()
  expect(within(d).queryByRole('group', { name: 'Who can view' })).not.toBeInTheDocument()
  expect(within(list).queryByRole('combobox')).not.toBeInTheDocument()
  expect(calls.some((c) => c.url === '/api/v1/drops/lunch/people')).toBe(false)
})

// Going to the Name field focuses it, and focus scrolls every scrollable ancestor to show it. A panel
// that is not positioned lets an absolutely positioned child (every sr-only label, the Versions
// table's "Actions" among them) escape it and size the window instead, which made the window
// scrollable and focus slid its header out of view. Each panel is the containing block of what it
// holds, and the window clips rather than hides, so code cannot scroll it either.
test('the panels hold their own positioned children, and the window cannot be scrolled', async () => {
  server()
  mount('/drops/lunch#name')
  const d = await dialog()
  expect(d).toHaveClass('overflow-clip')
  expect(d).not.toHaveClass('overflow-hidden')
  for (const panel of within(d).getAllByRole('tabpanel', { hidden: true })) expect(panel).toHaveClass('relative')
})

// #name focuses the field and brings its whole section to the top, heading included, rather than
// the field alone, which left the "Name" heading cut off above it.
test('#name scrolls the Name section to the top and focuses its field without scrolling again', async () => {
  const scrolled: Element[] = []
  const original = Element.prototype.scrollIntoView
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this)
  }
  try {
    server()
    mount('/drops/lunch#name')
    const d = await dialog()
    const field = await within(d).findByRole('textbox', { name: 'Name' })
    await waitFor(() => expect(field).toHaveFocus())
    await waitFor(() => expect(scrolled.at(-1)).toBe(field.closest('[data-section="name"]')))
  } finally {
    Element.prototype.scrollIntoView = original
  }
})

// A notification opens the viewer at its comment: the comment is highlighted and its check has the
// focus, not the comment box at the end of the thread.
test('#comment-<id> opens the comment, not the comment box', async () => {
  const c1 = { id: 'C1', author: bob, body: 'Make March blue', createdAt: '2026-10-01T00:00:00Z', parentId: null, replies: [], version: null, resolved: null, via: null, changeRequest: true, mentions: [], reactions: [] }
  const c2 = { ...c1, id: 'C2', body: 'Another' }
  server({ comments: [c1, c2] })
  mount('/drops/lunch#comment-C1')
  const d = await dialog()
  const card = (await within(d).findByText('Make March blue')).closest('li')!
  await waitFor(() => expect(card).toHaveAttribute('data-highlight', 'true'))
  await waitFor(() => expect(within(card).getByRole('button', { name: "Resolve Bob Berg's comment" })).toHaveFocus())
})

test('#comments still focuses the comment box', async () => {
  server({ comments: [] })
  mount('/drops/lunch#comments')
  const d = await dialog()
  await waitFor(() => expect(d.querySelector('[data-comment-box]')).toHaveFocus())
})

test('a malformed #comment- link opens the viewer rather than breaking the page', async () => {
  server({ comments: [] })
  mount('/drops/lunch#comment-%E0%A4%A')
  expect(await dialog()).toBeInTheDocument()
})

test('#comment-<id> on a resolved comment opens it and focuses Reopen', async () => {
  const c1 = { id: 'C1', author: bob, body: 'Make March blue', createdAt: '2026-10-01T00:00:00Z', parentId: null, replies: [], version: null, via: null, changeRequest: true, mentions: [], reactions: [],
    resolved: { by: bob, at: '2026-10-02T00:00:00Z', version: 3 } }
  server({ comments: [c1] })
  mount('/drops/lunch#comment-C1')
  const d = await dialog()
  const card = (await within(d).findByText('Make March blue')).closest('li')!
  await waitFor(() => expect(within(card).getByRole('button', { name: "Reopen Bob Berg's comment" })).toHaveFocus())
})

const march = { path: '/', selector: '#march', tag: 'p', text: 'March', box: { x: 0.1, y: 20, w: 0.5, h: 18 }, width: 900 }
// The hint's Esc is a key chip, so the words are matched on the status line as a whole.
const hintText = 'Click the part you mean · Esc to stop'
const hint = (_: string, el: Element | null) => el?.getAttribute('role') === 'status' && el.textContent === hintText
const lastMode = () => bridge.modes[bridge.modes.length - 1]

describe('comment on page', () => {
  // Design 2026-10-24 section 16: the pin icon in the comment box picks a spot on the website; a pick
  // attaches it, and the comment is written in the comment box like any other.
  // Closed, the comment box is one line with only Post; Pin to page shows once it is open, so the
  // box is focused first when it is closed.
  const pinIcon = (d: HTMLElement) => {
    if (!within(d).queryByRole('button', { name: 'Pin to page' })) act(() => within(d).getByRole('textbox', { name: 'Add a comment' }).focus())
    return within(d).getByRole('button', { name: 'Pin to page' })
  }

  test('under 760px a pick made with Settings open moves the panel to Comments, where the spot waits in the box', async () => {
    viewport(false)
    server()
    mount()
    const d = await dialog()
    await userEvent.click(within(d).getByRole('tab', { name: 'Settings' }))
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    expect(await within(d).findByRole('tab', { name: /^Comments/ })).toHaveAttribute('aria-selected', 'true')
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    await waitFor(() => expect(within(d).getByRole('textbox', { name: 'Add a comment' })).toHaveFocus())
  })

  test('a pick that arrives after picking stopped is not attached, and the frame is told again to stop', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    await userEvent.keyboard('m')
    bridge.modes = []
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
    expect(pinIcon(d)).toHaveAttribute('data-state', 'off')
    expect(lastMode()).toBe(false)
  })

  test('a spot picked while the last post is still sending stays attached when that post lands', async () => {
    let land = () => {}
    server({ holdPost: new Promise<void>((r) => (land = r)) })
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    await userEvent.type(await within(d).findByRole('textbox', { name: 'Add a comment' }), 'First')
    await userEvent.click(within(d).getByRole('button', { name: 'Post' }))
    await userEvent.click(within(d).getByRole('button', { name: 'Remove the spot' }))
    await userEvent.click(within(d).getByRole('button', { name: 'Pin to page' }))
    act(() => bridge.picked?.({ anchor: { ...march, selector: '#april', text: 'April' }, at: { left: 10, top: 40 } }))
    expect(within(d).getByText('"April"')).toBeInTheDocument()
    await act(async () => land())
    await waitFor(() => expect(within(d).getByRole('textbox', { name: 'Add a comment' })).toHaveValue(''))
    expect(within(d).getByText('"April"')).toBeInTheDocument()
  })

  test('there is no Comment on page button in the header', async () => {
    server()
    mount()
    const d = await dialog()
    expect(within(d).queryByRole('button', { name: 'Comment on page' })).not.toBeInTheDocument()
  })

  test('the pin icon starts picking and shows the hint, and a second click stops', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.click(pinIcon(d))
    expect(pinIcon(d)).toHaveAttribute('data-state', 'picking')
    expect(within(d).getByText(hint)).toBeInTheDocument()
    expect(lastMode()).toBe(true)
    await userEvent.click(pinIcon(d))
    expect(pinIcon(d)).toHaveAttribute('data-state', 'off')
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    expect(lastMode()).toBe(false)
  })

  test('M toggles picking, and od:key m from the frame does too', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    expect(within(d).getByText(hint)).toBeInTheDocument()
    act(() => bridge.key?.('m'))
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
  })

  test('under 760px a pick attaches the spot: the panel opens, the box takes the focus and names the spot, and Post sends it', async () => {
    viewport(false)
    const calls = server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('p')
    // The panel slides out before it leaves the page.
    await waitFor(() => expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument())
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    const box = await within(d).findByRole('textbox', { name: 'Add a comment' })
    await waitFor(() => expect(box).toHaveFocus())
    // The spot takes the pin icon's place in the box's corner.
    expect(within(d).getByText('"March"')).toBeInTheDocument()
    expect(within(d).queryByRole('button', { name: 'Pin to page' })).not.toBeInTheDocument()
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    await userEvent.type(box, 'Make March blue')
    await userEvent.click(within(d).getByRole('button', { name: 'Post' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/comments')?.body).toEqual({ body: 'Make March blue', anchor: march }))
    await waitFor(() => expect(pinIcon(d)).toHaveAttribute('data-state', 'off'))
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
  })

  test('a change request with a spot posts both', async () => {
    viewport(false)
    const calls = server()
    mount()
    const d = await dialog()
    await userEvent.click(pinIcon(d))
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    await userEvent.type(within(d).getByRole('textbox', { name: 'Add a comment' }), 'Too dark')
    await userEvent.click(within(d).getByRole('button', { name: 'Change request' }))
    await userEvent.click(within(d).getByRole('button', { name: 'Post' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/comments')?.body).toEqual({ body: 'Too dark', anchor: march, changeRequest: true }))
  })

  test('the chip removes the spot and brings the pin icon back; M picks another spot', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.click(pinIcon(d))
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    await userEvent.click(within(d).getByRole('button', { name: 'Remove the spot' }))
    expect(pinIcon(d)).toHaveAttribute('data-state', 'off')
    expect(within(d).getByRole('textbox', { name: 'Add a comment' })).toHaveFocus()
    expect(lastMode()).toBe(false)
    await userEvent.click(pinIcon(d))
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    act(() => bridge.key?.('m'))
    expect(pinIcon(d)).toHaveAttribute('data-state', 'picking')
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
    expect(lastMode()).toBe(true)
  })

  test('Esc stops picking, then drops the spot, then closes the viewer, from the dashboard and from the frame', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    await userEvent.keyboard('{Escape}')
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    expect(screen.getByRole('dialog', { name: 'lunch.drop.example.com' })).toBeInTheDocument()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    act(() => bridge.key?.('Escape'))
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
    expect(screen.getByRole('dialog', { name: 'lunch.drop.example.com' })).toBeInTheDocument()
    act(() => bridge.key?.('Escape'))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  test('the pin icon is unusable, with a tooltip saying why, when the drop cannot take comments on the page or a version is previewed', async () => {
    bridge.available = false
    server()
    const first = mount()
    const d = await dialog()
    expect(pinIcon(d)).toHaveAttribute('aria-disabled', 'true')
    await userEvent.hover(pinIcon(d))
    expect(await screen.findByRole('tooltip')).toHaveTextContent("This drop can't take comments on the page")
    await userEvent.click(pinIcon(d))
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    first.unmount()

    bridge.available = true
    server({ drops: [{ ...lunch, waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV, oldV] })
    mount()
    const d2 = await dialog()
    await userEvent.click(pinIcon(d2))
    const need = await within(d2).findByRole('region', { name: 'Needs you' })
    await userEvent.click(within(need).getByRole('link', { name: 'Preview' }))
    const banner = await within(d2).findByText((_, el) => el?.tagName === 'SPAN' && el.textContent === "v4 is not published. It uses this drop's live data and assets.")
    // The banner sits under the address bar, over the page it is about.
    expect(within(d2).getByRole('button', { name: 'Reload' }).compareDocumentPosition(banner) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(within(d2).queryByText(hint)).not.toBeInTheDocument()
    expect(pinIcon(d2)).toHaveAttribute('aria-disabled', 'true')
  })

  test('picking and the spot end when the frame stops answering, and do not come back by themselves', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    expect(within(d).getByText(hint)).toBeInTheDocument()
    bridge.available = false
    await userEvent.keyboard('p')
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    bridge.available = true
    await userEvent.keyboard('p')
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
  })

  test('moving to another drop stops picking', async () => {
    server()
    mount()
    await dialog()
    await userEvent.keyboard('m')
    expect(screen.getByText(hint)).toBeInTheDocument()
    await userEvent.keyboard('{ArrowRight}')
    const next = await screen.findByRole('dialog', { name: 'other.drop.example.com' })
    expect(within(next).queryByText(hint)).not.toBeInTheDocument()
    expect(lastMode()).toBe(false)
  })

  test('a pin clicked in the frame highlights its comment', async () => {
    const pinnedC = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1 }
    server({ comments: [pinnedC] })
    mount()
    const d = await dialog()
    const card = (await within(d).findByText('Make March blue')).closest('li')!
    expect(card).toHaveAttribute('data-highlight', 'false')
    act(() => bridge.clicked?.('C1'))
    // The pin's card shows the same words beside the pin, so the thread's own card is looked at.
    await waitFor(() => expect(card).toHaveAttribute('data-highlight', 'true'))
  })

  test('a chip for a page that never answers brings the frame back and says the spot is gone', async () => {
    const away = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'On the about page', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: { ...march, path: '/about' }, number: 1 }
    server({ comments: [away] })
    mount()
    const d = await dialog()
    await userEvent.click(await within(d).findByRole('button', { name: /^Show #1 on / }))
    expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://lunch.drop.example.com/about')
    bridge.available = false
    await userEvent.keyboard('p')
    bridge.available = true
    await userEvent.keyboard('p')
    expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://lunch.drop.example.com')
    expect(await within(d).findByText('Its spot is no longer on the page.')).toBeInTheDocument()
  })

  test('a page that did not answer is tried again after a new version goes live', async () => {
    const away = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'On the about page', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: { ...march, path: '/about' }, number: 1 }
    const live = { ...lunch }
    server({ comments: [away], drops: [live, other] })
    mount()
    const d = await dialog()
    await userEvent.click(await within(d).findByRole('button', { name: /^Show #1 on / }))
    bridge.available = false
    await userEvent.keyboard('p')
    bridge.available = true
    await userEvent.keyboard('p')
    expect(await within(d).findByText('Its spot is no longer on the page.')).toBeInTheDocument()
    live.currentDeploy = { ...lunch.currentDeploy!, id: 'D5', version: 5 }
    await userEvent.click(within(d).getByRole('button', { name: /^Like lunch/ }))
    await waitFor(() => expect(within(d).queryByText('Its spot is no longer on the page.')).not.toBeInTheDocument())
    expect(within(d).getByRole('button', { name: /^Show #1 on / })).toBeInTheDocument()
  })

  test('back to live after a preview shows the front page, not a page a chip moved to', async () => {
    const away = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'On the about page', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: { ...march, path: '/about' }, number: 1 }
    server({ comments: [away], drops: [{ ...lunch, waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV, oldV] })
    mount()
    const d = await dialog()
    await userEvent.click(await within(d).findByRole('button', { name: /^Show #1 on / }))
    expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://lunch.drop.example.com/about')
    const need = await within(d).findByRole('region', { name: 'Needs you' })
    await userEvent.click(within(need).getByRole('link', { name: 'Preview' }))
    await userEvent.click(await within(d).findByRole('button', { name: 'Back to published' }))
    expect(within(d).getByTitle('lunch website')).toHaveAttribute('src', 'https://lunch.drop.example.com')
  })

  test('moving the frame to another page drops the attached spot', async () => {
    const away = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'On the about page', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: { ...march, path: '/about' }, number: 1 }
    server({ comments: [away] })
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    await userEvent.click(await within(d).findByRole('button', { name: /^Show #1 on / }))
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
  })

  const lastPins = () => bridge.pins[bridge.pins.length - 1]?.map((p) => ({ id: p.id, resolved: p.resolved }))

  test('pins reach the frame with the panel closed', async () => {
    localStorage.setItem('od.viewer.panel', 'false')
    const pinnedC = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1 }
    server({ comments: [pinnedC] })
    mount()
    const d = await dialog()
    expect(within(d).queryByRole('complementary', { name: 'Details' })).not.toBeInTheDocument()
    await waitFor(() => expect(lastPins()).toEqual([{ id: 'C1', resolved: false }]))
  })

  test('closing the panel takes resolved pins off the page', async () => {
    const zed = { id: 'Z', email: 'zed@example.com', name: 'Zed' }
    const open = { id: 'C1', author: zed, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1, changeRequest: true }
    const done = { ...open, id: 'C2', body: 'Make April green', number: 2, anchor: { ...march, selector: '#april' }, resolved: { by: zed, at: new Date().toISOString(), version: null } }
    server({ comments: [open, done] })
    mount()
    const d = await dialog()
    await userEvent.click(await within(d).findByRole('button', { name: /^Open resolved comment/ }))
    await waitFor(() => expect(lastPins()).toEqual([{ id: 'C1', resolved: false }, { id: 'C2', resolved: true }]))
    await userEvent.keyboard('p')
    await waitFor(() => expect(lastPins()).toEqual([{ id: 'C1', resolved: false }]), { timeout: 2000 })
  })

  test('a route change in the page drops an attached spot', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    expect(await within(d).findByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    bridge.modes = []
    act(() => bridge.navigated?.())
    await waitFor(() => expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument())
    expect(lastMode()).toBe(false)
  })

  test('a second click on the same pin brings its comment into view again', async () => {
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    const pinnedC = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1 }
    server({ comments: [pinnedC] })
    mount()
    const d = await dialog()
    await within(d).findByText('Make March blue')
    act(() => bridge.clicked?.('C1'))
    await waitFor(() => expect(scroll).toHaveBeenCalledTimes(1))
    act(() => bridge.clicked?.('C1'))
    await waitFor(() => expect(scroll).toHaveBeenCalledTimes(2))
    delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView
  })})

// A draft is its uploader's: on a colleague's drop the uploader gets the draft card and the header pill,
// and the time card stays the owner's.
test('the reader\'s own draft on a colleague\'s drop gets the draft card, not the time card, and no pill in the address bar', async () => {
  server({ drops: [{ ...mkDrop('lunch', { owner: bob, role: 'editor', expiresAt: inHours(30), currentDeploy: lunch.currentDeploy }), waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV] })
  mount()
  const d = await dialog()
  const need = await within(d).findByRole('region', { name: 'Needs you' })
  expect(need).toHaveTextContent('Draft v4')
  expect(need).not.toHaveTextContent('left')
  expect(within(d.querySelector('header') as HTMLElement).queryByText('Draft v4')).not.toBeInTheDocument()
})

describe('the toolbar over the website', () => {
  const toolbar = (d: HTMLElement) => within(d).getByRole('toolbar', { name: 'Drop tools' })
  const pinTool = (d: HTMLElement) => within(toolbar(d)).getByRole('button', { name: 'Pin a comment' })

  test('holds the widths, which are no longer in the header', async () => {
    server()
    mount()
    const d = await dialog()
    expect(within(toolbar(d)).getByRole('group', { name: 'Width' })).toBeInTheDocument()
    expect(within(d.querySelector('header') as HTMLElement).queryByRole('group', { name: 'Width' })).not.toBeInTheDocument()
  })

  test('choosing Phone narrows the frame', async () => {
    server()
    mount()
    const d = await dialog()
    const wrapper = within(d).getByTitle('lunch website').parentElement as HTMLElement
    expect(wrapper).toHaveClass('w-full')
    await userEvent.click(within(toolbar(d)).getByRole('button', { name: 'Phone' }))
    expect(wrapper).toHaveClass('w-[390px]')
    // The frame eases to its new width, and does not for someone who asked for less motion.
    expect(wrapper).toHaveClass('transition-[width]', 'motion-reduce:transition-none')
    expect(within(toolbar(d)).getByRole('button', { name: 'Phone' })).toHaveAttribute('aria-pressed', 'true')
  })

  test('Pin a comment starts picking, shows the hint in the toolbar, and keeps the focus', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.click(pinTool(d))
    expect(lastMode()).toBe(true)
    expect(within(toolbar(d)).getByRole('status')).toHaveTextContent(hintText)
    expect(pinTool(d)).toHaveAttribute('aria-pressed', 'true')
    expect(pinTool(d)).toHaveFocus()
  })

  test('Esc stops picking before it closes the viewer', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.click(pinTool(d))
    await userEvent.keyboard('{Escape}')
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(pinTool(d)).toHaveAttribute('aria-pressed', 'false')
  })

  test('a pick from the toolbar attaches the spot to the comment box', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.click(pinTool(d))
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    expect(await within(d).findByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
  })

  test('is disabled, with the reason, while a version is previewed', async () => {
    server({ drops: [{ ...lunch, waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV, oldV] })
    mount()
    const d = await dialog()
    const need = await within(d).findByRole('region', { name: 'Needs you' })
    await userEvent.click(within(need).getByRole('link', { name: 'Preview' }))
    await waitFor(() => expect(pinTool(d)).toHaveAttribute('aria-disabled', 'true'))
    await userEvent.hover(pinTool(d))
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Pinning is available once published')
    await userEvent.click(pinTool(d))
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
  })

  test('is disabled when the page does not answer', async () => {
    bridge.available = false
    server()
    mount()
    const d = await dialog()
    expect(pinTool(d)).toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(pinTool(d))
    expect(within(d).queryByText(hint)).not.toBeInTheDocument()
  })

  test('comes before the website in the tab order, so the keyboard does not cross the whole page to reach it', async () => {
    server()
    mount()
    const d = await dialog()
    const frame = within(d).getByTitle('lunch website')
    expect(toolbar(d).compareDocumentPosition(frame) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  test('is pinned to the stage, not inside the frame, so a frame taller than a small screen cannot hide it', async () => {
    server()
    mount()
    const d = await dialog()
    const wrapper = within(d).getByTitle('lunch website').parentElement as HTMLElement
    expect(wrapper).toHaveClass('overflow-hidden')
    expect(wrapper.contains(toolbar(d))).toBe(false)
  })

  test('a drop with nothing published has no toolbar', async () => {
    server({ drops: [mkDrop('lunch', { currentDeploy: null }), other] })
    mount()
    const d = await dialog()
    expect(d).toHaveTextContent('Nothing is published yet.')
    expect(within(d).queryByRole('toolbar')).not.toBeInTheDocument()
  })
})

// #delete is the door Delete… in a drop's menu opens: Settings, at Delete this drop, the question
// asked and the field for the name focused.
test('#delete opens Settings with the delete confirmation asked and its field focused', async () => {
  server()
  mount('/drops/lunch#delete')
  const d = await dialog()
  const field = await within(d).findByRole('textbox', { name: 'Type lunch to confirm' })
  expect(within(d).getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
  await waitFor(() => expect(field).toHaveFocus())
})

describe('the box at the spot', () => {
  // Send takes no press for 300 ms after the box appears or moves: it is pressed once it has settled.
  const send = async (box: HTMLElement) => {
    const button = within(box).getByRole('button', { name: 'Send' })
    await waitFor(() => expect(button).not.toHaveAttribute('aria-disabled'))
    await userEvent.click(button)
  }
  const pick = (anchor = march) => act(() => bridge.picked?.({ anchor, at: { left: 10, top: 20 } }))
  const boxAt = (d: HTMLElement) => within(d).findByRole('dialog', { name: 'Comment on the page' })
  const noBox = (d: HTMLElement) => waitFor(() => expect(within(d).queryByRole('dialog', { name: 'Comment on the page' })).not.toBeInTheDocument())
  const closePanel = async (d: HTMLElement) => {
    await userEvent.keyboard('p')
    await waitFor(() => expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument())
  }
  const lastTrack = () => bridge.tracks[bridge.tracks.length - 1]

  test('an older pin script can post one spot without offering grouping in either composer', async () => {
    bridge.groups = false
    const calls = server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    expect(within(d).queryByText('Shift-click to group')).toBeNull()
    pick()
    const box = await boxAt(d)
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    expect(within(d).queryAllByRole('button', { name: 'Add another spot' })).toHaveLength(0)
    await userEvent.type(within(box).getByRole('textbox'), 'Keep this spot')
    await send(box)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.url.endsWith('/comments'))?.body)
      .toEqual({ body: 'Keep this spot', anchor: march }))
    await noBox(d)
  })

  test('grouping keeps the draft, undoes a toggle and posts the chosen spots once', async () => {
    const calls = server()
    mount()
    const d = await dialog()
    const april = { ...march, selector: '#april', text: 'April' }
    await userEvent.keyboard('m')
    expect(within(d).getByText('Shift-click to group')).toBeInTheDocument()
    pick()
    const box = within(await boxAt(d))
    await userEvent.type(box.getByRole('textbox'), 'Align the headings')
    await userEvent.click(box.getByRole('button', { name: 'Add another spot' }))
    await noBox(d)
    const tools = within(within(d).getByRole('toolbar', { name: 'Drop tools' }))
    const action = (name: string) => tools.getByRole('button', { name })
    expect(action('Undo selection')).toBeDisabled()
    pick()
    expect(action('Done selecting')).toBeDisabled()
    await userEvent.click(action('Undo selection'))
    pick(april)
    expect(tools.getByRole('status')).toHaveTextContent('2 spots')
    await userEvent.click(action('Done selecting'))
    const restored = within(await boxAt(d))
    expect(restored.getByRole('textbox')).toHaveValue('Align the headings')
    await userEvent.click(restored.getByRole('button', { name: 'Edit spots' }))
    pick()
    await userEvent.keyboard('{Escape}')
    const back = await boxAt(d)
    expect(within(back).getByText('2 spots')).toBeVisible()
    await send(back)
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && c.url.endsWith('/comments')).map((c) => c.body))
      .toEqual([{ body: 'Align the headings', anchor: { ...march, additional: [april] } }]))
    await noBox(d)
  })

  test('Shift-click cannot extend a pin that is already sending', async () => {
    let land = () => {}
    server({ holdPost: new Promise<void>((r) => (land = r)) })
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    pick()
    const box = await boxAt(d)
    await userEvent.type(within(box).getByRole('textbox'), 'First')
    await send(box)
    await waitFor(() => expect(within(box).getByRole('button', { name: 'Add another spot' })).toBeDisabled())
    act(() => bridge.picked?.({ anchor: { ...march, selector: '#april' }, shift: true, at: { left: 10, top: 20 } }))
    await act(async () => land())
    await noBox(d)
    expect(within(d).queryByRole('button', { name: 'Done selecting' })).toBeNull()
  })

  test('Shift-click starts grouping, limits a group to eight and a move clears every spot', async () => {
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, shift: true, at: { left: 10, top: 20 } }))
    const tools = within(within(d).getByRole('toolbar', { name: 'Drop tools' }))
    expect(tools.getByRole('status')).toHaveTextContent('1 spot')
    pick({ ...march, selector: '#away', path: '/away' })
    expect(tools.getByRole('status')).toHaveTextContent('1 spot')
    for (let i = 0; i < 8; i++) pick({ ...march, selector: '#month-' + i })
    expect(tools.getByRole('status')).toHaveTextContent('8 spots')
    pick()
    expect(tools.getByRole('status')).toHaveTextContent('7 spots')
    act(() => bridge.navigated?.())
    expect(lastMode()).toBe(false)
    expect(within(d).queryByRole('button', { name: 'Done selecting' })).toBeNull()
    await noBox(d)
  })

  test('a pick opens the box at the spot and leaves a closed panel closed', async () => {
    const calls = server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    const box = await boxAt(d)
    const field = within(box).getByRole('textbox', { name: 'Your comment' })
    await waitFor(() => expect(field).toHaveFocus())
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
    // The box is placed by the draft pin, which the frame is asked to report.
    expect(lastTrack()).toBe('draft')
    await userEvent.type(field, 'Make March blue')
    await send(box)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/comments')?.body).toEqual({ body: 'Make March blue', anchor: march }))
    await noBox(d)
    expect(lastTrack()).toBeNull()
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
  })

  test("with the panel open, both boxes show what is typed in either, and the sidebar's shows the chip", async () => {
    server()
    mount()
    const d = await dialog()
    const side = await within(d).findByRole('textbox', { name: 'Add a comment' })
    await userEvent.type(side, 'Written first')
    act(() => bridge.key?.('m'))
    pick()
    const box = await boxAt(d)
    const field = within(box).getByRole('textbox', { name: 'Your comment' })
    expect(field).toHaveValue('Written first')
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    await userEvent.type(field, ', then at the spot')
    expect(side).toHaveValue('Written first, then at the spot')
    await userEvent.type(side, '!')
    expect(field).toHaveValue('Written first, then at the spot!')
    // The chip's × drops the spot, and the box with it; the text stays.
    await userEvent.click(within(d).getByRole('button', { name: 'Remove the spot' }))
    await noBox(d)
    expect(side).toHaveValue('Written first, then at the spot!')
  })

  test('M while a box is open picks again and keeps the text', async () => {
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    await userEvent.type(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' }), 'Kept')
    act(() => bridge.key?.('m'))
    await noBox(d)
    expect(lastMode()).toBe(true)
    expect(within(d).getByText(hint)).toBeInTheDocument()
    pick({ ...march, selector: '#april', text: 'April' })
    const again = within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' })
    expect(again).toHaveValue('Kept')
    expect(again).toHaveAttribute('placeholder', 'Comment on "April"')
  })

  test('Esc in the box drops the spot and keeps the viewer open and the text', async () => {
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    await userEvent.type(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' }), 'Kept')
    await userEvent.keyboard('{Escape}')
    await noBox(d)
    expect(d).toBeInTheDocument()
    await userEvent.keyboard('p')
    expect(await within(d).findByRole('textbox', { name: 'Add a comment' })).toHaveValue('Kept')
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
  })

  test('a page change with text in the box drops the spot, keeps the text and opens the panel on Comments', async () => {
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    await userEvent.type(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' }), 'Do not lose me')
    act(() => bridge.navigated?.())
    await noBox(d)
    expect(await within(d).findByRole('textbox', { name: 'Add a comment' })).toHaveValue('Do not lose me')
    expect(within(d).queryByRole('button', { name: 'Remove the spot' })).not.toBeInTheDocument()
  })

  test('a page change with an empty box drops the spot and leaves a closed panel closed', async () => {
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    await boxAt(d)
    act(() => bridge.navigated?.())
    await noBox(d)
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
  })

  test("below 760px a pick opens the panel's box and no box at the spot", async () => {
    viewport(false)
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    const side = await within(d).findByRole('textbox', { name: 'Add a comment' })
    await waitFor(() => expect(side).toHaveFocus())
    expect(within(d).getByText('"March"')).toBeInTheDocument()
    expect(within(d).queryByRole('dialog', { name: 'Comment on the page' })).not.toBeInTheDocument()
    expect(bridge.tracks).not.toContain('draft')
  })

  test('crossing below 760px with a box open closes it and keeps the text and the spot', async () => {
    const resize = viewport(true)
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    pick()
    await userEvent.type(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' }), 'Still here')
    resize(false)
    await noBox(d)
    expect(lastTrack()).toBeNull()
    expect(within(d).getByRole('textbox', { name: 'Add a comment' })).toHaveValue('Still here')
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    // Wide again, the box is back at its spot.
    resize(true)
    expect(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' })).toHaveValue('Still here')
  })

  test('a second pick while a send is pending keeps the new spot when the first post lands', async () => {
    let land = () => {}
    server({ holdPost: new Promise<void>((r) => (land = r)) })
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    const first = await boxAt(d)
    await userEvent.type(within(first).getByRole('textbox', { name: 'Your comment' }), 'First')
    await send(first)
    act(() => bridge.key?.('m'))
    pick({ ...march, selector: '#april', text: 'April' })
    expect(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' })).toHaveAttribute('placeholder', 'Comment on "April"')
    await act(async () => land())
    await waitFor(() => expect(within(d).getByRole('dialog', { name: 'Comment on the page' }).querySelector('textarea')).toHaveValue(''))
    expect(within(d).getByRole('textbox', { name: 'Your comment' })).toHaveAttribute('placeholder', 'Comment on "April"')
  })

  test('one comment is sent once: while the box at the spot is sending, the sidebar cannot post it too', async () => {
    let land = () => {}
    const calls = server({ holdPost: new Promise<void>((r) => (land = r)) })
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    pick()
    const box = await boxAt(d)
    await userEvent.type(within(box).getByRole('textbox', { name: 'Your comment' }), 'Only once')
    await send(box)
    const post = within(d).getByRole('button', { name: 'Post' })
    expect(post).toBeDisabled()
    await userEvent.click(post)
    await act(async () => land())
    await noBox(d)
    expect(calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/drops/lunch/comments')).toHaveLength(1)
  })

  test('crossing below 760px with a box open and the panel closed opens the sheet, so the text and the spot are seen', async () => {
    const resize = viewport(true)
    server()
    mount()
    const d = await dialog()
    await closePanel(d)
    await userEvent.keyboard('m')
    pick()
    await userEvent.type(within(await boxAt(d)).getByRole('textbox', { name: 'Your comment' }), 'Still here')
    resize(false)
    await noBox(d)
    expect(await within(d).findByRole('textbox', { name: 'Add a comment' })).toHaveValue('Still here')
    expect(within(d).getByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
  })

  test('no box while the frame has not said where the draft pin is', async () => {
    bridge.rect = null
    server()
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    pick()
    expect(await within(d).findByRole('button', { name: 'Remove the spot' })).toBeInTheDocument()
    expect(within(d).queryByRole('dialog', { name: 'Comment on the page' })).not.toBeInTheDocument()
    bridge.rect = { left: 10, top: 10, width: 26, height: 26 }
  })
})

describe('the card at a pin', () => {
  const pinned = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1, changeRequest: false, editedAt: null }
  const cardOf = (d: HTMLElement) => within(d).findByRole('dialog', { name: 'Comment 1 from Zed' })
  const noCard = (d: HTMLElement) => waitFor(() => expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument())
  const settle = (ms: number) => act(() => new Promise<void>((r) => setTimeout(r, ms)))
  const closePanel = async (d: HTMLElement) => {
    await within(d).findByText('Make March blue')
    await userEvent.keyboard('p')
    await waitFor(() => expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument())
  }
  const lastTrack = () => bridge.tracks[bridge.tracks.length - 1]
  // The thread is read, and its pins sent to the frame, before a pin can be hovered.
  const ready = () => waitFor(() => expect(bridge.pins[bridge.pins.length - 1]?.map((p) => p.id)).toEqual(['C1']))

  test('hovering a pin opens its card with the panel closed', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.hover('C1'))
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
    const card = await cardOf(d)
    expect(within(card).getByText('Make March blue')).toBeInTheDocument()
    // The card is placed by its pin, which the frame is asked to report.
    expect(lastTrack()).toBe('C1')
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
    // The pointer gone from both, it closes and the frame stops reporting.
    act(() => bridge.hover(null))
    await noCard(d)
    expect(lastTrack()).toBeNull()
  })

  test('a tap on a pin opens its card held open', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.clicked?.('C1', false))
    const card = await cardOf(d)
    await settle(400)
    expect(card).toBeInTheDocument()
    // A mouse or touch press does not move the keyboard's focus.
    expect(card.contains(document.activeElement)).toBe(false)
    // A press on the page closes it.
    act(() => bridge.press?.())
    await noCard(d)
  })

  test('a pin pressed from the keyboard puts the focus in the reply box, and Esc hands it back to the pin', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.clicked?.('C1', true))
    const card = await cardOf(d)
    await waitFor(() => expect(within(card).getByRole('textbox', { name: 'Reply to Zed' })).toHaveFocus())
    await userEvent.keyboard('{Escape}')
    await noCard(d)
    expect(bridge.refocused).toEqual(['C1'])
    // The viewer itself stays open, and the pin's focus does not open the card again.
    act(() => bridge.hover('C1'))
    await settle(300)
    expect(d).toBeInTheDocument()
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
  })

  test('Esc pressed in the frame closes the card before the viewer', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await cardOf(d)
    act(() => bridge.key?.('Escape'))
    await noCard(d)
    expect(d).toBeInTheDocument()
  })

  test('a click on a pin rings the comment in a panel open on Comments, without moving the focus, and leaves a panel on Versions alone', async () => {
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    const li = (await within(d).findByText('Make March blue')).closest('li')!
    await ready()
    const before = document.activeElement
    act(() => bridge.clicked?.('C1', false))
    await cardOf(d)
    await waitFor(() => expect(li).toHaveAttribute('data-highlight', 'true'))
    expect(scroll).toHaveBeenCalledWith({ block: 'nearest' })
    expect(document.activeElement).toBe(before)
    expect(window.location.hash).toBe('')
    // The ring goes with the card.
    act(() => bridge.press?.())
    await noCard(d)
    expect(li).toHaveAttribute('data-highlight', 'false')
    // On Versions the panel stays where it is.
    await userEvent.click(within(d).getByRole('tab', { name: /Versions/ }))
    act(() => bridge.clicked?.('C1', false))
    await cardOf(d)
    expect(within(d).getByRole('tab', { name: /Versions/ })).toHaveAttribute('aria-selected', 'true')
    delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView
  })

  test('a click on a pin does not open a closed panel', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await cardOf(d)
    await settle(100)
    expect(within(d).queryByRole('textbox', { name: 'Add a comment' })).not.toBeInTheDocument()
  })

  test('under 760px a tap on a pin opens its comment in the sheet, and no card', async () => {
    viewport(false)
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await waitFor(() => expect(within(d).getByText('Make March blue').closest('li')).toHaveAttribute('data-highlight', 'true'))
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
    act(() => bridge.hover('C1'))
    await settle(250)
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
  })

  test('Show in comments opens the panel at the comment', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await closePanel(d)
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await userEvent.click(within(await cardOf(d)).getByRole('button', { name: 'Show in comments' }))
    await noCard(d)
    await waitFor(() => expect(within(d).getByText('Make March blue').closest('li')).toHaveAttribute('data-highlight', 'true'))
  })

  test('no card opens while picking or while a box is open', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    await userEvent.keyboard('m')
    act(() => bridge.hover('C1'))
    await settle(250)
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
    act(() => bridge.picked?.({ anchor: { ...march, selector: '#april', text: 'April' }, at: { left: 10, top: 20 } }))
    await within(d).findByRole('dialog', { name: 'Comment on the page' })
    act(() => bridge.hover(null))
    act(() => bridge.hover('C1'))
    act(() => bridge.clicked?.('C1', false))
    await settle(250)
    expect(within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })).not.toBeInTheDocument()
    expect(lastTrack()).toBe('draft')
  })

  test('a page change closes the card and keeps a reply being typed', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    act(() => bridge.clicked?.('C1', true))
    await userEvent.type(within(await cardOf(d)).getByRole('textbox', { name: 'Reply to Zed' }), 'Half a reply')
    act(() => bridge.navigated?.())
    await noCard(d)
    // The thread's reply box for that comment has it.
    const li = within(d).getByText('Make March blue').closest('li')!
    await userEvent.click(within(li).getByRole('button', { name: 'Reply to Zed' }))
    expect(within(li).getByRole('textbox', { name: 'Reply to Zed' })).toHaveValue('Half a reply')
  })

  test("the pin scrolled out of view closes a card with no text, and holds one with text at the frame's edge", async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await cardOf(d)
    bridge.inView = false
    act(() => bridge.bump())
    await noCard(d)
    bridge.inView = true
    act(() => bridge.clicked?.('C1', true))
    await userEvent.type(within(await cardOf(d)).getByRole('textbox', { name: 'Reply to Zed' }), 'Do not lose me')
    bridge.inView = false
    act(() => bridge.bump())
    await settle(350)
    expect(within(await cardOf(d)).getByRole('textbox', { name: 'Reply to Zed' })).toHaveValue('Do not lose me')
  })
})

describe('out of view, and Esc from elsewhere', () => {
  const pinned = { id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1, changeRequest: false, editedAt: null }
  const card = (d: HTMLElement) => within(d).queryByRole('dialog', { name: 'Comment 1 from Zed' })
  const ready = () => waitFor(() => expect(bridge.pins[bridge.pins.length - 1]?.map((p) => p.id)).toEqual(['C1']))

  test('a card the pointer opened closes when its pin scrolls out of view', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    act(() => bridge.hover('C1'))
    await waitFor(() => expect(card(d)).toBeInTheDocument())
    bridge.inView = false
    act(() => bridge.bump())
    await waitFor(() => expect(card(d)).not.toBeInTheDocument())
  })

  test("the box at a spot is held at the frame's edge when its spot scrolls out of view", async () => {
    server({ comments: [] })
    mount()
    const d = await dialog()
    await userEvent.keyboard('m')
    act(() => bridge.picked?.({ anchor: march, at: { left: 10, top: 20 } }))
    const box = await within(d).findByRole('dialog', { name: 'Comment on the page' })
    await userEvent.type(within(box).getByRole('textbox', { name: 'Your comment' }), 'Still here')
    bridge.inView = false
    act(() => bridge.bump())
    await act(() => new Promise<void>((r) => setTimeout(r, 100)))
    expect(within(within(d).getByRole('dialog', { name: 'Comment on the page' })).getByRole('textbox', { name: 'Your comment' })).toHaveValue('Still here')
  })

  // The focus goes back to the pin only from the card. From anywhere else it stays where it is:
  // moved into the website, what the reader typed next would go to the page.
  test('Esc pressed outside the card closes it and leaves the focus where it is', async () => {
    server({ comments: [pinned] })
    mount()
    const d = await dialog()
    await ready()
    act(() => bridge.clicked?.('C1', false))
    await waitFor(() => expect(card(d)).toBeInTheDocument())
    const tab = within(d).getByRole('tab', { name: /Comments/ })
    act(() => tab.focus())
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(card(d)).not.toBeInTheDocument())
    expect(bridge.refocused).toEqual([])
    expect(tab).toHaveFocus()
    expect(d).toBeInTheDocument()
  })
})

describe('a comment in the sidebar points at its pin', () => {
  const pinned = (over: object = {}) => ({ id: 'C1', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Make March blue', createdAt: new Date().toISOString(), parentId: null, replies: [], mentions: [], reactions: [], version: 3, resolved: null, via: null, anchor: march, number: 1, changeRequest: false, editedAt: null, ...over })
  const li = async (d: HTMLElement) => (await within(d).findByText('Make March blue')).closest('li')!
  const ready = () => waitFor(() => expect(bridge.pins.length).toBeGreaterThan(0))
  const sent = () => bridge.highlights.filter((h) => h !== null)

  test('hovering a sidebar comment whose pin is on this page sends od:highlight with its id, and leaving sends null', async () => {
    server({ comments: [pinned()] })
    mount()
    const d = await dialog()
    const card = await li(d)
    await waitFor(() => expect(bridge.pins[bridge.pins.length - 1]?.map((p) => p.id)).toEqual(['C1']))
    await userEvent.hover(card)
    expect(bridge.highlights[bridge.highlights.length - 1]).toBe('C1')
    // The pointer leaves the comment (the page behind the viewer takes no pointer, so it is said directly).
    act(() => void card.dispatchEvent(new MouseEvent('pointerleave')))
    expect(bridge.highlights[bridge.highlights.length - 1]).toBeNull()
    // The keyboard's focus in the comment counts as the pointer does.
    act(() => within(card).getByRole('button', { name: 'Reply to Zed' }).focus())
    expect(bridge.highlights[bridge.highlights.length - 1]).toBe('C1')
  })

  test('the pointer leaving one comment leaves the pin of the comment that has the focus standing out', async () => {
    const other = pinned({ id: 'C2', number: 2, body: 'And April green', anchor: { ...march, selector: '#april', text: 'April' } })
    server({ comments: [pinned(), other] })
    mount()
    const d = await dialog()
    const first = await li(d)
    const second = within(d).getByText('And April green').closest('li')!
    await waitFor(() => expect(bridge.pins[bridge.pins.length - 1]?.map((p) => p.id).sort()).toEqual(['C1', 'C2']))
    act(() => within(second).getByRole('button', { name: 'Reply to Zed' }).focus())
    expect(bridge.highlights[bridge.highlights.length - 1]).toBe('C2')
    await userEvent.hover(first)
    expect(bridge.highlights[bridge.highlights.length - 1]).toBe('C1')
    act(() => void first.dispatchEvent(new MouseEvent('pointerleave')))
    expect(bridge.highlights[bridge.highlights.length - 1]).toBe('C2')
  })

  test('the panel closing while a comment is pointed at lets go of its pin', async () => {
    server({ comments: [pinned()] })
    mount()
    const d = await dialog()
    const card = await li(d)
    await waitFor(() => expect(bridge.pins[bridge.pins.length - 1]?.map((p) => p.id)).toEqual(['C1']))
    await userEvent.hover(card)
    await userEvent.click(within(d).getByRole('tab', { name: /Versions/ }))
    await waitFor(() => expect(bridge.highlights[bridge.highlights.length - 1]).toBeNull())
  })

  test('one whose pin is on another page, gone, or hidden at this width sends nothing', async () => {
    server({ comments: [pinned({ anchor: { ...march, path: '/about' } })] })
    const r = mount()
    await userEvent.hover(await li(await dialog()))
    expect(sent()).toEqual([])
    r.unmount()

    bridge.located.set('C1', { found: false })
    server({ comments: [pinned()] })
    const gone = mount()
    await ready()
    await userEvent.hover(await li(await dialog()))
    expect(sent()).toEqual([])
    gone.unmount()

    bridge.located.set('C1', { found: true, visible: false })
    server({ comments: [pinned()] })
    mount()
    await ready()
    await userEvent.hover(await li(await dialog()))
    expect(sent()).toEqual([])
  })

  test('with no pin script, or in a preview, nothing is sent and no layer renders', async () => {
    bridge.available = false
    server({ comments: [pinned()] })
    const r = mount()
    const d = await dialog()
    await userEvent.hover(await li(d))
    act(() => bridge.hover('C1'))
    act(() => bridge.clicked?.('C1', false))
    await act(() => new Promise<void>((res) => setTimeout(res, 250)))
    expect(sent()).toEqual([])
    expect(document.querySelector('[data-stage-layer]')).toBeNull()
    expect(within(d).queryByRole('dialog')).toBeNull()
    r.unmount()

    bridge.available = true
    server({ comments: [pinned()], drops: [{ ...lunch, waitingVersion: { id: 'D4', version: 4 } }, other], versions: [waitingV, liveV, oldV] })
    mount()
    const p = await dialog()
    const card = await li(p)
    await userEvent.click(await within(p).findByRole('link', { name: 'Preview' }))
    await within(p).findByText((_, el) => el?.tagName === 'SPAN' && el.textContent === "v4 is not published. It uses this drop's live data and assets.")
    expect(card).toBeInTheDocument()
    bridge.highlights = []
    await userEvent.hover(await li(p))
    act(() => bridge.hover('C1'))
    await act(() => new Promise<void>((res) => setTimeout(res, 250)))
    expect(sent()).toEqual([])
    expect(document.querySelector('[data-stage-layer]')).toBeNull()
  })
})
