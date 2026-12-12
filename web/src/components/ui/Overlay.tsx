import * as RD from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import type { ReactNode, Ref } from 'react'
import { cn } from './cn'
import ToastEcho from './ToastEcho'

const widths = { md: 'min-[760px]:max-w-[640px]', lg: 'min-[760px]:max-w-[720px]' }

/**
 * Overlay is the drop viewer's window, smaller and sized to its content, for the detail of a row:
 * a modal dialog over the dimmed page, Close first in a pinned header, a body that scrolls, and a
 * pinned foot. Its top sits 32px from the top and it grows downwards, so Close and the header's own
 * controls stay put while the content changes. Under 760px it is the whole screen.
 *
 * Closing is the caller's: Esc, a click on the backdrop and Close all call onRequestClose, so a
 * window with unsaved changes can ask inside itself first rather than closing. The focus moves in
 * on open (to Close, unless onOpenAutoFocus places it) and, on close, to what returnFocus names:
 * these windows are opened by state from a row, with no Radix Trigger, so Radix alone would leave
 * the focus on the page's body.
 */
export default function Overlay({
  title,
  titleClassName,
  subtitle,
  headerRight,
  footer,
  width = 'lg',
  onRequestClose,
  onOpenAutoFocus,
  onCloseAutoFocus,
  returnFocus,
  titleRef,
  children,
}: {
  title: ReactNode
  titleClassName?: string
  subtitle?: ReactNode
  headerRight?: ReactNode
  footer?: ReactNode
  width?: keyof typeof widths
  onRequestClose: () => void
  onOpenAutoFocus?: (e: Event) => void
  onCloseAutoFocus?: (e: Event) => void
  returnFocus?: () => HTMLElement | null | undefined
  titleRef?: Ref<HTMLHeadingElement>
  children: ReactNode
}) {
  return (
    <RD.Root
      open
      onOpenChange={(o) => {
        if (!o) onRequestClose()
      }}
    >
      <RD.Portal>
        <RD.Overlay className="fixed inset-0 z-40 bg-scrim backdrop-blur-[2px] data-[state=open]:animate-in data-[state=open]:fade-in data-[state=open]:duration-200 motion-reduce:animate-none" />
        <RD.Content
          aria-modal="true"
          // The line under the title describes the window; without one there is nothing to point at.
          {...(subtitle ? {} : { 'aria-describedby': undefined })}
          onOpenAutoFocus={onOpenAutoFocus}
          onCloseAutoFocus={(e) => {
            onCloseAutoFocus?.(e)
            if (e.defaultPrevented || !returnFocus) return
            const back = returnFocus()
            if (back?.isConnected) {
              e.preventDefault()
              back.focus()
            }
          }}
          onPointerDownOutside={(e) => {
            if ((e.target as HTMLElement | null)?.closest('[data-toast-region]')) e.preventDefault()
          }}
          onEscapeKeyDown={(e) => {
            if ((e.target as HTMLElement | null)?.closest?.('[data-escape-stays]')) e.preventDefault()
          }}
          className={cn(
            'fixed z-40 flex flex-col bg-surface text-text outline-none',
            'inset-0 min-[760px]:inset-x-12 min-[760px]:top-8 min-[760px]:bottom-auto min-[760px]:mx-auto min-[760px]:max-h-[calc(100vh-4rem)] min-[760px]:rounded-card min-[760px]:shadow-e3',
            'data-[state=open]:animate-in data-[state=open]:fade-in data-[state=open]:zoom-in-[.985] data-[state=open]:slide-in-from-bottom-2 data-[state=open]:duration-[320ms] data-[state=open]:ease-v2 motion-reduce:animate-none',
            widths[width],
          )}
        >
          <header className="flex min-h-14 shrink-0 items-start gap-3 px-4 py-2.5 shadow-[inset_0_-1px_0_var(--line)]">
            <RD.Close asChild>
              <button type="button" aria-label="Close" title="Close (Esc)" className="grid size-8 shrink-0 place-items-center rounded-md text-text-muted hover:bg-hover hover:text-text focus-ring">
                <X className="size-4" aria-hidden="true" />
              </button>
            </RD.Close>
            <div className="min-w-0 flex-1 pt-1.5">
              <RD.Title ref={titleRef} tabIndex={-1} className={cn('truncate text-base leading-6 font-semibold outline-none', titleClassName)}>
                {title}
              </RD.Title>
              <ToastEcho />
              {subtitle && <RD.Description className="truncate text-xs text-muted-foreground">{subtitle}</RD.Description>}
            </div>
            {headerRight && <div className="flex shrink-0 items-center gap-1">{headerRight}</div>}
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto px-6 py-5">{children}</div>
          {footer && <footer className="shrink-0 px-6 py-3 shadow-[inset_0_1px_0_var(--line)]">{footer}</footer>}
        </RD.Content>
      </RD.Portal>
    </RD.Root>
  )
}
