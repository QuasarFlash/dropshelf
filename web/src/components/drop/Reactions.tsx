import type { Reaction } from '../../api/types'
import { glyphOf, reactedBy, reactionLabel, type ReactionName } from '../../lib/reactions'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'

/**
 * Reactions is a comment's or a reply's emoji pills (design 2026-11-09; variation B of
 * explorations/comment-reactions-explorations.html): one per emoji, in the picker's order, the emoji
 * and its count on a sunken pill, yours in teal (design-system.html, Comments). Pressing one adds yours or takes it back; hovering says
 * who gave it. Nothing renders when there are none, so a card looks as it always did.
 *
 * pop is the emoji you just added, which pops once (not with reduced motion); onPopEnd says the pop is
 * over, so a pill that is drawn again later does not pop again.
 */
export default function Reactions({ reactions, meId, onToggle, pop, onPopEnd }: {
  reactions: Reaction[]
  meId: string
  onToggle: (emoji: ReactionName, on: boolean) => void
  pop?: string | null
  onPopEnd?: () => void
}) {
  if (reactions.length === 0) return null
  return (
    <div role="group" aria-label="Reactions" className="flex min-w-0 flex-wrap items-center gap-1">
      {reactions.map((r) => (
        <Tooltip key={r.emoji} label={reactedBy(r, meId)}>
          <button
            type="button"
            aria-pressed={r.mine}
            aria-label={reactionLabel(r)}
            onClick={() => onToggle(r.emoji, !r.mine)}
            onAnimationEnd={pop === r.emoji ? onPopEnd : undefined}
            className={cn(
              'inline-flex h-[22px] items-center gap-1 rounded-full bg-sunken px-[7px] font-mono text-[11px] font-medium text-text-muted tabular-nums shadow-[inset_0_0_0_1px_var(--line)] transition-colors duration-[120ms] hover:text-text focus-ring motion-reduce:transition-none',
              'aria-pressed:bg-accent-soft aria-pressed:text-accent-text aria-pressed:shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--accent)_35%,transparent)]',
              pop === r.emoji && 'motion-safe:animate-[reaction-pop_260ms_var(--ease-v2)]',
            )}
          >
            <span aria-hidden="true" className="text-xs leading-none font-normal">
              {glyphOf(r.emoji)}
            </span>
            <span aria-hidden="true">{r.count}</span>
          </button>
        </Tooltip>
      ))}
    </div>
  )
}
