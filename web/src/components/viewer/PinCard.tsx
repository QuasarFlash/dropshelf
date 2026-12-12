import { ArrowUpRight } from 'lucide-react'
import { useEffect, useLayoutEffect, useRef, useState, type FocusEvent as ReactFocusEvent, type ReactNode } from 'react'
import { useInstance, useMarkNotificationsRead, useUnreadComments } from '../../api/queries'
import type { Comment, Drop, User } from '../../api/types'
import { Byline, CommentText } from '../drop/CommentBody'
import { ReplyBox } from '../drop/Comments'
import { nameOf, shortName } from '../drop/names'
import PinGlyph from '../drop/PinGlyph'
import type { CommentDraft } from '../drop/useCommentDraft'
import Badge from '../ui/Badge'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'
import type { PinCardApi } from './usePinCard'

/**
 * PinCard is a pinned comment shown beside its pin on the page: its number, who wrote it and when,
 * the Change request tag, the text, who resolved it, the replies oldest first, and a reply box. It is
 * for reading and answering where the comment points. Reactions, Resolve, Edit and Delete are in the
 * thread, one press away with Show in comments.
 *
 * It is at most 360px wide and 60% of the stage's height. The comment and its replies scroll inside
 * it, and the reply box stays in view under them. A reply typed here is the same draft as the
 * thread's reply box for this comment, and is kept when the card closes.
 *
 * It is a dialog without a focus trap, and opening it does not move the focus: focusReply does, when
 * the pin was pressed from the keyboard. Esc closes it and hands the focus back to the pin. Reading
 * is not opening: the comment's unread notifications are marked read when the reader first moves the
 * pointer, presses or presses a key in the card itself.
 */
export default function PinCard({ comment: c, drop, me, draft, focusReply, settling, rootProps, onClose, onShow }: {
  comment: Comment
  drop: Drop
  me: User
  draft: CommentDraft
  focusReply: number
  settling: boolean
  rootProps: PinCardApi['cardProps']
  onClose: (opts?: { refocus?: boolean }) => void
  /** Show in comments: open the panel at this comment. */
  onShow: () => void
}): ReactNode {
  const root = useRef<HTMLDivElement>(null)
  const max = useInstance().data?.social.maxCommentBytes
  // A posted reply leaves an empty box: the box is made anew, since it keeps its own text while open.
  const [boxKey, setBoxKey] = useState(0)
  // The focus was in the box that a sent reply took away: the new box takes it.
  const refocus = useRef(false)
  useEffect(() => {
    if (focusReply || refocus.current) root.current?.querySelector('textarea')?.focus({ preventScroll: true })
    refocus.current = false
  }, [focusReply, boxKey])

  // The reader's unread lines for this comment on this drop, marked read once the reader does
  // something in the card: moves the pointer in it, presses in it, or presses a key. Not the card
  // opening, and not the focus being put in it, which a click reported by the page can bring about.
  const unread = useUnreadComments().data?.filter((n) => n.drop.slug === drop.slug && n.commentId === c.id)
  const markRead = useMarkNotificationsRead()
  const sent = useRef(new Set<string>())
  const [entered, setEntered] = useState(false)
  const toMark = entered ? (unread ?? []).map((n) => n.id).filter((i) => !sent.current.has(i)) : []
  const markKey = toMark.join(',')
  useEffect(() => {
    if (!markKey) return
    const ids = markKey.split(',')
    ids.forEach((i) => sent.current.add(i))
    markRead.mutate({ ids })
    // markRead is a new object each render; the ids are what change.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [markKey])

  // The pointer and the focus coming into the card and leaving it, heard on the card as a whole.
  const heard = useRef(rootProps)
  const still = useRef(!settling)
  useLayoutEffect(() => {
    heard.current = rootProps
    still.current = !settling
  })
  useEffect(() => {
    const el = root.current
    if (!el) return
    const enter = () => heard.current.onPointerEnter()
    const leave = () => heard.current.onPointerLeave()
    const focusIn = () => heard.current.onFocus()
    const acted = () => setEntered(true)
    // Not while the card has just moved: then it may be the card that moved, under a pointer at rest.
    const moved = () => still.current && setEntered(true)
    el.addEventListener('pointermove', moved)
    el.addEventListener('pointerdown', acted)
    el.addEventListener('keydown', acted)
    const focusOut = (e: FocusEvent) => heard.current.onBlur(e as unknown as ReactFocusEvent)
    el.addEventListener('pointerenter', enter)
    el.addEventListener('pointerleave', leave)
    el.addEventListener('focusin', focusIn)
    el.addEventListener('focusout', focusOut)
    return () => {
      el.removeEventListener('pointermove', moved)
      el.removeEventListener('pointerdown', acted)
      el.removeEventListener('keydown', acted)
      el.removeEventListener('pointerenter', enter)
      el.removeEventListener('pointerleave', leave)
      el.removeEventListener('focusin', focusIn)
      el.removeEventListener('focusout', focusOut)
    }
  }, [])

  const who = nameOf(c.author)
  const isResolved = c.resolved !== null
  const count = c.anchor?.additional?.length ? c.anchor.additional.length + 1 : null
  return (
    <div
      ref={root}
      role="dialog"
      aria-label={`Comment ${c.number ?? ''} from ${who}`.replace('  ', ' ')}
      data-pin-card=""
      className="flex w-[360px] max-w-[360px] flex-col rounded-card bg-raised text-label text-text shadow-e3"
      style={{ maxHeight: 'calc(var(--stage-h, 100vh) * 0.6)' }}
    >
      <div data-card-scroll="" className="min-h-0 overflow-y-auto px-3.5 py-3">
        <div className={cn('flex min-w-0 items-center gap-[7px]', count !== null && 'flex-wrap')}>
          {c.number !== null && (
            <span className={`inline-flex h-5 shrink-0 items-center gap-1 font-mono text-xs leading-none font-semibold ${isResolved ? 'text-text-muted' : 'text-accent-text'}`}>
              #{c.number}
              <PinGlyph filled mark="none" className="size-4 shrink-0" />
              {count && <span className="font-sans font-medium">{count} spots</span>}
            </span>
          )}
          <Byline comment={c} me={me} />
          <div className="ml-auto flex shrink-0 items-center gap-1">
            {c.changeRequest && (
              <Badge tone={isResolved ? 'success' : 'warning'} className="h-5">
                {isResolved ? 'Resolved' : 'Change request'}
              </Badge>
            )}
            <Tooltip label="Show in comments">
              <button type="button" aria-label="Show in comments" onClick={onShow} className="grid size-7 shrink-0 place-items-center rounded-sm text-text-muted hover:bg-hover hover:text-text focus-ring [&_svg]:size-[15px]">
                <ArrowUpRight aria-hidden="true" />
              </button>
            </Tooltip>
          </div>
        </div>
        <p className="mt-1.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
          <CommentText comment={c} />
        </p>
        {c.resolved && <p className="mt-1.5 text-xs text-text-muted">Resolved by {shortName(c.resolved.by)}</p>}
        {c.replies.length > 0 && (
          <ul aria-label="Replies" className="mt-3 ml-0.5 space-y-3.5 py-0.5 pl-3 shadow-[inset_2px_0_0_var(--line-strong)]">
            {c.replies.map((r) => (
              <li key={r.id}>
                <div className="flex min-w-0 items-center gap-[7px]">
                  <Byline comment={r} me={me} />
                </div>
                <p className="mt-1.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
                  <CommentText comment={r} />
                </p>
              </li>
            ))}
          </ul>
        )}
      </div>
      {/* Outside what scrolls, so it is always in view; its own top margin is taken back. */}
      <div className="shrink-0 px-2 pt-0 pb-2 shadow-[inset_0_1px_0_var(--line)] [&>form]:mt-2">
        <ReplyBox
          key={boxKey}
          slug={drop.slug}
          parent={c}
          who={who}
          max={max}
          draft={draft.replies[c.id] ?? ''}
          autoFocus={false}
          submitLabel="Send"
          placeholder="Reply…"
          compact
          settling={settling}
          onChange={(typed) => draft.setReply(c.id, typed)}
          onEscape={() => onClose({ refocus: true })}
          onClose={(left) => {
            draft.setReply(c.id, left)
            // Posted: the box starts over, empty.
            if (left !== '') return
            const at = document.activeElement
            refocus.current = !at || at === document.body || root.current?.contains(at) === true
            setBoxKey((k) => k + 1)
          }}
        />
      </div>
    </div>
  )
}
