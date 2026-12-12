import { ArrowUp, X } from 'lucide-react'
import { useId, useLayoutEffect, useRef, type FormEvent, type ReactNode } from 'react'
import type { Anchor } from '../../api/types'
import { detailOf } from '../../api/client'
import ChangeRequestToggle from '../drop/ChangeRequestToggle'
import SpotButton from '../drop/SpotButton'
import MissingSpotNotice, { type MissingSpot } from '../drop/MissingSpotNotice'
import { useCommentFields } from '../drop/CommentFields'
import type { CommentDraft } from '../drop/useCommentDraft'
import Button from '../ui/Button'
import Tooltip from '../ui/Tooltip'

/**
 * PinBox is the comment box beside a spot picked on the page. It writes the same draft as the
 * panel's box, so what is typed in one is in the other: the text with its @ list, and the change
 * request toggle. The spot button returns to the page to adjust the selection. Send and Cancel are icon
 * buttons, the arrow the panel's box posts with and a cross.
 *
 * Send posts the draft with the spot; when the post lands the draft is cleared and onPosted hears
 * which spot it was. A post that fails leaves the box, the text and the reason. Cancel drops the spot
 * and keeps the text; so does Esc, which whoever holds the box handles, after the @ list has had it.
 * While settling (the box has just jumped to another place) Send takes no press, so one aimed at
 * where it was does not post.
 *
 * It is a dialog without a focus trap: it takes the focus when it opens, and gives it back to where
 * it was when it goes.
 */
export default function PinBox({ slug, draft, spot, missing, settling, onCancel, onPosted, onEditSpots }: {
  slug: string
  draft: CommentDraft
  spot: { anchor: Anchor; label: string }
  missing?: MissingSpot
  settling: boolean
  /** Cancel and Esc: drop the spot and keep the text. */
  onCancel: () => void
  /** The post landed, with the spot it carried. */
  onPosted: (anchor: Anchor) => void
  onEditSpots?: () => void
}): ReactNode {
  const id = useId()
  const box = useRef<HTMLTextAreaElement>(null)
  const { add, mentions, max, tooLong, canSend, send } = useCommentFields(slug, draft, box)

  const root = useRef<HTMLDivElement>(null)
  // In the layout phase, so the focus is handed back before the box leaves the page and before
  // anything around it decides where a lost focus should go.
  useLayoutEffect(() => {
    const el = root.current
    const before = document.activeElement as HTMLElement | null
    box.current?.focus({ preventScroll: true })
    return () => {
      // Only if the focus was still here: one that has gone elsewhere stays where it went.
      const at = document.activeElement
      if ((!at || at === document.body || el?.contains(at)) && before?.isConnected) before.focus({ preventScroll: true })
    }
  }, [])

  function submit(e: FormEvent) {
    e.preventDefault()
    if (settling || missing) return
    send(spot.anchor, (anchor) => anchor && onPosted(anchor))
  }

  return (
    <div
      ref={root}
      role="dialog"
      aria-label="Comment on the page"
      data-pin-box=""
      className="w-80 max-w-[calc(100vw-32px)] rounded-card bg-raised text-label text-text shadow-e3"
    >
      <form onSubmit={submit}>
        <div className="relative">
          <textarea
            id={`${id}-body`}
            aria-label="Your comment"
            placeholder={`Comment on ${spot.label}`}
            ref={box}
            value={draft.body}
            onChange={(e) => draft.setBody(e.target.value)}
            {...mentions.textareaProps}
            onKeyDown={(e) => {
              // The @ list takes its keys first, Esc included. Esc with no list up is the box's: the
              // spot goes and the text stays, unless whoever holds the box has already taken it.
              if (mentions.onKeyDown(e) || e.key !== 'Escape' || e.defaultPrevented) return
              e.preventDefault()
              e.stopPropagation()
              onCancel()
            }}
            // While the @ list is up, Esc closes it and leaves the box open.
            data-escape-stays={mentions.open || undefined}
            rows={3}
            className="block h-[72px] w-full min-w-0 resize-none bg-transparent px-3 py-2.5 text-label leading-5 text-text outline-none placeholder:text-faint"
          />
          {mentions.list}
        </div>
        {missing && <div className="px-1.5 pb-1.5"><MissingSpotNotice spot={missing} disabled={draft.sending} /></div>}
        <div className="flex items-center gap-1.5 px-1.5 pt-1.5 pb-1.5 shadow-[inset_0_1px_0_var(--line)]">
          <ChangeRequestToggle pressed={draft.changeRequest} onToggle={() => draft.setChangeRequest(!draft.changeRequest)} />
          {onEditSpots && <SpotButton count={1 + (spot.anchor.additional?.length ?? 0)} onEdit={onEditSpots} disabled={draft.sending} showCount />}
          <span className="flex-1" />
          <Tooltip label="Cancel">
            <Button type="button" variant="ghost" size="icon-sm" aria-label="Cancel" onClick={onCancel}>
              <X aria-hidden="true" />
            </Button>
          </Tooltip>
          <Tooltip label="Send">
            <Button type="submit" size="icon-sm" aria-label="Send" disabled={!canSend || !!missing} aria-disabled={settling || undefined} className="rounded-full shadow-none [&_svg]:size-[15px]">
              <ArrowUp aria-hidden="true" />
            </Button>
          </Tooltip>
        </div>
        {tooLong && <p role="alert" className="px-3 pb-2 text-label text-danger">Too long, at most {max} bytes</p>}
        {add.isError && <p role="alert" className="px-3 pb-2 text-label text-danger">{detailOf(add.error)}</p>}
      </form>
    </div>
  )
}
