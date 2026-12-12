import { useEffect, useId, useRef, type KeyboardEvent, type RefObject } from 'react'
import { REACTIONS, type ReactionName } from '../../lib/reactions'
import { cn } from '../ui/cn'

/**
 * ReactionPicker is the row of eight emoji React opens (design 2026-11-09): a round popover pill, the
 * ones you already gave tinted teal. It takes the focus when it opens, on the first emoji you have not
 * given; Left and Right move along the row and wrap, Enter or Space picks.
 *
 * onClose(refocus) asks the caller to close it: true after Esc, when the focus goes back to React;
 * false after a click outside or a Tab away, when the focus is already where the reader put it. A
 * click on anchor (React itself) is left to anchor's own handler, which toggles the picker.
 *
 * The caller places it: it is absolutely positioned under the action row, at its right.
 */
export default function ReactionPicker({ id, mine, onPick, onClose, anchor }: {
  /** id is what React's aria-controls names; one is made when the caller gives none. */
  id?: string
  mine: string[]
  onPick: (emoji: ReactionName) => void
  onClose: (refocus: boolean) => void
  anchor: RefObject<HTMLButtonElement | null>
}) {
  const own = useId()
  const box = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  useEffect(() => {
    close.current = onClose
  })

  useEffect(() => {
    const buttons = [...(box.current?.querySelectorAll<HTMLButtonElement>('button') ?? [])]
    ;(buttons.find((b) => b.getAttribute('aria-pressed') === 'false') ?? buttons[0])?.focus({ preventScroll: true })
    // Under the last comment it can hang below the panel's edge, so it is brought into view.
    box.current?.scrollIntoView?.({ block: 'nearest' })
  }, [])

  useEffect(() => {
    const el = box.current
    if (!el) return
    const down = (e: PointerEvent) => {
      const t = e.target as Node
      if (el.contains(t) || anchor.current?.contains(t)) return
      close.current(false)
    }
    const out = (e: FocusEvent) => {
      const to = e.relatedTarget as Node | null
      if (to && !el.contains(to) && !anchor.current?.contains(to)) close.current(false)
    }
    document.addEventListener('pointerdown', down)
    el.addEventListener('focusout', out)
    return () => {
      document.removeEventListener('pointerdown', down)
      el.removeEventListener('focusout', out)
    }
  }, [anchor])

  function onKey(e: KeyboardEvent<HTMLButtonElement>) {
    // Tab or Shift+Tab leaves the picker and closes it; the focus moves on as usual. (Shift+Tab lands
    // on React, which the focusout rule lets keep it open for a click.)
    if (e.key === 'Tab') {
      close.current(false)
      return
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      close.current(true)
      return
    }
    const step = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
    if (!step) return
    e.preventDefault()
    const buttons = [...(box.current?.querySelectorAll<HTMLButtonElement>('button') ?? [])]
    const at = buttons.indexOf(e.currentTarget)
    buttons[(at + step + buttons.length) % buttons.length]?.focus()
  }

  return (
    <div
      ref={box}
      id={id ?? own}
      role="group"
      aria-label="Pick a reaction"
      data-escape-stays
      className="absolute top-full right-0 z-20 mt-1 flex gap-px rounded-full bg-raised p-1 shadow-e3 motion-safe:animate-[reaction-rise_140ms_var(--ease-v2)]"
    >
      {REACTIONS.map((r) => {
        const yours = mine.includes(r.name)
        return (
          <button
            key={r.name}
            type="button"
            aria-label={`React with ${r.label}`}
            aria-pressed={yours}
            // The arrows move along the row, so the emoji are out of the Tab order and Tab leaves the
            // picker, which closes it.
            tabIndex={-1}
            onKeyDown={onKey}
            onClick={() => onPick(r.name)}
            className={cn(
              'grid size-8 place-items-center rounded-full text-[19px] leading-none transition-transform duration-[120ms] outline-none hover:bg-hover focus-visible:bg-hover motion-safe:hover:scale-115 motion-safe:focus-visible:scale-115 motion-reduce:transition-none forced-colors:focus-visible:outline-2 forced-colors:focus-visible:outline-offset-1 forced-colors:focus-visible:outline-[Highlight]',
              yours && 'bg-accent-soft shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--accent)_35%,transparent)]',
            )}
          >
            <span aria-hidden="true">{r.glyph}</span>
          </button>
        )
      })}
    </div>
  )
}
