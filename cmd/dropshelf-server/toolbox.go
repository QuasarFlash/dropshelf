package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The toolbox is the verbs an operator reaches for from inside the cluster (design 2026-09-25
// section 4.2): kubectl exec -n dropshelf deploy/dropshelf -- /dropshelf-server rm <slug> --yes. It opens
// the store the way migrate does and acts with the operator's authority. Every write goes through
// admin.Service, the service behind the API's admin routes, so it can skip neither a rule nor an
// event line; the reads use the store's read methods, because no service read exists for them.
// Nothing here authenticates, and only demo install (demo.go) deploys.
//
// Exit codes: 0 done, 1 failure, 2 usage, 4 conflict.

const usageToolbox = `usage: dropshelf-server list [--type site] [--owner EMAIL] [--expiring 7d] [--larger 100MB] | get <slug> | versions <slug>
                           | publish <slug> <version> [--force] | retention <slug> <7d|forever> | visibility <slug> <public|restricted|private>
                           | transfer <slug> <email> | rm <slug> --yes | backfill-names [--dry-run]
                           | verify-storage [--deep] [--drop <slug>]
       dropshelf-server users  list | disable <email> | enable <email> | transfer <from-email> <to-email>
       dropshelf-server tokens list [--user EMAIL] | revoke <id>
       dropshelf-server connectors list | show <name> | delete <name> | reseal
       dropshelf-server queries list [--state pending|approved|denied|blocked] [--source NAME]
                             | approve <slug> <source> <hash> | deny <slug> <source> <hash> [--reason TEXT]
       dropshelf-server demo   install [--again]
       every verb takes --config path and --json
       dropshelf-server doctor [--config path] [--json] [--full]
       dropshelf-server support-bundle [--config path] [-o PATH] [--probe]`

// slugCacheBound is how stale another replica's view of a drop row can be after a toolbox write:
// the toolbox runs in its own process and has no replica's slug cache to invalidate, so every
// replica waits out its TTL, the five seconds of spec section 5.2.
const slugCacheBound = "5 seconds"

// openStore is server.OpenStore, and a variable so that a test can hand the toolbox a store whose
// reads fail.
var openStore = server.OpenStore

// openBlob is server.OpenBlob, opened by the one verb that reads objects (backfill-names), so every
// other verb runs without storage credentials.
var openBlob = server.OpenBlob

// containerLogPath is the server's standard error as another process in its container can open it.
// kubectl exec starts the toolbox beside the server with streams of its own, so what the toolbox
// writes to its standard error goes back to the operator's terminal and never reaches the container
// log that kubectl logs and a log pipeline read. Its event lines are the record of what an operator
// changed, so they go to both. A variable so that a test can point it at a file, or at nothing.
var containerLogPath = "/proc/1/fd/2"

// openContainerLog opens containerLogPath for the event lines, or answers nil when it cannot be
// written, which is every run outside a container and any container whose PID 1 is another user's:
// the terminal copy is then the only one, as it always was, and nothing is said about it. It also
// answers nil when that is the stream stderr already is, so no line is written there twice.
func openContainerLog(stderr io.Writer) *os.File {
	f, err := os.OpenFile(containerLogPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil
	}
	if own, ok := stderr.(*os.File); ok {
		a, errA := own.Stat()
		b, errB := f.Stat()
		if errA == nil && errB == nil && os.SameFile(a, b) {
			_ = f.Close()
			return nil
		}
	}
	return f
}

// teeWriter writes each record to the terminal and then to the container log. It is not
// io.MultiWriter, which stops at the first writer that fails: a container log that has gone away
// must not cost the terminal its copy, or the other way round, so the second write's error is
// dropped and the answer is the first's. The handler makes one Write per record, and a record is
// far below the size a pipe writes atomically, so a line cannot be interleaved with the server's.
type teeWriter struct{ primary, second io.Writer }

func (w teeWriter) Write(p []byte) (int, error) {
	n, err := w.primary.Write(p)
	_, _ = w.second.Write(p)
	return n, err
}

// toolFlags are the flags a verb may take beyond --config, --json and --yes.
type toolFlags struct {
	owner, expiring, larger, user, typ string
	state, source, reason              string
	dryRun, force, deep                bool
	drop                               string
}

// toolVerb is one verb: how many positional arguments it takes, which of the flags above it
// reads, and what it does.
type toolVerb struct {
	args  int
	flags []string
	run   func(t *tool, ctx context.Context, pos []string, f toolFlags) error
}

var toolVerbs = map[string]toolVerb{
	"list": {0, []string{"owner", "expiring", "larger", "type"}, func(t *tool, ctx context.Context, _ []string, f toolFlags) error {
		return t.dropsList(ctx, f.owner, f.expiring, f.larger, f.typ)
	}},
	"get": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropGet(ctx, pos[0])
	}},
	"versions": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropVersions(ctx, pos[0])
	}},
	"publish": {2, []string{"force"}, func(t *tool, ctx context.Context, pos []string, f toolFlags) error {
		return t.dropPublish(ctx, pos[0], pos[1], f.force)
	}},
	"retention": {2, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropRetention(ctx, pos[0], pos[1])
	}},
	"visibility": {2, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropVisibility(ctx, pos[0], pos[1])
	}},
	"transfer": {2, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropTransfer(ctx, pos[0], pos[1])
	}},
	"rm": {1, []string{"yes"}, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.dropRm(ctx, pos[0])
	}},
	"backfill-names": {0, []string{"dry-run"}, func(t *tool, ctx context.Context, _ []string, f toolFlags) error {
		return t.backfillNames(ctx, f.dryRun)
	}},
	"verify-storage": {0, []string{"deep", "drop"}, func(t *tool, ctx context.Context, _ []string, f toolFlags) error {
		return t.verifyStorage(ctx, f.deep, f.drop)
	}},
	"users list": {0, nil, func(t *tool, ctx context.Context, _ []string, _ toolFlags) error {
		return t.usersList(ctx)
	}},
	"users disable": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.userDisabled(ctx, pos[0], true)
	}},
	"users enable": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.userDisabled(ctx, pos[0], false)
	}},
	"users transfer": {2, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.userTransfer(ctx, pos[0], pos[1])
	}},
	"tokens list": {0, []string{"user"}, func(t *tool, ctx context.Context, _ []string, f toolFlags) error {
		return t.tokensList(ctx, f.user)
	}},
	"tokens revoke": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.tokenRevoke(ctx, pos[0])
	}},
	"connectors list": {0, nil, func(t *tool, ctx context.Context, _ []string, _ toolFlags) error {
		return t.connectorsList(ctx)
	}},
	"connectors show": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.connectorShow(ctx, pos[0])
	}},
	"connectors delete": {1, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.connectorDelete(ctx, pos[0])
	}},
	"connectors reseal": {0, nil, func(t *tool, ctx context.Context, _ []string, _ toolFlags) error {
		return t.connectorsReseal(ctx)
	}},
	"queries list": {0, []string{"state", "source"}, func(t *tool, ctx context.Context, _ []string, f toolFlags) error {
		return t.queriesList(ctx, f.state, f.source)
	}},
	"queries approve": {3, nil, func(t *tool, ctx context.Context, pos []string, _ toolFlags) error {
		return t.queryDecide(ctx, pos[0], pos[1], pos[2], true, "")
	}},
	"queries deny": {3, []string{"reason"}, func(t *tool, ctx context.Context, pos []string, f toolFlags) error {
		return t.queryDecide(ctx, pos[0], pos[1], pos[2], false, f.reason)
	}},
}

type tool struct {
	cfg     *config.Config
	st      store.Store
	objects blob.Store
	admin   *admin.Service
	actor   admin.Actor
	json    bool
	stdout  io.Writer
	stderr  io.Writer
}

// errReported is a failure the verb's own output has already reported, which exits 1 and prints
// nothing more.
var errReported = errors.New("reported")

// usageError is a value the verb cannot use: a bad flag value, or one the services refuse as
// malformed rather than as conflicting with the state of the instance. It exits 2 with its own
// message rather than the whole usage text, which would bury it.
type usageError struct{ error }

func usagef(format string, a ...any) error { return usageError{fmt.Errorf(format, a...)} }

// visited is the names of the flags given on the command line.
func visited(fs *flag.FlagSet) []string {
	var names []string
	fs.Visit(func(fl *flag.Flag) { names = append(names, fl.Name) })
	return names
}

// toolbox parses "<verb> [args] [--config p] [--json]" for a drop verb and "<noun> <verb> [args] ..." for
// users and tokens. The flags may come after the
// positional arguments, which is how a person types them; flag.FlagSet stops at the first
// positional, so the arguments are taken out one at a time between parses. Everything that can be
// a usage error is decided before the configuration is read, so a mistyped verb needs no config.
func toolbox(args []string, stdout, stderr io.Writer) int {
	noun := args[0]
	fs := flag.NewFlagSet(noun, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", os.Getenv("DROPSHELF_CONFIG"), "path to config.yaml")
	asJSON := fs.Bool("json", false, "machine-readable output")
	yes := fs.Bool("yes", false, "confirm a destructive verb")
	var f toolFlags
	fs.StringVar(&f.owner, "owner", "", "")
	fs.StringVar(&f.expiring, "expiring", "", "")
	fs.StringVar(&f.larger, "larger", "", "")
	fs.StringVar(&f.user, "user", "", "")
	fs.StringVar(&f.typ, "type", "", "")
	fs.StringVar(&f.state, "state", "", "")
	fs.StringVar(&f.source, "source", "", "")
	fs.StringVar(&f.reason, "reason", "", "")
	fs.BoolVar(&f.dryRun, "dry-run", false, "")
	fs.BoolVar(&f.force, "force", false, "")
	fs.BoolVar(&f.deep, "deep", false, "")
	fs.StringVar(&f.drop, "drop", "", "")
	var pos []string
	rest := args[1:]
	for len(rest) > 0 {
		if strings.HasPrefix(rest[0], "-") {
			if err := fs.Parse(rest); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				_, _ = fmt.Fprintln(stderr, usageToolbox)
				return 2
			}
			rest = fs.Args()
			continue
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	// A drop verb is the first word itself (decision 0002: the drop is this binary's primary
	// resource, so there is no drops noun); users and tokens are noun groups with a verb after them.
	name := noun
	if _, drop := toolVerbs[noun]; !drop {
		if len(pos) == 0 {
			_, _ = fmt.Fprintln(stderr, usageToolbox)
			return 2
		}
		name = noun + " " + pos[0]
		pos = pos[1:]
	}
	verb, ok := toolVerbs[name]
	if !ok || len(pos) != verb.args {
		_, _ = fmt.Fprintln(stderr, usageToolbox)
		return 2
	}
	var stray []string
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name != "config" && fl.Name != "json" && !slices.Contains(verb.flags, fl.Name) {
			stray = append(stray, "--"+fl.Name)
		}
	})
	if f.drop == "" && slices.Contains(visited(fs), "drop") {
		_, _ = fmt.Fprintln(stderr, "--drop needs a slug: leave it out to check every drop")
		return 2
	}
	if len(stray) > 0 {
		_, _ = fmt.Fprintf(stderr, "%s does not take %s\n", name, strings.Join(stray, " "))
		_, _ = fmt.Fprintln(stderr, usageToolbox)
		return 2
	}
	if name == "rm" && !*yes {
		_, _ = fmt.Fprintln(stderr, "rm needs --yes: it frees the name at once and the objects go on the next reaper pass")
		return 2
	}

	cfg, err := config.Load(*path, os.LookupEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	st, err := openStore(cfg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// The toolbox only reads and makes single writes, each committed before its verb returns, so a
	// failed close has nothing of this run's to lose that an operator could act on.
	defer func() { _ = st.Close() }()
	applied, known, err := st.SchemaVersion(context.Background())
	if err == nil {
		err = schemaError(cfg, *path, applied, known)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	host, _ := os.Hostname()
	log := obs.NewLogger(cfg.Log.Level, cfg.Log.Format, stderr)
	// The admin service is what writes the event lines, so its logger is the one that also goes to
	// the container log. The deploy service's lines are the toolbox's own business.
	events := stderr
	if cl := openContainerLog(stderr); cl != nil {
		defer func() { _ = cl.Close() }()
		events = teeWriter{primary: stderr, second: cl}
	}
	eventLog := obs.NewLogger(cfg.Log.Level, cfg.Log.Format, events)
	// Opening the fs driver makes its root. A root that is not there is a volume that did not
	// mount, and verify-storage would then report an empty bucket as every object missing.
	if name == "verify-storage" && cfg.Storage.Driver == "fs" {
		if _, err := os.Stat(cfg.Storage.FS.Root); errors.Is(err, iofs.ErrNotExist) {
			_, _ = fmt.Fprintf(stderr, "storage.fs.root %s does not exist: create it, or mount its volume there\n", cfg.Storage.FS.Root)
			return 1
		}
	}
	// The deploy service is here for Publish and Delete. Publish reads the manifests of the versions
	// it compares (design 2026-11-11 section 6.6), so the store's objects are opened too; nothing is
	// uploaded from here, so there is no uploader or spool. The limits are the instance's so that the
	// service is configured as the server's is, though an operator's publish is exempt from them as an
	// admin's is. OnChange stays nil: there is no slug cache in this process.
	objects, err := server.OpenBlob(context.Background(), cfg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "storage:", err)
		return 1
	}
	dep := &deploy.Service{
		Store:               st,
		Blob:                objects,
		Retention:           retention.RulesFrom(cfg.Retention),
		MaxDropsPerUser:     cfg.Limits.MaxDropsPerUser,
		AllowPrivate:        cfg.Visibility.AllowPrivate,
		MaxLiveBytesPerUser: int64(cfg.Limits.MaxLiveBytesPerUser),
		Now:                 time.Now,
		Log:                 log.With("component", "deploy"),
	}
	dep.Init()
	t := &tool{cfg: cfg, st: st, objects: objects, json: *asJSON, stdout: stdout, stderr: stderr,
		// OnUserChange is nil: this process has no session cache, and every replica's own cache
		// expires within the 30 seconds the v0 design gives (design 2026-09-25 section 6.1).
		admin: &admin.Service{Store: st, Deploys: dep, Log: eventLog.With("component", "admin"), Now: time.Now, Rechecks: &admin.Rechecks{}},
		actor: admin.Actor{Kind: obs.ActorOperator, Source: obs.SourceCLI, Host: host}}
	// Connectors, when on: the runtime seals with connectors.secrets, and a change reaches the
	// servers through the store's notification channel like any other.
	if cfg.Connectors.Enabled {
		rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 1, Secrets: cfg.Connectors.Secrets}, st.Connectors(), time.Now, log, nil)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		defer rt.Close()
		t.admin.Connectors, t.admin.ConnectorDefaults = rt, cfg.Connectors.Defaults
		// Publish keeps the server's rules: a version is checked against today's grants before it
		// goes live, and one that starts serving re-checks its queries.
		dep.Queries, dep.OnServingChange = server.ConnectorChecker(st, rt), t.admin.ServingChanged
		defer t.admin.WaitRechecks()
	}
	return t.exit(verb.run(t, context.Background(), pos, f))
}

// The toolbox never migrates: applying the schema is the server's at startup, or dropshelf-server migrate's.
// So before a verb runs it checks that the schema is there and not older than this binary's, and
// otherwise says what to run instead of letting the first query fail with the driver's "no such
// table". A schema newer than the binary is allowed: every migration is compatible with the binary
// before it (the N-1 rule, https://dropshelf.ai/docs/self-host/operate/upgrade), which is an older toolbox beside a newer
// server.

// migrateCommand is the command that migrates the database this run was configured for.
func migrateCommand(configPath string) string {
	if configPath == "" {
		return "dropshelf-server migrate"
	}
	return "dropshelf-server migrate --config " + configPath
}

// schemaError is the refusal for a database whose schema this binary cannot work on, or nil. The
// URL is the redacted one the server logs at startup, because a Postgres URL can carry a password.
func schemaError(cfg *config.Config, configPath string, applied, known int) error {
	at := cfg.Redacted().Database.URL
	switch {
	case applied == 0:
		return fmt.Errorf("the database at %s has no dropshelf tables: start the server once, or run: %s", at, migrateCommand(configPath))
	case applied < known:
		return fmt.Errorf("the database at %s is at migration %d and this binary expects %d: start the new server, or run: %s",
			at, applied, known, migrateCommand(configPath))
	default:
		return nil
	}
}

// exit maps an error to the exit code and prints it. A conflict is anything the API would answer
// 409 for, so an operator's script can tell "try again differently" from "broken".
func (t *tool) exit(err error) int {
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errReported):
		return 1
	case errors.As(err, &ue), errors.Is(err, admin.ErrSameOwner),
		errors.Is(err, deploy.ErrInvalidVisibility), errors.Is(err, retention.ErrInvalid):
		_, _ = fmt.Fprintln(t.stderr, err)
		return 2
	case errors.As(err, new(*admin.RestrictedGrantError)), errors.As(err, new(*connector.CheckError)), errors.As(err, new(*deploy.ValidationError)),
		errors.Is(err, admin.ErrLastAdmin), errors.Is(err, deploy.ErrPending), errors.Is(err, deploy.ErrAlreadyLive),
		errors.Is(err, deploy.ErrNotAVersion), errors.Is(err, deploy.ErrMoved), errors.Is(err, deploy.ErrLiveMoved), errors.Is(err, store.ErrConflict):
		_, _ = fmt.Fprintln(t.stderr, err)
		return 4
	default:
		_, _ = fmt.Fprintln(t.stderr, err)
		return 1
	}
}

// print writes v as JSON with --json, otherwise through the plain writer the verb passed.
func (t *tool) print(v any, plain func(w io.Writer)) error {
	if t.json {
		return json.NewEncoder(t.stdout).Encode(v)
	}
	plain(t.stdout)
	return nil
}

// done reports a write: v with --json, otherwise the sentence.
func (t *tool) done(v any, format string, a ...any) error {
	return t.print(v, func(w io.Writer) { _, _ = fmt.Fprintf(w, format+"\n", a...) })
}

// notFound names what was not found, so the operator is told which argument missed.
func notFound(err error, kind, key string) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%s %s: not found", kind, key)
	}
	return err
}

func (t *tool) userByEmail(ctx context.Context, email string) (*store.User, error) {
	u, err := t.st.Users().GetByEmail(ctx, email)
	return u, notFound(err, "user", email)
}

func (t *tool) dropBySlug(ctx context.Context, slug string) (*store.Drop, error) {
	s, err := t.st.Drops().GetBySlug(ctx, slug)
	return s, notFound(err, "drop", slug)
}

type dropLine struct {
	Slug       string     `json:"slug"`
	Owner      string     `json:"owner"`
	Visibility string     `json:"visibility"`
	Retention  string     `json:"retention"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	Live       *int       `json:"liveVersion"`
	LiveBytes  int64      `json:"liveBytes"`
}

// dropLine is what the toolbox shows of a drop: the owner by email and the live version with its
// bytes. A failed read of either is the verb's failure rather than a line with the id or no live
// version in it, because a listing that reads as a fact while the database is failing is worse
// than none. Neither row can be missing: users are never deleted, and a live drop's current deploy
// is removed only with the drop.
func (t *tool) dropLine(ctx context.Context, s *store.Drop) (dropLine, error) {
	l := dropLine{Slug: s.Slug, ExpiresAt: s.ExpiresAt, Visibility: s.Visibility,
		Retention: retention.FromDays(s.RetentionDays).String()}
	if l.Visibility == "" {
		l.Visibility = store.VisibilityPublic
	}
	u, err := t.st.Users().Get(ctx, s.OwnerID)
	if err != nil {
		return dropLine{}, fmt.Errorf("drop %s: reading its owner %s: %w", s.Slug, s.OwnerID, err)
	}
	l.Owner = u.Email
	if s.CurrentDeployID != nil {
		d, err := t.st.Deploys().Get(ctx, *s.CurrentDeployID)
		if err != nil {
			return dropLine{}, fmt.Errorf("drop %s: reading its live deploy %s: %w", s.Slug, *s.CurrentDeployID, err)
		}
		l.Live, l.LiveBytes = &d.Version, d.TotalBytes
	}
	return l, nil
}

func fmtVersion(v *int) string {
	if v == nil {
		return "-"
	}
	return strconv.Itoa(*v)
}

func (t *tool) dropsList(ctx context.Context, ownerEmail, expiring, larger, typ string) error {
	opts := store.ListOptions{Limit: 100}
	if typ != "" {
		opts.Types = []string{typ}
	}
	if ownerEmail != "" {
		u, err := t.userByEmail(ctx, ownerEmail)
		if err != nil {
			return err
		}
		opts.OwnerID = u.ID
	}
	if expiring != "" {
		var d config.Duration
		if err := d.UnmarshalText([]byte(expiring)); err != nil {
			return usagef("--expiring: %w", err)
		}
		cut := time.Now().Add(d.D())
		opts.ExpiringBefore = &cut
	}
	if larger != "" {
		var b config.Bytes
		if err := b.UnmarshalText([]byte(larger)); err != nil {
			return usagef("--larger: %w", err)
		}
		opts.MinLiveBytes = int64(b)
	}
	lines := []dropLine{}
	for {
		page, err := t.st.Drops().ListAll(ctx, opts)
		if err != nil {
			return err
		}
		for i := range page.Items {
			l, err := t.dropLine(ctx, &page.Items[i])
			if err != nil {
				return err
			}
			lines = append(lines, l)
		}
		if page.NextCursor == "" {
			break
		}
		opts.Cursor = page.NextCursor
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			_, _ = fmt.Fprintf(w, "%-40s %-30s %-10s %-8s live=v%s %d bytes\n", l.Slug, l.Owner, l.Visibility, l.Retention, fmtVersion(l.Live), l.LiveBytes)
		}
	})
}

func (t *tool) dropGet(ctx context.Context, slug string) error {
	s, err := t.dropBySlug(ctx, slug)
	if err != nil {
		return err
	}
	l, err := t.dropLine(ctx, s)
	if err != nil {
		return err
	}
	return t.print(l, func(w io.Writer) {
		expires := "never"
		if l.ExpiresAt != nil {
			expires = l.ExpiresAt.Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "%s\n  owner      %s\n  visibility %s\n  retention  %s (expires %s)\n  live       v%s (%d bytes)\n",
			l.Slug, l.Owner, l.Visibility, l.Retention, expires, fmtVersion(l.Live), l.LiveBytes)
	})
}

func (t *tool) dropVersions(ctx context.Context, slug string) error {
	s, err := t.dropBySlug(ctx, slug)
	if err != nil {
		return err
	}
	deps, err := t.st.Deploys().ListByDrop(ctx, s.ID)
	if err != nil {
		return err
	}
	type line struct {
		Version int    `json:"version"`
		ID      string `json:"id"`
		Status  string `json:"status"`
		Bytes   int64  `json:"bytes"`
		Live    bool   `json:"live"`
		Purged  bool   `json:"purged"`
	}
	lines := make([]line, 0, len(deps))
	for _, d := range deps {
		lines = append(lines, line{Version: d.Version, ID: d.ID, Status: string(d.Status), Bytes: d.TotalBytes,
			Live: s.CurrentDeployID != nil && *s.CurrentDeployID == d.ID, Purged: d.PurgedAt != nil})
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			mark, purged := " ", ""
			if l.Live {
				mark = "*"
			}
			if l.Purged {
				purged = "  (purged)"
			}
			_, _ = fmt.Fprintf(w, "%s v%-4d %-10s %10d bytes  %s%s\n", mark, l.Version, l.Status, l.Bytes, l.ID, purged)
		}
	})
}

func (t *tool) dropPublish(ctx context.Context, slug, version string, force bool) error {
	n, err := strconv.Atoi(strings.TrimPrefix(version, "v"))
	if err != nil || n < 1 {
		return usagef("version %q: want a number such as 7 or v7", version)
	}
	// The drop is read first so that a not-found from the publish below is the version's.
	if _, err := t.dropBySlug(ctx, slug); err != nil {
		return err
	}
	d, err := t.admin.Publish(ctx, t.actor, slug, n, force)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("drop %s has no version %d", slug, n)
	}
	if err != nil {
		return err
	}
	return t.done(map[string]any{"slug": slug, "version": d.Version, "deploy": d.ID},
		"%s now serves v%d. Every replica serves it within %s, its slug cache TTL.", slug, d.Version, slugCacheBound)
}

func (t *tool) dropRetention(ctx context.Context, slug, value string) error {
	// Parsed through the instance's rules, as the API does, so an operator cannot keep a drop forever
	// on an instance that forbids it either.
	policy, err := retention.RulesFrom(t.cfg.Retention).Parse(value)
	if err != nil {
		return err
	}
	if err := t.admin.SetRetention(ctx, t.actor, slug, policy); err != nil {
		return notFound(err, "drop", slug)
	}
	return t.done(map[string]any{"slug": slug, "retention": policy.String()}, "%s retention is now %s", slug, policy)
}

func (t *tool) dropVisibility(ctx context.Context, slug, value string) error {
	if err := t.admin.SetVisibility(ctx, t.actor, slug, value); err != nil {
		return notFound(err, "drop", slug)
	}
	return t.done(map[string]any{"slug": slug, "visibility": value},
		"%s is now %s. Every replica sees it within %s, its slug cache TTL.", slug, value, slugCacheBound)
}

func (t *tool) dropTransfer(ctx context.Context, slug, toEmail string) error {
	to, err := t.userByEmail(ctx, toEmail)
	if err != nil {
		return err
	}
	if _, err := t.admin.TransferDrop(ctx, t.actor, slug, to.ID); err != nil {
		return notFound(err, "drop", slug)
	}
	return t.done(map[string]any{"slug": slug, "owner": to.Email}, "%s now belongs to %s", slug, to.Email)
}

func (t *tool) dropRm(ctx context.Context, slug string) error {
	if err := t.admin.ForceDelete(ctx, t.actor, slug); err != nil {
		return notFound(err, "drop", slug)
	}
	return t.done(map[string]any{"slug": slug, "deleted": true},
		"%s deleted; the name is free and the objects go on the next reaper pass", slug)
}

func (t *tool) usersList(ctx context.Context) error {
	users, err := t.st.Users().List(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, len(users))
	for i := range users {
		ids[i] = users[i].ID
	}
	stats, err := t.st.Drops().OwnerStats(ctx, ids)
	if err != nil {
		return err
	}
	type line struct {
		ID        string     `json:"id"`
		Email     string     `json:"email"`
		Admin     bool       `json:"admin"`
		Disabled  *time.Time `json:"disabledAt"`
		Drops     int        `json:"drops"`
		LiveBytes int64      `json:"liveBytes"`
		LastLogin time.Time  `json:"lastLoginAt"`
	}
	lines := make([]line, 0, len(users))
	for _, u := range users {
		s := stats[u.ID]
		lines = append(lines, line{ID: u.ID, Email: u.Email, Admin: u.IsAdmin, Disabled: u.DisabledAt, Drops: s.Drops, LiveBytes: s.LiveBytes, LastLogin: u.LastLoginAt})
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			flags := ""
			if l.Admin {
				flags += " admin"
			}
			if l.Disabled != nil {
				flags += " disabled"
			}
			_, _ = fmt.Fprintf(w, "%-40s %3d drops %12d bytes  last login %s%s\n", l.Email, l.Drops, l.LiveBytes, l.LastLogin.Format(time.RFC3339), flags)
		}
	})
}

func (t *tool) userDisabled(ctx context.Context, email string, disabled bool) error {
	u, err := t.userByEmail(ctx, email)
	if err != nil {
		return err
	}
	verb := "enabled"
	if disabled {
		verb = "disabled"
		u, err = t.admin.DisableUser(ctx, t.actor, u.ID)
	} else {
		u, err = t.admin.EnableUser(ctx, t.actor, u.ID)
	}
	if err != nil {
		return notFound(err, "user", email)
	}
	return t.done(map[string]any{"id": u.ID, "email": u.Email, "disabledAt": u.DisabledAt},
		"%s %s. The dashboard and every drop host see it within 30 seconds on every replica.", u.Email, verb)
}

func (t *tool) userTransfer(ctx context.Context, fromEmail, toEmail string) error {
	from, err := t.userByEmail(ctx, fromEmail)
	if err != nil {
		return err
	}
	to, err := t.userByEmail(ctx, toEmail)
	if err != nil {
		return err
	}
	moved, err := t.admin.TransferAll(ctx, t.actor, from.ID, to.ID)
	if moved == nil {
		moved = []string{}
	}
	if err != nil {
		// TransferAll stops at the first failure and the drops before it have moved, so they are
		// named: an operator rerunning the verb has to know the listing it starts from.
		_, _ = fmt.Fprintf(t.stderr, "%d drops moved to %s before the failure: %s\n", len(moved), to.Email, strings.Join(moved, " "))
		return err
	}
	return t.print(moved, func(w io.Writer) {
		_, _ = fmt.Fprintf(w, "%d drops moved to %s: %s\n", len(moved), to.Email, strings.Join(moved, " "))
	})
}

func (t *tool) tokensList(ctx context.Context, email string) error {
	users, err := t.st.Users().List(ctx)
	if err != nil {
		return err
	}
	emails := make(map[string]string, len(users))
	for _, u := range users {
		emails[u.ID] = u.Email
	}
	var toks []store.Token
	if email != "" {
		var u *store.User
		if u, err = t.userByEmail(ctx, email); err != nil {
			return err
		}
		toks, err = t.st.Tokens().ListByUser(ctx, u.ID)
	} else {
		toks, err = t.st.Tokens().ListAll(ctx)
	}
	if err != nil {
		return err
	}
	// A line of its own rather than store.Token, whose hash is not the toolbox's to print.
	type line struct {
		ID         string     `json:"id"`
		Prefix     string     `json:"prefix"`
		Name       string     `json:"name"`
		User       string     `json:"user"`
		ExpiresAt  time.Time  `json:"expiresAt"`
		LastUsedAt *time.Time `json:"lastUsedAt"`
	}
	lines := make([]line, 0, len(toks))
	for _, k := range toks {
		owner := emails[k.UserID]
		if owner == "" {
			owner = k.UserID
		}
		lines = append(lines, line{ID: k.ID, Prefix: "odp_" + k.Prefix, Name: k.Name, User: owner, ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt})
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			_, _ = fmt.Fprintf(w, "%s  %s...  %-20s %-30s expires %s\n", l.ID, l.Prefix, l.Name, l.User, l.ExpiresAt.Format(time.RFC3339))
		}
	})
}

func (t *tool) tokenRevoke(ctx context.Context, id string) error {
	if err := t.admin.RevokeToken(ctx, t.actor, id); err != nil {
		return notFound(err, "token", id)
	}
	return t.done(map[string]any{"id": id, "revoked": true},
		"token %s revoked; it stops at once everywhere, because a bearer request reads the row", id)
}

// backfillLine is one drop the backfill named, for --json.
type backfillLine struct {
	Slug        string `json:"slug"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// backfillNames fills the NULL name and description of every live drop from its live page, once,
// the way a version going live does (design 2026-10-18 section 11): the first 64 KB of the current
// deploy's index.html, its title and meta description, into the fields that are still NULL. A drop
// a person named keeps its name; a drop without a page, or whose page says nothing, is left. It
// writes with FillNameDescription, so a second run finds nothing to do.
func (t *tool) backfillNames(ctx context.Context, dryRun bool) error {
	bl, err := openBlob(ctx, t.cfg)
	if err != nil {
		return err
	}
	var lines []backfillLine
	opts := store.ListOptions{Limit: 100}
	for {
		page, err := t.st.Drops().ListAll(ctx, opts)
		if err != nil {
			return err
		}
		for i := range page.Items {
			d := &page.Items[i]
			if d.CurrentDeployID == nil || (d.Name != nil && d.Description != nil) {
				continue
			}
			o, err := bl.Get(ctx, deploy.ObjectKey(d.ID, *d.CurrentDeployID, "index.html"), blob.GetOptions{})
			if errors.Is(err, blob.ErrNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: read index.html: %w", d.Slug, err)
			}
			title, description := deploy.PageMeta(o.Body)
			_ = o.Body.Close()
			line := backfillLine{Slug: d.Slug}
			if d.Name == nil {
				line.Name = title
			}
			if d.Description == nil {
				line.Description = description
			}
			if line.Name == "" && line.Description == "" {
				continue
			}
			if !dryRun {
				if err := t.st.Drops().FillNameDescription(ctx, d.ID, line.Name, line.Description, time.Now()); err != nil {
					return fmt.Errorf("%s: %w", d.Slug, err)
				}
			}
			lines = append(lines, line)
		}
		if page.NextCursor == "" {
			break
		}
		opts.Cursor = page.NextCursor
	}
	verb := "updated"
	if dryRun {
		verb = "would be updated"
	}
	return t.print(map[string]any{"updated": len(lines), "dryRun": dryRun, "drops": lines}, func(w io.Writer) {
		for _, l := range lines {
			_, _ = fmt.Fprintf(w, "%s: name %q, description %q\n", l.Slug, l.Name, l.Description)
		}
		_, _ = fmt.Fprintf(w, "%d drops %s\n", len(lines), verb)
	})
}

// connectorLine is one source as the toolbox prints it; never the credential.
type connectorLine struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	Driver    string              `json:"driver"`
	Secret    string              `json:"secret"`
	Grants    []store.SourceGrant `json:"grants"`
	UpdatedAt time.Time           `json:"updatedAt"`
}

// grantWords is a grant as one line prints it: kind:value, all or how many entries, then the rules
// that are not the defaults (a policy other than open, restricted).
func grantWords(g store.SourceGrant) string {
	who := g.Kind
	if g.Value != "" {
		who += ":" + g.Value
	}
	out := who + " all"
	if !g.All {
		n := "entries"
		if len(g.Scope) == 1 {
			n = "entry"
		}
		out = fmt.Sprintf("%s %d %s", who, len(g.Scope), n)
	}
	if g.Policy != "" && g.Policy != store.PolicyOpen {
		out += " " + g.Policy
	}
	if g.Visibility == store.GrantVisibilityRestricted {
		out += " restricted"
	}
	return out
}

func grantsWords(gs []store.SourceGrant) string {
	if len(gs) == 0 {
		return "admins only"
	}
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = grantWords(g)
	}
	return strings.Join(out, ", ")
}

func connectorLineOf(s *store.ConnectorSource) connectorLine {
	secret := "set"
	if s.SecretRef != "" {
		secret = "env:" + strings.TrimSuffix(strings.TrimPrefix(s.SecretRef, "${"), "}")
	}
	grants := s.Grants
	if grants == nil {
		grants = []store.SourceGrant{}
	}
	return connectorLine{ID: s.ID, Name: s.Name, Driver: s.Driver, Secret: secret, Grants: grants, UpdatedAt: s.UpdatedAt}
}

func (t *tool) connectorsOn() error {
	if t.admin.Connectors == nil {
		return usageError{errors.New("connectors are off in this configuration (connectors.enabled)")}
	}
	return nil
}

func (t *tool) sourceByName(ctx context.Context, name string) (*store.ConnectorSource, error) {
	s, err := t.st.Connectors().GetSourceByName(ctx, name)
	return s, notFound(err, "source", name)
}

func (t *tool) connectorsList(ctx context.Context) error {
	srcs, err := t.st.Connectors().ListSources(ctx)
	if err != nil {
		return err
	}
	lines := make([]connectorLine, len(srcs))
	for i := range srcs {
		lines[i] = connectorLineOf(&srcs[i])
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			_, _ = fmt.Fprintf(w, "%-20s %-10s secret %s; %s\n", l.Name, l.Driver, l.Secret, grantsWords(l.Grants))
		}
	})
}

func (t *tool) connectorShow(ctx context.Context, name string) error {
	s, err := t.sourceByName(ctx, name)
	if err != nil {
		return err
	}
	l := connectorLineOf(s)
	return t.print(l, func(w io.Writer) {
		_, _ = fmt.Fprintf(w, "%s (%s), secret %s, updated %s\n", l.Name, l.Driver, l.Secret, l.UpdatedAt.Format(time.RFC3339))
		for _, g := range l.Grants {
			_, _ = fmt.Fprintf(w, "  %s\n", grantWords(g))
		}
	})
}

func (t *tool) connectorDelete(ctx context.Context, name string) error {
	if err := t.connectorsOn(); err != nil {
		return err
	}
	s, err := t.sourceByName(ctx, name)
	if err != nil {
		return err
	}
	if err := t.admin.DeleteSource(ctx, t.actor, s.ID); err != nil {
		var inUse *store.InUseError
		if errors.As(err, &inUse) {
			return fmt.Errorf("%w: kept versions of %s read it", store.ErrConflict, strings.Join(inUse.Slugs, ", "))
		}
		return err
	}
	return t.done(map[string]any{"name": name, "deleted": true}, "source %s deleted", name)
}

func (t *tool) connectorsReseal(ctx context.Context) error {
	if err := t.connectorsOn(); err != nil {
		return err
	}
	n, err := t.admin.Reseal(ctx, t.actor)
	if err != nil {
		return err
	}
	return t.done(map[string]any{"resealed": n}, "%d source credentials sealed with the first of connectors.secrets; the others may now be removed", n)
}

// queryLine is one query decision as the toolbox prints it.
type queryLine struct {
	Drop      string    `json:"drop"`
	Source    string    `json:"source"`
	Hash      string    `json:"hash"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	SQL       string    `json:"sql"`
	DecidedAt time.Time `json:"decidedAt,omitzero"`
}

func (t *tool) queriesList(ctx context.Context, state, source string) error {
	if err := t.connectorsOn(); err != nil {
		return err
	}
	switch state {
	case "", store.QueryPending, store.QueryApproved, store.QueryDenied, store.QueryBlocked:
	default:
		return usagef("--state is pending, approved, denied or blocked, not %q", state)
	}
	opts := store.ApprovalListOptions{State: state, Limit: 100}
	if source != "" {
		s, err := t.sourceByName(ctx, source)
		if err != nil {
			return err
		}
		opts.SourceID = s.ID
	}
	lines := []queryLine{}
	for {
		page, err := t.admin.ListApprovals(ctx, opts)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			lines = append(lines, queryLine{Drop: r.DropSlug, Source: r.SourceName, Hash: r.SQLHash, Name: r.FirstName, State: r.State, Reason: r.Reason, SQL: r.SQL, DecidedAt: r.DecidedAt})
		}
		if page.NextCursor == "" {
			break
		}
		opts.Cursor = page.NextCursor
	}
	return t.print(lines, func(w io.Writer) {
		for _, l := range lines {
			reason := ""
			if l.Reason != "" {
				reason = ": " + l.Reason
			}
			_, _ = fmt.Fprintf(w, "%-20s %-16s %-9s %-20s %s%s\n", l.Drop, l.Source, l.State, l.Name, l.Hash, reason)
		}
		_, _ = fmt.Fprintf(w, "%d queries\n", len(lines))
	})
}

func (t *tool) queryDecide(ctx context.Context, slug, source, hash string, approve bool, reason string) error {
	if err := t.connectorsOn(); err != nil {
		return err
	}
	d, err := t.dropBySlug(ctx, slug)
	if err != nil {
		return err
	}
	s, err := t.sourceByName(ctx, source)
	if err != nil {
		return err
	}
	verb := "denied"
	if approve {
		verb = "approved"
		err = t.admin.Approve(ctx, t.actor, d.ID, s.ID, hash)
	} else {
		err = t.admin.Deny(ctx, t.actor, d.ID, s.ID, hash, reason)
	}
	if err != nil {
		if errors.Is(err, admin.ErrBlockedByGrants) {
			return fmt.Errorf("%w: the grant the query runs under no longer covers it; widen that grant, redeploy it under one that does, or deny it", store.ErrConflict)
		}
		return notFound(err, "query", hash)
	}
	return t.done(map[string]any{"drop": slug, "source": source, "hash": hash, "state": verb}, "query %s on %s from %s %s", hash, source, slug, verb)
}
