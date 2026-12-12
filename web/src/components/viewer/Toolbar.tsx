import { Check, Monitor, Smartphone, Tablet, Undo2, X } from 'lucide-react'
import { useLayoutEffect, useRef, type ReactNode } from 'react'
import PinGlyph from '../drop/PinGlyph'
import MissingSpotNotice, { type MissingSpot } from '../drop/MissingSpotNotice'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'
import type { Width } from './Stage'
import { MAX_SPOTS } from './pinSpots'

export type GroupTools = {
  missing?: MissingSpot
  count: number
  canUndo: boolean
  undo: () => void
  cancel: () => void
  done: () => void
}

export type ToolbarPin = {
  /** A spot is being picked on the website. */
  picking: boolean
  /** A spot can be picked now. */
  canPin: boolean
  /** Why not, when that is known: shown as the button's tooltip. */
  why: string | null
  onToggle: () => void
  groups?: boolean
  group?: GroupTools
}


// A tool is a 32px circle with a 16px icon. Pressed, it takes the teal text on the soft teal fill.
export const tool =
  'grid size-8 shrink-0 cursor-pointer place-items-center rounded-full text-text-muted transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring aria-pressed:bg-accent-soft aria-pressed:text-accent-text [&_svg]:size-4'

const widths: { value: Width; label: string; icon: ReactNode }[] = [
  { value: 'desktop', label: 'Desktop', icon: <Monitor aria-hidden="true" /> },
  { value: 'tablet', label: 'Tablet', icon: <Tablet aria-hidden="true" /> },
  { value: 'phone', label: 'Phone', icon: <Smartphone aria-hidden="true" /> },
]

/**
 * Toolbar is the pill that floats over the website in the viewer (design-system.html, the viewer's
 * dock): Pin a comment, then the device widths. It is drawn by the viewer on a layer over the frame,
 * never by the page, on the raised surface with the e3 shadow, so it follows the theme and stands
 * off the page under it.
 *
 * Pin a comment does what the comment box's Pin to page and M do. While a spot is being picked the
 * toolbar says how to pick and how to stop, in place of the widths, and the same button stays where
 * it was, pressed: it holds the focus, so M and Esc keep reaching the viewer, and a second press
 * stops. A pin that cannot be placed stays focusable, so its tooltip can say why.
 *
 * The widths and their divider hide together below 1024px, where the frame is too narrow for them
 * to mean anything.
 */
export default function Toolbar({ width, onWidth, pin, data }: { width: Width; onWidth: (w: Width) => void; pin: ToolbarPin; data?: ReactNode }) {
  if (pin.group) return <GroupToolbar {...pin.group} />
  return (
    <div role="toolbar" aria-label="Drop tools" className="pointer-events-auto flex h-11 max-w-full items-center gap-0.5 rounded-full bg-raised px-1.5 whitespace-nowrap text-text shadow-e3">
      <Tooltip label={pin.picking ? 'Stop picking' : (pin.why ?? 'Pin a comment')}>
        <button
          type="button"
          aria-label="Pin a comment"
          aria-pressed={pin.picking}
          aria-disabled={pin.canPin ? undefined : true}
          onClick={pin.canPin ? pin.onToggle : undefined}
          className={cn(tool, !pin.canPin && 'cursor-default opacity-50 hover:bg-transparent hover:text-text-muted')}
        >
          <PinGlyph />
        </button>
      </Tooltip>
      {!pin.picking && data}
      {pin.picking ? (
        <>
          <p role="status" className="pr-3 pl-1.5 text-label font-medium whitespace-nowrap">
            Click the part you mean · <kbd className="mx-0.5 inline-grid h-5 min-w-5 place-items-center rounded-sm bg-sunken px-[5px] font-mono text-micro font-medium text-text-muted shadow-[inset_0_0_0_1px_var(--line)]">Esc</kbd> to stop
          </p>
          {pin.groups && <span className="hidden border-l border-line-strong px-3 text-label text-text-muted pointer-fine:@min-[440px]:inline">Shift-click to group</span>}
        </>
      ) : (
        <div className="hidden items-center gap-0.5 lg:flex">
          <span data-divider aria-hidden="true" className="mx-1.5 h-4 w-px bg-line-strong" />
          <div role="group" aria-label="Width" className="flex items-center gap-0.5">
            {widths.map((w) => (
              <Tooltip key={w.value} label={w.label}>
                <button type="button" aria-label={w.label} aria-pressed={w.value === width} onClick={() => onWidth(w.value)} className={tool}>
                  {w.icon}
                </button>
              </Tooltip>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

function GroupToolbar({ count, canUndo, undo, cancel, done, missing }: GroupTools) {
  const bar = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    bar.current?.focus({ preventScroll: true })
  }, [])
  return (
    <div ref={bar} tabIndex={-1} role="toolbar" aria-label="Drop tools" className="pointer-events-auto flex h-11 max-w-full items-center gap-0.5 rounded-full bg-raised pr-1.5 pl-3.5 text-label whitespace-nowrap text-text shadow-e3 focus:outline-none">
      {missing && (
        <div className="absolute bottom-full left-1/2 mb-2 w-80 max-w-full -translate-x-1/2 rounded-md bg-raised shadow-e3">
          <MissingSpotNotice spot={missing} />
        </div>
      )}
      <p role="status" className="flex items-center gap-1.5 font-medium">
        <PinGlyph filled className="size-4 text-accent-text" />
        <span className="text-accent-text tabular-nums">{count} {count === 1 ? 'spot' : 'spots'}</span>
        {count === MAX_SPOTS ? (
          <span className="text-text-muted">· Limit reached</span>
        ) : (
          <span className="text-text-muted @max-[356px]:sr-only">
            · <span className="pointer-fine:hidden">Tap</span><span className="hidden pointer-fine:inline">Click</span> to add or remove
          </span>
        )}
      </p>
      <span aria-hidden="true" className="mx-1.5 h-4 w-px bg-line-strong" />
      <Tooltip label="Undo selection">
        <Button size="icon" variant="ghost" aria-label="Undo selection" disabled={!canUndo} onClick={undo} className="rounded-full"><Undo2 aria-hidden="true" /></Button>
      </Tooltip>
      <Tooltip label="Cancel selection">
        <Button size="icon" variant="ghost" aria-label="Cancel selection" onClick={cancel} className="rounded-full"><X aria-hidden="true" /></Button>
      </Tooltip>
      <Tooltip label="Done selecting">
        <Button size="icon" aria-label="Done selecting" disabled={!count} onClick={done} className="rounded-full shadow-none"><Check aria-hidden="true" /></Button>
      </Tooltip>
    </div>
  )
}
