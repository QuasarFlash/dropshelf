import { ChevronDown, ChevronRight, CircleAlert, Upload } from 'lucide-react'
import { Fragment, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { detailOf } from '../../api/client'
import { useDropVersions } from '../../api/queries'
import { usePublishWithDialog } from './usePublishWithDialog'
import type { Version } from '../../api/types'
import { agoCompact } from '../../lib/expiry'
import { formatBytes, formatCount } from '../../lib/format'
import { firstName } from '../../lib/people'
import Badge from '../ui/Badge'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'

// Where the upload came from, in words the reader knows: a browser session is the dashboard, a
// token is the API, which is what the CLI uses, and a token request from the instance's MCP server
// is an agent. clientSource in internal/api/events.go picks: the principal's kind separates web from
// the other two, and on a token request the MCP server's client header separates mcp from api. The
// drops `dropshelf-server demo install` made are demo.
type Kind = 'pub' | 'draft' | 'fail' | 'gone' | 'up' | 'prev'

/** kindOf is the version's place on the timeline, which picks its dot and the word beside its number. */
function kindOf(v: Version): Kind {
  if (v.live) return 'pub'
  if (v.purged) return 'gone'
  switch (v.status) {
    case 'ready': return 'draft'
    case 'failed': return 'fail'
    case 'pending': return 'up'
    default: return 'prev'
  }
}
// A previous version needs no word: being on the timeline below the published one says it.
const word: Record<Kind, string> = { pub: 'Published', draft: 'Draft', fail: 'Failed', gone: 'Files removed', up: 'Uploading', prev: '' }
const wordClass: Record<Kind, string> = { pub: 'text-accent-text', draft: 'text-text-muted', fail: 'text-danger', gone: 'text-text-muted', up: 'text-text-muted', prev: '' }
const dotClass: Record<Kind, string> = {
  pub: 'bg-accent shadow-[0_0_0_4px_var(--accent-soft-hover)]',
  draft: 'border-2 border-dashed border-text-muted bg-surface',
  fail: 'bg-danger',
  gone: 'border-2 border-dashed border-line-strong bg-surface',
  up: 'border-2 border-dashed border-faint bg-surface',
  prev: 'bg-surface shadow-[inset_0_0_0_2px_var(--line-strong)]',
}
// The rail: a 2px line through the dots' middles, from the first dot to the last one.
const rail = "relative before:absolute before:top-0 before:bottom-0 before:left-[13px] before:w-0.5 before:bg-line-strong before:content-[''] first:before:top-5 last:before:bottom-[calc(100%-20px)] only:before:hidden"
/** onHover hides a row's action until the row is hovered or holds the focus; on touch it always shows. */
const onHover = 'opacity-0 group-hover/row:opacity-100 group-focus-within/row:opacity-100 [@media(hover:none)]:opacity-100'

/** PreviewIcon is a page with a magnifier at its lower right, drawn like the lucide icons beside it. */
function PreviewIcon() {
  return (
    <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M11 22H6a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8l6 6v3" />
      <path d="M14 2v4a2 2 0 0 0 2 2h4" />
      <circle cx="15" cy="16" r="3.5" />
      <path d="m17.5 18.5 3.5 3.5" />
    </svg>
  )
}

const quiet = 'grid size-7 shrink-0 place-items-center rounded-md text-text-muted transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring aria-expanded:bg-press aria-expanded:text-text [&>svg]:size-4'

/**
 * VersionList is every deploy of one drop as a timeline, newest at the top, in the viewer's Versions
 * tab (design-system.html, Versions). There is no heading, the tab says it: the top row is a line on
 * what the address serves, with New version at its right. The published version is always shown on
 * a teal row and never moves: above it a fold opens anything newer (a draft or a failed upload names
 * itself on it), below it a fold opens the earlier ones, each on its own. Arriving at the versions
 * (#versions, V, a status) opens both. A drop with nothing published shows every version, with no folds.
 *
 * Each row is the number and its state in words, then the compact time, who and how big; where
 * it came from is not shown. The row's first line ends with its actions, in this order: the note (an exclamation mark),
 * the line written at upload about what the version changes; Preview (a page with a magnifier);
 * and Publish. The note shows on hover or focus on every row, and stays while it is open; Preview
 * and Publish show always on a draft and on hover or focus on a previous version. All of them
 * always show on touch. A manager can preview any version that still has its files and publish one;
 * everyone else reads. The drop's own address is never touched by a preview and always serves the
 * live version.
 *
 * The preview address is the server's own, printed as it arrived. It is never assembled here from
 * the drop address and a deploy id: the server is the only side that knows which versions still have
 * objects behind them, and whether an address can be built for one at all, and it says so by leaving
 * previewUrl off the ones it cannot, which is why a version without one is offered no preview
 * control at all. The link is gated on canManage because internal/serve gates the address the same
 * way: it answers a non-manager with its unknown-address page.
 */
export default function VersionList({
  slug,
  liveUrl,
  canManage,
  onPreview,
  onNewVersion,
  outcome,
  revealed = false,
  previewing,
}: {
  slug: string
  /** liveUrl is the drop's own address, which always serves the live version. */
  liveUrl: string
  canManage: boolean
  /** onPreview shows the version in the viewer's own stage instead of a new tab. */
  onPreview?: (v: Version) => void
  /** onNewVersion opens the dialog for the draft's files and note. */
  onNewVersion?: () => void
  /** outcome is this session's upload outcome card, shown above the timeline. */
  outcome?: ReactNode
  /** revealed opens both folds: the caller sets it when the reader arrives at the versions. */
  revealed?: boolean
  /** previewing is the id of the version the stage shows, which its row says. */
  previewing?: string
}) {
  const versions = useDropVersions(slug)
  const items = versions.data?.items ?? []
  const [newerOpen, setNewerOpen] = useState(revealed)
  const [earlierOpen, setEarlierOpen] = useState(revealed)
  // Adjusted during render rather than in an effect: arriving again opens both folds again.
  const [wasRevealed, setWasRevealed] = useState(revealed)
  if (wasRevealed !== revealed) {
    setWasRevealed(revealed)
    if (revealed) {
      setNewerOpen(true)
      setEarlierOpen(true)
    }
  }
  // Open in a refused publish goes to the drop's own address, which serves whatever is live now;
  // the list's live row may predate the publish that refused this one.
  const publish = usePublishWithDialog(slug, () => window.open(liveUrl, '_blank', 'noopener'))

  const li = items.findIndex((v) => v.live)
  const newer = li < 0 ? [] : items.slice(0, li)
  const earlier = li < 0 ? [] : items.slice(li + 1)
  const middle = li < 0 ? items : [items[li]]
  const drafts = newer.filter((v) => kindOf(v) === 'draft').length
  const failed = newer.filter((v) => kindOf(v) === 'fail').length
  // "1 newer · Draft v4", or "3 newer · 1 draft". A fold keeps its words open or shut: the chevron
  // says which.
  const newerLabel =
    newer.length === 1
      ? dotted(word[kindOf(newer[0])] ? ['1 newer', `${word[kindOf(newer[0])]} v${newer[0].version}`] : [`1 newer v${newer[0].version}`])
      : dotted([`${newer.length} newer`, failed ? `${failed} failed` : drafts ? `${drafts} draft` : ''].filter(Boolean))

  const row = (v: Version) => <Row key={v.id} v={v} canManage={canManage} previewing={v.id === previewing} onPreview={onPreview} busy={publish.isPending} onPublish={() => publish.publish(v.id)} />
  return (
    <div className="space-y-3">
      <div className="flex items-start gap-3">
        <p className="min-w-0 flex-1 text-xs text-text-muted">
          Visitors see the published version.
        </p>
        {onNewVersion && (
          <Button variant="secondary" size="sm" onClick={onNewVersion}>
            <Upload aria-hidden="true" />
            New version
          </Button>
        )}
      </div>
      {outcome}
      {publish.error && <p role="alert" className="text-label text-danger">{detailOf(publish.error)}</p>}
      {publish.dialog}
      {versions.isPending && <p role="status" className="text-label text-text-muted">Loading versions</p>}
      {versions.isError && <p role="alert" className="text-label text-danger">The versions could not be loaded. {detailOf(versions.error)}</p>}
      {items.length > 0 && (
        <ul aria-label="Versions" className="m-0 list-none p-0">
          {newer.length > 0 && (
            <Fold open={newerOpen} onToggle={() => setNewerOpen(!newerOpen)}>
              {newerLabel}
            </Fold>
          )}
          {newerOpen && newer.map(row)}
          {middle.map(row)}
          {earlier.length > 0 && (
            <Fold open={earlierOpen} onToggle={() => setEarlierOpen(!earlierOpen)}>
              {`${earlier.length} earlier ${earlier.length === 1 ? 'version' : 'versions'}`}
            </Fold>
          )}
          {earlierOpen && earlier.map(row)}
        </ul>
      )}
    </div>
  )
}

/** Fold is a row on the rail that opens or folds one side of the published version. */
/**
 * dotted parts facts on one line with a middle dot that has room on both sides: the font's own space
 * is narrow beside the dot, so the dot is padded. The text stays "9h · admin · 20 kB".
 */
function dotted(parts: string[]): ReactNode {
  return parts.map((part, i) => (
    <Fragment key={i}>
      {i > 0 && (
        <>
          {' '}
          <span className="px-[3px]">·</span>{' '}
        </>
      )}
      {part}
    </Fragment>
  ))
}

function Fold({ open, onToggle, children }: { open: boolean; onToggle: () => void; children: ReactNode }) {
  return (
    <li className={rail}>
      <button
        type="button"
        aria-expanded={open}
        onClick={onToggle}
        className="flex h-[30px] w-full cursor-pointer items-center gap-1.5 rounded-md pr-2 pl-[30px] text-left text-xs font-medium text-text-muted transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring"
      >
        {open ? <ChevronDown aria-hidden="true" className="size-3.5 shrink-0" /> : <ChevronRight aria-hidden="true" className="size-3.5 shrink-0" />}
        {children}
      </button>
    </li>
  )
}

function Row({ v, canManage, previewing, onPreview, busy, onPublish }: { v: Version; canManage: boolean; previewing: boolean; onPreview?: (v: Version) => void; busy: boolean; onPublish: () => void }) {
  const kind = kindOf(v)
  // The demo installer's account has a two-word name that reads wrong cut to its first word.
  const who = v.source === 'demo' ? v.createdBy.name || v.createdBy.email : firstName(v.createdBy)
  const canPreview = canManage && !v.live && !!v.previewUrl
  const canPublish = canManage && !v.live && !v.purged && (v.status === 'ready' || v.status === 'superseded')
  // A waiting draft keeps Preview and Publish in sight; a previous version shows them on hover or
  // focus, and every row its note.
  const hidden = kind === 'prev' && onHover
  return (
    <li className={cn(rail, 'group/row grid grid-cols-[16px_1fr] gap-3 rounded-md py-2.5 pr-2 pl-1.5 transition-colors duration-[120ms]', kind === 'pub' ? 'bg-accent-soft' : 'hover:bg-hover')} title={`${v.createdBy.name || v.createdBy.email} · ${formatCount(v.fileCount, 'file')}, ${v.purged ? 'was ' : ''}${formatBytes(v.totalBytes)}`}>
      <span aria-hidden="true" className={cn('relative z-10 mt-0.5 size-4 rounded-full', dotClass[kind])} />
      <div className="min-w-0">
        <div className="flex min-h-5 items-center gap-2">
          <span className="font-mono text-label leading-5 font-semibold tabular-nums">{`v${v.version}`}</span>
          {word[kind] && <span className={cn('text-xs font-medium whitespace-nowrap', wordClass[kind])}>{word[kind]}</span>}
          {previewing && <Badge tone="accent">Previewing</Badge>}
          {/* Note, Preview, Publish, left to right; hidden ones keep their place, so nothing moves on hover. */}
          <span className="-my-1 ml-auto flex items-center gap-1">
            {v.note && <NoteButton v={v} who={who} />}
            {(canPreview || canPublish) && (
              <span className={cn('flex items-center gap-1 transition-opacity duration-[120ms] motion-reduce:transition-none', hidden)}>
                {/* Every action names its version: a history of ten rows otherwise announces ten
                    buttons called Publish with nothing to tell them apart. */}
                {canPreview && (
                  <Tooltip label={`Preview v${v.version}`}>
                    <a
                      href={v.previewUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                      aria-label={`Preview version v${v.version}`}
                      onClick={(e) => {
                        if (onPreview) {
                          e.preventDefault()
                          onPreview(v)
                        }
                      }}
                      className={quiet}
                    >
                      <PreviewIcon />
                    </a>
                  </Tooltip>
                )}
                {canPublish && (
                  <Button variant={v.status === 'ready' ? 'primary' : 'secondary'} size="sm" aria-label={`Publish version v${v.version}`} disabled={busy} onClick={onPublish}>
                    Publish
                  </Button>
                )}
              </span>
            )}
          </span>
        </div>
        <p className="mt-0.5 truncate text-xs text-text-muted">
          {/* A version whose files are gone takes no room, so it shows no size; the tooltip keeps what it was. */}
          {dotted([agoCompact(new Date(v.createdAt)), who, v.purged ? '' : formatBytes(v.totalBytes)].filter(Boolean))}
        </p>
        {v.status === 'failed' && v.error && <p className="mt-1 text-label text-danger">{v.error}</p>}
      </div>
    </li>
  )
}

/**
 * NoteButton is the note icon on a version that carries a note. Resting the pointer on it shows the
 * note in a small popover under it, with who wrote it, from where and when, and moving away hides it
 * again; a click (or Enter) pins it open until a second click, Escape or a press elsewhere. While it
 * is open, Escape closes the note and not the viewer.
 *
 * The popover is drawn in a portal at the dialog's root, fixed under the icon with its right edge on
 * the icon's, so it opens over the website beside the panel instead of being cut off by the panel's
 * scroll. It takes no pointer, so the page under it still gets the press that closes it.
 */
function NoteButton({ v, who }: { v: Version; who: string }) {
  const id = useId()
  const [pinned, setPinned] = useState(false)
  const [hover, setHover] = useState(false)
  const box = useRef<HTMLSpanElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const timer = useRef<number | undefined>(undefined)
  const [host, setHost] = useState<HTMLElement | null>(null)
  const popover = useRef<HTMLSpanElement>(null)
  const open = pinned || hover
  useLayoutEffect(() => {
    if (!open) return
    // Keep the portal inside the viewer for screen readers. Measure it once mounted so a
    // long note on a narrow screen can open above the button and stay within the viewport.
    if (!host) {
      setHost(button.current?.closest<HTMLElement>('[role="dialog"]') ?? document.body)
      return
    }
    const place = () => {
      const b = button.current
      const el = popover.current
      if (!b || !el) return
      const r = b.getBoundingClientRect()
      const below = r.bottom + 4
      const top = below + el.offsetHeight + 8 <= window.innerHeight ? below : r.top - el.offsetHeight - 4
      el.style.top = `${Math.max(8, top)}px`
      el.style.right = `${Math.max(8, Math.min(window.innerWidth - r.right, window.innerWidth - el.offsetWidth - 8))}px`
    }
    place()
    window.addEventListener('scroll', place, true)
    window.addEventListener('resize', place)
    return () => {
      window.removeEventListener('scroll', place, true)
      window.removeEventListener('resize', place)
    }
  }, [open, host, v.note, who])
  useEffect(() => {
    if (!pinned) return
    const away = (e: PointerEvent) => !box.current?.contains(e.target as Node) && setPinned(false)
    document.addEventListener('pointerdown', away)
    return () => document.removeEventListener('pointerdown', away)
  }, [pinned])
  useEffect(() => () => window.clearTimeout(timer.current), [])
  const close = () => {
    window.clearTimeout(timer.current)
    setPinned(false)
    setHover(false)
  }
  return (
    <span
      ref={box}
      // Shown with the row's other actions on hover or focus, and kept while it is open.
      className={cn('relative transition-opacity duration-[120ms] motion-reduce:transition-none', !open && onHover)}
      // A mouse only: on touch the tap is the click, which pins it.
      onPointerEnter={(e) => {
        if (e.pointerType !== 'mouse') return
        window.clearTimeout(timer.current)
        timer.current = window.setTimeout(() => setHover(true), 150)
      }}
      onPointerLeave={(e) => {
        if (e.pointerType !== 'mouse') return
        window.clearTimeout(timer.current)
        timer.current = window.setTimeout(() => setHover(false), 100)
      }}
    >
      <button
        ref={button}
        type="button"
        aria-label={`Note on v${v.version}`}
        aria-expanded={open}
        aria-controls={`${id}-note`}
        data-escape-stays={open ? '' : undefined}
        onClick={() => (pinned ? close() : setPinned(true))}
        onKeyDown={(e) => {
          if (e.key === 'Escape' && open) close()
        }}
        className={quiet}
      >
        <CircleAlert aria-hidden="true" />
      </button>
      {open &&
        host &&
        createPortal(
          <span
            id={`${id}-note`}
            role="note"
            ref={popover}
            className="pointer-events-none fixed z-50 block w-64 max-w-[calc(100vw-16px)] rounded-card bg-raised p-3 text-left text-label leading-[18px] wrap-anywhere text-text shadow-e3"
          >
            <span className="mb-1 block text-xs font-medium text-text-muted">
              {dotted([who, agoCompact(new Date(v.createdAt))])}
            </span>
            {v.note}
          </span>,
          host,
        )}
    </span>
  )
}
