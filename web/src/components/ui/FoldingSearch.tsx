import { Search } from 'lucide-react'
import { useId, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useKey } from '../../hooks/useKey'
import Button from './Button'
import { cn } from './cn'
import Tooltip from './Tooltip'

// The keyboard hint inside the open search field.
const kbd = 'inline-grid h-5 min-w-5 place-items-center rounded-sm bg-sunken px-[5px] font-mono text-[11px] leading-none font-medium text-text-muted shadow-[inset_0_0_0_1px_var(--line)]'

/**
 * FoldingSearch is the toolbars' search (design-system.html, Fields: search): an icon until it is
 * wanted. A click or `/` opens it into a field that grows from the icon's width; it folds again when it
 * loses focus empty, words keep it open, and Escape clears it, then folds it once it is empty. label
 * names the icon, the field and its placeholder at once. One per page, since it answers `/`.
 *
 * fill is for a bar that wraps, like Admin's: open, the field is as wide as the free space left on its
 * line, up to its usual 240px and never narrower than the icon, measured again whenever the bar
 * changes size. It never asks for more room than the line has, so opening it never moves the tools to
 * another line. CSS alone cannot say this: a field's padding and percentages count as room wanted.
 */
export default function FoldingSearch({ label, value, onChange, fill = false, className }: { label: string; value: string; onChange: (v: string) => void; fill?: boolean; className?: string }) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState(value !== '')
  const shown = open || value !== ''
  const box = useRef<HTMLDivElement>(null)
  // null until measured; the field holds the icon's 32px till then, so the line it is measured on is the line it stays on.
  const [room, setRoom] = useState<number | null>(null)

  useLayoutEffect(() => {
    const me = box.current
    const bar = me?.parentElement
    if (!fill || !shown || !me || !bar) {
      setRoom(null)
      return
    }
    const measure = () => {
      const gap = parseFloat(getComputedStyle(bar).columnGap) || 0
      const others = [...bar.children].filter((c) => c !== me)
      const used = others.reduce((sum, c) => sum + c.getBoundingClientRect().width, 0) + gap * others.length
      setRoom(Math.max(32, Math.min(240, Math.floor(bar.clientWidth - used))))
    }
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const watch = new ResizeObserver(measure)
    watch.observe(bar)
    return () => watch.disconnect()
  }, [fill, shown])

  // Opening renders the field before the focus call, which flushSync guarantees from an event handler.
  function openAndFocus() {
    flushSync(() => setOpen(true))
    field.current?.focus()
  }
  useKey('/', (e) => {
    e.preventDefault()
    openAndFocus()
  })

  return (
    <div ref={box} role="search" style={fill && shown ? { width: room ?? 32 } : undefined} className={cn('flex items-center', className)}>
      {!shown && (
        <Tooltip label={<>Search <kbd className="rounded-sm bg-white/12 px-1 font-mono text-[11px] dark:bg-black/10">/</kbd></>} side="bottom">
          <Button variant="ghost" size="icon" aria-label={label} onClick={openAndFocus}>
            <Search aria-hidden="true" />
          </Button>
        </Tooltip>
      )}
      <div className={cn('relative flex items-center max-sm:flex-1', fill && 'w-full', !shown && 'hidden')}>
        <Search aria-hidden="true" className="pointer-events-none absolute left-2.5 size-[15px] text-faint" />
        <label htmlFor={`${id}-q`} className="sr-only">
          {label}
        </label>
        <input
          id={`${id}-q`}
          ref={field}
          type="search"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          // Leaving the field folds it, unless it holds words, which keep it shown.
          onBlur={() => setOpen(false)}
          onKeyDown={(e) => {
            if (e.key === 'Escape') {
              if (value === '') field.current?.blur()
              else onChange('')
              e.stopPropagation()
            }
          }}
          placeholder={label}
          autoComplete="off"
          spellCheck={false}
          // The field grows from the icon's width as it opens, and not at all with reduced motion.
          // With fill, the field is as wide as the room measured for it.
          className={cn(
            'h-8 rounded-md',
            fill ? 'w-full' : 'w-60 starting:w-8 max-sm:w-full',
            'border border-line-field bg-surface pr-11 pl-8 text-label text-text transition-[width] duration-200 ease-v2 outline-none placeholder:text-faint hover:border-text-muted focus:border-focus focus:shadow-[0_0_0_3px_color-mix(in_srgb,var(--focus)_22%,transparent)] motion-reduce:transition-none [&::-webkit-search-cancel-button]:hidden',
          )}
        />
        <kbd aria-hidden="true" className={cn(kbd, 'pointer-events-none absolute right-2')}>
          Esc
        </kbd>
      </div>
    </div>
  )
}
