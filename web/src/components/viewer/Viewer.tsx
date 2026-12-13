import * as RD from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { ApiError, detailOf } from '../../api/client'
import { useDrop, useDropVersions } from '../../api/queries'
import type { Instance, User, Version } from '../../api/types'
import { useKey } from '../../hooks/useKey'
import { useStored } from '../../hooks/useStored'
import { useToast } from '../../hooks/useToast'
import { hostOf } from '../../lib/drops'
import { canEdit } from '../../lib/roles'
import { PAGES, type PageKey } from '../shell/pages'
import NotFound from '../NotFound'
import Button from '../ui/Button'
import { cn } from '../ui/cn'
import ToastEcho from '../ui/ToastEcho'
import Tooltip from '../ui/Tooltip'
import Panel from './Panel'
import { tabOf, type Tab } from './tabs'
import Stage, { type Width } from './Stage'
import { framable, stageUrl } from './stageAddress'
import { useCommentMode } from './useCommentMode'
import { useThread } from '../drop/useThread'
import { useCommentDraft } from '../drop/useCommentDraft'
import PinBox from './PinBox'
import PinCard from './PinCard'
import { usePinCard, type PinCardApi } from './usePinCard'
import PinLayer from './PinLayer'
import ViewerHeader from './ViewerHeader'
import type { OpenWhere } from '../drops/state'

/** whereOf reads the door out of the address: #comments, #settings, #versions, #keep, #access, #name, #delete, and #data or #query-<name>. */
function whereOf(hash: string): OpenWhere {
  const h = hash.replace(/^#/, '')
  if (commentOf(hash)) return 'comments'
  if (h === 'data' || h.startsWith('query-')) return 'data'
  return h === 'comments' || h === 'settings' || h === 'versions' || h === 'keep' || h === 'access' || h === 'name' || h === 'delete' ? h : 'overview'
}

/** commentOf is the comment a notification opened, from #comment-<id> (design 2026-10-24 section 3.5). */
function commentOf(hash: string): string | undefined {
  const m = /^#comment-(.+)$/.exec(hash)
  if (!m) return undefined
  // A hand-typed or mangled link must not throw during render and blank the page.
  try {
    return decodeURIComponent(m[1])
  } catch {
    return undefined
  }
}

/**
 * Viewer is the window that opens when someone clicks a drop card (design/components/drop-viewer.md):
 * the website in a frame, large, with a panel beside it for Comments, Versions and, on drops the
 * reader can edit, Settings. The grid stays behind it, and the website stays one click away. It is a modal
 * dialog labelled by the address, at its own address, so it can be shared and the back button
 * closes it. The arrow keys move through the order of the page behind.
 *
 * Comment mode and pins (design 2026-10-24 sections 3.2 to 3.4) live in useCommentMode; the viewer
 * places what it returns and gives Esc to it before the dialog: picking stops first, then an attached
 * spot is dropped, then an open card at a pin closes, and only then the viewer closes.
 */
export default function Viewer({ slug, order, page, me, instance }: { slug: string; order: string[]; page: PageKey; me: User; instance: Instance }) {
  const navigate = useNavigate()
  const location = useLocation()
  const toast = useToast()
  const drop = useDrop(slug)
  const versions = useDropVersions(slug)
  const [width, setWidth] = useState<Width>('desktop')
  const [panel, setPanel] = useStored<boolean>('od.viewer.panel', true)
  // panelLeaving keeps the panel mounted while it slides out; panelEntered is a frame behind panel on
  // the way in, so the width starts at 0 and the slide shows.
  const [panelWas, setPanelWas] = useState(panel)
  const [panelLeaving, setPanelLeaving] = useState(false)
  const [panelEntered, setPanelEntered] = useState(panel)
  if (panelWas !== panel) {
    setPanelWas(panel)
    if (panel) setPanelEntered(false)
    else setPanelLeaving(true)
  }
  useEffect(() => {
    if (!panel) {
      // Without a transition (reduced motion), no transitionend comes: the panel leaves after the slide's time.
      const t = setTimeout(() => setPanelLeaving(false), 360)
      return () => clearTimeout(t)
    }
    if (panelEntered) return
    const f = requestAnimationFrame(() => setPanelEntered(true))
    return () => cancelAnimationFrame(f)
  }, [panel, panelEntered])
  const panelOpen = panel && panelEntered
  const [preview, setPreview] = useState<Version | null>(null)
  const [reload, setReload] = useState(0)
  const content = useRef<HTMLDivElement>(null)
  const frame = useRef<HTMLIFrameElement>(null)
  const where = whereOf(location.hash)
  const comment = commentOf(location.hash)
  const [tab, setTab] = useState<Tab>(tabOf(where))
  // A door moves the tab every time it is used, also to the hash already in the address: each go()
  // is a new location, told apart by its key. A hash typed into the address on the same page keeps
  // the key, so a new hash moves the tab too. The reader's own tab clicks do not navigate.
  const at = `${location.key}${location.hash}`
  const [seen, setSeen] = useState(at)
  if (seen !== at) {
    setSeen(at)
    setTab(tabOf(where))
  }
  // Another drop through the arrows starts on the live version.
  const [slugSeen, setSlugSeen] = useState(slug)
  if (slugSeen !== slug) {
    setSlugSeen(slug)
    setPreview(null)
  }

  const close = useCallback(() => void navigate(PAGES[page].path), [navigate, page])
  const go = useCallback(
    (w: OpenWhere) => {
      void navigate(`/drops/${encodeURIComponent(slug)}${w === 'overview' ? '' : `#${w}`}`, { state: { page }, replace: true })
    },
    [navigate, slug, page],
  )
  const step = useCallback(
    (dir: 1 | -1) => {
      const i = order.indexOf(slug)
      if (i < 0) return
      const next = order[i + dir]
      if (next) void navigate(`/drops/${encodeURIComponent(next)}`, { state: { page }, replace: true })
    },
    [order, slug, navigate, page],
  )
  // Opens the panel at a comment and highlights it, the way a notification does: for a pin tapped
  // under 760px, and for Show in comments on a pin's card.
  const openComment = useCallback(
    (id: string) => {
      setPanel(true)
      void navigate(`/drops/${encodeURIComponent(slug)}#comment-${encodeURIComponent(id)}`, { state: { page }, replace: true })
    },
    [setPanel, navigate, slug, page],
  )
  // Opens the panel on Comments, so its comment box is there to write in: under 760px after a pick,
  // and when a spot went with its page and left words behind.
  const openPanel = useCallback(() => {
    setPanel(true)
    setTab('comments')
  }, [setPanel, setTab])
  // The comment being written is held here: the panel's box and the box at a spot are one draft.
  const draft = useCommentDraft(slug)
  // Wide, a pick opens a box beside the spot and leaves the panel as it is; under 760px the panel is
  // a sheet and its box is the one to write in.
  const onAttach = useCallback((wide: boolean) => void (wide || openPanel()), [openPanel])
  // A spot that went with its page leaves its text in the draft; the panel opens so it is seen kept.
  const hasText = draft.body.trim() !== ''
  const onSpotLost = useCallback(() => void (hasText && openPanel()), [hasText, openPanel])
  // A pin clicked on the page. Wide, its card is held open beside it, and the comment is ringed in the
  // thread when the panel shows it: the panel is not opened, and the focus stays where it is. Under
  // 760px there is no card, and the comment opens in the sheet.
  const [ring, setRing] = useState<{ id: string; key: number } | null>(null)
  const ringable = panel && tab === 'comments'
  const onPinClicked = useCallback(
    (id: string, _key: boolean, wide: boolean) => {
      if (!wide) openComment(id)
      else if (ringable) setRing((r) => ({ id, key: (r?.key ?? 0) + 1 }))
    },
    [openComment, ringable],
  )
  // Esc pressed in the page closes the pin's card first, and hands the focus back to the pin.
  const cardApi = useRef<PinCardApi | null>(null)
  const closeFromFrame = useCallback(() => {
    const c = cardApi.current
    if (c?.id) c.close({ refocus: true })
    else close()
  }, [close])
  const comments = useCommentMode({ frame, drop: drop.data, slug, preview, sending: draft.sending, onClose: closeFromFrame, onPinClicked, onAttach, onSpotLost })
  // Following a link adds a history entry so Back returns to the drop that linked here.
  const { onOpenDrop } = comments
  useEffect(() => {
    onOpenDrop((next) => {
      if (next !== slug) void navigate(`/drops/${encodeURIComponent(next)}`, { state: { page } })
    })
    return () => onOpenDrop(null)
  }, [onOpenDrop, navigate, page, slug])
  // The thread and its pins are held here, above the panel, so pins stay on the page while it is closed.
  const thread = useThread(slug, comments.pins)
  // The card beside a pin: none while a spot is being picked or written at, in a preview, or under 760px.
  const replies = draft.replies
  const hasReply = useCallback((id: string) => (replies[id] ?? '').trim() !== '', [replies])
  const card = usePinCard({
    enabled: comments.canPin && comments.wide && !comments.picking && !comments.spot,
    hovered: comments.hovered,
    hasText: hasReply,
    onPage: thread.onPage,
    onClicked: comments.onCardClicked,
    onPress: comments.onPress,
    refocus: comments.refocus,
  })
  useLayoutEffect(() => {
    cardApi.current = card
  })
  const { setCard, page: framePage } = comments
  const cardId = card.id
  const closeCard = card.close
  useEffect(() => setCard(cardId), [cardId, setCard])
  // Another page of the drop closes the card; a reply being typed stays in the draft.
  useEffect(() => closeCard(), [framePage, closeCard])
  const cardComment = cardId ? thread.byId(cardId) : undefined
  // The comment pointed at in the thread makes its pin stand out, when that pin is on the page now.
  // Several can be pointed at at once, one by the pointer and one by the focus: the latest shows,
  // and when it is left the one before it shows again.
  const [pointing, setPointing] = useState<string[]>([])
  const onCommentHover = useCallback((id: string, on: boolean) => setPointing((was) => [...was.filter((p) => p !== id), ...(on ? [id] : [])]), [])
  const pointed = pointing.length ? pointing[pointing.length - 1] : null
  const { highlight, canPin } = comments
  const pointedPin = canPin && pointed !== null && thread.onPage(pointed) ? pointed : null
  useEffect(() => {
    if (canPin) highlight(pointedPin)
  }, [canPin, pointedPin, highlight])
  const cardTracked = cardId && comments.tracked?.id === cardId ? comments.tracked : null
  const cardText = cardId ? hasReply(cardId) : false
  // Its pin scrolled out of view: the card goes, unless a reply is being written in it, which holds
  // it at the frame's edge.
  const cardOut = cardTracked !== null && cardTracked.rect !== null && !cardTracked.inView
  useEffect(() => {
    if (cardOut && !cardText) closeCard()
  }, [cardOut, cardText, closeCard])


  const opts = { within: content }
  useKey('ArrowRight', () => step(1), opts)
  useKey('ArrowLeft', () => step(-1), opts)
  useKey('c', () => go('comments'), opts)
  useKey('s', () => go('settings'), opts)
  useKey('v', () => go('versions'), opts)
  useKey('o', () => drop.data && window.open(drop.data.url, '_blank', 'noopener'), opts)
  useKey('p', () => setPanel(!panel), opts)
  useKey('m', comments.toggle, opts)

  // Loaded, not the drop itself: a refetch of the drop (a like, a saved setting) is not a door, and
  // the focus stays where the reader put it.
  const loaded = drop.data !== undefined
  // Focus follows the door: the comment box, the name field, or the versions, once the panel has
  // rendered them. The target is looked for over a few frames: a tab's content mounts one render
  // after the tab changes, and a door opened from a control the switch unmounts (Add one, under the
  // name) leaves the dialog's focus scope refocusing its container first.
  useEffect(() => {
    if (!loaded) return
    const find = () => {
      const root = content.current
      if (!root) return null
      if (where === 'comments') return root.querySelector<HTMLElement>('[data-comment-box]')
      if (where === 'name') return root.querySelector<HTMLElement>('[data-section="name"] input')
      // Delete… from a drop's menu arrives with the confirmation open, at the field for the name.
      if (where === 'delete') return root.querySelector<HTMLElement>('[data-section="delete"] input')
      if (where === 'versions' || where === 'keep' || where === 'access') return root.querySelector<HTMLElement>(`[data-section="${where}"]`)
      // A query a notification opened is ringed by the Data section once its list has loaded.
      if (where === 'data') return root.querySelector<HTMLElement>('[data-section="data"] [data-ringed]') ?? root.querySelector<HTMLElement>('[data-section="data"]')
      return null
    }
    // A comment a notification opened is focused by its own card when the thread has loaded.
    if (where === 'overview' || where === 'settings' || comment) return
    let tries = 0
    let t = 0
    const tick = () => {
      const target = find()
      if (target) {
        // The section comes to the top, so a field arrives with its heading above it; focusing
        // without scrolling keeps the browser from moving it again to show the field alone.
        const section = target.closest<HTMLElement>('[data-section]') ?? target
        target.focus({ preventScroll: true })
        section.scrollIntoView?.({ block: 'start' })
      } else if (tries++ < 10) {
        t = window.setTimeout(tick, 16)
      }
    }
    t = window.setTimeout(tick, 0)
    return () => clearTimeout(t)
  }, [where, comment, loaded, tab, location.key])

  async function copy(url: string) {
    try {
      await navigator.clipboard.writeText(url)
      toast.show('Address copied')
    } catch {
      toast.show('Copy did not work')
    }
  }

  const host = drop.data ? hostOf(drop.data) : slug
  // The server answers 404 both for a drop that does not exist and for one the reader may not see,
  // by design, and the window says the same for both (design/components/not-found.md).
  const missing = drop.isError && drop.error instanceof ApiError && drop.error.status === 404
  const edit = drop.data ? canEdit(drop.data, me) : false
  const items = useMemo(() => versions.data?.items ?? [], [versions.data])

  return (
    <RD.Root
      open
      onOpenChange={(o) => {
        if (!o) close()
      }}
    >
      <RD.Portal>
        <RD.Overlay className="fixed inset-0 z-40 bg-scrim data-[state=open]:animate-in data-[state=open]:fade-in motion-reduce:animate-none" />
        <RD.Content
          aria-modal="true"
          ref={content}
          // A missing drop's window is named by its heading, Drop not found, which is the dialog's title.
          aria-label={missing ? undefined : host}
          {...(missing ? { 'aria-describedby': undefined } : {})}
          onPointerDownOutside={(e) => {
            if ((e.target as HTMLElement | null)?.closest('[data-toast-region]')) e.preventDefault()
          }}
          onEscapeKeyDown={(e) => {
            // A control that handles Escape itself (the reply box) keeps it; the modal stays.
            if ((e.target as HTMLElement | null)?.closest?.('[data-escape-stays]')) e.preventDefault()
            else if (comments.escape()) e.preventDefault()
            else if (card.id) {
              // The card at a pin closes before the viewer. Its pin takes the focus back only from
              // the card: from anywhere else the focus stays, and is not moved into the website.
              e.preventDefault()
              card.close({ refocus: (e.target as HTMLElement | null)?.closest?.('[data-pin-card]') != null })
            }
          }}
          // Closing gives the focus back to the card or row that opened the viewer, which is still on
          // the page behind it; the arrows may have moved to another drop, so it is found by address
          // (data-host, since a named drop's link is labelled by its name). Only for someone moving by
          // keyboard: after a mouse or touch (lib/inputModality.ts) a focused card wears its hover look,
          // lifted with its actions showing, and reads as still chosen, so the focus is let go.
          onCloseAutoFocus={(e) => {
            if (document.documentElement.dataset.input === 'pointer') {
              e.preventDefault()
              return
            }
            const back = document.querySelector<HTMLElement>(`.card-link[data-host="${host}"], .row-link[data-host="${host}"]`)
            if (back) {
              e.preventDefault()
              back.focus()
            }
          }}
          className={cn(
            'fixed z-40 flex flex-col bg-card text-card-foreground shadow-lg outline-none',
            // With no website to show, a missing drop's window is sized to its content, 560px wide,
            // and full screen on phones like the viewer.
            missing
              ? 'inset-0 overflow-y-auto min-[760px]:top-8 min-[760px]:bottom-auto min-[760px]:mx-auto min-[760px]:max-h-[calc(100svh-4rem)] min-[760px]:w-[560px] min-[760px]:rounded-lg'
              : 'inset-0 overflow-clip min-[760px]:inset-x-12 min-[760px]:inset-y-8 min-[760px]:mx-auto min-[760px]:max-w-[1480px] min-[760px]:rounded-lg',
            'data-[state=open]:animate-in data-[state=open]:fade-in data-[state=open]:slide-in-from-bottom-2 data-[state=open]:duration-[320ms] data-[state=open]:ease-v2 motion-reduce:animate-none',
          )}
        >
          {!missing && (
            <>
              <RD.Title className="sr-only">{host}</RD.Title>
              <RD.Description className="sr-only">The website and its details.</RD.Description>
            </>
          )}
          <ToastEcho />
          {drop.isPending && (
            <p role="status" className="p-6 text-muted-foreground">
              Loading
            </p>
          )}
          {missing && (
            <>
              {/* Close first, as on every overlay, then the address that was asked for. */}
              <header className="flex h-14 shrink-0 items-center gap-2 border-b px-3">
                <Tooltip label="Close" side="bottom">
                  <Button variant="ghost" size="icon" aria-label="Close" onClick={close}>
                    <X aria-hidden="true" />
                  </Button>
                </Tooltip>
                <p className="min-w-0 truncate font-mono text-label leading-5">
                  {slug}
                  <span className="text-muted-foreground">.{instance.baseDomain}</span>
                </p>
              </header>
              <div className="px-6">
                <NotFound what="drop" slug={slug} backTo={PAGES[page].title} onBack={close} wrapTitle={(h) => <RD.Title asChild>{h}</RD.Title>} />
              </div>
            </>
          )}
          {drop.isError && !missing && (
            <div className="space-y-4 p-6">
              {/* A real failure, unlike a missing drop, so it stays in --danger. */}
              <p role="alert" className="text-danger">
                This drop could not be loaded. {detailOf(drop.error)}
              </p>
              <Button variant="outline" onClick={close}>
                Back to {PAGES[page].title}
              </Button>
            </div>
          )}
          {drop.data && (
            <>
              <ViewerHeader
                drop={drop.data}
                me={me}
                url={stageUrl(drop.data, preview, comments.frameAt)}
                edit={edit}
                canReload={framable(drop.data, preview)}
                onReload={() => setReload((n) => n + 1)}
                onCopy={(url) => void copy(url)}
                panel={panel}
                onPanel={() => setPanel(!panel)}
                onClose={close}
                onGo={go}
              />
              <div className="flex min-h-0 flex-1 flex-col min-[760px]:flex-row">
                <Stage
                  drop={drop.data}
                  width={width}
                  onWidth={setWidth}
                  preview={preview}
                  onBackToLive={() => setPreview(null)}
                  reload={reload}
                  frameRef={frame}
                  layer={
                    comments.spot && comments.wide ? (
                      // The box stays with text in it when its spot scrolls out of view, held at the frame's edge.
                      <PinLayer frame={frame} tracked={comments.tracked?.id === 'draft' ? comments.tracked : null} holdOutOfView>
                        {({ settling }) => <PinBox slug={slug} draft={draft} spot={comments.spot!} missing={comments.missing} settling={settling} onCancel={comments.clearSpot} onPosted={comments.posted} onEditSpots={comments.editSpots} />}
                      </PinLayer>
                    ) : cardComment ? (
                      <PinLayer frame={frame} tracked={cardTracked} holdOutOfView={cardText} reach={card.cardProps}>
                        {({ settling }) => (
                          <PinCard
                            key={cardComment.id}
                            comment={cardComment}
                            drop={drop.data!}
                            me={me}
                            draft={draft}
                            focusReply={card.focusReply}
                            settling={settling}
                            rootProps={card.cardProps}
                            onClose={card.close}
                            onShow={() => {
                              card.close()
                              openComment(cardComment.id)
                            }}
                          />
                        )}
                      </PinLayer>
                    ) : undefined
                  }
                  onFrameLoad={comments.onFrameLoad}
                  pin={{ picking: comments.picking, canPin: comments.canPin, why: comments.why, onToggle: comments.toggle, groups: !!comments.editSpots, group: comments.group }}
                  at={comments.frameAt}
                  dataOn={instance.platform?.connectors?.enabled === true && !preview}
                  onDataChanged={() => setReload((n) => n + 1)}
                />
                {/* The panel slides: its width moves between 0 and its own, 320ms on the v2 easing, as the
                    stage's device widths do, and it stays mounted until the slide out is over. On phones it
                    is a sheet under the website and simply shows or hides. */}
                {(panel || panelLeaving) && (
                  <div
                    onTransitionEnd={(e) => {
                      if (e.target === e.currentTarget && !panel) setPanelLeaving(false)
                    }}
                    className={cn(
                      'flex shrink-0 overflow-hidden transition-[width] duration-[320ms] ease-v2 motion-reduce:transition-none',
                      comments.boxPin?.grouping ? 'max-[759px]:hidden' : 'max-[759px]:contents',
                      panelOpen ? 'min-[760px]:w-[320px] min-[900px]:w-[380px]' : 'min-[760px]:w-0',
                    )}
                  >
                    <Panel
                      drop={drop.data}
                      me={me}
                      instance={instance}
                      versions={items}
                      edit={edit}
                      tab={tab}
                      onTab={setTab}
                      where={where}
                      comment={comment}
                      commentKey={location.key}
                      onGo={go}
                      preview={preview}
                      onPreview={setPreview}
                      boxPin={comments.boxPin}
                      thread={thread}
                      ring={ring && card.id === ring.id ? ring : undefined}
                      onHover={onCommentHover}
                      draft={draft}
                      onDeleted={close}
                      onRenamed={(next) => void navigate(`/drops/${encodeURIComponent(next)}#settings`, { state: { page }, replace: true })}
                    />
                  </div>
                )}
              </div>
            </>
          )}
        </RD.Content>
      </RD.Portal>
    </RD.Root>
  )
}
