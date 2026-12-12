import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useComments } from '../../api/queries'
import type { Comment } from '../../api/types'
import type { Located, PinSpec } from '../viewer/usePinBridge'
import { placement } from '../viewer/pinSpots'

/**
 * ThreadPins is what the thread needs from the frame, given only while the viewer can show pins: the
 * frame's page, what the pin script found, and the ways to draw, focus and reach a pin.
 */
export type ThreadPins = {
  path: string | null
  located: Map<string, Located>
  setPins: (pins: PinSpec[]) => void
  focus: (id: string) => void
  moveTo: (path: string) => void
  /** unreachable are pages a chip moved the frame to that never answered, gone since the pin was made. */
  unreachable: ReadonlySet<string>
}

/** ThreadPin is a pinned comment's number and how to show its pin, as its chip needs them. */
export type ThreadPin = {
  number: number
  gone: boolean
  onShow?: () => void
}

export type Thread = {
  query: ReturnType<typeof useComments>
  /** Open threads newest activity first, then resolved change requests: the order the sidebar shows. */
  items: Comment[]
  byId: (id: string) => Comment | undefined
  pinOf: (c: Comment) => ThreadPin | undefined
  /** The sidebar says which resolved threads it has open; only those resolved pins are drawn. */
  setOpen: (id: string, on: boolean) => void
  clearOpen: () => void
  /** Whether this comment has a pin drawn on the frame's page now. */
  onPage: (id: string) => boolean
}

/**
 * useThread is a drop's thread and its pins on the website, held by whoever shows both: the viewer,
 * so pins are drawn whether or not the panel that lists the comments is open.
 *
 * pins draws this thread's pins on the website (design 2026-10-24 sections 3.3 and 3.4): those made on
 * the frame's page, unresolved ones always and resolved ones while they are open in the sidebar. While
 * pins are shown, the thread reads all its pages, so a pinned comment past the first page is drawn too.
 * A pin chip on another page moves the frame there first and focuses the pin once the page has
 * answered. A pin the page no longer has says so under its comment; one hidden at this width shows
 * neither the line nor a pin.
 */
export function useThread(slug: string, pins: ThreadPins | undefined): Thread {
  const query = useComments(slug)
  // The server's order: open threads newest activity first, then resolved change requests, across
  // every page. The same split is kept here so a change request resolved just now moves down at once,
  // before the list is fetched again; on the server's own order it changes nothing.
  const items = useMemo(() => {
    const all = query.data?.pages.flatMap((p) => p.items) ?? []
    const done = (c: Comment) => c.changeRequest && c.resolved !== null
    return [...all.filter((c) => !done(c)), ...all.filter(done)]
  }, [query.data])
  // Resolved comments the reader has open, whose pins are drawn grey.
  const [open, setOpenSet] = useState<ReadonlySet<string>>(() => new Set())
  const setOpen = useCallback((id: string, on: boolean) => {
    setOpenSet((prev) => (prev.has(id) === on ? prev : on ? new Set([...prev, id]) : new Set([...prev].filter((x) => x !== id))))
  }, [])
  const clearOpen = useCallback(() => setOpenSet((prev) => (prev.size ? new Set() : prev)), [])
  const withPins = pins !== undefined
  const path = pins?.path ?? null
  const specs = useMemo(
    () =>
      withPins
        ? items
            .filter((c) => c.anchor && c.number !== null && c.anchor.path === path && (c.resolved === null || open.has(c.id)))
            .map((c): PinSpec => ({
              id: c.id, number: c.number!, resolved: c.resolved !== null, ...placement(c.anchor!),
              ...(c.anchor!.additional ? { additional: c.anchor!.additional.map(placement) } : {}),
            }))
        : [],
    [withPins, items, path, open],
  )
  // The specs as a value, so the frame is told again only when they change.
  const specsKey = JSON.stringify(specs)
  const setPins = pins?.setPins
  const focusPin = pins?.focus
  const unreachable = pins?.unreachable
  // A pin whose chip moved the frame, focused once its page's pins are drawn. It survives the frame
  // being between pages (no pins while it loads) and is forgotten when the frame ends up anywhere but
  // the page it left or the page it was sent to, or when that page never answered.
  const pending = useRef<{ id: string; from: string | null; to: string } | null>(null)
  useEffect(() => {
    if (!setPins) return
    const list = JSON.parse(specsKey) as PinSpec[]
    setPins(list)
    const p = pending.current
    if (p && ((path !== p.from && path !== p.to) || unreachable?.has(p.to))) pending.current = null
    else if (p && path === p.to && list.some((s) => s.id === p.id)) {
      pending.current = null
      focusPin?.(p.id)
    }
  }, [specsKey, path, setPins, focusPin, unreachable])
  const pinOf = (c: Comment): ThreadPin | undefined => {
    if (c.number === null || !c.anchor) return undefined
    if (!pins) return { number: c.number, gone: false }
    const target = c.anchor.path
    const seen = target === pins.path ? pins.located.get(c.id) : undefined
    const gone = seen?.found === false || pins.unreachable.has(target)
    const hidden = seen?.found === true && !seen.visible
    const onShow = () => {
      if (target === pins.path) pins.focus(c.id)
      else {
        pending.current = { id: c.id, from: pins.path, to: target }
        pins.moveTo(target)
      }
    }
    return { number: c.number, gone, onShow: gone || hidden ? undefined : onShow }
  }
  // While pins are shown the whole thread is read, since a pin may belong to a comment on a later page.
  const { hasNextPage, isFetchingNextPage, fetchNextPage, isSuccess } = query
  useEffect(() => {
    if (withPins && isSuccess && hasNextPage && !isFetchingNextPage) void fetchNextPage()
  }, [withPins, isSuccess, hasNextPage, isFetchingNextPage, fetchNextPage])

  // Stable while what they answer from is, so an effect can depend on them.
  const byId = useCallback((id: string) => items.find((c) => c.id === id), [items])
  const located = pins?.located
  const onPage = useCallback(
    (id: string) => {
      if (!located || !specs.some((s) => s.id === id)) return false
      const seen = located.get(id)
      return !seen || (seen.found && seen.visible)
    },
    [located, specs],
  )
  return { query, items, byId, pinOf, setOpen, clearOpen, onPage }
}
