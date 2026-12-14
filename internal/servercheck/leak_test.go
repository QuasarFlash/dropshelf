package servercheck

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/doctor"
	"github.com/dropshelf/dropshelf/internal/store"
)

const markSecret = "mark-secret-mark-secret-mark-secret"

// markedConfig is a configuration whose every private value carries "mark".
func markedConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "mark-path")
	c := config.Default()
	c.Server.BaseDomain = "mark-domain.test"
	c.Server.PublicBaseURL = "https://mark-domain.test"
	c.Server.SpoolDir = filepath.Join(dir, "spool")
	c.Cache.Dir = filepath.Join(dir, "cache")
	c.Database.URL = "postgres://dropshelf:" + markSecret + "@mark-db:5432/dropshelf"
	c.Storage.Driver = "fs"
	c.Storage.FS.Root = filepath.Join(dir, "blobs")
	c.Auth.Provider = "oidc"
	c.Auth.OIDC.Issuer = "https://mark-issuer.test"
	c.Auth.OIDC.ClientSecret = markSecret
	c.Auth.Session.Secrets = []string{markSecret}
	c.Auth.Admins.Emails = []string{"a@mark-mail.test"}
	c.Connectors.Enabled = true
	c.Connectors.Secrets = []string{markSecret}
	require.NoError(t, os.MkdirAll(c.Server.SpoolDir, 0o755))
	require.NoError(t, os.MkdirAll(c.Cache.Dir, 0o755))
	return c
}

// discoveryTransport answers every host's discovery document, naming that host as the issuer.
type discoveryTransport struct{}

func (discoveryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	issuer := "https://" + r.URL.Host
	if u := r.URL.User; u != nil {
		issuer = "https://" + u.String() + "@" + r.URL.Host
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(discoveryDoc(issuer))), Request: r}, nil
}

type failingTransport struct{}

func (failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: lookup " + r.URL.Host + ": no such host")
}

func TestShortSecretsAreRedacted(t *testing.T) {
	e := testEnv(t, testConfig(t))
	e.Cfg.Auth.OIDC.Issuer = "https://user:ab@issuer.example.com"
	out := []doctor.Outcome{{Result: doctor.Result{Detail: "Get https://user:ab@issuer.example.com/x: refused"}}}
	redactOutcomes(out, secretValues(e))
	require.Equal(t, "Get https://user:[redacted]@issuer.example.com/x: refused", out[0].Detail)
}

func TestReportStaysInsideItsTimeFromOpen(t *testing.T) {
	e := testEnv(t, testConfig(t))
	e.opened = time.Now().Add(-time.Minute)
	o := Report(context.Background(), e)
	require.Equal(t, len(Checks()), o.Failures, "every check is past the run's 30s")
}

func TestRedactionLeavesPublicTextAlone(t *testing.T) {
	e := testEnv(t, testConfig(t))
	e.Cfg.Database.URL = "postgres://dropshelf:dropshelf@db/dropshelf"
	e.Store.(*fakeStore).applied = 0
	o := Report(context.Background(), e)
	var b bytes.Buffer
	require.NoError(t, o.WriteText(&b, true))
	require.Contains(t, b.String(), "  FAIL  no dropshelf tables\n        fix: dropshelf-server migrate\n")
}

func TestNoMarkLeaksIntoPublicOutput(t *testing.T) {
	dir := t.TempDir()
	badFile := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badFile, []byte("server: [\n  password: "+markSecret+"\n"), 0o600))
	_, parseErr := config.Load(badFile, env())
	require.Error(t, parseErr)

	scenarios := map[string]func(*Env){
		"all good":       func(e *Env) { e.HTTP = &http.Client{Transport: discoveryTransport{}} },
		"discovery down": func(*Env) {},
		"database password in the query": func(e *Env) {
			c := markedConfig(t)
			c.Database.URL = "postgres://mark-db/drop?password=" + markSecret + "&sslmode=mark-invalid"
			opened := FromConfig(context.Background(), c, "", env())
			require.Error(t, opened.StoreErr)
			e.Cfg, e.Store, e.StoreErr = c, nil, opened.StoreErr
		},
		"azure signature in the endpoint": func(e *Env) {
			c := markedConfig(t)
			c.Storage.Driver = "azure"
			c.Storage.Azure.Container = "mark-container"
			c.Storage.Azure.ConnectionString = "BlobEndpoint=https://mark-account.example/%zz;SharedAccessSignature=sv=2024&sig=" + markSecret
			opened := FromConfig(context.Background(), c, "", env())
			e.Cfg, e.Blob, e.BlobErr = c, opened.Blob, opened.BlobErr
			if e.Blob == nil {
				require.Error(t, e.BlobErr)
			}
		},
		"issuer with a password": func(e *Env) {
			e.Cfg.Auth.OIDC.Issuer = "https://user:" + markSecret + "@mark-issuer.test"
		},
		"redirect URI with a password": func(e *Env) {
			c := markedConfig(t)
			c.Auth.OAuth.Enabled = true
			c.Auth.OAuth.Clients = []config.OAuthClient{{ID: "https://mark-client.test/id", Name: "x",
				RedirectURIs: []string{"relative://user:" + markSecret + "@%zz"}}}
			e.Cfg, e.ConfigErr = nil, config.Validate(c)
			require.Error(t, e.ConfigErr)
			require.Contains(t, e.ConfigErr.Error(), markSecret, "the fixture must reach the message")
		},
		"secret in the environment": func(e *Env) {
			e.LookupEnv = env("DROPSHELF_CONNECTOR_MARK", markSecret)
			e.Environ = func() []string { return []string{"DROPSHELF_CONNECTOR_MARK=" + markSecret} }
			e.Store.(*fakeStore).conns.sources = []store.ConnectorSource{
				{ID: "S1", Name: "mark-source", SecretRef: "${DROPSHELF_CONNECTOR_MARK}"}}
			e.Blob = &faultyBlob{Store: e.Blob, healthErr: errors.New("denied with token " + markSecret)}
		},
		"three bad settings": func(e *Env) {
			c := markedConfig(t)
			c.Server.PublicBaseURL = "ftp://mark-domain.test/x"
			c.Server.TrustedProxies = []string{"mark-proxy"}
			c.Storage.FS.Root = ""
			e.Cfg, e.ConfigErr = nil, config.Validate(c)
			require.Error(t, e.ConfigErr)
		},
		"does not parse": func(e *Env) { e.Cfg, e.ConfigErr = nil, parseErr },
		"database down": func(e *Env) {
			e.Store, e.StoreErr = nil, errors.New("postgres: ping: dial tcp mark-db:5432 for user dropshelf: refused")
		},
		"schema missing": func(e *Env) { e.Store.(*fakeStore).applied = 0 },
		"bucket missing": func(e *Env) { e.Blob, e.BlobErr = nil, errors.New("s3: NoSuchBucket: mark-bucket") },
		"one credential does not open": func(e *Env) {
			e.Store.(*fakeStore).conns.sources = []store.ConnectorSource{
				{ID: "S1", Name: "mark-source", SecretSealed: sealed(t, secretB, "pw")}}
		},
		"environment credential unset": func(e *Env) {
			e.Store.(*fakeStore).conns.sources = []store.ConnectorSource{
				{ID: "S1", Name: "mark-source", SecretRef: "${DROPSHELF_CONNECTOR_MARK}"}}
		},
	}
	for name, arrange := range scenarios {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t, markedConfig(t))
			e.ConfigPath = filepath.Join(dir, "mark-config.yaml")
			e.HTTP = &http.Client{Transport: failingTransport{}}
			arrange(e)
			r := Report(context.Background(), e)
			var text, js, jsFull, full bytes.Buffer
			require.NoError(t, r.WriteText(&text, false))
			require.NoError(t, r.WriteJSON(&js, false))
			require.NoError(t, r.WriteJSON(&jsFull, true))
			require.NoError(t, r.WriteText(&full, true))
			for what, out := range map[string]string{"text": text.String(), "json": js.String()} {
				require.NotContains(t, strings.ToLower(out), "mark", "%s output of %q", what, name)
			}
			require.NotContains(t, jsFull.String(), "mark-secret", "full JSON of %q", name)
			if name != "does not parse" && name != "redirect URI with a password" {
				require.NotContains(t, full.String(), "mark-secret", "full text of %q", name)
			}
			if name == "all good" {
				require.Equal(t, 0, r.Failures, "%s", text.String())
			}
			if name == "discovery down" {
				require.Contains(t, full.String(), "mark-issuer.test", "full output names the issuer")
			}
		})
	}
}
