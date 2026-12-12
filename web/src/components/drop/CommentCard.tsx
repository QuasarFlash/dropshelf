import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Check, ChevronsDownUp, CircleCheck, Pencil, Reply, RotateCcw, SmilePlus, Trash2 } from 'lucide-react'
import { detailOf } from '../../api/client'
import { useDeleteComment, useReact, useResolveComment } from '../../api/queries'
import type { Comment, Drop, User } from '../../api/types'
import { agoCompact } from '../../lib/expiry'
import type { ReactionName } from '../../lib/reactions'
import { canEdit } from '../../lib/roles'
import Badge from '../ui/Badge'
import { cn } from '../ui/cn'
import Tooltip from '../ui/Tooltip'
import CommentEditBox from './CommentEditBox'
import PinGlyph from './PinGlyph'
import ReactionPicker from './ReactionPicker'
import Reactions from './Reactions'
import { Byline, CommentText } from './CommentBody'
import { nameOf, shortName } from './names'
import type { ThreadPin } from './useThread'

// The actions float as a small bar at the right end of the item's own header row, centred on it and
// inside the comment (design-system.html, Comments), so they take no line of their own. At rest the
// bar is hidden by opacity, so its buttons keep their place in the tab order: tabbing to one shows the
// bar. It shows while the item is hovered or holds the focus, on a highlighted comment, and while its
// reaction picker is open. On a touch screen, with no hover, it always shows, in the row after the
// Change request pill rather than over it.
const bar =
  'z-[2] flex shrink-0 items-center gap-0.5 rounded-md p-0.5 transition-[opacity,transform] duration-[120ms] motion-reduce:transition-none ' +
  'absolute top-1/2 -right-1 bg-surface shadow-e2 dark:bg-raised opacity-0 pointer-events-none translate-y-[calc(-50%+2px)] ' +
  'has-[[data-react-for][aria-expanded=true]]:opacity-100 has-[[data-react-for][aria-expanded=true]]:pointer-events-auto has-[[data-react-for][aria-expanded=true]]:-translate-y-1/2 ' +
  '[@media(hover:none)]:static [@media(hover:none)]:translate-y-0! [@media(hover:none)]:bg-transparent [@media(hover:none)]:shadow-none [@media(hover:none)]:opacity-100 [@media(hover:none)]:pointer-events-auto'
// What shows the bar: the comment's own text block (not its replies), or the one reply.
const mainShows =
  'group-hover/main:opacity-100 group-hover/main:pointer-events-auto group-hover/main:-translate-y-1/2 group-focus-within/main:opacity-100 group-focus-within/main:pointer-events-auto group-focus-within/main:-translate-y-1/2 group-data-[highlight=true]/cm:opacity-100 group-data-[highlight=true]/cm:pointer-events-auto group-data-[highlight=true]/cm:-translate-y-1/2'
const replyShows =
  'group-hover/rp:opacity-100 group-hover/rp:pointer-events-auto group-hover/rp:-translate-y-1/2 group-focus-within/rp:opacity-100 group-focus-within/rp:pointer-events-auto group-focus-within/rp:-translate-y-1/2'
// The pill the bar covers while it shows (hover devices only; on touch they sit side by side).
const pillHides = 'transition-opacity duration-[120ms] motion-reduce:transition-none group-hover/main:opacity-0 group-focus-within/main:opacity-0 group-data-[highlight=true]/cm:opacity-0 [@media(hover:none)]:opacity-100!'
const iconButton = 'grid size-7 shrink-0 place-items-center rounded-sm text-text-muted hover:bg-hover hover:text-text focus-ring [&_svg]:size-[15px]'
// A folded row's Reopen hides until the row is hovered or focused, and always shows on touch.
const rowHidden = 'opacity-0 transition-opacity duration-[120ms] group-hover/cm:opacity-100 group-focus-within/cm:opacity-100 motion-reduce:transition-none [@media(hover:none)]:opacity-100'

/**
 * ReactControl is React and the picker it opens (design 2026-11-09): an icon button like Reply that
 * stays pressed while the picker is open, and takes the focus back when a pick or Esc closes it.
 */
function ReactControl({ id, label, mine, open, onOpen, onPick }: {
  id: string
  label: string
  mine: string[]
  open: boolean
  onOpen: (open: boolean) => void
  onPick: (emoji: ReactionName) => void
}) {
  const button = useRef<HTMLButtonElement>(null)
  const pickerId = useId()
  return (
    <>
      <Tooltip label="React">
        <button
          ref={button}
          type="button"
          data-react-for={id}
          aria-label={label}
          aria-expanded={open}
          aria-controls={open ? pickerId : undefined}
          onClick={() => onOpen(!open)}
          className={cn(iconButton, 'aria-expanded:bg-press aria-expanded:text-text')}
        >
          <SmilePlus aria-hidden="true" />
        </button>
      </Tooltip>
      {open && (
        <ReactionPicker
          id={pickerId}
          mine={mine}
          anchor={button}
          onClose={(refocus) => {
            onOpen(false)
            if (refocus) button.current?.focus()
          }}
          onPick={(emoji) => {
            onPick(emoji)
            onOpen(false)
            button.current?.focus()
          }}
        />
      )}
    </>
  )
}

/**
 * CommentCard is one top-level comment in the viewer's thread (design-system.html, Comments): a header
 * row with the comment's number, its pin when it has one, a 16px avatar, the short name, the time and
 * "edited" once its author has changed it, and at its right end the Change request pill; then the
 * text, the reactions, and the replies under a line. Its actions (React, Reply, Edit and Delete on
 * your own, Fold, Resolve) float at the right end of the header row while it is hovered or focused,
 * covering the pill; each reply has its own bar (React, Reply, Edit and Delete on your own).
 *
 * Edit is the author's alone, as the server decides: it swaps the text for CommentEditBox, and the
 * item's bar is gone until the box closes, when the focus goes back to Edit. A resolved change request folds to one line where it was, keeping its number, with who
 * resolved it, and a click opens it again. Resolve is offered where the server would allow it, the
 * author and anyone who may edit the drop.
 *
 * Resolving folds the comment, so the check moves to the folded row's Reopen; a keyboard user who
 * resolves a comment gets the focus back there. It is never disabled while a request runs, since
 * disabling a focused button drops the focus; a second press waits instead.
 *
 * highlight is the comment a notification opened: it is opened if it was folded, scrolled into view
 * and given the focus, on its check or, for a reader who may not resolve, on Reply. The card does this
 * itself when it mounts, so it happens exactly when the thread has loaded. ringed is the quieter one,
 * for a pin clicked on the page.
 *
 * replyBox is the box the thread opens under this comment while someone replies to it; Comments owns
 * which one is open, since only one is at a time.
 *
 * Reactions (design 2026-11-09): the comment's and each reply's emoji pills under its text. A reaction
 * shows at once and is put back, with the reason in a toast, if the server refuses it. A folded
 * comment shows none.
 *
 * Only a change request is work (design 2026-10-24 section 15): it carries the pill, amber "Change
 * request" while open and green "Resolved" once done, and Resolve. A comment, pinned or not, has
 * neither, so it is never resolved or folded.
 *
 * pin makes the comment's number a pinned one: the thread is the drop's one numbered list, and the
 * filled pin after a number says that comment is also on the page with that number. The number and
 * its pin are one button that shows the pin on the website when onShow is given, a plain mark
 * otherwise, and, when the pin's element is gone from the live page, one quiet line says so.
 * onOpenChange tells the thread whether a resolved comment is open, since only then is its pin drawn.
 */
export default function CommentCard({ comment: c, drop, me, highlight, highlightKey, ringed, onReply, replyBox, pin, onOpenChange, onHover }: {
  comment: Comment
  drop: Drop
  me: User
  highlight: boolean
  /** highlightKey changes when the same comment is highlighted again, so it comes back into view. */
  highlightKey?: string
  /**
   * ringed marks the comment as highlight does and brings it into view, without opening it or moving
   * the focus: its pin was clicked on the page, and the reader is still there. A new number rings it again.
   */
  ringed?: number
  onReply: () => void
  replyBox?: ReactNode
  pin?: ThreadPin
  onOpenChange?: (open: boolean) => void
  /** Hears the pointer or the keyboard's focus coming onto the comment, its replies included, and leaving it. */
  onHover?: (on: boolean) => void
}) {
  const li = useRef<HTMLLIElement>(null)
  const checkRef = useRef<HTMLButtonElement>(null)
  const replyRef = useRef<HTMLButtonElement>(null)
  const resolve = useResolveComment(drop.slug)
  const del = useDeleteComment(drop.slug)
  const react = useReact(drop.slug, { id: me.id, email: me.email, name: me.name })
  // The comment or reply whose picker is open, and the reaction just added, which pops once.
  const [picking, setPicking] = useState<string | null>(null)
  const [pop, setPop] = useState<{ id: string; emoji: string } | null>(null)
  const [opened, setOpened] = useState(highlight)
  // The comment or reply being edited, and the one whose Edit takes the focus back when its box closes.
  const [editing, setEditing] = useState<string | null>(null)
  const editReturn = useRef<string | null>(null)
  useEffect(() => {
    if (editing !== null || editReturn.current === null) return
    li.current?.querySelector<HTMLElement>(`[data-edit-for="${editReturn.current}"]`)?.focus()
    editReturn.current = null
  }, [editing])
  const moderator = canEdit(drop, me)
  const mayResolve = c.changeRequest && (moderator || c.author.id === me.id)
  // Deleting is the author's or an admin's alone, as the server decides: the owner and editors
  // moderate by resolving, never by removing someone else's words.
  const mayDelete = (x: Comment) => x.author.id === me.id || me.admin
  const isResolved = c.resolved !== null
  const folded = isResolved && !opened
  const who = nameOf(c.author)

  // Adjusted during render rather than in an effect.
  const [seen, setSeen] = useState({ highlight, isResolved })
  if (seen.highlight !== highlight || seen.isResolved !== isResolved) {
    setSeen({ highlight, isResolved })
    if (highlight && !seen.highlight) setOpened(true)
    // Resolving folds the comment however the reader got here, a notification included; reopening
    // forgets that it was opened, so resolving it again folds it again.
    if (isResolved !== seen.isResolved) setOpened(false)
  }

  // Resolving or reopening re-renders the check in the other row; the focus follows it there.
  const refocus = useRef(false)
  useEffect(() => {
    if (refocus.current) {
      refocus.current = false
      checkRef.current?.focus()
    }
  }, [isResolved])

  const openResolved = isResolved && opened
  useEffect(() => {
    onOpenChange?.(openResolved)
  }, [openResolved, onOpenChange])

  useEffect(() => {
    if (!highlight) return
    li.current?.scrollIntoView?.({ block: 'center' })
    ;(checkRef.current ?? replyRef.current)?.focus({ preventScroll: true })
  }, [highlight, highlightKey])
  useEffect(() => {
    if (ringed !== undefined) li.current?.scrollIntoView?.({ block: 'nearest' })
  }, [ringed])

  // The pointer and the focus on the comment as a whole: either one being here is "on", and it is
  // said only when that changes. Folding or opening swaps the element, so it is heard again then.
  const hover = useRef(onHover)
  useLayoutEffect(() => {
    hover.current = onHover
  })
  useEffect(() => {
    const el = li.current
    if (!el) return
    const here = { pointer: false, focus: false }
    const tell = (was: boolean) => {
      const on = here.pointer || here.focus
      if (on !== was) hover.current?.(on)
    }
    const set = (key: 'pointer' | 'focus', value: boolean) => {
      const was = here.pointer || here.focus
      here[key] = value
      tell(was)
    }
    const enter = () => set('pointer', true)
    const leave = () => set('pointer', false)
    const focusIn = () => set('focus', true)
    const focusOut = (e: FocusEvent) => {
      if (!el.contains(e.relatedTarget as Node | null)) set('focus', false)
    }
    el.addEventListener('pointerenter', enter)
    el.addEventListener('pointerleave', leave)
    el.addEventListener('focusin', focusIn)
    el.addEventListener('focusout', focusOut)
    return () => {
      el.removeEventListener('pointerenter', enter)
      el.removeEventListener('pointerleave', leave)
      el.removeEventListener('focusin', focusIn)
      el.removeEventListener('focusout', focusOut)
      if (here.pointer || here.focus) hover.current?.(false)
    }
  }, [folded])

  const check = mayResolve && (
    <Tooltip label={isResolved ? 'Reopen' : 'Resolve'}>
      <button
        ref={checkRef}
        type="button"
        aria-label={`${isResolved ? 'Reopen' : 'Resolve'} ${who}'s comment`}
        aria-busy={resolve.isPending}
        onClick={() => {
          if (resolve.isPending) return
          refocus.current = document.activeElement === checkRef.current
          resolve.mutate({ id: c.id, resolved: !isResolved })
        }}
        className={cn(iconButton, 'hover:text-success', folded && rowHidden)}
      >
        {isResolved ? <RotateCcw aria-hidden="true" /> : <Check aria-hidden="true" />}
      </button>
    </Tooltip>
  )

  // A top-level comment's number on the drop, the one people, pins, the CLI and agents use (#4); a
  // reply has none. A pinned one is teal with the filled pin after it, as big as the avatar, and the
  // two are one link to the pin on the page; muted once resolved.
  const count = c.anchor?.additional?.length ? `${c.anchor.additional.length + 1} spots` : null
  const spots = count && <span className="shrink-0 font-sans font-medium">{count}</span>
  const number = () => {
    if (c.number === null) return null
    const plain = 'inline-flex h-5 shrink-0 items-center gap-1 font-mono text-xs leading-none'
    if (!pin) return <span className={cn(plain, 'font-medium text-faint')}>#{c.number}</span>
    const tone = isResolved ? 'text-text-muted' : 'text-accent-text'
    const glyph = <PinGlyph filled mark="none" className="size-4 shrink-0" />
    return pin.onShow ? (
      <Tooltip label={`Show${count ? ' ' + count : ''} on the page`}>
        <button
          type="button"
          aria-label={`Show #${c.number} on the page${count ? ', ' + count : ''}`}
          onClick={pin.onShow}
          className={cn(plain, tone, '-ml-[3px] rounded-sm px-[3px] font-semibold transition-colors duration-[120ms] hover:bg-accent-soft focus-ring')}
        >
          #{c.number}
          {glyph}
          {spots}
        </button>
      </Tooltip>
    ) : (
      <span className={cn(plain, tone, 'font-semibold')}>
        #{c.number}
        <span role="img" aria-label={isResolved ? 'Pinned, resolved' : 'Pinned'} className="inline-flex">
          {glyph}
        </span>
        {spots}
      </span>
    )
  }
  const toggle = (x: Comment, emoji: ReactionName, on: boolean) => {
    setPop(on ? { id: x.id, emoji } : null)
    // Taking back the last of a reaction removes its pill, which may hold the focus: React takes it.
    const last = x.reactions.find((r) => r.emoji === emoji)
    if (!on && last?.mine && last.count === 1) li.current?.querySelector<HTMLElement>(`[data-react-for="${x.id}"]`)?.focus()
    // A refusal is put back and said in a toast by useReact itself, for every request, not only the last.
    react.mutate({ commentId: x.id, emoji, on })
  }
  const reactions = (x: Comment) =>
    x.reactions.length > 0 && (
      <div className="mt-2">
        <Reactions reactions={x.reactions} meId={me.id} pop={pop?.id === x.id ? pop.emoji : null} onPopEnd={() => setPop(null)} onToggle={(emoji, on) => toggle(x, emoji, on)} />
      </div>
    )
  const reactControl = (x: Comment, kind: 'comment' | 'reply') => (
    <ReactControl
      id={x.id}
      label={`Add a reaction to ${nameOf(x.author)}'s ${kind}`}
      mine={x.reactions.filter((r) => r.mine).map((r) => r.emoji)}
      open={picking === x.id}
      onOpen={(open) => setPicking(open ? x.id : null)}
      onPick={(emoji) => toggle(x, emoji, !x.reactions.some((r) => r.emoji === emoji && r.mine))}
    />
  )
  const replyButton = (x: Comment, ref?: typeof replyRef) => (
    <Tooltip label="Reply">
      <button ref={ref} type="button" aria-label={`Reply to ${nameOf(x.author)}`} aria-expanded={x === c ? replyBox != null : undefined} onClick={onReply} className={iconButton}>
        <Reply aria-hidden="true" />
      </button>
    </Tooltip>
  )
  const editButton = (x: Comment, kind: 'comment' | 'reply') =>
    x.author.id === me.id && (
      <Tooltip label="Edit">
        <button type="button" data-edit-for={x.id} aria-label={`Edit your ${kind}`} onClick={() => setEditing(x.id)} className={iconButton}>
          <Pencil aria-hidden="true" />
        </button>
      </Tooltip>
    )
  const editBox = (x: Comment) => (
    <CommentEditBox
      slug={drop.slug}
      comment={x}
      onClose={() => {
        editReturn.current = x.id
        setEditing(null)
      }}
    />
  )
  const deleteButton = (x: Comment) =>
    mayDelete(x) && (
      <Tooltip label="Delete">
        <button type="button" aria-label={`Delete comment by ${x.author.email}`} disabled={del.isPending} onClick={() => del.mutate(x.id)} className={cn(iconButton, 'hover:bg-danger-soft hover:text-danger')}>
          <Trash2 aria-hidden="true" />
        </button>
      </Tooltip>
    )
  const errors = (resolve.isError || del.isError) && <p role="alert" className="mt-1 text-label text-danger">{detailOf(resolve.error ?? del.error)}</p>

  if (folded) {
    return (
      <li
        ref={li}
        data-comment-id={c.id}
        data-highlight={highlight || ringed !== undefined}
        className="group/cm rounded-md px-2 py-3 text-xs text-text-muted transition-colors duration-200 hover:bg-hover data-[highlight=true]:bg-accent-soft [li+&]:shadow-[0_-1px_0_var(--line)] data-[highlight=true]:shadow-none"
      >
        {/* One row: the line that opens it, its number first so the thread's numbers stand in one
            column, then the resolved mark, ending in Reopen, the same element as the open card's
            Resolve, so the focus can follow it. */}
        <div className="flex items-center gap-2">
          {/* The visible words are the accessible name, with what a click does said first for screen
              readers, so a voice user can say what they see. */}
          <button type="button" onClick={() => setOpened(true)} className="flex min-w-0 flex-1 items-center gap-2 rounded-sm text-left focus-ring">
            <span className="sr-only">Open resolved comment:</span>{' '}
            {c.number !== null && (
              <span className="inline-flex shrink-0 items-center gap-1 font-mono text-xs font-medium text-faint">
                #{c.number}
                {/* Decorative here: the open card names its pin. */}
                {pin && <PinGlyph filled mark="none" className="size-3.5 shrink-0" />}
                {spots}
              </span>
            )}{' '}
            <CircleCheck aria-hidden="true" className="size-3.5 shrink-0 text-success" />
            <span className="min-w-0 flex-1 truncate">
              <span>Resolved by {c.resolved && shortName(c.resolved.by)}</span> · <span className="text-text">{c.body}</span>
            </span>
          </button>
          <span aria-hidden="true" className="shrink-0 tabular-nums">
            {agoCompact(new Date(c.createdAt))}
          </span>
          {check}
        </div>
        {errors}
      </li>
    )
  }

  return (
    <li
      ref={li}
      data-comment-id={c.id}
      data-highlight={highlight || ringed !== undefined}
      className="group/cm relative rounded-md px-2 py-3.5 text-label transition-colors duration-200 data-[highlight=true]:bg-accent-soft [li+&]:shadow-[0_-1px_0_var(--line)] data-[highlight=true]:shadow-none"
    >
      <div className="group/main">
        <div className={cn('flex min-w-0 items-center gap-[7px]', count && 'flex-wrap')}>
          {number()}
          <Byline comment={c} me={me} />
          {/* The pill and the bar share the row's right end: the bar floats over the pill while it shows. */}
          <div className={cn('relative ml-auto flex shrink-0 items-center gap-1 self-stretch', count && '[@media(hover:none)]:max-w-full [@media(hover:none)]:flex-wrap')}>
            {c.changeRequest && (
              <Badge tone={isResolved ? 'success' : 'warning'} className={cn('h-5', editing !== c.id && pillHides)}>
                {isResolved ? 'Resolved' : 'Change request'}
                {isResolved && c.resolved && <span className="sr-only"> by {nameOf(c.resolved.by)}</span>}
              </Badge>
            )}
            {editing !== c.id && (
              <div role="toolbar" aria-label="Comment actions" data-actions className={cn(bar, mainShows)}>
                {reactControl(c, 'comment')}
                {replyButton(c, replyRef)}
                {editButton(c, 'comment')}
                {deleteButton(c)}
                {isResolved && (
                  <Tooltip label="Fold">
                    <button type="button" aria-label={`Fold ${who}'s resolved comment`} onClick={() => setOpened(false)} className={iconButton}>
                      <ChevronsDownUp aria-hidden="true" />
                    </button>
                  </Tooltip>
                )}
                {check}
              </div>
            )}
          </div>
        </div>
        {editing === c.id ? editBox(c) : <p className="mt-1.5 whitespace-pre-wrap [overflow-wrap:anywhere]"><CommentText comment={c} /></p>}
        {pin?.gone && (
          <p className="mt-1.5 flex items-center gap-1.5 text-xs text-text-muted">
            {/* The app's own pin, outlined and faint: the comment was pinned, but its spot is gone. */}
            <PinGlyph mark="none" className="size-3.5 shrink-0 text-faint" />
            {c.anchor?.additional?.length ? 'Its spots are no longer on the page.' : 'Its spot is no longer on the page.'}
          </p>
        )}
        {reactions(c)}
      </div>
      {c.replies.length > 0 && (
        <ul aria-label="Replies" className="mt-3 ml-0.5 space-y-3.5 py-0.5 pl-3 shadow-[inset_2px_0_0_var(--line-strong)]">
          {c.replies.map((r) => (
            <li key={r.id} className="group/rp">
              <div className="flex min-w-0 items-center gap-[7px]">
                <Byline comment={r} me={me} />
                <div className="relative ml-auto flex shrink-0 items-center self-stretch">
                  {editing !== r.id && (
                    <div role="toolbar" aria-label="Reply actions" data-actions className={cn(bar, replyShows)}>
                      {reactControl(r, 'reply')}
                      {replyButton(r)}
                      {editButton(r, 'reply')}
                      {deleteButton(r)}
                    </div>
                  )}
                </div>
              </div>
              {editing === r.id ? editBox(r) : <p className="mt-1.5 whitespace-pre-wrap [overflow-wrap:anywhere]"><CommentText comment={r} /></p>}
              {reactions(r)}
            </li>
          ))}
        </ul>
      )}
      {replyBox}
      {errors}
    </li>
  )
}
