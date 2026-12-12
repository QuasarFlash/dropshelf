import { FolderUp } from 'lucide-react'
import { useFolderDrop } from '../hooks/useFolderDrop'

/**
 * FolderOverlay is what the browse pages show while a folder is dragged over them (design-system.html,
 * the dashboard's drop overlay): the whole content panel tints teal with a 2px edge, and its middle
 * says where the folder goes. There is no bar at the top of the page: New drop is in the sidebar, and
 * the page itself is the target. Over one of the reader's own cards or rows the overlay steps aside,
 * so the card under the pointer shows that the folder becomes its new version. It is decorative: the
 * drop itself is announced by the dialog it opens.
 */
export default function FolderOverlay({ limit }: { limit: string }) {
  const { dragging, over } = useFolderDrop()
  if (!dragging || over) return null
  return (
    <div aria-hidden="true" data-folder-overlay="" className="pointer-events-none absolute inset-0 z-30 rounded-[inherit] bg-[color-mix(in_srgb,var(--accent-soft)_92%,var(--surface))] shadow-[inset_0_0_0_2px_var(--accent)] motion-safe:animate-in motion-safe:fade-in motion-safe:duration-[120ms]">
      <div className="sticky top-0 grid h-[min(100%,calc(100svh-16px))] place-items-center">
        <div className="grid place-items-center gap-2.5 text-center">
          <span className="grid size-14 place-items-center rounded-card bg-accent text-accent-fg shadow-e2 [&_svg]:size-[26px]">
            <FolderUp />
          </span>
          <b className="text-base font-semibold">Drop to put it online</b>
          <p className="text-label text-text-muted">A folder with index.html at the top, or a .zip · up to {limit}</p>
        </div>
      </div>
    </div>
  )
}
