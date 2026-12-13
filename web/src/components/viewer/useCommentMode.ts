import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from 'react'
import type { Anchor, Drop, Version } from '../../api/types'
import type { BoxPin } from '../drop/Comments'
import type { MissingSpot } from '../drop/MissingSpotNotice'
import type { ThreadPins } from '../drop/useThread'
import { usePinBridge, type PinBridge, type Tracked } from './usePinBridge'
import { anchorOf, spotsOf, toggleSpot, type Selection } from './pinSpots'
import type { GroupTools } from './Toolbar'

type PinDraft =
  | { mode: 'off' }
  | { mode: 'pick'; replace?: { before: Anchor; selector: string } }
  | { mode: 'attached'; anchor: Anchor; restore?: boolean }
  | { mode: 'group'; before: Anchor | null; selection: Selection }

const off: PinDraft = { mode: 'off' }

export type CommentMode = {
  /** Picking a spot on the website: the crosshair and the hint are on. */
  picking: boolean
  group?: GroupTools
  editSpots?: () => void
  missing?: MissingSpot
  /** A spot can be picked now: the live version shows and the pin script has answered. */
  canPin: boolean
  /** Why a spot cannot be picked, once that is known; null while it can be, or the answer is still out. */
  why: string | null
  /** The thread's way to the frame's pins, while pins can be shown. */
  pins: ThreadPins | undefined
  /** The comment box's pin icon and attached spot, absent on a drop with no website. */
  boxPin: BoxPin | undefined
  /** For the stage: the frame's onLoad, and the page of the drop a pin chip moved it to. */
  onFrameLoad: () => void
  frameAt: { path: string; n: number } | undefined
  /** M's, from the dashboard: what a click on the pin icon does. */
  toggle: () => void
  /** Esc steps out one layer at a time: picking, then the attached spot. It reports whether it did. */
  escape: () => boolean
  /** The spot a pick attached, for the box beside it on the page. */
  spot: { anchor: Anchor; label: string } | null
  /** Drops the spot: the box's Cancel. */
  clearSpot: () => void
  /** A comment was posted with this spot; one picked since stays attached. */
  posted: (anchor: Anchor) => void
  /** The viewport is at least 760px wide, so the panel is beside the website and a box fits at the spot. */
  wide: boolean
  /** Where the tracked pin is in the frame, for what is drawn beside it. */
  tracked: Tracked | null
  /** For the card at a pin: the pin the pointer or the keyboard is on, a press on the page, and the focus handed back. */
  hovered: string | null
  /** Makes a pin stand out, or none: the comment pointed at in the thread. */
  highlight: (id: string | null) => void
  onPress: PinBridge['onPress']
  onOpenDrop: PinBridge['onOpenDrop']
  refocus: (id: string) => void
  /** Hears a pin clicked while the viewport is wide, where a click holds the pin's card open. */
  onCardClicked: PinBridge['onClicked']
  /** The comment whose card is open: its pin is the one the frame reports the place of. */
  setCard: (id: string | null) => void
  /** Counts the pages the frame has shown: a load or a route change in the page makes it one more. */
  page: number
}

const WIDE = '(min-width: 760px)'
const isWide = () => typeof window === 'undefined' || typeof window.matchMedia !== 'function' || window.matchMedia(WIDE).matches

/**
 * useCommentMode is how a pinned comment is placed (design 2026-10-24 section 16): the pin icon in the
 * comment box picks a spot on the website, a pick ends picking and attaches the spot, and the comment
 * is written in a box beside the spot, or in the panel's comment box, which hold the same draft. It owns the bridge to the pin script, the
 * draft selection and the pages a pin chip moves the frame to.
 *
 * Picking exists while the live version shows and the pin script has answered. Moving to another
 * drop or another page of it, a route change inside the page, previewing a version, a frame that
 * reloads or stops answering, all drop the spot; closing the viewer unmounts it.
 *
 * onClose is the viewer's close, for Esc pressed in the frame with nothing left to step out of;
 * onPinClicked hears a pin clicked on the website, from the keyboard or not, and whether the viewport
 * is wide: wide, the pin's card is held open beside it (onCardClicked) and the viewer rings the
 * comment in the thread; under 760px the viewer opens the comment in the sheet. onAttach hears a spot being
 * attached, and whether the viewport is wide: wide, a box opens beside the spot (the frame is asked
 * to report the draft pin's place, and the viewer draws the box there); under 760px the panel is a
 * sheet and the viewer opens it, so its comment box is there to write in. onSpotLost hears a spot
 * that went because its page did, a load or a route change, so text written for it can be shown kept.
 */
export function useCommentMode({ frame, drop, slug, preview, sending, onClose, onPinClicked, onAttach, onSpotLost }: {
  frame: RefObject<HTMLIFrameElement | null>
  drop: Drop | undefined
  slug: string
  preview: Version | null
  sending: boolean
  onClose: () => void
  onPinClicked: (id: string, key: boolean, wide: boolean) => void
  onAttach: (wide: boolean) => void
  onSpotLost?: () => void
}): CommentMode {
  const [draft, setDraft] = useState<PinDraft>(off)
  const picking = draft.mode === 'pick' || draft.mode === 'group'
  const attached = draft.mode === 'attached' ? draft.anchor : null
  // A page of the drop a pin chip moved the frame to.
  const [frameAt, setFrameAt] = useState<{ path: string; n: number } | null>(null)
  // Pages a chip moved the frame to that never answered: their pins' spots are gone.
  const [unreachable, setUnreachable] = useState<ReadonlySet<string>>(() => new Set())
  const dropSpot = useCallback(() => setDraft(off), [])

  // Another drop starts with nothing picked, on its front page.
  const [slugSeen, setSlugSeen] = useState(slug)
  if (slugSeen !== slug) {
    setSlugSeen(slug)
    dropSpot()
    setFrameAt(null)
    setUnreachable(new Set())
  }
  // Previewing a version ends picking, which exists only on the live version, and Back to published shows
  // the live front page rather than a page a pin chip moved the frame to.
  const [previewSeen, setPreviewSeen] = useState(preview)
  if (previewSeen !== preview) {
    setPreviewSeen(preview)
    if (preview) {
      dropSpot()
      setFrameAt(null)
    }
  }

  const framed = drop !== undefined && drop.currentDeploy !== null
  const bridge = usePinBridge(frame, drop?.url ?? '', framed && !preview)
  const canPin = bridge.available === true && !preview
  const { groups, draftTexts } = bridge
  const replacing = draft.mode === 'pick' && draft.replace
  // A frame that stops answering (it went to another site, or a reload failed) drops picking and the
  // spot, so neither comes back by itself when the frame answers again.
  if (bridge.available === false && (picking || attached)) dropSpot()
  // A new live version may bring back a page that did not answer, so it is tried again.
  const liveDeploy = drop?.currentDeploy?.id ?? null
  const [liveSeen, setLiveSeen] = useState(liveDeploy)
  if (liveSeen !== liveDeploy) {
    setLiveSeen(liveDeploy)
    if (unreachable.size) setUnreachable(new Set())
  }
  // A page a chip moved the frame to that does not answer (a deploy removed it) is not left on screen:
  // the frame goes back to the front page and the pins made there say their spot is gone.
  if (frameAt && bridge.available === false && !preview) {
    setUnreachable(new Set(unreachable).add(frameAt.path))
    setFrameAt(null)
  }

  const { setMode, onPicked, onKey, onClicked, onNavigated, setPins, focus, track, path, located, onFrameLoad: bridgeLoad } = bridge

  const hasSpot = attached !== null
  // Whether a spot is attached as of the last render, for a page change that takes it away.
  const spotNow = useRef(false)
  useLayoutEffect(() => {
    spotNow.current = hasSpot
  }, [hasSpot])
  const attachedNarrow = useRef(() => {})
  useLayoutEffect(() => {
    attachedNarrow.current = () => onAttach(false)
  }, [onAttach])
  const [wide, setWide] = useState(isWide)
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const media = window.matchMedia(WIDE)
    const heard = () => {
      setWide(media.matches)
      // Narrowed with a spot attached: its box at the spot is gone, so the sheet's box is asked for.
      if (!media.matches && spotNow.current) attachedNarrow.current()
    }
    media.addEventListener('change', heard)
    return () => media.removeEventListener('change', heard)
  }, [])
  // What is drawn beside a pin is placed by that pin, which the frame reports while it is asked to:
  // the pin of the comment whose card is open, or the draft pin for the box at a spot.
  const [card, setCard] = useState<string | null>(null)
  const [page, setPage] = useState(0)
  const cardClick = useRef<((id: string, key: boolean) => void) | null>(null)
  const onCardClicked = useCallback((fn: ((id: string, key: boolean) => void) | null) => void (cardClick.current = fn), [])
  useEffect(() => {
    track(hasSpot && wide ? 'draft' : wide ? card : null)
  }, [hasSpot, wide, card, track])
  // A plain pick already left the pin in place. After a group edit the page needs the
  // whole selection, including when cancelling back to a single spot.
  useEffect(() => {
    if (draft.mode === 'group') setMode(true, draft.selection.spots)
    else if (draft.mode === 'attached') {
      if (draft.restore) setMode(false, spotsOf(draft.anchor))
    } else setMode(draft.mode === 'pick')
  }, [draft, setMode])

  const editSpots = useCallback(() => {
    if (attached) setDraft({ mode: 'group', before: attached, selection: { spots: spotsOf(attached), undo: [] } })
  }, [attached])

  const restore = useCallback((anchor: Anchor | null) => {
    if (!anchor) return dropSpot()
    setDraft({ mode: 'attached', anchor, restore: true })
    onAttach(isWide())
  }, [dropSpot, onAttach])

  const escape = useCallback(() => {
    if (draft.mode === 'off') return false
    if (draft.mode === 'group') restore(draft.before)
    else if (replacing) restore(replacing.before)
    else dropSpot()
    return true
  }, [draft, dropSpot, restore, replacing])

  const toggle = useCallback(() => {
    if (!canPin) return
    if (picking) escape()
    else setDraft({ mode: 'pick' })
  }, [canPin, picking, escape])

  // Install the listener before the next frame message can cross an Escape or a page change.
  useLayoutEffect(() => {
    onPicked((p) => {
      if (!canPin || draft.mode === 'off') {
        setMode(false)
        return
      }
      const shift = groups && p.shift
      if (attached && sending && shift) {
        setMode(false, spotsOf(attached))
        return
      }
      if (p.anchor.path !== path || (attached && !shift)) return
      if (replacing) {
        const spots = spotsOf(replacing.before)
        // Picking a surviving member keeps just one copy of that member.
        const next = spots.filter((s) => s.selector === replacing.selector || s.selector !== p.anchor.selector)
        restore(anchorOf(next.map((s) => s.selector === replacing.selector ? p.anchor : s)))
        return
      }
      if (draft.mode === 'group' || shift) {
        setDraft((current) => {
          const before = current.mode === 'attached' ? current.anchor : null
          const group = current.mode === 'group' ? current : {
            mode: 'group' as const, before, selection: { spots: before ? spotsOf(before) : [], undo: [] },
          }
          return { ...group, selection: toggleSpot(group.selection, p.anchor) }
        })
        return
      }
      setDraft({ mode: 'attached', anchor: p.anchor })
      onAttach(isWide())
    })
    return () => onPicked(null)
  }, [onPicked, draft, canPin, attached, sending, path, onAttach, setMode, groups, replacing, restore])
  useEffect(() => {
    onKey((k) => {
      if (k === 'm') toggle()
      else if (!escape()) onClose()
    })
    onClicked((id, key) => {
      const wideNow = isWide()
      if (wideNow) cardClick.current?.(id, key)
      onPinClicked(id, key, wideNow)
    })
    // A route change inside the page (a single-page site) shows another page without a load: the
    // spot belonged to the page that was showing, so it goes, as it does on a load.
    onNavigated(() => {
      setPage((n) => n + 1)
      if (spotNow.current || draft.mode === 'group' || replacing) onSpotLost?.()
      dropSpot()
    })
    return () => {
      onKey(null)
      onClicked(null)
      onNavigated(null)
    }
  }, [onKey, onClicked, onNavigated, toggle, escape, onClose, onPinClicked, onSpotLost, draft.mode, dropSpot, replacing])

  // A reload or a move to another page starts over: whatever was selected is gone with the old page.
  const onFrameLoad = useCallback(() => {
    setPage((n) => n + 1)
    if (spotNow.current || draft.mode === 'group' || replacing) onSpotLost?.()
    dropSpot()
    bridgeLoad()
  }, [bridgeLoad, onSpotLost, draft.mode, dropSpot, replacing])
  // Keep picks and undo history stable as live figures change. Only the label and
  // the outgoing anchor use the latest text, in both composers.
  const spot = useMemo(() => {
    if (!attached) return null
    const anchor = groups && draftTexts.size ? anchorOf(spotsOf(attached).map((s) => ({
      ...s, text: draftTexts.get(s.selector) ?? s.text,
    }))) : attached
    return { anchor, label: spotLabel(anchor) }
  }, [attached, groups, draftTexts])
  // Clear the selection this box sent even if its label changed during the request.
  const posted = useCallback((sent: Anchor) => {
    if (sent === spot?.anchor) setDraft((d) => d.mode === 'attached' && d.anchor === attached ? off : d)
  }, [attached, spot])

  const pins = useMemo<ThreadPins | undefined>(
    () =>
      canPin
        ? {
            path,
            located,
            setPins,
            focus,
            unreachable,
            moveTo: (to) => {
              dropSpot()
              setFrameAt((at) => ({ path: to, n: (at?.n ?? 0) + 1 }))
            },
          }
        : undefined,
    [canPin, path, located, setPins, focus, unreachable, dropSpot],
  )

  const why = canPin ? null : preview ? 'Pinning is available once published' : bridge.available === false ? "This drop can't take comments on the page" : null
  // The comment box's icon keeps its own name as its tooltip while the answer is still out.
  const unavailable = canPin ? null : (why ?? 'Pin to page')
  const selection = draft.mode === 'group' ? draft.selection : null
  const members = selection?.spots ?? (attached ? spotsOf(attached) : [])
  const lost = groups && members.find((s) => draftTexts.get(s.selector) === null)
  const missing: MissingSpot | undefined = lost ? {
    label: spotLabel(lost),
    replace: attached ? () => setDraft({ mode: 'pick', replace: { before: attached, selector: lost.selector } }) : undefined,
    remove: () => {
      if (draft.mode === 'group') {
        setDraft({ ...draft, selection: toggleSpot(draft.selection, lost) })
      } else if (members.length > 1) {
        restore(anchorOf(members.filter((s) => s !== lost)))
      } else {
        dropSpot()
        onAttach(false)
      }
    },
  } : undefined
  return {
    picking: picking && canPin,
    editSpots: groups && !replacing ? editSpots : undefined,
    missing,
    group: selection && canPin ? {
      missing,
      count: selection.spots.length,
      canUndo: selection.undo.length > 0,
      undo: () => {
        const previous = selection.undo.at(-1)
        if (draft.mode === 'group' && previous) setDraft({ ...draft, selection: { spots: previous, undo: selection.undo.slice(0, -1) } })
      },
      cancel: escape,
      done: () => {
        if (selection.spots.length) restore(anchorOf(selection.spots))
      },
    } : undefined,
    canPin,
    why,
    pins,
    boxPin: framed
      ? {
          state: picking && canPin ? 'picking' : attached ? 'attached' : 'off',
          unavailable,
          attachment: spot,
          grouping: !!selection || !!replacing,
          missing,
          editSpots: groups ? editSpots : undefined,
          onClick: toggle,
          onClear: dropSpot,
          onPosted: posted,
        }
      : undefined,
    onFrameLoad,
    frameAt: frameAt ?? undefined,
    toggle,
    escape,
    spot: canPin ? spot : null,
    clearSpot: dropSpot,
    posted,
    wide,
    tracked: bridge.tracked,
    hovered: bridge.hovered,
    highlight: bridge.highlight,
    onPress: bridge.onPress,
    onOpenDrop: bridge.onOpenDrop,
    refocus: bridge.refocus,
    onCardClicked,
    setCard,
    page,
  }
}

/** spotLabel names an attached spot for the chip: its text in quotes, or its tag when it has none. */
export function spotLabel(anchor: Anchor): string {
  if (anchor.additional?.length) return `${anchor.additional.length + 1} spots`
  const text = anchor.text.trim()
  if (!text) return anchor.tag
  // By characters, not UTF-16 units, so an emoji is never cut in half.
  const chars = Array.from(text)
  return `"${chars.length > 40 ? chars.slice(0, 39).join('') + '…' : text}"`
}
