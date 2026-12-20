import * as RD from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import { useRef, type ReactNode, type RefObject } from 'react'
import { cn } from './cn'
import ToastEcho from './ToastEcho'

const sizes = { md: 'w-[28rem]', lg: 'w-[35rem]', wide: 'w-[42rem]', xl: 'w-[56rem]' }

/**
 * Dialog is the one modal shape: a titled panel that traps focus while it is up, closes on Escape or
 * a click outside, and gives focus back to whatever opened it. All three are Radix's, which is why
 * this wrapper exists rather than a hand-rolled overlay: they are the accessibility constraint the
 * whole dashboard is written under, and none of them is worth reimplementing per dialog.
 *
 * A description is always rendered, because a dialog with an aria-describedby pointing at nothing is
 * worse than none: when the caller has no sentence to add, the title stands in and is hidden.
 *
 * fallbackFocus is where the focus goes when the opener did not survive the dialog: what the caller
 * names has to be on screen in every case the dialog can end in, and only the caller knows that,
 * which is why this asks for it rather than guessing at a heading or a landmark of its own.
 *
 * The look is v2's dialog (design-system.html, Dialog): --raised, 12px corners, --e3, an icon tile,
 * a title and one line on what it does, the body, then the footer; the backdrop is --scrim with
 * a 2px blur, and the panel rises in.
 */
export default function Dialog({
  open,
  onOpenChange,
  title,
  description,
  fallbackFocus,
  size = 'md',
  footer,
  icon,
  ai = false,
  top = false,
  children,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  title: string
  description?: string
  fallbackFocus?: RefObject<HTMLElement | null>
  size?: keyof typeof sizes
  footer?: ReactNode
  /** icon is drawn in a 36px tile before the title: neutral, or iris when ai (an agent is involved). */
  icon?: ReactNode
  ai?: boolean
  /** top pins the panel's top edge at 12% of the window (2rem at least) instead of centring it, for a
   *  dialog whose height changes while it is open: the head stays put and only the foot moves. */
  top?: boolean
  children: ReactNode
}) {
  // Whatever held the focus when this dialog opened, so that closing it gives the focus back. Radix
  // restores to its own Trigger, and these dialogs have none: they are opened from a row by state,
  // so left to itself the focus would land nowhere and a keyboard reader would be returned to the
  // top of the document. It is read in the open handler below, which Radix fires while the opener
  // still has the focus, and not in an effect, by which time the panel holds it.
  const opener = useRef<HTMLElement | null>(null)

  return (
    <RD.Root open={open} onOpenChange={onOpenChange}>
      <RD.Portal>
        <RD.Overlay className="fixed inset-0 z-50 bg-scrim backdrop-blur-[2px] data-[state=closed]:animate-out data-[state=closed]:fade-out data-[state=open]:animate-in data-[state=open]:fade-in" />
        <RD.Content
          aria-modal="true"
          // A click on a toast's action is not a click outside: the toast floats over every dialog.
          onPointerDownOutside={(e) => {
            if ((e.target as HTMLElement | null)?.closest('[data-toast-region]')) e.preventDefault()
          }}
          onEscapeKeyDown={(e) => {
            // A control that handles Escape itself (the reply box) keeps it; the modal stays.
            if ((e.target as HTMLElement | null)?.closest?.('[data-escape-stays]')) e.preventDefault()
          }}
          className={cn(
            'fixed left-1/2 z-50 flex max-w-[calc(100vw-2rem)] -translate-x-1/2 flex-col rounded-card bg-raised text-text shadow-e3 outline-none data-[state=open]:animate-in data-[state=open]:fade-in data-[state=open]:slide-in-from-bottom-2 motion-reduce:animate-none',
            top ? 'top-[max(2rem,12vh)] max-h-[calc(100vh-max(2rem,12vh)-2rem)]' : 'top-1/2 max-h-[90vh] -translate-y-1/2',
            sizes[size],
          )}
          // The default is not prevented, so Radix goes on to move the focus into the panel, which
          // is the trap. This only records where it came from.
          onOpenAutoFocus={() => {
            // body is no opener: a menu item that has unmounted leaves the focus there, and the
            // caller's fallback is the answer then.
            const active = document.activeElement
            opener.current = active instanceof HTMLElement && active !== document.body ? active : null
          }}
          onCloseAutoFocus={(event) => {
            // An opener that has gone with its row, which is what a delete leaves behind, is not
            // something Radix can be left to: with no Trigger it has nothing to restore to, so the
            // focus would land on document.body and a keyboard reader would be returned to the top
            // of the document. The caller's fallback is the answer, and a detached one is no answer
            // either, so it is checked too rather than trusted.
            const back = opener.current?.isConnected ? opener.current : fallbackFocus?.current
            if (!back?.isConnected) return
            event.preventDefault()
            back.focus()
          }}
        >
          <div className="flex items-start justify-between gap-3 px-5 pt-5 pb-1">
            {icon && (
              <span aria-hidden="true" className={cn('grid size-9 shrink-0 place-items-center rounded-md [&_svg]:size-[18px]', ai ? 'bg-ai-soft text-ai' : 'bg-sunken text-text')}>
                {icon}
              </span>
            )}
            <div className="min-w-0 flex-1">
              <RD.Title className="text-base leading-6 font-semibold wrap-anywhere">{title}</RD.Title>
              <ToastEcho />
              {description ? <RD.Description className="mt-1 text-label text-text-muted">{description}</RD.Description> : <RD.Description className="sr-only">{title}</RD.Description>}
            </div>
            {/* The X's right edge lines up with the content's: the 36px button reaches 14px past it,
                its 10px padding and the glyph's own 4px inside its 16px box. */}
            <RD.Close aria-label="Close" className="-mt-1.5 -mr-2 grid size-8 shrink-0 place-items-center rounded-md text-text-muted hover:bg-hover hover:text-text focus-ring">
              <X className="size-4" aria-hidden="true" />
            </RD.Close>
          </div>
          <div className="relative min-h-0 flex-1 space-y-3.5 overflow-y-auto px-5 pt-4 pb-5">{children}</div>
          {/* The footer's own ground follows the panel's bottom corners, or it paints square ones over them. */}
          {footer && <div className="flex flex-wrap items-center justify-end gap-2 rounded-b-card px-5 pb-5">{footer}</div>}
        </RD.Content>
      </RD.Portal>
    </RD.Root>
  )
}
