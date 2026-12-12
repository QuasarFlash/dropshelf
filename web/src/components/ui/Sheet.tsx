import * as RD from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import { useRef, type ReactNode, type RefObject } from 'react'
import { cn } from './cn'
import ToastEcho from './ToastEcho'

/**
 * Sheet is a dialog anchored to an edge: the full settings from the viewer on the right, the sidebar
 * on phones from the left. It keeps Dialog's constraints (focus trapped, Escape and outside click,
 * focus returned) because it is the same Radix primitive underneath.
 */
export default function Sheet({
  open,
  onOpenChange,
  title,
  description,
  side = 'right',
  children,
  hideTitle,
  fallbackFocus,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  title: string
  description?: string
  side?: 'left' | 'right'
  hideTitle?: boolean
  fallbackFocus?: RefObject<HTMLElement | null>
  children: ReactNode
}) {
  // Where the focus came from, read while the opener still has it, and given back on close: these
  // sheets are opened by state, with no Radix Trigger to restore to. Same logic as Dialog.
  const opener = useRef<HTMLElement | null>(null)
  return (
    <RD.Root open={open} onOpenChange={onOpenChange}>
      <RD.Portal>
        <RD.Overlay className="fixed inset-0 z-50 bg-scrim backdrop-blur-[2px]" />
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
          onOpenAutoFocus={() => {
            const active = document.activeElement
            opener.current = active instanceof HTMLElement && active !== document.body ? active : null
          }}
          onCloseAutoFocus={(event) => {
            const back = opener.current?.isConnected ? opener.current : fallbackFocus?.current
            if (!back?.isConnected) return
            event.preventDefault()
            back.focus()
          }}
          className={cn(
            'fixed inset-y-0 z-50 flex flex-col bg-surface text-text shadow-e3 outline-none',
            side === 'right' ? 'right-0 w-full max-w-[520px] rounded-l-card' : 'left-0 w-[260px] max-w-[85vw] bg-canvas text-text',
          )}
        >
          <div className={cn('flex items-start justify-between gap-4', hideTitle ? 'px-2 pt-2' : 'px-6 pt-6 pb-2')}>
            <div className={cn('min-w-0', hideTitle && 'sr-only')}>
              <RD.Title className="text-base leading-6 font-semibold">{title}</RD.Title>
              <ToastEcho />
              {description ? <RD.Description className="mt-1 text-label text-text-muted">{description}</RD.Description> : <RD.Description className="sr-only">{title}</RD.Description>}
            </div>
            <RD.Close aria-label="Close" className="-mt-1 -mr-2 grid size-8 shrink-0 place-items-center rounded-md text-text-muted hover:bg-hover hover:text-text focus-ring">
              <X className="size-4" aria-hidden="true" />
            </RD.Close>
          </div>
          <div className="relative min-h-0 flex-1 overflow-y-auto">{children}</div>
        </RD.Content>
      </RD.Portal>
    </RD.Root>
  )
}
