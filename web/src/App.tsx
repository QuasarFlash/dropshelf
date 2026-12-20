import { Loader2, RefreshCw } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Navigate, Outlet, Route, Routes, useLocation, useNavigate, useParams } from 'react-router'
import { ApiError } from './api/client'
import { useAllBookmarks, useArchivedDrops, useInstance, useMe, useOwnDrops, useSharedDrops } from './api/queries'
import NotFound from './components/NotFound'
import { NotFoundShown } from './components/notFoundShown'
import SignInFrame, { StatusCircle } from './components/signin/SignInFrame'
import ConnectButton from './components/connect/ConnectButton'
import { OpenConnect } from './components/connect/openConnect'
import { DeployProvider } from './deploy/DeployProvider'
import Shell, { SidebarProvider } from './components/shell/Shell'
import { PAGES, type PageKey } from './components/shell/pages'
import Button from './components/ui/Button'
import { ToastProvider } from './components/ui/Toast'
import { TooltipProvider } from './components/ui/Tooltip'
import { rememberSession } from './lib/arrival'
import { isExpiring } from './lib/expiry'
import { meterOf, usageOf } from './lib/usage'
import AdminConnectors from './pages/AdminConnectors'
import AdminSettings from './pages/AdminSettings'
import AdminDrops from './pages/AdminDrops'
import AdminUsers from './pages/AdminUsers'
import Dashboard from './pages/Dashboard'
import PageRoute from './pages/PageRoute'
import Profile from './pages/Profile'
import SignedOut from './pages/SignedOut'
import Connections from './pages/Connections'

/**
 * whyNot turns a failed request into the failure screen's heading and line (design/components/sign-in.md,
 * Can't check). No answer at all and a 503 get sentences of their own, because neither is the
 * reader's doing and neither says the credential was rejected: on a 503 for who the reader is, they
 * are still signed in as far as anyone knows. Any other answer shows the problem document's detail,
 * which is written to be shown, or its title; a fetch's own error text never reaches the screen.
 */
function whyNot(error: Error, what: 'me' | 'instance'): { title: string; line: string } {
  if (!(error instanceof ApiError)) return { title: 'dropshelf didn’t answer', line: 'Check your connection, then try again.' }
  if (what === 'me') {
    if (error.status === 503) return { title: 'dropshelf can’t check your sign-in', line: 'You’re still signed in. The server didn’t answer, so try again in a moment.' }
    return { title: 'dropshelf can’t load right now', line: error.problem.detail || error.problem.title }
  }
  if (error.status === 503) return { title: 'dropshelf can’t load its settings', line: 'The server didn’t answer, so try again in a moment.' }
  return { title: 'dropshelf can’t load its settings', line: error.problem.detail || error.problem.title }
}

/**
 * signedOut is true for the one answer that means the session is gone. Both of the shell's requests
 * sit behind the same authenticator, so a session that ends between the two arrives as a 401 on
 * whichever answered second, and the reader still needs the sign-in screen. A 503 is never this: it
 * says the credential could not be checked, not that it was rejected, and offering to sign in would
 * send the reader round a loop that cannot end.
 */
function signedOut(error: Error | null): boolean {
  return error instanceof ApiError && error.status === 401
}

/**
 * Failure is the screen for an answer the reader can do nothing about except ask for it again: the
 * sign-in screen's frame with the empty state's circle at the top and Try again as its one action.
 * It never offers Sign in (see signedOut above).
 */
function Failure({ title, line, retrying, onRetry }: { title: string; line: string; retrying: boolean; onRetry: () => void }) {
  return (
    <SignInFrame
      alert
      hero={
        <StatusCircle>
          <RefreshCw />
        </StatusCircle>
      }
      title={title}
      line={line}
      action={
        <Button onClick={onRetry} disabled={retrying} className="w-full disabled:cursor-progress">
          {retrying ? (
            <>
              <Loader2 aria-hidden="true" className="animate-spin motion-reduce:animate-none" />
              Trying again…
            </>
          ) : (
            <>
              <RefreshCw aria-hidden="true" />
              Try again
            </>
          )}
        </Button>
      }
    />
  )
}

// The admin screens the router knows. Anything else under /admin is an address with nothing behind it.
const ADMIN_PATH = /^\/admin\/(?:(?:users|drops|settings)\/?|connectors(?:\/.*)?)$/

/**
 * crumbsFor names the page in the header's breadcrumb. Inside the viewer that is the page it opened
 * over, which the card put in the location state (PageRoute reads the same), or Home on a direct load.
 *
 * An admin address names Admin only for an admin. For anyone else it is Not found, exactly as an
 * address the router does not know, so the breadcrumb never says the address exists (AdminPage gives
 * them Not found for the same reason). missing is a page that found nothing behind its address after
 * asking the server, such as a profile of someone who is not there.
 */
function crumbsFor(location: { pathname: string; state: unknown }, admin: boolean, missing: boolean): string[] {
  if (missing) return ['Not found']
  const { pathname } = location
  const page = (Object.keys(PAGES) as PageKey[]).find((k) => PAGES[k].path === pathname)
  if (page) return [PAGES[page].title]
  if (pathname.startsWith('/drops/')) {
    const from = (location.state as { page?: PageKey } | null)?.page
    return [PAGES[from && from in PAGES ? from : 'home'].title, decodeURIComponent(pathname.split('/')[2] ?? '')]
  }
  if (pathname === '/connections' || pathname === '/connections/tokens') return ['Connections']
  if (pathname === '/connect') return ['Connect your agent']
  if (pathname.startsWith('/users/')) return ['Profile']
  if (admin && ADMIN_PATH.test(pathname)) return ['Admin']
  return ['Not found']
}

function AppShell() {
  const me = useMe()
  const instance = useInstance()
  const location = useLocation()
  // Whether the page on screen is a Not found the address alone could not tell (NotFoundShown).
  const [missing, setMissing] = useState(false)
  // Whether Connect your agent is open over the page on screen. Anything in the shell opens it
  // through OpenConnect, so it never leaves the page the reader is on.
  const [agent, setAgent] = useState(false)
  const navigate = useNavigate()
  const openAgent = useCallback(() => setAgent(true), [])
  // The whole listings every page reads: the reader's own drops feed My drops, Expiring soon and
  // the usage card; shared and bookmarks feed their pages and the counts. One read each, shared
  // through the query cache with the pages.
  const own = useOwnDrops(me.isSuccess)
  const archived = useArchivedDrops(me.isSuccess)
  const shared = useSharedDrops(me.isSuccess)
  const marks = useAllBookmarks(me.isSuccess)
  // Home has no count in the sidebar: it is every drop the reader can see, a number that says little.
  const counts = useMemo(() => {
    const now = new Date()
    const expiring = own.data?.filter((d) => isExpiring(d, now)).length
    return { mine: own.data?.length, archived: archived.data?.length, expiring, shared: shared.data?.length, bookmarks: marks.data?.length }
  }, [own.data, archived.data, shared.data, marks.data])
  const usage = useMemo(() => {
    if (!me.data || !instance.data) return null
    const bytes = archived.data?.reduce((total, d) => total + (d.archivedBytes ?? 0), 0)
    const limit = me.data.admin ? null : instance.data.limits.maxArchivedBytesPerUser ?? null
    return { ...usageOf(own.data ?? [], me.data), archive: bytes === undefined ? undefined : meterOf(bytes, limit) }
  }, [own.data, archived.data, instance.data, me.data])

  // Once the server has said who the reader is, a later 401 in this browser is a session that ended,
  // and the sign-in screen says so (lib/arrival.ts).
  useEffect(() => {
    if (me.isSuccess) rememberSession()
  }, [me.isSuccess])

  // One handler for both failures, so a page where neither request landed recovers in one click.
  const retry = () => {
    if (me.isError) void me.refetch()
    if (instance.isError) void instance.refetch()
  }
  if (signedOut(me.error) || signedOut(instance.error)) return <SignedOut />
  const retrying = me.isFetching || instance.isFetching
  if (me.isError) return <Failure {...whyNot(me.error, 'me')} retrying={retrying} onRetry={retry} />
  // The instance answer is where the retention presets, the custom-days ceiling, whether forever is
  // offered, the upload limits and the token lifetimes come from. A shell rendered without it would
  // put those forms up with missing bounds, and the reader would meet this failure as a form that
  // refuses a valid value rather than as something to act on, so it is an error here instead.
  if (instance.isError) {
    return <Failure {...whyNot(instance.error, 'instance')} retrying={retrying} onRetry={retry} />
  }
  if (me.isPending || instance.isPending || !usage) {
    return (
      <p role="status" className="p-8 text-muted-foreground">
        Loading
      </p>
    )
  }
  // /connect is the Connect dialog over Home, so existing links to the page keep working; closing it
  // there leaves that address behind.
  const connect = location.pathname === '/connect'
  const setConnect = (o: boolean) => {
    setAgent(o)
    if (!o && connect) void navigate('/')
  }
  return (
    <DeployProvider instance={instance.data} me={me.data}>
      <Shell
        me={me.data}
        instance={instance.data}
        counts={counts}
        usage={usage}
        crumbs={crumbsFor(location, me.data.admin, missing)}
        headerRight={<ConnectButton instance={instance.data} open={connect || agent} onOpenChange={setConnect} />}
      >
        <NotFoundShown.Provider value={setMissing}>
          <OpenConnect.Provider value={openAgent}>
            <Outlet context={{ me: me.data, instance: instance.data }} />
          </OpenConnect.Provider>
        </NotFoundShown.Provider>
      </Shell>
    </DeployProvider>
  )
}

/** UpdateRedirect sends the old update address to the drop, where a new version is uploaded from Versions. */
function UpdateRedirect() {
  const { slug = '' } = useParams()
  return <Navigate to={`/drops/${encodeURIComponent(slug)}#versions`} replace />
}

export default function App() {
  return (
    <TooltipProvider>
      <ToastProvider>
        <SidebarProvider>
          <Routes>
            <Route element={<AppShell />}>
              <Route index element={<PageRoute />} />
              <Route path="archived" element={<PageRoute />} />
              <Route path="mine" element={<PageRoute />} />
              {/* The old address of My drops keeps working. */}
              <Route path="yours" element={<Navigate to="/mine" replace />} />
              <Route path="expiring" element={<PageRoute />} />
              <Route path="shared" element={<PageRoute />} />
              <Route path="bookmarks" element={<PageRoute />} />
              {/* Tokens joined the Connections page; its old address still lands on their tab. */}
              <Route path="tokens" element={<Navigate to="/connections/tokens" replace />} />
              <Route path="connections" element={<Connections />} />
              <Route path="connections/tokens" element={<Connections />} />
              <Route path="connect" element={<Dashboard page="home" />} />
              <Route path="drops/:slug" element={<PageRoute />} />
              <Route path="drops/:slug/update" element={<UpdateRedirect />} />
              <Route path="users/:id" element={<Profile />} />
              <Route path="admin/users" element={<AdminUsers />} />
              <Route path="admin/drops" element={<AdminDrops />} />
              <Route path="admin/settings" element={<AdminSettings />} />
              <Route path="admin/connectors/*" element={<AdminConnectors />} />
              <Route path="*" element={<NotFound />} />
            </Route>
          </Routes>
        </SidebarProvider>
      </ToastProvider>
    </TooltipProvider>
  )
}
