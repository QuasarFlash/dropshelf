import { ExternalLink } from 'lucide-react'
import { useState, type ReactNode, type RefObject } from 'react'
import type { Drop, Version } from '../../api/types'
import { cn } from '../ui/cn'
import Badge from '../ui/Badge'
import Button from '../ui/Button'
import { buttonClass } from '../ui/buttonClass'
import DropPicture from '../ui/DropPicture'
import { framable, stageUrl } from './stageAddress'
import DataSources from './DataSources'
import Toolbar, { tool, type ToolbarPin } from './Toolbar'

export type Width = 'desktop' | 'tablet' | 'phone'

const widths: Record<Width, string> = { desktop: 'w-full', tablet: 'w-[768px] max-w-full', phone: 'w-[390px] max-w-full' }

/**
 * Stage is the website itself, at desktop, tablet (768px) or phone
 * (390px) width. Every published drop is framed, restricted and private ones too: the dashboard sits
 * on the drop domain itself (publicBaseURL's host is baseDomain), so the drop's host is same-site and
 * the visitor cookie set at sign-in reaches the frame, and the host lets the dashboard frame it
 * (frame-ancestors). A drop with nothing published has no website, so its picture and Open website stand
 * in. Previewing a version loads its own address, with a banner under the address bar and "Back to
 * published"; a draft of a drop with nothing published previews too, and its banner says "Close
 * preview". The header holds the address, Reload and Copy address (ViewerHeader); reload is the
 * count it bumps.
 *
 * frameRef and onFrameLoad hand the frame to the pin bridge (usePinBridge), which talks to the pin
 * script inside it and starts its handshake on every load. The toolbar floats over the frame's lower
 * edge with Pin a comment and the widths; while a spot is being picked it says how to pick and how
 * to stop (design 2026-10-24 section 16). A drop with no frame has no toolbar.
 *
 * layer is drawn over the whole stage, after the frame in the document: what the viewer shows beside
 * a pin on the page. It lets presses through; what is in it takes its own.
 */
export default function Stage({ drop, width, onWidth, preview, onBackToLive, reload = 0, frameRef, onFrameLoad, pin, at, layer, dataOn = false, onDataChanged = () => {} }: {
  /** dataOn says the instance has connectors, so the toolbar may list the servers the drop's data comes from. */
  dataOn?: boolean
  /** onDataChanged loads the page again, once something in the Data item changed what it loads. */
  onDataChanged?: () => void
  drop: Drop
  /** reload is a count the header's Reload bumps; each new value loads the page again. */
  reload?: number
  width: Width
  onWidth: (w: Width) => void
  preview: Version | null
  onBackToLive: () => void
  frameRef?: RefObject<HTMLIFrameElement | null>
  onFrameLoad?: () => void
  /** pin is the toolbar's Pin a comment: whether a spot is being picked, whether one can be, and the toggle. */
  pin: ToolbarPin
  /** at is a page of the live drop to show instead of its front page, and a count that reloads it when asked again. */
  at?: { path: string; n: number }
  /** layer is what the viewer draws over the stage, beside a pin. */
  layer?: ReactNode
}) {
  const [loaded, setLoaded] = useState(false)
  const url = stageUrl(drop, preview, at)
  const frame = framable(drop, preview)
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-sunken dark:bg-canvas">
      {/* A version being previewed says so at the top of the stage, over the page it is about. A
          version is files; the drop's data and uploaded assets are the live ones (design 2026-11-11
          section 6.12). */}
      {preview && (
        <div className="flex items-center gap-2.5 bg-surface py-2 pr-3 pl-4 text-label text-text shadow-[inset_0_-1px_0_var(--line)]">
          <Badge tone="warning">Preview</Badge>
          <span className="min-w-0">
            <b className="font-mono font-semibold">v{preview.version}</b> is not published. It uses this drop's live data and assets.
          </span>
          <Button variant="secondary" size="sm" onClick={onBackToLive} className="ml-auto">
            {drop.currentDeploy === null ? 'Close preview' : 'Back to published'}
          </Button>
        </div>
      )}
      <div className="relative flex min-h-0 flex-1">
        {/* The toolbar is pinned to the stage, 12px above where the frame ends (the stage's 16px of
            padding and 12 more), not placed inside the frame: a frame taller than a small screen
            scrolls, and the toolbar has to stay in sight. It comes before the frame in the document
            so the keyboard reaches it without crossing the whole website. The layer lets clicks
            through to the page; only the toolbar itself takes them. It is above the layer drawn
            beside a pin, so nothing there covers it. */}
        {frame && (
          <div className={cn('pointer-events-none absolute inset-x-0 bottom-7 z-20 flex justify-center px-3', pin.picking && '@container')}>
            <Toolbar width={width} onWidth={onWidth} pin={pin} data={dataOn ? <DataSources slug={drop.slug} toolClass={tool} onChanged={onDataChanged} /> : undefined} />
          </div>
        )}
        <div className="flex min-h-0 min-w-0 flex-1 justify-center overflow-auto p-4">
          <div className={cn('relative min-h-[320px] overflow-hidden rounded-card bg-surface shadow-[0_0_0_1px_var(--line),var(--e2)] transition-[width] duration-[320ms] ease-v2 motion-reduce:transition-none', widths[width])}>
            {frame ? (
              <>
                {!loaded && <DropPicture slug={drop.slug} className="absolute inset-0 h-full bg-surface" />}
                <iframe
                  key={`${url}#${reload}#${at?.n ?? 0}`}
                  ref={frameRef}
                  title={`${drop.slug} website`}
                  src={url}
                  // A tab the drop opens escapes the sandbox, so it is an ordinary tab, as one opened from
                  // the drop's own address is. A file it saves is saved, as it is there. The frame still
                  // cannot move this tab: there is no allow-top-navigation.
                  sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-downloads"
                  onLoad={() => {
                    setLoaded(true)
                    onFrameLoad?.()
                  }}
                  className={cn('h-full w-full border-0 transition-opacity duration-200', loaded ? 'opacity-100' : 'opacity-0')}
                />
              </>
            ) : (
              <div className="flex h-full flex-col">
                <DropPicture slug={drop.slug} />
                <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center text-sm text-text-muted">
                  <p>{preview ? 'This version has no address of its own to show here.' : 'Nothing is published yet.'}</p>
                  <a href={url} target="_blank" rel="noopener noreferrer" className={buttonClass({ variant: 'secondary' })}>
                    <ExternalLink aria-hidden="true" />
                    Open website
                  </a>
                </div>
              </div>
            )}
          </div>
        </div>
        {frame && layer && (
          <div data-stage-layer="" className="pointer-events-none absolute inset-0 z-10">
            {layer}
          </div>
        )}
      </div>
    </div>
  )
}
