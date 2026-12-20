package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/api"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	blobazure "github.com/dropshelf/dropshelf/internal/blob/azure"
	blobfs "github.com/dropshelf/dropshelf/internal/blob/fs"
	blobgcs "github.com/dropshelf/dropshelf/internal/blob/gcs"
	blobs3 "github.com/dropshelf/dropshelf/internal/blob/s3"
	"github.com/dropshelf/dropshelf/internal/bus"
	"github.com/dropshelf/dropshelf/internal/compat"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"

	// The connector drivers register themselves (connectors design 2026-10-26 section 12).
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	_ "github.com/dropshelf/dropshelf/internal/connector/postgres"
	_ "github.com/dropshelf/dropshelf/internal/connector/snowflake"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/diskcache"
	"github.com/dropshelf/dropshelf/internal/limits"
	"github.com/dropshelf/dropshelf/internal/mcpserver"
	"github.com/dropshelf/dropshelf/internal/oauth"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/reaper"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/serve"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
	"github.com/dropshelf/dropshelf/internal/store/postgres"
	"github.com/dropshelf/dropshelf/internal/version"
	"github.com/dropshelf/dropshelf/internal/web"
)

const (
	// slugCacheTTL is the five seconds of spec section 5.2. The replica that handles a change
	// invalidates its own entry at once, so this bounds only how stale the other replicas are.
	slugCacheTTL = 5 * time.Second
	// readyCacheTTL bounds how often /readyz actually probes its dependencies, so a busy load
	// balancer cannot turn the probe into traffic of its own.
	readyCacheTTL = 5 * time.Second
	// reaperLeaseTTL is the 5 minutes of spec section 9.4: how long a failed reaper step waits
	// before another replica retries it.
	reaperLeaseTTL = 5 * time.Minute
	// cacheLogInterval is how often one operation of the object cache may write a log line about
	// failing. The counter behind it sees every failure; the log sees one line per window with the
	// count of what it dropped, so a broken volume is visible at once and readable afterwards.
	cacheLogInterval = 5 * time.Second
	// metricsReadHeaderTimeout and metricsIdleTimeout apply to the metrics listener only. It never
	// carries an upload or a long poll, so it does not share the main listener's configured values.
	metricsReadHeaderTimeout = 10 * time.Second
	metricsIdleTimeout       = 60 * time.Second
	// forcedJoinBudget bounds the wait for handler goroutines after a drain that ran out of time had
	// their connections closed and their request contexts cancelled. A handler that has not returned
	// by then is stuck somewhere neither reaches, and holding the process open no longer helps.
	forcedJoinBudget = 5 * time.Second
	// forcedJoinPoll is how often that wait re-reads the handler count.
	forcedJoinPoll = 5 * time.Millisecond
)

// App wires every component from a Config.
type App struct {
	cfg     *config.Config
	log     *slog.Logger
	store   store.Store
	metrics *obs.Metrics
	deploys *deploy.Service
	reaper  *reaper.Reaper
	handler http.Handler
	health  *obs.Health
	// draining is closed by Run at the start of the drain. Handlers watch it to answer a long poll
	// early rather than holding a connection open into the listener's drain window, and the drop
	// database's streams close on it.
	draining chan struct{}
	// bus is the drop database's realtime fan-out, nil when the feature is off; notify samples the
	// store's notification queue into the metrics every heartbeat while it runs.
	bus       *bus.Bus
	notify    func(context.Context) (float64, error)
	heartbeat time.Duration
	// connectors is the connectors runtime, nil when connectors are off: its invalidation listener
	// and stats flush run beside the reaper.
	connectors *connector.Runtime
	// admin is the API's admin service, kept so Close can wait for its scope re-checks: one runs only
	// on the replica that took the change, so one cut short by a restart is never finished.
	admin    *admin.Service
	connURL  string
	connChan string
	// addr holds the address the main listener bound, which is what a configured port of 0 resolves
	// to. Run stores it as net/http hands over the listener.
	addr atomic.Value
}

// OpenStore returns the configured metadata store. Open pings, so an unreachable database fails
// here rather than on the first request. Exported for the migrate subcommand and the toolbox.
func OpenStore(cfg *config.Config) (store.Store, error) {
	return postgres.Open(cfg.Database.URL)
}

// DocsStore is what a query on a drop's own documents reads: the store's documents while the
// document database is on, and nothing while it is off, so that a query published earlier answers
// an error and reads nothing.
func DocsStore(cfg *config.Config, st store.Store) store.DocRepo {
	if !cfg.Platform.DB.Enabled {
		return nil
	}
	return st.Docs()
}

// EnsureDocsSource makes the built-in source that a query on a drop's own documents runs on, where
// the instance has both connectors and the document database. A source of another kind that
// already has the name is left alone, with one warning: such a query is then refused at publish.
// Any other failure is the store's, and is returned.
func EnsureDocsSource(ctx context.Context, cfg *config.Config, st store.Store, now time.Time, log *slog.Logger) error {
	if !cfg.Connectors.Enabled || !cfg.Platform.DB.Enabled {
		return nil
	}
	err := dockind.Ensure(ctx, st, now)
	if errors.Is(err, dockind.ErrNameTaken) {
		log.Warn("a source named "+connector.DocsSource+" exists, so queries on a drop's own documents are off; rename that source to turn them on", "source", connector.DocsSource)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the built-in source for a drop's own documents: %w", err)
	}
	return nil
}

// ConnectorChecker is the deploy service's query checker over a runtime (connectors design
// 2026-10-26 section 8.3): the server's, and the demo installer's when connectors are on.
func ConnectorChecker(st store.Store, rt *connector.Runtime) *connector.Checker {
	return &connector.Checker{Store: st, Runtime: rt, Groups: func(ctx context.Context, userID string) ([]string, error) {
		u, err := st.Users().Get(ctx, userID)
		if err != nil {
			return nil, err
		}
		return u.Groups, nil
	}}
}

// NewDeployService builds the deploy service the way the server runs it: the instance's limits,
// retention rules and reserved names, the uploader on the same blob store the service cleans up
// with, and Init called. The server and dropshelf-server demo install both build theirs here, so a demo
// deploy meets exactly the rules a member's does. onChange may be nil for a process with no slug
// cache; the store and the blob store are the caller's, opened through OpenStore and OpenBlob.
func NewDeployService(cfg *config.Config, st store.Store, bl blob.Store, now func() time.Time, log *slog.Logger, metrics *obs.Metrics, onChange func(slug string)) *deploy.Service {
	// The uploader writes objects through the same blob store the service cleans up with. Two
	// stores here would leave a failed deploy's objects behind, deleted from somewhere they never
	// were.
	svc := &deploy.Service{
		Store:                   st,
		Blob:                    bl,
		Uploader:                &deploy.Uploader{Blob: bl, Concurrency: cfg.Deploy.UploadConcurrency, SpoolDir: cfg.Server.SpoolDir, Metrics: metrics},
		Limits:                  deploy.Limits{MaxFiles: cfg.Deploy.MaxFiles, MaxFileBytes: int64(cfg.Deploy.MaxFileBytes), MaxTotalBytes: int64(cfg.Deploy.MaxTotalBytes)},
		MaxZipBytes:             int64(cfg.Deploy.MaxZipBytes),
		MaxConcurrent:           cfg.Deploy.MaxConcurrentDeploys,
		LeaseTTL:                cfg.Deploy.LeaseTTL.D(),
		RunTimeout:              cfg.Server.Timeouts.Upload.D(),
		Retention:               retention.RulesFrom(cfg.Retention),
		Slugs:                   slug.NewChecker(cfg.Slugs.Reserved),
		MaxDropsPerUser:         cfg.Limits.MaxDropsPerUser,
		ArchiveMaxAge:           cfg.Retention.ArchiveMaxAge.D(),
		MaxArchivedBytesPerUser: int64(cfg.Limits.MaxArchivedBytesPerUser),
		AllowPrivate:            cfg.Visibility.AllowPrivate,
		// MaxLiveBytesPerUser is the storage quota beside the drop cap, 0 meaning unlimited.
		MaxLiveBytesPerUser: int64(cfg.Limits.MaxLiveBytesPerUser),
		SpoolDir:            cfg.Server.SpoolDir,
		Now:                 now,
		Log:                 log,
		Metrics:             metrics,
		OnChange:            onChange,
	}
	svc.Init()
	return svc
}

// OpenBlob builds the one configured object store (design 2026-10-04 section 13.1). ctx is the SDK's
// configuration context, which resolves credentials but contacts no bucket or container for any
// driver, so a wrong name is found by the readiness probe rather than here.
func OpenBlob(ctx context.Context, cfg *config.Config) (blob.Store, error) {
	switch cfg.Storage.Driver {
	case "fs":
		return blobfs.New(cfg.Storage.FS.Root)
	case "s3":
		s3 := cfg.Storage.S3
		return blobs3.New(ctx, blobs3.Config{Bucket: s3.Bucket, Region: s3.Region, Endpoint: s3.Endpoint,
			Prefix: s3.Prefix, ForcePathStyle: s3.ForcePathStyle, Checksums: s3.Checksums})
	case "gcs":
		g := cfg.Storage.GCS
		return blobgcs.New(ctx, blobgcs.Config{Bucket: g.Bucket, Prefix: g.Prefix, Endpoint: g.Endpoint})
	case "azure":
		a := cfg.Storage.Azure
		return blobazure.New(ctx, blobazure.Config{Account: a.Account, Container: a.Container, Prefix: a.Prefix,
			Endpoint: a.Endpoint, ConnectionString: a.ConnectionString})
	default:
		return nil, fmt.Errorf("unknown storage.driver %q", cfg.Storage.Driver)
	}
}

// publicBaseURL is the configured URL with any trailing slash removed, which is the form every
// absolute URL the server builds is concatenated onto.
func publicBaseURL(cfg *config.Config) string {
	return strings.TrimRight(cfg.Server.PublicBaseURL, "/")
}

// authWiring is what the auth.provider switch decides. Exactly three things differ between the two
// modes: who a control-plane request is, who a drop visitor is, and whether cookies exist at all.
// Everything downstream sees the same interfaces, so no mode flag is threaded through the wiring.
type authWiring struct {
	// control authenticates the control plane: a bearer token when one is presented, otherwise the
	// session cookie in oidc mode or the local admin in none mode.
	control auth.Authenticator
	// visitor authenticates a drop host and answers the challenge when it refuses.
	visitor serve.VisitorAuth
	// login serves /auth/login, /auth/callback and /auth/logout in both modes; in none mode the
	// provider needs no round trip and no cookie is issued.
	login *auth.Login
	// sessions is nil in none mode. A non-nil one is what mounts cookie renewal over the routes that
	// use the session, the API subtree and the dashboard, and what an admin change or a login
	// invalidates.
	sessions *auth.SessionAuth
	// onUserChange is nil in none mode: with no session cache there is nothing to invalidate. Both
	// paths that write a user row are handed it, the admin endpoint and the login. It drops the row
	// from the session cache and from the drop host's StoreAccess alike.
	onUserChange func(userID string)
	// bearer is the token authenticator alone, for /mcp: a browser session never opens the MCP
	// transport.
	bearer auth.Authenticator
	// oauth is the authorization server MCP clients sign in through (design 2026-10-03), or nil: in
	// none mode, which has no session secrets to seal its codes with, and when auth.oauth.enabled is
	// false. Its access tokens are bearer tokens, so /mcp needs nothing new to accept them.
	oauth *oauth.Server
}

// buildAuth constructs everything the configured auth.provider needs. It returns an error rather
// than degrading: a replica that starts without the identity provider it was configured with would
// serve an open dashboard, so an issuer that cannot be discovered has to fail the process.
func buildAuth(ctx context.Context, cfg *config.Config, st store.Store, access *serve.StoreAccess, base string, now func() time.Time, log *slog.Logger, metrics *obs.Metrics) (*authWiring, error) {
	authLog := log.With("component", "auth")
	// A bearer token authenticates both host classes in both modes: a script or an agent presents one
	// to the control plane and to a private drop alike.
	tokens := &auth.TokenAuth{Store: st, Now: now, Log: authLog}

	var (
		w        authWiring
		provider auth.Provider
		codec    *auth.Codec
	)
	w.bearer = tokens
	switch cfg.Auth.Provider {
	case "none":
		none, err := auth.NewNone(ctx, st, now())
		if err != nil {
			return nil, err
		}
		log.Warn("auth.provider is none: every request is the local admin; the dashboard and every drop are open")
		provider = auth.NoneProvider{}
		w.control = auth.BearerFirst{Bearer: tokens, Fallback: none}
		w.visitor = serve.OpenVisitor{Auth: none}
	case "oidc":
		// The codec's secure flag and the cookie name the OpenAPI document publishes both come from
		// publicBaseURL's scheme through auth.CookieName, so a generated client is never told to send
		// a cookie name this server does not set.
		c, err := auth.NewCodec(cfg.Auth.Session.Secrets, !cfg.IsDev(), cfg.Server.BaseDomain)
		if err != nil {
			return nil, fmt.Errorf("session cookies: %w", err)
		}
		codec = c
		p, err := auth.NewOIDC(ctx, cfg.Auth.OIDC, base+"/auth/callback")
		if err != nil {
			return nil, fmt.Errorf("oidc: %w", err)
		}
		provider = p
		// The session check reads user rows through the drop host's cache, so one Invalidate refuses
		// the session and a visitor cookie at once on this replica after a logout or a disable.
		w.sessions = &auth.SessionAuth{Codec: codec, Store: st, TTL: cfg.Auth.Session.TTL.D(), Now: now, Log: authLog, Users: access.Cache()}
		w.onUserChange = w.sessions.Invalidate
		w.control = auth.BearerFirst{Bearer: tokens, Fallback: w.sessions}
		if o := cfg.Auth.OAuth; o.Enabled {
			oauthLog := log.With("component", "oauth")
			srv, err := oauth.New(oauth.Config{PublicBaseURL: base, Store: st, Codec: codec, Sessions: w.sessions,
				Clients:        oauth.NewClients(o.Clients, nil, now, oauthLog, metrics),
				AccessTokenTTL: o.AccessTokenTTL.D(), IdleTTL: o.IdleTTL.D(), MaxTTL: cfg.Tokens.MaxTTL.D(),
				Now: now, Log: oauthLog, Metrics: metrics})
			if err != nil {
				return nil, fmt.Errorf("oauth: %w", err)
			}
			w.oauth = srv
		}
		w.visitor = &serve.CookieVisitor{Codec: codec, Bearer: tokens, Users: access,
			TTL: cfg.Auth.Session.TTL.D(), PublicBaseURL: base, Now: now, Links: cfg.BrowserLinksOn()}
		if cfg.IsDev() {
			log.Warn("publicBaseURL is http: cookies are sent without Secure and without the __Host-/__Secure- prefixes")
		}
	default:
		return nil, fmt.Errorf("unknown auth.provider %q", cfg.Auth.Provider)
	}
	// The login gets the same invalidation the admin endpoint gets. It is the only path that rewrites
	// is_admin, so without it a demotion this replica itself wrote at the user's own login would sit
	// behind a stale cached row for the rest of the 30 second window.
	w.login = &auth.Login{Provider: provider, Codec: codec, Store: st, Admins: cfg.Auth.Admins,
		AllowedEmailDomains: cfg.Auth.OIDC.AllowedEmailDomains, PublicBaseURL: base, BaseDomain: cfg.Server.BaseDomain,
		SessionTTL: cfg.Auth.Session.TTL.D(), Now: now, Log: authLog, OnUserChange: w.onUserChange,
		LinkSessionTTL: linkSessionTTL(cfg), DropURL: cfg.Server.DropURL, PreviewURL: cfg.Server.PreviewURL}
	return &w, nil
}

// Build constructs the application. It runs migrations when database.autoMigrate is true.
func Build(ctx context.Context, cfg *config.Config, log *slog.Logger) (*App, error) {
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Database.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			_ = st.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	bl, err := OpenBlob(ctx, cfg)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	if err := os.MkdirAll(cfg.Server.SpoolDir, 0o755); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("spool dir: %w", err)
	}
	// Anything left in the spool belongs to a deploy this process cannot finish, since a run's
	// scratch directory dies with the replica that made it.
	if err := clearDir(cfg.Server.SpoolDir); err != nil {
		log.Warn("could not clear spool dir", "dir", cfg.Server.SpoolDir, "error", err)
	}

	now := time.Now
	// One cache serves both the visitor check and the visibility decisions, so a member's row is one
	// read per window on a replica, not two.
	access := serve.NewStoreAccess(st, now)
	base := publicBaseURL(cfg)
	metrics := obs.NewMetrics(nil)
	// The pool's own counters, when the store is one that has a pool to report.
	if pooled, ok := st.(interface{ DB() *sql.DB }); ok {
		metrics.RegisterDBStats(pooled.DB())
	}
	authn, err := buildAuth(ctx, cfg, st, access, base, now, log, metrics)
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	// Every drop type has a series from startup, at zero, so a scrape before the reaper's first count
	// or while that count fails reads zero and not no data; the reaper replaces these values.
	zeros := make(map[string]int, len(store.Types))
	for _, t := range store.Types {
		zeros[t] = 0
	}
	metrics.SetDropsLive(zeros)
	// The cache directory is a deployment concern. An unusable directory stops startup; failures
	// after startup are observed here and fall through to the bucket without affecting readiness.
	// The hook owns the log and counter even when Open recovers a missing file or an eviction fails.
	//
	// The counter sees every failure. The log sees one line per operation per five seconds, carrying
	// the count of what was dropped in between: a volume that fails on every request must not turn
	// the load gate's 5,000 requests per second into 5,000 warn lines per second. A digest mismatch
	// is keyed by its own message, which names the object and both digests, so distinct corrupt
	// objects are each reported and repeats of one are not.
	cacheLogs := obs.NewLogLimiter(cacheLogInterval)
	objects, err := diskcache.New(cfg.Cache.Dir, int64(cfg.Cache.MaxBytes),
		diskcache.OnError(func(op string, err error) {
			metrics.CacheError("object", op)
			level, key := slog.LevelWarn, op
			if errors.Is(err, diskcache.ErrMismatch) {
				level, key = slog.LevelError, err.Error()
			}
			ok, suppressed := cacheLogs.Allow(key)
			if !ok {
				return
			}
			log.Log(context.Background(), level, "object cache failed", "op", op, "error", err, "suppressed", suppressed)
		}))
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("cache dir: %w", err)
	}
	// The drop host's lookup, which is the one that sees deleted rows: a visitor who followed a link
	// to a drop that has since been deleted is told that, rather than that the name was never used
	// (spec 5.2). The control plane keeps GetBySlug, where a deleted row is invisible and the name is
	// free again. The visitor is authenticated before this runs, so the deletion is named only to a
	// member, and spec 12 already lets any member read any drop.
	slugCache := serve.NewSlugCache(func(ctx context.Context, s string) (*store.Drop, error) {
		return st.Drops().GetBySlugIncludingDeleted(ctx, s)
	}, slugCacheTTL, now)
	manifests := serve.NewManifestCache(bl, int64(cfg.Cache.ManifestMaxBytes), metrics)

	svc := NewDeployService(cfg, st, bl, now, log.With("component", "deploy"), metrics, slugCache.Invalidate)
	checker, rules := svc.Slugs, svc.Retention

	// GracePeriod has no zero-value guard, unlike the reaper's other fields, and a zero grace period
	// purges a superseded deploy's objects on the first tick after the flip, underneath requests
	// that are still serving it. OnChange is the slug cache, or an expiry or delete stays invisible
	// on this replica until the entry's TTL lapses.
	rp := &reaper.Reaper{
		Store:         st,
		Blob:          bl,
		Interval:      cfg.Reaper.Interval.D(),
		GracePeriod:   cfg.Deploy.SupersededGracePeriod.D(),
		KeepHistory:   cfg.Deploy.KeepHistory,
		KeepDrafts:    cfg.Deploy.KeepDrafts,
		UploadTimeout: cfg.Server.Timeouts.Upload.D(),
		// PurgeGrace is twice the slug cache TTL: every replica's cache entry has lapsed and is
		// answering 404 for the drop before its objects are purged, rather than 503 from whichever
		// replica still has the old entry cached.
		PurgeGrace: 2 * slugCacheTTL,
		LeaseTTL:   reaperLeaseTTL,
		Now:        now,
		Log:        log.With("component", "reaper"),
		Metrics:    metrics,
		OnChange:   slugCache.Invalidate,
	}

	plat := serve.NewPlatform(serve.PlatformConfig{
		DBEnabled: cfg.Platform.DB.Enabled,
		Limits: store.DocLimits{MaxCollectionsPerDrop: cfg.Platform.DB.MaxCollectionsPerDrop, MaxDocsPerDrop: cfg.Platform.DB.MaxDocsPerDrop,
			MaxDocsPerMember: cfg.Platform.DB.MaxDocsPerMemberPerDrop, MaxBytesPerDrop: int64(cfg.Platform.DB.MaxBytesPerDrop), MaxDocBytes: int64(cfg.Platform.DB.MaxDocBytes)},
		WritesPerMinutePerMember: cfg.Platform.DB.WritesPerMinutePerMember, PublicBaseURL: base, Version: version.Version,
		AssetsEnabled: cfg.Platform.Assets.Enabled, AssetWritesPerMinutePerMember: cfg.Platform.Assets.WritesPerMinutePerMember,
		Defaults: limits.Defaults{MaxAssetSize: int64(cfg.Platform.Assets.MaxFileBytes), MaxAssetBytes: int64(cfg.Platform.Assets.MaxBytesPerDrop),
			MaxDocBytes: int64(cfg.Platform.DB.MaxBytesPerDrop)},
		UploadTimeout: cfg.Server.Timeouts.Upload.D(), SpoolDir: cfg.Server.SpoolDir,
	}, st, now, log.With("component", "platform"))
	plat.Metrics = metrics

	dropHandler := serve.New(
		serve.Config{
			DashboardURL:   cfg.Server.PublicOrigin(),
			MaxObjectBytes: int64(cfg.Cache.MaxObjectBytes),
		},
		// What the drop host reads past its slug cache when a slug resolves to a row with no deploy
		// serving: the row again, by id, and the drop's newest deploy, which is what tells a first
		// deploy that is running from one that failed. The reader is the serve package's own, rather
		// than a lookup assembled here, so the selection that decides which page a visitor sees has
		// one implementation and its tests exercise that one.
		// And who a drop may be shown to. The visitor principal on a drop host carries a user id and
		// nothing else, so the admin flag is the store's to say rather than the cookie's, which is
		// what this reader is for.
		slugCache, manifests, serve.NewStoreDropReader(st), access, objects, bl,
		authn.visitor, now, metrics, log.With("component", "serve"), plat)
	// The no-access page's ask for access (design 2026-12-06).
	dropHandler.SetAsks(serve.NewStoreAsks(st, now))

	// The Settings screen's configuration is marshalled once: nothing in it changes without a
	// restart. Redacted, because an admin's browser is not where the session secrets belong.
	settingsYAML, err := yaml.Marshal(cfg.Redacted())
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("settings: %w", err)
	}
	settings := func() api.SettingsRepr {
		s := api.SettingsRepr{Config: string(settingsYAML), Version: version.Version}
		if last := rp.LastRun(); !last.IsZero() {
			s.ReaperLastRun = &last
		}
		return s
	}

	draining := make(chan struct{})

	// The drop database's realtime half (design section 8.2): one listener per replica on the
	// store's own URL and channel, reading a notified document through the same store.
	var realtime *bus.Bus
	var notify func(context.Context) (float64, error)
	if cfg.Platform.DB.Enabled {
		pg, ok := st.(*postgres.DB)
		if !ok {
			return nil, fmt.Errorf("platform.db needs the Postgres store, got %T", st)
		}
		realtime = bus.New(bus.Config{
			MaxSubscribersPerDrop: cfg.Platform.DB.MaxSubscribersPerDrop, MaxSubscribersPerMember: cfg.Platform.DB.MaxSubscribersPerMember,
			MaxSubscribers: cfg.Platform.DB.MaxSubscribers, SubscriberQueue: cfg.Platform.DB.SubscriberQueue,
			ReplayBufferBytes: int64(cfg.Platform.DB.ReplayBufferBytes), IdleEviction: 5 * time.Minute,
		}, pg.URL(), pg.NotifyChannel(), func(ctx context.Context, drop, collection, id string) (*store.Doc, error) {
			d, err := st.Docs().Get(ctx, drop, collection, id)
			if errors.Is(err, store.ErrNotFound) {
				return nil, nil
			}
			return d, err
		}, platformMetrics{metrics}, log.With("component", "bus"))
		plat.Bus = realtime
		plat.Heartbeat = cfg.Platform.DB.Heartbeat.D()
		plat.Draining = draining
		notify = pg.NotifyQueueUsage
	}

	// Connectors (design 2026-10-26): one runtime per replica, its invalidations on the store's
	// connectors channel.
	var connectors *connector.Runtime
	var connURL, connChan string
	var mcpClient *mcpkind.Client
	if cfg.Connectors.Enabled {
		pg, ok := st.(*postgres.DB)
		if !ok {
			_ = st.Close()
			return nil, fmt.Errorf("connectors need the Postgres store, got %T", st)
		}
		connectors, err = connector.NewRuntime(connector.RuntimeConfig{CacheBytes: int64(cfg.Connectors.CacheBytes),
			RunsPerMinutePerDrop: cfg.Connectors.RunsPerMinutePerDrop, Secrets: cfg.Connectors.Secrets},
			st.Connectors(), now, log.With("component", "connectors"), metrics)
		if err != nil {
			_ = st.Close()
			return nil, err
		}
		// Sources that are MCP servers: members' own connections, and the calls made on them.
		mcpClient = &mcpkind.Client{Store: st, Sealer: connectors.Sealer(), Now: now, AllowHTTP: cfg.Connectors.MCP.AllowHTTP}
		mcpkind.Setup(mcpkind.Options{Client: mcpClient, PublicURL: cfg.Server.PublicBaseURL, AllowHTTP: cfg.Connectors.MCP.AllowHTTP})
		// Queries on a drop's own documents read them from the store.
		dockind.Setup(dockind.Options{Docs: DocsStore(cfg, st), Users: st.Users()})
		connURL, connChan = pg.URL(), pg.ConnectorsChannel()
		svc.Queries = ConnectorChecker(st, connectors)
		plat.Connectors = connectors
		if err := EnsureDocsSource(ctx, cfg, st, now(), log); err != nil {
			connectors.Close()
			_ = st.Close()
			return nil, err
		}
	}

	trusted, err := api.ParseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	instance := api.InstanceFromConfig(cfg, version.Version)
	adminSvc := &admin.Service{Store: st, Deploys: svc, Log: log.With("component", "admin"), Now: now,
		Connectors: connectors, ConnectorDefaults: cfg.Connectors.Defaults, Rechecks: &admin.Rechecks{},
		ListedQueries: cfg.Connectors.ListedQueries}
	if mcpClient != nil {
		adminSvc.MCP, adminSvc.PublicURL = mcpClient, cfg.Server.PublicBaseURL
		// A run that finds a member's connection refused forgets what it was known to offer.
		mcpClient.OnLost = adminSvc.ConnectionLost
	}
	if connectors != nil {
		// A version that starts or stops serving runs the serving hooks: its queries are re-checked.
		svc.OnServingChange, rp.OnServingChange = adminSvc.ServingChanged, adminSvc.ServingChanged
	}
	apiHandler := api.New(api.Deps{
		Store:                 st,
		Deploys:               svc,
		Auth:                  authn.control,
		Blob:                  bl,
		Slugs:                 checker,
		Retention:             rules,
		DropURL:               cfg.Server.DropURL,
		PreviewURL:            cfg.Server.PreviewURL,
		PublicOrigin:          cfg.Server.PublicOrigin(),
		TrustedProxies:        trusted,
		MaxZipBytes:           int64(cfg.Deploy.MaxZipBytes),
		LongPollMax:           cfg.Server.Timeouts.LongPollMax.D(),
		UploadTimeout:         cfg.Server.Timeouts.Upload.D(),
		Now:                   now,
		Log:                   log.With("component", "api"),
		OnChange:              slugCache.Invalidate,
		MaxCommentBytes:       cfg.Social.MaxCommentBytes,
		MaxAvatarBytes:        int64(cfg.Profiles.MaxAvatarBytes),
		MaxBioBytes:           cfg.Profiles.MaxBioBytes,
		TokenDefaultTTL:       cfg.Tokens.DefaultTTL.D(),
		BrowserLinkTTL:        browserLinkTTL(cfg),
		BrowserLinkSessionTTL: linkSessionTTL(cfg),
		TokenMaxTTL:           cfg.Tokens.MaxTTL.D(),
		OnUserChange:          authn.onUserChange,
		// The admin service's OnUserChange is the one above: api.New hands it over.
		Admin:    adminSvc,
		Settings: settings,
		Draining: draining,
		Instance: instance,
	})

	// The discovery document is built once, from the same base URL the cookie codec's scheme is read
	// from, so what it tells a client to send is what this server sets.
	docs, err := api.Docs(base, instance)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	// renewing mounts cookie renewal over one route's handler. It is scoped to the routes that use the
	// session, the API subtree and the dashboard, rather than wrapping the whole mux: the discovery
	// routes answer Cache-Control: public, RFC 9111 section 7.3 lets a shared cache store a response
	// carrying Set-Cookie, and a renewal there would put one caller's session and visitor cookies in
	// a body a cache may hand to the next caller. Keeping the auth routes out of it also means a
	// logout past half the TTL no longer re-issues the pair it is about to clear. In none mode there
	// is no session authenticator and nothing is wrapped. Each wrapper sits inside the mux and hands
	// the request on unchanged, so the per-endpoint route label the mux sets on that same request
	// pointer still reaches the metrics middleware above.
	renewing := func(h http.Handler) http.Handler {
		if authn.sessions == nil {
			return h
		}
		return authn.sessions.Renew(h)
	}
	controlMux := http.NewServeMux()
	controlMux.Handle("/api/v1/", renewing(apiHandler))
	// The auth routes and the four discovery routes are public (spec section 10): they mount outside
	// the authentication middleware, which lives inside api.New. The API subtree is what requires a
	// session or a token; the dashboard and the fallback below are deliberately public too, the first
	// because the page itself decides what to show a signed-out visitor and the second because a 404
	// reveals nothing.
	authn.login.Routes(controlMux)
	for _, p := range api.DiscoveryPaths {
		controlMux.Handle("GET "+p, docs)
	}
	// The MCP server is a client of the API handler in the same process (design 2026-09-25
	// section 5). It sits behind the token authenticator alone: a session is a browser, and the
	// transport is for agents holding a token, whether a member made it in the dashboard or an MCP
	// client got it from the OAuth server (design 2026-10-03). The API handler it is handed is the
	// unwrapped one, so an in-process call never touches cookie renewal, and the tool call's context
	// derives from the request below, so the API's event line carries this request's id.
	// fetch_from_drop is the one tool that reaches past the API, to the drop hosts' handler, which
	// checks the same bearer token itself.
	metadataURL := base + "/.well-known/oauth-protected-resource"
	mcpLog := log.With("component", "mcp")
	mcpFail := func(w http.ResponseWriter, r *http.Request, err error) {
		if !errors.Is(err, auth.ErrUnauthenticated) {
			mcpLog.Error("authentication failed", "path", r.URL.Path, "error", err)
			api.WriteProblem(w, r, http.StatusServiceUnavailable, "Authentication temporarily unavailable", "The credential could not be checked. Retry in a moment.")
			return
		}
		api.WriteMCPChallenge(w, r, authn.oauth != nil, metadataURL)
	}
	mcpHandler := mcpserver.New(mcpserver.Config{BrowserLinkTTL: browserLinkTTL(cfg), BrowserLinkSessionTTL: linkSessionTTL(cfg), API: apiHandler, Drops: dropHosts(cfg.Server.BaseDomain, dropHandler), PublicBaseURL: base, Version: version.Version,
		AgentsGuide: api.AgentsGuide(), PlatformGuide: api.RenderPlatformGuide(instance), Instance: instance, Log: mcpLog})
	// A tool call can carry a whole site inline (write_drop_files, up to 8 MB on the wire), so its body
	// reads under the upload budget rather than the default one the listener applies.
	controlMux.Handle("/mcp", BodyDeadline(cfg.Server.Timeouts.Upload.D(),
		api.SecurityHeaders(auth.Require(authn.bearer, mcpFail)(mcpHandler))))
	// With the OAuth server on, the protected-resource metadata (RFC 9728) names it as the resource's
	// authorization server, and the server mounts its own metadata, authorize and token routes. With
	// it off, neither document is served: the MCP authorization specification requires a resource's
	// metadata to name an authorization server, and a resource that has none should not publish a
	// document promising one. The metadata is served at the root path the WWW-Authenticate link
	// names and at the path RFC 9728 section 3.1 derives for <base>/mcp, which Claude Code tries first.
	if authn.oauth != nil {
		authn.oauth.Routes(controlMux)
		metadata, err := json.Marshal(map[string]any{
			"resource":                 base + "/mcp",
			"resource_name":            "dropshelf",
			"authorization_servers":    []string{authn.oauth.Issuer()},
			"bearer_methods_supported": []string{"header"},
			"resource_documentation":   base + "/docs/agents.md",
		})
		if err != nil {
			_ = st.Close()
			return nil, fmt.Errorf("protected-resource metadata: %w", err)
		}
		serveMetadata := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "public, max-age=300")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(metadata)
		}
		controlMux.HandleFunc("GET /.well-known/oauth-protected-resource", serveMetadata)
		controlMux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", serveMetadata)
	} else {
		// Without these the dashboard's fallback below would answer a client probing for OAuth, or a
		// sign-in link followed after OAuth was turned off, with the single-page app's HTML and a 200,
		// which reads as a malformed document rather than as "no OAuth here".
		noOAuth := func(w http.ResponseWriter, r *http.Request) {
			api.WriteProblem(w, r, http.StatusNotFound, "Not found", "This instance does not run an OAuth server; present a personal access token.")
		}
		for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", oauth.MetadataPath} {
			controlMux.HandleFunc("GET "+p, noOAuth)
		}
		controlMux.HandleFunc("/oauth/", noOAuth)
	}

	// The dashboard owns every control-plane path the API, auth and discovery routes do not: it serves
	// the single-page app for a route and problem+json for a file name it does not have. The problem
	// writer is passed in rather than copied, so internal/web keeps no RFC 9457 writer of its own.
	dashboard := web.Handler(api.WriteProblem)
	// The dashboard's own document is inside the renewal wrapper: a page load is exactly the request
	// that should keep a live tab's session alive. The drop hosts renew their own inside
	// serve.CookieVisitor.
	controlMux.Handle("GET /{$}", renewing(api.SecurityHeaders(dashboard)))
	// The fallback is deliberately outside the renewal wrapper. The API router registers nothing at /,
	// and only the four exact discovery paths are mounted above, so without it every other
	// control-plane path, /docs/anything-else included, would answer with net/http's plain-text 404
	// instead of a problem document; and every hashed asset is served through here. An immutable,
	// publicly cacheable asset response carrying Set-Cookie is exactly what RFC 9111 section 7.3 lets
	// a shared cache hand to the next caller, which is why only the exact root above renews.
	controlMux.Handle("/", api.SecurityHeaders(dashboard))

	// The three dependencies a request needs: the metadata store, the object store and the spool
	// directory every deploy stages its upload in. The answer is cached for readyCacheTTL, so a busy
	// load balancer cannot turn the probe into traffic of its own, and the spool check belongs inside
	// that cache with the other two rather than beside it: one probe per five seconds per replica is
	// what makes a filesystem call affordable here.
	health := obs.NewHealth(func(ctx context.Context) error {
		if err := st.Ping(ctx); err != nil {
			return fmt.Errorf("store: %w", err)
		}
		// blob.Store.Health and not a Head of a probe key. A key-level Head could not answer this:
		// a missing object is the ordinary case, so it has to be treated as healthy, and on S3 a
		// bucket that does not exist and an endpoint that is not the bucket's answer the same bare
		// 404 as a missing object. So readiness answered 200 for a nonexistent bucket while every
		// deploy would have failed. Health requires a positive answer about the container itself.
		if err := bl.Health(ctx); err != nil {
			return fmt.Errorf("blob: %w", err)
		}
		if err := spoolWritable(cfg.Server.SpoolDir); err != nil {
			return fmt.Errorf("spool: %w", err)
		}
		return nil
	}, readyCacheTTL)
	ops := http.NewServeMux()
	ops.HandleFunc("GET /healthz", health.Healthz)
	ops.HandleFunc("GET /readyz", health.Readyz)

	// One metrics middleware per host class, each directly around its own mux: the route label comes
	// from r.Pattern, which the mux sets on the request pointer it is handed, and every r.WithContext
	// in between makes a shallow copy the mux would write into instead.
	// Outside the metrics so the route label is still read from the mux. Every control-plane answer
	// names this server's version, and a CLI below compat.MinCLI is refused before it reaches a route.
	controlTree := compat.Middleware(version.Version, compat.MinCLI)(hostTree(metrics, log, "control", patternRoute, controlMux))
	dropTree := hostTree(metrics, log, "drop", serve.RouteLabel, dropHandler)
	// The ops mux carries the kubelet's probes, which are not request traffic and would only add a
	// series per probe, so it is recovered but not counted.
	opsTree := obs.Recover(log)(ops)

	handler := obs.RequestID(NewRouter(cfg.Server.BaseDomain, opsTree, controlTree, dropTree))

	return &App{cfg: cfg, log: log, store: st, metrics: metrics, deploys: svc, reaper: rp, handler: handler,
		health: health, draining: draining, bus: realtime, notify: notify, heartbeat: cfg.Platform.DB.Heartbeat.D(),
		connectors: connectors, admin: adminSvc, connURL: connURL, connChan: connChan}, nil
}

// platformMetrics hands the bus the platform collectors.
type platformMetrics struct{ m *obs.Metrics }

func (p platformMetrics) Subscribers(n int)   { p.m.PlatformSubscribers(n) }
func (p platformMetrics) Event(typ string)    { p.m.PlatformEvent(typ) }
func (p platformMetrics) ReplayBytes(n int64) { p.m.PlatformReplayBytes(n) }
func (p platformMetrics) Eviction()           { p.m.PlatformEviction() }
func (p platformMetrics) Overflow()           { p.m.PlatformOverflow() }
func (p platformMetrics) ListenerUp(up bool)  { p.m.PlatformListenerUp(up) }
func (p platformMetrics) Reconnect()          { p.m.PlatformReconnect() }
func (p platformMetrics) Lag(d time.Duration) { p.m.PlatformLag(d) }

// hostTree wraps one host class's handler. Recover is mounted inside the metrics middleware because
// Metrics.HTTP records after next.ServeHTTP with no defer, so a panic escaping it goes uncounted.
// Neither wrapper replaces the request, so the mux below still sets r.Pattern where metrics reads it.
func hostTree(m *obs.Metrics, log *slog.Logger, hostClass string, route func(*http.Request) string, h http.Handler) http.Handler {
	return m.HTTP(hostClass, route)(obs.Recover(log)(h))
}

// patternRoute labels a request with the mux pattern it matched, which is bounded by the routing
// table. An unmatched request is folded into one series rather than labelled with its path.
func patternRoute(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return "unmatched"
}

// spoolWritable establishes that the spool directory can still take a file, which is what every
// deploy does first: internal/deploy spools the upload there before it reads a byte of the zip. It
// is the readiness probe's third dependency, and it earned its place. Docker remounts a tmpfs mode
// 755 on start where it was 1777 on create, so a stopped and started stack comes back with a spool
// its unprivileged user cannot write in; the MkdirAll in Build still succeeds, because the directory
// is there, and without this check readiness answers 200 while every deploy answers 500.
//
// The probe runs at the kubelet's interval on every replica, so it is the cheapest thing that
// actually establishes the property: one create of an empty file and one unlink, no bytes written
// and no fsync. Asking the kernel for the permission bits instead would answer a different question,
// since a read-only mount, a full filesystem and a directory that has gone missing all refuse a
// create while the mode says write. Nothing is left behind, which matters as much: the spool is an
// emptyDir a 500MB deploy needs the room in.
//
// It takes no context deliberately. A create that is merely slow returns and reports the truth, so a
// loaded disk cannot make this a false negative; a filesystem wedged for longer than the kubelet's
// own probe timeout fails that probe from the outside, which is the same answer this would have
// given and the correct one, because a spool that cannot be written in that time cannot serve a
// deploy either.
func spoolWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".readyz-*")
	if err != nil {
		return err
	}
	name := f.Name()
	err = f.Close()
	// A directory that takes a create and refuses the unlink is not one a deploy can use: the spool
	// would grow by a file per probe and by every file a deploy spools. So it is reported rather than
	// logged and passed over, and the file it names is the evidence.
	if rmErr := os.Remove(name); rmErr != nil && err == nil {
		err = rmErr
	}
	return err
}

// clearDir removes the contents of dir but not dir itself.
func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Handler is the main listener's handler: ops, control plane and drop hosts.
func (a *App) Handler() http.Handler { return a.handler }

// MetricsHandler is the metrics listener's handler. It is never mounted on the main listener.
func (a *App) MetricsHandler() http.Handler {
	return metricsMux(a.metrics.Handler(), a.cfg.Server.Pprof)
}

// Addr is the address the main listener bound, empty until Run has begun serving. A configured port
// of 0 is resolved by the kernel, and this is where it becomes visible.
func (a *App) Addr() string {
	s, _ := a.addr.Load().(string)
	return s
}

// Run serves the main and metrics listeners and runs the reaper until ctx is cancelled, then drains.
func (a *App) Run(ctx context.Context) error {
	// Request contexts hang off reqCtx, not off ctx: Plan 2's decision 9 leaves an upload that can
	// still finish inside its own budget alone when SIGTERM arrives, so cancelling them is the
	// drain's last resort rather than its first move.
	reqCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	// handlers counts the goroutines inside the application handler. Forcing a listener closed does
	// not join them, and a handler still running can reach the store that Close is about to release.
	var handlers inflight

	main := NewHTTPServer(reqCtx, a.cfg.Server.Listen, handlers.track(BodyDeadline(a.cfg.Server.Timeouts.Default.D(), a.handler)),
		a.cfg.Server.Timeouts.ReadHeader.D(), a.cfg.Server.Timeouts.Idle.D())
	// BaseContext is handed the listener net/http is about to serve, which is the only place the
	// bound address can be read. The context it returns is the one NewHTTPServer set; this only
	// observes on the way past.
	base := main.BaseContext
	main.BaseContext = func(ln net.Listener) context.Context {
		a.addr.Store(ln.Addr().String())
		return base(ln)
	}
	// The metrics listener takes no bodies, but net/http still drains an unread one before it reuses
	// the connection, so a body there is bounded the same way.
	metricsSrv := NewHTTPServer(reqCtx, a.cfg.Server.MetricsListen, BodyDeadline(a.cfg.Server.Timeouts.Default.D(), a.MetricsHandler()),
		metricsReadHeaderTimeout, metricsIdleTimeout)

	errCh := make(chan error, 2)
	go func() { errCh <- main.ListenAndServe() }()
	go func() { errCh <- metricsSrv.ListenAndServe() }()

	rctx, cancelReaper := context.WithCancel(ctx)
	reaperDone := make(chan struct{})
	go func() {
		defer close(reaperDone)
		a.reaper.Run(rctx)
	}()
	// The realtime listener runs beside the reaper and stops when the drain begins, which closes
	// every stream ahead of the listener drain so browsers reconnect to a replica that is staying.
	// A stalled listener fills the notification queue and then every write fails, so the queue's
	// usage is sampled every heartbeat.
	busCtx, cancelBus := context.WithCancel(ctx)
	busDone := make(chan struct{})
	if a.bus != nil {
		go func() {
			defer close(busDone)
			_ = a.bus.Run(busCtx)
		}()
		go func() {
			t := time.NewTicker(a.heartbeat)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					if f, err := a.notify(busCtx); err == nil {
						a.metrics.PlatformNotifyQueue(f)
					}
				case <-busCtx.Done():
					return
				}
			}
		}()
	} else {
		close(busDone)
	}
	// The connectors runtime's listener and stats flush stop with the bus; the flush writes once more
	// on the way out, before the store closes.
	connDone := make(chan struct{})
	if a.connectors != nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = a.connectors.Listen(busCtx, a.connURL, a.connChan) }()
		go func() { defer wg.Done(); a.connectors.FlushLoop(busCtx) }()
		go func() { wg.Wait(); close(connDone) }()
	} else {
		close(connDone)
	}
	a.log.Info("dropshelf listening", "addr", a.cfg.Server.Listen, "metrics", a.cfg.Server.MetricsListen, "base_domain", a.cfg.Server.BaseDomain)

	var runErr error
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	case <-ctx.Done():
	}

	// Spec 10.2: readiness fails first so the load balancer stops sending traffic, long polls are
	// told to answer, the reaper stops, and then two drains run side by side: the listeners get
	// timeouts.default for in-flight requests, and background deploys get timeouts.shutdown before
	// the ones still running are cancelled and recorded as failed. Nothing touches the store after
	// both have finished, and Close runs after that. The listener drain is the one written out here
	// rather than in a goroutine of its own, because what happens when it runs out of time, below,
	// is what makes the deploy join underneath it mean anything.
	a.log.Info("draining", "listeners", a.cfg.Server.Timeouts.Default.D(), "deploys", a.cfg.Server.Timeouts.Shutdown.D())
	a.health.SetShuttingDown()
	close(a.draining)
	cancelReaper()
	cancelBus()

	// The deploy drain runs alongside the listener drain, on its own budget.
	var drains sync.WaitGroup
	drains.Add(1)
	go func() {
		defer drains.Done()
		deployCtx, cancel := context.WithTimeout(context.Background(), a.cfg.Server.Timeouts.Shutdown.D())
		defer cancel()
		a.deploys.Shutdown(deployCtx)
	}()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), a.cfg.Server.Timeouts.Default.D())
	mainErr := main.Shutdown(shutdownCtx)
	metricsErr := metricsSrv.Shutdown(shutdownCtx)
	cancelShutdown()
	if mainErr != nil || metricsErr != nil {
		a.log.Warn("listener shutdown reported an error", "main", mainErr, "metrics", metricsErr)
	}
	// A Shutdown that reports its deadline left the connections open and their handlers running, and
	// an upload handler's own deadline is far longer than this budget, so it can still be reading a
	// body or calling into the deploy service and the store. The requests are cancelled first, which
	// is decision 9's one exception: the budget that decision was protecting is already gone. Then the
	// listeners are forced closed, because a cancelled context does not reach a handler blocked on a
	// socket read and only a closed connection ends that. Then the handlers are joined, because
	// closing a connection does not wait for the goroutine serving it. Only after all three does
	// joining the deploy service mean anything, and only then may Close release the store.
	forced := errors.Is(mainErr, context.DeadlineExceeded) || errors.Is(metricsErr, context.DeadlineExceeded)
	if forced {
		cancelRequests()
		if err := main.Close(); err != nil {
			a.log.Warn("forcing the main listener closed", "error", err)
		}
		if err := metricsSrv.Close(); err != nil {
			a.log.Warn("forcing the metrics listener closed", "error", err)
		}
		joinCtx, cancelJoin := context.WithTimeout(context.Background(), forcedJoinBudget)
		joined := handlers.join(joinCtx)
		cancelJoin()
		if !joined {
			// Nothing below can wait for what is stuck. The deploy joins hold the store open only for a
			// handler that holds a deploy admission; a handler wedged anywhere else is not counted by
			// them, so Close may run underneath it and that handler's next store call fails. This log
			// line is the whole remedy: the pod's termination grace period is the outer bound either
			// way, and refusing to exit would only trade a failed call for a SIGKILL.
			a.log.Error("handlers still running after the forced close", "handlers", handlers.count(), "budget", forcedJoinBudget)
		}
	}
	// Both deploy joins land here. The first is the drain on its own budget; the second covers a
	// request that had been admitted but had not launched its run when the drain began, which the
	// listeners above are what ended. Nothing can start a deploy any more, because Shutdown left the
	// service refusing them, so once these return the store has no users left and Close may run.
	drains.Wait()
	a.deploys.Wait()
	<-reaperDone
	<-busDone
	<-connDone
	a.log.Info("drain complete", "forced", forced)
	return runErr
}

// inflight counts the handler goroutines a server is running, so a drain that had to force its
// listeners closed can wait for them: closing a connection does not join the goroutine serving it,
// and that goroutine can still reach the store.
//
// It is a mutex and a counter rather than a sync.WaitGroup deliberately. The join runs while
// connections are being closed under handlers that may still be dispatching a request read from a
// connection's buffer, and sync.WaitGroup forbids an Add that takes the counter off zero while a
// Wait is in progress. A counter has no such rule, and net/http's own Shutdown polls for the same
// reason.
type inflight struct {
	mu sync.Mutex
	n  int
}

// track wraps h so that every request in it is counted for as long as the handler runs.
func (i *inflight) track(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i.mu.Lock()
		i.n++
		i.mu.Unlock()
		defer func() {
			i.mu.Lock()
			i.n--
			i.mu.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

func (i *inflight) count() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.n
}

// join waits until no handler is running or ctx is done, and reports whether the handlers are gone.
func (i *inflight) join(ctx context.Context) bool {
	for {
		if i.count() == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(forcedJoinPoll):
		}
	}
}

// Close releases the store. It must not be called before Run has returned.
func (a *App) Close() error {
	if a.connectors != nil {
		// A scope re-check still planning finishes before its pools close; past the deadline it is
		// cut short, and the queries it did not reach keep their state until the next scope change.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if !a.admin.WaitRechecksFor(ctx) {
			a.log.Error("a scope re-check was still running at shutdown; save the source's scope again to finish it")
		}
		cancel()
		// The counters of requests that finished during the drain, after FlushLoop's last flush.
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		a.connectors.Flush(ctx)
		cancel()
		a.connectors.Close()
	}
	return a.store.Close()
}

// browserLinkTTL is how long an unopened browser link lasts, and zero, which switches the routes off,
// when the instance does not serve them.
func browserLinkTTL(cfg *config.Config) time.Duration {
	if !cfg.BrowserLinksOn() {
		return 0
	}
	return cfg.Auth.BrowserLinks.TTL.D()
}

// linkSessionTTL is how long a browser link's session lasts, and zero, which mounts no route for
// opening links, when the instance does not serve them.
func linkSessionTTL(cfg *config.Config) time.Duration {
	if !cfg.BrowserLinksOn() {
		return 0
	}
	return cfg.Auth.BrowserLinks.SessionTTL.D()
}
