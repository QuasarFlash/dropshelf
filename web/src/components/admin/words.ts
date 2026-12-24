import { detailOf } from '../../api/client'
import { BatchStopped } from '../../api/queries'
import { formatBytes, formatCount } from '../../lib/format'
import { daysOf } from '../../lib/retention'

/** disableConsequences is what disabling a member does, in the order the reader cares about. */
export const disableConsequences = 'They are signed out of the dashboard and of every drop within thirty seconds. Their drops stay up. An admin can re-enable them from Admin, under Users.'

/**
 * barShell is the selection bar itself, the drop list's (components/drops/SelectionBar) and every
 * admin table's: v2's .selbar, inverse, on the e3 shadow, sticking 16px above the bottom, centred and
 * as wide as its buttons. It arrives in 200ms on the v2 easing.
 */
export const barShell =
  'sticky bottom-4 z-30 mx-auto mt-4 flex w-fit max-w-full flex-wrap items-center gap-1.5 rounded-card bg-inverse py-1.5 pr-1.5 pl-3.5 text-label font-medium text-inverse-foreground shadow-e3 animate-in fade-in zoom-in-[.98] duration-200 ease-v2 motion-reduce:animate-none'

/**
 * barAction is a button in the selection bar, the drop list's and every admin table's: a 28px
 * button with no fill on the inverse bar, a light fill on hover, the inverse accent for the focus ring.
 */
export const barAction =
  'inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 text-label font-medium text-inverse-foreground transition-colors duration-[120ms] hover:bg-inverse-foreground/[.12] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-inverse-accent disabled:opacity-50 [&>svg]:size-[15px]'

/** barDanger marks a destructive action in the bar (Delete, Disable): red on the inverse surface. */
export const barDanger = 'text-inverse-danger!'

/** barSep is the thin rule between the bar's count, its actions and Clear selection. */
export const barSep = 'mx-1 h-[18px] w-px shrink-0 bg-current opacity-20'

/**
 * stoppedSentence says how far a batch got and why it stopped: "Disabled 2 of 5 members. It stopped
 * at kari@example.com: This is the last enabled admin." lead says what the done ones had done, given
 * how many of how many; a refusal that is not a BatchStopped (the request never left) is said as it is.
 */
export function stoppedSentence(e: Error, total: number, lead: (done: number, total: number) => string): string {
  if (!(e instanceof BatchStopped)) return detailOf(e)
  return `${lead(e.done, total)} It stopped at ${e.item}: ${detailOf(e.refusal)}`
}

/** keptWords is a retention as a line: "Kept for 7 days", "Kept forever". */
export function keptWords(retention: string): string {
  if (retention === 'forever') return 'Kept forever'
  const d = daysOf(retention)
  return Number.isFinite(d) ? `Kept for ${formatCount(d, 'day')}` : `Kept for ${retention}`
}

/** storage is a size on the admin screens: decimal like every size on the dashboard, and "0 MB" for none rather than "0 B". */
export function storage(bytes: number): string {
  return bytes === 0 ? '0 MB' : formatBytes(bytes)
}

const dayFormat = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })

/** dateWords is a date as the admin screens write one: "5 Jan 2026". */
export function dateWords(iso: string): string {
  return dayFormat.format(new Date(iso)).replace('Sept', 'Sep')
}

export const states = { all: 'All', online: 'Online', unpublished: 'Not published', archived: 'Archived' }
