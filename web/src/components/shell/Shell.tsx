import { useMemo, useState, type ReactNode } from 'react'
import type { Instance, User } from '../../api/types'
import { useKey } from '../../hooks/useKey'
import { SidebarContext } from '../../hooks/useSidebar'
import { booleanCodec, useStored } from '../../hooks/useStored'
import type { Meter } from '../../lib/usage'
import Banner from '../Banner'
import Header from './Header'
import { PAGES, type PageKey } from './pages'
import Sidebar from './Sidebar'

/**
 * SidebarProvider holds whether the sidebar is the full 240px or the 64px icon rail, remembered per
 * person, and whether the phone sheet is open, which is never remembered. [ toggles the first, and so
 * do cmd+B and ctrl+B, from anywhere.
 */
export function SidebarProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useStored<boolean>('od.sidebar', true, booleanCodec)
  const [mobileOpen, setMobileOpen] = useState(false)
  const value = useMemo(() => ({ open, toggle: () => setOpen(!open), mobileOpen, setMobileOpen }), [open, setOpen, mobileOpen])
  useKey(
    'b',
    (e) => {
      e.preventDefault()
      setOpen(!open)
    },
    { meta: true },
  )
  // [ toggles it too (design-system.html, Sidebar), outside text fields and modals.
  useKey('[', (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return
    e.preventDefault()
    setOpen(!open)
  })
  return <SidebarContext.Provider value={value}>{children}</SidebarContext.Provider>
}

/**
 * Shell is the frame around every page (design-system.html, Sidebar and usage): the sidebar on the
 * canvas, and the content on a white panel beside it with 12px corners and a hairline, its header
 * sticky inside it. From 768px the panel scrolls on its own, so the frame stays put; on phones the
 * page scrolls as a whole and the panel fills the screen. The open-access banner sits under the header
 * when the instance has no sign-in.
 */
export default function Shell({
  me,
  instance,
  counts,
  usage,
  crumbs,
  headerRight,
  children,
}: {
  me: User
  instance: Instance
  counts: Partial<Record<PageKey, number>>
  usage: { drops: Meter; storage: Meter; archive?: Meter }
  crumbs: string[]
  headerRight?: ReactNode
  children: ReactNode
}) {
  const page = crumbs.length === 1 ? (Object.keys(PAGES) as PageKey[]).find((k) => PAGES[k].title === crumbs[0]) : undefined
  return (
    <div className="flex min-h-svh w-full bg-canvas md:h-svh md:overflow-hidden">
      <Sidebar me={me} instance={instance} counts={counts} usage={usage} />
      <main
        data-scroll-root=""
        className="relative flex min-h-svh w-full min-w-0 flex-1 flex-col bg-surface md:my-2 md:mr-2 md:min-h-0 md:overflow-y-auto md:rounded-card md:shadow-[0_0_0_1px_var(--line),var(--e1)]"
      >
        <Header crumbs={crumbs} count={page ? counts[page] : undefined} right={headerRight} />
        {instance.authProvider === 'none' && <Banner />}
        <div className="w-full flex-1 px-4 pt-1 pb-10 md:px-6">{children}</div>
      </main>
    </div>
  )
}
