import { ArrowUpDown, LayoutGrid, List } from 'lucide-react'
import { SORTS, sortLabel, type SortKey } from '../../lib/sort'
import { cn } from '../ui/cn'
import FoldingSearch from '../ui/FoldingSearch'
import * as Menu from '../ui/Menu'
import Segmented from '../ui/Segmented'
import Tooltip from '../ui/Tooltip'

const archiveSorts: typeof SORTS = [{ key: 'archived', label: 'Recently archived' }, { key: 'name', label: 'Name A-Z' }, { key: 'oldest', label: 'Oldest first' }]

export type Chip = { value: string; label: string; count: number }

/**
 * Toolbar sits under the drop zone bar (design-system.html, Fields: search; dashboard prototype,
 * the browse bar): the visibility filter on My drops on the left, then search, sort and Grid or
 * List on the right. Search is the shared FoldingSearch, an icon until a click or `/` opens it. Sort is an icon whose name and
 * tooltip say the order, pressed while its menu is open and tinted teal while the order is not the
 * page's default; it is the only way to sort on phones, where the list has no header.
 */
export default function Toolbar({
  archived = false,
  chips,
  chip,
  onChip,
  q,
  onQ,
  sort,
  sortActive = false,
  onSort,
  view,
  onView,
}: {
  archived?: boolean
  chips?: Chip[]
  chip?: string
  onChip?: (v: string) => void
  q: string
  onQ: (q: string) => void
  sort?: SortKey
  /** sortActive is a sort other than the page's default, which the button shows by its tint. */
  sortActive?: boolean
  /** onSort is needed only with sort. */
  onSort?: (k: SortKey) => void
  view: 'grid' | 'list'
  onView: (v: 'grid' | 'list') => void
}) {
  const sorts = archived ? archiveSorts : SORTS
  const label = sort && (sorts.find((s) => s.key === sort)?.label ?? sortLabel(sort))
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 max-sm:flex-col max-sm:items-stretch">
      {chips && chips.length > 0 ? (
        <div className="max-sm:-mx-4 max-sm:overflow-x-auto max-sm:px-4 max-sm:py-1">
          <Segmented label="Filter by visibility" value={chip ?? 'all'} onChange={(v) => onChip?.(v)} options={chips.map((c) => ({ value: c.value, label: c.label, count: c.count }))} />
        </div>
      ) : (
        <div />
      )}
      <div className="flex items-center gap-1.5 max-sm:justify-end">
        <FoldingSearch label="Search drops" value={q} onChange={onQ} />
        {sort && (
          <Menu.Root>
            <Tooltip label={`Sort: ${label}`} side="bottom">
              <Menu.Trigger
                aria-label={`Sort: ${label}`}
                className={cn(
                  'grid size-8 shrink-0 cursor-pointer place-items-center rounded-md transition-colors duration-[120ms] focus-ring [&_svg]:size-4',
                  // One set or the other: cn joins classes and does not drop the ones a later class overrides.
                  sortActive
                    ? 'bg-accent-soft text-accent-text hover:bg-accent-soft-hover aria-expanded:bg-accent-soft-hover'
                    : 'text-text-muted hover:bg-hover hover:text-text aria-expanded:bg-press aria-expanded:text-text',
                )}
              >
                <ArrowUpDown aria-hidden="true" />
              </Menu.Trigger>
            </Tooltip>
            <Menu.Content align="end">
              <Menu.Label>Sort by</Menu.Label>
              <Menu.RadioGroup value={sort} onValueChange={(v) => onSort?.(v as SortKey)}>
                {sorts.map((s) => (
                  <Menu.RadioItem key={s.key} value={s.key}>
                    {s.label}
                  </Menu.RadioItem>
                ))}
              </Menu.RadioGroup>
            </Menu.Content>
          </Menu.Root>
        )}
        <Segmented
          label="Layout"
          value={view}
          onChange={(v) => onView(v as 'grid' | 'list')}
          options={[
            { value: 'grid', label: 'Grid', icon: <LayoutGrid aria-hidden="true" />, hideLabel: true },
            { value: 'list', label: 'List', icon: <List aria-hidden="true" />, hideLabel: true },
          ]}
        />
      </div>
    </div>
  )
}
