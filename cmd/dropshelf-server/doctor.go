package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/doctor"
	"github.com/dropshelf/dropshelf/internal/servercheck"
)

// isTerminal says whether w is a terminal. A variable, so that a test can be one.
var isTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// doctorCommand checks the instance from inside: configuration, database, bucket, identity provider
// and local directories. It opens what it can rather than stopping at the first thing that does not
// open, which is why it has its own start-up and not the toolbox's.
func doctorCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", os.Getenv("DROPSHELF_CONFIG"), "path to config.yaml")
	asJSON := fs.Bool("json", false, "print the report as one JSON object")
	full := fs.Bool("full", false, "show each check's detail: hostnames, paths and the errors as given")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "doctor takes no arguments, got %q\n", fs.Arg(0))
		return 2
	}
	ctx := context.Background()
	e := servercheck.Open(ctx, *path, os.LookupEnv)
	defer func() { _ = e.Close() }()
	e.Probe = true
	r := servercheck.Report(ctx, e)
	if err := write(r, stdout, *asJSON, *full); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return r.ExitCode()
}

// write prints r. Detail that may quote a secret is shown only in text, with full, on a terminal:
// what goes to a pipe or a file gets passed on.
func write(r doctor.Report, w io.Writer, asJSON, full bool) error {
	if asJSON {
		return r.WriteJSON(w, full)
	}
	if !isTerminal(w) {
		r = r.WithoutSensitive()
	}
	return r.WriteText(w, full)
}

// failedStartReport prints the doctor's report after the error a start failed with. It writes
// nothing to the bucket, since a server restarting in a loop would write on every restart, and it
// prints the public form, since logs get pasted into issues.
func failedStartReport(ctx context.Context, cfg *config.Config, path string, stderr io.Writer) {
	e := servercheck.FromConfig(ctx, cfg, path, os.LookupEnv)
	defer func() { _ = e.Close() }()
	e.Probe = false
	_, _ = fmt.Fprintln(stderr, "\nDoctor report:")
	_ = servercheck.Report(ctx, e).WriteText(stderr, false)
}
