import { useId } from 'react'
import { Link } from 'react-router'
import type { Drop, User } from '../../api/types'
import { useDeploy } from '../../hooks/useDeploy'
import { hostOf } from '../../lib/drops'
import { firstName } from '../../lib/people'
import { shortAgo } from '../../lib/expiry'
import { grantWord } from '../../lib/roles'
import { dateFormat } from '../../lib/retention'
import ReactionButtons from '../drop/ReactionButtons'
import type { PageKey } from '../shell/pages'
import { cn } from '../ui/cn'
import DropPicture from '../ui/DropPicture'
import Avatar from '../ui/Avatar'
import DropMenu from './DropMenu'
import StateBadge, { StateButton } from './StateBadge'
import { TimeBadge } from './TimeBadge'
import { useCommentDot } from './commentDot'
import type { CardState, OpenWhere } from './state'
import { VisibilityIcon } from './VisibilityIcon'

// SWAP is how the name and the address trade places on one line: a short cross-fade with a 4px
// slide (opacity in 120ms, the slide in 200ms), and with reduced motion a plain swap.
const SWAP = 'col-start-1 row-start-1 min-w-0 truncate transition-[opacity,translate] duration-[120ms,200ms] ease-v2 motion-reduce:transition-none'
// The address shows while the card is hovered or its link has keyboard focus.
const AT_REST = 'group-hover/card:-translate-y-1 group-hover/card:opacity-0 group-has-[.card-link:focus-visible]/card:-translate-y-1 group-has-[.card-link:focus-visible]/card:opacity-0'
const ON_HOVER = 'translate-y-1 opacity-0 group-hover/card:translate-y-0 group-hover/card:opacity-100 group-has-[.card-link:focus-visible]/card:translate-y-0 group-has-[.card-link:focus-visible]/card:opacity-100'
// Secondary things wait for hover or focus, and are always shown on touch.
const QUIET = 'opacity-0 transition-[opacity,translate] duration-[120ms] group-hover/card:translate-none group-hover/card:opacity-100 group-has-[:focus-visible]/card:translate-none group-has-[:focus-visible]/card:opacity-100 [@media(hover:none)]:translate-none [@media(hover:none)]:opacity-100 motion-reduce:transition-none'

/**
 * DropCard shows one drop in every grid, built to v2's drop card (design-system.html, Drop card):
 * the picture fills the top edge to edge with one hairline under it; the drop's state and its days
 * left are pills at the picture's top left, and the actions menu waits at its top right until the
 * card is hovered or focused. Under it, one line holds the name at rest and the address on hover or
 * keyboard focus, then the foot: like, comments and bookmark (a count only above zero), and on the
 * right the visibility icon (on hover or focus, always on touch), the owner's picture on pages that
 * show colleagues' drops, and the time since the update.
 *
 * The name is a link that stretches over the card, so a click anywhere opens the viewer; every other
 * control is a button above it, never a link inside a link. Its name is the drop's name and its
 * description the address, so a screen reader hears both; a drop with no name is named by its address.
 */
export default function DropCard({
  drop,
  me,
  page,
  state,
  dragTarget = 'idle',
  onOpen,
  bind,
}: {
  drop: Drop
  me: User
  page: PageKey
  state?: CardState
  dragTarget?: 'idle' | 'possible' | 'over'
  onOpen: (where: OpenWhere) => void
  /** bind is the drag-target handlers from useFolderDrop, on the reader's own cards. */
  bind?: Record<string, unknown>
}) {
  const id = useId()
  const deploy = useDeploy()
  const host = hostOf(drop)
  const mine = drop.owner.id === me.id
  const dot = useCommentDot(drop)
  const updated = new Date(drop.updatedAt)
  const suffix = host.slice(drop.slug.length)
  const role = grantWord(drop, me)
  const showOwner = page !== 'mine' && page !== 'expiring'
  const ownerName = mine ? 'You' : firstName(drop.owner)
  // A state of the reader's own (their draft, their upload) shows on anyone's drop: the server names
  // only the reader's own draft as waiting. Not published is the owner's.
  const outcome = state?.kind === 'failed' || state?.kind === 'unconfirmed' || state?.kind === 'unwatched'

  return (
    <article
      aria-labelledby={`${id}-name`}
      data-drag={dragTarget === 'idle' ? undefined : dragTarget}
      data-dropped={state?.kind === 'dropped' || undefined}
      {...bind}
      className={cn(
        'group/card relative flex w-full min-w-0 flex-col rounded-card bg-surface text-text shadow-[0_0_0_1px_var(--line),var(--e1)] transition-shadow duration-200 ease-v2 hover:shadow-[0_0_0_1px_var(--line-strong),var(--e2)] has-[:focus-visible]:shadow-[0_0_0_1px_var(--line-strong),var(--e2)] motion-reduce:transition-none',
        'has-[.card-link:focus-visible]:outline-2 has-[.card-link:focus-visible]:outline-offset-2 has-[.card-link:focus-visible]:outline-focus',
        'data-[drag=possible]:outline-[1.5px] data-[drag=possible]:outline-offset-2 data-[drag=possible]:outline-line-field data-[drag=possible]:outline-dashed data-[drag=over]:outline-2 data-[drag=over]:outline-offset-2 data-[drag=over]:outline-accent',
        'data-[dropped]:outline-2 data-[dropped]:outline-offset-2 data-[dropped]:outline-focus',
      )}
    >
      <div className="grid min-w-0 gap-0.5 px-3 pt-3 pb-2.5">
        <h2 id={`${id}-name`} className="min-w-0 text-sm leading-[22px] font-medium">
          <Link
            to={`/drops/${encodeURIComponent(drop.slug)}`}
            state={{ page }}
            aria-label={drop.name ?? host}
            aria-describedby={drop.name ? `${id}-address` : undefined}
            // The whole name, which a long one needs once the line cuts it short.
            title={drop.name ?? host}
            data-host={host}
            onClick={(e) => {
              // cmd or ctrl click opens the website, because the card is a real link; the viewer is the plain click.
              if (e.metaKey || e.ctrlKey) {
                e.preventDefault()
                window.open(drop.url, '_blank', 'noopener')
              }
            }}
            // Both lines sit in one grid cell, so the card never changes height when they swap.
            className="card-link grid min-w-0 text-text no-underline outline-none after:absolute after:inset-0 after:rounded-[inherit] after:content-['']"
          >
            <span data-name className={cn(SWAP, AT_REST)}>
              {drop.name ?? drop.slug}
            </span>
            <span id={`${id}-address`} data-address aria-hidden="true" className={cn(SWAP, ON_HOVER, 'self-center font-mono text-[12.5px] font-normal text-text-muted')}>
              <span className="font-medium text-text">{drop.slug}</span>
              {suffix}
            </span>
          </Link>
        </h2>
        <div className="mt-1.5 flex min-w-0 items-center">
          <span className="-ml-2 flex items-center gap-0.5">
            <ReactionButtons drop={drop} variant="card" onComments={() => onOpen('comments')} dot={dot} hideZero />
          </span>
          <span className="ml-auto flex min-w-0 shrink-0 items-center gap-1.5 text-xs whitespace-nowrap text-text-muted">
            <VisibilityIcon visibility={drop.visibility} className={cn('relative z-10 translate-x-[3px]', QUIET)} />
            {/* The owner's picture alone, on pages that show colleagues' drops. The name and role are
                its tooltip and are read out ("By Bob, Editor"). Not a link: the viewer's owner chip is
                the way to the profile. */}
            {showOwner && (
              <span title={`${drop.owner.name || drop.owner.email}${role ? ` · ${role}` : ''}`} className="relative z-10 inline-flex shrink-0 items-center">
                <Avatar name={drop.owner.name} email={drop.owner.email} userId={drop.owner.id} src={mine ? (me.avatarUrl ?? me.picture) : undefined} size={20} />
                <span className="sr-only">
                  By {ownerName}
                  {role ? `, ${role}` : ''}
                </span>
              </span>
            )}
            <time dateTime={drop.updatedAt} title={`Updated ${dateFormat.format(updated)}`} className="relative z-10 tabular-nums">
              {shortAgo(updated)}
            </time>
          </span>
        </div>
      </div>
      {/* After the body in the DOM so Tab reaches the name first, first on screen by order. Clicks
          pass through it to the card's link, except on its own buttons. */}
      <div
        className={cn(
          "pointer-events-none relative order-first overflow-hidden rounded-t-card bg-sunken after:pointer-events-none after:absolute after:inset-0 after:shadow-[inset_0_-1px_0_var(--line)] after:content-['']",
          state?.kind === 'failed' && '[&_.drop-picture]:opacity-70 [&_.drop-picture]:grayscale',
        )}
      >
        <DropPicture slug={drop.slug} drift />
        <div className="absolute top-2.5 right-12 left-2.5 flex flex-wrap items-start gap-1">
          {(mine || state) &&
            (outcome ? (
              <StateButton drop={drop} state={state} media onClick={deploy.showOutcome} className="pointer-events-auto" />
            ) : state?.kind === 'waiting' ? (
              <StateButton drop={drop} state={state} media onClick={() => onOpen('versions')} className="pointer-events-auto" />
            ) : (
              <StateBadge drop={drop} state={state} media />
            ))}
          {mine && <TimeBadge drop={drop} media onClick={() => onOpen('keep')} className="pointer-events-auto" />}
        </div>
        <div className={cn('pointer-events-auto absolute top-2 right-2 z-[2] -translate-y-0.5 has-[[data-state=open]]:translate-none has-[[data-state=open]]:opacity-100', QUIET)}>
          <DropMenu drop={drop} me={me} onOpen={onOpen} className="size-7 bg-surface/90 text-text shadow-[var(--e1),0_0_0_1px_var(--line)] backdrop-blur-[8px] hover:bg-surface" />
        </div>
        {state?.kind === 'uploading' && deploy.canCancel && (
          <button
            type="button"
            aria-label={`Cancel upload to ${drop.slug}`}
            onClick={deploy.cancel}
            className="pointer-events-auto absolute right-2 bottom-2.5 inline-flex h-[22px] items-center rounded-sm bg-surface/90 px-2 text-xs font-medium text-text shadow-e1 backdrop-blur-[8px] hover:bg-surface focus-ring"
          >
            Cancel
          </button>
        )}
        {state?.kind === 'uploading' && (
          <div aria-hidden="true" className="absolute inset-x-0 bottom-0 h-[3px] bg-surface/60">
            <div className={cn('h-full bg-accent', state.percent === null && 'w-1/3 animate-pulse motion-reduce:animate-none')} style={state.percent === null ? undefined : { width: `${state.percent}%` }} />
          </div>
        )}
      </div>
      {dragTarget === 'over' && (
        <span aria-hidden="true" className="pointer-events-none absolute inset-0 z-20 grid place-items-center rounded-[inherit] bg-accent-soft/95 px-4 text-center text-label font-semibold text-accent-text">
          Drop for a new version of {drop.slug}
        </span>
      )}
    </article>
  )
}
