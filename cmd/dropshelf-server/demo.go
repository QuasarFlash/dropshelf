package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/demos"
	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/store"
)

// demo install deploys the embedded demo drops as the disabled system user (design 2026-09-29
// identity, agent discovery and demo sites, section 14). The chart runs it as a post-install hook,
// make compose-up and make demo run it for the development stacks, and an operator runs it inside a
// pod with --again to bring a removed demo back. It is the one toolbox verb that deploys: it opens
// the blob store and builds the deploy service exactly as the server does, so a demo meets the
// instance's limits and rules.
//
// Exit codes: 0 done (a run that finds the demos installed and does nothing is done), 1 failure,
// 2 usage.

const usageDemo = `usage: dropshelf-server demo install [--again] [--config path] [--json]
       --again installs missing demos and repairs links between them
       dropshelf-server demo mcp-server [--addr :8090] [--base url] [--users a,b]
       serves a demo MCP server for the development stack`

func demoCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 2 && args[1] == "mcp-server" {
		return demoMCPCommand(args[2:], stdout, stderr)
	}
	if len(args) < 2 || args[1] != "install" {
		_, _ = fmt.Fprintln(stderr, usageDemo)
		return 2
	}
	fs := flag.NewFlagSet("demo install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", os.Getenv("DROPSHELF_CONFIG"), "path to config.yaml")
	asJSON := fs.Bool("json", false, "machine-readable output")
	again := fs.Bool("again", false, "install missing demos and repair links between them")
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, usageDemo)
		return 2
	}
	cfg, err := config.Load(*path, os.LookupEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	ctx := context.Background()
	st, err := openStore(cfg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = st.Close() }()
	// The chart's post-install hook can run before any server has migrated, since the default
	// migrations.mode migrates at server startup and Helm does not wait for the pods, and a hook
	// that fails is never retried. So the verb migrates as serve does when database.autoMigrate is
	// on; Migrate serialises on an advisory lock, so a server starting beside it is safe.
	if cfg.Database.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			_, _ = fmt.Fprintln(stderr, fmt.Errorf("migrate: %w", err))
			return 1
		}
	}
	applied, known, err := st.SchemaVersion(ctx)
	if err == nil {
		err = schemaError(cfg, *path, applied, known)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	log := obs.NewLogger(cfg.Log.Level, cfg.Log.Format, stderr)
	events := io.Writer(stderr)
	if cl := openContainerLog(stderr); cl != nil {
		defer func() { _ = cl.Close() }()
		events = teeWriter{primary: stderr, second: cl}
	}
	eventLog := obs.NewLogger(cfg.Log.Level, cfg.Log.Format, events)
	bl, err := server.OpenBlob(ctx, cfg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := os.MkdirAll(cfg.Server.SpoolDir, 0o755); err != nil {
		_, _ = fmt.Fprintln(stderr, fmt.Errorf("spool dir: %w", err))
		return 1
	}
	// Its own metrics registry: nothing scrapes a one-shot process, and the deploy service records
	// every finished deploy on one.
	svc := server.NewDeployService(cfg, st, bl, time.Now, log.With("component", "deploy"), obs.NewMetrics(nil), nil)
	host, _ := os.Hostname()
	d := &demoInstaller{cfg: cfg, st: st, svc: svc, events: eventLog.With("component", "demo"), again: *again, json: *asJSON, stdout: stdout, host: host, now: time.Now}
	// Connectors, when on: the signups and issues demos' queries meet the check a member's deploy
	// meets, and their sources are registered through the admin service, as an operator.
	if cfg.Connectors.Enabled {
		rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 1, Secrets: cfg.Connectors.Secrets},
			st.Connectors(), time.Now, log.With("component", "connectors"), nil)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		defer rt.Close()
		// MCP sources as the server sees them: the issues demo's tracker is checked against the
		// instance's connectors.mcp.allowHTTP, and its tools are read when its calls deploy.
		mcpkind.Setup(mcpkind.Options{Client: &mcpkind.Client{Store: st, Sealer: rt.Sealer(), Now: time.Now, AllowHTTP: cfg.Connectors.MCP.AllowHTTP},
			PublicURL: cfg.Server.PublicBaseURL, AllowHTTP: cfg.Connectors.MCP.AllowHTTP})
		dockind.Setup(dockind.Options{Docs: server.DocsStore(cfg, st), Users: st.Users()})
		svc.Queries = server.ConnectorChecker(st, rt)
		if err := server.EnsureDocsSource(ctx, cfg, st, time.Now(), log); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		d.admin = &admin.Service{Store: st, Deploys: svc, Log: eventLog.With("component", "admin"), Now: time.Now,
			Connectors: rt, ConnectorDefaults: cfg.Connectors.Defaults, Rechecks: &admin.Rechecks{},
			ListedQueries: cfg.Connectors.ListedQueries}
		defer d.admin.WaitRechecks()
	}
	code, err := d.run(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return code
}

type demoInstaller struct {
	// admin registers the signups and issues demos' sources; nil when connectors are off.
	admin  *admin.Service
	cfg    *config.Config
	st     store.Store
	svc    *deploy.Service
	events *slog.Logger
	again  bool
	json   bool
	stdout io.Writer
	host   string
	now    func() time.Time
}

// demoLine is one demo's outcome.
type demoLine struct {
	Slug   string `json:"slug"`
	Status string `json:"status"` // installed, repaired, skipped, failed
	URL    string `json:"url,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type demoReport struct {
	User        string     `json:"user"`
	InstalledAt *time.Time `json:"installedAt"`
	Drops       []demoLine `json:"drops"`
}

func (d *demoInstaller) run(ctx context.Context) (int, error) {
	user, installedAt, err := d.ensureUser(ctx)
	if err != nil {
		return 1, err
	}
	if installedAt != nil && !d.again {
		return 0, d.print(demoReport{User: user.ID, InstalledAt: installedAt, Drops: []demoLine{}}, func(w io.Writer) {
			_, _ = fmt.Fprintf(w, "demo drops were installed on %s; nothing to do (--again installs missing demos and repairs links)\n", installedAt.Format(time.RFC3339))
		})
	}
	// KindNone is the closest kind: a principal that presented no credential. The deploy service reads
	// only the id; the kind names nothing it stores.
	principal := auth.Principal{UserID: user.ID, Email: user.Email, Name: user.Name, Kind: auth.KindNone}
	rep := demoReport{User: user.ID, InstalledAt: installedAt}
	// Several demos link to each other. Plan them together so a successful
	// first install needs just one version per site.
	links := demos.Links{Dashboard: d.cfg.Server.PublicOrigin(), Sites: make(map[string]string)}
	live := make(map[string]*store.Drop)
	for _, dm := range demos.All {
		drop, reason, err := d.plan(ctx, user.ID, dm)
		if err != nil {
			return 1, err
		}
		line := demoLine{Slug: dm.Slug}
		if reason != "" {
			line.Status, line.Reason = "skipped", reason
		} else {
			links.Sites[dm.ID()] = d.cfg.Server.DropURL(dm.Slug)
			live[dm.Slug] = drop
		}
		rep.Drops = append(rep.Drops, line)
	}

	failed := false
	for i, dm := range demos.All {
		line := &rep.Drops[i]
		if line.Status != "" {
			continue
		}
		drop := live[dm.Slug]
		// Never publish a new gallery with missing sites or starter files.
		if failed && dm.ID() == "welcome" {
			line.Status, line.Reason = "skipped", "waiting for failed demos to install"
			if drop == nil {
				delete(links.Sites, dm.ID())
			}
			continue
		}
		if drop == nil {
			created, err := d.deploy(ctx, principal, dm, links)
			if err != nil {
				line.Status, line.Reason, failed = "failed", err.Error(), true
				delete(links.Sites, dm.ID())
				continue
			}
			live[dm.Slug] = created
			line.Status, line.URL = "installed", links.Sites[dm.ID()]
			continue
		}
		if err := d.writeDocs(ctx, principal, drop.ID, dm); err != nil {
			line.Status, line.Reason, failed = "failed", err.Error(), true
			continue
		}
		line.Status, line.Reason = "skipped", "already installed"
		if err := d.repairLinks(ctx, principal, dm, drop, links, line); err != nil {
			line.Status, line.Reason, failed = "failed", err.Error(), true
		}
	}
	// A later failure can invalidate a link in an earlier site. Repair
	// those links against the final set, including links back to Welcome.
	if failed {
		for i, dm := range demos.All {
			line, drop := &rep.Drops[i], live[dm.Slug]
			if drop == nil || line.Status == "failed" || dm.ID() == "welcome" {
				continue
			}
			if err := d.repairLinks(ctx, principal, dm, drop, links, line); err != nil {
				line.Status, line.Reason, line.URL = "failed", err.Error(), ""
			}
		}
	}
	// The marker only after a run in which nothing failed: a skip is a decision, a failure is not.
	if installedAt == nil && !failed {
		if err := d.markInstalled(ctx, user); err != nil {
			return 1, err
		}
	}
	var installed, repaired []string
	for _, line := range rep.Drops {
		switch line.Status {
		case "installed":
			installed = append(installed, line.Slug)
		case "repaired":
			repaired = append(repaired, line.Slug)
		}
	}
	if len(installed)+len(repaired) > 0 {
		obs.LogEvent(d.events, obs.Event{Name: "demo.install", ActorKind: obs.ActorOperator, Source: obs.SourceCLI,
			TargetKind: "user", Target: user.ID, Details: map[string]any{"installed": installed, "repaired": repaired, "host": d.host}})
	}
	err = d.print(rep, func(w io.Writer) {
		for _, l := range rep.Drops {
			switch l.Status {
			case "installed", "repaired":
				_, _ = fmt.Fprintf(w, "%s  %s  %s\n", l.Slug, l.Status, l.URL)
			default:
				_, _ = fmt.Fprintf(w, "%s  %s: %s\n", l.Slug, l.Status, l.Reason)
			}
		}
	})
	if err != nil {
		return 1, err
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

// ensureUser finds the demo user by its identity row, the install marker, or else by its email,
// creating the user disabled the way auth.NewNone creates the local user when there is neither. It
// never writes the marker: markInstalled does, after a run in which nothing failed, so a first run
// whose deploys fail leaves the next run a first run too, and its user is reused.
func (d *demoInstaller) ensureUser(ctx context.Context) (*store.User, *time.Time, error) {
	var user *store.User
	var installedAt *time.Time
	err := d.st.Tx(ctx, func(tx store.Store) error {
		id, err := tx.Identities().Get(ctx, demos.Subject)
		switch {
		case err == nil:
			at := id.CreatedAt
			installedAt = &at
			user, err = tx.Users().Get(ctx, id.UserID)
			return err
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		user, err = tx.Users().GetByEmail(ctx, demos.Email)
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		now := d.now().UTC()
		user = &store.User{ID: ulid.Make().String(), Email: demos.Email, Name: demos.Name, CreatedAt: now, LastLoginAt: now, DisabledAt: &now}
		return tx.Users().Create(ctx, user)
	})
	return user, installedAt, err
}

// markInstalled writes the identity row that tells every later run the demos were installed once.
func (d *demoInstaller) markInstalled(ctx context.Context, user *store.User) error {
	now := d.now().UTC()
	return d.st.Identities().Create(ctx, &store.Identity{Subject: demos.Subject, UserID: user.ID, CreatedAt: now, LastLoginAt: now})
}

// plan returns an existing installer-managed site, a free name (nil with no
// reason), or the reason to skip this example. Only registration needs the
// setup URL. A server pod can reuse a source registered by the install Job.
func (d *demoInstaller) plan(ctx context.Context, owner string, dm demos.Demo) (*store.Drop, string, error) {
	switch {
	case dm.NeedsDB && !d.cfg.Platform.DB.Enabled:
		return nil, "drop database not enabled", nil
	case dm.NeedsAssets && !d.cfg.Platform.Assets.Enabled:
		return nil, "uploaded assets not enabled", nil
	case (dm.NeedsConnectors || dm.NeedsTracker) && !d.cfg.Connectors.Enabled:
		return nil, "connectors not enabled", nil
	}
	var source, missing string
	switch {
	case dm.NeedsConnectors && (os.Getenv(demoWarehouseEnv) == "" || os.Getenv(demoSecretEnv) == ""):
		source, missing = demoSource, "no demo warehouse: set "+demoWarehouseEnv+" and "+demoSecretEnv
	case dm.NeedsTracker && os.Getenv(demoTrackerEnv) == "":
		source, missing = demoTrackerSource, "no demo tracker: set "+demoTrackerEnv
	}
	if source != "" {
		_, err := d.st.Connectors().GetSourceByName(ctx, source)
		if errors.Is(err, store.ErrNotFound) {
			return nil, missing, nil
		}
		if err != nil {
			return nil, "", err
		}
	}
	drop, err := d.st.Drops().GetBySlug(ctx, dm.Slug)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if drop.OwnerID != owner || drop.CurrentDeployID == nil {
		return nil, "name taken", nil
	}
	live, err := d.st.Deploys().Get(ctx, *drop.CurrentDeployID)
	if err != nil {
		return nil, "", err
	}
	if live.Source != "demo" || live.CreatedBy != owner || live.Status != store.DeployLive {
		return nil, "version published outside the demo installer", nil
	}
	return drop, "", nil
}

// build is a demo's files as this instance can publish them. A demo whose page saves documents
// lists queries on them, which need connectors and the built-in documents source: where either is
// missing the queries file is left out of the site and its starter kit, and the page works as it
// does without it.
func (d *demoInstaller) build(ctx context.Context, dm demos.Demo, links demos.Links) (demos.Site, error) {
	if dm.ListsDocuments() {
		ok := d.cfg.Connectors.Enabled
		if ok {
			src, err := d.st.Connectors().GetSourceByName(ctx, connector.DocsSource)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			ok = err == nil && connector.BuiltIn(src)
		}
		dm.WithoutQueries = !ok
	}
	return demos.Build(dm, links)
}

func (d *demoInstaller) deploy(ctx context.Context, p auth.Principal, dm demos.Demo, links demos.Links) (*store.Drop, error) {
	if dm.NeedsConnectors {
		if err := d.ensureWarehouse(ctx); err != nil {
			return nil, err
		}
	}
	if dm.NeedsTracker {
		if err := d.ensureTracker(ctx); err != nil {
			return nil, err
		}
	}
	site, err := d.build(ctx, dm, links)
	if err != nil {
		return nil, err
	}
	b, err := site.Zip()
	if err != nil {
		return nil, err
	}
	res, err := d.svc.Create(ctx, deploy.Request{Type: store.TypeSite, Principal: p, Slug: dm.Slug, Name: &dm.Title, Retention: d.retention(), Visibility: store.VisibilityPublic,
		Body: bytes.NewReader(b), ContentLength: int64(len(b)), Source: "demo"})
	if err != nil {
		return nil, err
	}
	if err := d.waitLive(ctx, res.Deploy.ID); err != nil {
		return nil, err
	}
	res.Drop.CurrentDeployID = &res.Deploy.ID
	return res.Drop, d.writeDocs(ctx, p, res.Drop.ID, dm)
}

// repairLinks only publishes a new version if the generated links changed
// and the rest of the live site still matches this build.
func (d *demoInstaller) repairLinks(ctx context.Context, p auth.Principal, dm demos.Demo, drop *store.Drop, links demos.Links, line *demoLine) error {
	base := *drop.CurrentDeployID
	current, err := deploy.ReadManifest(ctx, d.svc.Blob, drop.ID, base)
	if err != nil {
		return err
	}
	site, err := d.build(ctx, dm, links)
	if err != nil {
		return err
	}
	if len(site) != len(current.Files) {
		return nil
	}
	changed := false
	for name, data := range site {
		file, exists := current.Files[name]
		if exists && file.SHA256 == fmt.Sprintf("%x", sha256.Sum256(data)) {
			continue
		}
		if !exists || !demos.GeneratedFromLinks(name) {
			return nil
		}
		changed = true
	}
	if !changed {
		return nil
	}
	b, err := site.Zip()
	if err != nil {
		return err
	}
	res, err := d.svc.Redeploy(ctx, drop, deploy.Request{Principal: p, Type: store.TypeSite, Base: base, Source: "demo",
		Body: bytes.NewReader(b), ContentLength: int64(len(b))})
	if err != nil {
		return err
	}
	if err := d.waitLive(ctx, res.Deploy.ID); err != nil {
		return err
	}
	drop.CurrentDeployID = &res.Deploy.ID
	if line.Status != "installed" {
		line.Status, line.URL, line.Reason = "repaired", links.Sites[dm.ID()], ""
	}
	return nil
}

func (d *demoInstaller) waitLive(ctx context.Context, id string) error {
	d.svc.Wait()
	dep, err := d.st.Deploys().Get(ctx, id)
	if err != nil {
		return err
	}
	if dep.Status != store.DeployLive {
		return fmt.Errorf("deploy %s finished %s: %s", dep.ID, dep.Status, dep.Error)
	}
	return nil
}

// writeDocs creates the demo's starting documents as the drop's owner, under the instance's own
// database limits. One that exists is left as it is: it may have been renamed since.
func (d *demoInstaller) writeDocs(ctx context.Context, p auth.Principal, dropID string, dm demos.Demo) error {
	db := d.cfg.Platform.DB
	if !db.Enabled {
		return nil
	}
	lim := store.DocLimits{MaxCollectionsPerDrop: db.MaxCollectionsPerDrop, MaxDocsPerDrop: db.MaxDocsPerDrop,
		MaxDocsPerMember: db.MaxDocsPerMemberPerDrop, MaxBytesPerDrop: int64(db.MaxBytesPerDrop), MaxDocBytes: int64(db.MaxDocBytes)}
	now := d.now()
	for _, doc := range dm.Docs {
		_, err := d.st.Docs().Create(ctx, &store.Doc{DropID: dropID, Collection: doc.Collection, ID: doc.ID, Data: doc.Data,
			CreatedBy: p.UserID, UpdatedBy: p.UserID, CreatedAt: now, UpdatedAt: now}, store.Actor{UserID: p.UserID, Editor: true}, lim)
		if err != nil && !errors.Is(err, store.ErrConflict) {
			return fmt.Errorf("document %s/%s: %w", doc.Collection, doc.ID, err)
		}
	}
	return nil
}

// retention is forever, which the design asks for, unless the instance forbids it, in which case
// the longest retention it allows: a demo that expires is better than an install that fails.
func (d *demoInstaller) retention() string {
	rules := retention.RulesFrom(d.cfg.Retention)
	if rules.AllowForever {
		return "forever"
	}
	return fmt.Sprintf("%dd", rules.MaxCustom)
}

func (d *demoInstaller) print(v any, plain func(w io.Writer)) error {
	if d.json {
		return json.NewEncoder(d.stdout).Encode(v)
	}
	plain(d.stdout)
	return nil
}

// The signups demo's warehouse: a Postgres URL without its password, and the password, which the
// source names by reference so it stays in the environment of every process that reads it.
const (
	demoWarehouseEnv = "DROPSHELF_DEMO_WAREHOUSE_URL"
	demoSecretEnv    = "DROPSHELF_CONNECTOR_DEMO"
	demoSource       = "demo-warehouse"
)

// ensureWarehouse registers the demo warehouse as a source with one grant, the demo user's, on its
// marketing schema, unless a source of that name is there already.
func (d *demoInstaller) ensureWarehouse(ctx context.Context) error {
	if _, err := d.st.Connectors().GetSourceByName(ctx, demoSource); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	u, err := url.Parse(os.Getenv(demoWarehouseEnv))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s is not a postgres:// URL", demoWarehouseEnv)
	}
	pg := map[string]any{"host": u.Hostname(), "database": strings.TrimPrefix(u.Path, "/"), "user": u.User.Username()}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return fmt.Errorf("%s: port %q", demoWarehouseEnv, p)
		}
		pg["port"] = n
	}
	if m := u.Query().Get("sslmode"); m != "" {
		pg["sslmode"] = m
	}
	cfg, err := json.Marshal(pg)
	if err != nil {
		return err
	}
	ref := "${" + demoSecretEnv + "}"
	_, err = d.admin.CreateSource(ctx, admin.Actor{Kind: obs.ActorOperator, Source: obs.SourceCLI, Host: d.host}, admin.SourceInput{
		Name: demoSource, Driver: "postgres", Config: cfg, Secret: &ref,
		Grants: []store.SourceGrant{{Kind: store.GrantEmail, Value: demos.Email, Scope: []store.ScopeEntry{{Schema: "marketing"}}}}})
	return err
}

// The issues demo's tracker: the address of demo mcp-server's /tracker/mcp, an MCP server that asks
// nobody to sign in, so the demo's calls run for every visitor with no connection to make.
const (
	demoTrackerEnv    = "DROPSHELF_DEMO_TRACKER_URL"
	demoTrackerSource = "demo-tracker"
)

// ensureTracker registers the demo tracker as an MCP source with auth none, allowing every tool
// that says it only reads, unless a source of that name is there already.
func (d *demoInstaller) ensureTracker(ctx context.Context) error {
	if _, err := d.st.Connectors().GetSourceByName(ctx, demoTrackerSource); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	cfg, err := json.Marshal(map[string]any{"url": os.Getenv(demoTrackerEnv), "auth": mcpkind.AuthNone, "allow": mcpkind.AllowReadOnly})
	if err != nil {
		return err
	}
	_, err = d.admin.CreateSource(ctx, admin.Actor{Kind: obs.ActorOperator, Source: obs.SourceCLI, Host: d.host}, admin.SourceInput{
		Name: demoTrackerSource, Driver: mcpkind.Driver, Config: cfg})
	return err
}
