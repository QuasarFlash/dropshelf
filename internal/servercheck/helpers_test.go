package servercheck

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	blobfs "github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/doctor"
	"github.com/dropshelf/dropshelf/internal/store"
)

// fakeStore answers the reads the checks make. A test sets what it needs; the rest of store.Store
// is nil and panics if called, which the engine turns into a failed check the test would see.
type fakeStore struct {
	store.Store
	pingErr   error
	info      store.ServerInfo
	infoErr   error
	applied   int
	known     int
	schemaErr error
	conns     *fakeConnectors
}

func (f *fakeStore) Ping(context.Context) error { return f.pingErr }
func (f *fakeStore) ServerInfo(context.Context) (store.ServerInfo, error) {
	if f.info.Now.IsZero() && f.infoErr == nil {
		return store.ServerInfo{Version: "16.4", Now: time.Now()}, nil
	}
	return f.info, f.infoErr
}
func (f *fakeStore) SchemaVersion(context.Context) (int, int, error) {
	return f.applied, f.known, f.schemaErr
}
func (f *fakeStore) Connectors() store.ConnectorRepo { return f.conns }
func (f *fakeStore) Close() error                    { return nil }

func healthyStore() *fakeStore { return &fakeStore{applied: 1, known: 1, conns: &fakeConnectors{}} }

type fakeConnectors struct {
	store.ConnectorRepo
	sources []store.ConnectorSource
	conns   []store.Connection
}

func (f *fakeConnectors) ListSources(context.Context) ([]store.ConnectorSource, error) {
	return f.sources, nil
}
func (f *fakeConnectors) AllConnections(context.Context) ([]store.Connection, error) {
	return f.conns, nil
}

// faultyBlob is a bucket whose deletes or health can be made to fail.
type faultyBlob struct {
	blob.Store
	deleteErr, healthErr error
}

func (f *faultyBlob) Health(ctx context.Context) error {
	if f.healthErr != nil {
		return f.healthErr
	}
	return f.Store.Health(ctx)
}

func (f *faultyBlob) Delete(ctx context.Context, keys []string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.Store.Delete(ctx, keys)
}

// testConfig is a configuration that loads, with its folders under a temporary directory.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	c := config.Default()
	c.Server.BaseDomain = "drop.example.com"
	c.Server.PublicBaseURL = "https://drop.example.com"
	c.Server.SpoolDir = filepath.Join(dir, "spool")
	c.Cache.Dir = filepath.Join(dir, "cache")
	c.Database.URL = "postgres://dropshelf@db.example/dropshelf"
	c.Storage.Driver = "fs"
	c.Storage.FS.Root = filepath.Join(dir, "blobs")
	c.Auth.Provider = "none"
	require.NoError(t, os.MkdirAll(c.Server.SpoolDir, 0o755))
	require.NoError(t, os.MkdirAll(c.Cache.Dir, 0o755))
	return c
}

// testEnv is an Env over cfg with a healthy fake database and a real fs bucket.
func testEnv(t *testing.T, cfg *config.Config) *Env {
	t.Helper()
	bl, err := blobfs.New(cfg.Storage.FS.Root)
	require.NoError(t, err)
	return &Env{
		Cfg:       cfg,
		Store:     healthyStore(),
		Blob:      bl,
		LookupEnv: func(string) (string, bool) { return "", false },
		Environ:   func() []string { return nil },
		Now:       time.Now,
		Probe:     true,
	}
}

// run runs every registered check against e and answers each outcome by id.
func run(t *testing.T, e *Env) map[string]doctor.Outcome {
	t.Helper()
	out := map[string]doctor.Outcome{}
	for _, o := range doctor.Run(context.Background(), Checks(), e, doctor.Options{}) {
		out[o.ID] = o
	}
	return out
}

func env(kv ...string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i] == k {
				return kv[i+1], true
			}
		}
		return "", false
	}
}
