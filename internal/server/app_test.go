package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/api"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/store"
	"github.com/dropshelf/dropshelf/internal/version"
)

// quietLogger keeps the suite's output pristine. Build logs a warning for the none auth provider on
// every call, which would otherwise print once per test.
func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func devConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	c, err := config.Parse([]byte(`
server:
  baseDomain: drop.localhost
  publicBaseURL: http://drop.localhost:8080
  spoolDir: `+filepath.Join(dir, "spool")+`
database:
  driver: postgres
  url: `+lifecycletest.PostgresURL(t)+`
storage:
  driver: fs
  fs: { root: `+filepath.Join(dir, "blobs")+` }
cache:
  dir: `+filepath.Join(dir, "cache")+`
auth:
  provider: none
log: { level: warn, format: text }
`), func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	return c
}

// OpenStore pings, so an unreachable database is reported here and not on the first request.
func TestOpenStoreReportsAnUnreachableDatabase(t *testing.T) {
	c := devConfig(t)
	c.Database.URL = "postgres://nobody@127.0.0.1:1/nothing?sslmode=disable&connect_timeout=1"
	_, err := OpenStore(c)
	require.ErrorContains(t, err, "postgres: ping")
}

func TestOpenStoreOpensTheConfiguredDatabase(t *testing.T) {
	st, err := OpenStore(devConfig(t))
	require.NoError(t, err)
	require.NoError(t, st.Ping(context.Background()))
	require.NoError(t, st.Close())
}

func buildApp(t *testing.T, c *config.Config) *App {
	t.Helper()
	app, err := Build(context.Background(), c, quietLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Close()) })
	return app
}

// do drives one request through the whole application handler.
func do(h http.Handler, method, host, target string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+host+target, body)
	req.Host = host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestBuildAndServe(t *testing.T) {
	app := buildApp(t, devConfig(t))
	h := app.Handler()

	get := func(host, path string, hdr map[string]string) *httptest.ResponseRecorder {
		return do(h, "GET", host, path, nil, hdr)
	}
	require.Equal(t, 200, get("10.0.0.1:8080", "/healthz", nil).Code)
	require.Equal(t, 200, get("10.0.0.1:8080", "/readyz", nil).Code)
	// /metrics on the control plane is an extensionless path, which the dashboard now answers with its
	// own shell like any other client route. What this asserts is what it always asserted: the metrics
	// endpoint itself is on the metrics listener alone.
	rr := get("drop.localhost:8080", "/metrics", nil)
	require.Equal(t, 200, rr.Code)
	require.NotContains(t, rr.Body.String(), "dropshelf_build_info", "metrics only on the metrics listener")
	require.Equal(t, 200, get("drop.localhost:8080", "/", nil).Code, "dashboard")
	// The discovery routes are public in both auth modes, so they are mounted in none mode too.
	for _, p := range []string{"/docs", "/docs/agents.md", "/openapi.json", "/llms.txt"} {
		require.Equal(t, 200, get("drop.localhost:8080", p, nil).Code, p)
	}
	// In none mode the login route needs no round trip: it sends the browser straight back.
	rr = get("drop.localhost:8080", "/auth/login", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	require.Equal(t, "http://drop.localhost:8080/", rr.Header().Get("Location"))
	rr = get("drop.localhost:8080", "/api/v1/me", nil)
	require.Equal(t, 200, rr.Code)
	require.Contains(t, rr.Body.String(), "local@dropshelf.invalid")
	require.Equal(t, 404, get("nothing.drop.localhost:8080", "/", nil).Code)
	require.Equal(t, 404, get("other.example.com", "/", nil).Code)

	mrr := httptest.NewRecorder()
	app.MetricsHandler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, 200, mrr.Code)
	require.Contains(t, mrr.Body.String(), "dropshelf_build_info")
	require.Contains(t, mrr.Body.String(), `dropshelf_drops_live{type="site"} 0`, "the series exists from startup, before the reaper's first count")
}

// readyz drives one readiness probe through the whole application handler. Every test below calls it
// once and only once before the state it poses, because the answer is cached for readyCacheTTL: a
// 200 read first would be served from that cache for five seconds, and a test that read one would
// pass whatever the probe does.
func readyz(app *App) *httptest.ResponseRecorder {
	return do(app.Handler(), "GET", "10.0.0.1:8080", "/readyz", nil, nil)
}

// TestReadyzRefusesAnUnwritableSpool is the defect task 13 met on the Compose stack. Docker remounts
// a tmpfs mode 755 on start where it was 1777 on create, so after a stop and a start the
// unprivileged user cannot write in the spool. The MkdirAll in Build still succeeds, because the
// directory is there; every deploy then answers 500 identically in every browser while /readyz goes
// on answering 200. A daemon restart or a host reboot starts containers rather than recreating them,
// so a reboot can leave a stack reporting itself ready and refusing every deploy.
func TestReadyzRefusesAnUnwritableSpool(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a directory whose mode forbids it, so this state cannot be posed as root")
	}
	c := devConfig(t)
	app := buildApp(t, c)
	require.NoError(t, os.Chmod(c.Server.SpoolDir, 0o555))
	// Restored whatever the assertions do, so the temporary directory can still be removed.
	t.Cleanup(func() { _ = os.Chmod(c.Server.SpoolDir, 0o755) })

	rr := readyz(app)
	require.Equal(t, 503, rr.Code, "a spool the process cannot write in cannot take a single deploy")
	require.Contains(t, rr.Body.String(), "spool", "and the body names the dependency that failed")
}

// A spool directory that has gone missing is the same defect in another disguise, and the one an
// emptyDir remount leaves. It is worth its own case because it is the half that holds as root, where
// a mode cannot forbid a write.
func TestReadyzRefusesAMissingSpool(t *testing.T) {
	c := devConfig(t)
	app := buildApp(t, c)
	require.NoError(t, os.RemoveAll(c.Server.SpoolDir))

	rr := readyz(app)
	require.Equal(t, 503, rr.Code, "a spool that is not there cannot take a deploy either")
	require.Contains(t, rr.Body.String(), "spool")
}

// The blob half of the same probe had the same hole the spool half was extended for. It used to read
// one key and treat a missing object as healthy, which it has to be, so nothing it could read told
// it apart from a store that is not there: on S3 a bucket that does not exist answers the same bare
// 404 as a missing key, and readiness answered 200 while no upload could work. The probe asks the
// driver about the store itself now, and the fs driver's answer is whether its directories are
// there, which this poses by removing them.
func TestReadyzRefusesABlobStoreThatIsGone(t *testing.T) {
	c := devConfig(t)
	app := buildApp(t, c)
	require.NoError(t, os.RemoveAll(c.Storage.FS.Root))

	rr := readyz(app)
	require.Equal(t, 503, rr.Code, "a store that is not there cannot take an object")
	require.Contains(t, rr.Body.String(), "blob", "and the body names the dependency that failed")
}

// The other side of it, so the probe is not simply strict: a store that is there and holds nothing
// is ready, which is every instance on its first start.
func TestReadyzAcceptsAnEmptyBlobStore(t *testing.T) {
	app := buildApp(t, devConfig(t))
	rr := readyz(app)
	require.Equal(t, 200, rr.Code, rr.Body.String())
}

// The probe runs at the kubelet's interval on every replica, so what it leaves behind matters as
// much as what it reports: the spool is a 2Gi emptyDir that a 500MB deploy needs the room in, and a
// probe file per interval would fill it eventually.
func TestReadyzLeavesNothingInTheSpool(t *testing.T) {
	c := devConfig(t)
	app := buildApp(t, c)

	rr := readyz(app)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	entries, err := os.ReadDir(c.Server.SpoolDir)
	require.NoError(t, err)
	require.Empty(t, entries, "the probe removed what it wrote")
}

// The probe itself, run as often as a long-lived replica runs it. One call cannot show accumulation
// and the endpoint's cache is what stops a test from making many, so the check is exercised directly
// here: what it costs is one create and one unlink of an empty file, and the directory it probes has
// to look untouched afterwards.
func TestSpoolWritableLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 100; i++ {
		require.NoError(t, spoolWritable(dir))
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "a hundred probes, nothing left in the directory")
}

// The dashboard renders its retention selector, its upload limits and its token form from
// GET /api/v1/instance. A Build that did not fill Deps.Instance would answer an all-zero document,
// which no test inside the api package can catch, and the dashboard would offer a zero-byte upload
// limit and no retention at all. The values have to be this instance's own configuration and this
// binary's version.
func TestBuildWiresTheInstanceDocumentFromTheConfig(t *testing.T) {
	c := devConfig(t)
	app := buildApp(t, c)
	rr := do(app.Handler(), "GET", "drop.localhost:8080", "/api/v1/instance", nil, nil)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	var got api.InstanceRepr
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))

	require.Equal(t, version.Version, got.Version)
	require.NotEmpty(t, got.Version)
	require.Equal(t, "none", got.AuthProvider, "the mode buildAuth switched on")
	require.Equal(t, "drop.localhost", got.BaseDomain, "the domain drops are served under")
	require.Equal(t, "30d", got.Retention.Default)
	require.Equal(t, int64(c.Deploy.MaxZipBytes), got.Limits.MaxZipBytes, "the same limit the upload gate enforces")
	require.Equal(t, c.Limits.MaxDropsPerUser, got.Limits.MaxDropsPerUser)
	require.Contains(t, got.Features, "connectors", "the capabilities this build registered")
	require.NotContains(t, got.Features, "browserLinks", "an instance with no sign-in has no browser links")
	require.Equal(t, api.InstanceFromConfig(c, version.Version), got, "and every other field of the same configuration")
}

// A reaper whose KeepHistory is left at its zero value purges every superseded and ready version
// past the grace period, drafts included, which is not what an unconfigured instance promises.
// devConfig names no keepHistory, so this is what a plain configuration file actually runs with, and
// the instance answer has to report the same number the reaper enforces.
func TestBuildWiresKeepHistoryFromTheConfig(t *testing.T) {
	c := devConfig(t)
	require.Equal(t, 5, c.Deploy.KeepHistory, "the default an unconfigured file parses to")
	app := buildApp(t, c)
	require.Equal(t, 5, app.reaper.KeepHistory)

	c = devConfig(t)
	c.Deploy.KeepHistory = 2
	app = buildApp(t, c)
	require.Equal(t, 2, app.reaper.KeepHistory, "the configured count reaches the reaper")
	rr := do(app.Handler(), "GET", "drop.localhost:8080", "/api/v1/instance", nil, nil)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	var got api.InstanceRepr
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	require.Equal(t, 2, got.Deploy.KeepHistory, "and the same count is what the dashboard is told")
}

// TestBuildWiresTheCommentCapFromTheConfig pins both ends of social.maxCommentBytes: the number the
// instance endpoint reports and the number addComment enforces are the configured one, from one
// Config. A Deps left unwired would carry zero here, which refuses every comment ever written while
// the endpoint went on reporting 4096, so the enforcing half is driven through the real route rather
// than read off the document.
func TestBuildWiresTheCommentCapFromTheConfig(t *testing.T) {
	c := devConfig(t)
	require.Equal(t, 4096, c.Social.MaxCommentBytes, "the default an unconfigured file parses to")
	c.Social.MaxCommentBytes = 12
	app := buildApp(t, c)
	h := app.Handler()

	rr := do(h, "GET", "drop.localhost:8080", "/api/v1/instance", nil, nil)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	var inst api.InstanceRepr
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &inst))
	require.Equal(t, 12, inst.Social.MaxCommentBytes, "the cap the dashboard renders its counter from")

	json200 := map[string]string{"Content-Type": "application/json", "Origin": "http://drop.localhost:8080"}
	rr = do(h, "POST", "drop.localhost:8080", "/api/v1/drops?type=site&slug=capped",
		bytes.NewReader(zipOf(t, map[string]string{"index.html": "x"})), map[string]string{
			"Content-Type": "application/zip", "Origin": "http://drop.localhost:8080",
		})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	var created struct {
		Deploy struct {
			ID string `json:"id"`
		} `json:"deploy"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &created))

	rr = do(h, "POST", "drop.localhost:8080", "/api/v1/drops/capped/comments",
		bytes.NewReader([]byte(`{"body":"`+strings.Repeat("x", 12)+`"}`)), json200)
	require.Equal(t, 201, rr.Code, "exactly the configured cap is accepted: %s", rr.Body.String())
	rr = do(h, "POST", "drop.localhost:8080", "/api/v1/drops/capped/comments",
		bytes.NewReader([]byte(`{"body":"`+strings.Repeat("x", 13)+`"}`)), json200)
	require.Equal(t, 400, rr.Code, "one byte over the configured cap is not")

	// Let the background deploy finish before the cleanup closes the application under it.
	rr = do(h, "GET", "drop.localhost:8080", "/api/v1/deploys/"+created.Deploy.ID+"?wait=10s", nil, nil)
	require.Equal(t, 200, rr.Code, rr.Body.String())
}

// The reaper must wait twice the slug cache TTL before purging a soft-deleted drop: every replica's
// slug cache has lapsed and is already answering 404 for the drop before its objects go, rather than
// a 503 from whichever replica still has the old entry cached. This is what section 9.4 of the spec
// promises, and it is only true if Build actually wires the field.
func TestBuildWiresThePurgeGraceToTwiceTheSlugCacheTTL(t *testing.T) {
	app := buildApp(t, devConfig(t))
	require.NotZero(t, app.reaper.PurgeGrace, "a zero PurgeGrace purges on the same tick a drop expires")
	require.Equal(t, 2*slugCacheTTL, app.reaper.PurgeGrace)
}

// Build must fail rather than start when a dependency it cannot serve without is unreachable: a pod
// with no store or no identity provider is worse than one that restarts until both answer.
func TestBuildSurfacesDriverErrors(t *testing.T) {
	postgres := devConfig(t)
	postgres.Database.Driver = "postgres"
	postgres.Database.URL = "postgres://nobody@127.0.0.1:1/dropshelf?connect_timeout=1"
	_, err := Build(context.Background(), postgres, quietLogger())
	require.Error(t, err, "an unreachable Postgres fails Build rather than serving without a store")
	require.NotContains(t, err.Error(), "Plan 2")

	oidc := devConfig(t)
	oidc.Auth.Provider = "oidc"
	oidc.Auth.OIDC.Issuer = "http://127.0.0.1:1"
	oidc.Auth.OIDC.ClientID, oidc.Auth.OIDC.ClientSecret = "c", "s"
	oidc.Auth.Session.Secrets = []string{"0123456789abcdef0123456789abcdef"}
	_, err = Build(context.Background(), oidc, quietLogger())
	require.Error(t, err, "an unreachable issuer fails Build; the pod restarts until discovery works")
	require.NotContains(t, err.Error(), "Plan 2")
}

// The s3 driver is reachable from the wiring. The SDK resolves its configuration and builds a client
// without contacting the bucket, so this needs no object store; the environment is pinned to nothing
// so the result does not depend on whatever AWS configuration the machine happens to carry.
func TestOpenBlobBuildsTheS3Driver(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "absent-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "absent-credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")

	c := devConfig(t)
	c.Storage.Driver = "s3"
	c.Storage.S3 = config.S3Config{Bucket: "dropshelf-test", Region: "us-east-1",
		Endpoint: "http://127.0.0.1:1", ForcePathStyle: true, Checksums: "auto"}
	require.NoError(t, config.Validate(c))
	bl, err := OpenBlob(context.Background(), c)
	require.NoError(t, err)
	require.NotNil(t, bl)
}

// TestControlPlaneUnknownPathIsProblemJSON pins the control mux's own fallback: the API router
// registers nothing at /, so without it these paths would get net/http's plain-text 404. The
// dashboard owns that fallback now, so the paths carry extensions: a file name it does not have is a
// 404, while a bare /nope is a client route the app answers with its own shell.
func TestControlPlaneUnknownPathIsProblemJSON(t *testing.T) {
	h := buildApp(t, devConfig(t)).Handler()
	for _, path := range []string{"/metrics.json", "/nope.txt", "/api.js", "/assets/gone-abc123.js"} {
		rr := do(h, "GET", "drop.localhost:8080", path, nil, nil)
		require.Equal(t, 404, rr.Code, path)
		require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"), path)
		require.Equal(t, "nosniff", rr.Header().Get("X-Content-Type-Options"), path)
	}
	// A method the dashboard does not serve is a 405 with an Allow header, in the same problem+json.
	rr405 := do(h, "POST", "drop.localhost:8080", "/nope", nil, nil)
	require.Equal(t, 405, rr405.Code)
	require.Equal(t, "GET, HEAD", rr405.Header().Get("Allow"))
	require.Equal(t, "application/problem+json", rr405.Header().Get("Content-Type"))
	// An unknown route below /api/v1/ is the API router's own fallback, also problem+json.
	rr := do(h, "GET", "drop.localhost:8080", "/api/v1/nope", nil, nil)
	require.Equal(t, 404, rr.Code)
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))
	// An unknown host is the router's fallback.
	rr = do(h, "GET", "other.example.com", "/", nil, nil)
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))
}

func TestRequestIDIsOutermost(t *testing.T) {
	h := buildApp(t, devConfig(t)).Handler()
	// Every tree echoes the id, which only holds if RequestID wraps the router rather than one mux.
	for _, tc := range []struct{ host, path string }{
		{"10.0.0.1:8080", "/healthz"},
		{"drop.localhost:8080", "/api/v1/me"},
		{"nothing.drop.localhost:8080", "/"},
		{"other.example.com", "/"},
	} {
		rr := do(h, "GET", tc.host, tc.path, nil, map[string]string{"X-Request-Id": "rid-1234"})
		require.Equal(t, "rid-1234", rr.Header().Get("X-Request-Id"), tc.path)
	}
}

// TestMetricsRouteLabel pins that Metrics.HTTP sits directly around a mux: r.Pattern is set on the
// request pointer the mux receives, so anything doing r.WithContext in between empties the label.
// The API's own routes reach the label through auth.Require, which copies the pattern its inner mux
// matched back onto the request the metrics middleware is holding.
func TestMetricsRouteLabel(t *testing.T) {
	app := buildApp(t, devConfig(t))
	h := app.Handler()
	do(h, "GET", "drop.localhost:8080", "/api/v1/me", nil, nil)
	do(h, "GET", "drop.localhost:8080", "/api/v1/drops", nil, nil)
	do(h, "GET", "drop.localhost:8080", "/api/v1/nothing", nil, nil)
	do(h, "GET", "drop.localhost:8080", "/", nil, nil)
	do(h, "GET", "nothing.drop.localhost:8080", "/", nil, nil)

	mrr := httptest.NewRecorder()
	app.MetricsHandler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	body := mrr.Body.String()
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="control",route="GET /api/v1/me"}`)
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="control",route="GET /api/v1/drops"}`)
	// The catch-all keeps every unknown API path in one series rather than one per path.
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="control",route="/api/v1/"}`)
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="control",route="GET /{$}"}`)
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="drop",route="drop"}`)
	require.NotContains(t, body, `route=""`, "an empty route label means the metrics middleware is not directly around the mux")
	require.Contains(t, body, `dropshelf_http_requests_total{code="200",host_class="control",method="GET"}`)
}

// TestHostTreeCountsPanics pins that Recover is mounted inside Metrics.HTTP. Metrics.HTTP records
// after next.ServeHTTP with no defer, so a panic escaping it leaves the request uncounted.
func TestHostTreeCountsPanics(t *testing.T) {
	m := obs.NewMetrics(nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("boom") })
	h := hostTree(m, quietLogger(), "control", patternRoute, mux)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "http://x/boom", nil))
	require.Equal(t, 500, rr.Code)
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))

	mrr := httptest.NewRecorder()
	m.Handler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	body := mrr.Body.String()
	require.Contains(t, body, `dropshelf_http_requests_total{code="500",host_class="control",method="GET"} 1`)
	require.Contains(t, body, `dropshelf_http_request_duration_seconds_count{host_class="control",route="GET /boom"} 1`)
}

// TestDeployAndServeEndToEnd drives a real upload through the wired application and then fetches the
// published file from the drop host. It is the one test that proves the deploy service, the uploader,
// the blob store and the serving path were handed the same components.
func TestDeployAndServeEndToEnd(t *testing.T) {
	c := devConfig(t)
	var logs strings.Builder
	app, err := Build(context.Background(), c, slog.New(slog.NewTextHandler(&logs, nil)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Close()) })
	h := app.Handler()

	body := zipOf(t, map[string]string{"index.html": "<h1>hello from dropshelf</h1>"})
	rr := do(h, "POST", "drop.localhost:8080", "/api/v1/drops?type=site&slug=demo", bytes.NewReader(body), map[string]string{
		"Content-Type": "application/zip",
		"Origin":       "http://drop.localhost:8080",
	})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	var created struct {
		Deploy struct {
			ID string `json:"id"`
		} `json:"deploy"`
		Drop struct {
			Slug string `json:"slug"`
			URL  string `json:"url"`
		} `json:"drop"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &created))
	require.Equal(t, "demo", created.Drop.Slug)
	require.Equal(t, "http://demo.drop.localhost:8080", created.Drop.URL)

	var status string
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		pr := do(h, "GET", "drop.localhost:8080", "/api/v1/deploys/"+created.Deploy.ID+"?wait=5s", nil, nil)
		require.Equal(t, 200, pr.Code, pr.Body.String())
		var got struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(pr.Body.Bytes(), &got))
		status = got.Status
		if status != "pending" {
			require.Equal(t, "live", status, got.Error)
			break
		}
	}
	require.Equal(t, "live", status)

	sr := do(h, "GET", "demo.drop.localhost:8080", "/", nil, nil)
	require.Equal(t, 200, sr.Code)
	require.Contains(t, sr.Body.String(), "hello from dropshelf")
	require.True(t, strings.HasPrefix(sr.Header().Get("Content-Type"), "text/html"))

	// An indexed file disappearing is repaired from the bucket, but it must still be observable.
	files, err := filepath.Glob(filepath.Join(c.Cache.Dir, "objects", "*", "*"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.NoError(t, os.Remove(files[0]))
	sr = do(h, "GET", "demo.drop.localhost:8080", "/", nil, nil)
	require.Equal(t, 200, sr.Code)
	require.Equal(t, "<h1>hello from dropshelf</h1>", sr.Body.String())
	require.FileExists(t, files[0])
	require.Contains(t, logs.String(), "level=WARN")
	require.Contains(t, logs.String(), "op=open")
	require.Equal(t, 1, strings.Count(logs.String(), "object cache failed"))
	mrr := httptest.NewRecorder()
	app.MetricsHandler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	require.Contains(t, mrr.Body.String(), `dropshelf_cache_errors_total{cache="object",op="open"} 1`)

	// Corruption is logged by the same hook at error level. The uncached bucket read still wins.
	require.NoError(t, filepath.Walk(c.Storage.FS.Root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && info.Name() == "index.html" {
			return os.WriteFile(path, bytes.Repeat([]byte("x"), int(info.Size())), 0o600)
		}
		return nil
	}))
	require.NoError(t, os.Remove(files[0]))
	sr = do(h, "GET", "demo.drop.localhost:8080", "/", nil, nil)
	require.Equal(t, 200, sr.Code)
	require.Equal(t, strings.Repeat("x", len("<h1>hello from dropshelf</h1>")), sr.Body.String())
	require.NoFileExists(t, files[0])
	require.Contains(t, logs.String(), "level=ERROR")
	require.Contains(t, logs.String(), "op=fill")
	require.Equal(t, 2, strings.Count(logs.String(), "object cache failed"),
		"the second missing open falls inside the first one's log window and is only counted; the mismatch is its own key and is logged")
	require.Contains(t, logs.String(), "suppressed=0")
	mrr = httptest.NewRecorder()
	app.MetricsHandler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	require.Contains(t, mrr.Body.String(), `dropshelf_cache_errors_total{cache="object",op="open"} 2`)
	require.Contains(t, mrr.Body.String(), `dropshelf_cache_errors_total{cache="object",op="fill"} 1`)
	require.Equal(t, 200, readyz(app).Code)
}

func TestRunDrainsAndFlipsReadiness(t *testing.T) {
	c := devConfig(t)
	c.Server.Listen = "127.0.0.1:0"
	c.Server.MetricsListen = "127.0.0.1:0"
	// Both drain budgets, so the drain is bounded and the pair is still one validation accepts: a
	// shutdown budget shorter than the listener budget would launch a deploy admitted late in the
	// drain and cancel it at once. The assertion is what keeps this fixture honest about that.
	c.Server.Timeouts.Default = config.Duration(2 * time.Second)
	c.Server.Timeouts.Shutdown = config.Duration(2 * time.Second)
	require.NoError(t, config.Validate(c))
	app := buildApp(t, c)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	rr := do(app.Handler(), "GET", "10.0.0.1:8080", "/readyz", nil, nil)
	require.Equal(t, 200, rr.Code)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the context was cancelled")
	}
	rr = do(app.Handler(), "GET", "10.0.0.1:8080", "/readyz", nil, nil)
	require.Equal(t, 503, rr.Code, "readiness stays down once draining began")
	require.Contains(t, rr.Body.String(), "shutting down")
}

// TestRunForcesTheDrainWhenAnUploadOutlastsIt covers what the readiness test above cannot reach. An
// upload whose body stalls holds a connection open past the listeners' budget, so http.Server's
// Shutdown returns its deadline error and leaves both the connection and the handler running. That
// handler has an upload deadline of its own that is far longer, and it calls into the deploy service
// and the store, so the drain has to cancel the request contexts, force the listener closed and join
// the handler before Run returns and Close is allowed to release the store.
func TestRunForcesTheDrainWhenAnUploadOutlastsIt(t *testing.T) {
	c := devConfig(t)
	c.Server.Listen = "127.0.0.1:0"
	c.Server.MetricsListen = "127.0.0.1:0"
	c.Server.Timeouts.Default = config.Duration(200 * time.Millisecond)  // the listeners' budget
	c.Server.Timeouts.Shutdown = config.Duration(200 * time.Millisecond) // the deploys' budget, never the shorter
	c.Server.Timeouts.Upload = config.Duration(time.Hour)                // the handler's own, far longer
	require.NoError(t, config.Validate(c))
	app := buildApp(t, c)

	// The application handler is wrapped rather than replaced: the request goes through the real API,
	// and the wrapper is only how the test sees the handler block on the body and, later, return.
	body := zipOf(t, map[string]string{"index.html": "<h1>held</h1>"})
	stalled := make(chan struct{})
	var returned atomic.Bool
	inner := app.handler
	app.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			r.Body = &stalledBody{ReadCloser: r.Body, want: len(body), blocked: stalled}
			defer returned.Store(true)
		}
		inner.ServeHTTP(w, r)
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	var addr string
	require.Eventually(t, func() bool { addr = app.Addr(); return addr != "" }, 5*time.Second, 5*time.Millisecond,
		"Run never began serving the main listener")

	// An upload that declares one more byte than it sends. The handler blocks reading the rest, which
	// is what neither the drain's budget nor a cancelled context can end: only closing the connection
	// or the upload deadline an hour away does.
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "POST /api/v1/drops?type=site&slug=held HTTP/1.1\r\nHost: drop.localhost:8080\r\n"+
		"Content-Type: application/zip\r\nOrigin: http://drop.localhost:8080\r\nContent-Length: %d\r\n\r\n", len(body)+1)
	require.NoError(t, err)
	_, err = conn.Write(body)
	require.NoError(t, err)
	// Waiting for the handler to be inside the read that cannot finish, rather than merely to have
	// started, is what makes the rest of this deterministic: the drain below then always finds a
	// deploy admitted and a request that only a closed connection can end.
	select {
	case <-stalled:
	case <-time.After(5 * time.Second):
		t.Fatal("the upload never blocked reading its body")
	}

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return: the drain is waiting for a request its own budget had given up on")
	}
	require.True(t, returned.Load(),
		"Run returned while the upload handler was still running, so Close releases the store underneath it")

	// The refused upload is accounted for rather than abandoned: it never got past reading its body,
	// so it left no drop and no deploy row for the janitor to guess about.
	_, err = app.store.Drops().GetBySlug(context.Background(), "held")
	require.ErrorIs(t, err, store.ErrNotFound)

	// And the connection is gone, which is what actually ended that body read.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Read(make([]byte, 1))
	require.Error(t, err, "the drain left the connection open after its budget had expired")
}

// stalledBody closes blocked as the handler enters the read that cannot return: every byte the
// client declared has been consumed, and no more is coming. Read is only ever called by the one
// handler goroutine, so the counter needs no lock of its own.
type stalledBody struct {
	io.ReadCloser
	want    int
	read    int
	blocked chan struct{}
	once    sync.Once
}

func (b *stalledBody) Read(p []byte) (int, error) {
	if b.read >= b.want {
		b.once.Do(func() { close(b.blocked) })
	}
	n, err := b.ReadCloser.Read(p)
	b.read += n
	return n, err
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestBuildRequiresAWritableCacheDirectory(t *testing.T) {
	c := devConfig(t)
	require.NoError(t, os.WriteFile(c.Cache.Dir, []byte("not a directory"), 0o600))
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	app, err := Build(context.Background(), c, log)
	if app != nil {
		require.NoError(t, app.Close())
	}
	require.Nil(t, app)
	require.ErrorContains(t, err, "cache dir:")
	require.Contains(t, logs.String(), "level=WARN")
	require.Contains(t, logs.String(), "op=fill")
	require.Equal(t, 1, strings.Count(logs.String(), "object cache failed"))
}

func TestReadyzAcceptsAMissingCacheDirectory(t *testing.T) {
	c := devConfig(t)
	app := buildApp(t, c)
	require.DirExists(t, filepath.Join(c.Cache.Dir, "objects"))
	require.NoError(t, os.RemoveAll(c.Cache.Dir))
	require.Equal(t, 200, readyz(app).Code, "cache failure never enters readiness")
}

// The admin routes are wired to a service and the Settings screen to this process: the storage quota
// the configuration names is the one the deploy service enforces and the instance reports, the
// configuration it shows is this one in its own units, and the reaper's last run appears once the
// reaper has run.
func TestBuildWiresTheAdminServiceAndSettings(t *testing.T) {
	c := devConfig(t)
	c.Limits.MaxLiveBytesPerUser = config.Bytes(5 << 30)
	app := buildApp(t, c)
	require.Equal(t, int64(5<<30), app.deploys.MaxLiveBytesPerUser)

	rr := do(app.Handler(), "GET", "drop.localhost:8080", "/api/v1/instance", nil, nil)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	var inst api.InstanceRepr
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &inst))
	require.Equal(t, int64(5<<30), inst.Limits.MaxLiveBytesPerUser)

	rr = do(app.Handler(), "GET", "drop.localhost:8080", "/api/v1/admin/users", nil, nil)
	require.Equal(t, 200, rr.Code, "the none mode's member is an admin, and the route has a service behind it: %s", rr.Body.String())

	settings := func() api.SettingsRepr {
		rr := do(app.Handler(), "GET", "drop.localhost:8080", "/api/v1/admin/settings", nil, nil)
		require.Equal(t, 200, rr.Code, rr.Body.String())
		var s api.SettingsRepr
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &s))
		return s
	}
	s := settings()
	require.Equal(t, version.Version, s.Version)
	require.Contains(t, s.Config, "baseDomain: drop.localhost")
	require.Contains(t, s.Config, "maxLiveBytesPerUser: 5GB", "sizes in the file's units")
	require.Nil(t, s.ReaperLastRun, "the reaper has not run")
	require.NoError(t, app.reaper.RunOnce(context.Background()))
	s = settings()
	require.NotNil(t, s.ReaperLastRun)
	require.Equal(t, app.reaper.LastRun(), *s.ReaperLastRun)
}

// TestMCPIsMountedBehindABearerCheck pins the wiring of /mcp in none mode, where there is no OAuth
// server: the token authenticator alone, not the control plane's fallback, a refusal that points at
// no metadata, and no metadata documents promising an authorization server that is not there.
func TestMCPIsMountedBehindABearerCheck(t *testing.T) {
	app := buildApp(t, devConfig(t))

	// auth.provider none makes every control-plane request the local admin, so a 401 here is what
	// shows /mcp does not use that fallback: the SDK itself would have answered 200 or 400.
	rr := do(app.Handler(), "POST", "drop.localhost:8080", "/mcp", strings.NewReader(`{}`), map[string]string{"Content-Type": "application/json"})
	require.Equal(t, 401, rr.Code)
	require.Equal(t, "Bearer", rr.Header().Get("WWW-Authenticate"))
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))

	rr = do(app.Handler(), "POST", "drop.localhost:8080", "/mcp", strings.NewReader(`{}`),
		map[string]string{"Content-Type": "application/json", "Authorization": "Bearer odp_revoked"})
	require.Equal(t, 401, rr.Code)
	require.Equal(t, `Bearer error="invalid_token"`, rr.Header().Get("WWW-Authenticate"), "a refused token is told so, so a client refreshes")

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/oauth/authorize"} {
		rr = do(app.Handler(), "GET", "drop.localhost:8080", path, nil, nil)
		require.Contains(t, []int{404, 405}, rr.Code, path)
		require.NotContains(t, rr.Header().Get("Content-Type"), "text/html", path+": not the dashboard's page")
	}
}

// A session cookie does not open /mcp: the transport is a token client's. The oidc harness is the
// one that can present a real session.
func TestMCPRefusesASessionCookie(t *testing.T) {
	a := buildOIDCApp(t, nil)
	_, cookies := a.login(t, "")
	session := cookies["dropshelf_session"]
	require.Equal(t, 200, do(a.h, "GET", controlHost, "/api/v1/me", nil, withCookie(session)).Code, "the session itself works")

	rr := do(a.h, "POST", controlHost, "/mcp", strings.NewReader(`{}`), sessionHeaders(session, "application/json"))
	require.Equal(t, 401, rr.Code)
	require.Equal(t, `Bearer resource_metadata="`+controlOrigin+`/.well-known/oauth-protected-resource"`, rr.Header().Get("WWW-Authenticate"))
}

// lockedBuffer is a log sink the deploy service's goroutines and the test can share under -race.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// mcpTransport presents the token and a request id on every call, names the control plane in Host
// while dialing the loopback test server, and records the request id each answer carries.
type mcpTransport struct {
	token, requestID string
	mu               sync.Mutex
	answered         []string
}

func (m *mcpTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = controlHost
	r.Header.Set("Authorization", "Bearer "+m.token)
	r.Header.Set("X-Request-Id", m.requestID)
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		m.mu.Lock()
		m.answered = append(m.answered, res.Header.Get("X-Request-Id"))
		m.mu.Unlock()
	}
	return res, err
}

func (m *mcpTransport) ids() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.answered...)
}

// TestMCPThroughTheMountedHandler drives the SDK's own client through a real listener. The listener
// is loopback and the Host is not, which is the request the SDK's DNS rebinding guard refuses with
// 403 unless New disables it. A write made through a tool reaches the API with the outer request's
// id and the mcp source, so its event line is traceable to the agent's HTTP request. The id the
// agent sends is one obs.RequestID replaces, so the event line can only carry the minted id if the
// tool call's context derives from the outer request.
func TestMCPThroughTheMountedHandler(t *testing.T) {
	logs := &lockedBuffer{}
	app, err := Build(context.Background(), devConfig(t), slog.New(slog.NewTextHandler(logs, nil)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Close()) })

	rr := do(app.Handler(), "POST", controlHost, "/api/v1/tokens", strings.NewReader(`{"name":"agent"}`),
		map[string]string{"Content-Type": "application/json", "Origin": controlOrigin})
	require.Equal(t, 201, rr.Code, rr.Body.String())
	var tok struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &tok))

	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	unusable := strings.Repeat("x", 129)
	tr := &mcpTransport{token: tok.Token, requestID: unusable}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: tr}}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	tools, err := s.ListTools(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 18)

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "write_drop_files", Arguments: map[string]any{
		"slug": "agent-demo", "type": "site", "note": "First", "publish": true, "files": []map[string]any{{"path": "index.html", "content": "<h1>from mcp</h1>"}}}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)
	// fetch_from_drop reaches the drop hosts' handler in process, at the drop's own address.
	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "fetch_from_drop", Arguments: map[string]any{"slug": "agent-demo"}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)
	fetched := res.StructuredContent.(map[string]any)
	require.Equal(t, float64(200), fetched["status"], "%+v", fetched)
	require.Contains(t, fetched["body"], "<h1>from mcp</h1>")
	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "fetch_from_drop", Arguments: map[string]any{"slug": "agent-demo", "path": "/_dropshelf/me"}})
	require.NoError(t, err)
	require.Equal(t, float64(200), res.StructuredContent.(map[string]any)["status"], "%+v", res.StructuredContent)
	require.Contains(t, res.StructuredContent.(map[string]any)["body"], `"email"`)
	// A draft is read at its preview address before it is published, and the live drop is unchanged.
	versions, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_versions", Arguments: map[string]any{"slug": "agent-demo"}})
	require.NoError(t, err)
	live := versions.StructuredContent.(map[string]any)["items"].([]any)[0].(map[string]any)["id"]
	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "write_drop_files", Arguments: map[string]any{
		"slug": "agent-demo", "base": live, "note": "Second", "files": []map[string]any{{"path": "index.html", "content": "<h1>a draft</h1>"}}}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)
	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "fetch_from_drop", Arguments: map[string]any{"slug": "agent-demo", "version": 2}})
	require.NoError(t, err)
	require.Contains(t, res.StructuredContent.(map[string]any)["body"], "<h1>a draft</h1>", "%+v", res.StructuredContent)
	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "fetch_from_drop", Arguments: map[string]any{"slug": "agent-demo"}})
	require.NoError(t, err)
	require.Contains(t, res.StructuredContent.(map[string]any)["body"], "<h1>from mcp</h1>")

	res, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "share_drop", Arguments: map[string]any{
		"slug": "agent-demo", "visibility": "restricted"}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)

	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "event=drop.visibility") {
			line = l
		}
	}
	require.NotEmpty(t, line, logs.String())
	require.Contains(t, line, "source=mcp")
	require.NotContains(t, line, unusable)
	var rid string
	for _, f := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(f, "request_id="); ok {
			rid = v
		}
	}
	require.NotEmpty(t, rid, line)
	require.Contains(t, tr.ids(), rid, "the event carries the id the outer request was answered under")
}

// TestRunServesTheDropDatabaseStreamAndEndsItOnTheDrain drives the wiring end to end on a real
// listener: with platform.db on, the bus's listener comes up, a write through the drop host reaches
// an open stream, and the drain closes the stream without waiting for its heartbeat.
func TestRunServesTheDropDatabaseStreamAndEndsItOnTheDrain(t *testing.T) {
	c := devConfig(t)
	c.Server.Listen = "127.0.0.1:0"
	c.Server.MetricsListen = "127.0.0.1:0"
	c.Server.Timeouts.Default = config.Duration(2 * time.Second)
	c.Server.Timeouts.Shutdown = config.Duration(2 * time.Second)
	c.Platform.DB.Enabled = true
	c.Platform.DB.Heartbeat = config.Duration(5 * time.Second)
	require.NoError(t, config.Validate(c))
	app := buildApp(t, c)
	ctx := context.Background()
	local, err := app.store.Identities().Get(ctx, "none|local")
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, app.store.Drops().Create(ctx, &store.Drop{Type: store.TypeSite, ID: "S-lunch", Slug: "lunch", OwnerID: local.UserID, CreatedAt: now, UpdatedAt: now}))

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Run(runCtx) }()
	defer func() {
		cancel()
		<-done
	}()
	listenerUp := func() bool {
		rr := httptest.NewRecorder()
		app.MetricsHandler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
		return app.Addr() != "" && strings.Contains(rr.Body.String(), "dropshelf_platform_listener_up 1")
	}
	for deadline := time.Now().Add(10 * time.Second); !listenerUp(); time.Sleep(20 * time.Millisecond) {
		require.True(t, time.Now().Before(deadline), "the realtime listener never came up")
	}

	req, err := http.NewRequest("GET", "http://"+app.Addr()+"/_dropshelf/db/votes/_events", nil)
	require.NoError(t, err)
	req.Host = "lunch.drop.localhost"
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	events := make(chan string, 16)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if e, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				events <- e
			}
		}
	}()
	next := func() string {
		select {
		case e, ok := <-events:
			require.True(t, ok, "the stream closed")
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
		return ""
	}
	require.Equal(t, "ready", next())

	post, err := http.NewRequest("POST", "http://"+app.Addr()+"/_dropshelf/db/votes?id=a", strings.NewReader(`{"place":"Taco Truck"}`))
	require.NoError(t, err)
	post.Host = "lunch.drop.localhost"
	post.Header.Set("Content-Type", "application/json")
	presp, err := http.DefaultClient.Do(post)
	require.NoError(t, err)
	_ = presp.Body.Close()
	require.Equal(t, http.StatusCreated, presp.StatusCode)
	require.Equal(t, "change", next())

	cancel()
	select {
	case _, ok := <-events:
		require.False(t, ok, "the drain ends the stream with no event of its own")
	case <-time.After(3 * time.Second):
		t.Fatal("the drain left the stream open")
	}
}

// Connectors on builds the runtime, and the Postgres driver is in the binary.
func TestBuildWithConnectors(t *testing.T) {
	c := devConfig(t)
	off := buildApp(t, c)
	require.Nil(t, off.connectors, "off by default")
	c.Connectors.Enabled = true
	c.Connectors.Secrets = []string{"0123456789abcdef0123456789abcdef"}
	app := buildApp(t, c)
	require.NotNil(t, app.connectors)
	require.NotNil(t, app.deploys.Queries, "the deploy service checks queries files")
	require.Nil(t, off.deploys.Queries)
	_, ok := connector.LookupDriver("postgres")
	require.True(t, ok, "the server registers the Postgres driver")
}

// TestMetricsCarryThePoolAndTheRuntime pins that the listener serves what an operator needs to tell
// a slow database from a pool that is too small, and a starved replica from a slow one.
func TestMetricsCarryThePoolAndTheRuntime(t *testing.T) {
	app := buildApp(t, devConfig(t))
	mrr := httptest.NewRecorder()
	app.MetricsHandler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	body := mrr.Body.String()
	require.Contains(t, body, `go_sql_max_open_connections{db_name="dropshelf"} 16`)
	require.Contains(t, body, `go_sql_wait_duration_seconds_total{db_name="dropshelf"}`)
	require.Contains(t, body, "\ngo_goroutines ")
}

func docsConfig(connectors, db bool) *config.Config {
	cfg := &config.Config{}
	cfg.Connectors.Enabled, cfg.Platform.DB.Enabled = connectors, db
	return cfg
}

func TestEnsureDocsSourceNeedsConnectorsAndTheDocumentDatabase(t *testing.T) {
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	for _, cfg := range []*config.Config{docsConfig(false, true), docsConfig(true, false)} {
		require.NoError(t, EnsureDocsSource(ctx, cfg, st, time.Now(), quietLogger()))
		_, err := st.Connectors().GetSourceByName(ctx, connector.DocsSource)
		require.ErrorIs(t, err, store.ErrNotFound)
	}
	require.NoError(t, EnsureDocsSource(ctx, docsConfig(true, true), st, time.Now(), quietLogger()))
	src, err := st.Connectors().GetSourceByName(ctx, connector.DocsSource)
	require.NoError(t, err)
	require.True(t, connector.BuiltIn(src))
}

func TestEnsureDocsSourceWarnsOnceWhenTheNameIsTaken(t *testing.T) {
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	now := time.Now()
	require.NoError(t, st.Connectors().CreateSource(ctx, &store.ConnectorSource{ID: "01JDOCS0000000000000000000", Name: connector.DocsSource, Kind: "sql", Driver: "postgres",
		Config: []byte(`{}`), SecretRef: "${DB}", CacheDefault: time.Minute, CacheMin: time.Minute, Timeout: time.Second, MaxRows: 5, MaxBytes: 5, MaxConcurrent: 1,
		CreatedAt: now, UpdatedAt: now}))
	var out bytes.Buffer
	require.NoError(t, EnsureDocsSource(ctx, docsConfig(true, true), st, now, slog.New(slog.NewTextHandler(&out, nil))), "the server still starts")
	require.Equal(t, 1, strings.Count(out.String(), "level=WARN"), out.String())
	require.Contains(t, out.String(), "source=documents")
}

func TestEnsureDocsSourceFailsWhenTheStoreDoes(t *testing.T) {
	st := lifecycletest.Postgres(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, EnsureDocsSource(ctx, docsConfig(true, true), st, time.Now(), quietLogger()))
}

func TestDocsStoreIsTheDocumentDatabaseWhenItIsOn(t *testing.T) {
	st := lifecycletest.Postgres(t)
	require.Nil(t, DocsStore(docsConfig(true, false), st), "off: a query published earlier has nothing to read")
	require.NotNil(t, DocsStore(docsConfig(true, true), st))
}
