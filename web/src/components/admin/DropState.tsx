import type { Drop } from '../../api/types'
import { cn } from '../ui/cn'

import { states } from './words'

export default function DropState({ drop }: { drop: Drop }) {
  const state = drop.state ?? (drop.currentDeploy ? 'online' : 'unpublished')
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-label">
      <span aria-hidden="true" className={cn('size-1.5 rounded-full', state === 'online' ? 'bg-success' : state === 'archived' ? 'bg-faint' : 'ring-1 ring-inset ring-faint')} />
      {states[state]}
    </span>
  )
}
