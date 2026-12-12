import { Copy, ExternalLink, PanelRightClose, PanelRightOpen, RotateCw, X } from 'lucide-react'
import type { Drop, User } from '../../api/types'
import { timeBadge } from '../../lib/expiry'
import { cn } from '../ui/cn'
import Badge from '../ui/Badge'
import Button from '../ui/Button'
import { buttonClass } from '../ui/buttonClass'
import Tooltip from '../ui/Tooltip'
import type { OpenWhere } from '../drops/state'
import { visibilityIcon, visibilityWord } from '../drops/visibility'

// A 28px tool inside the address bar.
const barTool = 'grid size-7 shrink-0 place-items-center rounded-md text-text-muted transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring disabled:cursor-not-allowed disabled:text-faint disabled:hover:bg-transparent [&_svg]:size-4'

/**
 * ViewerHeader is the viewer's 56px top row (design-system.html, Viewer header and panel), in two
 * parts that sit over the two columns below. Over the website: Close, then one address bar that
 * holds who can view, the address the stage shows in mono, a status when something needs attention
 * (Not published, or the owner's days left; a draft is left to the panel),
 * Reload and Copy address. Over the panel, at its right: Open website (the one filled button) and the
 * panel toggle. The device widths are in the toolbar over the website. No previous and next
 * buttons: the arrow keys move between drops.
 *
 * Who can view leads the bar as its icon and word. For anyone with Settings it is a button to Who
 * can view there; for everyone else it is a label. Below 560px Open website keeps only its icon, so
 * the bar keeps the address.
 */
export default function ViewerHeader({
  drop,
  me,
  url,
  edit,
  canReload,
  onReload,
  onCopy,
  panel,
  onPanel,
  onClose,
  onGo,
}: {
  drop: Drop
  me: User
  /** url is the address the stage shows: the drop's, a page of it, or a version's preview. */
  url: string
  /** edit says whether the reader has Settings, where Who can view is changed. */
  edit: boolean
  canReload: boolean
  onReload: () => void
  onCopy: (url: string) => void
  panel: boolean
  onPanel: () => void
  onClose: () => void
  onGo: (w: OpenWhere) => void
}) {
  const mine = drop.owner.id === me.id
  // A draft is not shown here: the panel's Needs you card and the Versions tab carry it.
  const time = mine ? timeBadge(drop) : null
  const status: { text: string; tone: 'neutral' | 'warning' | 'danger'; to: OpenWhere } | null =
    drop.currentDeploy === null && edit
      ? { text: 'Not published', tone: 'neutral', to: 'versions' }
      : time
        ? { text: time.text, tone: time.tone, to: 'keep' }
        : null
  const shown = url.replace(/^https?:\/\//, '')
  // The drop's name in bold when the address starts with it, the rest greyed.
  const named = shown.startsWith(`${drop.slug}.`)
  const VisIcon = visibilityIcon[drop.visibility]
  const v = { word: visibilityWord[drop.visibility], icon: <VisIcon aria-hidden="true" /> }
  const chip =
    'inline-flex h-[26px] shrink-0 items-center gap-[5px] rounded-sm bg-surface px-2 text-xs font-medium whitespace-nowrap text-text shadow-[var(--e1),0_0_0_1px_var(--line)] dark:bg-raised [&_svg]:size-[13px] [&_svg]:text-text-muted'
  return (
    <header className="flex h-14 shrink-0 items-center shadow-[inset_0_-1px_0_var(--line)]">
      {/* Over the website: its right padding is the stage's, so the bar ends where the frame does. */}
      <div className="flex min-w-0 flex-1 items-center gap-1 pr-4 pl-2.5">
        <Tooltip label="Close" side="bottom">
          <Button variant="ghost" size="icon" aria-label="Close" onClick={onClose}>
            <X aria-hidden="true" />
          </Button>
        </Tooltip>
        <div className="ml-1.5 flex h-8 min-w-0 flex-1 items-center gap-2 rounded-md bg-sunken pr-0.5 pl-[3px] shadow-[inset_0_0_0_1px_var(--line)]">
          {edit ? (
            <Tooltip label="Who can view" side="bottom">
              <button type="button" aria-label={`${v.word}. Change who can view`} onClick={() => onGo('access')} className={cn(chip, 'cursor-pointer hover:bg-hover focus-ring')}>
                {v.icon}
                {v.word}
              </button>
            </Tooltip>
          ) : (
            <span className={chip}>
              {v.icon}
              {v.word}
            </span>
          )}
          <h2 className="min-w-0 flex-1 truncate font-mono text-[12.5px] leading-5 text-text-muted">
            {named ? (
              <>
                <span className="font-semibold text-text">{drop.slug}</span>
                {shown.slice(drop.slug.length)}
              </>
            ) : (
              shown
            )}
          </h2>
          {status && (
            <button type="button" aria-label={`${status.text}. Open ${status.to === 'keep' ? 'Stays online' : 'versions'}`} onClick={() => onGo(status.to)} className="hidden shrink-0 cursor-pointer rounded-sm focus-ring min-[760px]:inline-flex">
              <Badge tone={status.tone}>{status.text}</Badge>
            </button>
          )}
          <Tooltip label="Reload" side="bottom">
            <button type="button" aria-label="Reload" onClick={onReload} disabled={!canReload} className={barTool}>
              <RotateCw aria-hidden="true" />
            </button>
          </Tooltip>
          <Tooltip label="Copy address" side="bottom">
            <button type="button" aria-label="Copy address" onClick={() => onCopy(url)} className={barTool}>
              <Copy aria-hidden="true" />
            </button>
          </Tooltip>
        </div>
      </div>
      {/* Over the panel, as wide as it is while it shows, so the tools sit above it. */}
      {/* It moves with the panel: the same width change, 320ms on the v2 easing, as the stage's device
          widths. Hidden, it is as wide as its two buttons. */}
      <div
        className={cn(
          'flex shrink-0 items-center justify-end gap-1.5 overflow-hidden pr-2.5 pl-3 whitespace-nowrap transition-[width] duration-[320ms] ease-v2 motion-reduce:transition-none',
          panel ? 'min-[760px]:w-[320px] min-[900px]:w-[380px]' : 'min-[760px]:w-[190px]',
        )}
      >
        <a href={drop.url} target="_blank" rel="noopener noreferrer" className={cn(buttonClass({ variant: 'primary' }), 'max-[559px]:w-8 max-[559px]:px-0')}>
          <ExternalLink aria-hidden="true" />
          <span className="max-[559px]:sr-only">Open website</span>
        </a>
        <Tooltip label={panel ? 'Hide panel' : 'Show panel'} side="bottom">
          <Button variant="ghost" size="icon" aria-label={panel ? 'Hide panel' : 'Show panel'} aria-pressed={panel} onClick={onPanel} className="hidden min-[760px]:inline-flex">
            {panel ? <PanelRightClose aria-hidden="true" /> : <PanelRightOpen aria-hidden="true" />}
          </Button>
        </Tooltip>
      </div>
    </header>
  )
}
