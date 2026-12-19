package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/demos"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/connectortest"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/store"
)

// demoConfig is a migrated Postgres schema of its own, an fs blob root and a spool in a temporary
// directory, with the drop database on or off.
// demoConfig turns the drop database and uploaded assets on together, or both off.
func demoConfig(t *testing.T, dbOn bool, extra ...string) string {
	t.Helper()
	return demoConfigWith(t, dbOn, dbOn, extra...)
}

func demoConfigWith(t *testing.T, dbOn, filesOn bool, extra ...string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	on, files := "false", "false"
	if dbOn {
		on = "true"
	}
	if filesOn {
		files = "true"
	}
	require.NoError(t, os.WriteFile(cfg, []byte(`
server: { baseDomain: drop.localhost, publicBaseURL: http://drop.localhost:8080, spoolDir: `+dir+`/spool }
database: { driver: postgres, url: "`+lifecycletest.PostgresURL(t)+`" }
storage: { driver: fs, fs: { root: `+dir+`/blobs } }
cache: { dir: `+dir+`/cache }
auth: { provider: none }
platform: { db: { enabled: `+on+` }, assets: { enabled: `+files+` } }
log: { level: info, format: json }
`+strings.Join(extra, "\n")+"\n"), 0o600))
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	require.NoError(t, st.Migrate(context.Background()))
	return cfg
}

// bareDemoConfig is demoConfig on a schema no server has touched, the way a chart's post-install
// hook can find the database when the servers migrate at startup and have not done so yet.
func bareDemoConfig(t *testing.T, autoMigrate bool) string {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte(`
server: { baseDomain: drop.localhost, publicBaseURL: http://drop.localhost:8080, spoolDir: `+dir+`/spool }
database: { driver: postgres, url: "`+lifecycletest.PostgresBare(t)+`", autoMigrate: `+strconv.FormatBool(autoMigrate)+` }
storage: { driver: fs, fs: { root: `+dir+`/blobs } }
cache: { dir: `+dir+`/cache }
auth: { provider: none }
platform: { db: { enabled: true } }
log: { level: info, format: json }
`), 0o600))
	return cfg
}

func openDemoStore(t *testing.T, cfg string) store.Store {
	t.Helper()
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

type demoJSON struct {
	User        string     `json:"user"`
	InstalledAt *string    `json:"installedAt"`
	Drops       []demoLine `json:"drops"`
}

// line is the report's line for slug.
func (r demoJSON) line(t *testing.T, slug string) demoLine {
	t.Helper()
	for _, l := range r.Drops {
		if l.Slug == slug {
			return l
		}
	}
	require.Failf(t, "no line", "%s is not in %+v", slug, r.Drops)
	return demoLine{}
}

func installDemos(t *testing.T, cfg string, args ...string) (int, demoJSON, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"demo", "install", "--config", cfg, "--json"}, args...), &out, &errb)
	var rep demoJSON
	if out.Len() > 0 {
		require.NoError(t, json.Unmarshal(out.Bytes(), &rep), out.String())
	}
	return code, rep, errb.String()
}

func TestDemoInstallDeploysEveryDropAsTheDisabledSystemUser(t *testing.T) {
	cfg := demoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	require.Len(t, rep.Drops, len(demos.All))
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker {
			continue
		}
		s := rep.line(t, d.Slug)
		require.Equal(t, "installed", s.Status, s.Slug)
		require.Equal(t, "http://"+s.Slug+".drop.localhost:8080", s.URL)
	}
	requireSalesSkipped(t, rep, "connectors not enabled")
	st := openDemoStore(t, cfg)
	ctx := context.Background()
	id, err := st.Identities().Get(ctx, demos.Subject)
	require.NoError(t, err)
	u, err := st.Users().Get(ctx, id.UserID)
	require.NoError(t, err)
	require.Equal(t, rep.User, u.ID)
	require.Equal(t, demos.Email, u.Email)
	require.Equal(t, demos.Name, u.Name)
	require.False(t, u.IsAdmin)
	require.NotNil(t, u.DisabledAt, "disabled from birth: nothing can ever act as it")
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker {
			continue
		}
		drop, err := st.Drops().GetBySlug(ctx, d.Slug)
		require.NoError(t, err, d.Slug)
		require.Equal(t, u.ID, drop.OwnerID)
		require.Equal(t, d.Title, *drop.Name)
		require.Equal(t, store.VisibilityPublic, drop.Visibility)
		require.Nil(t, drop.RetentionDays, "forever")
		require.NotNil(t, drop.CurrentDeployID, "live")
		dep, err := st.Deploys().Get(ctx, *drop.CurrentDeployID)
		require.NoError(t, err)
		require.Equal(t, store.DeployLive, dep.Status)
		require.Equal(t, "demo", dep.Source)
	}
	require.Contains(t, errs, `"event":"demo.install"`)
}

// The photo wall's title is a document the installer writes as the drop's owner, so only the owner,
// an editor or an admin can rename the board.
func TestDemoInstallWritesTheDemosDocumentsAsTheOwner(t *testing.T) {
	cfg := demoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	st := openDemoStore(t, cfg)
	ctx := context.Background()
	drop, err := st.Drops().GetBySlug(ctx, "demo-photo-wall")
	require.NoError(t, err)
	doc, err := st.Docs().Get(ctx, drop.ID, "board", "title")
	require.NoError(t, err)
	require.Equal(t, rep.User, doc.CreatedBy)
	require.JSONEq(t, `{"title":"Bayview · San Francisco, CA"}`, string(doc.Data))
}

// A demo drop installed before it had documents, or whose documents failed to write, gets them on
// --again, and one already there, renamed or not, is left as it is.
func TestDemoInstallAgainWritesMissingDocumentsAndKeepsTheRest(t *testing.T) {
	cfg := demoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	st := openDemoStore(t, cfg)
	ctx := context.Background()
	drop, err := st.Drops().GetBySlug(ctx, "demo-photo-wall")
	require.NoError(t, err)
	owner := store.Actor{UserID: rep.User, Editor: true}
	require.NoError(t, st.Docs().Delete(ctx, drop.ID, "board", "title", owner))

	code, _, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	doc, err := st.Docs().Get(ctx, drop.ID, "board", "title")
	require.NoError(t, err)
	require.Equal(t, rep.User, doc.CreatedBy)
	require.JSONEq(t, `{"title":"Bayview · San Francisco, CA"}`, string(doc.Data))

	_, err = st.Docs().Patch(ctx, drop.ID, "board", "title", []byte(`{"title":"Renamed"}`), owner, time.Now(), store.DocLimits{MaxDocBytes: 1 << 20, MaxBytesPerDrop: 1 << 30, MaxDocsPerDrop: 1000, MaxDocsPerMember: 1000, MaxCollectionsPerDrop: 100})
	require.NoError(t, err)
	code, _, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	doc, err = st.Docs().Get(ctx, drop.ID, "board", "title")
	require.NoError(t, err)
	require.JSONEq(t, `{"title":"Renamed"}`, string(doc.Data))
}

func TestDemoInstallIsOnceUnlessAskedAgain(t *testing.T) {
	cfg := demoConfig(t, true)
	code, _, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	// A second run is a no-op: the identity row is the marker.
	code, rep, _ := installDemos(t, cfg)
	require.Equal(t, 0, code)
	require.NotNil(t, rep.InstalledAt)
	require.Empty(t, rep.Drops)
	// An admin removes one; a plain run still does nothing; --again brings back only the missing one.
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"rm", "demo-welcome", "--yes", "--config", cfg}, &out, &errb), errb.String())
	code, rep, _ = installDemos(t, cfg)
	require.Equal(t, 0, code)
	require.Empty(t, rep.Drops)
	code, rep, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	require.Len(t, rep.Drops, len(demos.All))
	require.Equal(t, "installed", rep.line(t, "demo-welcome").Status)
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker || d.Slug == "demo-welcome" {
			continue
		}
		l := rep.line(t, d.Slug)
		require.Equal(t, "skipped", l.Status, l.Slug)
		require.Equal(t, "already installed", l.Reason, l.Slug)
	}
	requireSalesSkipped(t, rep, "connectors not enabled")
}

func TestDemoInstallAgainPreservesChangedSitesAndSkipsMemberVersions(t *testing.T) {
	ctx := context.Background()
	cfg := demoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Zero(t, code, errs)
	st := openDemoStore(t, cfg)
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	bl, err := server.OpenBlob(ctx, c)
	require.NoError(t, err)
	svc := server.NewDeployService(c, st, bl, time.Now, slog.Default(), obs.NewMetrics(nil), nil)
	get := func(slug string) *store.Drop {
		drop, err := st.Drops().GetBySlug(ctx, slug)
		require.NoError(t, err)
		return drop
	}
	// A changed page must block a link repair even when the filenames match.
	publish := func(slug, source string) string {
		t.Helper()
		i := slices.IndexFunc(demos.All, func(d demos.Demo) bool { return d.Slug == slug })
		require.NotEqual(t, -1, i)
		site, err := demos.Build(demos.All[i], demos.Links{})
		require.NoError(t, err)
		site["index.html"] = []byte("changed page")
		body, err := site.Zip()
		require.NoError(t, err)
		res, err := svc.Redeploy(ctx, get(slug), deploy.Request{Principal: auth.Principal{UserID: rep.User},
			Body: bytes.NewReader(body), ContentLength: int64(len(body)), Source: source})
		require.NoError(t, err)
		svc.Wait()
		require.Equal(t, res.Deploy.ID, *get(slug).CurrentDeployID)
		return res.Deploy.ID
	}
	changed := publish("demo-map", "demo")
	custom := publish("demo-year", "web")
	other := &store.User{ID: "member", Email: "member@example.com", Name: "Sarah", CreatedAt: time.Now(), LastLoginAt: time.Now()}
	require.NoError(t, st.Users().Create(ctx, other))
	quiz := get("demo-quiz")
	require.NoError(t, st.Drops().SetOwner(ctx, quiz.ID, other.ID, time.Now()))

	code, rep, errs = installDemos(t, cfg, "--again")
	require.Zero(t, code, errs)
	require.Equal(t, "repaired", rep.line(t, "demo-welcome").Status)
	require.Equal(t, changed, *get("demo-map").CurrentDeployID)
	require.Equal(t, custom, *get("demo-year").CurrentDeployID)
	require.Equal(t, quiz.CurrentDeployID, get("demo-quiz").CurrentDeployID)
	links := demoFile(t, cfg, st, "demo-welcome", "links.js")
	require.Contains(t, links, "demo-map.")
	require.NotContains(t, links, "demo-year.")
	require.NotContains(t, links, "demo-quiz.")
}

func TestDemoInstallSkipsTheDatabaseDemoWhenTheSwitchIsOff(t *testing.T) {
	cfg := demoConfig(t, false)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	require.Len(t, rep.Drops, len(demos.All))
	require.Equal(t, "installed", rep.line(t, "demo-welcome").Status)
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker {
			continue
		}
		l := rep.line(t, d.Slug)
		if !d.NeedsDB {
			require.Equal(t, "installed", l.Status, l.Slug)
			continue
		}
		require.Equal(t, "skipped", l.Status, l.Slug)
		require.Equal(t, "drop database not enabled", l.Reason, l.Slug)
	}
	requireSalesSkipped(t, rep, "connectors not enabled")
	st := openDemoStore(t, cfg)
	_, err := st.Drops().GetBySlug(context.Background(), "demo-all-hands")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// The photo wall needs uploaded assets as well as the database: with only the database on, the Q&A
// board installs and the wall is skipped, saying why.
func TestDemoInstallSkipsThePhotoWallWithoutAssets(t *testing.T) {
	cfg := demoConfigWith(t, true, false)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	require.Len(t, rep.Drops, len(demos.All))
	require.Equal(t, "installed", rep.line(t, "demo-all-hands").Status)
	require.Equal(t, "skipped", rep.line(t, "demo-photo-wall").Status)
	require.Equal(t, "uploaded assets not enabled", rep.line(t, "demo-photo-wall").Reason)
}

func TestDemoInstallUsage(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"demo"}, &out, &errb))
	require.Contains(t, errb.String(), "usage: dropshelf-server demo install")
	require.Equal(t, 2, run([]string{"demo", "remove"}, &out, &errb))
	require.Equal(t, 2, run([]string{"demo", "install", "extra"}, &out, &errb))
}

func TestDemoInstallPlainOutputNamesEachDemo(t *testing.T) {
	cfg := demoConfig(t, true)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"demo", "install", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "demo-welcome  installed  http://demo-welcome.drop.localhost:8080")
	require.Contains(t, out.String(), "demo-all-hands  installed  http://demo-all-hands.drop.localhost:8080")
	require.Contains(t, out.String(), "demo-photo-wall  installed  http://demo-photo-wall.drop.localhost:8080")
	out.Reset()
	require.Equal(t, 0, run([]string{"demo", "install", "--config", cfg}, &out, &errb))
	require.Contains(t, out.String(), "demo drops were installed on")
	require.Contains(t, out.String(), "--again")
}

// A demo whose deploy fails is a failed line naming why, the other demos are still tried, and the
// run exits 1 (design section 14, step 4). A zip limit below any demo's size makes every deploy fail.
func TestDemoInstallReportsAFailedDeployAndExitsOne(t *testing.T) {
	cfg := demoConfig(t, true, "deploy: { maxZipBytes: 100 }")
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 1, code, errs)
	require.Len(t, rep.Drops, len(demos.All), "the later demos are tried after the first fails")
	requireSalesSkipped(t, rep, "connectors not enabled")
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker {
			continue
		}
		s := rep.line(t, d.Slug)
		if d.ID() == "welcome" {
			require.Equal(t, "skipped", s.Status, s.Slug)
		} else {
			require.Equal(t, "failed", s.Status, s.Slug)
		}
		require.NotEmpty(t, s.Reason, s.Slug)
		require.Empty(t, s.URL, s.Slug)
	}
	require.NotContains(t, errs, `"event":"demo.install"`, "nothing was installed")
}

// With the chart's default migrations.mode startup, the post-install hook can run before any server
// has migrated, and a hook that fails is never retried. With database.autoMigrate on, the verb
// migrates the way serve does, under the same advisory lock; with it off, it refuses as the other
// verbs do.
func TestDemoInstallMigratesAnEmptySchemaWhenAutoMigrateIsOn(t *testing.T) {
	cfg := bareDemoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	require.Len(t, rep.Drops, len(demos.All))
	require.Equal(t, "installed", rep.line(t, "demo-welcome").Status)

	off := bareDemoConfig(t, false)
	code, _, errs = installDemos(t, off)
	require.Equal(t, 1, code)
	require.Contains(t, errs, "has no dropshelf tables")
}

// A first run whose deploys fail leaves no marker, so the next plain run, the chart hook of a
// reinstall on the same database or a make compose-up, installs the demos rather than reporting
// them installed. The marker is written only by a run in which nothing failed.
func TestAFailedFirstInstallDoesNotMarkTheDemosInstalled(t *testing.T) {
	broken := demoConfig(t, true, "deploy: { maxZipBytes: 100 }")
	code, _, errs := installDemos(t, broken)
	require.Equal(t, 1, code, errs)
	b, err := os.ReadFile(broken)
	require.NoError(t, err)
	fixed := filepath.Join(filepath.Dir(broken), "fixed.yaml")
	require.NoError(t, os.WriteFile(fixed, []byte(strings.Replace(string(b), "deploy: { maxZipBytes: 100 }", "", 1)), 0o600))
	code, rep, errs := installDemos(t, fixed)
	require.Equal(t, 0, code, errs)
	require.Nil(t, rep.InstalledAt, "not reported as installed before")
	require.Len(t, rep.Drops, len(demos.All))
	for _, d := range demos.All {
		if d.NeedsConnectors || d.NeedsTracker {
			continue
		}
		s := rep.line(t, d.Slug)
		require.Equal(t, "installed", s.Status, s.Slug)
	}
	// The same system user owns them: the failed run's user is reused, not duplicated.
	st := openDemoStore(t, fixed)
	u, err := st.Users().GetByEmail(context.Background(), demos.Email)
	require.NoError(t, err)
	require.Equal(t, u.ID, rep.User)
	// And now the marker is there: a plain run is the no-op.
	code, rep, _ = installDemos(t, fixed)
	require.Equal(t, 0, code)
	require.NotNil(t, rep.InstalledAt)
	require.Empty(t, rep.Drops)
}

func requireSalesSkipped(t *testing.T, rep demoJSON, reason string) {
	t.Helper()
	last := rep.line(t, "demo-signups")
	require.Equal(t, "skipped", last.Status)
	require.Equal(t, reason, last.Reason)
}

const demoConnectors = `connectors: { enabled: true, secrets: ["0123456789abcdef0123456789abcdef"] }`

// With connectors on but no warehouse named, the signups demo says what to set rather than failing.
func TestDemoInstallSkipsTheSalesDemoWithoutAWarehouse(t *testing.T) {
	t.Setenv("DROPSHELF_DEMO_WAREHOUSE_URL", "")
	cfg := demoConfig(t, true, demoConnectors)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	requireSalesSkipped(t, rep, "no demo warehouse: set DROPSHELF_DEMO_WAREHOUSE_URL and DROPSHELF_CONNECTOR_DEMO")
}

// With a warehouse, the installer registers it as a source the demo user may use, its password
// read from the environment rather than stored, and deploys the signups demo, whose queries pass the
// same check a member's deploy meets.
func TestDemoInstallDeploysTheSalesDemoOnTheWarehouse(t *testing.T) {
	u := connectortest.PostgresFixture(t)
	reader := *u
	reader.User = url.User("dropshelf_reader")
	q := reader.Query()
	q.Set("sslmode", "disable")
	reader.RawQuery = q.Encode()
	t.Setenv("DROPSHELF_DEMO_WAREHOUSE_URL", reader.String())
	t.Setenv("DROPSHELF_CONNECTOR_DEMO", "reader")
	cfg := demoConfig(t, true, demoConnectors)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, "%s %+v", errs, rep.Drops)
	last := rep.line(t, "demo-signups")
	require.Equal(t, "installed", last.Status, last.Reason)

	st := openDemoStore(t, cfg)
	ctx := context.Background()
	src, err := st.Connectors().GetSourceByName(ctx, "demo-warehouse")
	require.NoError(t, err)
	require.Equal(t, "${DROPSHELF_CONNECTOR_DEMO}", src.SecretRef)
	require.Nil(t, src.SecretSealed, "the password stays in the environment")
	require.Len(t, src.Grants, 1)
	require.NotEmpty(t, src.Grants[0].ID)
	src.Grants[0].ID = ""
	require.Equal(t, []store.SourceGrant{{Kind: store.GrantEmail, Value: demos.Email, Scope: []store.ScopeEntry{{Schema: "marketing"}},
		Policy: store.PolicyOpen, Visibility: store.GrantVisibilityAny}}, src.Grants,
		"the demo user may read marketing, which the demo's queries read")
	drop, err := st.Drops().GetBySlug(ctx, "demo-signups")
	require.NoError(t, err)
	qs, err := st.Connectors().DeployQueries(ctx, *drop.CurrentDeployID)
	require.NoError(t, err)
	require.NotEmpty(t, qs)
	for _, dq := range qs {
		a, err := st.Connectors().GetApproval(ctx, drop.ID, src.ID, dq.SQLHash)
		require.NoError(t, err)
		require.Equal(t, store.QueryApproved, a.State, dq.Name)
		// Every query of the demo is listed, so a member's agent can find it and ask it.
		require.True(t, dq.Listed, dq.Name)
		require.NotEmpty(t, dq.Description, dq.Name)
	}
	listed, err := st.Connectors().ListedByDrop(ctx, drop.ID, time.Now())
	require.NoError(t, err)
	require.Len(t, listed, len(qs), "found as a member's agent finds them")
	// A question about a total, in an asker's own words, finds the query that answers it in one ask.
	found, err := st.Connectors().SearchListed(ctx, "total sign-ups by channel last week", time.Now(), 10, 0)
	require.NoError(t, err)
	require.NotEmpty(t, found)
	require.Equal(t, "signups_by_channel", found[0].Query.Name)

	// Again: the source is there already and is reused, not a second one or an error.
	require.Equal(t, 0, run([]string{"rm", "demo-signups", "--yes", "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}))
	code, rep, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	require.Equal(t, "installed", rep.line(t, "demo-signups").Status)
}

// With connectors on but no tracker named, the issues demo says what to set rather than failing.
func TestDemoInstallSkipsTheIssuesDemoWithoutATracker(t *testing.T) {
	t.Setenv("DROPSHELF_DEMO_TRACKER_URL", "")
	cfg := demoConfig(t, true, demoConnectors)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	l := rep.line(t, "demo-issues")
	require.Equal(t, "skipped", l.Status)
	require.Equal(t, "no demo tracker: set DROPSHELF_DEMO_TRACKER_URL", l.Reason)
}

func demoFile(t *testing.T, cfg string, st store.Store, slug, name string) string {
	t.Helper()
	drop, err := st.Drops().GetBySlug(context.Background(), slug)
	require.NoError(t, err)
	require.NotNil(t, drop.CurrentDeployID)
	key := deploy.ObjectKey(drop.ID, *drop.CurrentDeployID, name)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(cfg), "blobs", "objects", key))
	require.NoError(t, err)
	return string(b)
}

const demoTrackerConfig = `connectors: { enabled: true, secrets: ["0123456789abcdef0123456789abcdef"], mcp: { allowHTTP: true } }`

func TestDemoInstallAgainLinksANewlyEnabledTracker(t *testing.T) {
	cfg := demoConfig(t, true, demoTrackerConfig)
	t.Setenv(demoTrackerEnv, "")
	code, _, errs := installDemos(t, cfg)
	require.Zero(t, code, errs)
	st := openDemoStore(t, cfg)
	for _, slug := range []string{"demo-welcome", "demo-incident"} {
		require.NotContains(t, demoFile(t, cfg, st, slug, "links.js"), "demo-issues.")
	}
	hs := httptest.NewServer(nil)
	defer hs.Close()
	hs.Config.Handler = demoMCPHandler(hs.URL, nil)
	t.Setenv(demoTrackerEnv, hs.URL+trackerPath)
	code, rep, errs := installDemos(t, cfg, "--again")
	require.Zero(t, code, errs)
	require.Equal(t, "installed", rep.line(t, "demo-issues").Status)
	for _, slug := range []string{"demo-welcome", "demo-incident"} {
		require.Equal(t, "repaired", rep.line(t, slug).Status)
		require.Contains(t, demoFile(t, cfg, st, slug, "links.js"), "demo-issues.")
	}
	require.Contains(t, demoFile(t, cfg, st, "demo-welcome", "prompts.json"), `"issues":`)
	require.Equal(t, "skipped", rep.line(t, "demo-quiz").Status)

	// An operator in a server pod does not need the install Job's setup URL.
	t.Setenv(demoTrackerEnv, "")
	code, rep, errs = installDemos(t, cfg, "--again")
	require.Zero(t, code, errs)
	require.Equal(t, "already installed", rep.line(t, "demo-issues").Reason)
	require.Contains(t, demoFile(t, cfg, st, "demo-welcome", "links.js"), "demo-issues.")
}

func TestDemoInstallWaitsForFailedExamplesBeforePublishingWelcome(t *testing.T) {
	cfg := demoConfig(t, true, demoTrackerConfig)
	t.Setenv(demoTrackerEnv, "invalid-url")
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 1, code, errs)
	require.Equal(t, "installed", rep.line(t, "demo-quiz").Status)
	require.Equal(t, "failed", rep.line(t, "demo-issues").Status)
	require.Equal(t, "skipped", rep.line(t, "demo-welcome").Status)
	st := openDemoStore(t, cfg)
	links := demoFile(t, cfg, st, "demo-incident", "links.js")
	require.NotContains(t, links, "demo-issues.")
	require.NotContains(t, links, "demo-welcome.")
	require.NotContains(t, demoFile(t, cfg, st, "demo-quiz", "links.js"), "demo-welcome.")

	hs := httptest.NewServer(nil)
	defer hs.Close()
	hs.Config.Handler = demoMCPHandler(hs.URL, nil)
	t.Setenv(demoTrackerEnv, hs.URL+trackerPath)
	code, rep, errs = installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	require.Equal(t, "repaired", rep.line(t, "demo-quiz").Status)
	require.Equal(t, "installed", rep.line(t, "demo-issues").Status)
	require.Equal(t, "installed", rep.line(t, "demo-welcome").Status)
	require.Contains(t, demoFile(t, cfg, st, "demo-incident", "links.js"), "demo-issues.")
	require.Contains(t, demoFile(t, cfg, st, "demo-quiz", "links.js"), "demo-welcome.")
}

// With a tracker, the installer registers it as an MCP source nobody signs in to and deploys the
// issues demo, whose tool calls bind to no one and so run for every visitor at once.
func TestDemoInstallDeploysTheIssuesDemoOnTheTracker(t *testing.T) {
	hs := httptest.NewServer(nil)
	defer hs.Close()
	hs.Config.Handler = demoMCPHandler(hs.URL, nil)
	t.Setenv("DROPSHELF_DEMO_TRACKER_URL", hs.URL+trackerPath)
	cfg := demoConfig(t, true, demoTrackerConfig)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, "%s %+v", errs, rep.Drops)
	l := rep.line(t, "demo-issues")
	require.Equal(t, "installed", l.Status, l.Reason)

	st := openDemoStore(t, cfg)
	ctx := context.Background()
	src, err := st.Connectors().GetSourceByName(ctx, "demo-tracker")
	require.NoError(t, err)
	require.Equal(t, "mcp", src.Driver)
	require.Empty(t, src.Grants)
	var c struct{ URL, Auth, Allow string }
	require.NoError(t, json.Unmarshal(src.Config, &c))
	require.Equal(t, hs.URL+trackerPath, c.URL)
	require.Equal(t, "none", c.Auth)
	require.Equal(t, "readonly", c.Allow)
	drop, err := st.Drops().GetBySlug(ctx, "demo-issues")
	require.NoError(t, err)
	qs, err := st.Connectors().DeployQueries(ctx, *drop.CurrentDeployID)
	require.NoError(t, err)
	require.Len(t, qs, 2)
	for _, dq := range qs {
		require.Empty(t, dq.BoundTo, "%s binds to no one", dq.Name)
		// Both calls are listed: the tracker's tools say they only read, which a listed call needs.
		require.True(t, dq.Listed, dq.Name)
		require.NotEmpty(t, dq.Description, dq.Name)
	}

	// Again: the source is there already and is reused.
	require.Equal(t, 0, run([]string{"rm", "demo-issues", "--yes", "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}))
	code, rep, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	require.Equal(t, "installed", rep.line(t, "demo-issues").Status)
}

// docsDemos are the demos whose pages save documents and list a query on them.
var docsDemos = map[string][]string{
	"demo-lunch":     {"seats_by_day"},
	"demo-review":    {"design_votes"},
	"demo-retro":     {"actions", "notes_per_column"},
	"demo-all-hands": {"open_questions", "questions_by_state"},
}

// With connectors and the document database on, the demos that save documents list queries on
// them: nobody approves those, and a member's agent finds them.
func TestDemoInstallListsTheLunchTotals(t *testing.T) {
	cfg := demoConfig(t, true, demoConnectors)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, "%s %+v", errs, rep.Drops)
	st := openDemoStore(t, cfg)
	ctx := context.Background()
	src, err := st.Connectors().GetSourceByName(ctx, connector.DocsSource)
	require.NoError(t, err)
	require.True(t, connector.BuiltIn(src))
	for slug, names := range docsDemos {
		require.Equal(t, "installed", rep.line(t, slug).Status, slug)
		drop, err := st.Drops().GetBySlug(ctx, slug)
		require.NoError(t, err)
		qs, err := st.Connectors().DeployQueries(ctx, *drop.CurrentDeployID)
		require.NoError(t, err)
		got := []string{}
		for _, dq := range qs {
			got = append(got, dq.Name)
			require.Equal(t, src.ID, dq.SourceID, dq.Name)
			require.NotEmpty(t, dq.Docs, dq.Name)
			require.True(t, dq.Listed, dq.Name)
			require.NotEmpty(t, dq.Description, dq.Name)
			a, err := st.Connectors().GetApproval(ctx, drop.ID, src.ID, dq.SQLHash)
			require.NoError(t, err)
			require.Equal(t, store.QueryApproved, a.State, dq.Name)
		}
		require.ElementsMatch(t, names, got, slug)
		if slug == "demo-review" {
			// The tally shows the members beside their votes, so an asker sees one vote each.
			require.JSONEq(t, `[{"name":"choice","type":"json"},{"name":"count","type":"int"},{"name":"count_distinct_createdBy","type":"int"}]`, string(qs[0].Columns))
			require.Contains(t, qs[0].Note, "count_distinct_createdBy")
		}
		listed, err := st.Connectors().ListedByDrop(ctx, drop.ID, time.Now())
		require.NoError(t, err)
		require.Len(t, listed, len(names), slug)
	}
}

// Without connectors the same demos install as before, without their queries file: a publish
// refuses the file where connectors are off.
func TestDemoInstallWithoutConnectorsLeavesTheDocumentQueriesOut(t *testing.T) {
	cfg := demoConfig(t, true)
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, "%s %+v", errs, rep.Drops)
	st := openDemoStore(t, cfg)
	for slug := range docsDemos {
		require.Equal(t, "installed", rep.line(t, slug).Status, slug)
		drop, err := st.Drops().GetBySlug(context.Background(), slug)
		require.NoError(t, err)
		qs, err := st.Connectors().DeployQueries(context.Background(), *drop.CurrentDeployID)
		require.NoError(t, err)
		require.Empty(t, qs, slug)
	}
	// A second run finds nothing to repair: the live versions are what this instance publishes.
	code, rep, errs = installDemos(t, cfg, "--again")
	require.Equal(t, 0, code, errs)
	for slug := range docsDemos {
		// As a demo with no queries file reports: the missing file is not a change to keep away from.
		require.Equal(t, rep.line(t, "demo-map").Status, rep.line(t, slug).Status, slug)
		require.Equal(t, rep.line(t, "demo-map").Reason, rep.line(t, slug).Reason, slug)
	}
}

// An instance whose admin already has a source named documents cannot read a drop's documents
// through a query. The demos still install, without their queries.
func TestDemoInstallLeavesDocumentQueriesOutWhenTheNameIsTaken(t *testing.T) {
	cfg := demoConfig(t, true, demoConnectors)
	require.Equal(t, 0, run([]string{"migrate", "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}))
	st := openDemoStore(t, cfg)
	ctx := context.Background()
	now := time.Now()
	require.NoError(t, st.Connectors().CreateSource(ctx, &store.ConnectorSource{ID: "01JDOCS0000000000000000000", Name: connector.DocsSource, Kind: "sql", Driver: "postgres",
		Config: []byte(`{}`), SecretRef: "${DB}", CacheDefault: time.Minute, CacheMin: time.Minute, Timeout: time.Second, MaxRows: 5, MaxBytes: 5, MaxConcurrent: 1,
		CreatedAt: now, UpdatedAt: now}))
	code, rep, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, "%s %+v", errs, rep.Drops)
	for slug := range docsDemos {
		require.Equal(t, "installed", rep.line(t, slug).Status, "%s: %s", slug, rep.line(t, slug).Reason)
		drop, err := st.Drops().GetBySlug(ctx, slug)
		require.NoError(t, err)
		qs, err := st.Connectors().DeployQueries(ctx, *drop.CurrentDeployID)
		require.NoError(t, err)
		require.Empty(t, qs, slug)
	}
}
