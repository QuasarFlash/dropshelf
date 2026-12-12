import { act, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import CommentCard from './CommentCard'
import { renderApp } from '../../test/render'
import type { Comment, Drop, User } from '../../api/types'

// jsdom has no scrollIntoView; the mocks tests put on the prototype are undone after each one.
const scrollIntoView = Element.prototype.scrollIntoView
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  Element.prototype.scrollIntoView = scrollIntoView
})

const arman: User = { id: 'A', email: 'arman@example.com', name: 'Arman', admin: false, bio: '', avatarUrl: null }
const kari: User = { id: 'K', email: 'kari@example.com', name: 'Kari', admin: false, bio: '', avatarUrl: null }
const vic: User = { id: 'V', email: 'vic@example.com', name: 'Vic', admin: false, bio: '', avatarUrl: null }
const drop = (role: Drop['role']): Drop => ({
  name: null, description: null, slug: 'sales', type: 'site', url: 'https://sales.drop.example.com',
  owner: { id: 'A', email: 'arman@example.com', name: 'Arman' }, visibility: 'public', role,
  social: { likes: 0, comments: 1, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 1 },
  retention: '7d', expiresAt: null, currentDeploy: null, waitingVersion: null, createdAt: '', updatedAt: '',
})
const open: Comment = {
  id: 'C1', author: { id: 'K', email: 'kari@example.com', name: 'Kari' }, body: 'Can March use the same blue as the other months?',
  createdAt: new Date().toISOString(), parentId: null, version: 5, resolved: null, via: null, anchor: null, number: 4, editedAt: null, reactions: [], changeRequest: true, mentions: [],
  replies: [{ id: 'R1', author: { id: 'A', email: 'arman@example.com', name: 'Arman' }, body: 'Fixed in v6.', createdAt: new Date().toISOString(), parentId: 'C1', replies: [], version: 6, resolved: null, via: 'Claude Code', anchor: null, number: null, editedAt: null, reactions: [], changeRequest: false, mentions: [] }],
}
const resolved: Comment = { ...open, resolved: { by: { id: 'A', email: 'arman@example.com', name: 'Arman' }, at: new Date().toISOString(), version: 6 } }

function server() {
  const calls: { url: string; method: string }[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    calls.push({ url, method: init?.method ?? 'GET' })
    return new Response(JSON.stringify(init?.method === 'DELETE' ? open : resolved))
  }))
  return calls
}

const noop = () => {}

test('a resolved group keeps its spot count when folded and when opened', async () => {
  server()
  const spot = { path: '/', tag: 'p', selector: '#a', text: '' }
  const anchor = { ...spot, additional: [{ ...spot, selector: '#b' }] }
  renderApp(<CommentCard comment={{ ...resolved, anchor }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} pin={{ number: 4, gone: false, onShow: noop }} />)
  expect(screen.getByText('2 spots')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: /Open resolved comment/ }))
  expect(screen.getByRole('button', { name: 'Show #4 on the page, 2 spots' })).toBeVisible()
})

test("a top-level comment shows its number beside the author, and a reply none", () => {
  server()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={kari} highlight={false} onReply={noop} />)
  expect(screen.getByText('#4')).toBeInTheDocument()
  expect(screen.queryAllByText(/^#\d+$/)).toHaveLength(1)
})

test('the author resolves their own comment with the check', async () => {
  const calls = server()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={kari} highlight={false} onReply={noop} />)
  await userEvent.click(screen.getByRole('button', { name: "Resolve Kari's comment" }))
  await vi.waitFor(() => expect(calls).toContainEqual({ url: '/api/v1/drops/sales/comments/C1/resolved', method: 'PUT' }))
})

test('a resolved comment folds to one line, opens on a click and folds again', async () => {
  server()
  renderApp(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  expect(screen.getByText('Resolved by Arman')).toBeInTheDocument()
  expect(screen.queryByText('Fixed in v6.')).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /^Open resolved comment: #[0-9]+ Resolved by Arman · Can March/ }))
  expect(screen.getByText('Fixed in v6.')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /^Fold / }))
  expect(screen.queryByText('Fixed in v6.')).not.toBeInTheDocument()
})

test('the owner reopens a resolved comment with the same check', async () => {
  const calls = server()
  renderApp(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  await userEvent.click(screen.getByRole('button', { name: "Reopen Kari's comment" }))
  await vi.waitFor(() => expect(calls).toContainEqual({ url: '/api/v1/drops/sales/comments/C1/resolved', method: 'DELETE' }))
})

test('a reader who may not resolve sees no check on an open comment and no Reopen on a resolved one', () => {
  server()
  const { unmount } = renderApp(<CommentCard comment={open} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  expect(screen.queryByRole('button', { name: /Resolve/ })).not.toBeInTheDocument()
  unmount()
  renderApp(<CommentCard comment={resolved} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  expect(screen.queryByRole('button', { name: /Reopen/ })).not.toBeInTheDocument()
  expect(screen.getByText('Resolved by Arman')).toBeInTheDocument()
})

test('a reply written through an agent says which one', () => {
  server()
  renderApp(<CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  expect(screen.getByText('via Claude Code')).toBeInTheDocument()
})

test('a highlighted comment is scrolled into view, ringed, and opened if it was folded', () => {
  server()
  const scroll = vi.fn()
  Element.prototype.scrollIntoView = scroll
  renderApp(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  expect(scroll).toHaveBeenCalled()
  expect(screen.getByText('Fixed in v6.')).toBeInTheDocument()
  expect(screen.getByText(open.body).closest('li')).toHaveAttribute('data-highlight', 'true')
})

test('a highlighted comment takes the focus on its check, or on Reply for a reader who may not resolve', () => {
  server()
  Element.prototype.scrollIntoView = vi.fn()
  const { unmount } = renderApp(<CommentCard comment={open} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  expect(screen.getByRole('button', { name: "Resolve Kari's comment" })).toHaveFocus()
  unmount()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={vic} highlight={true} onReply={noop} />)
  expect(screen.getByRole('button', { name: 'Reply to Kari' })).toHaveFocus()
})

test('a highlighted resolved comment can be folded', async () => {
  server()
  Element.prototype.scrollIntoView = vi.fn()
  renderApp(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  await userEvent.click(screen.getByRole('button', { name: /^Fold / }))
  expect(screen.queryByText('Fixed in v6.')).not.toBeInTheDocument()
})

// Resolving folds a comment however the reader arrived at it, from a notification included.
test('a comment opened from a notification folds when it is resolved', () => {
  server()
  Element.prototype.scrollIntoView = vi.fn()
  const { rerender } = renderApp(<CommentCard comment={open} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  expect(screen.getByText('Fixed in v6.')).toBeInTheDocument()
  rerender(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  expect(screen.getByRole('button', { name: /^Open resolved comment: #[0-9]+ Resolved by Arman · Can March/ })).toBeInTheDocument()
  expect(screen.queryByText('Fixed in v6.')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: "Reopen Kari's comment" })).toBeInTheDocument()
})

const anchor = { path: '/', selector: '#march', tag: 'p', text: 'March', box: { x: 0, y: 0, w: 1, h: 1 }, width: 900 }
const pinned: Comment = { ...open, anchor, number: 3 }

test('a pinned comment shows its number once, with a small pin after it that shows the pin on the page', async () => {
  server()
  const onShow = vi.fn()
  renderApp(<CommentCard comment={pinned} drop={drop(null)} me={kari} highlight={false} onReply={noop} pin={{ number: 3, gone: false, onShow }} />)
  const chip = screen.getByRole('button', { name: 'Show #3 on the page' })
  expect(chip).toHaveTextContent(/^#3$/)
  // No numbered badge beside it: the number is said once.
  expect(screen.queryAllByText(/^#?3$/)).toHaveLength(1)
  await userEvent.click(chip)
  expect(onShow).toHaveBeenCalledTimes(1)
  expect(screen.queryByText('Its spot is no longer on the page.')).not.toBeInTheDocument()
})

test('a pin whose spot is gone says so, with nothing to click', () => {
  server()
  renderApp(<CommentCard comment={pinned} drop={drop(null)} me={kari} highlight={false} onReply={noop} pin={{ number: 3, gone: true }} />)
  expect(screen.getByText('Its spot is no longer on the page.')).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: 'Show #3 on the page' })).not.toBeInTheDocument()
  expect(screen.getByRole('img', { name: 'Pinned' })).toBeInTheDocument()
  expect(screen.getByText('#3')).toBeInTheDocument()
})

test('a pin that cannot be shown here is a plain mark, with no gone line', () => {
  server()
  renderApp(<CommentCard comment={pinned} drop={drop(null)} me={kari} highlight={false} onReply={noop} pin={{ number: 3, gone: false }} />)
  expect(screen.getByRole('img', { name: 'Pinned' })).toBeInTheDocument()
  expect(screen.getByText('#3')).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: 'Show #3 on the page' })).not.toBeInTheDocument()
  expect(screen.queryByText('Its spot is no longer on the page.')).not.toBeInTheDocument()
})

test('a folded resolved comment keeps its number, with a grey pin when it has one', () => {
  server()
  renderApp(<CommentCard comment={{ ...resolved, anchor, number: 3 }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} pin={{ number: 3, gone: false, onShow: noop }} />)
  expect(screen.getByRole('button', { name: /^Open resolved comment: #3 Resolved by Arman/ })).toBeInTheDocument()
  expect(screen.queryAllByText(/^#?3$/)).toHaveLength(1)
})

// The number leads the folded row, as it leads an open card, so a thread's numbers stand in one
// column; the resolved mark follows it.
test('a folded resolved comment puts its number before the resolved mark', () => {
  server()
  renderApp(<CommentCard comment={{ ...resolved, number: 3 }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  const row = screen.getByRole('button', { name: /^Open resolved comment: #3/ })
  const number = screen.getByText('#3')
  const mark = row.querySelector('.lucide-circle-check') as Element
  expect(mark).not.toBeNull()
  expect(number.compareDocumentPosition(mark) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
})

// Only a change request is work (design 2026-10-24 section 15): it carries the pill and the check, and
// a comment has neither, not even for the drop's owner. The pill is amber "Change request" while open
// and green "Resolved" once done.
test('a change request shows its pill and the check, and a comment has neither', () => {
  server()
  const view = renderApp(<CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  expect(screen.getByText('Change request')).toHaveClass('text-warning')
  expect(screen.getByRole('button', { name: "Resolve Kari's comment" })).toBeInTheDocument()
  view.unmount()
  const again = renderApp(<CommentCard comment={{ ...open, changeRequest: false }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  expect(screen.queryByText('Change request')).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /Resolve/ })).not.toBeInTheDocument()
  again.unmount()
  renderApp(<CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={true} onReply={noop} />)
  expect(screen.getByText('Resolved', { exact: false, selector: 'span.text-success' })).toHaveTextContent('Resolved by Arman')
})

// The header: the number first, then a 16px avatar, the short name and the time; a reply has no number.
test('the header shows the number, a 16px avatar and the short name', () => {
  server()
  const c: Comment = { ...open, author: { id: 'K', email: 'kari@example.com', name: 'Kari Berg Nordmann' } }
  renderApp(<CommentCard comment={c} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  const name = screen.getByText('Kari N.')
  const row = name.parentElement!
  expect(row.firstElementChild).toHaveTextContent('#4')
  expect(row.querySelector('.size-4.rounded-full')).not.toBeNull()
})

// The actions float in a bar at the right end of the item's own header row (opacity, so they keep
// their place and stay in the tab order), shown while that item is hovered or focused, and always on
// touch. A reply's bar shows with that reply, not the whole card. The time is compact on screen and in
// words for a screen reader.
const barOf = (button: HTMLElement) => button.closest('[data-actions]') as HTMLElement
test('the actions float in a bar on the header row, shown on hover or focus', () => {
  server()
  renderApp(<CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  const main = barOf(screen.getByRole('button', { name: 'Reply to Kari' }))
  expect(main).toHaveAccessibleName('Comment actions')
  expect(main).toHaveClass('absolute', 'opacity-0', 'group-hover/main:opacity-100', 'group-focus-within/main:opacity-100', '[@media(hover:none)]:opacity-100')
  // It sits in the same row as the author.
  expect(main.closest('.flex.min-w-0')).toContainElement(screen.getAllByText('Kari')[0])
  const reply = barOf(screen.getByRole('button', { name: "Add a reaction to Arman's reply" }))
  expect(reply).toHaveAccessibleName('Reply actions')
  expect(reply).toHaveClass('opacity-0', 'group-hover/rp:opacity-100', 'group-focus-within/rp:opacity-100')
  expect(screen.getAllByText('· now', { selector: 'span[aria-hidden="true"]' }).length).toBeGreaterThan(0)
  expect(screen.getAllByText('just now', { selector: '.sr-only' }).length).toBeGreaterThan(0)
})

const actionsIn = (button: HTMLElement) => [...barOf(button).querySelectorAll('button')].map((el) => el.getAttribute('aria-label'))

test('a comment bar is React, Reply, Edit, Delete, Resolve; a reply bar is React, Reply, and Edit and Delete on your own', () => {
  server()
  renderApp(<CommentCard comment={{ ...open, author: { id: 'A', email: 'arman@example.com', name: 'Arman' } }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />)
  expect(actionsIn(screen.getByRole('button', { name: "Add a reaction to Arman's comment" }))).toEqual([
    "Add a reaction to Arman's comment", 'Reply to Arman', 'Edit your comment', 'Delete comment by arman@example.com', "Resolve Arman's comment",
  ])
  expect(actionsIn(screen.getByRole('button', { name: "Add a reaction to Arman's reply" }))).toEqual([
    "Add a reaction to Arman's reply", 'Reply to Arman', 'Edit your reply', 'Delete comment by arman@example.com',
  ])
})

test('a reply you may not delete has React and Reply', () => {
  server()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  expect(actionsIn(screen.getByRole('button', { name: "Add a reaction to Arman's reply" }))).toEqual(["Add a reaction to Arman's reply", 'Reply to Arman'])
})

test('React opens the picker, stays pressed while it is open, and Esc gives the focus back', async () => {
  server()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  const react = screen.getByRole('button', { name: "Add a reaction to Kari's comment" })
  // A disclosure, not a menu: React says it is expanded and points at the picker it opened.
  expect(react).not.toHaveAttribute('aria-haspopup')
  expect(react).toHaveAttribute('aria-expanded', 'false')
  await userEvent.click(react)
  expect(react).toHaveAttribute('aria-expanded', 'true')
  expect(screen.getByRole('group', { name: 'Pick a reaction' })).toHaveAttribute('id', react.getAttribute('aria-controls'))
  expect(screen.getByRole('button', { name: 'React with thumbs up' })).toHaveFocus()
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('group', { name: 'Pick a reaction' })).not.toBeInTheDocument()
  expect(react).toHaveFocus()
  await userEvent.click(react)
  await userEvent.click(react)
  expect(screen.queryByRole('group', { name: 'Pick a reaction' })).not.toBeInTheDocument()
})

test('picking on a reply sends that reply’s reaction', async () => {
  const calls = server()
  renderApp(<CommentCard comment={open} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  await userEvent.click(screen.getByRole('button', { name: "Add a reaction to Arman's reply" }))
  await userEvent.click(screen.getByRole('button', { name: 'React with rocket' }))
  await vi.waitFor(() => expect(calls).toContainEqual({ url: '/api/v1/drops/sales/comments/R1/reactions/rocket', method: 'PUT' }))
})

test('the reactions show on the card and on a reply; a folded comment shows none', () => {
  server()
  const withRx: Comment = {
    ...open,
    reactions: [{ emoji: 'heart', count: 2, mine: false, by: [{ id: 'A', email: 'arman@example.com', name: 'Arman' }, { id: 'K', email: 'kari@example.com', name: 'Kari' }] }],
    replies: [{ ...open.replies[0], reactions: [{ emoji: 'eyes', count: 1, mine: true, by: [{ id: 'V', email: 'vic@example.com', name: 'Vic' }] }] }],
  }
  const { unmount } = renderApp(<CommentCard comment={withRx} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  expect(screen.getAllByRole('group', { name: 'Reactions' })).toHaveLength(2)
  expect(screen.getByRole('button', { name: '❤️ 2. Press to react with heart.' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: '👀 1, you reacted. Press to take yours back.' })).toBeInTheDocument()
  unmount()
  renderApp(<CommentCard comment={{ ...withRx, resolved: resolved.resolved }} drop={drop(null)} me={vic} highlight={false} onReply={noop} />)
  expect(screen.queryByRole('group', { name: 'Reactions' })).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /^Add a reaction/ })).not.toBeInTheDocument()
})

// The thread is flat: no card fill and no border, a hairline between comments, open or folded; a
// highlighted comment takes the soft teal fill.
test('comments are flat rows with a hairline between them, open and folded', () => {
  server()
  const { container } = renderApp(
    <ul>
      <CommentCard comment={open} drop={drop(null)} me={kari} highlight={false} onReply={noop} />
      <CommentCard comment={resolved} drop={drop('owner')} me={arman} highlight={false} onReply={noop} />
    </ul>,
  )
  const cards = container.querySelectorAll('[data-comment-id]')
  expect(cards).toHaveLength(2)
  for (const card of cards) {
    expect(card).toHaveClass('[li+&]:shadow-[0_-1px_0_var(--line)]', 'data-[highlight=true]:bg-accent-soft')
    expect(card.className).not.toMatch(/(^|\s)(bg-muted|border)(\s|$)/)
  }
})

test('ringed scrolls and marks the card and does not take the focus', () => {
  server()
  const scroll = vi.fn()
  Element.prototype.scrollIntoView = scroll
  const r = renderApp(<ul><CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} /></ul>)
  const li = r.container.querySelector('li[data-comment-id="C1"]')!
  expect(li).toHaveAttribute('data-highlight', 'false')
  expect(scroll).not.toHaveBeenCalled()
  r.rerender(<ul><CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} ringed={1} onReply={noop} /></ul>)
  expect(li).toHaveAttribute('data-highlight', 'true')
  expect(scroll).toHaveBeenCalledTimes(1)
  expect(scroll).toHaveBeenCalledWith({ block: 'nearest' })
  expect(li.contains(document.activeElement)).toBe(false)
  // Ringed again, it comes back into view again.
  r.rerender(<ul><CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} ringed={2} onReply={noop} /></ul>)
  expect(scroll).toHaveBeenCalledTimes(2)
  r.rerender(<ul><CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} /></ul>)
  expect(li).toHaveAttribute('data-highlight', 'false')
})

test('the pin and its tooltip omit the target path and selector, even when the page goes away', async () => {
  server()
  const onShow = vi.fn()
  const comment = { ...open, number: 3, anchor: { path: '/pricing', selector: '#price', tag: 'p', text: 'Price' } }
  const r = renderApp(<ul><CommentCard comment={comment} drop={drop('owner')} me={arman} highlight={false} onReply={noop} pin={{ number: 3, gone: false, onShow }} /></ul>)
  const chip = screen.getByRole('button', { name: 'Show #3 on the page' })
  expect(chip).toHaveTextContent(/^#3$/)
  await userEvent.hover(chip)
  expect(await screen.findByRole('tooltip')).toHaveTextContent(/^Show on the page$/)
  await userEvent.click(chip)
  expect(onShow).toHaveBeenCalledTimes(1)
  r.rerender(<ul><CommentCard comment={comment} drop={drop('owner')} me={arman} highlight={false} onReply={noop} pin={{ number: 3, gone: true }} /></ul>)
  expect(screen.queryByRole('button', { name: /^Show #3/ })).toBeNull()
  expect(r.container.innerHTML).not.toMatch(/\/pricing|#price/)
})

test('a pin on this page has no page name', () => {
  server()
  renderApp(<ul><CommentCard comment={{ ...open, number: 3 }} drop={drop('owner')} me={arman} highlight={false} onReply={noop} pin={{ number: 3, gone: false, onShow: noop }} /></ul>)
  const chip = screen.getByRole('button', { name: 'Show #3 on the page' })
  expect(chip).toHaveTextContent(/^#3$/)
})

test('pointer and focus in and out call onHover, replies included', async () => {
  server()
  const onHover = vi.fn()
  const r = renderApp(<><button>Outside</button><ul><CommentCard comment={open} drop={drop('owner')} me={arman} highlight={false} onReply={noop} onHover={onHover} /></ul></>)
  const li = r.container.querySelector('li[data-comment-id="C1"]')!
  await userEvent.hover(li)
  expect(onHover).toHaveBeenLastCalledWith(true)
  // Moving onto a reply inside the card is still the comment.
  await userEvent.hover(screen.getByText('Fixed in v6.'))
  expect(onHover).toHaveBeenLastCalledWith(true)
  await userEvent.unhover(li)
  expect(onHover).toHaveBeenLastCalledWith(false)
  const calls = onHover.mock.calls.length
  // The keyboard: focus coming in, moving inside, and leaving.
  await userEvent.tab()
  await userEvent.tab()
  expect(li.contains(document.activeElement)).toBe(true)
  expect(onHover).toHaveBeenLastCalledWith(true)
  const afterIn = onHover.mock.calls.length
  expect(afterIn).toBe(calls + 1)
  await userEvent.tab()
  expect(li.contains(document.activeElement)).toBe(true)
  expect(onHover.mock.calls.length).toBe(afterIn)
  act(() => screen.getByRole('button', { name: 'Outside' }).focus())
  expect(onHover).toHaveBeenLastCalledWith(false)
})
