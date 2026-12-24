package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Deps are everything the handlers need. They are set once, by the process wiring.
type Deps struct {
	Store         store.Store
	Deploys       *deploy.Service
	Auth          auth.Authenticator
	Blob          blob.Store
	Slugs         *slug.Checker
	Retention     retention.Rules
	DropURL       func(slug string) string
	PreviewURL    func(slug string, version int) string
	PublicOrigin  string
	MaxZipBytes   int64
	LongPollMax   time.Duration
	UploadTimeout time.Duration
	Now           func() time.Time
	Log           *slog.Logger
	OnChange      func(slug string) // slug cache invalidation, may be nil

	// TrustedProxies is server.trustedProxies: a peer inside one of these has its X-Forwarded-For
	// read for the event line's ip. Empty means the peer is always the answer.
	TrustedProxies []netip.Prefix

	MaxCommentBytes int // social.maxCommentBytes

	MaxAvatarBytes int64 // profiles.maxAvatarBytes
	MaxBioBytes    int   // profiles.maxBioBytes

	// BrowserLinkTTL is how long an unopened browser link stays good, and BrowserLinkSessionTTL how long
	// the session it opens lasts (auth.browserLinks). A zero BrowserLinkTTL means browser links are
	// switched off.
	BrowserLinkTTL        time.Duration
	BrowserLinkSessionTTL time.Duration

	TokenDefaultTTL time.Duration       // tokens.defaultTTL
	TokenMaxTTL     time.Duration       // tokens.maxTTL; a longer expiresIn is silently capped (spec 10)
	OnUserChange    func(userID string) // session cache invalidation after an admin change, may be nil

	// Admin is the service every /admin route calls. New hands it OnUserChange, so the wiring sets
	// the callback once, here, rather than on both.
	Admin *admin.Service
	// Settings answers the admin Settings screen: the redacted configuration, the build and the
	// reaper's last run. It is a function because the last run changes while the process runs. May
	// be nil, and then the screen is empty.
	Settings func() SettingsRepr

	Draining <-chan struct{} // closed when the process is draining; ends long polls early. May be nil

	// Instance is what GET /api/v1/instance answers. It is built once, by the wiring, because none of
	// the configuration behind it can change without a restart.
	Instance InstanceRepr
}

type handlers struct{ Deps }

// logger is the logger to report an operational failure through. A Deps with no logger of its own
// still reports one rather than panicking at an authorization boundary, where a swallowed store
// failure is indistinguishable from a rejected credential.
func (d Deps) logger() *slog.Logger {
	if d.Log == nil {
		return slog.Default()
	}
	return d.Log
}

// route is one API operation. One table mounts the mux and generates the OpenAPI document, so the two
// cannot drift: a route without an operation, or an operation without a route, fails a test.
type route struct {
	method, path string
	operationID  string
	handler      http.HandlerFunc
}

// routes is the API surface of spec section 10, the built-in table followed by the registered
// routes (extend.go). Every entry needs a matching description, in openapi.go's operations map keyed
// by operationID or, for a registered route, in its own Operation.
func (h *handlers) routes() []route {
	return append([]route{
		{"GET", "/api/v1/me", "getMe", h.me},
		{"GET", "/api/v1/instance", "getInstance", h.instance},
		{"GET", "/api/v1/types", "listTypes", h.listTypes},
		{"GET", "/api/v1/types/{type}/guide", "getTypeGuide", h.getTypeGuide},
		{"GET", "/api/v1/slugs/{slug}", "checkSlug", h.slugAvailability},
		{"GET", "/api/v1/drops", "listDrops", h.listDrops},
		{"POST", "/api/v1/drops", "createDrop", h.createDrop},
		{"GET", "/api/v1/drops/{slug}", "getDrop", h.getDrop},
		{"GET", "/api/v1/drops/{slug}/db", "getDropDB", h.dropDB},
		{"GET", "/api/v1/drops/{slug}/assets", "listDropAssets", h.listDropAssets},
		{"DELETE", "/api/v1/drops/{slug}/assets/{id}", "deleteDropAsset", h.deleteDropAsset},
		{"GET", "/api/v1/drops/{slug}/db/{collection}/export", "exportCollection", h.exportCollection},
		{"POST", "/api/v1/drops/{slug}/db/{collection}/import", "importCollection", h.importCollection},
		{"GET", "/api/v1/drops/{slug}/db/{collection}/docs", "listDocuments", h.listDocuments},
		{"DELETE", "/api/v1/drops/{slug}/db/{collection}/docs", "deleteDocuments", h.deleteDocuments},
		{"DELETE", "/api/v1/drops/{slug}/db/{collection}", "wipeCollection", h.wipeCollection},
		{"PUT", "/api/v1/drops/{slug}/db/{collection}/shared", "shareCollection", h.shareCollection},
		{"DELETE", "/api/v1/drops/{slug}/db/{collection}/shared", "unshareCollection", h.unshareCollection},
		{"PATCH", "/api/v1/drops/{slug}", "updateDrop", h.patchDrop},
		{"DELETE", "/api/v1/drops/{slug}", "deleteDrop", h.deleteDrop},
		{"DELETE", "/api/v1/drops/{slug}/archive", "deleteArchivedDrop", h.deleteArchivedDrop},
		{"POST", "/api/v1/drops/{slug}/archive", "archiveDrop", h.archiveDrop},
		{"POST", "/api/v1/drops/{slug}/restore", "restoreDrop", h.restoreDrop},
		{"POST", "/api/v1/drops/{slug}/deploys", "redeployDrop", h.redeploy},
		{"POST", "/api/v1/upload-tickets", "createUploadTicket", h.createUploadTicket},
		{"POST", "/api/v1/drops/{slug}/browser-links", "createBrowserLink", h.createBrowserLink},
		{"POST", UploadPath, "uploadWithTicket", h.uploadWithTicket},
		{"GET", "/api/v1/drops/{slug}/deploys", "listVersions", h.listVersions},
		{"POST", "/api/v1/drops/{slug}/deploys/{id}/publish", "publishVersion", h.publishVersion},
		{"GET", "/api/v1/drops/{slug}/deploys/{id}/files", "listVersionFiles", h.listVersionFiles},
		{"GET", "/api/v1/drops/{slug}/deploys/{id}/files/{path...}", "getVersionFile", h.getVersionFile},
		{"GET", "/api/v1/drops/{slug}/deploys/{id}/archive", "getVersionArchive", h.getVersionArchive},
		{"PUT", "/api/v1/drops/{slug}/like", "likeDrop", h.like},
		{"DELETE", "/api/v1/drops/{slug}/like", "unlikeDrop", h.unlike},
		{"PUT", "/api/v1/drops/{slug}/bookmark", "bookmarkDrop", h.bookmark},
		{"DELETE", "/api/v1/drops/{slug}/bookmark", "unbookmarkDrop", h.unbookmark},
		{"GET", "/api/v1/drops/{slug}/comments", "listComments", h.listComments},
		{"POST", "/api/v1/drops/{slug}/comments", "addComment", h.addComment},
		{"PATCH", "/api/v1/drops/{slug}/comments/{id}", "editComment", h.editComment},
		{"DELETE", "/api/v1/drops/{slug}/comments/{id}", "deleteComment", h.deleteComment},
		{"PUT", "/api/v1/drops/{slug}/comments/{id}/resolved", "resolveComment", h.resolveComment},
		{"DELETE", "/api/v1/drops/{slug}/comments/{id}/resolved", "reopenComment", h.reopenComment},
		{"PUT", "/api/v1/drops/{slug}/comments/{id}/reactions/{emoji}", "addReaction", h.addReaction},
		{"DELETE", "/api/v1/drops/{slug}/comments/{id}/reactions/{emoji}", "removeReaction", h.removeReaction},
		{"GET", "/api/v1/me/bookmarks", "myBookmarks", h.myBookmarks},
		{"GET", "/api/v1/me/notifications", "listNotifications", h.listNotifications},
		{"POST", "/api/v1/me/notifications/read", "markNotificationsRead", h.markNotificationsRead},
		{"PATCH", "/api/v1/me", "updateMe", h.patchMe},
		{"PUT", "/api/v1/me/avatar", "putAvatar", h.putAvatar},
		{"DELETE", "/api/v1/me/avatar", "deleteAvatar", h.deleteAvatar},
		{"GET", "/api/v1/users/{id}", "getUser", h.getUser},
		{"GET", "/api/v1/users/{id}/drops", "listUserDrops", h.listUserDrops},
		{"GET", "/api/v1/users/{id}/avatar", "getAvatar", h.getAvatar},
		{"GET", "/api/v1/drops/{slug}/mentionable", "listMentionable", h.listMentionable},
		{"GET", "/api/v1/drops/{slug}/invitable", "listInvitable", h.listInvitable},
		{"GET", "/api/v1/invitable", "listInvitableMembers", h.listInvitableMembers},
		{"GET", "/api/v1/drops/{slug}/people", "listPeople", h.listPeople},
		{"POST", "/api/v1/drops/{slug}/people", "addPerson", h.addPerson},
		{"DELETE", "/api/v1/drops/{slug}/people/{email}", "removePerson", h.removePerson},
		{"GET", "/api/v1/deploys/{id}", "getDeploy", h.getDeploy},
		{"PUT", "/api/v1/deploys/{id}/files/{path...}", "sendPlanFile", h.sendPlanFile},
		{"POST", "/api/v1/deploys/{id}/files", "sendPlanFiles", h.sendPlanFiles},
		{"POST", "/api/v1/deploys/{id}/commit", "commitPlan", h.commitPlan},
		{"DELETE", "/api/v1/deploys/{id}", "abandonPlan", h.abandonPlan},
		{"GET", "/api/v1/tokens", "listTokens", h.listTokens},
		{"POST", "/api/v1/tokens", "createToken", h.createToken},
		{"DELETE", "/api/v1/tokens/{id}", "deleteToken", h.deleteToken},
		{"GET", "/api/v1/admin/users", "listUsers", h.listUsers},
		{"PATCH", "/api/v1/admin/users/{id}", "updateUser", h.patchUser},
		{"POST", "/api/v1/admin/users/{id}/transfer", "transferAllDrops", h.transferAll},
		{"GET", "/api/v1/admin/drops", "listAdminDrops", h.listAdminDrops},
		{"POST", "/api/v1/admin/drops/{slug}/transfer", "transferDrop", h.transferDrop},
		{"PUT", "/api/v1/admin/drops/{slug}/owner", "setDropOwner", h.setDropOwner},
		{"PUT", "/api/v1/admin/drops/{slug}/retention", "setDropRetention", h.setDropRetention},
		{"DELETE", "/api/v1/admin/drops/{slug}", "adminDeleteDrop", h.adminDeleteDrop},
		{"DELETE", "/api/v1/admin/tokens/{id}", "revokeMemberToken", h.revokeMemberToken},
		{"GET", "/api/v1/admin/settings", "getSettings", h.settings},
	}, h.registeredRoutes()...)
}

// routedHandler is what New returns: the handler plus the table it was mounted from, so a test can
// walk every route without a second copy of the list.
type routedHandler struct {
	http.Handler
	routes []route
}

// New mounts the API. Middleware order: security headers, CSRF, then authentication. The CSRF check
// runs before authentication because spec section 10 requires it to be evaluated before anything
// else, and the headers wrap both so that even a rejected request carries them.
func New(d Deps) http.Handler {
	if d.Admin != nil {
		// A copy, so the caller's service is not written to: two handlers built from one Deps with
		// different callbacks would otherwise share whichever was set last.
		svc := *d.Admin
		svc.OnUserChange = d.OnUserChange
		d.Admin = &svc
	}
	h := &handlers{Deps: d}
	browserLinksOn.Store(d.BrowserLinkTTL > 0)
	mux := http.NewServeMux()
	routes := h.routes()
	for _, rt := range routes {
		mux.HandleFunc(rt.method+" "+rt.path, rt.handler)
	}
	// The subtree pattern catches every other path and method under /api/v1/, so an unknown route
	// answers with problem+json instead of net/http's plain-text 404.
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "")
	})

	// authFail separates a refused credential from an authenticator that could not reach its store.
	// Both used to answer 401 "Log in or present a bearer token", so a database blip told every agent
	// its token was invalid, and the agent guide tells an agent to read detail first: it would discard
	// or regenerate a token that was never the problem. An outage answers 503, which is the same
	// answer /readyz and a full deploy queue give, and is logged here because this is the boundary
	// that decides. The store's own error stays out of the body.
	authLog := d.logger()
	authFail := func(w http.ResponseWriter, r *http.Request, err error) {
		if !errors.Is(err, auth.ErrUnauthenticated) {
			authLog.Error("authentication failed", "path", r.URL.Path, "error", err)
			WriteProblem(w, r, http.StatusServiceUnavailable, "Authentication temporarily unavailable",
				"The credential could not be checked. Retry in a moment.")
			return
		}
		WriteProblem(w, r, http.StatusUnauthorized, "Unauthorized", "Log in or present a bearer token.")
	}
	csrfFail := func(w http.ResponseWriter, r *http.Request, reason string) {
		if reason == "content-type" {
			WriteProblem(w, r, http.StatusUnsupportedMediaType, "Unsupported media type", "Use application/json, application/zip, application/x-ndjson, application/octet-stream or a PNG, JPEG or WebP image.")
			return
		}
		WriteProblem(w, r, http.StatusForbidden, "Cross-origin request rejected", "Origin must match the control plane.")
	}
	var handler http.Handler = mux
	handler = auth.Require(d.Auth, authFail)(handler)
	handler = auth.SameOrigin(d.PublicOrigin, csrfFail)(handler)
	// An upload ticket is its own credential, so its route is served ahead of both middlewares: it
	// takes no session or bearer token, and a browser cannot send its header across origins without
	// a preflight. The route is in the table like any other, for the document and the metrics.
	outer := http.NewServeMux()
	outer.HandleFunc("POST "+UploadPath, h.uploadWithTicket)
	// The type guides describe the instance, not any member's data, so they are public as the
	// discovery routes are (design 2026-11-11 section 8.1).
	outer.HandleFunc("GET /api/v1/types", h.listTypes)
	outer.HandleFunc("GET /api/v1/types/{type}/guide", h.getTypeGuide)
	// The catch-all is the subtree the API is mounted on, so a request the middlewares refuse keeps the
	// /api/v1/ route label it had before this mux existed, rather than "/".
	outer.Handle("/api/v1/", handler)
	return &routedHandler{Handler: SecurityHeaders(outer), routes: routes}
}

// SecurityHeaders applies the control-plane headers from spec section 12 to every response.
//
// Cache-Control is one of them because a control-plane response may carry a renewed session cookie:
// RFC 9111 section 7.3 is explicit that Set-Cookie does not stop a shared cache storing a response,
// and a stored one could be handed to another user. The default here is therefore private and
// unstorable, and the four discovery routes, which carry no credential and want to be cached, set
// their own public value over it inside the handler.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

// principal returns the caller. Every handler runs behind auth.Require, which never calls through
// without a principal in the context.
func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return *p
}
