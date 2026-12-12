import type { ReactNode } from 'react'
import { cn } from './cn'

/**
 * TitleCount is a title and its count, "My drops 12", inline, for a heading or a tooltip (v2: the
 * count in Geist Mono, faint, set apart by space alone). A tooltip passes its own colours, with !
 * since cn does not merge classes. Screen readers hear "Drops, 12": the caller's heading gets that as
 * its name with titleCountName (lib/format). dividerClassName is kept for callers; there is no divider.
 */
export default function TitleCount({ title, count, className, countClassName }: { title: ReactNode; count: number; className?: string; countClassName?: string; dividerClassName?: string }) {
  return (
    <span className={cn('inline-flex items-baseline gap-2.5', className)}>
      {title}
      <span className={cn('font-mono text-[0.8125em] font-medium tabular-nums text-faint', countClassName)}>{count.toLocaleString('en-GB')}</span>
    </span>
  )
}
