package mcpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/api"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/connectortest"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind/mcptest"
	_ "github.com/dropshelf/dropshelf/internal/connector/postgres"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// bearerMap authenticates "Bearer <name>" to a fixed principal, so a test picks its caller by name
// and the API's real routes and checks run behind it.
type bearerMap map[string]*auth.Principal

func (b bearerMap) Authenticate(r *http.Request) (*auth.Principal, error) {
	p, ok := b[r.Header.Get("Authorization")]
	if !ok {
		return nil, auth.ErrUnauthenticated
	}
	return p, nil
}

type harness struct {
	st  store.Store
	svc *deploy.Service
	// held is the deploy service's object store, a pass-through until a test holds or fails its Puts.
	held *lifecycletest.HeldBlob
	api  http.Handler
	srv  *httptest.Server
	now  time.Time
	// admin is the admin service, set where connectors are on, for a test that changes a source.
	admin *admin.Service
	// fake is the test MCP server behind the source company-mcp, set with the mcp switch.
	fake *mcptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, nil, false)
}

// newHarnessDB is newHarness on an instance with the drop database on, so the data tools are served.
func newHarnessDB(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, nil, true)
}

// newHarnessWrapped is newHarness with the API the MCP server calls wrapped by wrap, so a test can
// make one route answer what the real API would only answer on a bad day. The harness's own seeding
// calls reach the API unwrapped. A nil wrap is the plain harness.
func newHarnessWrapped(t *testing.T, wrap func(http.Handler) http.Handler) *harness {
	t.Helper()
	return newHarnessWith(t, wrap, false)
}

// newHarnessWith is the harness with the API wrapped by wrap (nil for none) and the drop database
// on or off.
func newHarnessWith(t *testing.T, wrap func(http.Handler) http.Handler, dbOn bool) *harness {
	t.Helper()
	return newHarnessOpts(t, harnessOpts{wrap: wrap, db: dbOn})
}

// harnessOpts are the harness's switches: the API wrapped for the MCP server, the drop database,
// and connectors with one source on the warehouse fixture.
type harnessOpts struct {
	wrap       func(http.Handler) http.Handler
	db         bool
	connectors bool
	// mcp adds, to connectors, a test MCP server as the source company-mcp, allowing sales_by_day
	// and whoami, with the admin and alice connected to it.
	mcp bool
	// drops stands in for the drop hosts' handler, which fetch_from_drop sends its request to.
	drops http.Handler
	// links switches browser links on, with the defaults, in the API and the MCP server.
	links bool
}

func newHarnessOpts(t *testing.T, o harnessOpts) *harness {
	t.Helper()
	wrap, dbOn := o.wrap, o.db
	db := lifecycletest.Postgres(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC)
	for _, u := range []*store.User{
		{ID: "ADMIN", Email: "admin@example.com", Name: "Admin", IsAdmin: true, CreatedAt: now, LastLoginAt: now},
		{ID: "ALICE", Email: "alice@example.com", Name: "Alice", CreatedAt: now, LastLoginAt: now},
		{ID: "BOB", Email: "bob@example.com", Name: "Bob", CreatedAt: now, LastLoginAt: now},
	} {
		require.NoError(t, db.Users().Create(ctx, u))
	}
	disk, err := fs.New(t.TempDir())
	require.NoError(t, err)
	objects := lifecycletest.NewHeldBlob(disk)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	checker := slug.NewChecker([]string{"admin", "mcp"})
	rules := retention.Rules{Default: 7, MaxCustom: 365, AllowForever: true}
	// A file may be as large as the inline cap, so write_drop_files's own limit is the one its tests meet.
	limits := deploy.Limits{MaxFiles: 100, MaxFileBytes: 5 << 20, MaxTotalBytes: 8 << 20}
	inst := api.InstanceRepr{Version: "t", BaseDomain: "drop.example.com", Deploy: api.DeployRulesRepr{KeepHistory: 5},
		Limits: api.LimitsRepr{MaxZipBytes: 6 << 20, MaxFiles: limits.MaxFiles, MaxFileBytes: limits.MaxFileBytes, MaxTotalBytes: limits.MaxTotalBytes}}
	if dbOn {
		inst.Platform.DB = api.PlatformDBRepr{Enabled: true, Limits: &api.PlatformDBLimitsRepr{MaxCollectionsPerDrop: 50,
			MaxDocsPerDrop: 20000, MaxDocsPerMemberPerDrop: 5000, MaxDocBytes: 64 << 10, MaxBytesPerDrop: 64 << 20, MaxImportBytes: 16 << 20}}
	}
	svc := &deploy.Service{Store: db, Blob: objects, AllowPrivate: true, Uploader: &deploy.Uploader{Blob: objects, Concurrency: 2, SpoolDir: t.TempDir()},
		Limits: limits, MaxZipBytes: inst.Limits.MaxZipBytes, MaxConcurrent: 4,
		LeaseTTL: 2 * time.Minute, Retention: rules, Slugs: checker, MaxDropsPerUser: 10, SpoolDir: t.TempDir(),
		Now: func() time.Time { return now }, Log: log}
	var adminSvc *admin.Service
	var fakeMCP *mcptest.Server
	if o.connectors {
		inst.Platform.Connectors.Enabled = true
		inst.Platform.Connectors.ListedQueries = true
		rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 100, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
			db.Connectors(), func() time.Time { return now }, log, nil)
		require.NoError(t, err)
		t.Cleanup(rt.Close)
		svc.Queries = &connector.Checker{Store: db, Runtime: rt, Groups: func(ctx context.Context, userID string) ([]string, error) {
			u, err := db.Users().Get(ctx, userID)
			if err != nil {
				return nil, err
			}
			return u.Groups, nil
		}}
		adminSvc = &admin.Service{Store: db, Deploys: svc, Log: log, Now: func() time.Time { return now }, Connectors: rt,
			ConnectorDefaults: config.Default().Connectors.Defaults, Rechecks: &admin.Rechecks{}, ListedQueries: true}
		u := connectortest.PostgresFixture(t)
		secret := "reader"
		_, err = adminSvc.CreateSource(ctx, admin.Actor{Kind: obs.ActorUser, UserID: "ADMIN", Source: obs.SourceAPI}, admin.SourceInput{Name: "sales", Driver: "postgres",
			Config: connectortest.PostgresConfig(t, u, "dropshelf_reader"), Secret: &secret,
			Grants: []store.SourceGrant{{Kind: store.GrantEmail, Value: "alice@example.com", Scope: []store.ScopeEntry{{Schema: "marketing"}}}}})
		require.NoError(t, err)
		t.Cleanup(adminSvc.WaitRechecks)
		if o.mcp {
			fake := mcptest.New()
			fakeMCP = fake
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fake.Handler().ServeHTTP(w, r) }))
			t.Cleanup(hs.Close)
			fake.Base = hs.URL
			hs.Config.Handler = fake.Handler()
			client := &mcpkind.Client{Store: db, Sealer: rt.Sealer(), Now: func() time.Time { return now }, AllowHTTP: true, OnLost: adminSvc.ConnectionLost}
			mcpkind.Setup(mcpkind.Options{Client: client, PublicURL: "https://drop.example.com", AllowHTTP: true})
			t.Cleanup(func() { mcpkind.Setup(mcpkind.Options{}) })
			adminSvc.MCP, adminSvc.PublicURL = client, "https://drop.example.com"
			fake.AddToken("tok-admin", "admin")
			fake.AddToken("tok-alice", "alice")
			adminActor := admin.Actor{Kind: obs.ActorUser, UserID: "ADMIN", Source: obs.SourceAPI}
			cfg := func(tools ...string) admin.SourceInput {
				raw, _ := json.Marshal(map[string]any{"url": fake.URL(), "auth": "token", "tools": tools})
				return admin.SourceInput{Name: "company-mcp", Driver: mcpkind.Driver, Config: raw}
			}
			src, err := adminSvc.CreateSource(ctx, adminActor, cfg())
			require.NoError(t, err)
			require.NoError(t, adminSvc.ConnectWithToken(ctx, adminActor, "company-mcp", "tok-admin"))
			_, _, err = adminSvc.UpdateSource(ctx, adminActor, src.ID, cfg("sales_by_day", "whoami"))
			require.NoError(t, err)
			require.NoError(t, adminSvc.ConnectWithToken(ctx, admin.Actor{Kind: obs.ActorUser, UserID: "ALICE", Source: obs.SourceAPI}, "company-mcp", "tok-alice"))
		}
	}
	svc.Init()
	t.Cleanup(svc.Wait)
	users := bearerMap{
		"Bearer admin": {UserID: "ADMIN", Email: "admin@example.com", Name: "Admin", Admin: true, Kind: auth.KindToken},
		"Bearer alice": {UserID: "ALICE", Email: "alice@example.com", Name: "Alice", Kind: auth.KindToken},
		"Bearer bob":   {UserID: "BOB", Email: "bob@example.com", Name: "Bob", Kind: auth.KindToken},
	}
	apiHandler := api.New(api.Deps{Store: db, Deploys: svc, Auth: users, Blob: objects, Slugs: checker, Retention: rules,
		DropURL:      func(s string) string { return "https://" + s + ".drop.example.com" },
		PreviewURL:   func(s string, v int) string { return "https://v" + strconv.Itoa(v) + "--" + s + ".drop.example.com" },
		PublicOrigin: "https://drop.example.com", MaxZipBytes: inst.Limits.MaxZipBytes, LongPollMax: 2 * time.Second, UploadTimeout: time.Minute, MaxCommentBytes: 4096,
		Now: func() time.Time { return now }, Log: log, TokenDefaultTTL: 24 * time.Hour, TokenMaxTTL: 48 * time.Hour,
		Instance: inst, Admin: adminSvc, BrowserLinkTTL: linkTTL(o.links), BrowserLinkSessionTTL: linkTTL(o.links)})
	h := &harness{st: db, svc: svc, held: objects, api: apiHandler, now: now, admin: adminSvc, fake: fakeMCP}
	// The MCP handler under test sits behind the same bearer check the wiring gives it, so a call
	// without a token is refused before the SDK sees it.
	mcpAPI := apiHandler
	if wrap != nil {
		mcpAPI = wrap(apiHandler)
	}
	mcpH := New(Config{API: mcpAPI, Drops: o.drops, PublicBaseURL: "https://drop.example.com", Version: "t", AgentsGuide: []byte("# guide\n"),
		PlatformGuide: []byte("# platform\n\nThis instance does not enable the drop database: skip the sections.\n\n## Store data in a drop\nput and list.\n\n## Tokens\nA token is a member's.\n"),
		Instance:      inst, BrowserLinkTTL: linkTTL(o.links), BrowserLinkSessionTTL: linkTTL(o.links), Log: log})
	h.srv = httptest.NewServer(auth.Require(users, func(w http.ResponseWriter, r *http.Request, err error) { w.WriteHeader(401) })(mcpH))
	t.Cleanup(h.srv.Close)
	return h
}

// session connects an MCP client as the named caller.
func (h *harness) session(t *testing.T, who string) *mcp.ClientSession {
	t.Helper()
	return h.sessionWith(t, mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil), who)
}

// sessionWith connects c as the named caller, for a test that registered custom methods on c first.
func (h *harness) sessionWith(t *testing.T, c *mcp.Client, who string) *mcp.ClientSession {
	t.Helper()
	hc := &http.Client{Transport: headerTransport{name: who, next: http.DefaultTransport}}
	s, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: h.srv.URL, HTTPClient: hc}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type headerTransport struct {
	name string
	next http.RoundTripper
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+h.name)
	return h.next.RoundTrip(r)
}

// apiCall sends one request to the API as who, beside the MCP server rather than through it, so a
// test arranges its drops without depending on the tools it is not testing. It fails the test
// unless the answer has the wanted status.
func (h *harness) apiCall(t *testing.T, who, method, path string, body io.Reader, contentType string, want int) {
	t.Helper()
	c := newClient(h.api, "https://drop.example.com", "t", discardLog())
	res, err := c.do(context.Background(), nil, "Bearer "+who, method, path, body, contentType)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	require.Equal(t, want, res.StatusCode, string(b))
}

// seed creates a live drop for who through the API, and waits for it.
func (h *harness) seed(t *testing.T, who, slugName string, files map[string]string) {
	t.Helper()
	h.apiCall(t, who, "POST", "/api/v1/drops?type=site&slug="+url.QueryEscape(slugName), bytesReader(zipBytes(t, files)), "application/zip", 202)
	h.svc.Wait()
}

// seed2 redeploys an existing drop of who through the API, and waits for the new version to go live.
func (h *harness) seed2(t *testing.T, who, slugName string, files map[string]string) {
	t.Helper()
	d, err := h.st.Drops().GetBySlug(context.Background(), slugName)
	require.NoError(t, err)
	path := "/api/v1/drops/" + url.PathEscape(slugName) + "/deploys"
	if d.CurrentDeployID != nil {
		path += "?base=" + *d.CurrentDeployID
	}
	h.apiCall(t, who, "POST", path, bytesReader(zipBytes(t, files)), "application/zip", 202)
	h.svc.Wait()
}

// setVisibility changes a drop's visibility through the API.
func (h *harness) setVisibility(t *testing.T, who, slugName, visibility string) {
	t.Helper()
	h.apiCall(t, who, "PATCH", "/api/v1/drops/"+url.PathEscape(slugName), jsonReader(t, map[string]any{"visibility": visibility}), "application/json", 200)
}

// share adds an address to a drop through the API.
func (h *harness) share(t *testing.T, who, slugName, email string) {
	t.Helper()
	h.apiCall(t, who, "POST", "/api/v1/drops/"+url.PathEscape(slugName)+"/people", jsonReader(t, map[string]any{"email": email}), "application/json", 201)
}

func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	return res
}

func text(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

// zipBytes is an archive holding files, name to content.
func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(w, content)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func jsonReader(t *testing.T, v any) *bytes.Reader {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return bytes.NewReader(b)
}

// linkTTL is the hour browser links last when the harness switches them on, and zero, off, otherwise.
func linkTTL(on bool) time.Duration {
	if on {
		return time.Hour
	}
	return 0
}
