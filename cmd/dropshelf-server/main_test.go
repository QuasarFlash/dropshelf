package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/lifecycletest"
)

func TestRunVersion(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"version"}, &out, &errb)
	require.Equal(t, 0, code)
	require.Contains(t, out.String(), "dropshelf dev")
}

func TestRunUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"bogus"}, &out, &errb)
	require.Equal(t, 2, code)
	require.Contains(t, errb.String(), "unknown command")
}

func TestRunNoArguments(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run(nil, &out, &errb))
	require.Contains(t, errb.String(), "usage: dropshelf-server")
}

func TestRunMigrateAndServeFlags(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"serve", "--config"}, &out, &errb), "missing flag value is a usage error")
	dir := t.TempDir()
	cfg := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("server:\n  baseDomain: drop.localhost\n  publicBaseURL: http://drop.localhost:8080\ndatabase: { driver: postgres, url: \""+lifecycletest.PostgresURL(t)+"\" }\nstorage: { driver: fs, fs: { root: "+filepath.Join(dir, "b")+" } }\nauth: { provider: none }\n"), 0o600))
	require.Equal(t, 0, run([]string{"migrate", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "migrations applied")
}

func TestRunOpenAPI(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"openapi"}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "openapi: 3.1.0")
	require.Contains(t, out.String(), "/api/v1/drops/{slug}/deploys")
}

// failingWriter is a stdout that cannot be written: a full disk, or a closed pipe.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// make openapi redirects stdout into api/openapi.yaml. A write that fails halfway leaves a truncated
// document, so it has to be a nonzero exit and a message, not a silent success.
func TestRunOpenAPIReportsAFailedWrite(t *testing.T) {
	var errb bytes.Buffer
	require.Equal(t, 1, run([]string{"openapi"}, failingWriter{}, &errb))
	require.Contains(t, errb.String(), "no space left on device")
}

func TestRunMigrateReportsAConfigError(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 1, run([]string{"migrate", "--config", filepath.Join(t.TempDir(), "missing.yaml")}, &out, &errb))
	require.Contains(t, errb.String(), "config:")
}

// TestMemoryLimitFields pins the startup memory-limit line. obs.ApplyMemoryLimit leaves an operator's
// GOMEMLIMIT to the runtime, which has already applied it, and reports no byte count of its own for
// that source, so the line has to read the limit back rather than log the zero it was handed:
// "memory limit source=env bytes=0" is neither the limit nor nothing.
func TestMemoryLimitFields(t *testing.T) {
	// A source this process applied already carries its own byte count, so reading the runtime back
	// for one would be a second answer to a question that is already answered.
	unread := func() int64 {
		t.Error("the runtime limit was read for a source that reported its own byte count")
		return 0
	}

	fields, ok := memoryLimitFields(0, "none", unread)
	require.False(t, ok, "no limit found means no line at all")
	require.Nil(t, fields)

	fields, ok = memoryLimitFields(429496729, "cgroup-v2", unread)
	require.True(t, ok)
	require.Equal(t, []any{"source", "cgroup-v2", "bytes", int64(429496729)}, fields)

	fields, ok = memoryLimitFields(0, "env", func() int64 { return 268435456 })
	require.True(t, ok, "an operator's own limit is still worth one line")
	require.Equal(t, []any{"source", "env", "bytes", int64(268435456)}, fields,
		"the limit in force, not the zero ApplyMemoryLimit returns for this source")
}

// And the reader handed to it in serve returns what the runtime is actually holding, which is what
// makes the line above the operator's value rather than a plausible number.
func TestRuntimeMemoryLimitReadsTheLiveLimit(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	debug.SetMemoryLimit(300 << 20)
	require.Equal(t, int64(300<<20), runtimeMemoryLimit())
}

func TestBackupIsNoLongerACommand(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"backup", "x"}, &out, &errb))
	require.Contains(t, errb.String(), `unknown command "backup"`)
	errb.Reset()
	require.Equal(t, 2, run(nil, &out, &errb))
	require.Contains(t, errb.String(), "usage: dropshelf-server <serve|migrate|doctor|support-bundle|openapi|version|demo|list|get|versions|publish|retention|visibility|transfer|rm|verify-storage|users|tokens|connectors>")
	require.NotContains(t, errb.String(), "backup")
}
