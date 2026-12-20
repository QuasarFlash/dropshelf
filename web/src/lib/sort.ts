import type { Drop } from '../api/types'
import { timeBadge } from './expiry'

export type SortKey = 'updated' | 'name' | 'expires' | 'likes' | 'attention' | 'archived' | 'oldest'

/**
 * SORTS is the sort menu, in its order. The attention order is not in it: only the list's Status
 * header sorts that way.
 */
export const SORTS: { key: SortKey; label: string }[] = [
  { key: 'updated', label: 'Recently updated' },
  { key: 'name', label: 'Name A-Z' },
  { key: 'expires', label: 'Expiry date' },
  { key: 'likes', label: 'Most liked' },
]

/** sortLabel names a sort for the sort button, the Status header's order included. */
export function sortLabel(key: SortKey): string {
  return SORTS.find((s) => s.key === key)?.label ?? 'Status'
}

/**
 * needRank is the Status header's order: a drop whose Status cell says something first (the reader's own
 * draft on any drop, or on their own drops Not published or time running out), then the rest. Within
 * each, the drop that goes offline soonest comes first, as on Expiring soon.
 */
export function needRank(drop: Drop, meId: string, now: Date = new Date()): 0 | 1 {
  if (drop.waitingVersion) return 0
  if (drop.owner.id !== meId) return 1
  return drop.currentDeploy === null || timeBadge(drop, now) !== null ? 0 : 1
}

/**
 * NATURAL is each sort's own direction before a second click reverses it: newest, most liked and the
 * attention order first, A to Z and the soonest end first. The headers draw it, so the arrow says what
 * the list shows: down for descending (newest first), up for ascending (A to Z).
 */
export const NATURAL: Record<SortKey, 'ascending' | 'descending'> = { archived: 'descending', oldest: 'ascending', updated: 'descending', likes: 'descending', name: 'ascending', expires: 'ascending', attention: 'ascending' }

/** direction is how a sort, reversed or not, actually orders the list. */
export function direction(key: SortKey, desc: boolean): 'ascending' | 'descending' {
  const n = NATURAL[key]
  return desc ? (n === 'ascending' ? 'descending' : 'ascending') : n
}

/** nameOf is what the Name column shows and sorts by: the drop's name, else its slug. */
const nameOf = (d: Drop) => d.name || d.slug

const far = Number.POSITIVE_INFINITY

function msLeft(drop: Drop, now: Date): number {
  return drop.expiresAt === null || drop.retention === 'forever' ? far : new Date(drop.expiresAt).getTime() - now.getTime()
}

/**
 * sortDrops returns a sorted copy; the input is left in the order the server gave it. desc reverses
 * the order, which is what clicking an active column header does.
 */
export function sortDrops(drops: Drop[], key: SortKey, meId: string, now: Date = new Date(), desc = false): Drop[] {
  const out = sorted(drops, key, meId, now)
  return desc ? out.reverse() : out
}

function sorted(drops: Drop[], key: SortKey, meId: string, now: Date): Drop[] {
  const out = [...drops]
  switch (key) {
    case 'oldest':
    case 'archived': {
      const time = (d: Drop) => new Date(d.archivedAt ?? d.updatedAt).getTime()
      return out.sort((a, b) => (key === 'oldest' ? time(a) - time(b) : time(b) - time(a)) || a.slug.localeCompare(b.slug))
    }
    case 'updated':
      return out.sort((a, b) => new Date(b.updatedAt).getTime() - new Date(a.updatedAt).getTime() || a.slug.localeCompare(b.slug))
    case 'name':
      return out.sort((a, b) => nameOf(a).localeCompare(nameOf(b)) || a.slug.localeCompare(b.slug))
    case 'expires':
      return out.sort((a, b) => msLeft(a, now) - msLeft(b, now) || a.slug.localeCompare(b.slug))
    case 'likes':
      return out.sort((a, b) => b.social.likes - a.social.likes || a.slug.localeCompare(b.slug))
    case 'attention':
      return out.sort((a, b) => needRank(a, meId, now) - needRank(b, meId, now) || msLeft(a, now) - msLeft(b, now) || a.slug.localeCompare(b.slug))
  }
}
