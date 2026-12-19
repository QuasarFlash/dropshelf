import { AlertCircle, AlertTriangle, Database, Files, Server } from 'lucide-react'
import type { ReactNode } from 'react'
import Button from '../ui/Button'
import { cn } from '../ui/cn'

/**
 * EmptyState is v2's empty state (design-system.html, Empty states): an icon tile on the sunken fill,
 * one sentence, a help line only when it adds something, and the action that fills the space.
 */
export function EmptyState({ icon, title, help, action, compact = false }: { icon: ReactNode; title: string; help?: string; action?: ReactNode; compact?: boolean }) {
  return (
    <div className={cn('grid place-items-center gap-1.5 text-center', compact ? 'px-6 py-8' : 'px-6 py-14')}>
      <span aria-hidden="true" className="mb-2 grid size-10 place-items-center rounded-card bg-sunken text-text-muted shadow-[inset_0_0_0_1px_var(--line)] [&_svg]:size-[18px]">
        {icon}
      </span>
      <p className="text-base font-semibold">{title}</p>
      {help && <p className="max-w-md text-label text-text-muted">{help}</p>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  )
}

/** LoadFailed is a read that failed, as a soft red callout with Try again. */
export function LoadFailed({ what, detail, onRetry }: { what: string; detail?: string; onRetry: () => void }) {
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-card bg-danger-soft px-3.5 py-2.5">
      <AlertCircle className="size-4 shrink-0 text-danger" aria-hidden="true" />
      <p role="alert" className="min-w-0 flex-1 text-label text-text">
        {what} {detail}
      </p>
      <Button variant="secondary" size="sm" onClick={onRetry}>
        Try again
      </Button>
    </div>
  )
}

/** SkeletonRows is a list's loading state: a status for screen readers and still rows in a rounded group. */
export function SkeletonRows({ label, rows }: { label: string; rows: number }) {
  return (
    <div>
      <p role="status" className="sr-only">
        {label}
      </p>
      <div aria-hidden="true" className="overflow-hidden rounded-card shadow-[0_0_0_1px_var(--line)]">
        {Array.from({ length: rows }, (_, i) => (
          <div key={i} className="flex h-[52px] items-center gap-3 border-t border-line px-3.5 first:border-t-0">
            <span className="h-3 w-40 rounded-sm bg-sunken" />
            <span className="h-3 w-24 rounded-sm bg-sunken" />
          </div>
        ))}
      </div>
    </div>
  )
}

/**
 * Note is a callout (design-system.html, Callouts): a soft fill with no border, the icon in the
 * tone's colour and the words in the text colour. Amber needs attention, red is a failure.
 */
export function Note({ tone, role, children, className }: { tone: 'warning' | 'danger'; role?: 'alert' | 'status'; children: ReactNode; className?: string }) {
  const Icon = tone === 'warning' ? AlertTriangle : AlertCircle
  return (
    <div role={role} tabIndex={role === 'alert' ? -1 : undefined} className={cn('flex gap-2.5 rounded-card px-3.5 py-2.5 text-label text-text outline-none', tone === 'warning' ? 'bg-warning-soft' : 'bg-danger-soft', className)}>
      <Icon className={cn('mt-0.5 size-4 shrink-0', tone === 'warning' ? 'text-warning' : 'text-danger')} aria-hidden="true" />
      <div className="min-w-0 space-y-2">{children}</div>
    </div>
  )
}

const dotTones = { success: 'text-success', warning: 'text-warning', danger: 'text-danger', neutral: 'text-text-muted', off: 'text-text-muted' }

/**
 * DotWord is a status in a row (design-system.html, Status, .dotword): a 7px dot and a word in the
 * tone's colour, with no fill. off draws the dot as a ring, for something not connected or not on.
 */
export function DotWord({ tone, children }: { tone: keyof typeof dotTones; children: ReactNode }) {
  return (
    <span className={cn("inline-flex items-center gap-[7px] text-label font-medium whitespace-nowrap before:size-[7px] before:shrink-0 before:rounded-full before:content-['']", dotTones[tone], tone === 'off' ? 'before:shadow-[inset_0_0_0_1.5px_currentColor]' : 'before:bg-current')}>
      {children}
    </span>
  )
}

/** Opt is "Optional" after a field's label, in faint text, with the space before it a reader needs. */
export function Opt() {
  return (
    <>
      {' '}
      <span className="ml-0.5 font-normal text-faint">Optional</span>
    </>
  )
}

/** backLink is the way back to Sources above a source's page and All grants: muted, with its arrow. */
export const backLink = 'inline-flex h-7 items-center gap-1.5 rounded-md text-label font-medium text-text-muted hover:text-text focus-ring [&_svg]:size-4'

/** FieldError is an error under a field, tied to it by id. */
export function FieldError({ id, children }: { id: string; children: ReactNode }) {
  return (
    <p id={id} className="flex items-center gap-1 text-xs text-danger">
      <AlertCircle className="size-3.5 shrink-0" aria-hidden="true" />
      {children}
    </p>
  )
}

/**
 * KindTile is a source's kind as its icon in v2's tile (design-system.html, Lists, .tile): a database
 * or an MCP server. It is always beside the kind's word or under a heading that says it, so the kind
 * is never told by the picture alone.
 */
export function KindTile({ kind, size = 'sm' }: { kind: string; size?: 'sm' | 'lg' }) {
  const Icon = kind === 'mcp' ? Server : kind === 'documents' ? Files : Database
  return (
    <span aria-hidden="true" className={cn('grid shrink-0 place-items-center bg-sunken text-text shadow-[inset_0_0_0_1px_var(--line)]', size === 'lg' ? 'size-9 rounded-md [&_svg]:size-[17px]' : 'size-6 rounded-sm text-text-muted [&_svg]:size-3.5')}>
      <Icon />
    </span>
  )
}
