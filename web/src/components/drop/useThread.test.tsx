import { act } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, expect, test, vi } from 'vitest'
import { renderApp } from '../../test/render'
import type { Comment } from '../../api/types'
import { useThread, type Thread, type ThreadPins } from './useThread'

afterEach(() => {
  vi.unstubAllGlobals()
})

const zed = { id: 'Z', email: 'zed@example.com', name: 'Zed' }
const at = (path: string, selector: string) => ({ path, selector, tag: 'p', text: 'A', box: { x: 0, y: 0, w: 1, h: 1 }, width: 900 })
const base: Comment = { id: '', author: zed, body: '', createdAt: new Date().toISOString(), parentId: null, replies: [], version: null, resolved: null, via: null, anchor: null, number: null, editedAt: null, reactions: [], changeRequest: true, mentions: [] }
const here: Comment = { ...base, id: 'C1', body: 'Here', number: 1, anchor: at('/', '#a') }
const elsewhere: Comment = { ...base, id: 'C2', body: 'Elsewhere', number: 2, anchor: at('/about', '#b') }
const done: Comment = { ...base, id: 'C3', body: 'Done', number: 3, anchor: at('/', '#c'), resolved: { by: zed, at: new Date().toISOString(), version: null } }
const plain: Comment = { ...base, id: 'C4', body: 'No pin' }
const spec = (c: Comment, resolved = false) => ({ id: c.id, number: c.number, resolved, selector: c.anchor!.selector, tag: 'p', text: 'A' })

/** The thread as the API pages it: each inner list is one page. */
function server(...pages: Comment[][]) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const u = new URL(String(input), 'http://x')
    if (u.pathname !== '/api/v1/drops/lunch/comments') return new Response('{}', { status: 404 })
    const i = Number(u.searchParams.get('cursor') ?? 0)
    return new Response(JSON.stringify({ items: pages[i] ?? [], ...(i + 1 < pages.length ? { nextCursor: String(i + 1) } : {}) }))
  }))
}

function framePins(path: string | null, located = new Map<string, { found: boolean; visible: boolean }>()) {
  return { path, located, setPins: vi.fn(), focus: vi.fn(), moveTo: vi.fn(), unreachable: new Set<string>() }
}

/** The hook mounted alone, as the viewer holds it with the panel closed. */
function mount(pins: ThreadPins | undefined) {
  const got: { thread: Thread | null } = { thread: null }
  function Probe({ p }: { p: ThreadPins | undefined }) {
    const thread = useThread('lunch', p)
    useEffect(() => {
      got.thread = thread
    })
    return null
  }
  const view = renderApp(<Probe p={pins} />)
  return { thread: () => got.thread!, with: (p: ThreadPins | undefined) => view.rerender(<Probe p={p} />) }
}

test('grouping sends one comment number with two placements and one focus action', async () => {
  const group = { ...here, anchor: { ...here.anchor!, additional: [at('/', '#b')] } }
  server([group])
  const pins = framePins('/')
  const t = mount(pins)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([
    { ...spec(group), additional: [{ selector: '#b', tag: 'p', text: 'A' }] },
  ]))
  t.thread().pinOf(group)?.onShow?.()
  expect(pins.focus).toHaveBeenCalledWith(group.id)
})

test('sends the frame the pins of its page, unresolved always and resolved only while open', async () => {
  server([here, elsewhere, done, plain])
  const pins = framePins('/')
  const t = mount(pins)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
  act(() => t.thread().setOpen('C3', true))
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(done, true)]))
  act(() => t.thread().setOpen('C3', false))
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
})

test('clearOpen drops resolved pins', async () => {
  server([here, done])
  const pins = framePins('/')
  const t = mount(pins)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
  act(() => t.thread().setOpen('C3', true))
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(done, true)]))
  act(() => t.thread().clearOpen())
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
})

test('reads every page of the thread while pins can show, and only the first without', async () => {
  const later: Comment = { ...here, id: 'C9', body: 'Later', number: 9, anchor: at('/', '#later') }
  server([here], [later])
  const none = mount(undefined)
  await vi.waitFor(() => expect(none.thread()?.items.map((c) => c.id)).toEqual(['C1']))
  await new Promise((r) => setTimeout(r, 20))
  expect(none.thread().items.map((c) => c.id)).toEqual(['C1'])

  const pins = framePins('/')
  mount(pins)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(later)]))
})

test('a chip for a pin on another page moves the frame and focuses the pin once the page answers', async () => {
  server([here, elsewhere])
  const pins = framePins('/')
  const t = mount(pins)
  await vi.waitFor(() => expect(t.thread()?.items.length).toBe(2))
  act(() => t.thread().pinOf(elsewhere)!.onShow!())
  expect(pins.moveTo).toHaveBeenCalledWith('/about')
  expect(pins.focus).not.toHaveBeenCalled()
  // Between pages the frame has not answered and the thread is given no pins.
  t.with(undefined)
  t.with({ ...pins, path: '/about' })
  await vi.waitFor(() => expect(pins.focus).toHaveBeenCalledWith('C2'))
})

test('pinOf keeps the target path inside the navigation action', async () => {
  server([here, elsewhere, plain])
  const t = mount(framePins('/'))
  await vi.waitFor(() => expect(t.thread()?.items.length).toBe(3))
  expect(t.thread().pinOf(elsewhere)).toEqual({ number: 2, gone: false, onShow: expect.any(Function) })
  expect(t.thread().pinOf(here)).toEqual({ number: 1, gone: false, onShow: expect.any(Function) })
  expect(t.thread().pinOf(plain)).toBeUndefined()
  // Without the frame nothing is known of pages.
  const bare = mount(undefined)
  await vi.waitFor(() => expect(bare.thread()?.items.length).toBe(3))
  expect(bare.thread().pinOf(elsewhere)).toEqual({ number: 2, gone: false })
})

test('byId finds a comment, and onPage says whether its pin is drawn on the page showing', async () => {
  server([here, elsewhere, done])
  const located = new Map([['C1', { found: true, visible: true }]])
  const t = mount(framePins('/', located))
  await vi.waitFor(() => expect(t.thread()?.items.length).toBe(3))
  expect(t.thread().byId('C2')?.body).toBe('Elsewhere')
  expect(t.thread().byId('nope')).toBeUndefined()
  expect(t.thread().onPage('C1')).toBe(true)
  // On another page, resolved and not open, and unknown: none has a pin here.
  expect(t.thread().onPage('C2')).toBe(false)
  expect(t.thread().onPage('C3')).toBe(false)
  expect(t.thread().onPage('nope')).toBe(false)
  // A pin the page hides at this width is not drawn.
  const hidden = mount(framePins('/', new Map([['C1', { found: true, visible: false }]])))
  await vi.waitFor(() => expect(hidden.thread()?.items.length).toBe(3))
  expect(hidden.thread().onPage('C1')).toBe(false)
})
