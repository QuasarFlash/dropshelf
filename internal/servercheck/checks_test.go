package servercheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/doctor"
	"github.com/dropshelf/dropshelf/internal/store"
)

func requireResult(t *testing.T, o doctor.Outcome, st doctor.Status, summary string) {
	t.Helper()
	require.Equal(t, st, o.Status, "%s: %s", o.ID, o.Summary)
	require.Equal(t, summary, o.Summary, o.ID)
}

// --- Config ---

func TestConfigLoads(t *testing.T) {
	requireResult(t, run(t, testEnv(t, testConfig(t)))["config.loads"], doctor.OK, "loads, no problems")
}

func TestConfigThatDoesNotValidate(t *testing.T) {
	err := &config.ValidationErrors{Problems: []string{
		`server.publicBaseURL must be an http or https URL, got "x"`,
		`storage.fs.root is required when storage.driver is fs`,
		`server.trustedProxies: "y" is not a CIDR`,
	}}
	out := run(t, &Env{ConfigErr: err})
	o := out["config.loads"]
	requireResult(t, o, doctor.Fail, "3 settings are wrong")
	require.Equal(t, []string{"server.publicBaseURL", "storage.fs.root", "server.trustedProxies"}, o.Items)
	require.Equal(t, "run with --full to see each message", o.Fix)
	require.Contains(t, o.Detail, `got "x"`)
	for id, other := range out {
		if id != "config.loads" {
			requireResult(t, other, doctor.Skip, "needs a configuration that loads")
		}
	}

	one := run(t, &Env{ConfigErr: &config.ValidationErrors{Problems: []string{"cache.dir is required"}}})["config.loads"]
	requireResult(t, one, doctor.Fail, "1 setting is wrong")
}

func TestConfigLoadErrorsOfEachKind(t *testing.T) {
	dir := t.TempDir()
	write := func(text string) string {
		p := filepath.Join(dir, fmt.Sprintf("c%d.yaml", time.Now().UnixNano()))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	load := func(path string, lookup func(string) (string, bool)) error {
		_, err := config.Load(path, lookup)
		require.Error(t, err)
		return err
	}
	good := "server: { baseDomain: d.example, publicBaseURL: https://d.example }\ndatabase: { url: \"postgres://h/db\" }\nstorage: { driver: fs, fs: { root: /srv } }\nauth: { provider: none }\n"
	none := env()

	o := run(t, &Env{ConfigErr: load(write(good+"cache: { dir: ${NOPE} }\n"), none)})["config.loads"]
	requireResult(t, o, doctor.Fail, "the file refers to environment variables that are not set")
	require.Contains(t, o.Detail, "NOPE")
	require.False(t, o.Sensitive)

	o = run(t, &Env{ConfigErr: load(write(good), env(config.EnvName("platform", "files", "writesPerMinutePerMember"), "3"))})["config.loads"]
	requireResult(t, o, doctor.Fail, "a setting was renamed")
	require.Equal(t, []string{"DROPSHELF_PLATFORM_FILES_WRITES_PER_MINUTE_PER_MEMBER is now DROPSHELF_PLATFORM_ASSETS_WRITES_PER_MINUTE_PER_MEMBER"}, o.Items)

	o = run(t, &Env{ConfigErr: load(write(good), env(config.EnvName("deploy", "maxFiles"), "mark-secret"))})["config.loads"]
	requireResult(t, o, doctor.Fail, "an environment variable holds a value its setting cannot take")
	require.True(t, o.Sensitive)
	require.Equal(t, "run with --full to see which", o.Fix)

	o = run(t, &Env{ConfigErr: load(write("server: [\n  password: mark-secret\n"), none)})["config.loads"]
	requireResult(t, o, doctor.Fail, "the file does not parse")
	require.True(t, o.Sensitive)
	require.Contains(t, o.Detail, "line")

	o = run(t, &Env{ConfigErr: load(filepath.Join(dir, "missing.yaml"), none)})["config.loads"]
	requireResult(t, o, doctor.Fail, "the file cannot be read")
	require.Equal(t, "check --config, or DROPSHELF_CONFIG", o.Fix)
	require.Contains(t, o.Detail, "missing.yaml")
}

func TestConfigStorageDriver(t *testing.T) {
	cfg := testConfig(t)
	requireResult(t, run(t, testEnv(t, cfg))["config.storage_driver"], doctor.OK, "storage.driver is fs")
	e := testEnv(t, cfg)
	e.LookupEnv = env("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	o := run(t, e)["config.storage_driver"]
	requireResult(t, o, doctor.Warn, "storage.driver is fs: on Kubernetes, files are lost with the pod")
	require.NotEmpty(t, o.Fix)
}

func TestConfigPublicBaseURL(t *testing.T) {
	cfg := testConfig(t)
	requireResult(t, run(t, testEnv(t, cfg))["config.public_base_url"], doctor.OK, "https")
	cfg.Server.PublicBaseURL = "http://drop.example.com"
	requireResult(t, run(t, testEnv(t, cfg))["config.public_base_url"], doctor.Note, "plain http: development mode")
}

func TestConfigAdmins(t *testing.T) {
	cfg := testConfig(t)
	requireResult(t, run(t, testEnv(t, cfg))["config.admins"], doctor.OK, "every request is the local admin")
	cfg.Auth.Provider = "oidc"
	o := run(t, testEnv(t, cfg))["config.admins"]
	requireResult(t, o, doctor.Warn, "no admin is named")
	require.Equal(t, "set auth.admins.emails, or auth.admins.claim", o.Fix)
	cfg.Auth.Admins.Claim.Name = "roles"
	o = run(t, testEnv(t, cfg))["config.admins"]
	requireResult(t, o, doctor.Warn, "auth.admins.claim names no value, so it makes nobody an admin")
	require.Equal(t, "set auth.admins.claim.values", o.Fix)
	cfg.Auth.Admins.Claim.Values = []string{"dropshelf-admin"}
	requireResult(t, run(t, testEnv(t, cfg))["config.admins"], doctor.OK, "admins come from a claim")
	cfg.Auth.Admins.Claim.Name, cfg.Auth.Admins.Claim.Values = "", nil
	cfg.Auth.Admins.Emails = []string{"a@mark.example", "b@mark.example"}
	requireResult(t, run(t, testEnv(t, cfg))["config.admins"], doctor.OK, "2 admins are named")
}

// --- Database and clock ---

func TestDatabaseReachable(t *testing.T) {
	e := testEnv(t, testConfig(t))
	requireResult(t, run(t, e)["database.reachable"], doctor.OK, "reachable")

	e = testEnv(t, testConfig(t))
	e.Store, e.StoreErr = nil, errors.New("postgres: ping: dial tcp db.example:5432: connection refused")
	out := run(t, e)
	requireResult(t, out["database.reachable"], doctor.Fail, "no answer")
	require.Contains(t, out["database.reachable"].Detail, "connection refused")
	require.Equal(t, "check database.url and that this host reaches the database; --full shows the error", out["database.reachable"].Fix)
	requireResult(t, out["database.schema"], doctor.Skip, "needs the database")
	requireResult(t, out["clock.database"], doctor.Skip, "needs the database")
	requireResult(t, out["storage.bucket"], doctor.OK, "bucket answers")

	e = testEnv(t, testConfig(t))
	e.Store.(*fakeStore).infoErr = errors.New("timeout")
	requireResult(t, run(t, e)["database.reachable"], doctor.Fail, "no answer")
}

func TestDatabaseSchema(t *testing.T) {
	for _, c := range []struct {
		applied, known int
		st             doctor.Status
		summary        string
	}{
		{1, 1, doctor.OK, "schema is current"},
		{0, 1, doctor.Fail, "no dropshelf tables"},
		{1, 2, doctor.Fail, "schema is behind this binary"},
		{2, 1, doctor.Note, "schema is newer than this binary"},
	} {
		e := testEnv(t, testConfig(t))
		e.ConfigPath = "/etc/dropshelf/mark-config.yaml"
		s := e.Store.(*fakeStore)
		s.applied, s.known = c.applied, c.known
		o := run(t, e)["database.schema"]
		requireResult(t, o, c.st, c.summary)
		if c.st == doctor.Fail {
			require.Equal(t, "dropshelf-server migrate", o.Fix)
			require.Contains(t, o.Detail, "--config /etc/dropshelf/mark-config.yaml")
		}
	}
}

func TestClock(t *testing.T) {
	for _, c := range []struct {
		skew    time.Duration
		st      doctor.Status
		summary string
	}{
		{0, doctor.OK, "within 1s of the database"},
		{5 * time.Second, doctor.OK, "within 5s of the database"},
		{-11 * time.Second, doctor.Warn, "11s from the database"},
		{61 * time.Second, doctor.Fail, "61s from the database"},
		{10*time.Second + 400*time.Millisecond, doctor.Warn, "10s from the database"},
		{60*time.Second + 400*time.Millisecond, doctor.Fail, "60s from the database"},
		{10 * time.Second, doctor.OK, "within 10s of the database"},
	} {
		e := testEnv(t, testConfig(t))
		now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
		e.Now = func() time.Time { return now }
		e.Store.(*fakeStore).info = store.ServerInfo{Version: "16.4", Now: now.Add(c.skew)}
		o := run(t, e)["clock.database"]
		requireResult(t, o, c.st, c.summary)
		if c.st != doctor.OK {
			require.Equal(t, "fix the clock on this host or on the database", o.Fix)
		}
	}
}

// --- Storage ---

func TestBucket(t *testing.T) {
	e := testEnv(t, testConfig(t))
	requireResult(t, run(t, e)["storage.bucket"], doctor.OK, "bucket answers")

	e.Blob = &faultyBlob{Store: e.Blob, healthErr: errors.New("403 on mark-bucket")}
	out := run(t, e)
	requireResult(t, out["storage.bucket"], doctor.Fail, "the bucket does not answer")
	requireResult(t, out["storage.probe"], doctor.Skip, "needs the bucket")

	e = testEnv(t, testConfig(t))
	e.Blob, e.BlobErr = nil, errors.New("fs: mkdir: not a directory")
	requireResult(t, run(t, e)["storage.bucket"], doctor.Fail, "the bucket does not answer")
}

func TestProbe(t *testing.T) {
	e := testEnv(t, testConfig(t))
	requireResult(t, run(t, e)["storage.probe"], doctor.OK, "wrote, read and deleted a probe object")
	require.Empty(t, keysUnder(t, e.Blob, probePrefix), "the probe is gone")

	e.Blob = &faultyBlob{Store: e.Blob, deleteErr: errors.New("denied")}
	o := run(t, e)["storage.probe"]
	requireResult(t, o, doctor.Fail, "could not delete: one object was left behind")
	require.Contains(t, o.Detail, probePrefix)
	require.Equal(t, "delete it by hand: its key starts with "+probePrefix, o.Fix)

	e = testEnv(t, testConfig(t))
	e.Probe = false
	requireResult(t, run(t, e)["storage.probe"], doctor.Skip, "skipped on a failed start: run dropshelf-server doctor")
	require.Empty(t, keysUnder(t, e.Blob, probePrefix))
}

// slowBlob is a bucket whose reads wait until their context ends.
type slowBlob struct{ blob.Store }

func (s *slowBlob) Get(ctx context.Context, key string, o blob.GetOptions) (*blob.Object, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// otherBlob is a bucket that reads back something else.
type otherBlob struct{ blob.Store }

func (o *otherBlob) Get(ctx context.Context, key string, opts blob.GetOptions) (*blob.Object, error) {
	return &blob.Object{Body: io.NopCloser(strings.NewReader("not the probe"))}, nil
}

// unwritableBlob is a bucket that refuses writes.
type unwritableBlob struct{ blob.Store }

func (u *unwritableBlob) Put(context.Context, string, io.Reader, int64, blob.PutOptions) error {
	return errors.New("AccessDenied")
}

func TestProbeFailures(t *testing.T) {
	e := testEnv(t, testConfig(t))
	base := e.Blob
	e.Blob = &unwritableBlob{base}
	o := run(t, e)["storage.probe"]
	requireResult(t, o, doctor.Fail, "could not write a probe object")
	require.Equal(t, "check the bucket's write permission for these credentials; --full shows the error", o.Fix)

	// A write that failed may still have landed; when its clean-up fails too, the report says so.
	e.Blob = &faultyBlob{Store: &unwritableBlob{base}, deleteErr: errors.New("denied")}
	o = run(t, e)["storage.probe"]
	requireResult(t, o, doctor.Fail, "could not write a probe object")
	require.Contains(t, o.Detail, "may have been left behind")
	require.Contains(t, o.Detail, probePrefix)

	e.Blob = &otherBlob{base}
	requireResult(t, run(t, e)["storage.probe"], doctor.Fail, "read back something else than the probe object it wrote")
	require.Empty(t, keysUnder(t, base, probePrefix))

	// Credentials that may only write fail the read and the delete: the report names both.
	e.Blob = &faultyBlob{Store: &unreadableBlob{base}, deleteErr: errors.New("denied")}
	o = run(t, e)["storage.probe"]
	requireResult(t, o, doctor.Fail, "could not read back a probe object")
	require.Equal(t, "check the bucket's read permission for these credentials, and delete the probe object left behind by hand: its key starts with "+probePrefix+"; --full shows the error", o.Fix)
	require.Contains(t, o.Detail, "NoSuchKey")
	require.Contains(t, o.Detail, "left behind")
	require.Contains(t, o.Detail, "denied")
}

// unreadableBlob is a bucket that refuses reads.
type unreadableBlob struct{ blob.Store }

func (u *unreadableBlob) Get(context.Context, string, blob.GetOptions) (*blob.Object, error) {
	return nil, errors.New("NoSuchKey")
}

func TestProbeCleansUpWithinItsTime(t *testing.T) {
	e := testEnv(t, testConfig(t))
	base := e.Blob
	e.Blob = &slowBlob{base}
	var probe doctor.Check[*Env]
	for _, c := range Checks() {
		if c.ID == "storage.probe" {
			probe = c
		}
	}
	probe.Needs = nil
	start := time.Now()
	out := doctor.Run(context.Background(), []doctor.Check[*Env]{probe}, e, doctor.Options{CheckTimeout: 600 * time.Millisecond})
	require.Less(t, time.Since(start), 600*time.Millisecond)
	requireResult(t, out[0], doctor.Fail, "could not read back a probe object")
	require.Empty(t, keysUnder(t, base, probePrefix), "the probe was deleted before the check's time ran out")
}

func keysUnder(t *testing.T, b blob.Store, prefix string) []string {
	t.Helper()
	var keys []string
	if f, ok := b.(*faultyBlob); ok {
		b = f.Store
	}
	if s, ok := b.(*slowBlob); ok {
		b = s.Store
	}
	require.NoError(t, b.List(context.Background(), prefix, func(i blob.Info) error { keys = append(keys, i.Key); return nil }))
	return keys
}

func TestOpenNeverMakesAMissingFSRoot(t *testing.T) {
	cfg := testConfig(t)
	cfg.Storage.FS.Root = filepath.Join(t.TempDir(), "unmounted")
	e := FromConfig(context.Background(), cfg, "", env())
	defer func() { _ = e.Close() }()
	_, err := os.Stat(cfg.Storage.FS.Root)
	require.ErrorIs(t, err, os.ErrNotExist, "the doctor made nothing")
	o := run(t, e)["storage.bucket"]
	requireResult(t, o, doctor.Fail, "storage.fs.root does not exist")
	require.Equal(t, "create it, or mount its volume there", o.Fix)
}

func TestOpenWithAnFSRootThatCannotBeMade(t *testing.T) {
	cfg := testConfig(t)
	file := filepath.Join(t.TempDir(), "a-file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	cfg.Storage.FS.Root = filepath.Join(file, "blobs")
	e := FromConfig(context.Background(), cfg, "", env())
	defer func() { _ = e.Close() }()
	require.Nil(t, e.Blob)
	require.Error(t, e.BlobErr)
	requireResult(t, run(t, e)["storage.bucket"], doctor.Fail, "the bucket does not answer")
}

func TestSpool(t *testing.T) {
	cfg := testConfig(t)
	if _, known := freeBytes(cfg.Server.SpoolDir); !known {
		requireResult(t, run(t, testEnv(t, cfg))["storage.spool"], doctor.OK, "spool directory writable")
		return
	}
	o := run(t, testEnv(t, cfg))["storage.spool"]
	require.Equal(t, doctor.OK, o.Status)
	require.Regexp(t, `^spool directory writable, \d+(\.\d)? (GiB|MiB) free$`, o.Summary)
	require.Empty(t, entries(t, cfg.Server.SpoolDir), "the check leaves nothing behind")

	cfg.Deploy.MaxZipBytes = config.Bytes(1 << 60)
	o = run(t, testEnv(t, cfg))["storage.spool"]
	require.Equal(t, doctor.Warn, o.Status)
	require.Regexp(t, `^spool directory has \d+(\.\d)? (GiB|MiB) free, under twice the largest upload$`, o.Summary)

	cfg = testConfig(t)
	require.NoError(t, os.Remove(cfg.Server.SpoolDir))
	requireResult(t, run(t, testEnv(t, cfg))["storage.spool"], doctor.Note, "spool directory does not exist yet: the server makes it at start")
	require.NoDirExists(t, cfg.Server.SpoolDir)

	if os.Geteuid() != 0 {
		cfg = testConfig(t)
		parent := filepath.Dir(cfg.Server.SpoolDir)
		cfg.Server.SpoolDir = filepath.Join(parent, "locked", "spool")
		require.NoError(t, os.Mkdir(filepath.Join(parent, "locked"), 0o500))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(parent, "locked"), 0o755) })
		requireResult(t, run(t, testEnv(t, cfg))["storage.spool"], doctor.Fail, "spool directory does not exist, and cannot be made")
	}

	if os.Geteuid() != 0 {
		cfg = testConfig(t)
		require.NoError(t, os.Chmod(cfg.Server.SpoolDir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(cfg.Server.SpoolDir, 0o755) })
		requireResult(t, run(t, testEnv(t, cfg))["storage.spool"], doctor.Fail, "spool directory is not writable")
	}
}

func TestCache(t *testing.T) {
	cfg := testConfig(t)
	requireResult(t, run(t, testEnv(t, cfg))["storage.cache"], doctor.OK, "cache directory writable")
	require.Empty(t, entries(t, cfg.Cache.Dir))
	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(cfg.Cache.Dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(cfg.Cache.Dir, 0o755) })
		requireResult(t, run(t, testEnv(t, cfg))["storage.cache"], doctor.Fail, "cache directory is not writable")
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// --- Sign-in ---

func discoveryServer(t *testing.T, issuer func(base string) string, status int) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, discoveryDoc(issuer(srv.URL)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func discoveryDoc(issuer string) string {
	return fmt.Sprintf(`{"issuer": %q, "authorization_endpoint": %q, "token_endpoint": %q, "jwks_uri": %q,
		"response_types_supported": ["code"], "subject_types_supported": ["public"], "id_token_signing_alg_values_supported": ["RS256"]}`,
		issuer, issuer+"/auth", issuer+"/token", issuer+"/keys")
}

func TestDiscoveryFailsWhatSignInWouldRefuse(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Provider = "oidc"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"issuer": %q, "token_endpoint": 123}`, srv.URL)
	}))
	t.Cleanup(srv.Close)
	cfg.Auth.OIDC.Issuer = srv.URL
	e := testEnv(t, cfg)
	e.HTTP = srv.Client()
	requireResult(t, run(t, e)["signin.discovery"], doctor.Fail, "discovery document does not load from <issuer>")
}

func TestDiscovery(t *testing.T) {
	cfg := testConfig(t)
	requireResult(t, run(t, testEnv(t, cfg))["signin.discovery"], doctor.Skip, "auth.provider is none")

	cfg.Auth.Provider = "oidc"
	srv := discoveryServer(t, func(base string) string { return base }, http.StatusOK)
	cfg.Auth.OIDC.Issuer = srv.URL
	e := testEnv(t, cfg)
	e.HTTP = srv.Client()
	requireResult(t, run(t, e)["signin.discovery"], doctor.OK, "discovery document loads from <issuer>")

	down := discoveryServer(t, func(base string) string { return base }, http.StatusInternalServerError)
	cfg.Auth.OIDC.Issuer = down.URL
	o := run(t, e)["signin.discovery"]
	requireResult(t, o, doctor.Fail, "discovery document does not load from <issuer>")
	require.Contains(t, o.Detail, down.URL)

	other := discoveryServer(t, func(string) string { return "https://someone-else.example" }, http.StatusOK)
	cfg.Auth.OIDC.Issuer = other.URL
	requireResult(t, run(t, e)["signin.discovery"], doctor.Fail, "the discovery document from <issuer> names another issuer")
}

func TestNoSignIn(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.PublicBaseURL = "http://drop.example.com"
	requireResult(t, run(t, testEnv(t, cfg))["signin.none"], doctor.Note, "no sign-in: every request is the local admin")
	cfg.Server.PublicBaseURL = "https://drop.example.com"
	o := run(t, testEnv(t, cfg))["signin.none"]
	requireResult(t, o, doctor.Warn, "no sign-in: every request is the local admin")
	require.Equal(t, "set auth.provider to oidc", o.Fix)
	cfg.Auth.Provider = "oidc"
	requireResult(t, run(t, testEnv(t, cfg))["signin.none"], doctor.Skip, "auth.provider is oidc")
}

// --- Connectors ---

const (
	secretA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	secretB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func sealed(t *testing.T, secret, plain string) []byte {
	t.Helper()
	s, err := connector.NewSealer([]string{secret})
	require.NoError(t, err)
	b, err := s.Seal([]byte(plain))
	require.NoError(t, err)
	return b
}

func TestConnectorsOff(t *testing.T) {
	out := run(t, testEnv(t, testConfig(t)))
	requireResult(t, out["connectors.sealed"], doctor.Skip, "connectors are off")
	requireResult(t, out["connectors.env"], doctor.Skip, "connectors are off")
}

func TestSealedCredentials(t *testing.T) {
	cfg := testConfig(t)
	cfg.Connectors.Enabled = true
	cfg.Connectors.Secrets = []string{secretA}
	e := testEnv(t, cfg)
	requireResult(t, run(t, e)["connectors.sealed"], doctor.OK, "no sealed credentials")

	conns := e.Store.(*fakeStore).conns
	conns.sources = []store.ConnectorSource{
		{ID: "S1", Name: "mark-warehouse", SecretSealed: sealed(t, secretA, "pw")},
		{ID: "S2", Name: "mark-crm", SecretSealed: sealed(t, secretB, "pw")},
		{ID: "S3", Name: "mark-env", SecretRef: "${DROPSHELF_CONNECTOR_X}"},
	}
	conns.conns = []store.Connection{{SourceID: "S1", UserID: "U1", SecretSealed: sealed(t, secretA, "tok")}}
	o := run(t, e)["connectors.sealed"]
	requireResult(t, o, doctor.Fail, "1 of 3 sealed credentials cannot be opened with the current secrets")
	require.Equal(t, "put the retired secret back in connectors.secrets and run\ndropshelf-server connectors reseal, or enter the credential again", o.Fix)
	require.Contains(t, o.Detail, "mark-crm")

	conns.sources = conns.sources[:1]
	requireResult(t, run(t, e)["connectors.sealed"], doctor.OK, "2 sealed credentials open")

	conns.conns = append(conns.conns, store.Connection{SourceID: "S1", UserID: "U2", SecretSealed: sealed(t, secretB, "tok")})
	o = run(t, e)["connectors.sealed"]
	requireResult(t, o, doctor.Fail, "1 of 3 sealed credentials cannot be opened with the current secrets")
	require.Contains(t, o.Detail, "a member's connection to mark-warehouse")

	cfg.Connectors.Secrets = []string{"short"}
	requireResult(t, run(t, e)["connectors.sealed"], doctor.Fail, "connectors.secrets cannot seal or open anything")
}

func TestEnvironmentCredentials(t *testing.T) {
	cfg := testConfig(t)
	cfg.Connectors.Enabled = true
	cfg.Connectors.Secrets = []string{secretA}
	e := testEnv(t, cfg)
	requireResult(t, run(t, e)["connectors.env"], doctor.OK, "no source names an environment variable")
	e.Store.(*fakeStore).conns.sources = []store.ConnectorSource{
		{ID: "S1", Name: "mark-one", SecretRef: "${DROPSHELF_CONNECTOR_ONE}"},
		{ID: "S2", Name: "mark-two", SecretRef: "${DROPSHELF_CONNECTOR_TWO}"},
	}
	e.LookupEnv = env("DROPSHELF_CONNECTOR_ONE", "pw")
	o := run(t, e)["connectors.env"]
	requireResult(t, o, doctor.Fail, "1 source names an environment variable that is not set")
	require.Contains(t, o.Detail, "mark-two")
	require.Contains(t, o.Detail, "DROPSHELF_CONNECTOR_TWO")
	require.NotContains(t, o.Detail, "pw")
	e.LookupEnv = env("DROPSHELF_CONNECTOR_ONE", "pw", "DROPSHELF_CONNECTOR_TWO", "pw")
	requireResult(t, run(t, e)["connectors.env"], doctor.OK, "2 environment credentials are set")
}

// --- Report and registration ---

func TestReportOnAHealthyEnv(t *testing.T) {
	r := Report(context.Background(), testEnv(t, testConfig(t)))
	var groups []string
	for _, g := range r.Groups {
		groups = append(groups, g.Name)
	}
	require.Equal(t, []string{"Config", "Database", "Storage", "Sign-in", "Connectors", "Clock"}, groups)
	require.Equal(t, "postgres 16", r.Groups[1].Label)
	require.Equal(t, "fs", r.Groups[2].Label)
	require.Equal(t, "none", r.Groups[3].Label)
	require.Equal(t, "off", r.Groups[4].Label)
	require.Equal(t, "dropshelf", r.Header.Name)
	require.Equal(t, 0, r.ExitCode())
	var b strings.Builder
	require.NoError(t, r.WriteText(&b, false))
	require.True(t, strings.HasSuffix(b.String(), "Not checked here (replicas, ingress limits, backups): https://dropshelf.ai/docs/self-host/install/production-checklist\n"))
}

func TestARegisteredCheckAppears(t *testing.T) {
	before := len(Checks())
	Register(doctor.Check[*Env]{ID: "extra.thing", Group: "Extra", Needs: []string{"config.loads"},
		Run: func(context.Context, *Env) doctor.Result { return doctor.Result{Status: doctor.Note, Summary: "extra"} }})
	t.Cleanup(func() { registry = registry[:before] })
	r := Report(context.Background(), testEnv(t, testConfig(t)))
	last := r.Groups[len(r.Groups)-1]
	require.Equal(t, "Extra", last.Name)
	require.Equal(t, "extra", last.Checks[0].Summary)
}

func TestBuiltInChecksRunInPrintOrder(t *testing.T) {
	var ids []string
	for _, c := range Checks() {
		ids = append(ids, c.ID)
	}
	require.Equal(t, []string{"config.loads", "config.storage_driver", "config.public_base_url", "config.admins",
		"database.reachable", "database.schema", "storage.bucket", "storage.probe", "storage.spool", "storage.cache",
		"signin.discovery", "signin.none", "connectors.sealed", "connectors.env", "clock.database"}, ids[:15])
}

func TestBucketFailureNamesItsFix(t *testing.T) {
	e := testEnv(t, testConfig(t))
	e.Blob = &faultyBlob{Store: e.Blob, healthErr: errors.New("no route")}
	o := run(t, e)["storage.bucket"]
	requireResult(t, o, doctor.Fail, "the bucket does not answer")
	require.Equal(t, "check the storage settings and that this host reaches the bucket; --full shows the error", o.Fix)
}

func TestUnwritableDirectoryNamesItsFix(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.Chmod(cfg.Server.SpoolDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(cfg.Server.SpoolDir, 0o755) })
	o := run(t, testEnv(t, cfg))["storage.spool"]
	requireResult(t, o, doctor.Fail, "spool directory is not writable")
	require.Equal(t, "give the server's user write access to it", o.Fix)
}

// Every credential an address can carry is a secret to take out of the detail, whatever the case
// of its parameter's name, and an address that does not parse is taken out whole.
func TestSecretValuesOfAddresses(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.OIDC.Issuer = "https://idp.example.com/?Access_Token=mark-q-one&client_secret=mark-q-two"
	cfg.Storage.S3.Endpoint = "https://user:mark-pw@s3.example.com/%zz"
	vals := secretValues(&Env{Cfg: cfg})
	require.Contains(t, vals, "mark-q-one")
	require.Contains(t, vals, "mark-q-two")
	require.Contains(t, vals, cfg.Storage.S3.Endpoint)
	require.True(t, CredentialParam("API_KEY"))
	require.False(t, CredentialParam("sslmode"))
}
