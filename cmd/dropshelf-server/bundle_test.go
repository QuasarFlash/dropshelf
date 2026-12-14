package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
)

// noMetrics points the metrics listener at a port nothing answers on, so what the bundle holds does
// not depend on what else runs on this machine: metrics.txt is left out, and 8 files are written.
func noMetrics(t *testing.T) {
	t.Setenv(config.EnvName("server", "metricsListen"), "127.0.0.1:1")
}

func runBundle(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(append([]string{"support-bundle"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

// bundleFiles reads a bundle back: each file's body by its name inside the folder.
func bundleFiles(t *testing.T, gz []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	require.NoError(t, err)
	tr := tar.NewReader(zr)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		require.NoError(t, err)
		b, err := io.ReadAll(tr)
		require.NoError(t, err)
		_, name, _ := strings.Cut(h.Name, "/")
		files[name] = string(b)
	}
}

func TestSupportBundleToStdout(t *testing.T) {
	noMetrics(t)
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, out, errs := runBundle("--config", cfg)
	require.Equal(t, 0, code, errs)
	files := bundleFiles(t, []byte(out))
	require.Contains(t, files, "MANIFEST.txt")
	require.Contains(t, files, "database.json")
	last := strings.TrimSpace(errs)
	last = last[strings.LastIndex(last, "\n")+1:]
	// The count is what the archive holds, however many files are registered.
	require.True(t, strings.HasPrefix(last, "Wrote "+strconv.Itoa(len(files))+" files, "), last)
	require.True(t, strings.HasSuffix(last, "Read MANIFEST.txt before you send it."), last)
}

func TestSupportBundleToAFile(t *testing.T) {
	noMetrics(t)
	cfg, dir := doctorConfig(t, lifecycletest.PostgresURL(t))
	target := filepath.Join(dir, "b.tar.gz")
	code, out, errs := runBundle("--config", cfg, "-o", target)
	require.Equal(t, 0, code, errs)
	require.Empty(t, out)
	st, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, bundleFiles(t, b), "MANIFEST.txt")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		require.False(t, strings.HasPrefix(e.Name(), ".b.tar.gz"), "no temporary file left: %s", e.Name())
	}
}

func TestSupportBundleRefusesATerminal(t *testing.T) {
	noMetrics(t)
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	t.Cleanup(func(prev func(io.Writer) bool) func() { return func() { isTerminal = prev } }(isTerminal))
	isTerminal = func(io.Writer) bool { return true }
	code, out, errs := runBundle("--config", cfg)
	require.Equal(t, 2, code)
	require.Empty(t, out)
	require.Contains(t, errs, "support-bundle writes an archive: redirect it to a file, or use -o PATH")
}

// failingFile is a bundle file that takes 100 bytes and then fails, as a full disk does.
type failingFile struct {
	*os.File
	n int
}

func (f *failingFile) Write(p []byte) (int, error) {
	if f.n+len(p) > 100 {
		return 0, errors.New("no space left on device")
	}
	f.n += len(p)
	return f.File.Write(p)
}

func TestSupportBundleLeavesNoPartialFile(t *testing.T) {
	noMetrics(t)
	cfg, dir := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, _, errs := runBundle("--config", cfg, "-o", filepath.Join(dir, "missing", "b.tar.gz"))
	require.Equal(t, 1, code)
	require.NotEmpty(t, errs)
	require.NoDirExists(t, filepath.Join(dir, "missing"))

	t.Cleanup(func(prev func(string, string) (bundleFile, error)) func() { return func() { createBundleFile = prev } }(createBundleFile))
	createBundleFile = func(d, pattern string) (bundleFile, error) {
		f, err := os.CreateTemp(d, pattern)
		if err != nil {
			return nil, err
		}
		return &failingFile{File: f}, nil
	}
	target := filepath.Join(dir, "b.tar.gz")
	code, _, errs = runBundle("--config", cfg, "-o", target)
	require.Equal(t, 1, code)
	require.Contains(t, errs, "no space left on device")
	require.NoFileExists(t, target)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		require.False(t, strings.HasPrefix(e.Name(), ".b.tar.gz"), "no temporary file left: %s", e.Name())
	}
}

func TestSupportBundleWorksWithNoDatabase(t *testing.T) {
	noMetrics(t)
	cfg, _ := doctorConfig(t, "postgres://dropshelf@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	code, out, errs := runBundle("--config", cfg)
	require.Equal(t, 0, code, errs)
	m := bundleFiles(t, []byte(out))["MANIFEST.txt"]
	require.Contains(t, m, "database.json could not be filled: ")
	require.Contains(t, m, "instance.json could not be filled: ")
}

func TestSupportBundleWritesOneEventLine(t *testing.T) {
	noMetrics(t)
	host, err := os.Hostname()
	require.NoError(t, err)
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, _, errs := runBundle("--config", cfg)
	require.Equal(t, 0, code)
	evs := events(t, errs)
	require.Len(t, evs, 1, errs)
	ev := evs[0]
	require.Equal(t, "instance.support_bundle", ev["event"])
	require.Equal(t, "operator", ev["actor_kind"])
	require.Equal(t, "cli", ev["source"])
	require.Equal(t, map[string]any{"host": host}, ev["details"], "no count and no name")
}

func TestSupportBundleProbe(t *testing.T) {
	noMetrics(t)
	cfg, dir := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, out, _ := runBundle("--config", cfg)
	require.Equal(t, 0, code)
	require.Contains(t, bundleFiles(t, []byte(out))["doctor.json"], `"summary": "skipped: add --probe to write one"`)
	require.Empty(t, objects(t, filepath.Join(dir, "blobs")))

	code, out, _ = runBundle("--config", cfg, "--probe")
	require.Equal(t, 0, code)
	require.Contains(t, bundleFiles(t, []byte(out))["doctor.json"], "wrote, read and deleted a probe object")
	require.Empty(t, objects(t, filepath.Join(dir, "blobs")))
}

func TestSupportBundleUsage(t *testing.T) {
	code, _, _ := runBundle("extra")
	require.Equal(t, 2, code)
	code, _, _ = runBundle("--nope")
	require.Equal(t, 2, code)
}

func TestSupportBundleEventSurvivesAQuietLog(t *testing.T) {
	noMetrics(t)
	t.Setenv(config.EnvName("log", "level"), "error")
	cfg, _ := doctorConfig(t, lifecycletest.PostgresURL(t))
	code, _, errs := runBundle("--config", cfg)
	require.Equal(t, 0, code)
	require.Len(t, events(t, errs), 1, errs)
}

func TestSupportBundleUsageNamesItsOwnFlags(t *testing.T) {
	var out, errb bytes.Buffer
	run([]string{"users"}, &out, &errb)
	require.Contains(t, errb.String(), "dropshelf-server support-bundle [--config path] [-o PATH] [--probe]")
	require.NotContains(t, errb.String(), "every verb takes --config path and --json\n       dropshelf-server support-bundle")
}
