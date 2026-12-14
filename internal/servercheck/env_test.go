package servercheck

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/lifecycletest"
)

func writeConfig(t *testing.T, dbURL string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(`
server: { baseDomain: drop.localhost, publicBaseURL: http://drop.localhost:8080, spoolDir: `+dir+`/spool }
database: { driver: postgres, url: "`+dbURL+`" }
storage: { driver: fs, fs: { root: `+dir+`/blobs } }
cache: { dir: `+dir+`/cache }
auth: { provider: none }
`), 0o600))
	return p
}

func TestOpenAFileThatIsNotThere(t *testing.T) {
	e := Open(context.Background(), filepath.Join(t.TempDir(), "nope.yaml"), env())
	require.Error(t, e.ConfigErr)
	require.Nil(t, e.Cfg)
	require.Nil(t, e.Store)
	require.Nil(t, e.Blob)
	require.NoError(t, e.Close())
}

func TestOpenWithNoDatabase(t *testing.T) {
	e := Open(context.Background(), writeConfig(t, "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2"), env())
	defer func() { require.NoError(t, e.Close()) }()
	require.NoError(t, e.ConfigErr)
	require.NotNil(t, e.Cfg)
	require.Nil(t, e.Store)
	require.Error(t, e.StoreErr)
	require.NotNil(t, e.Blob)
}

func TestOpenAHealthyInstance(t *testing.T) {
	e := Open(context.Background(), writeConfig(t, lifecycletest.PostgresURL(t)), env())
	require.NoError(t, e.ConfigErr)
	require.NoError(t, e.StoreErr)
	require.NoError(t, e.BlobErr)
	r := Report(context.Background(), e)
	require.Equal(t, 0, r.ExitCode(), "%+v", r.Groups)
	require.NoError(t, e.Close())
}

func TestOpenNeverMigrates(t *testing.T) {
	e := Open(context.Background(), writeConfig(t, lifecycletest.PostgresBare(t)), env())
	defer func() { require.NoError(t, e.Close()) }()
	out := run(t, e)
	requireResult(t, out["database.schema"], "fail", "no dropshelf tables")
	applied, _, err := e.Store.SchemaVersion(context.Background())
	require.NoError(t, err)
	require.Zero(t, applied)
}
