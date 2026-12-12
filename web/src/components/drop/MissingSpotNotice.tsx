import { MousePointerClick, TriangleAlert, X } from 'lucide-react'
import Button from '../ui/Button'
import Tooltip from '../ui/Tooltip'

export type MissingSpot = {
  label: string
  remove: () => void
  replace?: () => void
}

/** Resolve one missing spot at a time, without clearing the other spots or the draft. */
export default function MissingSpotNotice({ spot, disabled }: { spot: MissingSpot; disabled?: boolean }) {
  return (
    <div role="status" className="flex items-center gap-1 rounded-md bg-warning-soft py-1 pr-1 pl-2 text-xs text-warning">
      <TriangleAlert aria-hidden="true" className="size-4 shrink-0" />
      <p className="min-w-0 flex-1 whitespace-normal [overflow-wrap:anywhere]">{spot.label} is no longer on the page.</p>
      {spot.replace && (
        <Tooltip label="Replace missing spot">
          <Button variant="ghost" size="icon-sm" aria-label="Replace missing spot" onClick={spot.replace} disabled={disabled}>
            <MousePointerClick aria-hidden="true" />
          </Button>
        </Tooltip>
      )}
      <Tooltip label="Remove missing spot">
        <Button variant="ghost" size="icon-sm" aria-label="Remove missing spot" onClick={spot.remove} disabled={disabled}>
          <X aria-hidden="true" />
        </Button>
      </Tooltip>
    </div>
  )
}
