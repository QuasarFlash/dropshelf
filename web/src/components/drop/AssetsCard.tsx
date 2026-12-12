import { ExternalLink, Grid2x2, Trash2 } from 'lucide-react'
import { useRef, useState } from 'react'
import { detailOf } from '../../api/client'
import { useDeleteDropAsset, useDropAssets } from '../../api/queries'
import type { Drop, DropAsset } from '../../api/types'
import { relative } from '../../lib/expiry'
import { formatBytes as bytes } from '../../lib/format'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import Dialog from '../ui/Dialog'
import { assetKinds, bytesByKind, kindOf, type AssetKind } from './assetKinds'

// The tiles shown before "All": two rows of four, enough to recognise the drop's biggest files.
const FIRST = 8

/**
 * AssetsCard is the body of the Uploaded assets row (design explorations/data-section-explorations.html,
 * Uploaded assets 3): a legend of the drop's storage by type, which is also the filter, then a tile
 * per asset, biggest first, with its size on it. An image shows itself; anything else shows its
 * type's icon. A tile opens the asset on the drop's own address, and Open in a new tab and Delete (behind a
 * confirmation) sit on it on hover. The first eight show, then All, and Load more past a page.
 * Settings renders it only when the instance enables uploaded assets.
 */
export default function AssetsCard({ drop }: { drop: Drop }) {
  const assets = useDropAssets(drop.slug)
  const del = useDeleteDropAsset(drop.slug)
  const [deleting, setDeleting] = useState<DropAsset | null>(null)
  const [kind, setKind] = useState<AssetKind | null>(null)
  const [all, setAll] = useState(false)
  // Where focus goes when the deleted tile's button is gone.
  const list = useRef<HTMLUListElement>(null)

  if (assets.isPending) return <p role="status" className="text-label text-text-muted">Loading assets</p>
  if (assets.isError) return <p role="alert" className="text-label text-danger">The drop's assets could not be loaded. {detailOf(assets.error)}</p>
  const items = assets.data.pages.flatMap((p) => p.items)
  const refused = del.isError && !deleting && <p role="alert" className="text-label text-danger">{detailOf(del.error)}</p>
  if (items.length === 0) {
    return (
      <div className="grid gap-2.5">
        <p className="text-xs text-faint">No assets</p>
        {refused}
      </div>
    )
  }
  const sizes = bytesByKind(items)
  const kinds = assetKinds.filter((k) => items.some((f) => kindOf(f.type) === k.key))
  const filtered = items.filter((f) => !kind || kindOf(f.type) === kind).sort((a, b) => b.size - a.size)
  const shown = all ? filtered : filtered.slice(0, FIRST)
  const now = new Date()

  return (
    <div className="grid gap-2.5">
      <div role="group" aria-label="Filter by type" className="flex flex-wrap gap-1">
        {kinds.map((k) => (
          <button
            key={k.key}
            type="button"
            aria-pressed={kind === k.key}
            onClick={() => { setKind(kind === k.key ? null : k.key); setAll(false) }}
            className="inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full px-2 text-xs font-medium text-text-muted shadow-[inset_0_0_0_1px_var(--line)] transition-colors duration-[120ms] hover:text-text focus-ring aria-pressed:bg-sunken aria-pressed:text-text aria-pressed:shadow-[inset_0_0_0_1px_var(--line-strong)]"
          >
            <span aria-hidden="true" className={cn('size-[7px] rounded-full', k.fill)} />
            {k.label}
            <span className="font-mono text-[11px] text-text-muted tabular-nums">{bytes(sizes[k.key])}</span>
          </button>
        ))}
      </div>
      <ul ref={list} tabIndex={-1} aria-label="Uploaded assets" className="grid grid-cols-4 gap-1.5 outline-none">
        {shown.map((f) => (
          <Tile key={f.id} drop={drop} f={f} ago={relative(now, new Date(f.createdAt))} onDelete={() => { del.reset(); setDeleting(f) }} />
        ))}
      </ul>
      {(filtered.length > FIRST || (assets.hasNextPage && (all || filtered.length <= FIRST))) && (
        <div className="flex gap-2">
          {filtered.length > FIRST && (
            <Button variant="secondary" size="sm" onClick={() => setAll(!all)}>
              {!all && <Grid2x2 aria-hidden="true" />}
              {all ? 'Show fewer' : `All ${assets.hasNextPage ? `${filtered.length}+` : filtered.length}`}
            </Button>
          )}
          {(all || filtered.length <= FIRST) && assets.hasNextPage && (
            <Button variant="secondary" size="sm" onClick={() => void assets.fetchNextPage()} loading={assets.isFetchingNextPage}>Load more</Button>
          )}
        </div>
      )}
      {refused}
      {deleting && (
        <Dialog title={`Delete ${deleting.name}`} open onOpenChange={(o) => { if (!o) setDeleting(null) }} fallbackFocus={list}>
          <p>This deletes {deleting.name} ({bytes(deleting.size)}) from the drop. Pages that show it will find it gone. There is no undo.</p>
          {del.isError && <p role="alert" className="text-danger">{detailOf(del.error)}</p>}
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={() => setDeleting(null)}>Cancel</Button>
            <Button variant="danger" onClick={() => del.mutate(deleting.id, { onSuccess: () => setDeleting(null), onError: () => setDeleting(null) })} loading={del.isPending}>Delete</Button>
          </div>
        </Dialog>
      )}
    </div>
  )
}

const tileAction = 'grid size-5 cursor-pointer place-items-center rounded-sm bg-surface/90 text-text shadow-e1 backdrop-blur-[8px] focus-ring [&_svg]:size-[11px]'

/**
 * Tile is one asset: its picture when it is an image the browser can show, its type's icon
 * otherwise, its size at the bottom left, and Open in a new tab and Delete at the top right on hover. The
 * tile itself opens the asset; its name, size and age are its tooltip.
 */
function Tile({ drop, f, ago, onDelete }: { drop: Drop; f: DropAsset; ago: string; onDelete: () => void }) {
  const [broken, setBroken] = useState(false)
  const k = kindOf(f.type)
  const Icon = (assetKinds.find((x) => x.key === k) ?? assetKinds[assetKinds.length - 1]).icon
  const picture = k === 'image' && !broken
  return (
    <li
      aria-label={f.name}
      className="group relative aspect-square overflow-hidden rounded-md bg-sunken shadow-[inset_0_0_0_1px_var(--line)] after:pointer-events-none after:absolute after:inset-0 after:rounded-md after:content-[''] hover:after:shadow-[inset_0_0_0_2px_var(--accent)]"
    >
      <a
        href={drop.url + f.url}
        target="_blank"
        rel="noreferrer"
        aria-label={`Open ${f.name}`}
        title={`${f.name} · ${bytes(f.size)} · uploaded ${ago}`}
        className="grid size-full place-items-center rounded-md text-text-muted outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-focus"
      >
        {picture ? <img src={drop.url + f.url} alt="" loading="lazy" onError={() => setBroken(true)} className="size-full object-cover" /> : <Icon aria-hidden="true" className="size-4" />}
      </a>
      <span aria-hidden="true" className="pointer-events-none absolute bottom-1 left-1 rounded-sm bg-surface/90 px-1 font-mono text-[9px]/[1.4] font-medium text-text backdrop-blur-[8px]">
        {bytes(f.size).replace(' ', '')}
      </span>
      <span className="absolute top-1 right-1 flex gap-0.5 opacity-0 transition-opacity duration-[120ms] group-hover:opacity-100 group-focus-within:opacity-100 [@media(hover:none)]:opacity-100">
        <a href={`${drop.url}${f.url}`} target="_blank" rel="noopener noreferrer" aria-label={`Open ${f.name} in a new tab`} title="Open in a new tab" className={tileAction}>
          <ExternalLink aria-hidden="true" />
        </a>
        <button type="button" aria-label={`Delete ${f.name}`} title="Delete" onClick={onDelete} className={cn(tileAction, 'hover:text-danger')}>
          <Trash2 aria-hidden="true" />
        </button>
      </span>
    </li>
  )
}
