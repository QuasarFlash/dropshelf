import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { usePinBridge, type PinSpec } from './usePinBridge'

const DROP = 'https://lunch.drop.example.com'

let frame: HTMLIFrameElement
let sent: unknown[]

beforeEach(() => {
  vi.useFakeTimers()
  frame = document.createElement('iframe')
  document.body.appendChild(frame)
  sent = []
  vi.spyOn(frame.contentWindow!, 'postMessage').mockImplementation(((m: unknown, origin: string) => {
    expect(origin).toBe(DROP)
    sent.push(m)
  }) as Window['postMessage'])
})

afterEach(() => {
  frame.remove()
  vi.useRealTimers()
})

function bridge(enabled = true) {
  const ref = { current: frame }
  const r = renderHook(({ on }) => usePinBridge(ref, `${DROP}/`, on), { initialProps: { on: enabled } })
  act(() => r.result.current.onFrameLoad())
  return r
}

/** A message as the frame, or as anyone else, would send it. */
function from(data: unknown, { source = frame.contentWindow, origin = DROP }: { source?: MessageEventSource | null; origin?: string } = {}) {
  act(() => {
    window.dispatchEvent(new MessageEvent('message', { data, origin, source }))
  })
  // A box is taken up on the next animation frame, however many arrive before it.
  if ((data as { type?: string } | null)?.type === 'od:rect') act(() => void vi.advanceTimersByTime(20))
}

test('available becomes true on od:ready and false after 2 seconds of silence', () => {
  const r = bridge()
  expect(r.result.current.available).toBeNull()
  expect(sent).toContainEqual(expect.objectContaining({ type: 'od:hello', groups: true }))
  act(() => vi.advanceTimersByTime(750))
  expect(sent.filter((m) => (m as { type: string }).type === 'od:hello').length).toBeGreaterThanOrEqual(3)
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  expect(r.result.current.available).toBe(true)
  expect(r.result.current.path).toBe('/')

  const quiet = bridge()
  act(() => vi.advanceTimersByTime(2000))
  expect(quiet.result.current.available).toBe(false)
  const hellos = sent.length
  act(() => vi.advanceTimersByTime(1000))
  expect(sent.length).toBe(hellos)
})

test('a disabled bridge is unavailable and says nothing', () => {
  const r = bridge(false)
  expect(r.result.current.available).toBe(false)
  expect(sent).toEqual([])
})

test('a viewer without user activation support leaves drop links to the frame', () => {
  vi.stubGlobal('navigator', {})
  try {
    const r = bridge()
    expect(sent).toEqual([{ type: 'od:hello', groups: true, dropLinks: false }])
    const open = vi.fn()
    r.result.current.onOpenDrop(open)
    frame.focus()
    from({ type: 'od:ready', path: '/' })
    from({ type: 'od:open-drop', slug: 'team-quiz' })
    expect(open).not.toHaveBeenCalled()
  } finally {
    vi.unstubAllGlobals()
  }
})

test('a drop link requires a gesture in the current live frame and a plain slug', () => {
  const open = vi.fn()
  const request = { type: 'od:open-drop', slug: 'team-quiz' }
  const gesture = { isActive: false }
  vi.stubGlobal('navigator', { userActivation: gesture })
  try {
    const r = bridge()
    expect(sent).toEqual([{ type: 'od:hello', groups: true, dropLinks: true }])
    gesture.isActive = true
    r.result.current.onOpenDrop(open)
    frame.focus()
    from(request)
    from({ type: 'od:ready', path: '/' })
    from(request, { origin: 'https://other.drop.example.com' })
    from(request, { source: window })
    for (const slug of [null, 3, {}, '', '../admin', 'quiz#delete', 'quiz?x', 'https://example.com', 'a--b', 'a'.repeat(54)]) {
      from({ ...request, slug })
    }
    gesture.isActive = false
    from(request)
    gesture.isActive = true
    frame.blur()
    from(request)
    expect(open).not.toHaveBeenCalled()
    frame.focus()
    from(request)
    expect(open.mock.calls).toEqual([['team-quiz']])
    r.rerender({ on: false })
    from(request)
    expect(open).toHaveBeenCalledTimes(1)
  } finally {
    vi.unstubAllGlobals()
  }
})

test('grouping requires an explicit acknowledgement from the script on each load', () => {
  const r = bridge()
  expect(r.result.current.groups).toBe(false)
  from({ type: 'od:ready', path: '/', groups: true })
  expect(r.result.current.groups).toBe(true)
  // A route change keeps the same script. A reload can reach an older server.
  from({ type: 'od:navigated', path: '/next' })
  expect(r.result.current.groups).toBe(true)
  act(() => r.result.current.onFrameLoad())
  expect(r.result.current.groups).toBe(false)
  from({ type: 'od:ready', path: '/next' })
  expect(r.result.current.available).toBe(true)
  expect(r.result.current.groups).toBe(false)
  from({ type: 'od:ready', path: '/next', groups: true })
  expect(r.result.current.groups).toBe(false)
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path: '/next', groups: 'true' })
  expect(r.result.current.groups).toBe(false)
})

test('leaving a preview waits for the live script to confirm grouping again', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', groups: true })
  r.rerender({ on: false })
  expect(r.result.current.groups).toBe(false)
  r.rerender({ on: true })
  expect(r.result.current.groups).toBe(false)
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path: '/', groups: true })
  expect(r.result.current.groups).toBe(true)
})

test('od:picked, od:clicked, od:key, od:navigated and od:located reach the viewer', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  const picked = vi.fn()
  const clicked = vi.fn()
  const key = vi.fn()
  act(() => {
    r.result.current.onPicked(picked)
    r.result.current.onClicked(clicked)
    r.result.current.onKey(key)
  })
  const anchor = { path: '/', selector: '#march', tag: 'p', text: 'March', box: { x: 0, y: 1, w: 1, h: 1 }, width: 900 }
  from({ type: 'od:picked', anchor, at: { left: 10, top: 20 } })
  expect(picked).toHaveBeenCalledWith({ anchor, at: { left: 10, top: 20 } })
  act(() => r.result.current.setPins([{ id: 'C1', number: 1, resolved: false, selector: '#march', tag: 'p', text: 'March' }]))
  from({ type: 'od:clicked', id: 'C1' })
  expect(clicked).toHaveBeenCalledWith('C1', false)
  // A key pressed in the page: the frame has the focus then.
  frame.focus()
  from({ type: 'od:key', key: 'm' })
  from({ type: 'od:key', key: 'Escape' })
  from({ type: 'od:key', key: 'x' })
  expect(key.mock.calls).toEqual([['m'], ['Escape']])
  from({ type: 'od:navigated', path: '/about' })
  expect(r.result.current.path).toBe('/about')
  from({ type: 'od:located', results: [{ id: 'C1', found: false, visible: false }] })
  expect(r.result.current.located.get('C1')).toEqual({ found: false, visible: false })
})

test('live labels are limited to the current page and disappear on navigation', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', groups: true })
  const spots = [{ selector: '#a', text: 'Changed' }, { selector: '#b', text: null }]
  from({ type: 'od:draft', path: '/', spots })
  expect([...r.result.current.draftTexts]).toEqual([['#a', 'Changed'], ['#b', null]])
  from({ type: 'od:draft', path: '/other', spots: [] })
  from({ type: 'od:draft', path: '/', spots: [{ selector: '#a', text: { nested: true } }] })
  from({ type: 'od:draft', path: '/', spots: [{ selector: '#a', text: 'x'.repeat(201) }] })
  expect(r.result.current.draftTexts.get('#a')).toBe('Changed')
  from({ type: 'od:navigated', path: '/new' })
  expect(r.result.current.draftTexts.size).toBe(0)
})

test('grouping takes one spot per pick and only sends placement data to the frame', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', groups: true })
  const picked = vi.fn()
  act(() => r.result.current.onPicked(picked))
  const spot = { selector: '#march', tag: 'p', text: 'March' }
  const other = { selector: '#april', tag: 'p', text: 'April' }
  const anchor = { ...spot, path: '/' }
  const at = { left: 10, top: 20 }
  from({ type: 'od:picked', anchor: { ...anchor, additional: [other] }, at })
  from({ type: 'od:picked', anchor: { ...anchor, text: 1 }, at })
  expect(picked).not.toHaveBeenCalled()
  from({ type: 'od:picked', anchor, at, shift: true })
  expect(picked).toHaveBeenCalledWith({ anchor, at, shift: true })
  const privateSpot = { ...other, path: '/', body: 'private', author: 'Bob' }
  act(() => r.result.current.setMode(true, [anchor, privateSpot]))
  expect(sent.at(-1)).toEqual({ type: 'od:mode', on: true, group: true, spots: [spot, other] })
  const pin = { id: 'C1', number: 1, resolved: false, ...spot }
  act(() => r.result.current.setPins([{ ...pin, additional: [privateSpot] }]))
  expect(sent.at(-1)).toEqual({ type: 'od:pins', pins: [{ ...pin, additional: [other] }] })
})

test('a duplicate handshake cannot move a group to another page', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', groups: true })
  act(() => r.result.current.setMode(true, [{ path: '/', selector: '#a', tag: 'p', text: '' }]))
  from({ type: 'od:ready', path: '/other' })
  expect(r.result.current.path).toBe('/')
  from({ type: 'od:navigated', path: '/other' })
  expect(r.result.current.path).toBe('/other')
})

test('a message from another window or another origin is ignored', () => {
  const r = bridge()
  const other = document.createElement('iframe')
  document.body.appendChild(other)
  from({ type: 'od:ready', path: '/', width: 1, height: 1 }, { source: other.contentWindow })
  from({ type: 'od:ready', path: '/', width: 1, height: 1 }, { source: window })
  from({ type: 'od:ready', path: '/', width: 1, height: 1 }, { origin: 'https://evil.example.com' })
  expect(r.result.current.available).toBeNull()
  const picked = vi.fn()
  act(() => r.result.current.onPicked(picked))
  from({ type: 'od:picked', anchor: {}, at: { left: 0, top: 0 } }, { origin: 'https://drop.example.com' })
  expect(picked).not.toHaveBeenCalled()
  other.remove()
})

test('setPins sends only ids, numbers, resolved flags, selectors and points', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  sent = []
  const withText = { id: 'C1', number: 3, resolved: false, selector: '#march', tag: 'p', text: 'March', point: { x: 0.25, y: 0.5 }, body: 'Make March blue', author: 'Kari' } as PinSpec
  act(() => r.result.current.setPins([withText]))
  // The point is where in the element the click landed: the frame draws the pin's tip there.
  expect(sent).toEqual([{ type: 'od:pins', pins: [{ id: 'C1', number: 3, resolved: false, selector: '#march', tag: 'p', text: 'March', point: { x: 0.25, y: 0.5 } }] }])
  act(() => {
    r.result.current.setMode(true)
    r.result.current.focus('C1')
  })
  expect(sent.slice(1)).toEqual([{ type: 'od:mode', on: true }, { type: 'od:focus', id: 'C1' }])
})

test('a reload re-runs the handshake and sends the mode and pins again', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  act(() => {
    r.result.current.setMode(true)
    r.result.current.setPins([{ id: 'C1', number: 1, resolved: false, selector: '#a', tag: 'p', text: '' }])
  })
  sent = []
  act(() => r.result.current.onFrameLoad())
  expect(r.result.current.available).toBeNull()
  expect(sent).toEqual([expect.objectContaining({ type: 'od:hello', groups: true })])
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  expect(r.result.current.available).toBe(true)
  expect(sent.slice(1)).toEqual([
    { type: 'od:mode', on: true },
    { type: 'od:pins', pins: [{ id: 'C1', number: 1, resolved: false, selector: '#a', tag: 'p', text: '' }] },
  ])
})

// The drop's own JavaScript runs with the frame's window and origin, so it passes both checks: what it
// sends has to be checked as data (design 2026-10-24 section 6.4).
test('a malformed od:picked or od:located is dropped', () => {
  const r = bridge()
  from({ type: 'od:ready', path: '/', width: 900, height: 2000 })
  const picked = vi.fn()
  act(() => r.result.current.onPicked(picked))
  for (const bad of [{}, { anchor: null, at: { left: 1, top: 2 } }, { anchor: {}, at: null }, { anchor: {}, at: { left: 'x', top: 2 } }, { anchor: {}, at: { left: Infinity, top: 2 } }]) {
    from({ type: 'od:picked', ...bad })
  }
  expect(picked).not.toHaveBeenCalled()
  from({ type: 'od:located', results: [null, 7, { id: 'C1', found: true, visible: true }] })
  expect([...r.result.current.located.keys()]).toEqual(['C1'])
})

test.each([['https://dinner.drop.example.com', '/'], [DROP, '/new']])('a different drop or page gets no cached group on load (%s %s)', (origin, path) => {
  const ref = { current: frame }
  const r = renderHook(({ url }) => usePinBridge(ref, url, true), { initialProps: { url: DROP } })
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path: '/' })
  const spot = { selector: '#a', tag: 'p', text: 'First drop' }
  act(() => r.result.current.setPins([{ ...spot, id: 'C1', number: 1, resolved: false, additional: [{ ...spot, selector: '#b' }] }]))
  vi.mocked(frame.contentWindow!.postMessage).mockImplementation((m) => { sent.push(m) })
  sent = []
  r.rerender({ url: origin })
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path }, { origin })
  expect(sent).not.toContainEqual(expect.objectContaining({ type: 'od:pins' }))
  from({ type: 'od:hover', id: 'C1' }, { origin })
  expect(r.result.current.hovered).toBeNull()
})

test('available goes back to unknown when the drop changes, until the new frame answers', () => {
  const ref = { current: frame }
  const r = renderHook(({ url }) => usePinBridge(ref, url, true), { initialProps: { url: `${DROP}/` } })
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path: '/', width: 900, height: 2000, groups: true })
  expect(r.result.current.available).toBe(true)
  expect(r.result.current.groups).toBe(true)
  r.rerender({ url: 'https://dinner.drop.example.com/' })
  expect(r.result.current.available).toBeNull()
  expect(r.result.current.groups).toBe(false)
})

// ---- pointing at a marker, and where it is ----

const pin = (id: string): PinSpec => ({ id, number: 1, resolved: false, selector: '#' + id, tag: 'p', text: '' })
/** A bridge whose frame has answered and holds pins a and b, in a frame 800 by 600. */
function withPins() {
  Object.defineProperty(frame, 'clientWidth', { value: 800, configurable: true })
  Object.defineProperty(frame, 'clientHeight', { value: 600, configurable: true })
  const r = bridge()
  from({ type: 'od:ready', path: '/', width: 800, height: 2000 })
  act(() => r.result.current.setPins([pin('a'), pin('b')]))
  sent = []
  return r
}
const box = { left: 100, top: 50, width: 26, height: 26 }

test('od:hover is kept only for a pin the viewer sent', () => {
  const r = withPins()
  expect(r.result.current.hovered).toBeNull()
  from({ type: 'od:hover', id: 'a' })
  expect(r.result.current.hovered).toBe('a')
  from({ type: 'od:hover', id: 'zz' })
  expect(r.result.current.hovered).toBe('a')
  from({ type: 'od:hover', id: 7 })
  expect(r.result.current.hovered).toBe('a')
  from({ type: 'od:hover', id: null })
  expect(r.result.current.hovered).toBeNull()
})

test('a hover does not outlive its pin, a reload or a page change', () => {
  const r = withPins()
  from({ type: 'od:hover', id: 'a' })
  act(() => r.result.current.setPins([pin('b')]))
  expect(r.result.current.hovered).toBeNull()
  from({ type: 'od:hover', id: 'b' })
  from({ type: 'od:navigated', path: '/about' })
  expect(r.result.current.hovered).toBeNull()
  from({ type: 'od:hover', id: 'b' })
  act(() => r.result.current.onFrameLoad())
  expect(r.result.current.hovered).toBeNull()
})

test('od:rect is kept only for the id being tracked', () => {
  const r = withPins()
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  expect(r.result.current.tracked).toBeNull()
  act(() => r.result.current.track('a'))
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'b', rect: box, inView: true })
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: box, inView: true })
  // A marker that is not drawn has no box, and is not in view whatever the frame says.
  from({ type: 'od:rect', id: 'a', rect: null, inView: true })
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: null, inView: false })
  // The draft pin is tracked by name.
  act(() => r.result.current.track('draft'))
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'draft', rect: box, inView: true })
  expect(r.result.current.tracked).toEqual({ id: 'draft', rect: box, inView: true })
})

test('od:rect with a number that is not finite is dropped', () => {
  const r = withPins()
  act(() => r.result.current.track('a'))
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  for (const bad of [{ ...box, left: Infinity }, { ...box, top: NaN }, { ...box, width: '26' }, { left: 1, top: 2 }, 'box', 7]) {
    from({ type: 'od:rect', id: 'a', rect: bad, inView: true })
  }
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: box, inView: true })
})

test('a box outside the frame is clamped to it', () => {
  const r = withPins()
  act(() => r.result.current.track('a'))
  // In view is the frame's word and the box's both: a box held at the frame's edge is outside it.
  from({ type: 'od:rect', id: 'a', rect: { left: 1e9, top: -1e9, width: 5000, height: -3 }, inView: true })
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: { left: 800, top: 0, width: 200, height: 0 }, inView: false })
  from({ type: 'od:rect', id: 'a', rect: box, inView: 'yes' })
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: box, inView: false })
  from({ type: 'od:rect', id: 'a', rect: { left: -500, top: 900, width: 26, height: 26 }, inView: false })
  expect(r.result.current.tracked).toEqual({ id: 'a', rect: { left: -26, top: 600, width: 26, height: 26 }, inView: false })
})

test('a rect that arrives after a reload, a page change or track(null) is ignored', () => {
  const r = withPins()
  const again = () => {
    act(() => r.result.current.track('a'))
    from({ type: 'od:rect', id: 'a', rect: box, inView: true })
    expect(r.result.current.tracked).not.toBeNull()
  }
  again()
  act(() => r.result.current.track(null))
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  expect(r.result.current.tracked).toBeNull()

  again()
  from({ type: 'od:navigated', path: '/about' })
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  expect(r.result.current.tracked).toBeNull()

  again()
  act(() => r.result.current.onFrameLoad())
  expect(r.result.current.tracked).toBeNull()
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  expect(r.result.current.tracked).toBeNull()
})

test('od:navigated calls the navigated handler', () => {
  const r = withPins()
  const navigated = vi.fn()
  act(() => r.result.current.onNavigated(navigated))
  from({ type: 'od:navigated', path: '/about' })
  expect(navigated).toHaveBeenCalledTimes(1)
  from({ type: 'od:navigated', path: 7 })
  expect(navigated).toHaveBeenCalledTimes(1)
})

test('od:clicked passes key, false when it is absent', () => {
  const r = withPins()
  const clicked = vi.fn()
  act(() => r.result.current.onClicked(clicked))
  frame.focus()
  from({ type: 'od:clicked', id: 'a', key: true })
  from({ type: 'od:clicked', id: 'a' })
  from({ type: 'od:clicked', id: 'a', key: 'yes' })
  expect(clicked.mock.calls).toEqual([['a', true], ['a', false], ['a', false]])
  // Only a pin the viewer sent can be clicked.
  from({ type: 'od:clicked', id: 'zz', key: true })
  from({ type: 'od:clicked', key: true })
  from({ type: 'od:clicked', id: 7 })
  expect(clicked).toHaveBeenCalledTimes(3)
})

test('od:press calls the handler only while tracking', () => {
  const r = withPins()
  const press = vi.fn()
  act(() => r.result.current.onPress(press))
  from({ type: 'od:press' })
  expect(press).not.toHaveBeenCalled()
  act(() => r.result.current.track('a'))
  from({ type: 'od:press' })
  expect(press).toHaveBeenCalledTimes(1)
  act(() => r.result.current.track(null))
  from({ type: 'od:press' })
  expect(press).toHaveBeenCalledTimes(1)
})

test('a reload forgets what was tracked and highlighted: neither is sent again when the frame answers', () => {
  const r = withPins()
  act(() => {
    r.result.current.track('a')
    r.result.current.highlight('b')
  })
  sent = []
  act(() => r.result.current.onFrameLoad())
  from({ type: 'od:ready', path: '/', width: 800, height: 2000 })
  const types = sent.map((m) => (m as { type: string }).type)
  expect(types).toContain('od:pins')
  expect(types).not.toContain('od:track')
  expect(types).not.toContain('od:highlight')
})

test('nothing but an id leaves in od:highlight, od:track and od:refocus', () => {
  const r = withPins()
  act(() => {
    r.result.current.highlight('a')
    r.result.current.highlight(null)
    r.result.current.track('a')
    r.result.current.track('draft')
    r.result.current.track(null)
    r.result.current.refocus('b')
  })
  expect(sent).toEqual([
    { type: 'od:highlight', id: 'a' },
    { type: 'od:highlight', id: null },
    { type: 'od:track', id: 'a' },
    { type: 'od:track', id: 'draft' },
    { type: 'od:track', id: null },
    { type: 'od:refocus', id: 'b' },
  ])
})

test('the same highlight or track is not sent twice', () => {
  const r = withPins()
  act(() => {
    r.result.current.highlight('a')
    r.result.current.highlight('a')
    r.result.current.track('a')
    r.result.current.track('a')
  })
  expect(sent).toEqual([{ type: 'od:highlight', id: 'a' }, { type: 'od:track', id: 'a' }])
})

test('a flood of the same od:rect or od:hover changes nothing after the first', () => {
  const r = withPins()
  act(() => r.result.current.track('a'))
  from({ type: 'od:rect', id: 'a', rect: box, inView: true })
  from({ type: 'od:hover', id: 'a' })
  const tracked = r.result.current.tracked
  for (let i = 0; i < 50; i++) {
    from({ type: 'od:rect', id: 'a', rect: { ...box }, inView: true })
    from({ type: 'od:hover', id: 'a' })
  }
  expect(r.result.current.tracked).toBe(tracked)
})

test('many boxes in one animation frame are one change, the last', () => {
  const r = withPins()
  act(() => r.result.current.track('a'))
  const seen: unknown[] = []
  const note = () => {
    if (seen[seen.length - 1] !== r.result.current.tracked) seen.push(r.result.current.tracked)
  }
  note()
  act(() => {
    for (let i = 0; i < 50; i++) window.dispatchEvent(new MessageEvent('message', { data: { type: 'od:rect', id: 'a', rect: { ...box, top: i }, inView: true }, origin: DROP, source: frame.contentWindow }))
  })
  note()
  expect(r.result.current.tracked).toBeNull()
  act(() => void vi.advanceTimersByTime(20))
  note()
  expect(seen).toEqual([null, { id: 'a', rect: { ...box, top: 49 }, inView: true }])
})

test('a box that was waiting when the tracked pin changed is not taken up, even when the first pin is tracked again', () => {
  const r = withPins()
  const send = (id: string) => act(() => void window.dispatchEvent(new MessageEvent('message', { data: { type: 'od:rect', id, rect: box, inView: true }, origin: DROP, source: frame.contentWindow })))
  act(() => r.result.current.track('a'))
  send('a')
  // Before the animation frame: another pin, then the first again. The box that waited is from before.
  act(() => r.result.current.track('b'))
  act(() => r.result.current.track('a'))
  act(() => void vi.advanceTimersByTime(20))
  expect(r.result.current.tracked).toBeNull()
  // The same for a reload and a page change.
  for (const drop of [() => r.result.current.onFrameLoad(), () => from({ type: 'od:navigated', path: '/x' })]) {
    act(() => r.result.current.track('a'))
    send('a')
    act(() => drop())
    act(() => r.result.current.track('a'))
    act(() => void vi.advanceTimersByTime(20))
    expect(r.result.current.tracked).toBeNull()
  }
})

test('what is tracked stays tracked through a new pick and new pins: only track changes it', () => {
  const r = withPins()
  act(() => r.result.current.track('draft'))
  act(() => {
    r.result.current.setMode(true)
    r.result.current.setPins([pin('b')])
  })
  from({ type: 'od:rect', id: 'draft', rect: box, inView: true })
  expect(r.result.current.tracked).toEqual({ id: 'draft', rect: box, inView: true })
})

test('refocus gives the frame the focus before it asks, so the marker takes it', () => {
  const r = withPins()
  const button = document.body.appendChild(document.createElement('button'))
  button.focus()
  const focus = vi.spyOn(frame, 'focus')
  act(() => r.result.current.refocus('b'))
  expect(document.activeElement).toBe(frame)
  // Without scrolling the stage to it.
  expect(focus).toHaveBeenCalledWith({ preventScroll: true })
  expect(sent).toEqual([{ type: 'od:refocus', id: 'b' }])
  button.remove()
})

// A key can be pressed in the page only while the frame has the keyboard's focus. The page's own
// script can say anything, so what it says of the keyboard counts only then: otherwise it could close
// what the reader has open, or pull the focus out of a field they are typing in.
test('what the page says of the keyboard counts only while the frame has the focus', () => {
  const r = withPins()
  const clicked = vi.fn()
  const key = vi.fn()
  act(() => {
    r.result.current.onClicked(clicked)
    r.result.current.onKey(key)
  })
  const field = document.body.appendChild(document.createElement('input'))
  field.focus()
  from({ type: 'od:key', key: 'Escape' })
  from({ type: 'od:key', key: 'm' })
  from({ type: 'od:clicked', id: 'a', key: true })
  expect(key).not.toHaveBeenCalled()
  // The click is still a click, as one from a mouse is; it is not one from the keyboard.
  expect(clicked.mock.calls).toEqual([['a', false]])
  frame.focus()
  expect(document.activeElement).toBe(frame)
  from({ type: 'od:key', key: 'Escape' })
  from({ type: 'od:clicked', id: 'a', key: true })
  expect(key.mock.calls).toEqual([['Escape']])
  expect(clicked.mock.calls).toEqual([['a', false], ['a', true]])
  field.remove()
})
