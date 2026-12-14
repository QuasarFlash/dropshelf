package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	blobfs "github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/servercheck"
)

// doctorConfig writes a configuration on dbURL whose bucket root exists, as an installed one does.
func doctorConfig(t *testing.T, dbURL string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0o755))
	return writeToolboxConfig(t, dir, dbURL), dir
}

func runDoctor(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(append([]string{"doctor"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestDoctorOnAHealthyInstance(t *testing.T) {
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, out, errs := runDoctor(t, "--config", cfg)
	require.Equal(t, 0, code, out+errs)
	require.True(t, strings.HasPrefix(out, "dropshelf "), out)
	last := -1
	for _, g := range []string{"\nConfig\n", "\nDatabase (postgres ", "\nStorage (fs)\n", "\nSign-in (none)\n", "\nConnectors (off)\n", "\nClock\n"} {
		i := strings.Index(out, g)
		require.Greater(t, i, last, "group %q in order:\n%s", g, out)
		last = i
	}
	require.True(t, strings.HasSuffix(out, "production-checklist\n"), out)
}

func TestDoctorKeepsGoingWithNoDatabase(t *testing.T) {
	cfg, _ := doctorConfig(t, "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	code, out, _ := runDoctor(t, "--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "Database\n  FAIL  no answer\n")
	require.Contains(t, out, "  ok    bucket answers\n")
	needDB := 0
	for _, c := range servercheck.Checks() {
		if slices.Contains(c.Needs, "database.reachable") {
			needDB++
		}
	}
	require.Positive(t, needDB)
	require.Equal(t, needDB, strings.Count(out, "  skip  needs the database\n"), out)
}

func TestDoctorOnAConfigurationThatDoesNotLoad(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("server: { baseDomain: drop.localhost, publicBaseURL: \"ftp://x\" }\n"), 0o600))
	code, out, _ := runDoctor(t, "--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "Config\n  FAIL  ")
	require.Contains(t, out, "          server.publicBaseURL\n")
	require.Contains(t, out, "  skip  needs a configuration that loads\n")
	require.NotContains(t, out, "ftp://x")
}

func TestDoctorJSON(t *testing.T) {
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	for _, full := range []bool{false, true} {
		args := []string{"--config", cfg, "--json"}
		if full {
			args = append(args, "--full")
		}
		code, out, _ := runDoctor(t, args...)
		require.Equal(t, 0, code)
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &m), out)
		require.Contains(t, m, "failures")
		require.Equal(t, full, strings.Contains(out, `"detail"`), "detail only with --full")
	}
}

func TestDoctorFullHidesSensitiveDetailOffATerminal(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("server: { timeouts: { idle: mark-secret } }\n"), 0o600))
	_, out, _ := runDoctor(t, "--config", cfg, "--full")
	require.Contains(t, out, "the file does not parse")
	require.NotContains(t, out, "mark-secret", "a pipe or a file is not this terminal")

	t.Cleanup(func(prev func(io.Writer) bool) func() { return func() { isTerminal = prev } }(isTerminal))
	isTerminal = func(io.Writer) bool { return true }
	_, out, _ = runDoctor(t, "--config", cfg, "--full")
	require.Contains(t, out, "mark-secret")
}

func TestDoctorDeletesItsProbe(t *testing.T) {
	cfg, dir := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, out, _ := runDoctor(t, "--config", cfg)
	require.Equal(t, 0, code)
	require.Contains(t, out, "wrote, read and deleted a probe object")
	require.Empty(t, objects(t, filepath.Join(dir, "blobs")))
}

func objects(t *testing.T, root string) []string {
	t.Helper()
	b, err := blobfs.New(root)
	require.NoError(t, err)
	var keys []string
	require.NoError(t, b.List(context.Background(), "", func(i blob.Info) error { keys = append(keys, i.Key); return nil }))
	return keys
}

func TestDoctorRefusesAnUnknownFlag(t *testing.T) {
	code, _, _ := runDoctor(t, "--nope")
	require.Equal(t, 2, code)
	code, _, _ = runDoctor(t, "extra")
	require.Equal(t, 2, code)
}

func TestDoctorNeverMigrates(t *testing.T) {
	url := lifecycletest.PostgresBare(t)
	cfg, _ := doctorConfig(t, url)
	code, out, _ := runDoctor(t, "--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "no dropshelf tables")
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	applied, _, err := st.SchemaVersion(context.Background())
	require.NoError(t, err)
	require.Zero(t, applied)
}

func TestAFailedStartPrintsTheReport(t *testing.T) {
	cfg, dir := doctorConfig(t, "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	var out, errb bytes.Buffer
	require.Equal(t, 1, run([]string{"serve", "--config", cfg}, &out, &errb))
	require.Equal(t, 1, strings.Count(errb.String(), "Doctor report:"))
	s := errb.String()
	report := strings.Index(s, "\nDoctor report:\n")
	require.Positive(t, report, s)
	require.Contains(t, s[:report], "postgres", "the server's own error comes first")
	require.Contains(t, s[report:], "  skip  skipped on a failed start: run dropshelf-server doctor\n")
	require.Contains(t, s[report:], "Database\n  FAIL  no answer\n")
	require.Empty(t, objects(t, filepath.Join(dir, "blobs")))
}

// lockedBuffer is a buffer that a server goroutine writes while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestAStartThatSucceedsPrintsNoReport(t *testing.T) {
	path, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	cfg, err := config.Load(path, os.LookupEnv)
	require.NoError(t, err)
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.MetricsListen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	var errb lockedBuffer
	done := make(chan int)
	go func() { done <- serveCommand(ctx, cfg, path, obs.NewLogger("info", "json", &errb), &errb) }()
	require.Eventually(t, func() bool { return strings.Contains(errb.String(), "effective configuration") }, 20*time.Second, 50*time.Millisecond)
	cancel()
	require.Equal(t, 0, <-done, errb.String())
	require.NotContains(t, errb.String(), "Doctor report:")
}

func TestAStartThatIsStoppedPrintsNoReport(t *testing.T) {
	path, _ := doctorConfig(t, "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	cfg, err := config.Load(path, os.LookupEnv)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errb bytes.Buffer
	require.Equal(t, 1, serveCommand(ctx, cfg, path, obs.NewLogger("info", "json", &errb), &errb))
	require.NotContains(t, errb.String(), "Doctor report:", "a stop asks for an exit, not more work")
}
