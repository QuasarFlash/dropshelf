import { PanelLeftClose, PanelLeftOpen, Plus } from 'lucide-react'
import { type ReactNode } from 'react'
import { Link, NavLink } from 'react-router'
import type { Instance, User } from '../../api/types'
import { useDeploy } from '../../hooks/useDeploy'
import { useSidebar } from '../../hooks/useSidebar'
import { type Meter } from '../../lib/usage'
import { cn } from '../ui/cn'
import Sheet from '../ui/Sheet'
import Tooltip from '../ui/Tooltip'
import AccountMenu from './AccountMenu'
import { PAGE_KEYS, PAGES, type PageKey } from './pages'
import UsageCard, { UsageMini } from './UsageCard'
import { LogoMark, Wordmark } from '../ui/Logo'

type Props = { me: User; instance: Instance; counts: Partial<Record<PageKey, number>>; usage: { drops: Meter; storage: Meter; archive?: Meter } }

// The one row every item in the sidebar shares (design-system.html, Sidebar): 32px, muted text, a
// light fill on hover, and the current page lifted white on the canvas with a soft shadow and no
// border, its icon teal.
export const navRow =
  'relative flex h-8 w-full items-center gap-2.5 overflow-hidden rounded-md px-2 text-left text-label font-medium whitespace-nowrap text-text-muted outline-none transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-focus aria-[current=page]:bg-[var(--lift-bg)] aria-[current=page]:text-text aria-[current=page]:shadow-lift [&_svg]:size-4 [&_svg]:shrink-0 aria-[current=page]:[&_svg]:text-accent-text'

/**
 * Body is the sidebar's contents, shared by the desktop aside and the phone sheet. collapsed is the
 * 64px rail: icons with "Label · count" tooltips on the right, New drop as a square teal plus, an
 * amber dot on Expiring soon, usage as one ring, the expand button as the rail's last row and the
 * account as the avatar alone. The accessible names never change.
 */
function Body({ me, instance, counts, usage, collapsed, mobile, onNavigate, onToggle }: Props & { collapsed: boolean; mobile: boolean; onNavigate?: () => void; onToggle?: () => void }) {
  const deploy = useDeploy()
  const rail = collapsed && !mobile
  const tip = (label: ReactNode, child: React.ReactElement) => (rail ? <Tooltip label={label} side="right">{child}</Tooltip> : child)
  return (
    <>
      <div className="relative mb-2.5 flex h-10 shrink-0 items-center gap-1">
        {/* The mark is a plain link home, not a Browse item: Home is the first item below it. */}
        {tip(
          'dropshelf · home',
          <Link to="/" aria-label="dropshelf, home" onClick={onNavigate} className={cn('flex h-10 min-w-0 flex-1 items-center gap-[9px] rounded-md px-1.5 text-text outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-focus', rail && 'px-1.5')}>
            <LogoMark size={28} />
            <Wordmark className={cn('min-w-0 flex-1 truncate text-lg transition-opacity duration-[120ms]', rail && 'sr-only')} />
          </Link>,
        )}
        {/* Expanded, the collapse button sits beside the logo; collapsed, it is the rail's last row. */}
        {!mobile && !collapsed && onToggle && (
          <Tooltip label={<>Collapse sidebar <Kbd>[</Kbd></>} side="bottom">
            <button type="button" data-sidebar-toggle="" aria-label="Collapse sidebar" aria-controls="sidebar" aria-expanded onClick={onToggle} className="grid size-8 shrink-0 place-items-center rounded-md text-faint outline-none hover:bg-hover hover:text-text focus-ring [&_svg]:size-4">
              <PanelLeftClose aria-hidden="true" />
            </button>
          </Tooltip>
        )}
      </div>
      {tip(
        'New drop',
        <button
          type="button"
          aria-label={rail ? 'New drop' : undefined}
          onClick={() => {
            onNavigate?.()
            deploy.newDrop()
          }}
          className={cn(
            'mb-3.5 inline-flex shrink-0 items-center gap-1.5 overflow-hidden rounded-md bg-accent text-label font-medium whitespace-nowrap text-accent-fg shadow-[inset_0_1px_0_rgba(255,255,255,.12),var(--e1)] transition-colors duration-[120ms] hover:bg-accent-hover focus-ring [&_svg]:size-4 [&_svg]:shrink-0',
            rail ? 'h-10 w-10 justify-center px-0' : 'h-8 w-full justify-center px-3',
          )}
        >
          <Plus aria-hidden="true" />
          {!rail && 'New drop'}
        </button>,
      )}
      <nav className="flex min-h-0 flex-1 flex-col overflow-auto">
        {/* No visible heading: the pages are the sidebar's one list. "Browse" stays its name. */}
        <ul aria-label="Browse" className="grid gap-0.5">
          {PAGE_KEYS.map((k) => {
            const page = PAGES[k]
            const count = counts[k]
            const Icon = page.icon
            const warn = k === 'expiring' && (count ?? 0) > 0
            return (
              <li key={k} className="relative">
                {tip(
                  count === undefined ? page.title : `${page.title} · ${count}`,
                  <NavLink to={page.path} end onClick={onNavigate} className={cn(navRow, rail && 'px-3')}>
                    <Icon aria-hidden="true" />
                    <span className={cn('min-w-0 flex-1 truncate', rail && 'sr-only')}>
                      {page.title}
                      {count !== undefined && <span className="sr-only">, {count}</span>}
                    </span>
                    {count !== undefined && !rail && (
                      <span aria-hidden="true" className={cn('ml-auto font-mono text-micro font-medium tabular-nums', warn ? 'text-warning' : 'text-faint')}>
                        {count}
                      </span>
                    )}
                    {rail && warn && <span aria-hidden="true" className="absolute top-[7px] left-[23px] size-[7px] rounded-full bg-warning shadow-[0_0_0_2px_var(--canvas)]" />}
                  </NavLink>,
                )}
              </li>
            )
          })}
        </ul>
      </nav>
      <div className="flex shrink-0 flex-col">
        {rail && onToggle && (
          <Tooltip label={<>Expand sidebar <Kbd>[</Kbd></>} side="right">
            <button type="button" data-sidebar-toggle="" aria-label="Expand sidebar" aria-controls="sidebar" aria-expanded={false} onClick={onToggle} className={cn(navRow, 'mb-1 px-3')}>
              <PanelLeftOpen aria-hidden="true" />
            </button>
          </Tooltip>
        )}
        {rail ? <UsageMini usage={usage} onOpen={onToggle} /> : <UsageCard usage={usage} instance={instance} />}
        <AccountMenu me={me} instance={instance} collapsed={rail} />
      </div>
    </>
  )
}

function Kbd({ children }: { children: ReactNode }) {
  return <span className="inline-grid h-4 min-w-4 place-items-center rounded-sm bg-inverse-text/15 px-1 font-mono text-micro">{children}</span>
}

/**
 * Sidebar is the app's main navigation (design-system.html, Sidebar and usage): it sits on the
 * canvas with no border, 240px wide, a 64px rail collapsed, and a sheet from the left on phones. The
 * choice is remembered; [ and cmd+B toggle it. Collapsed stays collapsed: hovering the rail never
 * opens it.
 */
export default function Sidebar(props: Props) {
  const { open, toggle: flip, mobileOpen, setMobileOpen } = useSidebar()
  // Expanded, the toggle sits beside the logo; collapsed, it is the rail's last row. When it moves
  // from under a keyboard user, the focus follows it.
  const toggle = () => {
    const moved = document.activeElement?.hasAttribute('data-sidebar-toggle')
    flip()
    if (moved) requestAnimationFrame(() => document.querySelector<HTMLElement>('#sidebar [data-sidebar-toggle]')?.focus())
  }
  return (
    <>
      <div id="sidebar" data-state={open ? 'expanded' : 'collapsed'} className="group peer hidden text-text md:block">
        {/* The gap holds the sidebar's width in the page's flow, since the aside itself is fixed. */}
        <div className={cn('relative transition-[width] duration-200 ease-v2 motion-reduce:transition-none', open ? 'w-60' : 'w-16')} />
        <aside
          aria-label="Sidebar"
          data-state={open ? 'expanded' : 'collapsed'}
          className={cn('fixed inset-y-0 left-0 z-30 flex h-svh flex-col overflow-hidden bg-canvas py-2.5 transition-[width] duration-200 ease-v2 motion-reduce:transition-none', open ? 'w-60 pr-2.5 pl-3' : 'w-16 px-3')}
        >
          <Body {...props} collapsed={!open} mobile={false} onToggle={toggle} />
        </aside>
      </div>
      <Sheet open={mobileOpen} onOpenChange={setMobileOpen} title="Sidebar" side="left" hideTitle>
        <div className="flex h-full flex-col px-3 pb-2.5">
          <Body {...props} collapsed={false} mobile onNavigate={() => setMobileOpen(false)} />
        </div>
      </Sheet>
    </>
  )
}
