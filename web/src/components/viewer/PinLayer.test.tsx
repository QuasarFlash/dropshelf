import { act, fireEvent, render, screen } from '@testing-library/react'
import { useRef } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import PinLayer from './PinLayer'
import type { Tracked } from './usePinBridge'

// The layer fills a stage of 1000 by 700; the frame sits 16px in; the child is 360 by 200.
let frameBox = { left: 16, top: 16, width: 968, height: 668 }
const rect = (b: { left: number; top: number; width: number; height: number }) => ({ ...b, x: b.left, y: b.top, right: b.left + b.width, bottom: b.top + b.height, toJSON: () => b }) as DOMRect

beforeEach(() => {
  frameBox = { left: 16, top: 16, width: 968, height: 668 }
  vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(function (this: HTMLElement) {
    return this.dataset.side !== undefined ? 360 : 0
  })
  vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockImplementation(function (this: HTMLElement) {
    return this.dataset.side !== undefined ? 200 : 0
  })
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    if (this.tagName === 'IFRAME') return rect(frameBox)
    if (this.dataset.pinLayer !== undefined) return rect({ left: 0, top: 0, width: 1000, height: 700 })
    if (this.dataset.side !== undefined) return rect({ left: 0, top: 0, width: 360, height: 200 })
    return rect({ left: 0, top: 0, width: 0, height: 0 })
  })
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.useRealTimers()
})

type Reach = { onPointerEnter: () => void; onPointerLeave: () => void }
function Harness({ tracked, hold = false, noFrame = false, card = false, reach }: { tracked: Tracked | null; hold?: boolean; noFrame?: boolean; card?: boolean; reach?: Reach }) {
  const frame = useRef<HTMLIFrameElement>(null)
  return (
    <div data-testid="scroller">
      {!noFrame && <iframe ref={frame} title="page" />}
      <PinLayer frame={frame} tracked={tracked} holdOutOfView={hold} reach={reach}>
        {(at) =>
          card ? (
            <div data-testid="child" data-pin-card="" id="card">
              <textarea defaultValue="half a reply" />
            </div>
          ) : (
            <p data-testid="child" data-settling={String(at.settling)}>
              {at.side}
            </p>
          )
        }
      </PinLayer>
    </div>
  )
}
const at = (left: number, top: number, inView = true): Tracked => ({ id: 'C1', rect: { left, top, width: 26, height: 26 }, inView })
const where = () => {
  const box = screen.getByTestId('child').parentElement!
  return { left: box.style.left, top: box.style.top, side: box.dataset.side }
}

test('renders nothing without a rectangle', () => {
  const r = render(<Harness tracked={null} />)
  expect(r.container.querySelector('[data-pin-layer]')).toBeNull()
  r.rerender(<Harness tracked={{ id: 'C1', rect: null, inView: false }} />)
  expect(screen.queryByTestId('child')).toBeNull()
  expect(r.container.querySelector('[data-pin-layer]')).toBeNull()
})

test('places its child below and to the right of the pin, in the layer', () => {
  render(<Harness tracked={at(100, 100)} />)
  expect(where()).toEqual({ left: '150px', top: '116px', side: 'below-right' })
  expect(screen.getByTestId('child')).toHaveTextContent('below-right')
  // The child takes presses; the layer around it lets them through to the page.
  expect(screen.getByTestId('child').parentElement).toHaveClass('pointer-events-auto')
})

test('renders nothing when the pin is out of view, unless told to hold', () => {
  const r = render(<Harness tracked={at(100, -300, false)} />)
  expect(screen.queryByTestId('child')).toBeNull()
  r.rerender(<Harness tracked={at(100, -300, false)} hold />)
  // Held at the frame's top edge: the pin counts as at top 0.
  expect(where()).toEqual({ left: '150px', top: `${16 + 0}px`, side: 'below-right' })
})

test('follows a new rectangle', () => {
  const r = render(<Harness tracked={at(100, 100)} />)
  r.rerender(<Harness tracked={at(900, 600)} />)
  // Rising from a pin this low it would end in the toolbar's band, so it is held above the band.
  expect(where()).toEqual({ left: `${16 + 900 - 8 - 360}px`, top: `${700 - 80 - 200}px`, side: 'above-left' })
})

test("adds the scroll of the frame's container", () => {
  render(<Harness tracked={at(100, 300)} />)
  expect(where().top).toBe(`${16 + 300}px`)
  // The stage scrolled by 120: the frame is that much higher in the layer.
  frameBox = { ...frameBox, top: 16 - 120 }
  fireEvent.scroll(screen.getByTestId('scroller'))
  expect(where().top).toBe(`${16 - 120 + 300}px`)
})

test('says how tall the stage is, for what it holds to size itself by', () => {
  const r = render(<Harness tracked={at(100, 100)} />)
  expect((r.container.querySelector('[data-pin-layer]') as HTMLElement).style.getPropertyValue('--stage-h')).toBe('700px')
})

test('settling is true for 300 ms after it appears and after a jump', () => {
  vi.useFakeTimers()
  const r = render(<Harness tracked={at(100, 100)} />)
  const settling = () => screen.getByTestId('child').dataset.settling
  // Appearing is a move from nowhere: a press that was on its way to the page does not send.
  expect(settling()).toBe('true')
  act(() => void vi.advanceTimersByTime(299))
  expect(settling()).toBe('true')
  act(() => void vi.advanceTimersByTime(1))
  expect(settling()).toBe('false')
  // A small move is not a jump.
  r.rerender(<Harness tracked={at(110, 100)} />)
  expect(settling()).toBe('false')
  r.rerender(<Harness tracked={at(400, 100)} />)
  expect(settling()).toBe('true')
  act(() => void vi.advanceTimersByTime(299))
  expect(settling()).toBe('true')
  act(() => void vi.advanceTimersByTime(1))
  expect(settling()).toBe('false')
  // A second jump while settling starts the wait again.
  r.rerender(<Harness tracked={at(100, 100)} />)
  act(() => void vi.advanceTimersByTime(200))
  r.rerender(<Harness tracked={at(400, 100)} />)
  act(() => void vi.advanceTimersByTime(200))
  expect(settling()).toBe('true')
  act(() => void vi.advanceTimersByTime(100))
  expect(settling()).toBe('false')
})

// The page says where the pin is, and could walk it across the stage in steps too small to count
// one by one. The distance is from where the child last rested, so the steps add up.
test('many small moves add up to a jump', () => {
  vi.useFakeTimers()
  const r = render(<Harness tracked={at(100, 100)} />)
  const settling = () => screen.getByTestId('child').dataset.settling
  act(() => void vi.advanceTimersByTime(300))
  expect(settling()).toBe('false')
  r.rerender(<Harness tracked={at(120, 100)} />)
  expect(settling()).toBe('false')
  r.rerender(<Harness tracked={at(140, 100)} />)
  expect(settling()).toBe('true')
  // While it keeps moving it keeps settling, however small each step.
  for (let x = 160; x <= 400; x += 20) {
    act(() => void vi.advanceTimersByTime(16))
    r.rerender(<Harness tracked={at(x, 100)} />)
    expect(settling()).toBe('true')
  }
  act(() => void vi.advanceTimersByTime(300))
  expect(settling()).toBe('false')
  // Rested where it stopped: a small move from there is small again.
  r.rerender(<Harness tracked={at(410, 100)} />)
  expect(settling()).toBe('false')
})

test('until it is placed the child is unseen but can take the focus, and takes no press', () => {
  // With nothing to measure against, it stays as it is before its first placement.
  render(<Harness tracked={at(100, 100)} noFrame />)
  const box = screen.getByTestId('child').parentElement!
  // A hidden element cannot be focused, and what the layer holds focuses itself as it mounts.
  expect(box.style.visibility).not.toBe('hidden')
  expect(box.style.opacity).toBe('0')
  expect(box.style.pointerEvents).toBe('none')
})

test('the child keeps its own width wherever it is placed', () => {
  render(<Harness tracked={at(900, 100)} />)
  expect(screen.getByTestId('child').parentElement).toHaveClass('w-max')
})

test('coming back after its pin was gone is settling again', () => {
  vi.useFakeTimers()
  const r = render(<Harness tracked={at(100, 100)} />)
  act(() => void vi.advanceTimersByTime(300))
  r.rerender(<Harness tracked={{ id: 'C1', rect: null, inView: false }} />)
  r.rerender(<Harness tracked={at(105, 100)} />)
  expect(screen.getByTestId('child').dataset.settling).toBe('true')
  act(() => void vi.advanceTimersByTime(300))
  expect(screen.getByTestId('child').dataset.settling).toBe('false')
})

// The toolbar floats over the bottom of the stage, above the layer. What the layer holds ends above
// it, so its Send is never under the toolbar.
test('the child ends above the band the toolbar floats in', () => {
  render(<Harness tracked={at(400, 470)} />)
  const top = parseFloat(where().top!)
  expect(top + 200).toBeLessThanOrEqual(700 - 80)
})

// jsdom has no element.animate: the layer moves nothing without one, so these tests give it one.
type Motion = { onfinish: (() => void) | null }
function withAnimate() {
  const made: Motion[] = []
  const animate = vi.fn(function (this: HTMLElement, _frames: Keyframe[], _how: KeyframeAnimationOptions) {
    const m: Motion = { onfinish: null }
    made.push(m)
    return m as unknown as Animation
  })
  Object.defineProperty(HTMLElement.prototype, 'animate', { configurable: true, writable: true, value: animate })
  return { animate, made }
}
afterEach(() => {
  delete (HTMLElement.prototype as { animate?: unknown }).animate
  vi.unstubAllGlobals()
})

test('the child grows out of the corner by its pin as it appears, and again at another pin', () => {
  const { animate } = withAnimate()
  const r = render(<Harness tracked={at(100, 100)} />)
  expect(animate).toHaveBeenCalledTimes(1)
  const [frames, how] = animate.mock.calls[0]
  expect(frames[0]).toEqual({ opacity: 0, transform: 'scale(.96)' })
  expect(frames[1]).toEqual({ opacity: 1, transform: 'none' })
  expect(how.duration).toBe(100)
  expect(animate.mock.contexts[0]).toBe(screen.getByTestId('child').parentElement)
  // Beside the pin on its right, so it grows from its own top left.
  expect(screen.getByTestId('child').parentElement!.style.transformOrigin).toBe('left top')
  // Following its pin is not appearing.
  r.rerender(<Harness tracked={at(120, 140)} />)
  expect(animate).toHaveBeenCalledTimes(1)
  r.rerender(<Harness tracked={{ ...at(300, 200), id: 'C2' }} />)
  expect(animate).toHaveBeenCalledTimes(2)
})

test('a child on the left of its pin grows from its top right', () => {
  withAnimate()
  render(<Harness tracked={at(900, 100)} />)
  expect(where().side).toBe('below-left')
  expect(screen.getByTestId('child').parentElement!.style.transformOrigin).toBe('right top')
})

test('measuring during the opening animation keeps the full card clear of the pin', () => {
  withAnimate()
  const r = render(<Harness tracked={at(900, 480)} card reach={{ onPointerEnter: vi.fn(), onPointerLeave: vi.fn() }} />)
  const box = screen.getByTestId('child').parentElement!
  // A scroll or resize can measure the card while it is still drawn at 96% of its size.
  box.getBoundingClientRect = () => rect({ left: 0, top: 0, width: 345.6, height: 192 })
  fireEvent.scroll(screen.getByTestId('scroller'))
  expect(where()).toEqual({ side: 'above-left', left: '548px', top: '322px' })
  expect(strip(bridge(r.container)!)).toEqual({ left: '908px', top: '496px', width: '8px', height: '26px' })
})

test('as it goes, a copy of the child shrinks back and is then removed; the copy takes no press, focus or name', () => {
  vi.useFakeTimers()
  const { animate, made } = withAnimate()
  const r = render(<Harness tracked={at(100, 100)} card />)
  r.rerender(<Harness tracked={null} card />)
  expect(r.container.querySelector('[data-pin-layer]')).toBeNull()
  const ghost = r.container.querySelector<HTMLElement>('[data-pin-ghost]')!
  expect(ghost).not.toBeNull()
  expect(ghost.inert).toBe(true)
  expect(ghost).toHaveAttribute('aria-hidden', 'true')
  expect(ghost).toHaveClass('pointer-events-none')
  // Nothing that looks for the card, or for anything in it by id, finds the copy.
  expect(r.container.querySelector('[data-pin-card]')).toBeNull()
  expect(ghost.querySelector('[id]')).toBeNull()
  const copy = ghost.firstElementChild as HTMLElement
  expect(copy.style.left).toBe('150px')
  expect(copy.style.top).toBe('116px')
  expect(copy).not.toHaveClass('pointer-events-auto')
  expect(copy.querySelector('textarea')!.value).toBe('half a reply')
  const [frames, how] = animate.mock.calls[1]
  expect(frames[1]).toEqual({ opacity: 0, transform: 'scale(.96)' })
  expect(how.duration).toBe(100)
  act(() => made[1].onfinish?.())
  expect(r.container.querySelector('[data-pin-ghost]')).toBeNull()
})

test('a copy whose animation never ends is removed all the same', () => {
  vi.useFakeTimers()
  withAnimate()
  const r = render(<Harness tracked={at(100, 100)} card />)
  r.rerender(<Harness tracked={null} card />)
  expect(r.container.querySelector('[data-pin-ghost]')).not.toBeNull()
  act(() => void vi.advanceTimersByTime(400))
  expect(r.container.querySelector('[data-pin-ghost]')).toBeNull()
})

test('with reduced motion the child only appears and goes', () => {
  vi.stubGlobal('matchMedia', (q: string) => ({ matches: q.includes('reduce'), addEventListener() {}, removeEventListener() {} }))
  const { animate } = withAnimate()
  const r = render(<Harness tracked={at(100, 100)} />)
  r.rerender(<Harness tracked={null} />)
  expect(animate).not.toHaveBeenCalled()
  expect(r.container.querySelector('[data-pin-ghost]')).toBeNull()
})

test('without element.animate the child only appears and goes', () => {
  const r = render(<Harness tracked={at(100, 100)} />)
  expect(where().left).toBe('150px')
  r.rerender(<Harness tracked={null} />)
  expect(r.container.querySelector('[data-pin-ghost]')).toBeNull()
})

const bridge = (c: HTMLElement) => c.querySelector<HTMLElement>('[data-pin-bridge]')
const strip = (el: HTMLElement) => ({ left: el.style.left, top: el.style.top, width: el.style.width, height: el.style.height })

test('the gap between the pin and the child is covered, as tall as the pin, so the pointer is never between them', () => {
  const reach = { onPointerEnter: vi.fn(), onPointerLeave: vi.fn() }
  const r = render(<Harness tracked={at(100, 100)} reach={reach} />)
  const el = bridge(r.container)!
  // The pin ends at 142 and the child starts at 150.
  expect(strip(el)).toEqual({ left: '142px', top: '116px', width: '8px', height: '26px' })
  expect(el).toHaveClass('pointer-events-auto')
  expect(el).toHaveAttribute('aria-hidden', 'true')
  fireEvent.pointerEnter(el)
  expect(reach.onPointerEnter).toHaveBeenCalledTimes(1)
  fireEvent.pointerLeave(el)
  expect(reach.onPointerLeave).toHaveBeenCalledTimes(1)
})

test('with the child on the left of the pin, the cover is on the left of the pin', () => {
  const r = render(<Harness tracked={at(900, 100)} reach={{ onPointerEnter: vi.fn(), onPointerLeave: vi.fn() }} />)
  expect(where().side).toBe('below-left')
  expect(strip(bridge(r.container)!)).toEqual({ left: '908px', top: '116px', width: '8px', height: '26px' })
})

test('a child nobody reaches by hovering has no cover over the gap', () => {
  const r = render(<Harness tracked={at(100, 100)} />)
  expect(bridge(r.container)).toBeNull()
})

test('the cover is not part of the copy that is drawn as the child goes', () => {
  const r = render(<Harness tracked={at(100, 100)} card reach={{ onPointerEnter: vi.fn(), onPointerLeave: vi.fn() }} />)
  r.rerender(<Harness tracked={null} card />)
  expect(bridge(r.container)).toBeNull()
})
