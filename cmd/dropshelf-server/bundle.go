package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/servercheck"
	"github.com/dropshelf/dropshelf/internal/supportbundle"
)

// bundleFile is the file a bundle is written into before it takes its name.
type bundleFile interface {
	io.Writer
	Name() string
	Chmod(os.FileMode) error
	Close() error
}

// createBundleFile makes that file. A variable, so that a test can hand it one that fails.
var createBundleFile = func(dir, pattern string) (bundleFile, error) { return os.CreateTemp(dir, pattern) }

// supportBundleCommand writes the support bundle. Like the doctor it opens what it can of the
// instance and leaves out what it cannot fill, because it is most wanted when something is broken.
func supportBundleCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("support-bundle", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", os.Getenv("DROPSHELF_CONFIG"), "path to config.yaml")
	out := fs.String("o", "", "write the archive to this file instead of standard output")
	probe := fs.Bool("probe", false, "let the doctor write and delete its probe object in the bucket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "support-bundle takes no arguments, got %q\n", fs.Arg(0))
		return 2
	}
	if *out == "" && isTerminal(stdout) {
		_, _ = fmt.Fprintln(stderr, "support-bundle writes an archive: redirect it to a file, or use -o PATH")
		return 2
	}
	ctx := context.Background()
	e := servercheck.Open(ctx, *path, os.LookupEnv)
	defer func() { _ = e.Close() }()
	e.Probe, e.NoProbe = *probe, "skipped: add --probe to write one"

	var s supportbundle.Summary
	var err error
	if *out == "" {
		s, err = supportbundle.Write(ctx, stdout, e, time.Now())
	} else {
		s, err = writeBundleFile(ctx, *out, e)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	bundleEvent(e, stderr)
	_, _ = fmt.Fprintf(stderr, "Wrote %d files, %s. Read MANIFEST.txt before you send it.\n", s.Files, byteSize(s.Bytes))
	return 0
}

// writeBundleFile writes the bundle beside target under a temporary name, readable by its owner
// only, and gives it target's name once it is whole: a bundle that fails halfway leaves nothing.
func writeBundleFile(ctx context.Context, target string, e *servercheck.Env) (supportbundle.Summary, error) {
	f, err := createBundleFile(filepath.Dir(target), "."+filepath.Base(target)+"-*")
	if err != nil {
		return supportbundle.Summary{}, err
	}
	done := false
	defer func() {
		if !done {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return supportbundle.Summary{}, err
	}
	s, err := supportbundle.Write(ctx, f, e, time.Now())
	if err != nil {
		return s, err
	}
	if err := f.Close(); err != nil {
		return s, err
	}
	if err := os.Rename(f.Name(), target); err != nil {
		_ = os.Remove(f.Name())
		done = true
		return s, err
	}
	done = true
	return s, nil
}

// bundleEvent records that a bundle was made, where the toolbox records an operator's writes: the
// terminal and the container log. It names no count and no file.
func bundleEvent(e *servercheck.Env, stderr io.Writer) {
	events := stderr
	if cl := openContainerLog(stderr); cl != nil {
		defer func() { _ = cl.Close() }()
		events = teeWriter{primary: stderr, second: cl}
	}
	// The event is written whatever log.level says: it is the record that a bundle was made.
	format := "json"
	if e.Cfg != nil {
		format = e.Cfg.Log.Format
	}
	host, _ := os.Hostname()
	obs.LogEvent(obs.NewLogger("info", format, events), obs.Event{Name: "instance.support_bundle", ActorKind: obs.ActorOperator,
		Source: obs.SourceCLI, TargetKind: "instance", Details: map[string]any{"host": host}})
}

// byteSize is bytes as people read them: "812 B", "41 KiB".
func byteSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%d KiB", (n+512)/1024)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
}
