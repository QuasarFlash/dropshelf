import { useQuery } from '@tanstack/react-query'
import { fireEvent, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import ReactionButtons from './ReactionButtons'
import { api } from '../../api/client'
import { keys, useDrop, useDrops } from '../../api/queries'
import { renderApp } from '../../test/render'
import type { Page, Drop, Social } from '../../api/types'

afterEach(() => vi.unstubAllGlobals())

const base: Omit<Drop, 'social'> = {
  name: null,
  description: null,
  slug: 'lunch',
  type: 'site',
  url: 'https://lunch.drop.example.com',
  owner: { id: 'A', email: 'a@example.com', name: 'Ada' },
  visibility: 'public', role: 'owner' as const,
  retention: '7d',
  expiresAt: null,
  currentDeploy: null,
  waitingVersion: null,
  createdAt: '',
  updatedAt: '',
}

type Call = { url: string; method: string; body: unknown; contentType: string | null }
type Refusal = { status: number; title: string; detail: string }

/**
 * server is the half of the API these buttons touch, holding the one social block every route it
 * answers is rendered from. The numbers it reports after a write are deliberately not numbers a
 * client could have guessed: a like takes the count to 7 and an unlike to 5, neither of which is two
 * plus or minus one, so a count on screen that matches them can only have come from here.
 *
 * refuseLike replaces the 204 on the PUT with a problem document, which is how the server says no to
 * a drop that has just turned private or to a member it will not take a reaction from.
 */
function server(social: Social, opts: { refuseLike?: Refusal; hold?: Promise<void> } = {}) {
  const calls: Call[] = []
  let state = social
  const drop = () => ({ ...base, social: state })
  const page = () => JSON.stringify({ items: [drop()] } satisfies Page<Drop>)
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input).replace(/^https?:\/\/[^/]+/, '').replace(/\?.*$/, '')
      const method = init?.method ?? 'GET'
      calls.push({ url, method, body: init?.body, contentType: (init?.headers as Record<string, string> | undefined)?.['Content-Type'] ?? null })
      if (method === 'GET') {
        if (url === '/api/v1/drops/lunch') return new Response(JSON.stringify(drop()))
        if (url === '/api/v1/drops') return new Response(page())
        if (url === '/api/v1/me/bookmarks') return new Response(page())
        if (url === '/api/v1/users/A/drops') return new Response(page())
      }
      if (url === '/api/v1/drops/lunch/like' && method === 'PUT') {
        await opts.hold
        if (opts.refuseLike) {
          return new Response(JSON.stringify({ type: 'about:blank', ...opts.refuseLike }), { status: opts.refuseLike.status })
        }
        state = { ...state, likes: 7, likedByMe: true }
        return new Response(null, { status: 204 })
      }
      if (url === '/api/v1/drops/lunch/like' && method === 'DELETE') {
        state = { ...state, likes: 5, likedByMe: false }
        return new Response(null, { status: 204 })
      }
      if (url === '/api/v1/drops/lunch/bookmark' && method === 'PUT') {
        state = { ...state, bookmarkedByMe: true, openChangeRequests: 0 }
        return new Response(null, { status: 204 })
      }
      if (url === '/api/v1/drops/lunch/bookmark' && method === 'DELETE') {
        state = { ...state, bookmarkedByMe: false, openChangeRequests: 0 }
        return new Response(null, { status: 204 })
      }
      return new Response(JSON.stringify({ title: 'Not found', status: 404 }), { status: 404 })
    }),
  )
  return calls
}

/**
 * Live mounts the buttons over the same read the dashboard itself uses, which is the point of the
 * harness: the drop the buttons render is whatever the last GET answered, so a count that appears
 * after a toggle is the server's and cannot be a guess the component made locally.
 */
function Live() {
  const drop = useDrop('lunch')
  return drop.data ? <ReactionButtons drop={drop.data} /> : <p>waiting</p>
}

const firstLikes = (p?: { pages: Page<Drop>[] } | Page<Drop>) => {
  const items = p === undefined ? [] : 'pages' in p ? p.pages.flatMap((q) => q.items) : p.items
  return items[0] === undefined ? 'unread' : String(items[0].social.likes)
}

/**
 * Everywhere mounts the same drop through all four caches a reaction has to move: the home list, the
 * drop's own page, the caller's bookmarks and a member's profile listing. The last two are subscribed
 * with the keys this module exports rather than through a hook, because the hooks that read them are
 * Task 6's; the key is what the invalidation matches on, and the key is what exists now.
 */
function Everywhere() {
  const one = useDrop('lunch')
  const list = useDrops(false, '')
  const marks = useQuery({ queryKey: keys.bookmarks, queryFn: () => api<Page<Drop>>('/api/v1/me/bookmarks') })
  const profile = useQuery({ queryKey: keys.userDrops('A', ''), queryFn: () => api<Page<Drop>>('/api/v1/users/A/drops') })
  return (
    <>
      {one.data ? <ReactionButtons drop={one.data} /> : <p>waiting</p>}
      <p>list {firstLikes(list.data)}</p>
      <p>bookmarks {firstLikes(marks.data)}</p>
      <p>profile {firstLikes(profile.data)}</p>
    </>
  )
}

const likeBtn = () => screen.getByRole('button', { name: /^Like(d)? lunch, / })
const markBtn = () => screen.getByRole('button', { name: /^Bookmark(ed)? lunch$/ })

const reads = (calls: Call[], path: string) => calls.filter((c) => c.url === path && c.method !== 'GET')

test('a like that is off is a bodyless PUT, and the count that follows is the server\'s own', async () => {
  const calls = server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')

  await userEvent.click(likeBtn())

  await vi.waitFor(() => expect(reads(calls, '/api/v1/drops/lunch/like')).toHaveLength(1))
  const put = reads(calls, '/api/v1/drops/lunch/like')[0]
  expect(put.method).toBe('PUT')
  // No body at all: the route takes none. The media type still has to be declared, because the CSRF
  // rule a session is checked by is about the method and not about whether anything was sent.
  expect(put.body).toBeUndefined()
  expect(put.contentType).toBe('application/json')

  // 7 is the server's number. An optimistic 2 + 1 would read 3 here, and a component that left the
  // count alone would read 2.
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^7$/))
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'true')
})

test('a like that is on is a DELETE, and the count that follows is the server\'s own', async () => {
  const calls = server({ likes: 2, comments: 0, likedByMe: true, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'true')

  await userEvent.click(likeBtn())

  await vi.waitFor(() => expect(reads(calls, '/api/v1/drops/lunch/like')).toHaveLength(1))
  const gone = reads(calls, '/api/v1/drops/lunch/like')[0]
  expect(gone.method).toBe('DELETE')
  expect(gone.body).toBeUndefined()
  // RFC 9110 ties a media type to content, and the middleware does not check a DELETE.
  expect(gone.contentType).toBeNull()

  // 5, not 1, which is what an optimistic subtraction would have shown.
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^5$/))
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')
})

test('a bookmark is a PUT then a DELETE, and it moves nothing anyone else can see', async () => {
  const calls = server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(markBtn()).toHaveAccessibleName('Bookmark lunch'))
  expect(markBtn()).toHaveAttribute('aria-pressed', 'false')

  await userEvent.click(markBtn())
  await vi.waitFor(() => expect(markBtn()).toHaveAttribute('aria-pressed', 'true'))
  expect(reads(calls, '/api/v1/drops/lunch/bookmark').map((c) => c.method)).toEqual(['PUT'])
  expect(reads(calls, '/api/v1/drops/lunch/bookmark')[0].body).toBeUndefined()
  expect(reads(calls, '/api/v1/drops/lunch/bookmark')[0].contentType).toBe('application/json')

  // The shared half of the drop is untouched by a bookmark: the like is still off and still says 2,
  // so nothing another member's screen shows has moved. Nothing was written to the like route either.
  expect(likeBtn()).toHaveTextContent(/^2$/)
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')
  expect(reads(calls, '/api/v1/drops/lunch/like')).toHaveLength(0)

  await vi.waitFor(() => expect(markBtn()).toBeEnabled())
  await userEvent.click(markBtn())
  await vi.waitFor(() => expect(markBtn()).toHaveAttribute('aria-pressed', 'false'))
  expect(reads(calls, '/api/v1/drops/lunch/bookmark').map((c) => c.method)).toEqual(['PUT', 'DELETE'])
  expect(likeBtn()).toHaveTextContent(/^2$/)
})

test('the bookmark carries no number, so it says nothing about anybody but the reader', () => {
  server({ likes: 2, comments: 3, likedByMe: false, bookmarkedByMe: true, openChangeRequests: 0 })
  // Rendered from a fixture rather than from the read, because the claim is about what the markup
  // can ever contain and not about a round trip.
  renderApp(<ReactionButtons drop={{ ...base, social: { likes: 2, comments: 3, likedByMe: false, bookmarkedByMe: true, openChangeRequests: 0 } }} />)
  // The viewer's bookmark is the icon alone: its words are its name and tooltip.
  expect(markBtn().textContent).toBe('')
  expect(markBtn()).toHaveAccessibleName('Bookmarked lunch')
  expect(markBtn().textContent).not.toMatch(/\d/)
  // The like's count is everyone's and is on screen, which is what makes the line above a claim
  // about the bookmark rather than about a component that prints no numbers at all.
  expect(likeBtn()).toHaveTextContent(/^2$/)
})

test('a like tells a screen reader the drop, the state and the count', () => {
  server({ likes: 1, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  const { rerender } = renderApp(<ReactionButtons drop={{ ...base, social: { likes: 1, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 } }} />)
  // The whole accessible name, which is what is announced: an aria-label replaces the visible text
  // rather than adding to it, so a name without the number would lose the number altogether.
  expect(screen.getByRole('button', { name: 'Like lunch, 1 like' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Bookmark lunch' })).toBeInTheDocument()

  rerender(<ReactionButtons drop={{ ...base, social: { likes: 12, comments: 0, likedByMe: true, bookmarkedByMe: true, openChangeRequests: 0 } }} />)
  expect(screen.getByRole('button', { name: 'Liked lunch, 12 likes' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Bookmarked lunch' })).toBeInTheDocument()
})

test('a refused like says why, and leaves the count where the server last put it', async () => {
  const calls = server(
    { likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 },
    { refuseLike: { status: 403, title: 'Forbidden', detail: 'You may not react to this drop.' } },
  )
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))

  await userEvent.click(likeBtn())

  // The server's own sentence, not a sentence written here.
  expect(await screen.findByRole('alert')).toHaveTextContent('You may not react to this drop.')
  // The request went out and was refused, so what is on screen is still the last thing the server
  // said about this drop: two likes, not liked, and the button ready to be pressed again.
  expect(reads(calls, '/api/v1/drops/lunch/like')).toHaveLength(1)
  expect(likeBtn()).toHaveTextContent(/^2$/)
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')
  expect(likeBtn()).toBeEnabled()
})

test('a like moves the count in every cache that holds the drop', async () => {
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Everywhere />)
  // All four caches start out agreeing, which is what makes the four assertions after the click a
  // claim about the invalidation rather than about four fixtures that happened to differ.
  await vi.waitFor(() => expect(screen.getByText('list 2')).toBeInTheDocument())
  expect(screen.getByText('bookmarks 2')).toBeInTheDocument()
  expect(screen.getByText('profile 2')).toBeInTheDocument()
  expect(likeBtn()).toHaveTextContent(/^2$/)

  await userEvent.click(likeBtn())

  // The home list, the bookmarks listing and a member's profile listing all carry whole drop
  // representations, so all three hold a like count and all three are now one behind.
  await vi.waitFor(() => expect(screen.getByText('list 7')).toBeInTheDocument())
  await vi.waitFor(() => expect(screen.getByText('bookmarks 7')).toBeInTheDocument())
  await vi.waitFor(() => expect(screen.getByText('profile 7')).toBeInTheDocument())
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^7$/))
})

const bloom = () => likeBtn().querySelector('[data-like-bloom]')
// jsdom has no AnimationEvent, so React listens for the prefixed name; send both.
const animationEnds = (el: Element) => {
  fireEvent.animationEnd(el)
  fireEvent(el, new Event('webkitAnimationEnd', { bubbles: true }))
}

const full = () => bloom()!.querySelector('[data-like-fill="full"]')!
const count = () => likeBtn().querySelector('span[aria-hidden="true"]:not([data-like-bloom])')!

test('pressing like blooms the heart once, and the bloom leaves when it has played', async () => {
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))
  // Nothing plays for a heart that is only being shown.
  expect(bloom()).toBeNull()

  await userEvent.click(likeBtn())

  // The drop, the pale front and the full colour, all decoration: none of it is read out, and none
  // of it is the count.
  expect(bloom()).not.toBeNull()
  expect(bloom()).toHaveAttribute('aria-hidden', 'true')
  expect(bloom()!.querySelector('[data-like-drop]')).not.toBeNull()
  expect(bloom()!.querySelectorAll('[data-like-fill]')).toHaveLength(2)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^7$/))
  // The count that answers the reader's own press rises into place.
  expect(count().className).toContain('reaction-rise')

  // The server has said yes, but the colour is still spreading: no fade yet. The drop and the pale
  // front finishing change nothing; the full colour finishing does.
  animationEnds(bloom()!.querySelector('[data-like-drop]')!)
  animationEnds(bloom()!.querySelector('[data-like-fill="pale"]')!)
  expect(bloom()).not.toHaveAttribute('data-landed')
  animationEnds(full())
  expect(bloom()).toHaveAttribute('data-landed')
  // The fade is the bloom's own animation, and its end is the end.
  animationEnds(bloom()!)
  expect(bloom()).toBeNull()
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'true')
})

test('a slow answer leaves the colour in place: the bloom fades only once the like has landed', async () => {
  let answer = () => {}
  const hold = new Promise<void>((r) => (answer = r))
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 }, { hold })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))

  await userEvent.click(likeBtn())
  // The colour has spread and the server has said nothing yet. A fade now would show an empty heart.
  animationEnds(full())
  expect(bloom()).not.toBeNull()
  expect(bloom()).not.toHaveAttribute('data-landed')
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')
  // The button waits for the answer, and the bloom is not dimmed while it does.
  expect(likeBtn()).toBeDisabled()
  expect(likeBtn().className).toContain('disabled:opacity-100!')

  answer()
  await vi.waitFor(() => expect(likeBtn()).toHaveAttribute('aria-pressed', 'true'))
  expect(bloom()).toHaveAttribute('data-landed')
  animationEnds(bloom()!)
  expect(bloom()).toBeNull()
})

test('a count that somebody else moved does not rise', async () => {
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  const social = { likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 }
  const { rerender } = renderApp(<ReactionButtons drop={{ ...base, social }} />)
  expect(count().className).not.toContain('reaction-rise')

  // A refetch brings a colleague's like. The reader pressed nothing, so nothing moves.
  rerender(<ReactionButtons drop={{ ...base, social: { ...social, likes: 3 } }} />)
  expect(likeBtn()).toHaveTextContent(/^3$/)
  expect(count().className).not.toContain('reaction-rise')
})

test('after the reader\'s own like has risen, a later change by somebody else does not', async () => {
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  function Both({ extra }: { extra: number }) {
    const drop = useDrop('lunch')
    return drop.data ? <ReactionButtons drop={{ ...drop.data, social: { ...drop.data.social, likes: drop.data.social.likes + extra } }} /> : <p>waiting</p>
  }
  const { rerender } = renderApp(<Both extra={0} />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))
  await userEvent.click(likeBtn())
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^7$/))
  expect(count().className).toContain('reaction-rise')

  rerender(<Both extra={1} />)
  expect(likeBtn()).toHaveTextContent(/^8$/)
  expect(count().className).not.toContain('reaction-rise')
})

test('with reduced motion a like starts no bloom at all', async () => {
  vi.stubGlobal('matchMedia', (q: string) => ({ matches: q.includes('prefers-reduced-motion'), addEventListener: () => {}, removeEventListener: () => {} }))
  server({ likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))

  await userEvent.click(likeBtn())

  expect(bloom()).toBeNull()
  await vi.waitFor(() => expect(likeBtn()).toHaveAttribute('aria-pressed', 'true'))
  expect(bloom()).toBeNull()
})

test('a heart that arrives liked, and a like being taken back, do not bloom', async () => {
  server({ likes: 2, comments: 0, likedByMe: true, bookmarkedByMe: false, openChangeRequests: 0 })
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))
  expect(bloom()).toBeNull()

  await userEvent.click(likeBtn())

  expect(bloom()).toBeNull()
  await vi.waitFor(() => expect(likeBtn()).toHaveAttribute('aria-pressed', 'false'))
  expect(bloom()).toBeNull()
})

test('a refused like takes its bloom back', async () => {
  server(
    { likes: 2, comments: 0, likedByMe: false, bookmarkedByMe: false, openChangeRequests: 0 },
    { refuseLike: { status: 403, title: 'Forbidden', detail: 'You may not react to this drop.' } },
  )
  renderApp(<Live />)
  await vi.waitFor(() => expect(likeBtn()).toHaveTextContent(/^2$/))

  await userEvent.click(likeBtn())

  expect(await screen.findByRole('alert')).toBeInTheDocument()
  // The heart was never filled by the server, so nothing may go on saying it was.
  expect(bloom()).toBeNull()
  expect(likeBtn()).toHaveAttribute('aria-pressed', 'false')
})
