import { Archive, File, History, Package, TriangleAlert } from 'lucide-react'
import { useId, useState } from 'react'
import type { Instance } from '../../api/types'
import { dropsShort, dropsWords, limitLines, storageShort, storageWords, usageWords, type Meter } from '../../lib/usage'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'

const C = 2 * Math.PI * 9

/**
 * Ring is one budget as a ring that fills clockwise from the top as it is used: teal, amber from 80%,
 * red from 95%; a dashed circle with no limit. Decorative: the numbers are in the button's name.
 */
export function Ring({ meter, size = 22 }: { meter: Meter; size?: number }) {
  const fraction = meter.limit === null ? 0 : Math.min(1, meter.used / meter.limit)
  const stroke = { ok: 'var(--accent)', warning: 'var(--warning)', danger: 'var(--danger)', none: 'var(--line-strong)' }[meter.level]
  return (
    <svg aria-hidden="true" data-level={meter.level} viewBox="0 0 22 22" style={{ width: size, height: size }} className="shrink-0 -rotate-90">
      <circle cx="11" cy="11" r="9" fill="none" stroke="var(--line-strong)" strokeWidth="3" strokeDasharray={meter.limit === null ? '2 2.4' : undefined} />
      {meter.limit !== null && <circle cx="11" cy="11" r="9" fill="none" stroke={stroke} strokeWidth="3" strokeLinecap="round" strokeDasharray={`${Math.max(1.5, C * fraction)} ${C}`} className="transition-[stroke-dasharray] duration-[320ms] ease-v2" />}
    </svg>
  )
}

// A click on the rail's ring opens the sidebar with the limits showing: it leaves this note for the
// card the expanded sidebar mounts next.
let openNext = false

const numberTone = { ok: 'text-text-muted', warning: 'text-warning', danger: 'text-danger', none: 'text-text-muted' }
const fuller = (u: { drops: Meter; storage: Meter }) => {
  const f = (m: Meter) => (m.limit === null ? -1 : m.used / m.limit)
  return f(u.storage) > f(u.drops) ? u.storage : u.drops
}

/**
 * UsageCard is the two budgets above the account row (design-system.html, Sidebar and usage): Drops
 * and Storage side by side, the label on the left and its ring on the right. Closed it shows no
 * numbers; open, the limits show above and the numbers under each label ("12 of 50"), in the sans
 * font with tabular digits. The whole row is the toggle. It starts closed on every load.
 */
export default function UsageCard({ usage, instance }: { usage: { drops: Meter; storage: Meter; archive?: Meter }; instance: Instance }) {
  const [open, setOpen] = useState(() => {
    const o = openNext
    openNext = false
    return o
  })
  const id = useId()
  const name = `Usage: ${dropsWords(usage.drops)}, ${storageWords(usage.storage)}`
  const icons = [Package, File, History]
  const col = (label: string, meter: Meter, text: string, first: boolean) => (
    <span className={cn('flex min-w-0 flex-1 items-center justify-between gap-2', !first && 'ml-2.5 pl-2.5 shadow-[-1px_0_0_var(--line)]')}>
      <span className="grid min-w-0 whitespace-nowrap">
        <b className="text-xs font-medium text-text">{label}</b>
        {open && <span className={cn('mt-0.5 text-xs font-medium tabular-nums', numberTone[meter.level])}>{text}</span>}
      </span>
      <Ring meter={meter} />
    </span>
  )
  const full = usage.storage.level === 'warning' || usage.storage.level === 'danger'
  return (
    <div className="mb-2 overflow-hidden rounded-card bg-surface shadow-[var(--e1),0_0_0_1px_var(--line)] dark:bg-sunken">
      <div id={id} hidden={!open} className="grid gap-2 px-3 pt-3 pb-2.5 shadow-[inset_0_-1px_0_var(--line)]">
        <p className="text-xs font-medium text-faint">Limits</p>
        <ul className="grid gap-[7px] text-xs text-text-muted">
          {limitLines(instance).map((line, i) => {
            const Icon = icons[i]
            const [strong, rest] = line.split(' · ')
            return (
              <li key={line} className="grid grid-cols-[14px_1fr] gap-2">
                <Icon aria-hidden="true" className="mt-px size-3.5 text-faint" />
                <span>
                  <b className="font-medium text-text">{strong}</b>
                  {rest && <> · {rest}</>}
                </span>
              </li>
            )
          })}
        </ul>
        {usage.archive && (
          <p className="flex items-center gap-2 text-xs text-text-muted">
            <Archive aria-hidden="true" className="size-3.5 shrink-0 text-faint" />
            <span>Archive · {storageWords(usage.archive)}</span>
          </p>
        )}
        {full && (
          <p className="flex gap-2 rounded-md bg-warning-soft px-2.5 py-2 text-xs font-medium text-warning">
            <TriangleAlert aria-hidden="true" className="mt-px size-3.5 shrink-0" />
            Storage is {Math.round(Math.min(1, usage.storage.used / (usage.storage.limit ?? 1)) * 100)}% full.
          </p>
        )}
      </div>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={id}
        aria-label={name}
        onClick={() => setOpen(!open)}
        className="flex w-full items-center p-2.5 text-left outline-none transition-colors duration-[120ms] hover:bg-hover focus-visible:rounded-card focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-focus"
      >
        {col('Drops', usage.drops, dropsShort(usage.drops), true)}
        {col('Storage', usage.storage, storageShort(usage.storage), false)}
      </button>
    </div>
  )
}

/**
 * UsageMini is usage in the collapsed rail: one ring, the fuller budget, with an amber dot when either
 * is nearly full. Hover or focus shows a small usage card beside it; a click opens the sidebar.
 */
export function UsageMini({ usage, onOpen }: { usage: { drops: Meter; storage: Meter; archive?: Meter }; onOpen?: () => void }) {
  const warn = [usage.drops, usage.storage].some((m) => m.level === 'warning' || m.level === 'danger')
  const row = (label: string, meter: Meter, text: string) => (
    <span className="flex items-center gap-2.5">
      <Ring meter={meter} />
      <span className="grid flex-1">
        <b className="text-xs font-medium">{label}</b>
        <span className={cn('text-xs font-medium tabular-nums', numberTone[meter.level])}>{text}</span>
      </span>
    </span>
  )
  return (
    <Tooltip
      side="right"
      label={
        <span className="grid w-48 gap-2.5 py-1 whitespace-normal">
          <b className="text-label font-semibold">Usage</b>
          {row('Drops', usage.drops, dropsShort(usage.drops))}
          {row('Storage', usage.storage, storageShort(usage.storage))}
          <span className="pt-2 opacity-70 shadow-[inset_0_1px_0_color-mix(in_srgb,currentColor_20%,transparent)]">Click to see the limits</span>
        </span>
      }
    >
      <button type="button" aria-label={`Usage: ${usageWords(usage)}. Open the sidebar to see the limits`} onClick={() => {
          openNext = true
          onOpen?.()
        }} className="relative mb-1.5 grid size-10 place-items-center rounded-md outline-none transition-colors duration-[120ms] hover:bg-hover focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-focus">
        <Ring meter={fuller(usage)} size={20} />
        {warn && <span aria-hidden="true" className="absolute top-2 right-2 size-[7px] rounded-full bg-warning shadow-[0_0_0_2px_var(--canvas)]" />}
      </button>
    </Tooltip>
  )
}
