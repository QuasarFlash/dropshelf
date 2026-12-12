import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import { useEffect, useState, type ComponentProps } from 'react'
import { useCommentDraft, type CommentDraft } from './useCommentDraft'
import CommentsView from './Comments'
import { useThread, type ThreadPins } from './useThread'
import { useDrops } from '../../api/queries'
import { renderApp } from '../../test/render'
import type { Comment, Drop, User } from '../../api/types'

// jsdom has no scrollIntoView, so tests that watch the scrolling put a mock on the prototype; it and
// every spy are undone after each test, failed or not, so no test leans on another's stubs.
const scrollIntoView = Element.prototype.scrollIntoView
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  Element.prototype.scrollIntoView = scrollIntoView
})

/**
 * Comments is the thread as the viewer mounts it: the thread and its pins come from useThread, held
 * above the panel, and the component draws them. pins is the frame's side, given while pins can show.
 */
function Comments({ pins, onDraft, ...props }: Omit<ComponentProps<typeof CommentsView>, 'thread' | 'draft'> & { pins?: ThreadPins; onDraft?: (d: CommentDraft) => void }) {
  const thread = useThread(props.drop.slug, pins)
  const draft = useCommentDraft(props.drop.slug)
  useEffect(() => {
    onDraft?.(draft)
  })
  return <CommentsView {...props} thread={thread} draft={draft} />
}

const me: User = { id: 'B', email: 'bob@example.com', name: 'Bob', admin: false, bio: '', avatarUrl: null }
const drop: Drop = {
  name: null,
  description: null,
  slug: 'lunch',
  type: 'site',
  url: 'https://lunch.drop.example.com',
  owner: { id: 'A', email: 'ada@example.com', name: 'Ada' },
  // The caller's role: the default reader here is a member with no grant.
  visibility: 'public', role: null,
  social: { likes: 0, comments: 2, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 },
  retention: '7d',
  expiresAt: null,
  currentDeploy: null,
  waitingVersion: null,
  createdAt: '',
  updatedAt: '',
}
const mine: Comment = { id: 'C1', author: { id: 'B', email: 'bob@example.com', name: 'Bob' }, body: 'Mine', createdAt: new Date().toISOString(), parentId: null, replies: [], version: null, resolved: null, via: null, anchor: null, number: null, editedAt: null, reactions: [], changeRequest: true, mentions: [] }
const theirs: Comment = { id: 'C2', author: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, body: 'Theirs', createdAt: new Date().toISOString(), parentId: null, replies: [], version: null, resolved: null, via: null, anchor: null, number: null, editedAt: null, reactions: [], changeRequest: true, mentions: [] }

type Call = { url: string; method: string; body: unknown }

// The people the drop's @ list offers.
const people = [
  { id: 'K', email: 'kari@example.com', name: 'Kari Nordmann' },
  { id: 'O', email: 'ola@example.com', name: 'Ola' },
]

/**
 * server is the thread as the API holds it, so a post and a delete are visible in what the next read
 * answers rather than only in what the component did with its own state. maxCommentBytes is a
 * parameter because the cap is the instance's, and the byte test needs one small enough to cross with
 * a word.
 */
function server(opts: { maxCommentBytes?: number; items?: Comment[]; people?: typeof people; hold?: (q: string) => Promise<void> | undefined; unread?: boolean; refuseReactions?: boolean; refuse?: string; gate?: Promise<void>; holdPost?: Promise<void> } = {}) {
  const calls: Call[] = []
  let items = opts.items ?? [mine, theirs]
  const offered = opts.people ?? people
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input).replace(/^https?:\/\/[^/]+/, '')
      const method = init?.method ?? 'GET'
      calls.push({ url, method, body: init?.body })
      if (url === '/api/v1/instance') return new Response(JSON.stringify({ social: { maxCommentBytes: opts.maxCommentBytes ?? 4096 } }))
      // The home list carries whole drop representations, and the comment count is one of their
      // fields, so it answers with however many comments the thread holds at the time it is asked.
      if (url.split('?')[0] === '/api/v1/drops') {
        return new Response(JSON.stringify({ items: [{ ...drop, social: { ...drop.social, comments: items.length } }] }))
      }
      if (url.startsWith('/api/v1/drops/lunch/mentionable')) {
        const q = new URL(url, 'http://x').searchParams.get('q')!.toLowerCase()
        await opts.hold?.(q)
        return new Response(JSON.stringify({ items: offered.filter((o) => o.name.toLowerCase().includes(q) || o.email.includes(q)).slice(0, 8) }))
      }
      if (url === '/api/v1/drops/lunch/comments' && method === 'POST') {
        await opts.holdPost
        const sent = JSON.parse(init?.body as string) as { body: string; parentId?: string; mentions?: string[] }
        const c: Comment = { id: `C${items.length + 10}`, author: { id: me.id, email: me.email, name: me.name }, body: sent.body, createdAt: new Date().toISOString(), parentId: sent.parentId ?? null, replies: [], version: null, resolved: null, via: null, anchor: null, number: null, editedAt: null, reactions: [], changeRequest: (sent as { changeRequest?: boolean }).changeRequest ?? false, mentions: offered.filter((o) => sent.mentions?.includes(o.id)) }
        // The server pages by top-level comment and nests replies under their parent.
        items = sent.parentId ? items.map((p) => (p.id === sent.parentId ? { ...p, replies: [...p.replies, c] } : p)) : [...items, c]
        return new Response(JSON.stringify(c), { status: 201 })
      }
      // The reader's unread lines: one comment on lunch and one on another drop.
      if (url.startsWith('/api/v1/me/notifications?')) {
        const line = (id: string, slug: string) => ({ id, kind: 'comment', drop: { slug, name: null }, commentId: 'C2', actor: { id: 'Z', email: 'zed@example.com', name: 'Zed' }, count: 1, excerpt: 'Theirs', createdAt: new Date().toISOString(), read: false, threadIsMine: false })
        if (!opts.unread) return new Response(JSON.stringify({ items: [], unread: 0 }))
        return new Response(JSON.stringify({ items: url.endsWith('limit=1') ? [] : [line('N1', 'lunch'), line('N2', 'other')], unread: 2 }))
      }
      if (url === '/api/v1/me/notifications/read') return new Response(null, { status: 204 })
      // The thread is asked for by activity, newest first; this server keeps the order it was given.
      if (url === '/api/v1/drops/lunch/comments?order=activity') return new Response(JSON.stringify({ items }))
      if (url.endsWith('/resolved')) {
        const id = url.split('/')[6]
        const by = { id: me.id, email: me.email, name: me.name }
        items = items.map((c) => (c.id === id ? { ...c, resolved: method === 'PUT' ? { by, at: new Date().toISOString(), version: null } : null } : c))
        return new Response(JSON.stringify(items.find((c) => c.id === id)))
      }
      // A reaction: the server keeps it on the comment, as the real one does, or refuses it.
      if (url.includes('/reactions/')) {
        await opts.gate
        const [, , , , , , id, , emoji] = url.split('/')
        if (opts.refuseReactions || emoji === opts.refuse) return new Response(JSON.stringify({ title: 'Forbidden', status: 403, detail: 'Reactions are off here.' }), { status: 403 })
        const by = { id: me.id, email: me.email, name: me.name }
        const flip = (c: Comment): Comment => {
          if (c.id !== id) return { ...c, replies: c.replies.map(flip) }
          const rest = c.reactions.filter((r) => r.emoji !== emoji)
          return { ...c, reactions: method === 'PUT' ? [...rest, { emoji: emoji as Comment['reactions'][number]['emoji'], count: 1, mine: true, by: [by] }] : rest }
        }
        items = items.map(flip)
        return new Response(null, { status: 204 })
      }
      if (url.startsWith('/api/v1/drops/lunch/comments/') && method === 'DELETE') {
        items = items.filter((c) => !url.endsWith(c.id))
        return new Response(null, { status: 204 })
      }
      return new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 })
    }),
  )
  return calls
}

const writes = (calls: Call[]) => calls.filter((c) => c.method !== 'GET')

/**
 * Listed mounts the thread next to the home list, which is the other cache that holds this drop's
 * comment count. Nothing on the list renders that number yet, so this probe prints it: the claim is
 * about the cache the hooks keep, and the cache is what exists now.
 */
function Listed({ me: reader }: { me: User }) {
  const list = useDrops(false, '')
  const first = list.data?.pages.flatMap((p) => p.items)[0]
  return (
    <>
      <Comments drop={drop} me={reader} />
      <p>list {first === undefined ? 'unread' : String(first.social.comments)}</p>
    </>
  )
}
const box = () => screen.getByRole('textbox', { name: /add a comment/i })
const post = () => screen.getByRole('button', { name: 'Post' })

test('a member who may delete nothing but their own is offered exactly that', async () => {
  server()
  renderApp(<Comments drop={drop} me={me} />)
  expect(await screen.findByText('Theirs')).toBeInTheDocument()
  expect(screen.getByText('Mine')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Delete comment by bob@example.com' })).toBeInTheDocument()
  // The server would answer 403 for this one, so the button is not there to be pressed.
  expect(screen.queryByRole('button', { name: 'Delete comment by zed@example.com' })).not.toBeInTheDocument()
})

// Only the author and admins delete a comment: the owner and editors moderate by resolving.
test("the drop's owner is not offered the delete on somebody else's comment", async () => {
  server()
  renderApp(<Comments drop={{ ...drop, role: 'owner' }} me={{ ...me, id: 'A', email: 'ada@example.com' }} />)
  await screen.findByText('Theirs')
  expect(screen.queryByRole('button', { name: 'Delete comment by zed@example.com' })).not.toBeInTheDocument()
})

test("an editor is not offered the delete on somebody else's comment", async () => {
  server()
  renderApp(<Comments drop={{ ...drop, role: 'editor' }} me={me} />)
  await screen.findByText('Theirs')
  expect(screen.queryByRole('button', { name: 'Delete comment by zed@example.com' })).not.toBeInTheDocument()
})

test("an admin is offered the delete on somebody else's comment", async () => {
  server()
  renderApp(<Comments drop={drop} me={{ ...me, id: 'Q', email: 'quinn@example.com', admin: true }} />)
  await screen.findByText('Theirs')
  expect(screen.getByRole('button', { name: 'Delete comment by zed@example.com' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Delete comment by bob@example.com' })).toBeInTheDocument()
})

test('posting sends the trimmed body and the thread that follows is the server\'s', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')

  await userEvent.type(box(), '  Hello there  ')
  await userEvent.click(post())

  await vi.waitFor(() => expect(writes(calls)).toHaveLength(1))
  // The server trims before it stores, so the dashboard sends what the server would have kept.
  expect(writes(calls)[0]).toEqual({ url: '/api/v1/drops/lunch/comments', method: 'POST', body: '{"body":"Hello there"}' })
  // On screen because the invalidated read answered with it, not because the form put it there.
  expect(await screen.findByText('Hello there')).toBeInTheDocument()
  // And the box is empty again, so a second Post cannot repeat the first.
  await vi.waitFor(() => expect(box()).toHaveValue(''))
})

test('deleting names the comment in the path and the comment goes', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Mine')

  await userEvent.click(screen.getByRole('button', { name: 'Delete comment by bob@example.com' }))

  await vi.waitFor(() => expect(writes(calls)).toHaveLength(1))
  expect(writes(calls)[0]).toEqual({ url: '/api/v1/drops/lunch/comments/C1', method: 'DELETE', body: undefined })
  await vi.waitFor(() => expect(screen.queryByText('Mine')).not.toBeInTheDocument())
  expect(screen.getByText('Theirs')).toBeInTheDocument()
})

test('a comment posted or deleted moves the count in the list cache too', async () => {
  server()
  renderApp(<Listed me={me} />)
  await vi.waitFor(() => expect(screen.getByText('list 2')).toBeInTheDocument())
  await screen.findByText('Mine')

  await userEvent.type(box(), 'Three')
  await userEvent.click(post())
  await vi.waitFor(() => expect(screen.getByText('list 3')).toBeInTheDocument())

  // Two of the three are Bob's by now, so this is the first of them, which is the one he wrote first.
  await userEvent.click(screen.getAllByRole('button', { name: 'Delete comment by bob@example.com' })[0])
  await vi.waitFor(() => expect(screen.getByText('list 2')).toBeInTheDocument())
})

test('the cap counts bytes the way the server counts them, not characters', async () => {
  // Five bytes, which is four characters of Norwegian: the first takes two.
  const calls = server({ maxCommentBytes: 5, items: [] })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('No comments yet')

  // No running byte count under the box (design 2026-10-24 section 3.1): it appears only over the cap.
  expect(screen.queryByText(/of 5 bytes/)).not.toBeInTheDocument()
  await userEvent.type(box(), 'ærlig')
  // Five characters, six bytes. A form that counted characters would call this exactly at the cap
  // and let it go, and the server would then refuse it.
  await vi.waitFor(() => expect(post()).toBeDisabled())
  expect(screen.getByRole('alert')).toHaveTextContent('Too long, at most 5 bytes')

  await userEvent.type(box(), '{backspace}')
  await vi.waitFor(() => expect(post()).toBeEnabled())
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()

  // Nothing was sent while it was over the cap: the only write is the one that follows.
  expect(writes(calls)).toHaveLength(0)
  await userEvent.click(post())
  await vi.waitFor(() => expect(writes(calls)).toHaveLength(1))
  expect(writes(calls)[0].body).toBe('{"body":"ærli"}')
})

const withReply: Comment = { ...theirs, replies: [{ id: 'R1', author: { id: 'B', email: 'bob@example.com', name: 'Bob' }, body: 'A reply', createdAt: new Date().toISOString(), parentId: 'C2', replies: [], version: null, resolved: null, via: null, anchor: null, number: null, editedAt: null, reactions: [], changeRequest: false, mentions: [] }] }

// Threads (design 2026-10-18 section 3): a reply sits under its comment, Reply opens a box there and
// posts with the parent id. A reply has its own Reply too, which answers the same thread.
test('replies sit under their comment and Reply posts with the parent id', async () => {
  const calls = server({ items: [mine, withReply] })
  renderApp(<Comments drop={drop} me={me} />)
  const theirsItem = (await screen.findByText('Theirs')).closest('li')!
  const replies = within(theirsItem).getByRole('list', { name: 'Replies' })
  expect(within(replies).getByText('A reply')).toBeInTheDocument()
  expect(within(replies).getAllByRole('button', { name: /^Reply to/ })).toHaveLength(1)

  await userEvent.click(within(theirsItem).getByRole('button', { name: 'Reply to Zed' }))
  const replyBox = within(theirsItem).getByRole('textbox', { name: 'Reply to Zed' })
  expect(replyBox).toHaveFocus()
  await userEvent.type(replyBox, 'Me too')
  await userEvent.click(within(theirsItem).getByRole('button', { name: 'Post reply' }))
  await vi.waitFor(() => expect(writes(calls)).toHaveLength(1))
  expect(writes(calls)[0]).toEqual({ url: '/api/v1/drops/lunch/comments', method: 'POST', body: '{"body":"Me too","parentId":"C2"}' })
  expect(await within(replies).findByText('Me too')).toBeInTheDocument()
  await vi.waitFor(() => expect(within(theirsItem).queryByRole('textbox', { name: 'Reply to Zed' })).not.toBeInTheDocument())
})

// There is no Cancel: Esc or a click away puts the reply box away without posting, and what was typed
// comes back when Reply is pressed again.
test('Escape and a click away put the reply box away without posting, keeping what was typed', async () => {
  const calls = server({ items: [mine, theirs] })
  renderApp(<Comments drop={drop} me={me} />)
  const theirsItem = (await screen.findByText('Theirs')).closest('li')!
  await userEvent.click(within(theirsItem).getByRole('button', { name: 'Reply to Zed' }))
  expect(within(theirsItem).queryByRole('button', { name: 'Cancel' })).not.toBeInTheDocument()
  await userEvent.type(within(theirsItem).getByRole('textbox', { name: 'Reply to Zed' }), 'never{Escape}')
  expect(within(theirsItem).queryByRole('textbox', { name: 'Reply to Zed' })).not.toBeInTheDocument()
  expect(within(theirsItem).getByRole('button', { name: 'Reply to Zed' })).toHaveFocus()
  await userEvent.click(within(theirsItem).getByRole('button', { name: 'Reply to Zed' }))
  expect(within(theirsItem).getByRole('textbox', { name: 'Reply to Zed' })).toHaveValue('never')
  // A click outside the box puts it away too. (jsdom says the window never has the focus; a browser
  // does, and the box ignores a blur that only means the window lost it.)
  vi.spyOn(document, 'hasFocus').mockReturnValue(true)
  await userEvent.click(screen.getByRole('heading', { name: /^Comments/ }))
  await waitFor(() => expect(within(theirsItem).queryByRole('textbox', { name: 'Reply to Zed' })).not.toBeInTheDocument())
  expect(writes(calls)).toHaveLength(0)
})

test('the heading counts comments and says nothing about how many are unresolved', async () => {
  server()
  renderApp(<Comments drop={{ ...drop, social: { ...drop.social, comments: 6, openChangeRequests: 4 } }} me={me} />)
  expect(screen.getByRole('heading', { name: 'Comments, 6' })).toBeInTheDocument()
  expect(screen.queryByText(/unresolved/)).not.toBeInTheDocument()
})

test('nothing unresolved, no count', async () => {
  server()
  renderApp(<Comments drop={drop} me={me} />)
  expect(screen.queryByText(/unresolved/)).not.toBeInTheDocument()
})

test('a highlighted comment is scrolled into view and ringed', async () => {
  server()
  const scroll = vi.fn()
  Element.prototype.scrollIntoView = scroll
  renderApp(<Comments drop={drop} me={me} highlight="C2" />)
  await screen.findByText('Theirs')
  await vi.waitFor(() => expect(scroll).toHaveBeenCalled())
  expect(screen.getByText('Theirs').closest('li')).toHaveAttribute('data-highlight', 'true')
  expect(screen.getByText('Mine').closest('li')).toHaveAttribute('data-highlight', 'false')
})

// The check keeps the keyboard's place: resolving folds the comment, and the same button, now
// Reopen, still has the focus (review of Tasks 1-8, Important 1).
test('resolving with the keyboard keeps the focus on the check', async () => {
  server({ items: [mine] })
  renderApp(<Comments drop={drop} me={me} />)
  const check = await screen.findByRole('button', { name: "Resolve Bob's comment" })
  expect(check).not.toHaveAttribute('aria-pressed')
  check.focus()
  await userEvent.keyboard('{Enter}')
  const reopen = await screen.findByRole('button', { name: "Reopen Bob's comment" })
  expect(reopen).toHaveFocus()
  expect(screen.getByText('Resolved by Bob')).toBeInTheDocument()
})

test('a comment reopened and resolved again folds again', async () => {
  server({ items: [mine] })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: "Resolve Bob's comment" }))
  await userEvent.click(await screen.findByRole('button', { name: /^Open resolved comment: .*Resolved by/ }))
  await userEvent.click(screen.getByRole('button', { name: "Reopen Bob's comment" }))
  await userEvent.click(await screen.findByRole('button', { name: "Resolve Bob's comment" }))
  expect(await screen.findByRole('button', { name: /^Open resolved comment: .*Resolved by/ })).toBeInTheDocument()
})

// A comment opened from a notification may be on a later page of the thread: the thread reads on
// until it finds it, and says so when it is gone.
test('a highlighted comment on a later page is fetched and highlighted', async () => {
  const late: Comment = { ...theirs, id: 'C9', body: 'On page two' }
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    if (url === '/api/v1/instance') return new Response(JSON.stringify({ social: { maxCommentBytes: 4096 } }))
    if (url.includes('cursor=p2')) return new Response(JSON.stringify({ items: [late] }))
    if (url.startsWith('/api/v1/drops/lunch/comments')) return new Response(JSON.stringify({ items: [mine], nextCursor: 'p2' }))
    return new Response('{}', { status: 404 })
  }))
  Element.prototype.scrollIntoView = vi.fn()
  renderApp(<Comments drop={drop} me={me} highlight="C9" />)
  const card = (await screen.findByText('On page two')).closest('li')
  expect(card).toHaveAttribute('data-highlight', 'true')
})

test('a highlighted comment that is gone says so', async () => {
  server({ items: [mine] })
  renderApp(<Comments drop={drop} me={me} highlight="GONE" />)
  expect(await screen.findByText('That comment is no longer here.')).toBeInTheDocument()
})

const at = (path: string, selector: string) => ({ path, selector, tag: 'p', text: 'A', box: { x: 0, y: 0, w: 1, h: 1 }, width: 900 })
const zed = { id: 'Z', email: 'zed@example.com', name: 'Zed' }
const here: Comment = { ...theirs, id: 'C1', body: 'Here', number: 1, reactions: [], anchor: at('/', '#a') }
const elsewhere: Comment = { ...theirs, id: 'C2', body: 'Elsewhere', number: 2, reactions: [], anchor: at('/about', '#b') }
const done: Comment = { ...theirs, id: 'C3', body: 'Done', number: 3, reactions: [], anchor: at('/', '#c'), resolved: { by: zed, at: new Date().toISOString(), version: null } }
const plain: Comment = { ...mine, id: 'C4', body: 'No pin' }

function threadPins(path: string, located = new Map<string, { found: boolean; visible: boolean }>()) {
  return { path, located, setPins: vi.fn(), focus: vi.fn(), moveTo: vi.fn(), unreachable: new Set<string>() }
}
const spec = (c: Comment, resolved = false) => ({ id: c.id, number: c.number, resolved, selector: c.anchor!.selector, tag: 'p', text: 'A' })

test("only this page's pins are sent, and resolved ones only while open", async () => {
  server({ items: [here, elsewhere, done, plain] })
  const pins = threadPins('/')
  renderApp(<Comments drop={drop} me={me} pins={pins} />)
  await screen.findByText('Here')
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
  await userEvent.click(screen.getByRole('button', { name: /^Open resolved comment: #[0-9]+ Resolved by/ }))
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(done, true)]))
})

test('the chip of a pin on another page moves the frame and then focuses it', async () => {
  server({ items: [here, elsewhere] })
  const pins = threadPins('/')
  const view = renderApp(<Comments drop={drop} me={me} pins={pins} />)
  const chip = await screen.findByRole('button', { name: 'Show #2 on the page' })
  expect(chip).toHaveTextContent(/^#2$/)
  await userEvent.hover(chip)
  expect(await screen.findByRole('tooltip')).toHaveTextContent(/^Show on the page$/)
  await userEvent.click(chip)
  expect(pins.moveTo).toHaveBeenCalledWith('/about')
  expect(pins.focus).not.toHaveBeenCalled()
  view.rerender(<Comments drop={drop} me={me} pins={{ ...pins, path: '/about' }} />)
  await vi.waitFor(() => expect(pins.focus).toHaveBeenCalledWith('C2'))
  await userEvent.click(screen.getByRole('button', { name: /^Show #2 on / }))
  expect(pins.focus).toHaveBeenCalledTimes(2)
  expect(pins.moveTo).toHaveBeenCalledTimes(1)
})

test('after a deploy, a pin whose element is gone says so', async () => {
  server({ items: [here, elsewhere] })
  const pins = threadPins('/', new Map([['C1', { found: false, visible: false }]]))
  renderApp(<Comments drop={drop} me={me} pins={pins} />)
  const card = (await screen.findByText('Here')).closest('li')!
  expect(within(card).getByText('Its spot is no longer on the page.')).toBeInTheDocument()
  expect(within(card).queryByRole('button', { name: /^Show #1 on / })).not.toBeInTheDocument()
  // A pin on another page is not judged by this page's answers.
  expect(within(screen.getByText('Elsewhere').closest('li')!).queryByText('Its spot is no longer on the page.')).not.toBeInTheDocument()
})

test('without the frame, pinned comments keep a plain mark and nothing is sent', async () => {
  server({ items: [here] })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Here')
  expect(screen.getByRole('img', { name: 'Pinned' })).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /^Show #1 on / })).not.toBeInTheDocument()
})

test('a chip whose page the frame never reached does not focus that pin later', async () => {
  server({ items: [here, elsewhere] })
  const pins = threadPins('/')
  const view = renderApp(<Comments drop={drop} me={me} pins={pins} />)
  await userEvent.click(await screen.findByRole('button', { name: /^Show #2 on / }))
  view.rerender(<Comments drop={drop} me={me} pins={{ ...pins, path: '/contact' }} />)
  view.rerender(<Comments drop={drop} me={me} pins={{ ...pins, path: '/about' }} />)
  await new Promise((r) => setTimeout(r, 20))
  expect(pins.focus).not.toHaveBeenCalled()
})

test('a resolved pin is drawn only while its comment is open, highlighted or not', async () => {
  server({ items: [here, done] })
  const pins = threadPins('/')
  renderApp(<Comments drop={drop} me={me} pins={pins} highlight="C3" />)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(done, true)]))
  await userEvent.click(await screen.findByRole('button', { name: /^Fold / }))
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here)]))
})

// While the frame loads the other page, the bridge is unknown and the thread gets no pins at all.
test('the chip focuses its pin after the frame was between pages', async () => {
  server({ items: [here, elsewhere] })
  const pins = threadPins('/')
  const view = renderApp(<Comments drop={drop} me={me} pins={pins} />)
  await userEvent.click(await screen.findByRole('button', { name: /^Show #2 on / }))
  view.rerender(<Comments drop={drop} me={me} />)
  view.rerender(<Comments drop={drop} me={me} pins={{ ...pins, path: '/about' }} />)
  await vi.waitFor(() => expect(pins.focus).toHaveBeenCalledWith('C2'))
})

// A drop's pins are all drawn, not only those of the comments on the thread's first page.
test('pins of comments past the first page are drawn without Load more', async () => {
  const later: Comment = { ...here, id: 'C9', body: 'Later', number: 9, reactions: [], anchor: at('/', '#later') }
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input).replace(/^https?:\/\/[^/]+/, '')
    if (url === '/api/v1/instance') return new Response(JSON.stringify({ social: { maxCommentBytes: 4096 } }))
    if (url === '/api/v1/drops/lunch/comments?order=activity') return new Response(JSON.stringify({ items: [here], nextCursor: 'c2' }))
    if (url === '/api/v1/drops/lunch/comments?order=activity&cursor=c2') return new Response(JSON.stringify({ items: [later] }))
    return new Response('{}', { status: 404 })
  }))
  const pins = threadPins('/')
  renderApp(<Comments drop={drop} me={me} pins={pins} />)
  await vi.waitFor(() => expect(pins.setPins).toHaveBeenLastCalledWith([spec(here), spec(later)]))
})

test('Change request makes the next comment a change request, and is off again after posting', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  // The box's tools show once it is open.
  await userEvent.click(box())
  const toggle = screen.getByRole('button', { name: 'Change request' })
  expect(toggle).toHaveAttribute('aria-pressed', 'false')
  await userEvent.click(toggle)
  expect(toggle).toHaveAttribute('aria-pressed', 'true')
  await userEvent.type(box(), 'Make March blue')
  await userEvent.click(post())
  await vi.waitFor(() => expect(writes(calls).map((c) => JSON.parse(c.body as string))).toEqual([{ body: 'Make March blue', changeRequest: true }]))
  await vi.waitFor(() => expect(toggle).toHaveAttribute('aria-pressed', 'false'))
  await userEvent.type(box(), 'Nice')
  await userEvent.click(post())
  await vi.waitFor(() => expect(writes(calls).map((c) => JSON.parse(c.body as string))[1]).toEqual({ body: 'Nice' }))
})

// Mentions (design 2026-10-24 section 17).
const sentBody = (calls: Call[]) => JSON.parse(writes(calls).at(-1)!.body as string)

test('@ opens the people who can be tagged, Enter picks one, and Post sends who was tagged', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await userEvent.type(box(), 'Thanks @ka')
  const list = await screen.findByRole('listbox', { name: 'People to mention' })
  expect(within(list).getAllByRole('option').map((o) => o.textContent)).toEqual(['Kari Nordmannkari@example.com'])
  expect(box()).toHaveAttribute('aria-controls', list.id)
  await userEvent.keyboard('{Enter}')
  expect(box()).toHaveValue('Thanks @Kari Nordmann ')
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  await userEvent.type(box(), 'look')
  await userEvent.click(post())
  await vi.waitFor(() => expect(sentBody(calls)).toEqual({ body: 'Thanks @Kari Nordmann look', mentions: ['K'] }))
  // The posted comment shows the name picked out, with the email in its tooltip.
  const name = await screen.findByText('@Kari Nordmann')
  expect(name).toHaveClass('text-accent-text')
})

test('the arrows move through the list, a click picks, and an @ inside a word opens nothing', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await userEvent.type(box(), 'mail@')
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  await userEvent.clear(box())
  await userEvent.type(box(), '@')
  const list = await screen.findByRole('listbox')
  await userEvent.keyboard('{ArrowDown}')
  expect(within(list).getAllByRole('option')[1]).toHaveAttribute('aria-selected', 'true')
  await userEvent.keyboard('{ArrowDown}')
  expect(within(list).getAllByRole('option')[0]).toHaveAttribute('aria-selected', 'true')
  await userEvent.click(within(list).getByText('Ola'))
  expect(box()).toHaveValue('@Ola ')
  await userEvent.click(post())
  await vi.waitFor(() => expect(sentBody(calls)).toEqual({ body: '@Ola', mentions: ['O'] }))
})

test('a name deleted before posting is not tagged', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await userEvent.type(box(), '@ol')
  await screen.findByRole('listbox')
  await userEvent.keyboard('{Enter}')
  await userEvent.clear(box())
  await userEvent.type(box(), 'never mind')
  await userEvent.click(post())
  await vi.waitFor(() => expect(sentBody(calls)).toEqual({ body: 'never mind' }))
})

test('Esc in a reply box closes the @ list first and keeps the reply box', async () => {
  const calls = server()
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: 'Reply to Zed' }))
  const reply = screen.getByRole('textbox', { name: 'Reply to Zed' })
  await userEvent.type(reply, '@ka')
  await screen.findByRole('listbox')
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: 'Reply to Zed' })).toBeInTheDocument()
  await userEvent.clear(reply)
  await userEvent.type(reply, '@ka')
  await screen.findByRole('listbox')
  await userEvent.keyboard('{Tab}')
  await userEvent.click(screen.getByRole('button', { name: 'Post reply' }))
  await vi.waitFor(() => expect(sentBody(calls)).toEqual({ body: '@Kari Nordmann', parentId: 'C2', mentions: ['K'] }))
})

test('deleting a name that starts another picked name stops tagging that person', async () => {
  const calls = server({ people: [{ id: 'O', email: 'ola@example.com', name: 'Ola' }, { id: 'N', email: 'olan@example.com', name: 'Ola Nordmann' }] })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await userEvent.type(box(), '@ola')
  await userEvent.click(within(await screen.findByRole('listbox')).getByText('Ola Nordmann'))
  await userEvent.type(box(), '@ola')
  await userEvent.click(within(await screen.findByRole('listbox')).getByText('Ola'))
  expect(box()).toHaveValue('@Ola Nordmann @Ola ')
  // Ola's own @Ola goes; the one inside @Ola Nordmann is not hers.
  await userEvent.clear(box())
  await userEvent.type(box(), '@Ola Nordmann hi')
  await userEvent.click(post())
  await vi.waitFor(() => expect(sentBody(calls)).toEqual({ body: '@Ola Nordmann hi', mentions: ['N'] }))
})

test('with ten people tagged the list no longer opens', async () => {
  const ten = Array.from({ length: 11 }, (_, i) => ({ id: `P${i}`, email: `p${i}@example.com`, name: `Person${String.fromCharCode(65 + i)}` }))
  server({ people: ten })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  for (let i = 0; i < 10; i++) {
    await userEvent.type(box(), `@person${String.fromCharCode(97 + i)}`)
    await within(await screen.findByRole('listbox')).findByText(`Person${String.fromCharCode(65 + i)}`)
    await userEvent.keyboard('{Enter}')
  }
  await userEvent.type(box(), '@person')
  await new Promise((r) => setTimeout(r, 50))
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  // Ten typed picks take longer than the default five seconds when the machine is busy.
}, 20_000)

test('Enter while the list still shows the answer for what was typed before picks nobody', async () => {
  let release = () => {}
  const held = new Promise<void>((r) => (release = r))
  server({ hold: (q) => (q === 'ol' ? held : undefined) })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await userEvent.type(box(), '@o')
  await screen.findByRole('listbox')
  await userEvent.type(box(), 'l')
  // The answer for "ol" is held: the list still shows the one for "o".
  await userEvent.keyboard('{Enter}')
  expect(box()).toHaveValue('@ol')
  release()
  await vi.waitFor(() => expect(within(screen.getByRole('listbox')).getAllByRole('option')).toHaveLength(1))
  await userEvent.keyboard('{Enter}')
  expect(box()).toHaveValue('@Ola ')
})


// Showing the thread reads it: the unread comment lines on this drop are marked read, which clears
// the blue dot on its comment count; lines on other drops stay unread.
test('showing the thread marks this drop\'s unread comment lines read, and only those', async () => {
  const calls = server({ unread: true })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Theirs')
  await vi.waitFor(() => expect(calls.filter((c) => c.url === '/api/v1/me/notifications/read')).toHaveLength(1))
  const sent = calls.find((c) => c.url === '/api/v1/me/notifications/read')!
  expect(JSON.parse(sent.body as string)).toEqual({ ids: ['N1'] })
})

// The comment box is one line while empty and unfocused, with only Post at its end; focus opens it,
// showing Change request and Pin to page below the text, and it stays open while it holds words.
test('the comment box opens on focus and stays open while it holds words', async () => {
  server()
  renderApp(<Comments drop={drop} me={me} />)
  const box = await screen.findByRole('textbox', { name: 'Add a comment' })
  // Closed: only Post, inactive while there is nothing to post.
  expect(screen.queryByRole('button', { name: 'Change request' })).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Post' })).toBeDisabled()
  expect(box).toHaveAttribute('rows', '1')
  await userEvent.click(box)
  expect(box).toHaveAttribute('rows', '3')
  expect(screen.getByRole('button', { name: 'Change request' })).toBeInTheDocument()
  await userEvent.type(box, 'Hello')
  box.blur()
  expect(box).toHaveAttribute('rows', '3')
  await userEvent.clear(box)
  box.blur()
  await vi.waitFor(() => expect(box).toHaveAttribute('rows', '1'))
})

// Opening the box grows it downwards; once it has grown, the whole box is scrolled into view so its
// tools are not left below the panel's edge. Its placeholder says @ mentions someone.
test('opening the comment box scrolls the whole box into view', async () => {
  server()
  const scroll = vi.fn()
  Element.prototype.scrollIntoView = scroll
  renderApp(<Comments drop={drop} me={me} />)
  const box = await screen.findByRole('textbox', { name: 'Add a comment' })
  expect(box).toHaveAttribute('placeholder', 'Add a comment, @ to mention')
  scroll.mockClear()
  await userEvent.click(box)
  await vi.waitFor(() => expect(scroll).toHaveBeenCalledWith(expect.objectContaining({ block: 'nearest' })))
  expect((scroll.mock.contexts[0] as HTMLElement).contains(box)).toBe(true)
})

// The box leads the section, above the threads; the threads come as the server sends them, newest
// activity first, with resolved change requests after the rest.
test('the box comes before the threads, and resolved change requests come last', async () => {
  const mk = (id: string, body: string): Comment => ({ ...theirs, id, body, changeRequest: false })
  const done: Comment = { ...mk('D1', 'Done already'), changeRequest: true, resolved: { by: { id: 'A', email: 'ada@example.com', name: 'Ada' }, at: '2026-11-09T10:00:00Z', version: 2 } }
  server({ items: [done, mk('N1', 'Newest'), mk('O1', 'Older')] })
  renderApp(<Comments drop={drop} me={me} />)
  await screen.findByText('Newest')
  const box = screen.getByRole('textbox', { name: 'Add a comment' })
  const list = screen.getAllByRole('listitem').filter((li) => li.hasAttribute('data-comment-id'))
  expect(list.map((li) => li.getAttribute('data-comment-id'))).toEqual(['N1', 'O1', 'D1'])
  expect(box.compareDocumentPosition(list[0]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
})

// The reply box starts as one line, and while either box is written in it takes the soft focus ring
// around the whole box: no outline is drawn around the text alone.
test('the reply box is one line, and focus rings the whole box rather than the text', async () => {
  server({ items: [theirs] })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: 'Reply to Zed' }))
  const reply = screen.getByRole('textbox', { name: 'Reply to Zed' })
  expect(reply).toHaveAttribute('rows', '1')
  for (const box of [reply, screen.getByRole('textbox', { name: 'Add a comment' })]) {
    const frame = box.parentElement as HTMLElement
    expect(frame.className).toContain('focus-within:shadow-[inset_0_0_0_1px_var(--focus)')
    expect(frame.className).not.toContain('outline-ring')
  }
})

// Posting a reply moves the focus back to Reply; that is not a click away, so the posted text is not
// kept as a draft for the next Reply.
test('a posted reply does not come back as a draft', async () => {
  server({ items: [theirs] })
  vi.spyOn(document, 'hasFocus').mockReturnValue(true)
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: 'Reply to Zed' }))
  await userEvent.type(screen.getByRole('textbox', { name: 'Reply to Zed' }), 'Thanks')
  await userEvent.click(screen.getByRole('button', { name: 'Post reply' }))
  await waitFor(() => expect(screen.queryByRole('textbox', { name: 'Reply to Zed' })).not.toBeInTheDocument())
  await new Promise((r) => setTimeout(r, 20))
  await userEvent.click(screen.getByRole('button', { name: 'Reply to Zed' }))
  expect(screen.getByRole('textbox', { name: 'Reply to Zed' })).toHaveValue('')
})

// Reactions (design 2026-11-09): a reaction shows at once, before the server has answered, and a
// refused one goes away again with the reason.
test('a reaction picked on a comment shows at once and is sent by name', async () => {
  const calls = server({ items: [theirs] })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: "Add a reaction to Zed's comment" }))
  await userEvent.click(screen.getByRole('button', { name: 'React with party' }))
  const group = await screen.findByRole('group', { name: 'Reactions' })
  expect(within(group).getByRole('button', { name: '🎉 1, you reacted. Press to take yours back.' })).toBeInTheDocument()
  expect(calls.some((c) => c.method === 'PUT' && c.url === '/api/v1/drops/lunch/comments/C2/reactions/tada')).toBe(true)
  expect(screen.getByRole('button', { name: "Add a reaction to Zed's comment" })).toHaveFocus()
})

test('a refused reaction goes away again and says why', async () => {
  server({ items: [theirs], refuseReactions: true })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: "Add a reaction to Zed's comment" }))
  await userEvent.click(screen.getByRole('button', { name: 'React with heart' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Reactions are off here.')
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Reactions' })).not.toBeInTheDocument())
})

// Two reactions in flight from one card: they reach the server in order, the refused one alone goes
// away again with its toast, and the other stays.
test('a refused reaction says why even when another one was picked after it', async () => {
  let release: () => void = () => {}
  const gate = new Promise<void>((r) => (release = r))
  const calls = server({ items: [withReply], refuse: 'heart', gate })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: "Add a reaction to Zed's comment" }))
  await userEvent.click(screen.getByRole('button', { name: 'React with heart' }))
  await userEvent.click(screen.getByRole('button', { name: "Add a reaction to Bob's reply" }))
  await userEvent.click(screen.getByRole('button', { name: 'React with eyes' }))
  expect(screen.getByRole('button', { name: '❤️ 1, you reacted. Press to take yours back.' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: '👀 1, you reacted. Press to take yours back.' })).toBeInTheDocument()
  release()
  expect(await screen.findByRole('alert')).toHaveTextContent('Reactions are off here.')
  await waitFor(() => expect(screen.queryByRole('button', { name: /^❤️/ })).not.toBeInTheDocument())
  expect(screen.getByRole('button', { name: '👀 1, you reacted. Press to take yours back.' })).toBeInTheDocument()
  const writes = calls.filter((c) => c.url.includes('/reactions/')).map((c) => c.url.split('/reactions/')[1])
  expect(writes).toEqual(['heart', 'eyes'])
})

// Taking back a reaction only you gave removes its pill; the focus goes to React rather than to the page.
test('taking back the last of a reaction leaves the focus on React', async () => {
  const yours: Comment = { ...theirs, reactions: [{ emoji: 'heart', count: 1, mine: true, by: [{ id: me.id, email: me.email, name: me.name }] }] }
  server({ items: [yours] })
  renderApp(<Comments drop={drop} me={me} />)
  await userEvent.click(await screen.findByRole('button', { name: '❤️ 1, you reacted. Press to take yours back.' }))
  await waitFor(() => expect(screen.queryByRole('button', { name: /^❤️/ })).not.toBeInTheDocument())
  expect(screen.getByRole('button', { name: "Add a reaction to Zed's comment" })).toHaveFocus()
})

// The draft is the viewer's, so the box at a spot on the page and this box are one draft.
function withDraft() {
  const got: { draft: CommentDraft | null } = { draft: null }
  renderApp(<Comments drop={drop} me={me} onDraft={(d) => (got.draft = d)} />)
  return () => got.draft!
}

test('the box shows the draft it is given and writes to it', async () => {
  server()
  const draft = withDraft()
  const box = await screen.findByRole('textbox', { name: 'Add a comment' })
  act(() => {
    draft().setBody('Written elsewhere')
    draft().setChangeRequest(true)
  })
  expect(box).toHaveValue('Written elsewhere')
  expect(screen.getByRole('button', { name: 'Change request' })).toHaveAttribute('aria-pressed', 'true')
  await userEvent.type(box, ', then here')
  await waitFor(() => expect(draft().body).toBe('Written elsewhere, then here'))
  await userEvent.click(screen.getByRole('button', { name: 'Change request' }))
  await waitFor(() => expect(draft().changeRequest).toBe(false))
})

test('a reply draft set elsewhere is in the reply box when Reply is pressed', async () => {
  server()
  const draft = withDraft()
  const card = (await screen.findByText('Theirs')).closest('li')!
  act(() => draft().setReply('C2', 'Half a reply'))
  await userEvent.click(within(card).getByRole('button', { name: /^Reply to/ }))
  expect(await within(card).findByRole('textbox', { name: /^Reply to/ })).toHaveValue('Half a reply')
  // Left by Esc, what it holds goes back to the draft.
  await userEvent.type(within(card).getByRole('textbox', { name: /^Reply to/ }), ', more')
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(draft().replies.C2).toBe('Half a reply, more'))
})

test('a post clears the draft', async () => {
  server()
  const draft = withDraft()
  await userEvent.type(await screen.findByRole('textbox', { name: 'Add a comment' }), 'Posted from the panel')
  await userEvent.click(screen.getByRole('button', { name: 'Change request' }))
  await userEvent.click(screen.getByRole('button', { name: 'Post' }))
  await screen.findByText('Posted from the panel')
  await waitFor(() => expect(draft().body).toBe(''))
  expect(draft().changeRequest).toBe(false)
  expect(draft().picked).toEqual([])
})

// The draft outlives the thread's view: the panel can close, or show another tab, at any moment.
function Shown({ onDraft }: { onDraft: (d: CommentDraft) => void }) {
  const [show, setShow] = useState(true)
  const thread = useThread('lunch', undefined)
  const draft = useCommentDraft('lunch')
  useEffect(() => {
    onDraft(draft)
  })
  return (
    <>
      <button onClick={() => setShow((v) => !v)}>Toggle panel</button>
      {show && <CommentsView drop={drop} me={me} thread={thread} draft={draft} />}
    </>
  )
}

test('a post that lands after the thread is put away still clears the draft, so it cannot be posted twice', async () => {
  let release = () => {}
  server({ holdPost: new Promise<void>((r) => (release = r)) })
  const got: { draft: CommentDraft | null } = { draft: null }
  renderApp(<Shown onDraft={(d) => (got.draft = d)} />)
  await userEvent.type(await screen.findByRole('textbox', { name: 'Add a comment' }), 'Only once')
  await userEvent.click(screen.getByRole('button', { name: 'Post' }))
  fireEvent.click(screen.getByRole('button', { name: 'Toggle panel' }))
  expect(got.draft!.body).toBe('Only once')
  await act(async () => release())
  await waitFor(() => expect(got.draft!.body).toBe(''))
})

test('what is typed while a post is sending is kept when it lands', async () => {
  let release = () => {}
  server({ holdPost: new Promise<void>((r) => (release = r)) })
  const got: { draft: CommentDraft | null } = { draft: null }
  renderApp(<Shown onDraft={(d) => (got.draft = d)} />)
  const box = await screen.findByRole('textbox', { name: 'Add a comment' })
  await userEvent.type(box, 'First')
  await userEvent.click(screen.getByRole('button', { name: 'Post' }))
  await userEvent.type(box, ', and a second thought')
  await act(async () => release())
  await screen.findByText('First')
  // The posted words are gone, so they are not posted twice; what was added since is kept.
  await waitFor(() => expect(got.draft!.body).toBe(', and a second thought'))
})

test('a reply being typed is kept when the thread is put away without the box being closed', async () => {
  server()
  renderApp(<Shown onDraft={() => {}} />)
  const card = () => screen.findByText('Theirs').then((el) => el.closest('li')!)
  await userEvent.click(within(await card()).getByRole('button', { name: /^Reply to/ }))
  await userEvent.type(within(await card()).getByRole('textbox', { name: /^Reply to/ }), 'Half a reply')
  // As a tab does: the view goes on the press, before the box hears of any focus leaving.
  fireEvent.click(screen.getByRole('button', { name: 'Toggle panel' }))
  fireEvent.click(screen.getByRole('button', { name: 'Toggle panel' }))
  await userEvent.click(within(await card()).getByRole('button', { name: /^Reply to/ }))
  expect(within(await card()).getByRole('textbox', { name: /^Reply to/ })).toHaveValue('Half a reply')
})

test('a reply that lands late does not close the reply box opened since on another comment', async () => {
  let release = () => {}
  server({ holdPost: new Promise<void>((r) => (release = r)) })
  renderApp(<Comments drop={drop} me={me} />)
  const theirsCard = (await screen.findByText('Theirs')).closest('li')!
  await userEvent.click(within(theirsCard).getByRole('button', { name: /^Reply to/ }))
  await userEvent.type(within(theirsCard).getByRole('textbox', { name: /^Reply to/ }), 'On its way')
  await userEvent.click(within(theirsCard).getByRole('button', { name: 'Post reply' }))
  const mineCard = screen.getByText('Mine').closest('li')!
  await userEvent.click(within(mineCard).getByRole('button', { name: /^Reply to/ }))
  await userEvent.type(within(mineCard).getByRole('textbox', { name: /^Reply to/ }), 'Meanwhile')
  await act(async () => release())
  await screen.findByText('On its way')
  expect(within(screen.getByText('Mine').closest('li')!).getByRole('textbox', { name: /^Reply to/ })).toHaveValue('Meanwhile')
})

// The focus can be put back in the box without the box hearing of it, as when what had the focus
// goes away and the browser's own blur for it arrives late. A click on the box opens it all the same.
test('a click opens the comment box even when the focus is already in it', async () => {
  server()
  renderApp(<Comments drop={drop} me={me} />)
  const box = await screen.findByRole('textbox', { name: 'Add a comment' })
  box.focus()
  // The box is told the focus left, while it is in fact still there.
  fireEvent.blur(box)
  expect(box).toHaveFocus()
  expect(box).toHaveAttribute('rows', '1')
  await userEvent.click(box)
  expect(box).toHaveAttribute('rows', '3')
  expect(screen.getByRole('button', { name: 'Change request' })).toBeInTheDocument()
})
