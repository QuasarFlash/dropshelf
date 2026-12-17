package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
	"github.com/dropshelf/dropshelf/internal/client"
)

// tenv is one person's machine for the CLI: a folder, a configuration directory, stdio, a clock.
type tenv struct {
	t        *testing.T
	out, err bytes.Buffer
	stdin    string
	vars     map[string]string
	dir      string
	creds    *FileStore
	// credStore, when set, is the store a run gets instead of creds.
	credStore CredStore
	now       time.Time
	terminal  bool
	browser   func(string) error
	http      *http.Client // nil for Go's default; the real server's tests route every host to it
	version   string       // the build's version; "test" when empty
	// executable is the path the running CLI was started from, for upgrade.
	executable string
	// secret reads a line without echo, as a terminal does for a token; nil leaves Env's unset.
	secret func() (string, error)
	// programs are the commands on this machine's PATH, by name; nil is none, so a test never sees
	// the real machine's agents. root makes the run's effective user root.
	programs map[string]bool
	root     bool
	// waits are the waits a run asked for. None of them is waited.
	waits []time.Duration
}

func newTEnv(t *testing.T) *tenv {
	t.Helper()
	cfg := t.TempDir()
	// A home of its own and an empty PATH: no test reads or writes the developer's agent skills.
	home := t.TempDir()
	e := &tenv{t: t, vars: map[string]string{"XDG_CONFIG_HOME": cfg, "HOME": home, "USERPROFILE": home}, dir: t.TempDir(), programs: map[string]bool{},
		creds: &FileStore{Path: filepath.Join(cfg, "dropshelf", "credentials.json")}, now: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)}
	// The browser follows the authorization server's redirect to the CLI's loopback callback.
	e.browser = func(u string) error {
		res, err := http.Get(u)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, res.Body)
		return res.Body.Close()
	}
	return e
}

// run runs one command line and answers its exit code; out and err hold what it printed.
func (e *tenv) run(args ...string) int {
	e.t.Helper()
	e.out.Reset()
	e.err.Reset()
	return Run(context.Background(), e.envFor(), args)
}

// store is the credential store a run gets: credStore when a test set one, else the file store.
func (e *tenv) store() CredStore {
	if e.credStore != nil {
		return e.credStore
	}
	return e.creds
}

// envFor is the Env a run gets, so a test can also call an app's methods directly.
func (e *tenv) envFor() Env {
	return Env{Stdout: &e.out, Stderr: &e.err, Stdin: strings.NewReader(e.stdin), Dir: e.dir,
		Getenv: func(k string) string { return e.vars[k] }, IsTerminal: e.terminal, OpenBrowser: e.browser, Creds: e.store(),
		Now: func() time.Time { return e.now }, Version: e.buildVersion(), Commit: "abc1234", HTTP: e.http,
		Executable: func() (string, error) { return e.executable, nil }, ReadSecret: e.secret,
		LookPath: func(name string) (string, error) {
			if e.programs[name] {
				return "/usr/local/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		},
		Euid: func() int {
			if e.root {
				return 0
			}
			return 1000
		},
		After: func(d time.Duration) <-chan time.Time {
			e.waits = append(e.waits, d)
			now := make(chan time.Time, 1)
			now <- e.now
			return now
		}}
}

func (e *tenv) buildVersion() string {
	if e.version == "" {
		return "test"
	}
	return e.version
}

// signedIn stores a personal access token for the fake instance, as login --token would.
func (e *tenv) signedIn(s *clitest.Server) {
	e.t.Helper()
	e.stdin = "pat-alice\n"
	require.Equal(e.t, ExitOK, e.run("login", s.URL, "--token"), e.err.String())
	e.stdin = ""
}

func TestLoginExchangesTheCodeOnTheLoopback(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("login", s.URL), e.err.String())
	require.Contains(t, e.out.String(), "Signed in to "+s.URL+" as Alice <alice@example.com>")
	c, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, "at-1", c.AccessToken)
	require.Equal(t, "rt-1", c.RefreshToken)
	require.Equal(t, e.now.Add(time.Hour), c.ExpiresAt)
	for _, u := range s.SawURLs() {
		require.NotContains(t, u, "at-1", "a token never travels in a URL")
		require.NotContains(t, u, "rt-1")
	}
}

func TestLoginRefusesAStateMismatch(t *testing.T) {
	s := clitest.New(t)
	s.StateOverride = "forged"
	e := newTEnv(t)
	defer func(d time.Duration) { loginTimeout = d }(loginTimeout)
	loginTimeout = time.Second
	require.Equal(t, ExitFailure, e.run("login", s.URL), "the forged answer is refused and the login waits for its own")
	c, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Nil(t, c)
}

func TestLoginWithTokenReadsStdin(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.stdin = "pat-alice\n"
	require.Equal(t, ExitOK, e.run("login", s.URL, "--token"), e.err.String())
	c, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, &Credentials{AccessToken: "pat-alice", PAT: true}, c)
	e.stdin = "wrong\n"
	require.Equal(t, ExitSignIn, e.run("login", s.URL, "--token"))
}

func TestTheEnvTokenWinsAndIsNeverStored(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.vars["DROPSHELF_TOKEN"] = "pat-alice"
	e.vars["DROPSHELF_URL"] = s.URL
	require.Equal(t, ExitOK, e.run("whoami"), e.err.String())
	require.Contains(t, e.out.String(), "<alice@example.com> on "+s.URL)
	_, err := os.Stat(e.creds.Path)
	require.ErrorIs(t, err, os.ErrNotExist, "nothing was written")
}

func TestCredentialsFileIs0600(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.signedIn(s)
	info, err := os.Stat(e.creds.Path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestAnExpiredAccessTokenIsRefreshedOnce(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("login", s.URL), e.err.String())
	e.now = e.now.Add(2 * time.Hour)
	require.Equal(t, ExitOK, e.run("whoami"), e.err.String())
	c, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, "rt-2", c.RefreshToken, "the rotated refresh token is stored")
	require.Equal(t, "at-2", c.AccessToken)
	require.Equal(t, 2, s.Refreshes, "one sign-in and one refresh")
}

func TestLogoutRevokesAndForgets(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("login", s.URL), e.err.String())
	require.Equal(t, ExitOK, e.run("logout"), e.err.String())
	require.Equal(t, []string{"rt-1"}, s.Revoked)
	c, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Nil(t, c)
	require.Equal(t, ExitSignIn, e.run("whoami"))
}

func TestWhoami(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.signedIn(s)
	require.Equal(t, ExitOK, e.run("whoami"))
	require.Equal(t, "Alice <alice@example.com> on "+s.URL+"\nMember id: U1\n", e.out.String(), "the id a page sees as me.id, and a per-member document's id")
	require.Equal(t, ExitOK, e.run("whoami", "--json"))
	require.JSONEq(t, `{"instance":"`+s.URL+`","id":"U1","email":"alice@example.com","name":"Alice"}`, e.out.String())
}

func TestExitCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, ExitOK},
		{&client.Problem{Status: 401, Title: "Unauthorized"}, ExitSignIn},
		{&client.Problem{Status: 409, Title: "Live version moved on"}, ExitConflict},
		{&client.Problem{Status: 409, Title: "Slug taken"}, ExitConflict},
		{&client.Problem{Status: 403, Title: "Drop limit reached"}, ExitLimit},
		{&client.Problem{Status: 403, Title: "Storage quota reached"}, ExitLimit},
		{&client.Problem{Status: 507, Title: "Insufficient Storage"}, ExitLimit},
		{&client.Problem{Status: 403, Title: "Forbidden"}, ExitFailure},
		{&client.Problem{Status: 404, Title: "Not found", Detail: "The drop database is not enabled on this instance."}, ExitFeatureOff},
		{&client.Problem{Status: 404, Title: "Not found", Detail: "No such drop."}, ExitFailure},
		{usage("x"), ExitUsage},
		{conflict("x"), ExitConflict},
		{io.EOF, ExitFailure},
	} {
		require.Equal(t, c.want, exitFor(c.err), "%v", c.err)
	}
}

func TestUnknownCommandIsUsage(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitUsage, e.run("frobnicate"))
	require.Contains(t, e.err.String(), "unknown command")
	require.Equal(t, ExitUsage, e.run("whoami", "--no-such-flag"))
}

func TestDoubleDashEndsTheFlags(t *testing.T) {
	a := &app{env: Env{Stderr: io.Discard}}
	fs := a.flags("x")
	pos, err := parse(fs, []string{"a", "--", "-x", "y", "--json"})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "-x", "y", "--json"}, pos)
	require.False(t, a.json, "nothing after -- is a flag")
}

// Every test machine has its own home and nothing on its PATH, so no test reads or writes the
// developer's real agent skills.
func TestTheTestEnvironmentHasItsOwnHome(t *testing.T) {
	e := newTEnv(t)
	real, _ := os.UserHomeDir()
	require.NotEmpty(t, e.vars["HOME"])
	require.NotEqual(t, real, e.vars["HOME"])
	require.Equal(t, e.vars["HOME"], e.vars["USERPROFILE"])
	require.NotNil(t, e.programs)
}

// -h starts with how the command is called, positional arguments included, then its flags.
func TestHelpShowsHowACommandIsCalled(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("publish", "-h"))
	require.True(t, strings.HasPrefix(e.err.String(), "dropshelf publish: make a version live: publish [version] [--force]"), e.err.String())
	require.Contains(t, e.err.String(), "\nFlags:\n")
	require.Contains(t, e.err.String(), "-force")
	require.Equal(t, ExitOK, e.run("db", "find", "-h"))
	require.Contains(t, e.err.String(), "dropshelf db find <coll> [--where")
	require.Equal(t, ExitOK, e.run("skills", "install", "-h"))
	require.Contains(t, e.err.String(), "dropshelf skills:")
	for name := range commands {
		if name == "completion" {
			continue
		}
		require.Equal(t, ExitOK, e.run(name, "-h"), name)
		require.True(t, strings.HasPrefix(e.err.String(), "dropshelf "+name), "%s: %s", name, e.err.String())
	}
}

// Root help lists every command once, under the job it belongs to, after the two ways a person
// starts: a new drop, and a drop that exists. A command added without a group fails here.
func TestRootHelpGroupsEveryCommandByJob(t *testing.T) {
	seen := map[string]int{}
	for _, g := range helpGroups {
		require.NotEmpty(t, g.title)
		for _, n := range g.names {
			_, ok := commands[n]
			require.True(t, ok, "%s is in a help group but is not a command", n)
			seen[n]++
		}
	}
	for name := range commands {
		require.Equal(t, 1, seen[name], "%s is in exactly one help group", name)
	}

	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("help"))
	out := e.out.String()
	first := strings.Index(out, "dropshelf push --type site")
	list := strings.Index(out, "\nWork on a folder:\n")
	require.Greater(t, first, 0, out)
	require.Greater(t, list, first, "the examples come before the list")
	require.Contains(t, out, "dropshelf link lunch-votes")
	for name := range commands {
		require.Contains(t, out, "\n  "+name+" ", name)
	}
}
