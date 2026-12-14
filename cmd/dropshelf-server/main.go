// Command dropshelf-server is the dropshelf server and tooling binary.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/dropshelf/dropshelf/internal/api"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches the subcommand and returns the process exit code.
//
// A command line binary's stdout and stderr are the only channel it has for reporting anything, so a
// write to one of them that fails cannot be reported anywhere: every fmt.Fprint here and below
// discards its error for that reason. The exception is the openapi document, which is this command's
// whole output rather than a message about it, and is checked.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: dropshelf-server <serve|migrate|doctor|support-bundle|openapi|version|demo|list|get|versions|publish|retention|visibility|transfer|rm|verify-storage|users|tokens|connectors> [--config path] [args]")
		return 2
	}
	switch args[0] {
	case "version":
		_, _ = fmt.Fprintf(stdout, "dropshelf %s (%s)\n", version.Version, version.Commit)
		return 0
	case "migrate", "serve":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		fs.SetOutput(stderr)
		path := fs.String("config", os.Getenv("DROPSHELF_CONFIG"), "path to config.yaml")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		cfg, err := config.Load(*path, os.LookupEnv)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		if args[0] == "migrate" {
			return migrate(cfg, stdout, stderr)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serveCommand(ctx, cfg, *path, obs.NewLogger(cfg.Log.Level, cfg.Log.Format, stderr), stderr)
	case "doctor":
		return doctorCommand(args[1:], stdout, stderr)
	case "support-bundle":
		return supportBundleCommand(args[1:], stdout, stderr)
	case "demo":
		return demoCommand(args, stdout, stderr)
	case "list", "get", "versions", "publish", "retention", "visibility", "transfer", "rm", "backfill-names", "verify-storage", "users", "tokens", "connectors", "queries":
		return toolbox(args, stdout, stderr)
	case "openapi":
		// The server URL is a placeholder: the served /openapi.json substitutes the instance's own.
		b, err := api.OpenAPIYAML("https://drop.example.com")
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		// make openapi redirects stdout into api/openapi.yaml, so a discarded write error would leave a
		// truncated document behind an exit code of zero.
		if _, err := stdout.Write(b); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "sites":
		// The verbs that were under sites before the rename (design 2026-10-02 section 4.6) are not
		// aliased; an operator following an old runbook is told where they went.
		_, _ = fmt.Fprintln(stderr, `unknown command "sites": the drop verbs are top-level now, e.g. dropshelf-server list, dropshelf-server get <slug>, dropshelf-server rm <slug> --yes`)
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		return 2
	}
}

// migrate applies the schema and exits. It never starts a listener, so it is safe to run as an init
// container or a job before the deployment rolls.
func migrate(cfg *config.Config, stdout, stderr io.Writer) int {
	st, err := server.OpenStore(cfg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := st.Migrate(context.Background()); err != nil {
		// The migration failure is what this command reports, so a close that fails on the way out
		// carries nothing an operator can act on beyond it.
		_ = st.Close()
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// A close that fails here means the pool did not shut down cleanly after the migration; the
	// migration itself has committed, but the next thing to run is a deployment that assumes a
	// healthy database, so this is reported rather than swallowed.
	if err := st.Close(); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "migrations applied")
	return 0
}

// runtimeMemoryLimit reports the Go soft memory limit currently in force. A negative argument only
// reads the limit, it does not change it.
func runtimeMemoryLimit() int64 { return debug.SetMemoryLimit(-1) }

// memoryLimitFields builds the fields of the startup memory-limit line from what
// obs.ApplyMemoryLimit reported, and returns false when there is no line to log.
//
// The "env" source is the case worth the seam. The runtime parses GOMEMLIMIT and applies it before
// main runs, so ApplyMemoryLimit deliberately touches nothing and returns no byte count of its own:
// logging that zero would report a limit of zero bytes, which is neither the limit in force nor
// nothing. current reads the limit back from the runtime instead, so every source reports the number
// the process is actually running under and the two can be compared.
func memoryLimitFields(limit int64, src string, current func() int64) ([]any, bool) {
	switch src {
	case "none":
		return nil, false
	case "env":
		return []any{"source", src, "bytes", current()}, true
	default:
		return []any{"source", src, "bytes", limit}, true
	}
}

// serveCommand is serve, followed by the doctor's report when the server could not be built. A
// start that was stopped gets no report: the stop asks for an exit, not for more work.
func serveCommand(ctx context.Context, cfg *config.Config, path string, log *slog.Logger, stderr io.Writer) int {
	code := serve(ctx, cfg, log, stderr)
	if code != exitBuildFailed {
		return code
	}
	if ctx.Err() == nil {
		failedStartReport(ctx, cfg, path, stderr)
	}
	return 1
}

// exitBuildFailed is serve's answer when the server could not be built: the process exits 1, after
// the doctor's report.
const exitBuildFailed = -1

// serve runs until ctx ends, then drains. The store is closed after Run returns, which is after the
// listeners have drained and every background deploy has finished.
func serve(ctx context.Context, cfg *config.Config, log *slog.Logger, stderr io.Writer) int {
	limit, src := obs.ApplyMemoryLimit(os.LookupEnv, os.ReadFile)
	if fields, ok := memoryLimitFields(limit, src, runtimeMemoryLimit); ok {
		log.Info("memory limit", fields...)
	}
	app, err := server.Build(ctx, cfg, log)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitBuildFailed
	}
	log.Info("effective configuration", "config", fmt.Sprintf("%+v", cfg.Redacted()))
	runErr := app.Run(ctx)
	// Run returns after the listeners have drained and every background deploy has finished, so this
	// is where the store is closed. A failure is logged, and when the run itself succeeded it becomes
	// what this command exits on.
	if err := app.Close(); err != nil {
		log.Error("closing the store", "error", err)
		if runErr == nil {
			runErr = err
		}
	}
	if runErr != nil {
		_, _ = fmt.Fprintln(stderr, runErr)
		return 1
	}
	return 0
}
