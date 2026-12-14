package supportbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/servercheck"
	"github.com/dropshelf/dropshelf/internal/store"
)

// builtIn is every file a bundle of a healthy instance holds.
var builtIn = []string{"MANIFEST.txt", "version.json", "doctor.json", "config.yaml", "database.json", "instance.json", "features.json", "metrics.txt", "env.txt"}

var now = time.Date(2026, 12, 14, 9, 30, 5, 0, time.UTC)

// setup writes a configuration under a new directory, with extra YAML appended, a bucket root that
// exists and a metrics listener that answers with metrics, and opens it the way the command does.
func setup(t *testing.T, dbURL, extra string, metrics http.Handler) *servercheck.Env {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0o755))
	listen := "127.0.0.1:1"
	if metrics != nil {
		srv := httptest.NewServer(metrics)
		t.Cleanup(srv.Close)
		listen = strings.TrimPrefix(srv.URL, "http://")
	}
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
server: { baseDomain: drop.mark-host.test, publicBaseURL: "http://drop.mark-host.test:8080", spoolDir: `+dir+`/spool, metricsListen: "`+listen+`" }
database: { driver: postgres, url: "`+dbURL+`" }
storage: { driver: fs, fs: { root: `+dir+`/blobs } }
cache: { dir: `+dir+`/cache }
log: { level: info, format: json }
`+extra), 0o600))
	e := servercheck.Open(context.Background(), path, func(string) (string, bool) { return "", false })
	t.Cleanup(func() { _ = e.Close() })
	e.Environ = func() []string { return nil }
	return e
}

func healthy(t *testing.T) *servercheck.Env {
	return setup(t, lifecycletest.PostgresURL(t), "auth: { provider: none }\n", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "dropshelf_up 1\n")
	}))
}

const noDatabase = "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2"

// archive is a written bundle read back: each file's body by its name without the folder, the
// names in archive order, and the one folder they sit in.
type archive struct {
	files  map[string]string
	order  []string
	folder string
	modes  []int64
}

func write(t *testing.T, e *servercheck.Env) (archive, Summary) {
	t.Helper()
	var b bytes.Buffer
	s, err := Write(context.Background(), &b, e, now)
	require.NoError(t, err)
	zr, err := gzip.NewReader(&b)
	require.NoError(t, err)
	tr := tar.NewReader(zr)
	a := archive{files: map[string]string{}}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		folder, name, ok := strings.Cut(h.Name, "/")
		require.True(t, ok, h.Name)
		if a.folder == "" {
			a.folder = folder
		}
		require.Equal(t, a.folder, folder, "one folder")
		body, err := io.ReadAll(tr)
		require.NoError(t, err)
		a.files[name] = string(body)
		a.order = append(a.order, name)
		a.modes = append(a.modes, h.Mode)
	}
	return a, s
}

func TestBundleHoldsExactlyTheNamedFiles(t *testing.T) {
	a, s := write(t, healthy(t))
	require.Equal(t, builtIn, a.order)
	require.Equal(t, "dropshelf-support-20261214T093005Z", a.folder)
	for _, m := range a.modes {
		require.EqualValues(t, 0o644, m)
	}
	require.Equal(t, len(builtIn), s.Files)
	require.Positive(t, s.Bytes)
	require.Empty(t, s.Missing)
}

func TestManifest(t *testing.T) {
	a, _ := write(t, healthy(t))
	m := a.files["MANIFEST.txt"]
	head := strings.Join(strings.SplitN(m, "\n", 6)[:5], "\n")
	require.Contains(t, head, "hostnames")
	require.Contains(t, head, "connector sources")
	for _, s := range Sections() {
		require.Contains(t, m, s.Name)
		require.Contains(t, m, s.About)
	}
	never := m[strings.Index(m, "Never included:"):]
	for _, w := range []string{"drop files", "document data", "query text", "member emails", "drop names and addresses", "tokens", "secrets", "logs"} {
		require.Contains(t, never, w)
	}
}

func TestASectionThatFailsIsReportedNotFatal(t *testing.T) {
	a, s := write(t, setup(t, noDatabase, "auth: { provider: none }\n", nil))
	require.NotContains(t, a.files, "database.json")
	require.NotContains(t, a.files, "instance.json")
	require.Contains(t, s.Missing, "database.json")
	require.Contains(t, s.Missing, "instance.json")
	require.Contains(t, s.Missing, "metrics.txt")
	m := a.files["MANIFEST.txt"]
	for _, name := range []string{"database.json", "instance.json", "metrics.txt"} {
		require.Contains(t, m, name+" could not be filled: "+s.Missing[name])
	}
	require.Contains(t, a.files, "config.yaml")
	require.Contains(t, a.files, "doctor.json")
}

func TestARegisteredSectionIsWritten(t *testing.T) {
	Register(Section{Name: "extra.json", About: "a file other code adds",
		Fill: func(context.Context, *servercheck.Env) ([]byte, error) { return []byte(`{"extra":true}`), nil }})
	Register(Section{Name: "crash.json", About: "a file that crashes",
		Fill: func(context.Context, *servercheck.Env) ([]byte, error) { panic("boom") }})
	t.Cleanup(func() { unregister("extra.json"); unregister("crash.json") })
	a, s := write(t, healthy(t))
	require.Equal(t, `{"extra":true}`, a.files["extra.json"])
	require.Contains(t, a.files["MANIFEST.txt"], "a file other code adds")
	require.Equal(t, "the file could not be made", s.Missing["crash.json"])
}

func TestRegisterRefusesADuplicateName(t *testing.T) {
	require.Panics(t, func() { Register(Section{Name: "config.yaml"}) })
}

func TestConfigHasNoSecretAndNoEmail(t *testing.T) {
	const secret = "mark-secret-mark-secret-mark-secret"
	e := setup(t, "postgres://dropshelf:"+secret+"@127.0.0.1:1/none?sslmode=disable&connect_timeout=2", `
auth:
  provider: none
  admins: { emails: [a@mark-mail.test, b@mark-mail.test] }
  oidc: { allowedEmailDomains: [example.com] }
connectors: { enabled: true, secrets: [`+secret+`] }
`, nil)
	require.NoError(t, e.ConfigErr)
	e.Cfg.Storage.Azure.Endpoint = "https://acct.blob.core.windows.net/?sv=2024&sig=" + secret
	e.Cfg.Auth.OIDC.Issuer = "https://user:" + secret + "@issuer.example.com"
	a, _ := write(t, e)
	c := a.files["config.yaml"]
	require.Contains(t, c, "emails: 2 addresses")
	require.Contains(t, c, "example.com")
	require.NotContains(t, c, "mark-mail")
	for name, body := range a.files {
		require.NotContains(t, body, secret, name)
	}
	require.Contains(t, c, "https://acct.blob.core.windows.net/?sig=[redacted]&sv=2024")
	require.Contains(t, c, "https://user:[redacted]@issuer.example.com")
	require.Contains(t, c, "url: postgres://dropshelf:[redacted]@127.0.0.1:1/none?", "the database's host and name stay")
}

func TestConfigWithBrokenValues(t *testing.T) {
	e := setup(t, noDatabase, "auth: { provider: none, admins: { emails: [\"a@mark-mail.test, b@mark-mail.test\", not-an-address-mark-mail] } }\n", nil)
	require.NoError(t, e.ConfigErr)
	e.Cfg.Storage.S3.Endpoint = "https://user:mark-secret-pw@minio.example.com:notaport/"
	e.Cfg.Storage.GCS.Endpoint = "https://gcs.example.com/?sig=%zz-mark-secret-q"
	a, _ := write(t, e)
	c := a.files["config.yaml"]
	require.Contains(t, c, "emails: 2 addresses")
	require.NotContains(t, c, "mark-mail")
	require.NotContains(t, c, "mark-secret")
}

func TestMetricsMustBeDropshelfs(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/metrics" {
				http.Redirect(w, r, "/private", http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, "dropshelf_up 1 # private page\n")
		},
		"another service": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>an admin page</html>") },
		"other series beside dropshelf's": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "dropshelf_up 1\n# TYPE private_logins counter\nprivate_logins{user=\"mark\"} 3\n")
		},
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "dropshelf_up 1\n")
			_, _ = w.Write(bytes.Repeat([]byte("# filler\n"), (maxMetricsBytes/9)+10))
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, s := write(t, setup(t, noDatabase, "auth: { provider: none }\n", h))
			require.NotContains(t, a.files, "metrics.txt")
			require.NotEmpty(t, s.Missing["metrics.txt"])
		})
	}
}

func TestRegisterRefusesAPath(t *testing.T) {
	for _, n := range []string{"", "a/b.json", "../x.json", ".", "..", "a\\b"} {
		require.Panics(t, func() { Register(Section{Name: n}) }, n)
	}
}

func TestDatabaseIsReadOnce(t *testing.T) {
	e := healthy(t)
	cs := &countingStore{Store: e.Store}
	e.Store = cs
	write(t, e)
	require.Equal(t, 1, cs.diagnostics)
}

type countingStore struct {
	store.Store
	diagnostics int
}

func (c *countingStore) Diagnostics(ctx context.Context, now time.Time) (*store.Diagnostics, error) {
	c.diagnostics++
	return c.Store.Diagnostics(ctx, now)
}

func TestAWordThatIsAlsoAPasswordStays(t *testing.T) {
	// The test database's password is "dropshelf": the bundle still says dropshelf everywhere else.
	a, _ := write(t, setup(t, lifecycletest.PostgresURL(t), "auth: { provider: none }\n", nil))
	require.Contains(t, a.files["doctor.json"], `"name": "dropshelf"`)
	require.Contains(t, a.files["MANIFEST.txt"], "dropshelf support bundle")
}

func TestDoctorJSONIsFullAndUnprobed(t *testing.T) {
	e := healthy(t)
	e.Probe = false
	a, _ := write(t, e)
	var d struct {
		Groups []struct {
			Checks []struct{ ID, Status, Detail string }
		}
	}
	require.NoError(t, json.Unmarshal([]byte(a.files["doctor.json"]), &d))
	details, probe := 0, ""
	for _, g := range d.Groups {
		for _, c := range g.Checks {
			if c.Detail != "" {
				details++
			}
			if c.ID == "storage.probe" {
				probe = c.Status
			}
		}
	}
	require.Positive(t, details, "doctor.json is the --full report")
	require.Equal(t, "skip", probe)

	broken := setup(t, noDatabase, "deploy: { maxZipBytes: mark-sensitive }\n", nil)
	require.ErrorContains(t, broken.ConfigErr, "mark-sensitive", "the error quotes the value")
	a, _ = write(t, broken)
	require.NotContains(t, a.files["doctor.json"], "mark-sensitive", "sensitive detail stays out")
}

func TestInstanceHoldsCountsOnly(t *testing.T) {
	e := healthy(t)
	seed(t, e.Store)
	a, _ := write(t, e)
	var inst struct {
		Members, MembersDisabled, Versions, Assets, FailedDeploys7d int
		DropsByType, DropsByVisibility                              map[string]int
	}
	require.NoError(t, json.Unmarshal([]byte(a.files["instance.json"]), &inst))
	require.Equal(t, 2, inst.Members)
	require.Equal(t, 1, inst.MembersDisabled)
	require.Equal(t, 1, inst.Versions)
	require.Equal(t, map[string]int{"site": 1}, inst.DropsByType)
	var db struct {
		Postgres      string
		Schema        struct{ Applied, Expected int }
		DatabaseBytes int64
		TableRows     map[string]int64
	}
	require.NoError(t, json.Unmarshal([]byte(a.files["database.json"]), &db))
	require.NotEmpty(t, db.Postgres)
	require.Positive(t, db.Schema.Applied)
	require.Equal(t, db.Schema.Expected, db.Schema.Applied)
	require.Positive(t, db.DatabaseBytes)
	require.Contains(t, db.TableRows, "drops")
}

// seed stores customer content whose every string carries a mark: two members, one disabled, a
// drop with a version, a document and a comment.
func seed(t *testing.T, st store.Store) {
	t.Helper()
	ctx, at := context.Background(), time.Now().UTC()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U1", Email: "one@mark-mail.test", Name: "mark-name One", CreatedAt: at, LastLoginAt: at}))
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U2", Email: "two@mark-mail.test", Name: "mark-name Two", CreatedAt: at, LastLoginAt: at, DisabledAt: &at}))
	name := "mark-name drop"
	require.NoError(t, st.Drops().Create(ctx, &store.Drop{Type: store.TypeSite, ID: "D1", Slug: "mark-slug", Name: &name, OwnerID: "U1",
		Visibility: store.VisibilityPublic, CreatedAt: at, UpdatedAt: at}))
	require.NoError(t, st.Deploys().Create(ctx, &store.Deploy{ID: "V1", DropID: "D1", Status: store.DeployReady, Source: "api", CreatedBy: "U1", CreatedAt: at, FinishedAt: &at}))
	_, err := st.Docs().Create(ctx, &store.Doc{DropID: "D1", Collection: "mark-doc", ID: "mark-doc-1", Data: json.RawMessage(`{"body":"mark-doc text"}`)},
		store.Actor{UserID: "U1", Editor: true}, store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 10, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16})
	require.NoError(t, err)
	require.NoError(t, st.Social().AddComment(ctx, &store.Comment{ID: "C1", DropID: "D1", UserID: "U1", Body: "mark-comment body", CreatedAt: at}))
}

func TestNoMarkOfCustomerContent(t *testing.T) {
	e := setup(t, lifecycletest.PostgresURL(t), "auth: { provider: none }\n", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `dropshelf_connector_runs_total{source="mark-source"} 3`+"\n")
	}))
	seed(t, e.Store)
	a, _ := write(t, e)
	mayName := map[string]bool{"config.yaml": true, "doctor.json": true, "metrics.txt": true}
	for name, body := range a.files {
		for _, m := range []string{"mark-mail", "mark-slug", "mark-name", "mark-doc", "mark-comment"} {
			require.NotContains(t, body, m, "%s holds customer content", name)
		}
		if !mayName[name] {
			require.NotContains(t, body, "mark-", "%s names a host or a source", name)
		}
	}
	require.Contains(t, a.files["metrics.txt"], "mark-source")
}

func TestFeatures(t *testing.T) {
	read := func(e *servercheck.Env) map[string]bool {
		a, _ := write(t, e)
		var f map[string]bool
		require.NoError(t, json.Unmarshal([]byte(a.files["features.json"]), &f))
		return f
	}
	off := read(setup(t, noDatabase, "auth: { provider: none }\n", nil))
	require.Equal(t, map[string]bool{"connectors": false, "db": false, "assets": false, "browserLinks": false, "oauth": false}, off)
	on := read(setup(t, noDatabase, `
auth: { provider: none }
connectors: { enabled: true, secrets: [0123456789abcdef0123456789abcdef] }
platform: { db: { enabled: true }, assets: { enabled: true } }
`, nil))
	require.True(t, on["connectors"])
	require.True(t, on["db"])
	require.True(t, on["assets"])
}

func TestMetrics(t *testing.T) {
	// A listener that takes the connection and never answers.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	e := setup(t, noDatabase, "auth: { provider: none }\n", nil)
	e.Cfg.Server.MetricsListen = l.Addr().String()
	start := time.Now()
	a, s := write(t, e)
	require.Less(t, time.Since(start), 10*time.Second)
	require.NotContains(t, a.files, "metrics.txt")
	require.Contains(t, s.Missing["metrics.txt"], "no answer in 2s")

	m, err := fillMetrics(context.Background(), e)
	require.Error(t, err)
	require.Nil(t, m)
}

func TestMetricsGivesUpAfterTwoSeconds(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	e := setup(t, noDatabase, "auth: { provider: none }\n", nil)
	e.Cfg.Server.MetricsListen = l.Addr().String()
	start := time.Now()
	_, err = fillMetrics(context.Background(), e)
	require.Error(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.GreaterOrEqual(t, time.Since(start), 2*time.Second)
}

func TestEnvHoldsNamesOnly(t *testing.T) {
	e := setup(t, noDatabase, "auth: { provider: none }\n", nil)
	e.Environ = func() []string { return []string{"DROPSHELF_A=mark-secret", "PATH=/bin", "DROPSHELF_B="} }
	a, _ := write(t, e)
	require.Equal(t, "DROPSHELF_A\nDROPSHELF_B\n", a.files["env.txt"])
}

func TestMetricsTakesDropshelfsOwnPage(t *testing.T) {
	page := "# HELP dropshelf_up 1 when up\n# TYPE dropshelf_up gauge\ndropshelf_up 1\n# TYPE go_goroutines gauge\ngo_goroutines 12\nprocess_open_fds 9\n"
	a, _ := write(t, setup(t, noDatabase, "auth: { provider: none }\n", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, page) })))
	require.Equal(t, page, a.files["metrics.txt"])
}

func TestManifestNamesEveryFileWithSourceNames(t *testing.T) {
	a, _ := write(t, setup(t, noDatabase, "auth: { provider: none }\n", nil))
	require.Contains(t, a.files["MANIFEST.txt"], "connector sources, in doctor.json, env.txt and metrics.txt")
}
