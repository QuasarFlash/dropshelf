import { ArchiveRestore, Trash2 } from 'lucide-react'
import { useRef, useState } from 'react'
import type { Drop } from '../api/types'
import ArchiveDialog from '../components/drops/ArchiveDialog'
import { cn } from '../components/ui/cn'
import DropPicture from '../components/ui/DropPicture'
import Tooltip from '../components/ui/Tooltip'
import { hostOf } from '../lib/drops'
import { formatBytes } from '../lib/format'
import { keepLabel } from '../lib/retention'

const day = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })
const stamp = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'medium' })

function timing(d: Drop) {
  const date = d.archiveExpiresAt ?? d.archivedAt ?? d.updatedAt
  const when = new Date(date)
  const label = d.archiveExpiresAt ? 'Deletes' : 'Archived'
  return (
    <time dateTime={date} title={`${label} ${stamp.format(when)}`} className={cn('truncate text-xs text-text-muted', d.archiveExpiresAt && 'text-warning')}>
      {label} {day.format(when)}
    </time>
  )
}

export default function Archived({ drops, view }: { drops: Drop[]; view: 'grid' | 'list' }) {
  const [dialog, setDialog] = useState<{ drop: Drop; action: 'restore' | 'delete' }>()
  const fallback = useRef<HTMLElement | null>(null)
  const actions = (d: Drop) => (
    <div className="relative z-10 ml-auto flex w-fit shrink-0 items-center gap-0.5 transition-opacity duration-[120ms] group-focus-within/archive:pointer-events-auto group-focus-within/archive:opacity-100 [@media(hover:hover)]:pointer-events-none [@media(hover:hover)]:opacity-0 group-hover/archive:pointer-events-auto group-hover/archive:opacity-100 motion-reduce:transition-none">
      <Tooltip label="Restore">
        <button type="button" aria-label={`Restore ${d.name || d.slug}`} aria-haspopup="dialog" className="grid size-7 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-hover hover:text-text focus-ring" onClick={() => setDialog({ drop: d, action: 'restore' })}>
          <ArchiveRestore aria-hidden="true" className="size-4" />
        </button>
      </Tooltip>
      <Tooltip label="Delete forever">
        <button type="button" aria-label={`Delete ${d.name || d.slug} forever`} aria-haspopup="dialog" className="grid size-7 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-hover hover:text-danger focus-ring" onClick={() => setDialog({ drop: d, action: 'delete' })}>
          <Trash2 aria-hidden="true" className="size-4" />
        </button>
      </Tooltip>
    </div>
  )
  const name = (d: Drop) => (
    <button type="button" aria-haspopup="dialog" data-archive-name="" aria-label={`Review ${d.name || d.slug} before restoring`} title={hostOf(d)} onClick={() => setDialog({ drop: d, action: 'restore' })}
      className="card-link grid w-full min-w-0 cursor-pointer text-left text-sm leading-[22px] font-medium outline-none after:absolute after:inset-0 after:rounded-[inherit] focus-visible:text-accent-text">
      <span className={cn('col-start-1 row-start-1 truncate transition-opacity duration-[120ms]', view === 'grid' && 'group-hover/archive:opacity-0 group-has-[.card-link:focus-visible]/archive:opacity-0')}>{d.name || d.slug}</span>
      <span aria-hidden="true" className={cn('truncate font-mono text-xs font-normal text-text-muted', view === 'grid' && 'col-start-1 row-start-1 self-center opacity-0 transition-opacity duration-[120ms] group-hover/archive:opacity-100 group-has-[.card-link:focus-visible]/archive:opacity-100')}>
        <b className="font-medium text-text">{d.slug}</b>{hostOf(d).slice(d.slug.length)}
      </span>
    </button>
  )
  return (
    <>
      {view === 'grid' ? (
        <ul className="grid grid-cols-[repeat(auto-fill,minmax(min(236px,100%),1fr))] gap-4">
          {drops.map((d) => (
            <li key={d.slug} className="min-w-0">
              <article aria-label={hostOf(d)} className="group/archive relative flex min-w-0 flex-col overflow-hidden rounded-card bg-surface text-text shadow-[0_0_0_1px_var(--line),var(--e1)] transition-shadow duration-200 ease-v2 hover:shadow-[0_0_0_1px_var(--line-strong),var(--e2)] has-[.card-link:focus-visible]:outline-2 has-[.card-link:focus-visible]:outline-offset-2 has-[.card-link:focus-visible]:outline-focus">
                <div className="pointer-events-none bg-sunken"><DropPicture slug={d.slug} drift /></div>
                <div className="grid min-w-0 gap-2 px-3 pt-3 pb-2.5">
                  {name(d)}
                  <div className="flex min-w-0 items-center justify-between gap-1">{timing(d)}{actions(d)}</div>
                </div>
              </article>
            </li>
          ))}
        </ul>
      ) : (
        <table aria-label="Archived drops" className="w-full text-left text-label [&_td]:py-2.5 [&_th]:pb-2 [&_th]:text-xs [&_th]:font-medium [&_th]:text-text-muted">
          <thead><tr><th>Drop</th><th className="hidden md:table-cell">Archived on</th><th className="hidden lg:table-cell">Stays online after restore</th><th className="hidden sm:table-cell">Storage</th><th><span className="sr-only">Actions</span></th></tr></thead>
          <tbody>
            {drops.map((d) => (
              <tr key={d.slug} className="group/archive relative border-t border-line hover:bg-hover has-[.card-link:focus-visible]:outline-2 has-[.card-link:focus-visible]:outline-focus">
                <td><div className="flex items-center gap-3">
                  <DropPicture slug={d.slug} className="hidden h-10 w-16 sm:block" />
                  <div className="w-0 min-w-0 flex-1 pr-2">{name(d)}<div className="truncate md:hidden">{timing(d)}</div></div>
                </div></td>
                <td className="hidden text-text-muted md:table-cell">{day.format(new Date(d.archivedAt ?? d.updatedAt))}{d.archiveExpiresAt && <div>{timing(d)}</div>}</td>
                <td className="hidden lg:table-cell">{keepLabel(d.retention)}</td>
                <td className="hidden font-mono text-xs sm:table-cell">{formatBytes(d.archivedBytes ?? 0)}</td>
                <td className="w-16">{actions(d)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {dialog && (
        <ArchiveDialog {...dialog} fallbackFocus={fallback} onClose={() => setDialog(undefined)} onDone={() => {
          const index = drops.findIndex((d) => d.slug === dialog.drop.slug)
          requestAnimationFrame(() => {
            const names = document.querySelectorAll<HTMLElement>('[data-archive-name]')
            fallback.current = names[index] ?? names[index - 1] ?? document.querySelector<HTMLElement>('h1')
            fallback.current?.focus()
          })
        }} />
      )}
    </>
  )
}
