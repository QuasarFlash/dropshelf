import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import type { Anchor } from '../../api/types'
import { slugShape } from '../../lib/slug'
import { MAX_SPOTS, placement, type Placement, type Spot } from './pinSpots'

export type { Anchor }

/** PinSpec is all the frame is told about a pinned comment: never its text or author (design 2026-10-24 section 6.4). */
export type PinSpec = Placement & { id: string; number: number; resolved: boolean; additional?: Placement[] }
export type Picked = { anchor: Spot; at: { left: number; top: number }; shift?: boolean }
export type Located = { found: boolean; visible: boolean }
export type PinKey = 'm' | 'Escape'
export type Rect = { left: number; top: number; width: number; height: number }
/** The marker being tracked: a pin id or 'draft', its box in the frame's viewport, and whether it is in view. */
export type Tracked = { id: string; rect: Rect | null; inView: boolean }

export type PinBridge = {
  /** null while the handshake runs, false when the frame never answered or the bridge is disabled. */
  available: boolean | null
  /** An older script can answer the handshake but only place a single spot. */
  groups: boolean
  /** The frame's page key, from od:ready and od:navigated. */
  path: string | null
  located: Map<string, Located>
  /** Current text of a picked element. Null means the element has disappeared. */
  draftTexts: Map<string, string | null>
  /** The pin the pointer or the keyboard's focus is on in the frame, one the viewer sent, or null. */
  hovered: string | null
  /** Where the tracked marker is, once the frame has said; null before, and after a reload or a page change. */
  tracked: Tracked | null
  setMode: (on: boolean, spots?: Spot[]) => void
  setPins: (pins: PinSpec[]) => void
  focus: (id: string) => void
  onPicked: (fn: ((p: Picked) => void) | null) => void
  /** Emphasises a pin's marker, or none. It never scrolls the page. */
  highlight: (id: string | null) => void
  /** Asks where a marker is from now on: a pin id, 'draft' for the draft pin, or null to stop. */
  track: (id: string | null) => void
  /** Hands the keyboard's focus back to a pin's marker. */
  refocus: (id: string) => void
  /** key is true when the marker was clicked from the keyboard. */
  onClicked: (fn: ((id: string, key: boolean) => void) | null) => void
  /** A press on the page itself, heard only while a marker is tracked. */
  onPress: (fn: (() => void) | null) => void
  /** The frame moved to another page of the drop without loading again. */
  onNavigated: (fn: (() => void) | null) => void
  onOpenDrop: (fn: ((slug: string) => void) | null) => void
  onKey: (fn: ((key: PinKey) => void) | null) => void
  /** The frame's onLoad: every load, a reload or a move to another page, starts the handshake again. */
  onFrameLoad: () => void
}

const HELLO_EVERY = 250
const GIVE_UP_AFTER = 2000

/**
 * usePinBridge is the viewer's side of the pin script's protocol (design 2026-10-24 section 6.2). It
 * says hello on every load of the frame until the script answers, gives up after 2 seconds (6.5), and
 * accepts a message only from the frame's own window and the drop's origin: the drop's JavaScript runs
 * beside the script and can post anything, so nothing else is trusted. What it sends the frame is ids,
 * numbers, resolved flags and selectors, never comment text. The mode and pins last set are sent again
 * whenever the frame answers, so a reload keeps them. What is highlighted and tracked is not: both
 * belong to a page that is gone, so a reload and a page change forget them.
 *
 * What the frame says about a marker is checked as data too. A hover counts only for a pin the viewer
 * sent. A box counts only for the marker being tracked, with finite numbers, and is held to the
 * frame's own size, so nothing drawn from it can land elsewhere in the dashboard. Boxes are taken up
 * once per animation frame, the last one that arrived, so a page that scrolls, or one that floods,
 * costs the viewer one render a frame at most. A click counts only for a pin the viewer sent. None
 * of it can cause a write.
 */
export function usePinBridge(frame: RefObject<HTMLIFrameElement | null>, dropUrl: string, enabled: boolean): PinBridge {
  const origin = originOf(dropUrl)
  // What the handshake settled, and for which drop: a new origin, or the bridge turned off and on,
  // is unknown again until its frame answers.
  const settledFor = enabled && origin ? origin : ''
  const [settled, setSettled] = useState<{ for: string; value: boolean | null; pinGroups: boolean }>({ for: settledFor, value: null, pinGroups: false })
  const setAvailable = useCallback((value: boolean | null, pinGroups = false) => setSettled({ for: settledFor, value, pinGroups }), [settledFor])
  if (settled.for !== settledFor) setAvailable(null)
  const [path, setPath] = useState<string | null>(null)
  const currentPath = useRef<string | null>(null)
  const [draftTexts, setDraftTexts] = useState(new Map<string, string | null>())
  const [located, setLocated] = useState<Map<string, Located>>(() => new Map())
  const mode = useRef(false)
  const pins = useRef<PinSpec[]>([])
  const pinPage = useRef({ origin, path })
  const [hovered, setHovered] = useState<string | null>(null)
  const [tracked, setTracked] = useState<Tracked | null>(null)
  const trackId = useRef<string | null>(null)
  const highlighted = useRef<string | null>(null)
  // The latest box that arrived, waiting for the next animation frame.
  const waiting = useRef<Tracked | null>(null)
  const raf = useRef(0)
  const handlers = useRef<{
    picked: ((p: Picked) => void) | null
    clicked: ((id: string, key: boolean) => void) | null
    key: ((k: PinKey) => void) | null
    press: (() => void) | null
    navigated: (() => void) | null
    openDrop: ((slug: string) => void) | null
  }>({ picked: null, clicked: null, key: null, press: null, navigated: null, openDrop: null })
  const ready = useRef(false)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)

  const send = useCallback(
    (m: object) => {
      if (enabled && origin) frame.current?.contentWindow?.postMessage(m, origin)
    },
    [enabled, origin, frame],
  )
  const stop = () => {
    if (timer.current) clearTimeout(timer.current)
    timer.current = null
  }

  // What was pointed at and tracked belonged to the page that was showing.
  const dropWaiting = () => {
    waiting.current = null
    if (raf.current) cancelAnimationFrame(raf.current)
    raf.current = 0
  }
  const forget = () => {
    setDraftTexts(new Map())
    trackId.current = null
    highlighted.current = null
    dropWaiting()
    setTracked(null)
    setHovered(null)
  }

  const onFrameLoad = useCallback(() => {
    stop()
    ready.current = false
    setAvailable(null)
    setLocated(new Map())
    forget()
    if (!enabled || !origin) return
    const t0 = Date.now()
    const hello = () => {
      if (ready.current) return
      if (Date.now() - t0 >= GIVE_UP_AFTER) {
        setAvailable(false)
        return
      }
      // Without a way to check the gesture, let the frame open links in a new tab.
      send({ type: 'od:hello', groups: true, dropLinks: typeof navigator.userActivation?.isActive === 'boolean' })
      timer.current = setTimeout(hello, Math.min(HELLO_EVERY, GIVE_UP_AFTER - (Date.now() - t0)))
    }
    hello()
  }, [enabled, origin, send, setAvailable])

  useEffect(() => {
    if (!enabled || !origin) return
    const listen = (e: MessageEvent) => {
      if (e.origin !== origin || !frame.current || e.source !== frame.current.contentWindow) return
      const m = e.data as { type?: unknown } | null
      if (!m || typeof m !== 'object') return
      const d = m as Record<string, unknown>
      switch (d.type) {
        case 'od:ready':
          // Only a load or an explicit navigation can change the page under a draft.
          if (ready.current) break
          ready.current = true
          stop()
          setAvailable(true, d.groups === true)
          currentPath.current = typeof d.path === 'string' ? d.path : null
          setPath(currentPath.current)
          // The same viewer can switch drops. Only replay selectors and element text on
          // the page they came from, before the new thread has supplied its pins.
          if (pinPage.current.origin !== origin || pinPage.current.path !== d.path) pins.current = []
          if (mode.current) send({ type: 'od:mode', on: true })
          if (pins.current.length) send({ type: 'od:pins', pins: pins.current })
          break
        case 'od:open-drop':
          // A drop can send its own messages. Accept only a slug from the focused, live
          // frame during a user gesture. The viewer chooses the route and checks access.
          if (!ready.current || document.activeElement !== frame.current || !navigator.userActivation?.isActive) break
          if (typeof d.slug === 'string' && slugShape(d.slug) === 'ok') handlers.current.openDrop?.(d.slug)
          break
        case 'od:navigated':
          if (typeof d.path === 'string') {
            if (pinPage.current.path !== d.path) pins.current = []
            currentPath.current = d.path
            setPath(d.path)
            forget()
            handlers.current.navigated?.()
          }
          break
        case 'od:hover':
          if (d.id === null) setHovered(null)
          else if (typeof d.id === 'string' && pins.current.some((p) => p.id === d.id)) setHovered(d.id)
          break
        case 'od:rect': {
          if (trackId.current === null || d.id !== trackId.current) break
          const id = trackId.current
          const rect = d.rect === null ? null : rectIn(d.rect, frame.current)
          if (rect === undefined) break
          // In view only if the frame says so and the box, as held to the frame, is inside it.
          waiting.current = { id, rect, inView: rect !== null && d.inView === true && inside(rect, frame.current) }
          if (raf.current) break
          raf.current = requestAnimationFrame(() => {
            raf.current = 0
            const next = waiting.current
            waiting.current = null
            if (next && next.id === trackId.current) setTracked((was) => (was && sameTracked(was, next) ? was : next))
          })
          break
        }
        case 'od:press':
          if (trackId.current !== null) handlers.current.press?.()
          break
        case 'od:located':
          if (Array.isArray(d.results)) {
            const results = d.results.filter((r): r is { id: unknown; found: unknown; visible: unknown } => typeof r === 'object' && r !== null && 'id' in r)
            setLocated(new Map(results.map((r) => [String(r.id), { found: !!r.found, visible: !!r.visible }])))
          }
          break
        case 'od:draft': {
          if (!ready.current || typeof d.path !== 'string' || d.path !== currentPath.current) break
          // Only refresh text for existing picks. This message cannot add or move a spot.
          if (!Array.isArray(d.spots) || d.spots.length > MAX_SPOTS) break
          const labels = new Map<string, string | null>()
          for (const spot of d.spots) {
            if (typeof spot?.selector !== 'string' || !spot.selector || spot.selector.length > 512) return
            const text = spot.text
            if (text !== null && (typeof text !== 'string' || text.length > 400 || Array.from(text).length > 200)) return
            labels.set(spot.selector, text)
          }
          setDraftTexts(labels)
          break
        }
        case 'od:picked': {
          const anchor = readSpot(d.anchor)
          if (anchor && isPlace(d.at)) handlers.current.picked?.({ anchor, at: { left: d.at.left, top: d.at.top }, ...(d.shift === true ? { shift: true } : {}) })
          break
        }
        case 'od:clicked':
          // From the keyboard only while the frame has the keyboard: the page's script can say what it
          // likes, and a keyboard click moves the focus into the card.
          if (typeof d.id === 'string' && pins.current.some((p) => p.id === d.id)) handlers.current.clicked?.(d.id, d.key === true && document.activeElement === frame.current)
          break
        case 'od:key':
          // A key is pressed in the page only while the frame has the focus. Said at any other time
          // it is not the reader's, and it would close what they have open.
          if ((d.key === 'm' || d.key === 'Escape') && document.activeElement === frame.current) handlers.current.key?.(d.key)
          break
      }
    }
    window.addEventListener('message', listen)
    return () => {
      window.removeEventListener('message', listen)
      stop()
      dropWaiting()
    }
  }, [enabled, origin, frame, send, setAvailable])

  const setMode = useCallback(
    (on: boolean, spots?: Spot[]) => {
      // A group belongs to this page only and is never replayed across loads.
      mode.current = on && !spots
      if (!spots) setDraftTexts((was) => was.size ? new Map() : was)
      send({ type: 'od:mode', on, ...(spots ? { group: true, spots: spots.map(placement) } : {}) })
    },
    [send],
  )
  const setPins = useCallback(
    (list: PinSpec[]) => {
      pinPage.current = { origin, path }
      // Field by field, so nothing a caller adds to a spec ever reaches the frame.
      pins.current = list.map((p) => ({
        id: p.id, number: p.number, resolved: p.resolved, ...placement(p),
        ...(p.additional ? { additional: p.additional.map(placement) } : {}),
      }))
      send({ type: 'od:pins', pins: pins.current })
      setHovered((was) => (was !== null && !pins.current.some((p) => p.id === was) ? null : was))
    },
    [send, origin, path],
  )
  const highlight = useCallback(
    (id: string | null) => {
      if (highlighted.current === id) return
      highlighted.current = id
      send({ type: 'od:highlight', id })
    },
    [send],
  )
  const track = useCallback(
    (id: string | null) => {
      if (trackId.current === id) return
      trackId.current = id
      dropWaiting()
      setTracked(null)
      send({ type: 'od:track', id })
    },
    [send],
  )
  const refocus = useCallback(
    (id: string) => {
      if (!enabled || !origin) return
      // The frame takes the focus first, so the marker's focus inside it is the keyboard's own. The
      // stage does not scroll for it: the page stays where the reader left it.
      frame.current?.focus({ preventScroll: true })
      send({ type: 'od:refocus', id })
    },
    [send, frame, enabled, origin],
  )
  const focus = useCallback((id: string) => send({ type: 'od:focus', id }), [send])
  const onPicked = useCallback((fn: ((p: Picked) => void) | null) => void (handlers.current.picked = fn), [])
  const onClicked = useCallback((fn: ((id: string, key: boolean) => void) | null) => void (handlers.current.clicked = fn), [])
  const onPress = useCallback((fn: (() => void) | null) => void (handlers.current.press = fn), [])
  const onNavigated = useCallback((fn: (() => void) | null) => void (handlers.current.navigated = fn), [])
  const onOpenDrop = useCallback((fn: ((slug: string) => void) | null) => void (handlers.current.openDrop = fn), [])
  const onKey = useCallback((fn: ((k: PinKey) => void) | null) => void (handlers.current.key = fn), [])

  const available = settledFor === '' ? false : settled.value
  const groups = available === true && settled.pinGroups
  return { available, groups, path, located, draftTexts, hovered, tracked, setMode, setPins, focus, highlight, track, refocus, onPicked, onClicked, onPress, onNavigated, onOpenDrop, onKey, onFrameLoad }
}

/** A page can supply one pick at a time. Only the viewer builds a group. The API checks the limits too. */
function readSpot(input: unknown): Spot | null {
  if (!input || typeof input !== 'object' || 'additional' in input) return null
  const { path, selector, tag, text, point, box, width } = input as Partial<Spot>
  if (typeof path !== 'string' || typeof selector !== 'string' || typeof tag !== 'string' || typeof text !== 'string') return null
  if (path.length > 1024 || !selector || selector.length > 512 || tag.length > 32 || text.length > 400) return null
  const spot: Spot = { path, selector, tag, text }
  if (point !== undefined) {
    if (!point || !Number.isFinite(point.x) || !Number.isFinite(point.y)) return null
    spot.point = { x: point.x, y: point.y }
  }
  if (box !== undefined || width !== undefined) {
    if (!box || ![box.x, box.y, box.w, box.h, width].every(Number.isFinite)) return null
    spot.box = { x: box.x, y: box.y, w: box.w, h: box.h }
    spot.width = width
  }
  return spot
}

function isPlace(v: unknown): v is { left: number; top: number } {
  if (typeof v !== 'object' || v === null) return false
  const p = v as Record<string, unknown>
  return typeof p.left === 'number' && Number.isFinite(p.left) && typeof p.top === 'number' && Number.isFinite(p.top)
}

/** The largest a marker's box may be: a marker is 26px, and nothing is drawn from a box that claims more. */
const MAX_BOX = 200

/**
 * rectIn checks a box the frame reported and holds it to the frame: undefined when it is not four
 * finite numbers, else the box with its size within 0 and MAX_BOX and its place no further out than
 * just past the frame's own edges.
 */
function rectIn(v: unknown, frame: HTMLIFrameElement | null): Rect | undefined {
  if (typeof v !== 'object' || v === null) return undefined
  const r = v as Record<string, unknown>
  const n = [r.left, r.top, r.width, r.height]
  if (!n.every((x): x is number => typeof x === 'number' && Number.isFinite(x))) return undefined
  const clamp = (x: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, x)) + 0
  const width = clamp(n[2], 0, MAX_BOX)
  const height = clamp(n[3], 0, MAX_BOX)
  return { left: clamp(n[0], -width, frame?.clientWidth ?? 0), top: clamp(n[1], -height, frame?.clientHeight ?? 0), width, height }
}

function inside(r: Rect, frame: HTMLIFrameElement | null): boolean {
  return !!frame && r.left + r.width > 0 && r.top + r.height > 0 && r.left < frame.clientWidth && r.top < frame.clientHeight
}

function sameTracked(a: Tracked, b: Tracked): boolean {
  if (a.id !== b.id || a.inView !== b.inView || (a.rect === null) !== (b.rect === null)) return false
  return a.rect === null || b.rect === null || (a.rect.left === b.rect.left && a.rect.top === b.rect.top && a.rect.width === b.rect.width && a.rect.height === b.rect.height)
}

function originOf(url: string): string | null {
  try {
    return new URL(url).origin
  } catch {
    return null
  }
}
