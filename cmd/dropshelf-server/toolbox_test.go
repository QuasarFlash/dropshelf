package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/store"
)

// TestMain points the container log at nothing, so that a test run inside a container, as root,
// does not write event lines into that container's own log. The one test about the container log
// points it at a file of its own.
func TestMain(m *testing.M) {
	containerLogPath = ""
	connector.RegisterGrantKind(connector.GrantKind{Name: "crew", Form: "crew:<name>", Describe: "a crew (crew)", Rank: 1, HasValue: true,
		Canonical: func(v string) (string, error) { return strings.TrimSpace(v), nil },
		Match:     func(w connector.Who, v string) bool { return slices.Contains(w.Groups, v) }})
	connector.RegisterPolicy(connector.Policy{Name: "held", Describe: "waits for an admin to approve each", Holds: true})
	os.Exit(m.Run())
}

// toolboxConfig writes a configuration on a Postgres schema of its own and seeds two members, one
// drop with a live version 1 and a ready version 2, and one token of bob's.
func toolboxConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := writeToolboxConfig(t, dir, lifecycletest.PostgresURL(t))
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	ctx := context.Background()
	require.NoError(t, st.Migrate(ctx))
	now := time.Now().UTC()
	days := 7
	expires := now.Add(7 * 24 * time.Hour)
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "ADMIN", Email: "admin@example.com", IsAdmin: true, CreatedAt: now, LastLoginAt: now}))
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "BOB", Email: "bob@example.com", CreatedAt: now, LastLoginAt: now}))
	require.NoError(t, st.Drops().Create(ctx, &store.Drop{Type: store.TypeSite, ID: "S1", Slug: "lunch", OwnerID: "BOB", Visibility: store.VisibilityPublic,
		RetentionDays: &days, ExpiresAt: &expires, CreatedAt: now, UpdatedAt: now}))
	v1 := &store.Deploy{ID: "D1", DropID: "S1", Status: store.DeployLive, FileCount: 1, TotalBytes: 2048, Source: "api", CreatedBy: "BOB", CreatedAt: now, FinishedAt: &now}
	require.NoError(t, st.Deploys().Create(ctx, v1))
	ok, err := st.Drops().SetCurrentDeploy(ctx, "S1", "D1", nil, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, st.Deploys().Create(ctx, &store.Deploy{ID: "D2", DropID: "S1", Status: store.DeployReady, BaseID: &v1.ID, FileCount: 1, TotalBytes: 4096, Source: "api", CreatedBy: "BOB", CreatedAt: now, FinishedAt: &now}))
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T1", UserID: "BOB", Name: "ci", TokenHash: "hash", Prefix: "abcdefgh", ExpiresAt: now.Add(time.Hour), CreatedAt: now}))
	return cfg
}

// writeToolboxConfig writes a configuration under dir whose database is dbURL, and does nothing to
// the database.
func writeToolboxConfig(t *testing.T, dir, dbURL string) string {
	t.Helper()
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte(`
server: { baseDomain: drop.localhost, publicBaseURL: http://drop.localhost:8080, spoolDir: `+dir+`/spool }
database: { driver: postgres, url: "`+dbURL+`" }
storage: { driver: fs, fs: { root: `+dir+`/blobs } }
cache: { dir: `+dir+`/cache }
auth: { provider: none }
log: { level: info, format: json }
visibility: { allowPrivate: true }
`), 0o600))
	return cfg
}

// events parses the JSON log lines on stderr and returns the event records among them.
func events(t *testing.T, stderr string) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(stderr))
	for sc.Scan() {
		var rec map[string]any
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec["msg"] != "event" {
			continue
		}
		out = append(out, rec)
	}
	return out
}

func TestToolboxListAndGet(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"list", "--config", cfg, "--json"}, &out, &errb), errb.String())
	var items []map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &items))
	require.Len(t, items, 1)
	require.Equal(t, "lunch", items[0]["slug"])
	require.Equal(t, "bob@example.com", items[0]["owner"])
	require.Equal(t, "7d", items[0]["retention"])
	require.EqualValues(t, 1, items[0]["liveVersion"])
	require.EqualValues(t, 2048, items[0]["liveBytes"])

	out.Reset()
	require.Equal(t, 0, run([]string{"get", "lunch", "--config", cfg}, &out, &errb))
	require.Contains(t, out.String(), "lunch")
	require.Contains(t, out.String(), "bob@example.com")
	out.Reset()
	require.Equal(t, 1, run([]string{"get", "nope", "--config", cfg}, &out, &errb))
	require.Contains(t, errb.String(), "not found")
}

func TestToolboxListFilters(t *testing.T) {
	cfg := toolboxConfig(t)
	count := func(args ...string) int {
		t.Helper()
		var out, errb bytes.Buffer
		require.Equal(t, 0, run(append([]string{"list", "--config", cfg, "--json"}, args...), &out, &errb), errb.String())
		var items []map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &items))
		return len(items)
	}
	require.Equal(t, 1, count("--owner", "bob@example.com"))
	require.Equal(t, 0, count("--owner", "admin@example.com"))
	require.Equal(t, 1, count("--expiring", "8d"))
	require.Equal(t, 0, count("--expiring", "6d"))
	require.Equal(t, 1, count("--larger", "2KB"))
	require.Equal(t, 0, count("--larger", "3KB"))

	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"list", "--larger", "lots", "--config", cfg}, &out, &errb), "a bad value is a usage error")
	require.Contains(t, errb.String(), "--larger")
	require.Equal(t, 1, run([]string{"list", "--owner", "nobody@example.com", "--config", cfg}, &out, &errb))
	require.Contains(t, errb.String(), "not found")
}

func TestToolboxDropsVersionsAndPublish(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"versions", "lunch", "--config", cfg, "--json"}, &out, &errb), errb.String())
	var versions []map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &versions))
	require.Len(t, versions, 2)
	live := map[float64]bool{}
	for _, v := range versions {
		live[v["version"].(float64)] = v["live"].(bool)
	}
	require.Equal(t, map[float64]bool{1: true, 2: false}, live)

	out.Reset()
	require.Equal(t, 0, run([]string{"publish", "lunch", "v2", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "now serves v2")
	errb.Reset()
	require.Equal(t, 4, run([]string{"publish", "lunch", "2", "--config", cfg}, &out, &errb), "already live is a conflict")
	require.Contains(t, errb.String(), "already live")
	errb.Reset()
	require.Equal(t, 1, run([]string{"publish", "lunch", "9", "--config", cfg}, &out, &errb))
	require.Contains(t, errb.String(), "no version 9")
	require.Equal(t, 2, run([]string{"publish", "lunch", "latest", "--config", cfg}, &out, &errb))
}

func TestToolboxDropsRetentionAndVisibility(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"retention", "lunch", "forever", "--config", cfg}, &out, &errb), errb.String())
	errb.Reset()
	require.Equal(t, 0, run([]string{"visibility", "lunch", "private", "--config", cfg}, &out, &errb), errb.String())
	errb.Reset()
	require.Equal(t, 2, run([]string{"visibility", "lunch", "friends", "--config", cfg}, &out, &errb), "a word that is none of the three is refused")
	require.Contains(t, errb.String(), "public, restricted or private")
	errb.Reset()
	require.Equal(t, 0, run([]string{"visibility", "lunch", "restricted", "--config", cfg}, &out, &errb), errb.String())
	out.Reset()
	require.Equal(t, 0, run([]string{"get", "lunch", "--config", cfg, "--json"}, &out, &errb))
	var drop map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &drop))
	require.Equal(t, "forever", drop["retention"])
	require.Equal(t, "restricted", drop["visibility"])

	errb.Reset()
	require.Equal(t, 2, run([]string{"retention", "lunch", "pinned", "--config", cfg}, &out, &errb), "the old word is not a policy")
	require.Contains(t, errb.String(), `renamed to "forever"`)
	require.Equal(t, 2, run([]string{"visibility", "lunch", "secret", "--config", cfg}, &out, &errb), "not a visibility")
	require.Equal(t, 1, run([]string{"visibility", "nope", "public", "--config", cfg}, &out, &errb))
}

func TestToolboxRemovesArchivedDrop(t *testing.T) {
	cfg := toolboxConfig(t)
	st := openToolboxStore(t, cfg)
	ctx := t.Context()
	now := time.Now().UTC()
	require.NoError(t, st.Tx(ctx, func(tx store.Store) error {
		return tx.Drops().SetArchive(ctx, "S1", &now, nil, nil, 6144, now)
	}))
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"rm", "lunch", "--config", cfg}, &out, &errb))
	d, err := st.Drops().Reserved(ctx, "lunch")
	require.NoError(t, err)
	require.NotNil(t, d.ArchivedAt)
	errb.Reset()
	require.Equal(t, 0, run([]string{"rm", "lunch", "--yes", "--config", cfg}, &out, &errb), errb.String())
	_, err = st.Drops().Reserved(ctx, "lunch")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestToolboxUsersDisableIsTheServiceRule(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 4, run([]string{"users", "disable", "admin@example.com", "--config", cfg}, &out, &errb), "the last admin is a conflict")
	require.Contains(t, errb.String(), "last enabled admin")
	errb.Reset()
	require.Equal(t, 0, run([]string{"users", "disable", "bob@example.com", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "within 30 seconds", "the toolbox states the cross-replica bound")
	require.Contains(t, out.String(), "every drop host", "and that drop hosts are held to it too")
	require.NotContains(t, out.String(), "half the session", "the old drop-host bound is gone")
	require.Equal(t, 0, run([]string{"users", "enable", "bob@example.com", "--config", cfg}, &out, &errb))
	require.Equal(t, 0, run([]string{"transfer", "lunch", "admin@example.com", "--config", cfg}, &out, &errb))
	require.Equal(t, 0, run([]string{"rm", "lunch", "--yes", "--config", cfg}, &out, &errb))
	require.Equal(t, 1, run([]string{"rm", "lunch", "--yes", "--config", cfg}, &out, &errb), "gone now")
	require.Equal(t, 1, run([]string{"users", "disable", "nobody@example.com", "--config", cfg}, &out, &errb))
}

func TestToolboxUsersListAndTransfer(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"users", "list", "--config", cfg, "--json"}, &out, &errb), errb.String())
	var users []map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &users))
	byEmail := map[string]map[string]any{}
	for _, u := range users {
		byEmail[u["email"].(string)] = u
	}
	require.Len(t, byEmail, 2)
	require.Equal(t, true, byEmail["admin@example.com"]["admin"])
	require.EqualValues(t, 1, byEmail["bob@example.com"]["drops"])
	require.EqualValues(t, 2048, byEmail["bob@example.com"]["liveBytes"])

	out.Reset()
	require.Equal(t, 0, run([]string{"users", "transfer", "bob@example.com", "admin@example.com", "--config", cfg, "--json"}, &out, &errb), errb.String())
	var moved []string
	require.NoError(t, json.Unmarshal(out.Bytes(), &moved))
	require.Equal(t, []string{"lunch"}, moved)
	out.Reset()
	require.Equal(t, 0, run([]string{"users", "transfer", "bob@example.com", "admin@example.com", "--config", cfg, "--json"}, &out, &errb))
	require.Equal(t, "[]\n", out.String(), "nothing left to move is an empty list, not null")
	require.Equal(t, 2, run([]string{"users", "transfer", "admin@example.com", "admin@example.com", "--config", cfg}, &out, &errb), "same owner")
}

func TestToolboxTokens(t *testing.T) {
	cfg := toolboxConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"tokens", "list", "--config", cfg, "--json"}, &out, &errb), errb.String())
	require.NotContains(t, out.String(), "hash", "the token hash is not the toolbox's to print")
	var toks []map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &toks))
	require.Len(t, toks, 1)
	require.Equal(t, "T1", toks[0]["id"])
	require.Equal(t, "bob@example.com", toks[0]["user"])

	out.Reset()
	require.Equal(t, 0, run([]string{"tokens", "list", "--user", "admin@example.com", "--config", cfg, "--json"}, &out, &errb))
	require.Equal(t, "[]\n", out.String())

	require.Equal(t, 0, run([]string{"tokens", "revoke", "T1", "--config", cfg}, &out, &errb), errb.String())
	errb.Reset()
	require.Equal(t, 1, run([]string{"tokens", "revoke", "T1", "--config", cfg}, &out, &errb), "gone now")
	require.Contains(t, errb.String(), "not found")
}

// Every write verb is one event line, and from the toolbox it is the operator's, from the cli, on
// this host (design 2026-09-25 section 6.2). Each verb runs on a fixture of its own, after only the
// setup it needs, so one verb's write cannot be what another's case depends on.
func TestToolboxEveryWriteIsAnOperatorEvent(t *testing.T) {
	host, err := os.Hostname()
	require.NoError(t, err)
	for _, c := range []struct {
		setup []string
		args  []string
		name  string
	}{
		{nil, []string{"publish", "lunch", "2"}, "drop.publish"},
		{nil, []string{"retention", "lunch", "3d"}, "drop.retention"},
		{nil, []string{"visibility", "lunch", "restricted"}, "drop.visibility"},
		{nil, []string{"transfer", "lunch", "admin@example.com"}, "drop.transfer"},
		{nil, []string{"rm", "lunch", "--yes"}, "admin.force_delete"},
		{nil, []string{"users", "transfer", "bob@example.com", "admin@example.com"}, "drop.transfer"},
		{nil, []string{"users", "disable", "bob@example.com"}, "user.disable"},
		{[]string{"users", "disable", "bob@example.com"}, []string{"users", "enable", "bob@example.com"}, "user.enable"},
		{nil, []string{"tokens", "revoke", "T1"}, "token.revoke"},
	} {
		t.Run(strings.Join(c.args[:2], " "), func(t *testing.T) {
			cfg := toolboxConfig(t)
			var out, errb bytes.Buffer
			if c.setup != nil {
				require.Equal(t, 0, run(append(c.setup, "--config", cfg), &out, &errb), errb.String())
				errb.Reset()
			}
			require.Equal(t, 0, run(append(c.args, "--config", cfg), &out, &errb), errb.String())
			evs := events(t, errb.String())
			require.Len(t, evs, 1, errb.String())
			ev := evs[0]
			require.Equal(t, c.name, ev["event"])
			require.Equal(t, "operator", ev["actor_kind"])
			require.Equal(t, "cli", ev["source"])
			require.NotContains(t, ev, "actor", "an operator has no user id")
			details, _ := ev["details"].(map[string]any)
			require.Equal(t, host, details["host"])
		})
	}
}

// A toolbox event line goes to the container log as well as to the terminal, because kubectl exec
// gives the toolbox streams of its own and the container log is where every other event line is.
// When the container log cannot be opened the terminal copy is the only one and the verb goes on.
func TestToolboxEventLinesAlsoGoToTheContainerLog(t *testing.T) {
	defer func(p string) { containerLogPath = p }(containerLogPath)
	for _, c := range []struct {
		name     string
		writable bool
	}{{"writable", true}, {"not writable", false}} {
		t.Run(c.name, func(t *testing.T) {
			cfg := toolboxConfig(t)
			dir := t.TempDir()
			containerLogPath = filepath.Join(dir, "missing", "fd2")
			if c.writable {
				containerLogPath = filepath.Join(dir, "fd2")
				// PID 1's standard error already has the server's lines on it, which the toolbox's
				// have to follow rather than overwrite.
				require.NoError(t, os.WriteFile(containerLogPath, []byte("{\"msg\":\"server line\"}\n"), 0o600))
			}
			var out, errb bytes.Buffer
			require.Equal(t, 0, run([]string{"tokens", "revoke", "T1", "--config", cfg}, &out, &errb), errb.String())
			terminal := events(t, errb.String())
			require.Len(t, terminal, 1, "the terminal keeps its copy either way")
			require.Equal(t, "token.revoke", terminal[0]["event"])

			got, err := os.ReadFile(containerLogPath)
			if !c.writable {
				require.ErrorIs(t, err, os.ErrNotExist, "nothing is created where the container log is not")
				return
			}
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(string(got), "{\"msg\":\"server line\"}\n"), "appended, not overwritten")
			logged := events(t, string(got))
			require.Equal(t, terminal, logged, "the container log has the same record")
		})
	}
}

// errRead is a database read failing, as a dropped connection does.
var errRead = errors.New("read failed: connection reset")

// failingReads is a store whose user and deploy reads by id fail, the two reads a drop line is
// filled in from.
type failingReads struct {
	store.Store
	users, deploys bool
}

func (s failingReads) Users() store.UserRepo {
	if s.users {
		return failingUsers{s.Store.Users()}
	}
	return s.Store.Users()
}

func (s failingReads) Deploys() store.DeployRepo {
	if s.deploys {
		return failingDeploys{s.Store.Deploys()}
	}
	return s.Store.Deploys()
}

type failingUsers struct{ store.UserRepo }

func (failingUsers) Get(context.Context, string) (*store.User, error) { return nil, errRead }

type failingDeploys struct{ store.DeployRepo }

func (failingDeploys) Get(context.Context, string) (*store.Deploy, error) { return nil, errRead }

// withStore hands the toolbox st wrapped by wrap for the rest of the test.
func withStore(t *testing.T, wrap func(store.Store) store.Store) {
	t.Helper()
	prev := openStore
	openStore = func(c *config.Config) (store.Store, error) {
		st, err := prev(c)
		if err != nil {
			return nil, err
		}
		return wrap(st), nil
	}
	t.Cleanup(func() { openStore = prev })
}

// A drop line whose owner or live deploy cannot be read is a failure, not a line with the owner's
// id or no live version in it: output that reads as a fact while the database is failing misleads
// the operator reading it.
func TestToolboxDropLinesFailWhenTheirReadsFail(t *testing.T) {
	for _, c := range []struct {
		name           string
		users, deploys bool
		want           string
	}{
		{"owner", true, false, "reading its owner BOB"},
		{"live deploy", false, true, "reading its live deploy D1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := toolboxConfig(t)
			withStore(t, func(st store.Store) store.Store { return failingReads{Store: st, users: c.users, deploys: c.deploys} })
			for _, args := range [][]string{{"list"}, {"list", "--json"}, {"get", "lunch"}, {"get", "lunch", "--json"}} {
				var out, errb bytes.Buffer
				require.Equal(t, 1, run(append(args, "--config", cfg), &out, &errb), "%v", args)
				require.Empty(t, out.String(), "%v prints nothing it could not read", args)
				require.Contains(t, errb.String(), c.want, "%v", args)
				require.Contains(t, errb.String(), errRead.Error(), "%v", args)
			}
		})
	}
}

func TestToolboxUsage(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"users"}, &out, &errb))
	require.Contains(t, errb.String(), "usage: dropshelf-server list")
	require.Equal(t, 2, run([]string{"rm", "lunch"}, &out, &errb), "rm without --yes is a usage error, not a prompt")
	require.Equal(t, 2, run([]string{"bogus"}, &out, &errb), "an unknown verb")
	require.Equal(t, 2, run([]string{"users", "disable"}, &out, &errb), "a missing argument")
	require.Equal(t, 2, run([]string{"users", "disable", "a@example.com", "b@example.com"}, &out, &errb), "an extra argument")
	require.Equal(t, 2, run([]string{"tokens", "list", "--nope"}, &out, &errb), "an unknown flag")
	errb.Reset()
	require.Equal(t, 2, run([]string{"get", "lunch", "--owner", "bob@example.com"}, &out, &errb), "a flag the verb does not take")
	require.Contains(t, errb.String(), "--owner")
	require.Equal(t, 2, run([]string{"transfer", "lunch", "bob@example.com", "--yes"}, &out, &errb), "--yes belongs to rm")
	require.Equal(t, 1, run([]string{"list", "--config", filepath.Join(t.TempDir(), "missing.yaml")}, &out, &errb), "a config error is a failure")
}

func TestToolboxRefusesADatabaseWithNoTables(t *testing.T) {
	dir := t.TempDir()
	cfg := writeToolboxConfig(t, dir, lifecycletest.PostgresBare(t))
	db := redactedURL(t, cfg)
	var out, errb bytes.Buffer
	require.Equal(t, 1, run([]string{"tokens", "list", "--config", cfg}, &out, &errb))
	require.Empty(t, out.String())
	require.Equal(t, "the database at "+db+" has no dropshelf tables: start the server once, or run: dropshelf-server migrate --config "+cfg+"\n", errb.String())
}

// olderSchema is a configuration on a schema with only the first applied migrations applied, and
// the number of migrations the driver embeds.
func olderSchema(t *testing.T, dir string, applied int) (cfg string, known int) {
	t.Helper()
	u, known := lifecycletest.PostgresMigratedTo(t, applied)
	return writeToolboxConfig(t, dir, u), known
}

// redactedURL is the database URL as the toolbox prints it, which is what the server logs at
// startup.
func redactedURL(t *testing.T, cfgPath string) string {
	t.Helper()
	c, err := config.Load(cfgPath, os.LookupEnv)
	require.NoError(t, err)
	return c.Redacted().Database.URL
}

// A database behind the binary is one whose server has not started on the new release yet: a verb
// could read a column that is not there, or write a row the old schema cannot hold. So it is
// refused, and so is one whose migrations table was made with nothing recorded in it.
func TestToolboxRefusesADatabaseBehindTheBinary(t *testing.T) {
	dir := t.TempDir()
	cfg, known := olderSchema(t, dir, 0)
	db := redactedURL(t, cfg)
	var out, errb bytes.Buffer
	require.Equal(t, 1, run([]string{"list", "--config", cfg}, &out, &errb))
	require.Empty(t, out.String())
	require.Equal(t, "the database at "+db+" has no dropshelf tables: start the server once, or run: dropshelf-server migrate --config "+cfg+"\n", errb.String(),
		"an empty schema_migrations table is no schema")

	// A database part way through needs a second migration to exist. Until one does, the refusal is
	// checked on schemaError, the function run calls with the same two numbers.
	if known < 2 {
		c, err := config.Load(cfg, os.LookupEnv)
		require.NoError(t, err)
		require.EqualError(t, schemaError(c, cfg, 1, 2), fmt.Sprintf(
			"the database at %s is at migration 1 and this binary expects 2: start the new server, or run: dropshelf-server migrate --config %s", db, cfg))
		return
	}
	dir = t.TempDir()
	cfg, _ = olderSchema(t, dir, known-1)
	db = redactedURL(t, cfg)
	out.Reset()
	errb.Reset()
	require.Equal(t, 1, run([]string{"users", "list", "--config", cfg}, &out, &errb))
	require.Empty(t, out.String())
	require.Equal(t, fmt.Sprintf("the database at %s is at migration %d and this binary expects %d: start the new server, or run: dropshelf-server migrate --config %s\n",
		db, known-1, known, cfg), errb.String())
}

// A database ahead of the binary is an older toolbox beside a newer server, which the N-1 rule of
// the upgrade page (https://dropshelf.ai/docs/self-host/operate/upgrade) covers, because every migration is compatible with the binary
// before it.
func TestToolboxAcceptsADatabaseAheadOfTheBinary(t *testing.T) {
	cfg := toolboxConfig(t)
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	_, known, err := st.SchemaVersion(context.Background())
	require.NoError(t, err)
	require.NoError(t, st.Close())
	raw, err := sql.Open("pgx", c.Database.URL)
	require.NoError(t, err)
	defer func() { require.NoError(t, raw.Close()) }()
	_, err = raw.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES ($1, now())`, known+1)
	require.NoError(t, err)

	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"list", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "lunch")
}

// The database URL goes into the message, and a Postgres URL can carry a password in its user
// information or its query: neither is printed.
func TestSchemaErrorRedactsTheDatabasePassword(t *testing.T) {
	c := &config.Config{}
	c.Database.Driver = "postgres"
	c.Database.URL = "postgres://dropshelf:hunter2@db:5432/dropshelf?sslmode=require&sslpassword=hunter3"
	for _, err := range []error{schemaError(c, "/etc/dropshelf/config.yaml", 0, 8), schemaError(c, "/etc/dropshelf/config.yaml", 7, 8)} {
		require.Error(t, err)
		require.NotContains(t, err.Error(), "hunter2")
		require.NotContains(t, err.Error(), "hunter3")
		require.Contains(t, err.Error(), "the database at postgres://dropshelf:[redacted]@db:5432/dropshelf?")
		require.Contains(t, err.Error(), "run: dropshelf-server migrate --config /etc/dropshelf/config.yaml")
	}
	require.NoError(t, schemaError(c, "", 8, 8), "a database at the binary's migration")
	require.NoError(t, schemaError(c, "", 9, 8), "a database ahead of the binary")
	require.True(t, strings.HasSuffix(schemaError(c, "", 0, 8).Error(), "run: dropshelf-server migrate"), "no --config to repeat when none was given")
}

func TestTheOldSitesNounIsGone(t *testing.T) {
	var out, errb bytes.Buffer
	require.Equal(t, 2, run([]string{"sites", "list"}, &out, &errb), "usage error: there is no sites noun")
	require.Contains(t, errb.String(), `unknown command "sites"`)
	require.Contains(t, errb.String(), "dropshelf-server list", "an operator following an old runbook is pointed at the new verbs")
}

func TestToolboxListFiltersByType(t *testing.T) {
	cfg := toolboxConfig(t)
	count := func(args ...string) int {
		t.Helper()
		var out, errb bytes.Buffer
		require.Equal(t, 0, run(append([]string{"list", "--config", cfg, "--json"}, args...), &out, &errb), errb.String())
		var items []map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &items))
		return len(items)
	}
	require.Equal(t, 1, count("--type", "site"))
	require.Equal(t, 0, count("--type", "bogus"), "a type with no drops lists nothing")
	require.Equal(t, 1, count(), "no type lists all drops")
}

// TestEveryDropVerbIsACommand keeps main's dispatch and the toolbox's table one list: a one-word verb
// in the table that main does not route would answer unknown command.
func TestEveryDropVerbIsACommand(t *testing.T) {
	for name := range toolVerbs {
		if strings.Contains(name, " ") {
			continue
		}
		var out, errb bytes.Buffer
		run([]string{name}, &out, &errb)
		require.NotContains(t, errb.String(), "unknown command", name)
	}
}

func TestToolboxUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"users", "bogus"}, {"rm"}, {"get", "x", "--type", "site"}, {"users", "list", "--type", "site"}} {
		var out, errb bytes.Buffer
		require.Equal(t, 2, run(args, &out, &errb), "%v", args)
	}
}

// backfill-names fills the NULL name and description of every live drop from its page, once, the
// way a new version would (design 2026-10-18 section 11). It is safe to run twice.
func TestToolboxBackfillNames(t *testing.T) {
	cfg := toolboxConfig(t)
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	ctx := context.Background()
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	bl, err := server.OpenBlob(ctx, c)
	require.NoError(t, err)
	now := time.Now().UTC()
	// lunch (S1, live D1) has a page with a title and no name yet; named (S2) was named by hand; bare
	// (S3) has a live version without an index.html.
	page := `<html><head><title>Lunch vote</title><meta name="description" content="Where we eat"></head></html>`
	require.NoError(t, bl.Put(ctx, deploy.ObjectKey("S1", "D1", "index.html"), strings.NewReader(page), int64(len(page)), blob.PutOptions{ContentType: "text/html"}))
	name := "Kept"
	require.NoError(t, st.Drops().Create(ctx, &store.Drop{Type: store.TypeSite, ID: "S2", Slug: "named", OwnerID: "BOB", Visibility: store.VisibilityPublic, Name: &name, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, st.Deploys().Create(ctx, &store.Deploy{ID: "D3", DropID: "S2", Status: store.DeployLive, Source: "api", CreatedBy: "BOB", CreatedAt: now, FinishedAt: &now}))
	ok, err := st.Drops().SetCurrentDeploy(ctx, "S2", "D3", nil, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, bl.Put(ctx, deploy.ObjectKey("S2", "D3", "index.html"), strings.NewReader(page), int64(len(page)), blob.PutOptions{ContentType: "text/html"}))
	require.NoError(t, st.Drops().Create(ctx, &store.Drop{Type: store.TypeSite, ID: "S3", Slug: "bare", OwnerID: "BOB", Visibility: store.VisibilityPublic, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, st.Deploys().Create(ctx, &store.Deploy{ID: "D4", DropID: "S3", Status: store.DeployLive, Source: "api", CreatedBy: "BOB", CreatedAt: now, FinishedAt: &now}))
	ok, err = st.Drops().SetCurrentDeploy(ctx, "S3", "D4", nil, now)
	require.NoError(t, err)
	require.True(t, ok)

	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"backfill-names", "--config", cfg, "--dry-run"}, &out, &errb), errb.String())
	require.Contains(t, out.String(), `lunch: name "Lunch vote", description "Where we eat"`)
	require.Contains(t, out.String(), `named: name "", description "Where we eat"`, "a named drop still gets the description it lacks")
	require.Contains(t, out.String(), "2 drops would be updated")
	got, err := st.Drops().Get(ctx, "S1")
	require.NoError(t, err)
	require.Nil(t, got.Name, "a dry run writes nothing")

	out.Reset()
	require.Equal(t, 0, run([]string{"backfill-names", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), `lunch: name "Lunch vote", description "Where we eat"`)
	require.NotContains(t, out.String(), "bare:", "no page, nothing to fill")
	require.Contains(t, out.String(), "2 drops updated")
	got, err = st.Drops().Get(ctx, "S1")
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *got.Name)
	require.Equal(t, "Where we eat", *got.Description)
	got, err = st.Drops().Get(ctx, "S2")
	require.NoError(t, err)
	require.Equal(t, "Kept", *got.Name)
	require.Equal(t, "Where we eat", *got.Description, "the description was NULL and the page had one")

	out.Reset()
	require.Equal(t, 0, run([]string{"backfill-names", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "0 drops updated")
}

// connectorsConfig is toolboxConfig with connectors on and one source, sales, sealed under the old
// key and still opened by it.
func connectorsConfig(t *testing.T) string {
	t.Helper()
	cfg := toolboxConfig(t)
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("connectors: { enabled: true, secrets: [\"newnewnewnewnewnewnewnewnewnewne\", \"0123456789abcdef0123456789abcdef\"] }\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	old, err := connector.NewSealer([]string{"0123456789abcdef0123456789abcdef"})
	require.NoError(t, err)
	sealed, err := old.Seal([]byte("pw"))
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, st.Connectors().CreateSource(context.Background(), &store.ConnectorSource{ID: "SRC", Name: "sales", Kind: "sql", Driver: "postgres",
		Config: []byte(`{"host":"db","database":"w","user":"r"}`), SecretSealed: sealed,
		Grants:       []store.SourceGrant{{Kind: "crew", Value: "sales", All: true}, {Kind: store.GrantEmail, Value: "kari@example.com", Scope: []store.ScopeEntry{{Schema: "marketing"}, {Schema: "sales", Table: "revenue"}}}},
		CacheDefault: time.Minute, CacheMin: time.Minute, Timeout: time.Second,
		MaxRows: 1, MaxBytes: 1, MaxConcurrent: 1, CreatedBy: "ADMIN", CreatedAt: now, UpdatedAt: now}))
	return cfg
}

func TestToolboxConnectors(t *testing.T) {
	cfg := connectorsConfig(t)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"connectors", "list", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "sales")
	require.Contains(t, out.String(), "postgres")
	require.NotContains(t, out.String(), "pw")
	require.Contains(t, out.String(), "crew:sales all", "each grant with its kind, value and scope")
	require.Contains(t, out.String(), "email:kari@example.com 2 entries")
	out.Reset()
	require.Equal(t, 0, run([]string{"connectors", "show", "sales", "--json", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), `"secret":"set"`)
	require.Contains(t, out.String(), `"grants":[`)
	require.Contains(t, out.String(), `"kari@example.com"`)
	out.Reset()
	require.Equal(t, 0, run([]string{"connectors", "show", "sales", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "crew:sales all")
	require.Contains(t, out.String(), "email:kari@example.com 2 entries")
	out.Reset()
	require.Equal(t, 0, run([]string{"connectors", "reseal", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "1 source")
	require.Equal(t, "connector.secrets.reseal", events(t, errb.String())[0]["event"])
	out.Reset()
	require.Equal(t, 0, run([]string{"connectors", "delete", "sales", "--config", cfg}, &out, &errb), errb.String())
	require.Equal(t, 1, run([]string{"connectors", "show", "sales", "--config", cfg}, &out, &errb), "gone")
}

// pendingQuery gives the connectors configuration's source one pending query from lunch's live
// version, as a deploy to a held source leaves it.
func pendingQuery(t *testing.T, cfg string) {
	t.Helper()
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	ctx := context.Background()
	require.NoError(t, st.Connectors().PutDeployQueries(ctx, "D1", []store.DropQuery{{DeployID: "D1", Name: "totals", SourceID: "SRC",
		SQL: "SELECT 1", SQLHash: "H1", Params: []byte(`[]`), Columns: []byte(`[]`)}}))
	_, err = st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: "S1", SourceID: "SRC", SQLHash: "H1", State: store.QueryPending, FirstName: "totals"})
	require.NoError(t, err)
}

func TestToolboxQueries(t *testing.T) {
	cfg := connectorsConfig(t)
	pendingQuery(t, cfg)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"queries", "list", "--state", "pending", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "lunch")
	require.Contains(t, out.String(), "sales")
	require.Contains(t, out.String(), "totals")
	require.Contains(t, out.String(), "H1")
	out.Reset()
	require.Equal(t, 0, run([]string{"queries", "list", "--state", "approved", "--json", "--config", cfg}, &out, &errb), errb.String())
	require.JSONEq(t, `[]`, out.String(), "the state filter applies")

	out.Reset()
	errb.Reset()
	require.Equal(t, 0, run([]string{"queries", "deny", "lunch", "sales", "H1", "--reason", "reads salaries", "--config", cfg}, &out, &errb), errb.String())
	ev := events(t, errb.String())[0]
	require.Equal(t, "query.deny", ev["event"])
	require.Equal(t, "operator", ev["actor_kind"], "an operator decides, through the admin service")
	out.Reset()
	require.Equal(t, 0, run([]string{"queries", "list", "--state", "denied", "--json", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, out.String(), "reads salaries")

	out.Reset()
	errb.Reset()
	require.Equal(t, 0, run([]string{"queries", "approve", "lunch", "sales", "H1", "--config", cfg}, &out, &errb), errb.String())
	require.Equal(t, "query.approve", events(t, errb.String())[0]["event"])
	require.Equal(t, 1, run([]string{"queries", "approve", "lunch", "sales", "nope", "--config", cfg}, &out, &errb), "an unknown query")
	require.Equal(t, 2, run([]string{"queries", "approve", "lunch", "sales", "H1", "--reason", "x", "--config", cfg}, &out, &errb), "approve takes no reason")
}

// restrictedQuery binds lunch's live version 1 and its ready version 2 to kari's grant, made
// restricted-only, as a deploy to a restricted drop leaves them.
func restrictedQuery(t *testing.T, cfg string) {
	t.Helper()
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	ctx := context.Background()
	kari := store.SourceGrant{ID: "G1", Kind: store.GrantEmail, Value: "kari@example.com", All: true, Visibility: store.GrantVisibilityRestricted}
	_, err = st.Connectors().SetGrants(ctx, "SRC", []store.SourceGrant{kari}, 0)
	require.NoError(t, err)
	for _, dep := range []string{"D1", "D2"} {
		require.NoError(t, st.Connectors().PutDeployQueries(ctx, dep, []store.DropQuery{{DeployID: dep, Name: "totals", SourceID: "SRC",
			SQL: "SELECT 1", SQLHash: "H1", Params: []byte(`[]`), Columns: []byte(`[]`), Relations: []byte(`[]`), Named: []byte(`[]`),
			BoundTo: []store.GrantRef{store.RefOf(kari)}}}))
	}
	_, err = st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: "S1", SourceID: "SRC", SQLHash: "H1", State: store.QueryApproved, FirstName: "totals"})
	require.NoError(t, err)
}

// An operator's visibility and publish keep the grant rules the API keeps: a drop whose live
// version runs under a restricted-only grant is not made public, and such a version is not
// published to a public drop (final review, Fable 1).
func TestToolboxKeepsTheRestrictedGrantRule(t *testing.T) {
	cfg := connectorsConfig(t)
	restrictedQuery(t, cfg)
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"visibility", "lunch", "restricted", "--config", cfg}, &out, &errb), errb.String())
	errb.Reset()
	require.Equal(t, 4, run([]string{"visibility", "lunch", "public", "--config", cfg}, &out, &errb), "a conflict")
	require.Contains(t, errb.String(), "restricted or private drops may use")

	// Back to public by the store, as before the rule: publishing the restricted version is refused.
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	require.NoError(t, st.Drops().SetVisibility(context.Background(), "S1", store.VisibilityPublic, time.Now()))
	require.NoError(t, st.Close())
	errb.Reset()
	require.Equal(t, 4, run([]string{"publish", "lunch", "2", "--config", cfg}, &out, &errb), errb.String())
	require.Contains(t, errb.String(), "restricted or private drops only")
}

// TestPublishForce: an operator's publish is held to the publish check, and --force replaces what
// was published since (design 2026-11-11 section 6.6).
func TestPublishForce(t *testing.T) {
	cfg := toolboxConfig(t)
	ctx := context.Background()
	st := openToolboxStore(t, cfg)
	now := time.Now().UTC()
	v1 := "D1"
	require.NoError(t, st.Deploys().Create(ctx, &store.Deploy{ID: "D3", DropID: "S1", Status: store.DeployReady, BaseID: &v1, FileCount: 1, TotalBytes: 1, Source: "api", CreatedBy: "BOB", CreatedAt: now, FinishedAt: &now}))
	var out, errb bytes.Buffer
	require.Equal(t, 0, run([]string{"publish", "lunch", "v2", "--config", cfg}, &out, &errb), errb.String())
	errb.Reset()
	require.Equal(t, 4, run([]string{"publish", "lunch", "v3", "--config", cfg}, &out, &errb), "v3 was started on v1, and v2 is live now: a conflict")
	require.Contains(t, errb.String(), "was published after this version was started")
	errb.Reset()
	require.Equal(t, 0, run([]string{"publish", "lunch", "v3", "--force", "--config", cfg}, &out, &errb), errb.String())
}

// openToolboxStore opens the store a toolbox config names, closed when the test ends.
func openToolboxStore(t *testing.T, cfg string) store.Store {
	t.Helper()
	c, err := config.Load(cfg, os.LookupEnv)
	require.NoError(t, err)
	st, err := server.OpenStore(c)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}
