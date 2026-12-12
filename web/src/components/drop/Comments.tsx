import { useEffect, useId, useLayoutEffect, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react'
import { detailOf } from '../../api/client'
import { useAddComment, useMarkNotificationsRead, useUnreadComments } from '../../api/queries'
import type { Anchor, Comment, Drop, User } from '../../api/types'
import { byteLength, titleCountName } from '../../lib/format'
import { ArrowUp, MessageCircle, X } from 'lucide-react'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import PinGlyph from './PinGlyph'
import SpotButton from './SpotButton'
import MissingSpotNotice, { type MissingSpot } from './MissingSpotNotice'
import Tooltip from '../ui/Tooltip'
import ChangeRequestToggle from './ChangeRequestToggle'
import CommentCard from './CommentCard'
import { useMentions } from './useMentions'
import TitleCount from '../ui/TitleCount'
import type { Thread, ThreadPins } from './useThread'
import type { CommentDraft } from './useCommentDraft'
import { useCommentFields } from './CommentFields'

export type { ThreadPins }

/**
 * BoxPin is the comment box's pin icon and the spot it attached (design 2026-10-24 section 16): off,
 * picking a spot on the website, or a spot attached that the next comment is posted with. onClick does
 * what M does (off and attached pick, picking stops); onClear drops the spot (the chip's ×); onPosted
 * is called with the spot a comment was posted with, once that post lands.
 */
export type BoxPin = {
  state: 'off' | 'picking' | 'attached'
  unavailable: string | null
  attachment: { anchor: Anchor; label: string } | null
  grouping?: boolean
  missing?: MissingSpot
  editSpots?: () => void
  onClick: () => void
  onClear: () => void
  onPosted: (anchor: Anchor) => void
}

/** reducedMotion is the reader's wish for less motion, so a scroll into view jumps rather than glides. */
const reducedMotion = () => typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

/**
 * Comments is the thread under a drop: every comment as text, oldest first, each with its replies
 * indented under it (one level deep, design 2026-10-18 section 3) and a Reply that opens a box
 * there, a delete on the ones this reader may actually remove, and the form for a new comment at the
 * end. Bodies are rendered as text by React and nothing here interprets them.
 *
 * Each top-level comment is a CommentCard, which offers delete and the resolved check exactly where the
 * server would allow them. aboveList is the viewer's agent hint, and highlight is the comment a notification opened.
 *
 * The form's cap is the instance's own social.maxCommentBytes, counted in bytes rather than in
 * characters because that is what the server counts: a Norwegian comment is two bytes per accented
 * letter, so a form that counted characters would say a body was fine and then watch it be refused.
 * There is no running count under the box (design 2026-10-24 section 3.1): only a body over the cap
 * says so. The cap is only advisory here, and deliberately so: the server enforces it, and while the
 * instance settings are still loading this form refuses nothing on their behalf.
 *
 * The box leads the section, above the threads, which come newest activity first (design-system.html,
 * Comments). Closed it is one line with only Post at its right end, inactive; focus opens it, and it
 * stays open while it holds words, a change request, a spot or a pick under way. Open, Change request
 * and Pin to page show below the text with Post. An empty thread says only "No comments yet".
 *
 * boxPin, given in the viewer on a drop with a website, is Pin to page (design 2026-10-24 section 16):
 * the page pin as a line icon, muted while off like Change request, teal on hover, filled teal with no
 * background while picking a spot, and faded, with a tooltip saying why, when the drop cannot take
 * comments on the page. An attached spot takes its place as a teal chip naming it, with a × that drops
 * it; the box takes the focus, and the spot is posted with the comment.
 *
 * The change-request icon beside it makes the comment a change request (section 15), off again after each post.
 *
 * thread is the drop's comments and their pins on the website (useThread), held by whoever mounts
 * this: the viewer keeps it above the panel, so pins stay drawn while the panel is closed. This
 * component tells it which resolved comments are open, whose pins are drawn too, and stops saying so
 * when it goes.
 */
export default function Comments({ drop, me, thread, draft, ring, onHover, focusBox = false, highlight, highlightKey, aboveList, boxPin, heading = true }: {
  drop: Drop
  me: User
  thread: Thread
  /** The comment being written and the replies left unfinished, held above so another box can share them. */
  draft: CommentDraft
  /** The comment whose pin was clicked on the page: marked and scrolled to, without taking the focus. */
  ring?: { id: string; key: number }
  /** Hears the pointer or the focus coming onto a comment and leaving it, the thread going away included. */
  onHover?: (id: string, on: boolean) => void
  focusBox?: boolean
  highlight?: string
  /** highlightKey changes each time highlight is asked for, so the same comment can be brought back into view. */
  highlightKey?: string
  aboveList?: ReactNode
  boxPin?: BoxPin
  /** heading shows the "Comments | N" heading; false keeps it for screen readers only, where a tab already says it. */
  heading?: boolean
}) {
  const id = useId()
  const box = useRef<HTMLTextAreaElement>(null)
  // The comment-count door lands here with the box focused, and so does attaching a spot on the page.
  // A live text change updates the chip without stealing focus from the floating box.
  const anchor = boxPin?.attachment?.anchor
  const attachedKey = anchor && JSON.stringify([anchor.path, anchor.selector, anchor.point, anchor.additional?.map((s) => s.selector)])
  useEffect(() => {
    if (focusBox || attachedKey) box.current?.focus()
  }, [focusBox, attachedKey])
  const comments = thread.query
  const { items, pinOf, setOpen: openChanged, clearOpen } = thread
  // Resolved comments are open only here: when the thread is no longer listed, none is.
  useEffect(() => clearOpen, [clearOpen])
  // Showing the thread reads it: the reader's unread comment lines on this drop are marked read, which
  // takes the purple dot off its comment count and the lines off the bell's unread number. Each id is
  // sent once, however often the list refreshes.
  const unreadHere = useUnreadComments().data?.filter((n) => n.drop.slug === drop.slug)
  const markRead = useMarkNotificationsRead()
  const sent = useRef(new Set<string>())
  const toMark = (unreadHere ?? []).map((n) => n.id).filter((i) => !sent.current.has(i))
  const markKey = toMark.join(',')
  useEffect(() => {
    if (!markKey) return
    const ids = markKey.split(',')
    ids.forEach((i) => sent.current.add(i))
    markRead.mutate({ ids })
    // markRead is a new object each render; the ids are what change.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [markKey])
  const { body, setBody, changeRequest, setChangeRequest } = draft
  const { add, mentions, max, tooLong, canSend, send } = useCommentFields(drop.slug, draft, box)
  const [focused, setFocused] = useState(false)
  // The one open reply box, by the comment it answers.
  const [replyTo, setReplyTo] = useState<string | null>(null)
  // A comment a notification opened may be on a later page: read on until it is found or the thread
  // ends, and say so when it is no longer there.
  const found = highlight === undefined || items.some((c) => c.id === highlight)
  const { hasNextPage, isFetchingNextPage, fetchNextPage, isSuccess } = comments
  useEffect(() => {
    if (!found && isSuccess && hasNextPage && !isFetchingNextPage) void fetchNextPage()
  }, [found, isSuccess, hasNextPage, isFetchingNextPage, fetchNextPage])
  const gone = !found && isSuccess && !hasNextPage

  // Open while it has focus or holds anything to post: words, a change request, a spot or a pick under way.
  const hasDraft = body !== '' || changeRequest || !!boxPin?.attachment || boxPin?.state === 'picking'
  const expanded = focused || hasDraft
  // Opening on focus grows the box downwards, which can push its tools out of the panel's view; once it
  // has grown, the whole box is brought into view.
  const frame = useRef<HTMLDivElement>(null)
  const wasOpen = useRef(expanded)
  useEffect(() => {
    const opened = expanded && !wasOpen.current
    wasOpen.current = expanded
    if (!opened || !focused) return
    const t = setTimeout(() => frame.current?.scrollIntoView?.({ block: 'nearest', behavior: reducedMotion() ? 'auto' : 'smooth' }), 210)
    return () => clearTimeout(t)
  }, [expanded, focused])

  // The notice adds a row below Post. Keep its actions in reach on a short sheet.
  const missingLabel = boxPin?.missing?.label
  useLayoutEffect(() => {
    if (focused && missingLabel) box.current?.form?.scrollIntoView?.({ block: 'nearest' })
  }, [focused, missingLabel])

  function submit(e: FormEvent) {
    e.preventDefault()
    if (boxPin?.missing || boxPin?.grouping) return
    const onPosted = boxPin?.onPosted
    send(boxPin?.attachment?.anchor, (anchor) => anchor && onPosted?.(anchor))
  }

  return (
    <section aria-labelledby={`${id}-heading`} className="space-y-3">
      {/* The same "title | count" as every heading with a count (ui/TitleCount); hidden when a tab
          around the thread already says it. */}
      <h2 id={`${id}-heading`} aria-label={titleCountName('Comments', drop.social.comments)} className={heading ? 'text-sm font-semibold' : 'sr-only'}>
        <TitleCount title="Comments" count={drop.social.comments} />
      </h2>
      {aboveList}
      {/* The box leads the section: new threads land right under it, newest first. */}
      <form onSubmit={submit} hidden={boxPin?.grouping} className="scroll-mb-2 space-y-2">
        {/* One box (design-system.html, Comments). Closed, it is one line with only Post at its right
            end; open, Change request and Pin to page show below the text, under a hairline, with Post.
            It opens on focus and stays open while it holds anything to post. */}
        <div
          ref={frame}
          onFocus={() => setFocused(true)}
          onBlur={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFocused(false)
          }}
          className={cn(
            'relative rounded-card bg-surface shadow-[inset_0_0_0_1px_var(--line-field)] transition-shadow duration-[120ms]',
            'focus-within:shadow-[inset_0_0_0_1px_var(--focus),0_0_0_3px_color-mix(in_srgb,var(--focus)_22%,transparent)]',
            !expanded && 'flex items-center',
          )}
        >
          <textarea
            id={`${id}-body`}
            aria-label="Add a comment"
            placeholder={boxPin?.attachment ? `Comment on ${boxPin.attachment.label}` : 'Add a comment, @ to mention'}
            ref={box}
            data-comment-box
            value={body}
            onChange={(e) => setBody(e.target.value)}
            {...mentions.textareaProps}
            onKeyDown={mentions.onKeyDown}
            // A click opens the box even when the focus was already here and the box had not heard of it.
            onClick={() => setFocused(true)}
            // While the @ list is up, Esc closes it and leaves the viewer open.
            data-escape-stays={mentions.open || undefined}
            rows={expanded ? 3 : 1}
            className={cn(
              'block w-full min-w-0 resize-none bg-transparent px-3 py-2.5 text-label leading-5 text-text outline-none placeholder:text-faint',
              'transition-[height] duration-200 ease-[cubic-bezier(.2,.8,.2,1)] motion-reduce:transition-none',
              expanded ? 'h-[72px]' : 'h-10 flex-1',
            )}
          />
          <div className={cn('flex items-center gap-1', expanded ? 'px-1.5 pt-1 pb-1.5 shadow-[inset_0_1px_0_var(--line)]' : 'shrink-0 pr-1.5')}>
            {expanded && (
              <>
                <ChangeRequestToggle pressed={changeRequest} onToggle={() => setChangeRequest(!changeRequest)} />
                {boxPin?.attachment ? (
                  <span className="inline-flex h-6 min-w-0 items-center gap-1 rounded-sm bg-accent-soft pr-1 pl-2 text-xs font-medium text-accent-text">
                    {/* A spot already picked: the teardrop with a dot. */}
                    <PinGlyph mark="dot" className="size-[13px] shrink-0" />
                    <span className="sr-only">Pinned to</span> <span className="truncate">{boxPin.attachment.label}</span>
                    <button
                      type="button"
                      aria-label={boxPin.attachment.anchor.additional ? 'Remove all spots' : 'Remove the spot'}
                      onClick={() => {
                        boxPin.onClear()
                        box.current?.focus()
                      }}
                      className="grid size-[18px] shrink-0 place-items-center rounded-sm hover:bg-[color-mix(in_srgb,var(--accent)_15%,transparent)] focus-ring"
                    >
                      <X aria-hidden="true" className="size-3" />
                    </button>
                  </span>
                ) : (
                  boxPin && (
                    <Tooltip label={boxPin.unavailable ?? (boxPin.state === 'picking' ? 'Stop picking' : 'Pin to page')}>
                      {/* The page's pin as a line icon, muted like Change request at rest, teal on hover,
                          and filled teal with no background while picking; faded when unavailable. */}
                      <button
                        type="button"
                        aria-label="Pin to page"
                        aria-pressed={boxPin.state === 'picking'}
                        aria-disabled={boxPin.unavailable !== null}
                        data-state={boxPin.state}
                        onClick={() => boxPin.unavailable === null && boxPin.onClick()}
                        className={cn(
                          'grid size-7 shrink-0 place-items-center rounded-md transition-colors duration-[120ms] focus-ring',
                          boxPin.unavailable !== null
                            ? 'cursor-not-allowed text-faint'
                            : boxPin.state === 'picking'
                              ? 'text-accent-text'
                              : 'text-text-muted hover:bg-hover hover:text-accent-text',
                        )}
                      >
                        <PinGlyph filled={boxPin.state === 'picking'} />
                      </button>
                    </Tooltip>
                  )
                )}
                {boxPin?.attachment && boxPin.editSpots && (
                  <SpotButton count={1 + (boxPin.attachment.anchor.additional?.length ?? 0)} onEdit={boxPin.editSpots} disabled={draft.sending} />
                )}
                <span className="flex-1" />
              </>
            )}
            {/* Post is the one element in both states, so it keeps the focus as the box opens. */}
            <Tooltip label="Post">
              <Button type="submit" size="icon-sm" aria-label="Post" disabled={!canSend || !!boxPin?.missing} className="rounded-full shadow-none [&_svg]:size-[15px]">
                <ArrowUp aria-hidden="true" />
              </Button>
            </Tooltip>
          </div>
          {mentions.list}
        </div>
        {boxPin?.missing && <MissingSpotNotice spot={boxPin.missing} disabled={draft.sending} />}
        {tooLong && <p role="alert" className="text-label text-danger">Too long, at most {max} bytes</p>}
        {add.isError && <p role="alert" className="text-label text-danger">{detailOf(add.error)}</p>}
      </form>
      {gone && <p role="status" className="text-label text-text-muted">That comment is no longer here.</p>}
      {comments.isPending && <p role="status" className="text-label text-text-muted">Loading comments</p>}
      {comments.isError && <p role="alert" className="text-label text-danger">The comments could not be loaded. {detailOf(comments.error)}</p>}
      {comments.isSuccess && items.length === 0 && (
        <div className="grid place-items-center gap-1.5 px-4 py-9 text-center">
          <span aria-hidden="true" className="mb-2 grid size-10 place-items-center rounded-card bg-sunken text-text-muted shadow-[inset_0_0_0_1px_var(--line)]">
            <MessageCircle className="size-[18px]" />
          </span>
          <p className="text-label font-medium">No comments yet</p>
        </div>
      )}
      {/* The thread is one flat list, a hairline between comments; each comment's own 8px side padding
          is taken back so its text lines up with the box. */}
      <ul
        className="-mx-2"
        // Collapsing the empty box on mouse-down would move the button out from
        // under the pointer. Transfer focus once the click has reached the button.
        onMouseDownCapture={(e) => {
          if (focused && !hasDraft && e.button === 0 && (e.target as Element).closest('button')) e.preventDefault()
        }}
        onClickCapture={(e) => {
          if (focused && !hasDraft) (e.target as Element).closest('button')?.focus({ preventScroll: true })
        }}
      >
        {items.map((c) => (
          <CommentCard
            key={c.id}
            comment={c}
            drop={drop}
            me={me}
            highlight={c.id === highlight}
            highlightKey={highlightKey}
            ringed={ring?.id === c.id ? ring.key : undefined}
            onHover={onHover && ((on) => onHover(c.id, on))}
            pin={pinOf(c)}
            onOpenChange={(on) => openChanged(c.id, on)}
            onReply={() => setReplyTo(c.id)}
            replyBox={
              replyTo === c.id ? (
                <ReplyBox
                  slug={drop.slug}
                  parent={c}
                  who={c.author.name || c.author.email}
                  max={max}
                  draft={draft.replies[c.id] ?? ''}
                  onChange={(typed) => draft.setReply(c.id, typed)}
                  onClose={(left) => {
                    draft.setReply(c.id, left)
                    // Only its own box: a reply that lands late leaves one opened since on another comment.
                    setReplyTo((open) => (open === c.id ? null : open))
                  }}
                />
              ) : undefined
            }
          />
        ))}
      </ul>
      {comments.hasNextPage && (
        <Button variant="secondary" size="sm" onClick={() => void comments.fetchNextPage()} disabled={comments.isFetchingNextPage}>
          Load more
        </Button>
      )}
    </section>
  )
}

/**
 * ReplyBox is the box under a comment's last reply: focused when it opens, Post reply sends the
 * trimmed body with the parent's id. There is no Cancel: Esc or a click anywhere outside the box puts
 * it away, keeping what was typed, which comes back when Reply is pressed again. After a post or Esc
 * the focus goes back to the Reply button that opened it. autoFocus false leaves the focus where it
 * is when the box appears, for a box that is shown without being asked for.
 *
 * onChange hears every change, so whoever keeps reply drafts has the text even when the box goes
 * without being closed: the panel shows another tab, or what held the box is taken away. A post that
 * lands after that still empties the draft.
 *
 * The card beside a pin shows this box all the time: there Esc closes the card (onEscape), the button
 * is Send (submitLabel), and it waits while the card has just moved (settling).
 */
export function ReplyBox({ slug, parent, who, max, draft, onClose, onChange, autoFocus = true, onEscape, settling = false, submitLabel = 'Post reply', placeholder, compact = false }: {
  slug: string
  parent: Comment
  who: string
  max: number | undefined
  draft: string
  onClose: (draft: string) => void
  onChange?: (text: string) => void
  autoFocus?: boolean
  /** Given, Esc is whoever holds the box's to answer, and the box stays as it is. */
  onEscape?: () => void
  /** The box has just moved: its button takes no press until it has settled. */
  settling?: boolean
  /** The button's name, where the box is not the thread's. */
  submitLabel?: string
  placeholder?: string
  /** One line with the button at its end until it is clicked into or holds words, as the comment box is. */
  compact?: boolean
}) {
  const id = useId()
  const box = useRef<HTMLTextAreaElement>(null)
  const add = useAddComment(slug)
  const [focused, setFocused] = useState(false)
  // A reply left by clicking away comes back when Reply is pressed again.
  const [body, setBodyState] = useState(draft)
  // The draft is written from here as it is typed. Changed from elsewhere, by the other box for the
  // same comment, it is shown here too, so this box never sends older words.
  const [seen, setSeen] = useState(draft)
  if (draft !== seen) {
    setSeen(draft)
    if (draft !== body) setBodyState(draft)
  }
  const setBody = (v: string) => {
    setBodyState(v)
    onChange?.(v)
  }
  const mentions = useMentions(slug, box, body, setBody)
  const frame = useRef<HTMLDivElement>(null)
  const expanded = !compact || focused || body !== ''
  // The box grows with its text, a picked mention included, from one line up to eight.
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(Math.max(el.scrollHeight, 36), 180)}px`
  }, [body])
  // Focused when it opens, and brought whole into view, its Post reply included.
  useEffect(() => {
    if (!autoFocus) return
    box.current?.focus({ preventScroll: true })
    frame.current?.scrollIntoView?.({ block: 'nearest', behavior: reducedMotion() ? 'auto' : 'smooth' })
    // Only as it opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const text = body.trim()
  const tooLong = max !== undefined && byteLength(text) > max

  // A click away puts the box away, keeping what was typed for next time. Not while it is posting, and
  // not when the whole window loses the focus (another app or tab), which is no choice about the reply.
  const latest = useRef({ body, pending: add.isPending, onClose })
  // Set once the box is being put away (posted or Esc), so the focus moving to Reply is not read as a
  // click away that would save the text again as a draft.
  const closing = useRef(false)
  useLayoutEffect(() => {
    latest.current = { body, pending: add.isPending, onClose }
  })
  useEffect(() => {
    const el = frame.current
    if (!el) return
    const away = (e: FocusEvent) => {
      if (closing.current || el.contains(e.relatedTarget as Node | null) || latest.current.pending) return
      setTimeout(() => {
        if (closing.current || !el.isConnected) return
        if (document.hasFocus() && !el.contains(document.activeElement)) latest.current.onClose(latest.current.body)
      })
    }
    el.addEventListener('focusout', away)
    return () => el.removeEventListener('focusout', away)
  }, [])

  // Posted or put away with Esc, the focus goes back to Reply; a click elsewhere leaves it where it went.
  function close(keep: string) {
    closing.current = true
    const li = box.current?.closest('li')
    onClose(keep)
    li?.querySelector<HTMLElement>('button[aria-label^="Reply to"]')?.focus()
  }
  function submit(e: FormEvent) {
    e.preventDefault()
    if (text === '' || tooLong || settling || add.isPending) return
    // The promise is heard whether or not the box is still here, unlike a callback given to mutate.
    add.mutateAsync({ body: text, parentId: parent.id, mentions: mentions.ids(text) }).then(
      () => close(''),
      () => {},
    )
  }
  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    // The @ list takes its keys first, Esc included: it closes the list and not the reply box.
    if (mentions.onKeyDown(e)) return
    if (e.key === 'Escape') {
      e.stopPropagation()
      if (onEscape) onEscape()
      else close(body)
    }
  }

  return (
    <form onSubmit={submit} data-escape-stays className="mt-3 space-y-2">
      <label htmlFor={`${id}-reply`} className="sr-only">
        Reply to {who}
      </label>
      {/* The same box as the comment's: the text, then under a subtle rule Post reply on the right; no
          Cancel, since a click away or Esc puts it away. A reply is neither a change request nor pinned,
          so it has no tools on the left. While it is written in, it takes the comment box's focus ring. */}
      <div
        ref={frame}
        data-expanded={expanded}
        onFocus={() => setFocused(true)}
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFocused(false)
        }}
        className={cn(
          'relative rounded-md bg-surface shadow-[inset_0_0_0_1px_var(--line-field)] transition-shadow duration-[120ms] focus-within:shadow-[inset_0_0_0_1px_var(--focus),0_0_0_3px_color-mix(in_srgb,var(--focus)_22%,transparent)]',
          !expanded && 'flex items-center',
        )}
      >
        {/* One line to start, growing with what is typed up to eight lines, then scrolling. */}
        <textarea
          id={`${id}-reply`}
          ref={box}
          value={body}
          onChange={(e) => setBody(e.target.value)}
          {...mentions.textareaProps}
          onKeyDown={onKey}
          rows={1}
          placeholder={placeholder}
          // A click opens the box even when the focus was already here.
          onClick={() => setFocused(true)}
          className={cn('block h-9 max-h-[180px] w-full resize-none bg-transparent px-3 py-2 text-label leading-5 text-text outline-none placeholder:text-faint', !expanded && 'min-w-0 flex-1')}
        />
        <div className={cn('flex items-center justify-end gap-0.5', expanded ? 'px-1.5 pt-1 pb-1.5 shadow-[inset_0_1px_0_var(--line)]' : 'shrink-0 pr-1.5')}>
          <Tooltip label={submitLabel}>
            <Button type="submit" size="icon-sm" aria-label={submitLabel} aria-disabled={settling || undefined} disabled={add.isPending || text === '' || tooLong} className="rounded-full shadow-none [&_svg]:size-[15px]">
              <ArrowUp aria-hidden="true" />
            </Button>
          </Tooltip>
        </div>
        {mentions.list}
      </div>
      {tooLong && <p role="alert" className="text-label text-danger">Too long, at most {max} bytes</p>}
      {add.isError && <p role="alert" className="text-label text-danger">{detailOf(add.error)}</p>}
    </form>
  )
}
