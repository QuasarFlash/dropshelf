package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/diskcache"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/picture"
	"github.com/dropshelf/dropshelf/internal/store"
)

// errNoPrincipal is what the visitor branch reports when a VisitorAuth answers with neither a
// principal nor an error. It is deliberately not auth.ErrUnauthenticated: no credential was
// rejected, the implementation broke its contract, and a boundary that turns a refusal into a login
// challenge must not be told this was one. It mirrors auth.Require's guard on the control plane.
var errNoPrincipal = errors.New("serve: visitor authenticator returned no principal and no error")

// VisitorAuth authenticates a drop visitor; Challenge answers when Authenticate fails. Authenticate
// must return a principal or an error, never neither. It may write a renewed cookie to w and must
// write nothing else. StreamCheck re-decides, on an open stream's heartbeat, the credential of the
// request that opened it (design section 8.6, step 1); opened is the principal Authenticate gave that
// request, so the stream is judged on that credential and no other the browser also carries.
type VisitorAuth interface {
	Authenticate(w http.ResponseWriter, r *http.Request) (*auth.Principal, error)
	Challenge(w http.ResponseWriter, r *http.Request)
	StreamCheck(ctx context.Context, r *http.Request, opened *auth.Principal, now time.Time) StreamVerdict
}

// StreamVerdict is what a heartbeat's check decides about an open stream.
type StreamVerdict int

const (
	StreamKeep        StreamVerdict = iota // write the heartbeat
	StreamRenew                            // close without reset: the reconnect renews the cookie
	StreamRefuse                           // write reset, close
	StreamUnavailable                      // close without reset: the store did not answer
)

// OpenVisitor adapts an always-succeeding Authenticator. Challenge is never reached but answers 401 for safety.
type OpenVisitor struct{ Auth auth.Authenticator }

func (o OpenVisitor) Authenticate(_ http.ResponseWriter, r *http.Request) (*auth.Principal, error) {
	return o.Auth.Authenticate(r)
}

// StreamCheck keeps every stream: the one local user of auth.provider none has no credential to
// lapse. The drop's own checks still run on every heartbeat.
func (o OpenVisitor) StreamCheck(context.Context, *http.Request, *auth.Principal, time.Time) StreamVerdict {
	return StreamKeep
}

// Challenge answers as a page rather than a browser error string, like every other answer a drop
// host gives: whoever met it would be a person who followed a link. It offers no dashboard link and
// no login URL, because OpenVisitor is built only for auth.provider none, which has neither: it is
// handed an authenticator and nothing else.
func (o OpenVisitor) Challenge(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Referrer-Policy", referrerPolicy)
	RenderError(w, ErrorData{Status: http.StatusUnauthorized, Title: "Sign-in required",
		Detail: "This drop is private, and this server has no sign-in page to send you to."})
}

// Config is what the drop host is told about itself. MaxObjectBytes is the threshold above which an
// object streams from the bucket on every request rather than being cached; the cache's own bound is
// the cache's, set where it is built.
type Config struct {
	DashboardURL   string
	MaxObjectBytes int64
}

// DropReader is the store access a drop host needs beyond its slug cache: one drop's row, read by
// id, and that drop's newest deploy. Both answers come from the store and neither is cached, because
// the only branch that reads them is the branch where a cached row is what put the truth out of
// reach. See dropAtOneMoment for the rule they are read under.
//
// Drop answers for a soft-deleted row rather than hiding it, since a drop deleted since this replica
// cached its row is an answer and not an absence, and returns store.ErrNotFound only when the row is
// gone. NewestDeploy returns store.ErrNotFound when the drop has no deploy at all. Neither may
// return a nil value with a nil error.
type DropReader interface {
	Drop(ctx context.Context, dropID string) (*store.Drop, error)
	NewestDeploy(ctx context.Context, dropID string) (*store.Deploy, error)
	// DeployByVersion reads one of this drop's deploys by its number within the drop, for the check a
	// version's own host makes. store.ErrNotFound when that drop has no such version. The lookup is
	// scoped to the drop rather than filtered afterwards, so a version of another drop cannot be
	// reached through this drop's name at all: a version number means nothing outside its drop.
	DeployByVersion(ctx context.Context, dropID string, version int) (*store.Deploy, error)
}

// StoreDropReader is the one implementation of DropReader, over the metadata store. internal/server
// wires it and this package's own tests use it, so there is no second copy of the newest-deploy
// selection able to drift away from the one that decides which page a visitor sees.
type StoreDropReader struct {
	drops   store.DropRepo
	deploys store.DeployRepo
}

// NewStoreDropReader is the only way to build one, so no two callers can wire two behaviours.
func NewStoreDropReader(st store.Store) StoreDropReader {
	return StoreDropReader{drops: st.Drops(), deploys: st.Deploys()}
}

// Drop reads the row by primary key. Drops().Get answers for a soft-deleted row, which the lookup
// behind the slug cache does too, so the two see the same lifecycle states.
func (s StoreDropReader) Drop(ctx context.Context, dropID string) (*store.Drop, error) {
	return s.drops.Get(ctx, dropID)
}

// NewestDeploy answers with the drop's newest deploy. ListByDrop is ordered newest first over the
// deploys_drop_version(drop_id, version) index and carries no LIMIT, so this reads and decodes
// every deploy of the drop and keeps the first. That is affordable because of what a drop is on
// this branch, one or two deploys, and not because of the query: a drop with a long redeploy
// history would want a newest-only lookup in the store rather than this loop over all of it.
func (s StoreDropReader) NewestDeploy(ctx context.Context, dropID string) (*store.Deploy, error) {
	deps, err := s.deploys.ListByDrop(ctx, dropID)
	if err != nil {
		return nil, err
	}
	if len(deps) == 0 {
		return nil, store.ErrNotFound
	}
	return &deps[0], nil
}

// DeployByVersion reads one of a drop's deploys by its number within that drop, which is what a
// version's own host is checked against. It is never cached: the check has to see a purge or a
// status change the moment it lands, and it runs only on requests to a version's own host, which is
// owner traffic.
func (s StoreDropReader) DeployByVersion(ctx context.Context, dropID string, version int) (*store.Deploy, error) {
	return s.deploys.DeployByVersion(ctx, dropID, version)
}

// Handler serves drop hosts.
type Handler struct {
	cfg       Config
	framing   string // the Content-Security-Policy every answer carries, from frameAncestors
	drops     *SlugCache
	manifests *ManifestCache
	rows      DropReader
	access    Access
	cache     *diskcache.Cache
	blob      blob.Store
	visitor   VisitorAuth
	now       func() time.Time
	metrics   *obs.Metrics
	log       *slog.Logger
	// platform serves the routes under PlatformPrefix; nil serves none of them but the script's 404.
	platform *Platform
	// asks makes the no-access page's ask for access; nil offers none (SetAsks). scheme is the drop
	// hosts' own, which a post from a drop's page names in its Origin.
	asks   Asks
	scheme string

	// fresh memoises the uncached drop rows the stream checks read, for freshTTL, so a tick's worth
	// of streams of one drop share one read.
	freshMu  sync.Mutex
	fresh    map[string]freshEntry
	freshTTL time.Duration
}

// New builds the drop host. Every argument is required, rows included: without it the holding page
// would be back to guessing which state a drop with nothing serving is in. The cache is built by the
// caller because its directory is a deployment concern, and because a cache that cannot be created is
// a startup failure the caller has to report.
func New(cfg Config, drops *SlugCache, manifests *ManifestCache, rows DropReader, access Access, cache *diskcache.Cache, b blob.Store, visitor VisitorAuth, now func() time.Time, m *obs.Metrics, log *slog.Logger, plat *Platform) *Handler {
	h := &Handler{cfg: cfg, framing: frameAncestors(cfg.DashboardURL), drops: drops, manifests: manifests, rows: rows, access: access, cache: cache, blob: b, visitor: visitor, now: now, metrics: m, log: quietCancel(log), platform: plat, freshTTL: time.Second}
	h.scheme = "https"
	if plat != nil {
		h.scheme = plat.scheme
	} else if u, err := url.Parse(cfg.DashboardURL); err == nil && u.Scheme != "" {
		h.scheme = u.Scheme
	}
	if plat != nil {
		plat.Blob = b
		// Files obey the threshold site objects do: a large one streams from the bucket every time.
		plat.OpenFile = func(ctx context.Context, key string, size int64, sha string) (io.ReadSeekCloser, error) {
			if size > cfg.MaxObjectBytes {
				return nil, diskcache.ErrCache
			}
			return h.cachedFile(ctx, key, deploy.FileEntry{Size: size, SHA256: sha})
		}
	}
	return h
}

// signInRequired answers a request with no credential this drop accepts. A script cannot follow a
// login redirect or read a page, so a platform path that is not a navigation is answered with a
// problem (design section 5.1); a navigation still gets the visitor's own challenge, the login
// redirect.
func (h *Handler) signInRequired(w http.ResponseWriter, r *http.Request, platformPath bool) {
	if platformPath && !isNavigation(r) {
		WriteProblem(w, r, http.StatusUnauthorized, "Sign-in required", "Open the drop in a browser tab to sign in, then retry")
		return
	}
	h.visitor.Challenge(w, r)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// First, so no answer goes out without it; an answer with a policy of its own (a visitor's
	// uploaded file) replaces it with one at least as strict.
	w.Header().Set("Content-Security-Policy", h.framing)
	// The script is the one drop-host path served without a credential: it is fetched by a page that
	// already has one, and a 401 there would only hide the login.
	if r.URL.Path == ScriptPath {
		if h.platform == nil {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		h.platform.serveScript(w, r)
		return
	}
	// The pin script is the same: no credential, and served with the platform APIs off too, since the
	// viewer's pins do not depend on them (design 2026-10-24 section 6.1).
	if r.URL.Path == PinsPath {
		h.servePinsScript(w, r)
		return
	}
	// The fonts the drop host's own pages are drawn in: no credential either, since the sign-in page
	// asks for them too.
	if strings.HasPrefix(r.URL.Path, FontsPrefix) {
		h.serveFont(w, r)
		return
	}
	platformPath := strings.HasPrefix(r.URL.Path, PlatformPrefix)
	if platformPath {
		// Every platform answer is uncacheable, the refusals written before dispatch included: a 404
		// for a private or deleted drop must not outlive a grant or a restore. The avatar route
		// replaces it with its own year-long private cache.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	if !platformPath && r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.Header().Set("Referrer-Policy", referrerPolicy)
		RenderError(w, ErrorData{Status: http.StatusMethodNotAllowed, Title: "Method not allowed",
			Detail: "This drop answers GET and HEAD requests only.", DashboardURL: h.cfg.DashboardURL})
		return
	}
	// Step 1: authenticate before anything reveals whether the slug exists. Only a refused credential
	// is answered with the challenge. Anything else is the authenticator failing to reach its store,
	// and sending an already signed-in visitor to the identity provider over a database blip is a
	// round trip that ends back here; a drop host says 503 for its other dependency failures and says
	// it here too.
	p, err := h.visitor.Authenticate(w, r)
	if err == nil && p == nil {
		// A nil principal with a nil error breaks the contract above. Treating it as authenticated
		// would serve the drop to nobody, so it takes the failure path rather than the challenge.
		err = errNoPrincipal
	}
	if err != nil {
		if !errors.Is(err, auth.ErrUnauthenticated) {
			// This boundary owns the line, and it is the only one: a VisitorAuth reports its failure by
			// returning it, not by logging it as well, or an outage would be two entries per request at
			// two different levels. The level is auth.LogLevelFor's, because an ordinary visitor
			// hanging up mid-request arrives here through this very branch, and an error per disconnect
			// buries the failures an operator has to act on. Every VisitorAuth is covered by putting it
			// here, including the bearer path underneath CookieVisitor.
			h.log.Log(r.Context(), auth.LogLevelFor(err), "visitor authentication failed", "host", r.Host, "error", err)
			h.unavailableFor(w, r, platformPath)
			return
		}
		// A script cannot follow a login redirect or read a page, so a platform path that is not a
		// navigation is answered with a problem (design section 5.1); a navigation still gets the
		// visitor's own challenge, the login redirect.
		h.signInRequired(w, r, platformPath)
		return
	}
	slug := SlugFromContext(r.Context())
	now := h.now()

	// Step 2: resolve the drop.
	// The access request endpoint never serves content. It reads the row
	// again before writing, including when the member clicked a stale button.
	ask := r.URL.Path == AccessRequestPath && p.DropID == ""
	ordinary := !platformPath && PreviewVersionFromContext(r.Context()) == 0 && p.DropID == ""
	drop, err := h.drops.resolve(r.Context(), slug, !ask, ordinary)
	// A browser link's session is good for one drop, named by id so a rename keeps it and a new drop
	// under the old name does not inherit it (design 2026-11-29). On any other name, known or not, it is
	// no credential at all: this sits before the visibility check and the unknown-name page, so the
	// session learns nothing about which names exist.
	if p.DropID != "" && (errors.Is(err, store.ErrNotFound) || (err == nil && (drop.ID != p.DropID || drop.ArchivedAt != nil || drop.ArchiveGeneration != p.ArchiveGeneration))) {
		h.signInRequired(w, r, platformPath)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		if platformPath {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "unknown", DashboardURL: h.cfg.DashboardURL})
		return
	}
	if err != nil {
		h.log.Error("drop lookup failed", "slug", slug, "error", err)
		h.unavailableFor(w, r, platformPath)
		return
	}

	// Visibility (design 2026-09-14 section 5.4). A visitor who may not see the drop is refused by
	// refuseView, which names the owner to a member and tells a principal with no user id what an
	// unknown name is told, so nothing about which names exist can leak that way (D22). This runs on
	// the cached row, which a visibility change invalidates through OnChange; grants are never cached.
	//
	// It sits ahead of answerFromRow rather than behind it, which is where the brief put it: the
	// pages that branch writes are about a drop that exists, they name a deletion and the day it
	// happened, and giving one of them to a stranger would say a private name is taken. Everything
	// below it, the holding page, the manifest, the object cache and every header drawn from the
	// deploy, is out of reach for the same reason. Nothing above it reads the drop: the authenticator
	// runs on the request alone and the slug lookup answers the same 404 for an unknown name.
	visible, err := h.access.CanView(r.Context(), p.UserID, drop)
	if err != nil {
		h.log.Error("drop access could not be decided", "slug", slug, "user", p.UserID, "error", err)
		h.unavailableFor(w, r, platformPath)
		return
	}
	if drop.ArchivedAt == nil && r.URL.Path == AccessRequestPath && h.answerAsk(w, r, p, drop, visible, now) {
		return
	}
	if !visible {
		if platformPath {
			// The static branch's answer as a problem: a private name is not confirmed to exist.
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		h.refuseView(r, w, slug, p, drop)
		return
	}
	if strings.HasPrefix(r.URL.Path, PlatformPrefix) {
		if drop.ArchivedAt != nil {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		h.servePlatform(w, r, p, slug, drop, now)
		return
	}

	if drop.ArchivedAt != nil && PreviewVersionFromContext(r.Context()) != 0 {
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "unknown"})
		return
	}
	if h.answerFromRow(w, r, slug, drop, now) {
		return
	}

	// The deploy this request serves is the live one unless the host names a version, which only a
	// version's own address does. A drop's own address carries nothing that could say otherwise, so
	// it serves what is live and nothing an editor did earlier can change that. The preview is
	// decided before the nothing-serving branch so that a draft on a drop that has never published
	// can still be looked at.
	//
	// It does not weaken either visibility check. Only an editor (owner, editor grant, admin) previews,
	// and CanEdit implies CanView (internal/access pins it on every visibility), so nobody sees through
	// a version's host what they would be refused without it. The row the editor is judged on is the
	// cached one, which is the row ServeHTTP's own check used; the
	// deploy the host names is re-read from the store on every request, so a purge or a foreign
	// deploy is caught at once. When a preview is running the nothing-serving branch is skipped and
	// with it the re-read row's own check, which is sound for the same reason: editing a drop does
	// not depend on the fields that branch re-reads, and nothing but an editor gets past
	// hostPreview.
	deployID, goOn := h.hostPreview(w, r, p.UserID, slug, drop)
	if !goOn {
		return
	}
	previewing := deployID != ""
	if !previewing {
		if drop.CurrentDeployID == nil {
			// The one state a row does not settle on its own. nothingServing establishes it from two
			// observations of its own and answers, or hands back the row it read when that row is further
			// along than the cached one. What comes back has a deploy serving and is neither deleted nor
			// expired, which is why the steps below can read it the way they read any other live row.
			drop = h.nothingServing(w, r, slug, drop.ID, p, now)
			if drop == nil {
				return
			}
		}
		deployID = *drop.CurrentDeployID
	}

	// Step 3: manifest.
	m, err := h.manifests.Get(r.Context(), drop.ID, deployID)
	if err != nil {
		h.log.Error("manifest fetch failed", "slug", slug, "deploy", deployID, "error", err)
		h.unavailable(w)
		return
	}

	// Step 4: resolve the path. Resolve needs both forms, the decoded one to match the manifest and
	// the raw one to spot an encoded slash, which decoding would erase.
	res := Resolve(m, r.URL.Path, r.URL.RawPath)
	if res.Redirect != "" {
		// Redirect is a decoded manifest path, and an entry name may legally hold a "?", a "#", a
		// space or a "%". Written raw into Location, "/a?b/" would reach the browser as the path
		// "/a" with the query "b/", so the path is escaped before the real query is appended.
		loc := (&url.URL{Path: res.Redirect}).EscapedPath()
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		// http.Redirect writes a short HTML body of its own, so the redirect is a drop-host response
		// like any other and carries the same ban on sniffing.
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// A redirect is drawn from the previewed manifest like any other answer, so it carries the
		// preview's headers too: another version may not redirect this path at all.
		if previewing {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Dropshelf-Preview", deployID)
		}
		http.Redirect(w, r, loc, http.StatusFound)
		return
	}
	if res.Path == "" {
		// The page says only that this drop has no such path, so there is no version-specific content
		// on it and RenderNotFound's private, no-cache is what it keeps. The preview header is still
		// set, because which paths exist is the previewed version's answer and not the live one's.
		if previewing {
			w.Header().Set("X-Dropshelf-Preview", deployID)
		}
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "path", DashboardURL: h.cfg.DashboardURL})
		return
	}

	// Steps 5 and 6: headers, preconditions, body.
	key := deploy.ObjectKey(drop.ID, deployID, res.Path)
	etag := `"` + res.Entry.SHA256 + `"`
	hdr := w.Header()
	// Setting the type from the manifest is what keeps ServeContent from sniffing, and a sniff would
	// cost an extra Get through the range reader.
	hdr.Set("Content-Type", res.Entry.ContentType)
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "private, no-cache")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", referrerPolicy)
	// A previewed body is one person's view of a version nobody else is being shown, so it is never
	// stored, not even by that person's own browser, and it names the version it came from. These
	// lines are here rather than in each branch below because every answer that follows, the 304, the
	// custom 404 and the object itself, is drawn from the previewed manifest and needs both.
	if previewing {
		hdr.Set("Cache-Control", "private, no-store")
		hdr.Set("X-Dropshelf-Preview", deployID)
	}

	if res.Custom404 {
		h.serveCustom404(w, r, key, res.Entry)
		return
	}
	// A page may be answered with the pin script added, so every page says which header decides it,
	// and a framed one is answered by servePinned (design 2026-10-24 section 6.1).
	if isHTML(res.Entry.ContentType) {
		hdr.Add("Vary", "Sec-Fetch-Dest")
		if wantsPins(r, previewing, h.cfg.DashboardURL) && h.servePinned(w, r, key, res.Entry, etag) {
			return
		}
	}
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	modTime := drop.UpdatedAt
	if res.Entry.Size <= h.cfg.MaxObjectBytes {
		f, err := h.cachedFile(r.Context(), key, res.Entry)
		if err == nil {
			// A read-only file out of the cache; its close reports nothing about the bytes sent.
			defer func() { _ = f.Close() }()
			http.ServeContent(w, r, "", modTime, f)
			return
		}
		if !errors.Is(err, diskcache.ErrCache) {
			h.objectError(w, key, err)
			return
		}
		// The cache failed and said so. The bytes are still in the bucket, and the streaming branch
		// below reads them from there: a broken cache volume makes this replica slower, not wrong.
	}
	// The manifest is the authority for size, so the reader never needs a Head to learn it.
	rd := blob.NewRangeReader(r.Context(), h.blob, key, res.Entry.Size)
	// RangeReader.Close only releases the read-only body it holds and always reports nil.
	defer func() { _ = rd.Close() }()
	http.ServeContent(w, r, "", modTime, rd)
}

// referrerPolicy is sent on every drop-host response that has a body of its own.
const referrerPolicy = "strict-origin-when-cross-origin"

// notFoundPage and publishingPage render the branded pages with the one header pages.go does not set.
// The policy belongs to the drop host rather than to the templates, so it is applied here and
// pages.go stays a renderer that any caller can use.
func (h *Handler) notFoundPage(w http.ResponseWriter, d NotFoundData) {
	w.Header().Set("Referrer-Policy", referrerPolicy)
	RenderNotFound(w, http.StatusNotFound, d)
}

// refuseView writes the page a visitor who may not view the drop is owed, and it is the only place
// that decides which one, so the two checks that call it cannot drift apart.
//
// A principal carrying no user id is told exactly what an unknown name is told, byte for byte, which
// is D22 as it was written. That branch is defence in depth rather than the visitor a person meets:
// ServeHTTP authenticates before the slug is resolved, so CookieVisitor challenges a visitor with no
// credential long before this, and the none provider authenticates everyone as the local admin. What
// can still arrive here is an authenticator that admits a principal with no id, which internal/access
// calls nobody, and nobody must not be able to learn from this page that a name is taken.
//
// A signed-in visitor is told that the drop exists and that they may not open it. That is not a leak
// of anything they could not already establish: every API route sits behind auth.Require, the
// availability check included, so a member can already learn from the dashboard that a private
// drop's name is taken (design 2026-09-14, 5.1 and D22). Who owns it they are not told (2026-12-06):
// that is a fact about the drop, and the ask reaches the owner without the visitor knowing who that
// is. The page shows the drop's picture and its address, both drawn from the address alone.
//
// The page offers the ask to whoever mayAsk lets ask, and shows it as made while their ask stands. A
// store that cannot say whether it stands is not allowed to cost the visitor the page either: the
// button is offered, and asking again is harmless.
func (h *Handler) refuseView(r *http.Request, w http.ResponseWriter, slug string, p *auth.Principal, drop *store.Drop) {
	ctx := r.Context()
	userID := p.UserID
	// A private drop is answered as unknown to everyone it refuses: there is no owner to ask, since
	// asking cannot help while it is private (design 2026-10-18 section 4).
	if userID == "" || drop.Visibility == store.VisibilityPrivate {
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "unknown", DashboardURL: h.cfg.DashboardURL})
		return
	}
	d := NotFoundData{Slug: slug, Reason: "restricted", DashboardURL: h.cfg.DashboardURL,
		Picture: picture.SVG(slug), HostRest: hostRest(slug, r.Host)}
	if h.mayAsk(p, drop, h.now()) {
		d.CanAsk = true
		asked, err := h.asks.Asked(ctx, drop, userID)
		if err != nil {
			h.log.Error("whether an ask stands could not be read", "slug", slug, "drop", drop.ID, "error", err)
		}
		d.Asked = asked && err == nil
	}
	h.notFoundPage(w, d)
}

func (h *Handler) publishingPage(w http.ResponseWriter, d PublishingData) {
	w.Header().Set("Referrer-Policy", referrerPolicy)
	RenderPublishing(w, d)
}

// expired reports whether the row's retention window has closed as of now.
func expired(drop *store.Drop, now time.Time) bool {
	return drop.ExpiresAt != nil && !now.Before(*drop.ExpiresAt)
}

// rowSettles reports whether a drop row decides a request without the deploys being consulted: it is
// soft-deleted or expired, which answerFromRow writes, or it has a deploy serving, which is served.
// A live row with nothing serving is the only row that needs a second observation, and it is what
// sends a request into nothingServing.
func rowSettles(drop *store.Drop, now time.Time) bool {
	return drop.ArchivedAt != nil || drop.DeletedAt != nil || expired(drop, now) || drop.CurrentDeployID != nil
}

// answerFromRow writes the answer a drop row gives on its own and reports whether it gave one. A
// soft-deleted row and an expired one each say everything a visitor is owed, and neither claim
// depends on anything outside the row.
//
// Both rows a request can be decided by go through it: the one the slug cache answered with, and the
// one nothingServing re-read from the store. A row is judged by its own state that way, never by
// another row's, which is the same rule the pairing below is built on.
func (h *Handler) answerFromRow(w http.ResponseWriter, r *http.Request, slug string, drop *store.Drop, now time.Time) bool {
	switch {
	case drop.DeletedAt != nil:
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: reasonOf(drop.DeletedReason),
			When: drop.DeletedAt.Format(time.RFC1123), DashboardURL: h.cfg.DashboardURL})
		return true
	case drop.ArchivedAt != nil:
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "archived", DraftOnly: drop.CurrentDeployID == nil, Picture: picture.SVG(slug), HostRest: hostRest(slug, r.Host)})
		return true
	case expired(drop, now):
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "expired",
			When: drop.ExpiresAt.Format(time.RFC1123), DashboardURL: h.cfg.DashboardURL})
		return true
	}
	return false
}

// dropMoment is the pair of observations every answer below is drawn from: one drop's row and that
// drop's newest deploy, read so that both were true at the same moment. newest is nil when the drop
// has no deploy at all, which is an answer rather than a failure.
type dropMoment struct {
	row    *store.Drop
	newest *store.Deploy
}

// dropAtOneMoment reads that pair, and it is the whole rule this branch exists to keep:
//
//	an answer about a drop may only combine observations that were true at the same moment.
//
// Two observations decide what a visitor of a drop with nothing serving is owed, and the row a
// request arrives here with is not one of them: it comes from the slug cache and may be up to that
// cache's TTL behind the store. Pair that row with a deploy read now and the pair describes a
// moment that never existed. A first deploy goes live on another replica, a redeploy fails behind
// it, and this replica pairs a stale "nothing is serving" with a fresh "the newest deploy failed" and
// tells the visitor of a live drop that nothing was ever published, on a page that carries no
// refresh and so never corrects itself.
//
// So both observations are re-read here, past the cache, and the order of the two reads is what
// makes them agree. It is not interchangeable:
//
//   - The newest deploy is read first and the row second, which is sound because
//     drops.current_deploy_id goes from null to a deploy id once and is never written back to null
//     while the row lives. What holds that up is the store's API rather than the deploy path's own
//     care: store.DropRepo.SetCurrentDeploy is the only method that writes the column, it names that
//     column and updated_at and carries nothing else, and its one caller is the swap in
//     internal/deploy, which two paths reach: the flip at the end of an upload, and the publish of a
//     kept version. Both pass the id of a deploy they have just made live, so the column moves from
//     one version's id to another's, an older version's included, and never back to null. A drop has
//     at most one pending deploy at a time, so one flip is serialised against the next. Every other write to a
//     drop row is field-scoped too and does not carry the column: retention goes through
//     SetRetention, and the lifecycle columns belong to SoftDelete, SoftDeleteUnpublished,
//     ClaimExpired and ClaimForPurge. So a row that says nothing is serving when it is read said the
//     same at every earlier moment, the deploy read above included. Read the other way round the
//     pair guarantees nothing, because a first deploy can go live and a redeploy fail in the gap
//     between the two reads, which is exactly the race above.
//
//     This was not always true, and the earlier version of this comment claimed it from the deploy
//     path alone. The retention change in internal/api read a drop row, decoded a request body off
//     the network and wrote the row back whole, so a flip inside that window was reverted and the
//     column did go back to null on a published drop. The flip itself then wrote the row whole from
//     a copy it re-read inside its own transaction, which on Postgres takes no row lock, so it
//     reverted a concurrent retention change the same way. Both are why every writer of the column
//     is a statement that names it, which is what this names in turn.
//
//   - The row is read by drop id rather than by slug. A purged slug can be taken by a new drop, and a
//     row fetched by name would then answer for a different drop than the deploy did.
//
// store.ErrNotFound can only come from the row read: NewestDeploy's is the drop with no deploy, which
// is reported as a nil newest instead. The cost is two indexed row reads on a path that serves no
// files, which is why neither needs a cache of its own. A request for a drop that is live reaches it
// only while this replica holds a row from before the flip, and such a request drops that row, so the
// pair is read once per stale entry rather than once per request.
func (h *Handler) dropAtOneMoment(ctx context.Context, dropID string) (dropMoment, error) {
	newest, err := h.rows.NewestDeploy(ctx, dropID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		newest = nil
	case err != nil:
		return dropMoment{}, fmt.Errorf("newest deploy of drop %s: %w", dropID, err)
	case newest == nil:
		// A nil deploy with a nil error breaks DropReader's contract: a drop with no deploy is
		// store.ErrNotFound. Reading a status off the nil would panic and assuming one is what this
		// branch exists to stop, so it is a failure the caller logs as the fault it is. It mirrors
		// errNoPrincipal's guard on the authenticator.
		return dropMoment{}, fmt.Errorf("newest deploy of drop %s: reader answered with no deploy and no error", dropID)
	}
	row, err := h.rows.Drop(ctx, dropID)
	if err != nil {
		return dropMoment{}, fmt.Errorf("row of drop %s: %w", dropID, err)
	}
	if row == nil {
		return dropMoment{}, fmt.Errorf("row of drop %s: reader answered with no drop and no error", dropID)
	}
	return dropMoment{row: row, newest: newest}, nil
}

// nothingServing answers a drop whose cached row has no deploy serving. The row alone cannot tell a
// first deploy that is running from one that failed: both leave exactly this row, and they owe a
// visitor opposite answers, since one is worth waiting for and the other never resolves. The drop's
// newest deploy is what separates them, so it is read here rather than assumed, under the rule on
// dropAtOneMoment.
//
// It returns nil when it has written the answer, and a row when that row still has to be served: the
// re-read found a deploy serving, so the cached row was simply behind. Whatever it returns, no answer
// it gives is drawn from the cached row.
//
// Which is exactly why the visitor is judged again here, against the row this function read. The
// check in ServeHTTP ran on the cached row, and a cached row is only invalidated on the replica that
// handled the write: another replica can hold a row that says public with nothing serving while the
// store holds the same drop made private with a deploy live. Serving what comes back from here on the
// strength of the cached row's visibility would hand someone with no access the content, and the
// answers written below would tell them when it was deleted or that a deploy is coming. So the
// re-read row is asked about before anything is drawn from it, and a denial goes through refuseView,
// the one helper the first check uses too, so the two write the same page for the same visitor.
func (h *Handler) nothingServing(w http.ResponseWriter, r *http.Request, slug, dropID string, p *auth.Principal, now time.Time) *store.Drop {
	userID := p.UserID
	m, err := h.dropAtOneMoment(r.Context(), dropID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// The row itself is gone: the drop was purged between the lookup that filled this replica's
		// cache and now. The reaper's PurgeGrace is twice the slug cache's TTL so that this does not
		// happen, so it is logged, and the visitor is told what is true of the name now.
		h.log.Warn("drop row is gone while its slug is still cached", "slug", slug, "drop", dropID)
		h.drops.Invalidate(slug)
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "unknown", DashboardURL: h.cfg.DashboardURL})
		return nil
	case err != nil:
		// The store did not answer, which is a dependency failure like any other on this host and gets
		// the same 503 rather than a page that guesses at the drop's state.
		h.log.Error("drop state could not be established", "slug", slug, "drop", dropID, "error", err)
		h.unavailable(w)
		return nil
	}
	// The row this function read is the one every answer below is about, so it is the one the visitor
	// is judged against. It runs before rowSettles, so the deletion and expiry pages are covered too,
	// and before the deploy is read for the holding pages: each of those says the name is taken.
	if p.DropID != "" && (m.row.ArchivedAt != nil || p.ArchiveGeneration != m.row.ArchiveGeneration) {
		h.signInRequired(w, r, false)
		return nil
	}
	visible, err := h.access.CanView(r.Context(), userID, m.row)
	if err != nil {
		h.log.Error("drop access could not be decided", "slug", slug, "user", userID, "error", err)
		h.unavailable(w)
		return nil
	}
	if !visible {
		// The cached row is behind the store on the one field this turned on, so it is dropped: the
		// next request for this name is decided by the row that is current, in ServeHTTP's own check,
		// rather than repeating this pair of reads until the entry lapses.
		h.drops.Invalidate(slug)
		// The refusal is written by the same helper the first check uses, on the row this function
		// read. Two refusals of one visitor for one drop must read the same, or which row a request
		// happened to be decided by would show through as a different page.
		h.refuseView(r, w, slug, p, m.row)
		return nil
	}
	if rowSettles(m.row, now) {
		// The cached row was behind: this one has a deploy serving, or the drop has been deleted or has
		// expired since. The stale entry is dropped, so the next request for this slug resolves with
		// the row that is current rather than repeating this pair of reads, and the answer is this
		// row's own.
		h.drops.Invalidate(slug)
		if h.answerFromRow(w, r, slug, m.row, now) {
			return nil
		}
		return m.row
	}
	// Nothing is serving as of the row read, and the deploy was read before it, so the two describe
	// one moment and the deploy can be judged.
	switch {
	case m.newest == nil:
		// No deploy row at all. The deploy path cannot produce this, since a drop and its first deploy
		// are written in one transaction, so it is named rather than explained away, and logged for
		// whoever has to explain it: the page carries no refresh, so this is a line per visit.
		h.log.Warn("drop has no deploy on record and nothing serving", "slug", slug, "drop", dropID)
		h.publishingPage(w, PublishingData{Slug: slug, State: UnknownDeploy})
	case m.newest.Status == store.DeployPending, m.newest.Status == store.DeployLive:
		// Pending is a deploy in flight, which is what this state almost always is. Live with nothing
		// serving is a deploy that succeeded and a row that does not point at it, which is worth
		// waiting for in the same way: the page says a deploy is not serving yet, which is exactly
		// what such a pair says, and it refreshes into whichever answer the row settles on.
		h.publishingPage(w, PublishingData{Slug: slug, State: Deploying})
	case m.newest.Status == store.DeployFailed:
		// The one terminal claim on this branch, and the pair above is what makes it sound: the row was
		// read after this deploy and still had nothing serving, so nothing was published and nothing is
		// on its way. It is a 404 with the reason on it rather than a 503 that invites a retry no
		// deploy will answer.
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "failed", DashboardURL: h.cfg.DashboardURL})
	case m.newest.Status == store.DeployReady:
		// A draft and nothing published: the author uploaded with publish=false and has not chosen a
		// version yet. It is a 404 with the reason on it, because there is nothing to wait for, and
		// the author previews it through the reserved path rather than through this page.
		h.notFoundPage(w, NotFoundData{Slug: slug, Reason: "unpublished", DashboardURL: h.cfg.DashboardURL})
	default:
		// Superseded is the only status left, and nothing this server knows explains it: a deploy is
		// superseded by a newer one, so a superseded deploy being the newest is a contradiction. The
		// page says the server cannot tell, which is the truth, rather than guessing at which side of
		// the contradiction to believe.
		h.log.Warn("drop has no deploy serving and its newest deploy explains neither", "slug", slug,
			"drop", dropID, "deploy", m.newest.ID, "status", m.newest.Status)
		h.publishingPage(w, PublishingData{Slug: slug, State: UnknownDeploy})
	}
	return nil
}

// unavailable is every 503 a drop host gives: the authenticator, the store or the bucket did not
// answer. Retry-After is short because these are transient by nature and the browser is a person
// waiting. Each caller logs the cause, and none of it reaches the page: a driver's error names what
// this server is made of and tells a visitor nothing they can act on.
// unavailableFor is unavailable on a static path and its problem on a platform path.
func (h *Handler) unavailableFor(w http.ResponseWriter, r *http.Request, platformPath bool) {
	if !platformPath {
		h.unavailable(w)
		return
	}
	w.Header().Set("Retry-After", "5")
	WriteProblem(w, r, http.StatusServiceUnavailable, "Temporarily unavailable", "The drop could not be read right now. Try again in a moment.")
}

func (h *Handler) unavailable(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", referrerPolicy)
	w.Header().Set("Retry-After", "5")
	RenderError(w, ErrorData{Status: http.StatusServiceUnavailable, Title: "Temporarily unavailable",
		Detail: "The drop could not be read right now. Try again in a moment.", DashboardURL: h.cfg.DashboardURL})
}

// reasonOf turns a soft-deleted row's reason into the page's. failed_first_deploy is its own answer
// rather than a deletion: the row is removed by the deploy service or the janitor after a first
// deploy failed, nobody deleted the drop, and telling a visitor it was deleted on that timestamp
// reports an act no one performed.
func reasonOf(deletedReason string) string {
	switch deletedReason {
	case store.ReasonExpired:
		return "expired"
	case store.ReasonFailedFirstDeploy:
		return "failed"
	default:
		return "deleted"
	}
}

// etagMatches implements the If-None-Match list comparison, including the * wildcard.
func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	if strings.TrimSpace(header) == "*" {
		return true
	}
	for _, part := range strings.Split(header, ",") {
		if strings.TrimPrefix(strings.TrimSpace(part), "W/") == etag {
			return true
		}
	}
	return false
}

// cachedFile opens the object from the disk cache, filling it from the bucket once for every
// concurrent caller on a miss. The fill runs on the flight context, detached from the visitor who
// happened to arrive first and bounded by fetchTimeout, for the reason flightContext gives; that
// context is released only after Open returns, because the fill reads the body inside it.
//
// The cache's OnError hook owns cache error logs and counters, including failures Open recovers
// from before returning. ErrCache tells the caller to fall through to the bucket; source errors
// retain their identity and follow the handler's existing unavailable response path.
func (h *Handler) cachedFile(ctx context.Context, key string, e deploy.FileEntry) (io.ReadSeekCloser, error) {
	fctx, cancel := flightContext(ctx)
	defer cancel()
	f, hit, err := h.cache.Open(fctx, key, e.Size, e.SHA256, func(ctx context.Context) (io.ReadCloser, error) {
		start := time.Now()
		obj, err := h.blob.Get(ctx, key, blob.GetOptions{})
		if h.metrics != nil {
			h.metrics.ObserveBlob("get", time.Since(start), err)
		}
		if err != nil {
			return nil, err
		}
		return obj.Body, nil
	})
	if hit {
		h.cacheHit()
	} else {
		h.cacheMiss()
		// Failed opens can remove stale entries or roll back an eviction, so their new index size
		// matters even when this request falls through to the bucket.
		if h.metrics != nil {
			b, n := h.cache.Stats()
			h.metrics.SetCacheSize("object", b, n)
		}
	}
	if err != nil {
		return nil, err
	}
	return &cachedReader{local: f, source: blob.NewRangeReader(ctx, h.blob, key, e.Size), size: e.Size}, nil
}

// serveCustom404 sends the deploy's own 404.html. The page is an object like any other, so it obeys
// the same threshold: under it the page comes from the cache, over it or after a cache failure it
// streams. Only the route the body takes differs between the two branches; the status and the headers
// are the same either way, and the tests compare them header for header.
func (h *Handler) serveCustom404(w http.ResponseWriter, r *http.Request, key string, e deploy.FileEntry) {
	if e.Size <= h.cfg.MaxObjectBytes {
		f, err := h.cachedFile(r.Context(), key, e)
		if err == nil {
			defer func() { _ = f.Close() }()
			// Content-Length is set after the open, because a failure above answers 503 with a body of
			// its own length.
			w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
			w.WriteHeader(http.StatusNotFound)
			if r.Method != http.MethodHead {
				// The reader recovers local faults. A source failure after the status is sent can only
				// be logged, as on the streaming branch.
				if _, err := io.Copy(w, f); err != nil {
					h.log.Error("custom 404 copy failed", "key", key, "error", err)
				}
			}
			return
		}
		if !errors.Is(err, diskcache.ErrCache) {
			h.objectError(w, key, err)
			return
		}
	}
	h.streamCustom404(w, r, key, e)
}

// streamCustom404 copies a large 404 page straight through. Unlike the served-object path there is no
// ServeContent here: a 404 answers no Range request, so the whole body goes out and the status stays
// 404. A HEAD needs no bucket call at all, since the manifest already knows the size.
func (h *Handler) streamCustom404(w http.ResponseWriter, r *http.Request, key string, e deploy.FileEntry) {
	w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
	w.WriteHeader(http.StatusNotFound)
	if r.Method == http.MethodHead {
		return
	}
	rd := blob.NewRangeReader(r.Context(), h.blob, key, e.Size)
	defer func() { _ = rd.Close() }()
	// The status is already out, so a read that fails here can only be logged. The response is short
	// of its Content-Length, which is what tells the client it was truncated.
	if _, err := io.Copy(w, rd); err != nil {
		h.log.Error("custom 404 stream failed", "key", key, "error", err)
	}
}

func (h *Handler) objectError(w http.ResponseWriter, key string, err error) {
	h.log.Error("object fetch failed", "key", key, "error", err)
	h.unavailable(w)
}

func (h *Handler) cacheHit() {
	if h.metrics != nil {
		h.metrics.CacheHit("object")
	}
}

func (h *Handler) cacheMiss() {
	if h.metrics != nil {
		h.metrics.CacheMiss("object")
	}
}

// servePlatform is the branch every /_dropshelf/ path takes once the visitor is authenticated and
// may view the drop (design section 5.1). It answers problems where the static branch answers
// pages: a deleted or expired drop is a 404 with the reason in detail, and on a version host a
// non-editor, or a version that does not exist, is a 404 too, since a script cannot read a page.
func (h *Handler) servePlatform(w http.ResponseWriter, r *http.Request, p *auth.Principal, slug string, drop *store.Drop, now time.Time) {
	if h.platform == nil {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "")
		return
	}
	switch {
	case drop.DeletedAt != nil:
		WriteProblem(w, r, http.StatusNotFound, "Not found", "This drop was "+reasonOf(drop.DeletedReason)+" on "+drop.DeletedAt.Format(time.RFC1123)+".")
		return
	case expired(drop, now):
		WriteProblem(w, r, http.StatusNotFound, "Not found", "This drop expired on "+drop.ExpiresAt.Format(time.RFC1123)+".")
		return
	}
	// Whether the visitor may edit decides three things only: a version host, a change to another
	// member's document, and what me tells the page. Every other request is answered without
	// asking, so reads and creates cost no grants query and keep working through a grants-table
	// outage.
	version := PreviewVersionFromContext(r.Context())
	tellsPage := r.Method == http.MethodGet && r.URL.Path == mePath
	editor := false
	if version > 0 || tellsPage || r.Method == http.MethodPatch || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		var err error
		editor, err = h.access.CanEdit(r.Context(), p.UserID, drop)
		switch {
		case err != nil && tellsPage && version == 0:
			// Who the visitor is does not hang on the grants table: me answers through its outage,
			// saying the visitor cannot edit, and every change is still decided where it is made.
			h.log.Warn("platform edit access could not be decided; me answers canEdit false", "slug", slug, "user", p.UserID, "error", err)
			editor = false
		case err != nil:
			h.log.Error("platform edit access could not be decided", "slug", slug, "user", p.UserID, "error", err)
			h.platform.storeFailure(w, r, err)
			return
		}
	}
	preview := false
	deployID := ""
	if drop.CurrentDeployID != nil {
		deployID = *drop.CurrentDeployID
	}
	if version > 0 {
		if !editor {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		dep, ok, err := h.previewable(r.Context(), drop, version)
		if err != nil {
			h.log.Error("preview deploy could not be read", "slug", slug, "version", version, "error", err)
			h.platform.storeFailure(w, r, err)
			return
		}
		if !ok {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "")
			return
		}
		preview = true
		deployID = dep.ID
	}
	userID := p.UserID
	pr := platformRequest{drop: drop, principal: *p, editor: editor, preview: preview, deployID: deployID}
	pr.check = func(ctx context.Context) StreamVerdict {
		now := h.now()
		if v := h.visitor.StreamCheck(ctx, r, &pr.principal, now); v != StreamKeep {
			return v
		}
		row, err := h.freshDrop(ctx, drop.ID)
		if errors.Is(err, store.ErrNotFound) {
			return StreamRefuse
		}
		if err != nil {
			return StreamUnavailable
		}
		if row.DeletedAt != nil || row.ArchivedAt != nil || row.ArchiveGeneration != drop.ArchiveGeneration || expired(row, now) {
			return StreamRefuse
		}
		ok, err := h.access.CanView(ctx, userID, row)
		if err != nil {
			return StreamUnavailable
		}
		if !ok {
			return StreamRefuse
		}
		if version > 0 {
			editor, err := h.access.CanEdit(ctx, userID, row)
			if err != nil {
				return StreamUnavailable
			}
			if !editor {
				return StreamRefuse
			}
			_, ok, err := h.previewable(ctx, row, version)
			if err != nil {
				return StreamUnavailable
			}
			if !ok {
				return StreamRefuse
			}
		}
		return StreamKeep
	}
	h.platform.serve(w, r, pr)
}

// freshDrop reads a drop's row past the slug cache, once per freshTTL (a second) per drop: the heartbeat check
// of every stream of a drop runs it, and a tick's worth of streams share one read.
func (h *Handler) freshDrop(ctx context.Context, dropID string) (*store.Drop, error) {
	now := h.now()
	h.freshMu.Lock()
	if e, ok := h.fresh[dropID]; ok && now.Sub(e.at) < h.freshTTL {
		h.freshMu.Unlock()
		return e.drop, e.err
	}
	h.freshMu.Unlock()
	drop, err := h.rows.Drop(ctx, dropID)
	if err == nil && drop == nil {
		err = errors.New("serve: drop reader answered with no drop and no error")
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err // not memoised: an outage is retried on the next tick
	}
	h.freshMu.Lock()
	if h.fresh == nil {
		h.fresh = map[string]freshEntry{}
	}
	h.fresh[dropID] = freshEntry{drop: drop, err: err, at: now}
	h.freshMu.Unlock()
	return drop, err
}

type freshEntry struct {
	drop *store.Drop
	err  error
	at   time.Time
}

// frameAncestors is the policy every drop host answer carries: the drop may frame itself, and the
// dashboard may frame it, which is how the viewer shows a drop. Every drop shares a site
// with every other drop and with the dashboard, so the visitor cookie reaches a frame from any of
// them, and without this a member's drop could frame a restricted drop with the reader's access and
// lay a page over it. The dashboard's host is allowed on any port: a development dashboard served on
// another port of the same host frames drops too, and whoever runs a port on that host runs the
// dashboard. With no dashboard address, only the drop itself.
func frameAncestors(dashboard string) string {
	u, err := url.Parse(dashboard)
	if dashboard == "" || err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "frame-ancestors 'self'"
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // an IPv6 literal, which Hostname returns without its brackets
	}
	return "frame-ancestors 'self' " + u.Scheme + "://" + host + ":*"
}
