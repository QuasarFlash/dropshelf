import { Download, Eraser, Users } from 'lucide-react'
import { useState } from 'react'
import { detailOf } from '../../api/client'
import { useDropDB, useWipeCollection } from '../../api/queries'
import type { Drop, DropQuery } from '../../api/types'
import { formatBytes as bytes, formatCount } from '../../lib/format'
import Button from '../ui/Button'
import { buttonClass } from '../ui/buttonClass'
import Dialog from '../ui/Dialog'
import { QueryList } from '../viewer/QuerySources'

/**
 * onHover is the row's actions as the design system's floating bar (design-system.html, Comments:
 * the actions float at the right end of their row): a small raised bar with a shadow, over the row's
 * numbers, shown on hover or focus, so a hidden pair takes no room from the name. On touch they
 * always show, in the row, with no bar.
 */
const onHover = 'flex shrink-0 gap-0.5 opacity-0 transition-[opacity,translate] duration-[120ms] group-hover:opacity-100 group-focus-within:opacity-100 [@media(hover:hover)]:absolute [@media(hover:hover)]:top-1/2 [@media(hover:hover)]:right-0 [@media(hover:hover)]:-translate-y-[calc(50%-2px)] [@media(hover:hover)]:rounded-md [@media(hover:hover)]:bg-surface [@media(hover:hover)]:p-0.5 [@media(hover:hover)]:shadow-e2 dark:[@media(hover:hover)]:bg-raised [@media(hover:hover)]:group-hover:-translate-y-1/2 [@media(hover:hover)]:group-focus-within:-translate-y-1/2 [@media(hover:none)]:opacity-100'

/**
 * DataCard is the body of the Saved data row (design explorations/data-section-explorations.html,
 * Saved data 5): a row per collection with its name, a people icon when the collection is shared
 * (anyone who can open the drop may change its records), how many records it holds and what they
 * take, and Export and Clear on hover. Under a collection are the queries the live version declares
 * on it, as chips, and a collection that only a query names is listed with no records. Clear asks first and names the count. The API calls them
 * documents; the interface says records. Settings renders it only when the instance enables the
 * drop database.
 */
export default function DataCard({ drop, queries = [], wanted, onListed = () => {} }: { drop: Drop; queries?: DropQuery[]; wanted?: string; onListed?: (name: string) => void }) {
  const db = useDropDB(drop.slug, true)
  const wipe = useWipeCollection(drop.slug)
  const [clearing, setClearing] = useState<{ name: string; docs: number } | null>(null)
  const [shown, setShown] = useState<string | null>(null)

  if (db.isPending) return <p role="status" className="text-label text-text-muted">Loading saved data</p>
  if (db.isError) return <p role="alert" className="text-label text-danger">The drop's saved data could not be loaded. {detailOf(db.error)}</p>
  const d = db.data
  // The queries the live version declares on a collection sit under it: a query on the drop's own
  // data belongs with that data. One may read a collection nobody has written to yet, which the
  // store does not list, so it is listed here with no records.
  const reading = (name: string) => queries.filter((q) => q.docs?.collection === name)
  const unwritten = [...new Set(queries.flatMap((q) => (q.docs ? [q.docs.collection] : [])))].filter((name) => !d.collections.some((c) => c.name === name)).sort()
  const queriesOf = (name: string) =>
    reading(name).length > 0 && (
      <div className="grid gap-1.5 pb-2 pl-3">
        <QueryList drop={drop} queries={reading(name)} wanted={wanted} label={`Queries on ${name}`} shown={shown} onShown={setShown} onListed={onListed} />
      </div>
    )
  return (
    <div>
      {d.collections.length === 0 && unwritten.length === 0 ? (
        <p className="text-xs text-faint">No data</p>
      ) : (
        <ul aria-label="Collections" className="[&>li+li]:shadow-[0_-1px_0_var(--line)]">
          {d.collections.map((c) => (
            <li key={c.name} aria-label={c.name}>
              <div className="group relative flex min-h-9 items-center gap-2.5">
                <span className="flex min-w-0 flex-1 items-center gap-1.5">
                  <span title={c.name} className="max-w-[22ch] min-w-0 truncate font-mono text-[12.5px] font-medium text-text">
                    {c.name}
                  </span>
                  {c.shared && (
                    <span title="Anyone who can open the drop can change its records" className="grid shrink-0 text-faint">
                      <Users aria-hidden="true" className="size-[13px]" />
                      <span className="sr-only">Anyone who can open the drop can change its records</span>
                    </span>
                  )}
                </span>
                <span className="shrink-0 font-mono text-xs whitespace-nowrap text-text-muted tabular-nums">{formatCount(c.docs, 'record')}</span>
                <span className="min-w-[52px] shrink-0 text-right font-mono text-xs whitespace-nowrap text-text-muted tabular-nums [&_b]:font-semibold [&_b]:text-text">
                  <Size n={c.bytes} />
                </span>
                <span className={onHover}>
                  <a
                    href={`/api/v1/drops/${encodeURIComponent(drop.slug)}/db/${encodeURIComponent(c.name)}/export`}
                    aria-label={`Export ${c.name}`}
                    title="Export"
                    className={buttonClass({ variant: 'ghost', size: 'icon-sm' })}
                  >
                    <Download aria-hidden="true" />
                  </a>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={`Clear ${c.name}`}
                    title="Clear"
                    className="hover:bg-danger-soft hover:text-danger"
                    onClick={() => setClearing({ name: c.name, docs: c.docs })}
                  >
                    <Eraser aria-hidden="true" />
                  </Button>
                </span>
              </div>
              {queriesOf(c.name)}
            </li>
          ))}
          {unwritten.map((name) => (
            <li key={name} aria-label={name}>
              <div className="flex min-h-9 items-center gap-2.5">
                <span title={name} className="max-w-[22ch] min-w-0 flex-1 truncate font-mono text-[12.5px] font-medium text-text">
                  {name}
                </span>
                <span className="shrink-0 text-xs whitespace-nowrap text-faint">No records yet</span>
              </div>
              {queriesOf(name)}
            </li>
          ))}
        </ul>
      )}
      {clearing && (
        <Dialog title={`Clear ${clearing.name}`} open onOpenChange={(o) => { if (!o) setClearing(null) }}>
          <p>This deletes {formatCount(clearing.docs, 'record')} in {clearing.name}. Every open tab on the drop reloads its view. There is no undo; export first if you want a copy.</p>
          {wipe.isError && <p role="alert" className="text-danger">{detailOf(wipe.error)}</p>}
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={() => setClearing(null)}>Cancel</Button>
            <Button variant="danger" onClick={() => wipe.mutate(clearing.name, { onSuccess: () => setClearing(null) })} loading={wipe.isPending}>Clear {clearing.name}</Button>
          </div>
        </Dialog>
      )}
    </div>
  )
}

/** Size is a byte count with its number in bold: "<b>402</b> kB". format is decimal unless a limit sits beside it. */
export function Size({ n, format = bytes }: { n: number; format?: (n: number) => string }) {
  const [num, unit] = format(n).split(' ')
  return (
    <>
      <b>{num}</b> {unit}
    </>
  )
}
