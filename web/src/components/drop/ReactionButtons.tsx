import { Bookmark, Heart, MessageCircle } from 'lucide-react'
import { useState, type ReactElement } from 'react'
import { detailOf } from '../../api/client'
import { useSetBookmark, useSetLike } from '../../api/queries'
import type { Drop } from '../../api/types'
import { useToast } from '../../hooks/useToast'
import { formatCount } from '../../lib/format'
import type { CommentDot } from '../drops/commentDot'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'

// The card's stat buttons (design-system.html, Drop card): 24px, 14px icons, the count in 12px mono,
// pressed in the text colour with the icon filled, so colour is never the only signal.
const stat = 'relative z-10 inline-flex h-6 cursor-pointer min-w-6 items-center gap-1 rounded-sm px-1.5 font-mono text-xs font-medium text-text-muted tabular-nums transition-colors duration-[120ms] hover:bg-hover hover:text-text active:bg-press focus-ring disabled:cursor-default disabled:opacity-60 aria-pressed:text-text aria-pressed:[&>svg]:fill-current [&>svg]:size-3.5'
// The viewer's pills (design-system.html, Drop viewer): 28px, a hairline ring, the icon and the like's
// count in mono; pressed is the sunken fill with the icon filled. The words are their names and
// tooltips. The bookmark has no count, so its pill is a 28px circle.
const pill = 'inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full bg-surface px-2.5 font-mono text-xs font-medium text-text-muted shadow-[inset_0_0_0_1px_var(--line-strong)] transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring disabled:cursor-default disabled:opacity-60 aria-pressed:bg-sunken aria-pressed:text-text aria-pressed:[&>svg]:fill-current [&>svg]:size-3.5'

/**
 * ReactionButtons are the like and the bookmark for one drop: two toggles, each naming the drop so a
 * grid of them does not announce twenty buttons called "Like" with nothing to tell them apart, and
 * each reporting its state through aria-pressed and a filled icon rather than through color alone.
 *
 * The count next to the like is everyone's and comes from the drop the caller was handed, which is
 * the server's answer: nothing here adds one on a click, because two people can like at once and a
 * guessed number is a number no other screen agrees with. The bookmark carries no count at all,
 * because it is the reader's own and appears in nobody else's answer.
 *
 * A refusal goes to the toast. Both writes are silent on success, so without this a like the server
 * would not take, a drop that has just been restricted, or a browser that is offline, all leave the
 * button in its old state with nothing to say the request did not land.
 *
 * Pressing like blooms the heart (design-system.html, Animations): a drop falls into it and colour
 * spreads from where it lands, a pale front first and the accent behind it, then settles into the
 * filled text colour. It plays on the press and is decoration only, so the fill and the count stay
 * the server's: the colour waits, fully spread, until the server has said the like landed and only
 * then fades to the filled heart; a refusal takes the bloom back, a heart that arrives liked does
 * not play, an unlike is silent, and nothing plays with reduced motion. The count rises into place
 * for the change that answers the reader's own press, and for no other.
 *
 * On the card the comment count sits between them and is the caller's: it is a door into the viewer
 * and not a reaction, so `comments` renders it here only to keep the three in one row. dot is the
 * bell's dot on the icon's corner: amber for unresolved change requests, teal for unread comments.
 * hideZero (the card) shows a count only above zero; the button's name still says "0 likes".
 */
export default function ReactionButtons({ drop, variant = 'pill', onComments, dot = null, hideZero = false }: { drop: Drop; variant?: 'card' | 'pill'; onComments?: () => void; dot?: CommentDot; hideZero?: boolean }) {
  const like = useSetLike(drop.slug)
  const mark = useSetBookmark(drop.slug)
  const toast = useToast()
  // bloom counts the reader's presses of like, so each one plays from the start; 0 is no bloom.
  // ripe is the colour having finished spreading: the bloom fades once it is ripe and the like landed.
  const [bloom, setBloom] = useState(0)
  const [ripe, setRipe] = useState(false)
  // awaiting is a press whose answer has not changed the count yet. The next change of the count is
  // that answer, so it rises; any other change (someone else's like on a refetch) does not.
  const [awaiting, setAwaiting] = useState(false)
  const [seen, setSeen] = useState(drop.social.likes)
  const [rise, setRise] = useState(false)
  const s = drop.social
  if (seen !== s.likes) {
    setSeen(s.likes)
    setRise(awaiting)
    setAwaiting(false)
  }
  const landed = ripe && s.likedByMe
  const cls = variant === 'card' ? stat : pill
  const refused = (e: Error) => toast.show(detailOf(e), [], { role: 'alert' })
  return (
    <>
      {tipped(
        variant,
        s.likedByMe ? 'Unlike' : 'Like',
        <button
          type="button"
          aria-pressed={s.likedByMe}
          aria-label={`${s.likedByMe ? 'Liked' : 'Like'} ${drop.slug}, ${formatCount(s.likes, 'like')}`}
          disabled={like.isPending}
          onClick={() => {
            const on = !s.likedByMe
            setAwaiting(true)
            setRipe(false)
            setBloom(on && !reducedMotion() ? (n) => n + 1 : 0)
            like.mutate(on, {
              onError: (e) => {
                setBloom(0)
                setAwaiting(false)
                refused(e)
              },
            })
          }}
          // The button is disabled while the request is out; a bloom is not dimmed for it.
          className={cn(cls, bloom > 0 && 'like-blooming disabled:opacity-100!')}
        >
          <span className="relative inline-flex">
            <Heart aria-hidden="true" className={cn('like-heart size-3.5', s.likedByMe && 'fill-current')} />
            {bloom > 0 && (
              <span
                key={bloom}
                aria-hidden="true"
                data-like-bloom
                data-landed={landed || undefined}
                className={cn('like-bloom', landed && 'like-landed')}
                onAnimationEnd={(e) => {
                  // Its own animation is the fade, the last thing to play. Before that, the full
                  // colour finishing is what makes the bloom ripe.
                  if (e.target === e.currentTarget) setBloom(0)
                  else if ((e.target as SVGElement).dataset.likeFill === 'full') setRipe(true)
                }}
              >
                <span data-like-drop className="like-drop" />
                <Heart data-like-fill="pale" className="like-fill like-fill-pale size-3.5" />
                <Heart data-like-fill="full" className="like-fill size-3.5" />
              </span>
            )}
          </span>
          {!(hideZero && s.likes === 0) && (
            <span key={s.likes} aria-hidden="true" className={cn(rise && 'animate-[reaction-rise_200ms_var(--ease-v2)] motion-reduce:animate-none')}>
              {s.likes}
            </span>
          )}
        </button>,
      )}
      {onComments && (
        <button
          type="button"
          aria-label={`${formatCount(s.comments, 'comment')} on ${drop.slug}${dot === 'request' ? `, ${formatCount(s.openChangeRequests, 'unresolved change request')}` : dot === 'new' ? ', new comments' : ''}`}
          onClick={onComments}
          className={cls}
        >
          {/* The dot sits on the icon's top right corner, not on the count. */}
          <span className="relative inline-flex">
            <CommentIcon />
            {dot && <span aria-hidden="true" data-dot={dot} className={cn('absolute -top-0.5 -right-0.5 size-1.5 rounded-full ring-2 ring-surface', dot === 'request' ? 'bg-warning' : 'bg-accent')} />}
          </span>
          {!(hideZero && s.comments === 0) && <span aria-hidden="true">{variant === 'pill' ? `Comments ${s.comments}` : s.comments}</span>}
        </button>
      )}
      {tipped(
        variant,
        s.bookmarkedByMe ? 'Remove bookmark' : 'Bookmark',
        <button
          type="button"
          aria-pressed={s.bookmarkedByMe}
          aria-label={`${s.bookmarkedByMe ? 'Bookmarked' : 'Bookmark'} ${drop.slug}`}
          disabled={mark.isPending}
          onClick={() => mark.mutate(!s.bookmarkedByMe, { onError: refused })}
          className={cn(
            cls,
            variant === 'pill' && 'w-7 justify-center px-0!',
          )}
        >
          <Bookmark aria-hidden="true" />
        </button>,
      )}
    </>
  )
}

/** reducedMotion is the reader having asked for less motion: the bloom is then never started. */
function reducedMotion() {
  return typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

/** tipped gives the viewer's icon pills a tooltip with their word; the card's buttons have none (drop-card.md). */
function tipped(variant: 'card' | 'pill', label: string, button: ReactElement) {
  return variant === 'pill' ? <Tooltip label={label}>{button}</Tooltip> : button
}

// Open comments use lucide's message-circle (design-system.html, Icons).
function CommentIcon() {
  return <MessageCircle aria-hidden="true" className="size-3.5 shrink-0" />
}
