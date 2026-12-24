import { Archive, Bookmark, Hourglass, House, User, UserCheck, type LucideIcon } from 'lucide-react'

export type PageKey = 'home' | 'mine' | 'expiring' | 'shared' | 'bookmarks' | 'archived'

/**
 * PAGES is the Browse section of the sidebar and the six dashboard pages, in their order. Home is
 * the root: every drop the reader may see, their own among them, read from the listing with
 * all=true (an admin sees every drop there). The DropShelf mark opens it too. A page names itself in
 * the header and the sidebar only, with no title or description in the page (design 1.35.0).
 * /yours, the old address of My drops, redirects to /mine.
 */
export const PAGES: Record<PageKey, { path: string; title: string; icon: LucideIcon }> = {
  home: { path: '/', title: 'Home', icon: House },
  mine: { path: '/mine', title: 'My drops', icon: User },
  expiring: { path: '/expiring', title: 'Expiring soon', icon: Hourglass },
  shared: { path: '/shared', title: 'Shared with me', icon: UserCheck },
  archived: { path: '/archived', title: 'Archived', icon: Archive },
  bookmarks: { path: '/bookmarks', title: 'Bookmarks', icon: Bookmark },
}

export const PAGE_KEYS: PageKey[] = ['home', 'mine', 'expiring', 'shared', 'bookmarks', 'archived']
