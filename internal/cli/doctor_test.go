package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
)

// dropshelf doctor: this machine's view of the instance, the sign-in and the agents.

// dialled records every address a run dials.
type dialled struct {
	mu    sync.Mutex
	addrs []string
}

func (d *dialled) all() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

// routeTo is an HTTP client that dials to, whatever host a request names, and records the
// address it was asked for: a made-up drop name reaches the test server as a wildcard record would.
// refuse, when it matches the address asked for, is not dialled.
func routeTo(to string, d *dialled, refuse func(addr string) bool) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d.mu.Lock()
		d.addrs = append(d.addrs, addr)
		d.mu.Unlock()
		if refuse != nil && refuse(addr) {
			return nil, &net.DNSError{Err: "no such host", Name: addr, IsNotFound: true}
		}
		var dl net.Dialer
		return dl.DialContext(ctx, network, to)
	}}}
}

// doctorServer is a fake instance whose drop addresses answer too, at matching versions.
func doctorServer(t *testing.T, e *tenv) *clitest.Server {
	t.Helper()
	s := clitest.New(t)
	s.InstanceVersion = "v1.2.0"
	e.version = "v1.2.0"
	e.http = routeTo(s.Listener.Addr().String(), &dialled{}, nil)
	return s
}

type reportJSON struct {
	Name   string
	Groups []struct {
		Name, Label string
		Checks      []checkJSON
	}
	Failures int
	Warnings int
	Error    any `json:"error"`
}

type checkJSON struct{ ID, Status, Summary, Fix, Detail string }

func readReport(t *testing.T, b []byte) reportJSON {
	t.Helper()
	var r reportJSON
	require.NoError(t, json.Unmarshal(b, &r), string(b))
	return r
}

func (r reportJSON) check(id string) checkJSON {
	for _, g := range r.Groups {
		for _, c := range g.Checks {
			if c.ID == id {
				return c
			}
		}
	}
	return checkJSON{}
}

func (e *tenv) doctorJSON(args ...string) (int, reportJSON) {
	e.t.Helper()
	code := e.run(append([]string{"doctor", "--json"}, args...)...)
	return code, readReport(e.t, e.out.Bytes())
}

func TestDoctorAllGood(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	e.programs["claude"] = true
	require.NoError(t, (&app{env: e.envFor()}).writeCopy(filepath.Join(e.vars["HOME"], ".claude", "skills")))

	require.Equal(t, ExitOK, e.run("doctor"), e.out.String()+e.err.String())
	out := e.out.String()
	require.True(t, strings.HasPrefix(out, "CLI v1.2.0, "), out)
	i, j, k := strings.Index(out, "\nInstance (<instance>)\n"), strings.Index(out, "\nSign-in\n"), strings.Index(out, "\nAgents\n")
	require.True(t, i > 0 && j > i && k > j, out)
	require.Contains(t, out, "plain http: development mode")
	require.Contains(t, out, "a drop address under *.<base domain> answers")
	require.Contains(t, out, "server v1.2.0 supports this CLI")
	require.Contains(t, out, "signed in")
	require.Contains(t, out, "Claude Code: MCP server not registered (not needed while the skill is installed)")
	u, _ := url.Parse(s.URL)
	for _, private := range []string{u.Host, u.Hostname(), "alice@example.com", e.vars["HOME"]} {
		require.NotContains(t, out, private)
	}
	require.Empty(t, e.err.String(), "the report is the whole answer")
}

func TestDoctorNoInstance(t *testing.T) {
	e := newTEnv(t)
	code, r := e.doctorJSON()
	require.Equal(t, ExitFailure, code)
	c := r.check("instance.chosen")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "dropshelf login <instance>", c.Fix)
	for _, id := range []string{"instance.https", "instance.drop_address", "instance.versions", "instance.older_cli", "signin.signed_in"} {
		require.Equal(t, "skip", r.check(id).Status, id)
	}
}

func TestDoctorSignedOut(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	code, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, ExitFailure, code)
	c := r.check("signin.signed_in")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "dropshelf login", c.Fix)
	require.Equal(t, "note", r.check("instance.https").Status)
	require.Equal(t, "ok", r.check("instance.drop_address").Status)
	require.Equal(t, "ok", r.check("instance.versions").Status)
}

func TestDoctorTokenAboutToExpire(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	require.NoError(t, e.creds.Put(s.URL, &Credentials{AccessToken: "pat-alice", ExpiresAt: e.now.Add(2 * time.Hour)}))
	_, r := e.doctorJSON("--instance", s.URL)
	c := r.check("signin.signed_in")
	require.Equal(t, "warn", c.Status)
	require.Equal(t, "the sign-in ends within a day and cannot renew itself", c.Summary)
	require.Equal(t, "dropshelf login", c.Fix)

	require.NoError(t, e.creds.Put(s.URL, &Credentials{AccessToken: "pat-alice", RefreshToken: "rt-9", ExpiresAt: e.now.Add(2 * time.Hour)}))
	_, r = e.doctorJSON("--instance", s.URL)
	require.Equal(t, "ok", r.check("signin.signed_in").Status)
	require.Equal(t, "signed in", r.check("signin.signed_in").Summary)

	require.NoError(t, e.creds.Delete(s.URL))
	e.vars["DROPSHELF_TOKEN"], e.vars["DROPSHELF_URL"] = "pat-alice", s.URL
	_, r = e.doctorJSON()
	require.Equal(t, "ok", r.check("signin.signed_in").Status, r)
}

func TestDoctorRejectedSignIn(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	require.NoError(t, e.creds.Put(s.URL, &Credentials{AccessToken: "pat-gone", PAT: true}))
	code, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, ExitFailure, code)
	c := r.check("signin.signed_in")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "the instance did not accept the sign-in", c.Summary)
	require.Equal(t, "dropshelf login", c.Fix)
}

func TestDoctorCertificateFailure(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(ts.Close)
	e := newTEnv(t)
	code, r := e.doctorJSON("--instance", ts.URL, "--full")
	require.Equal(t, ExitFailure, code)
	c := r.check("instance.https")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "the certificate is not valid", c.Summary)
	u, _ := url.Parse(ts.URL)
	require.Contains(t, c.Detail, u.Hostname())
	require.Equal(t, "skip", r.check("instance.drop_address").Status)

	e.http = routeTo("127.0.0.1:1", &dialled{}, func(string) bool { return true })
	_, r = e.doctorJSON("--instance", "https://drop.example.com")
	require.Equal(t, "the name does not resolve", r.check("instance.https").Summary)

	closed := httptest.NewServer(http.NotFoundHandler())
	addr := closed.Listener.Addr().String()
	closed.Close()
	e.http = nil
	_, r = e.doctorJSON("--instance", "https://"+addr)
	require.Equal(t, "nothing answers", r.check("instance.https").Summary)
}

func TestDoctorOnPlainHTTP(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	code, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, ExitOK, code)
	c := r.check("instance.https")
	require.Equal(t, "note", c.Status)
	require.Equal(t, "plain http: development mode", c.Summary)
	require.Equal(t, "ok", r.check("instance.drop_address").Status)
}

func TestDoctorDropAddress(t *testing.T) {
	e := newTEnv(t)
	s := clitest.New(t)
	instance := "http://drop.example.com:" + portOf(t, s.URL)
	e.http = routeTo(s.Listener.Addr().String(), &dialled{}, nil)
	_, r := e.doctorJSON("--instance", instance)
	c := r.check("instance.drop_address")
	require.Equal(t, "ok", c.Status, c)
	require.Equal(t, "a drop address under *.<base domain> answers", c.Summary)
	asked := s.HealthHosts()
	require.Contains(t, asked, "drop.example.com:"+portOf(t, s.URL), "the instance's own health")
	var drop string
	for _, h := range asked {
		if strings.HasPrefix(h, "dropshelf-doctor-") {
			drop = h
		}
	}
	require.Regexp(t, regexp.MustCompile(`^dropshelf-doctor-[0-9a-f]{8}\.drop\.example\.com:`+portOf(t, s.URL)+`$`), drop)

	e.http = routeTo(s.Listener.Addr().String(), &dialled{}, func(addr string) bool { return strings.HasPrefix(addr, "dropshelf-doctor-") })
	code, r := e.doctorJSON("--instance", instance)
	require.Equal(t, ExitFailure, code)
	c = r.check("instance.drop_address")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "a drop address under *.<base domain> does not answer", c.Summary)
	require.Equal(t, "check the wildcard DNS record and certificate", c.Fix)
}

func portOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u.Port()
}

func TestDoctorVersions(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	s.InstanceVersion = "v1.3.0"
	_, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, "ok", r.check("instance.versions").Status)
	require.Equal(t, "server v1.3.0 supports this CLI", r.check("instance.versions").Summary)
	c := r.check("instance.older_cli")
	require.Equal(t, "note", c.Status)
	require.Equal(t, "this CLI is older than the server", c.Summary)
	require.Equal(t, "dropshelf upgrade, or your package manager", c.Fix)

	s.MinCLI = "v1.3.0"
	code, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, ExitFailure, code)
	c = r.check("instance.versions")
	require.Equal(t, "fail", c.Status)
	require.Equal(t, "the server no longer supports this CLI", c.Summary)
	require.Equal(t, "dropshelf upgrade, or your package manager", c.Fix)
	require.Equal(t, "note", r.check("signin.signed_in").Status, "a CLI the server refuses cannot ask about its sign-in")
}

func TestDoctorAsksOnlyTheInstance(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	d := &dialled{}
	e.http = routeTo(s.Listener.Addr().String(), d, nil)
	instance := "http://drop.example.com:" + portOf(t, s.URL)
	e.stdin = "pat-alice\n"
	require.Equal(t, ExitOK, e.run("login", instance, "--token"), e.err.String())
	e.stdin = ""
	d.mu.Lock()
	d.addrs = nil
	d.mu.Unlock()
	require.Equal(t, ExitOK, e.run("doctor"), e.out.String())
	var drop bool
	for _, addr := range d.all() {
		host, _, _ := net.SplitHostPort(addr)
		drop = drop || strings.HasPrefix(host, "dropshelf-doctor-")
		require.True(t, host == "drop.example.com" || (strings.HasPrefix(host, "dropshelf-doctor-") && strings.HasSuffix(host, ".drop.example.com")), addr)
	}
	require.True(t, drop)
	require.Contains(t, s.SawURLs(), "/api/v1/me", "the sign-in was asked about")
}

// A redirect from the instance is not followed, the sign-in's request included: the token goes
// nowhere but the instance.
func TestDoctorFollowsNoRedirect(t *testing.T) {
	e := newTEnv(t)
	var port string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		http.Redirect(w, r, "http://away.drop.example.com:"+port+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(ts.Close)
	port = portOf(t, ts.URL)
	d := &dialled{}
	e.http = routeTo(ts.Listener.Addr().String(), d, nil)
	instance := "http://drop.example.com:" + port
	require.NoError(t, e.creds.Put(instance, &Credentials{AccessToken: "pat-alice", PAT: true}))
	e.run("doctor", "--instance", instance)
	require.NotEmpty(t, d.all())
	for _, addr := range d.all() {
		require.NotContains(t, addr, "away.", "a redirect was followed")
	}
}

// The sign-in the doctor sends is the stored one as it is: a run never renews it, so it writes
// nothing, whatever the clock does meanwhile.
func TestDoctorNeverRenewsTheSignIn(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	stored := &Credentials{AccessToken: "pat-alice", RefreshToken: "rt-9", ExpiresAt: e.now.Add(31 * time.Second)}
	require.NoError(t, e.creds.Put(s.URL, stored))
	ticks := 0
	env := e.envFor()
	env.Now = func() time.Time { ticks++; return e.now.Add(time.Duration(ticks-1) * time.Second) }
	e.out.Reset()
	env.Stdout = &e.out
	Run(context.Background(), env, []string{"doctor", "--instance", s.URL, "--json"})
	require.NotContains(t, s.SawURLs(), "/oauth/token", "the run asked to renew the sign-in")
	require.Equal(t, "ok", readReport(t, e.out.Bytes()).check("signin.signed_in").Status, e.out.String())
	got, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, stored, got)
}

func TestDoctorSaysAnExpiredSignInIsNotChecked(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	stored := &Credentials{AccessToken: "pat-alice", RefreshToken: "rt-9", ExpiresAt: e.now.Add(-time.Hour)}
	require.NoError(t, e.creds.Put(s.URL, stored))
	code, r := e.doctorJSON("--instance", s.URL)
	require.Equal(t, ExitOK, code)
	// Whether the instance would renew it is not known without renewing it, so it is not called ok.
	c := r.check("signin.signed_in")
	require.Equal(t, "note", c.Status)
	require.Equal(t, "the sign-in has expired and renews at the next command: not checked", c.Summary)
	require.Equal(t, "run dropshelf whoami, then the doctor again", c.Fix)
	require.NotContains(t, s.SawURLs(), "/oauth/token")
	got, err := e.creds.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, stored, got, "the stored sign-in is left as it was")
}

func TestDoctorVersionsItCannotRead(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	for _, v := range []string{"v1.2.0-17-gacbefc0-dirty", "mark-not-a-version"} {
		s.InstanceVersion = v
		_, r := e.doctorJSON("--instance", s.URL)
		c := r.check("instance.versions")
		require.Equal(t, "note", c.Status, v)
		require.Equal(t, "the server did not name a release version: not compared", c.Summary, v)
	}

	s.InstanceVersion = "v1.2.0"
	e.version = "dev"
	_, r := e.doctorJSON("--instance", s.URL)
	c := r.check("instance.versions")
	require.Equal(t, "note", c.Status)
	require.Equal(t, "server v1.2.0: a development build of the CLI is not compared", c.Summary)
}

func TestDoctorJSONOnFailure(t *testing.T) {
	e := newTEnv(t)
	code, r := e.doctorJSON()
	require.Equal(t, ExitFailure, code)
	require.GreaterOrEqual(t, r.Failures, 1)
	require.Nil(t, r.Error)
	require.Equal(t, "CLI", r.Name)
	require.NotContains(t, e.err.String(), "dropshelf:")

	require.Equal(t, ExitUsage, e.run("doctor", "--json", "--nope"))
	require.Contains(t, e.out.String(), `"error"`)
	require.Equal(t, ExitUsage, e.run("doctor", "extra"))
}

func TestDoctorFull(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	require.Equal(t, ExitOK, e.run("doctor", "--full"), e.out.String())
	u, _ := url.Parse(s.URL)
	require.Contains(t, e.out.String(), "detail: "+s.URL)
	require.Contains(t, e.out.String(), "alice@example.com")
	require.Contains(t, e.out.String(), u.Hostname())
}

func TestDoctorIsListedInHelp(t *testing.T) {
	e := newTEnv(t)
	e.run("help")
	require.Regexp(t, `whoami .*\n  doctor `, e.out.String())
}

// Nothing private reaches the default text or JSON: the instance's host, the member's email, the
// home folder and the agents' files all carry a mark that must not appear.
func TestClientDoctorLeaksNoMark(t *testing.T) {
	run := func(t *testing.T, e *tenv, args ...string) {
		t.Helper()
		for _, json := range []bool{false, true} {
			a := append([]string{"doctor"}, args...)
			if json {
				a = append(a, "--json")
			}
			e.run(a...)
			require.NotContains(t, strings.ToLower(e.out.String()), "mark", strings.Join(a, " "))
		}
	}
	setup := func(t *testing.T) (*tenv, *clitest.Server, string) {
		e := newTEnv(t)
		home := filepath.Join(t.TempDir(), "mark-home")
		e.vars["HOME"], e.vars["USERPROFILE"], e.vars["XDG_CONFIG_HOME"] = home, home, filepath.Join(home, ".config")
		s := doctorServer(t, e)
		s.Members["pat-mark"] = clitest.Member{ID: "U9", Email: "mark@mark.example.com", Name: "Mark"}
		for _, x := range agents {
			path, body := mcpFile(t, x.ID, home, "http://mark-host.example.com/mcp")
			writeFile(t, path, body)
		}
		return e, s, "http://mark-host.example.com:" + portOf(t, s.URL)
	}
	t.Run("all good", func(t *testing.T) {
		e, _, instance := setup(t)
		e.stdin = "pat-mark\n"
		require.Equal(t, ExitOK, e.run("login", instance, "--token"), e.err.String())
		e.stdin = ""
		require.NoError(t, (&app{env: e.envFor()}).writeCopy(filepath.Join(e.vars["HOME"], ".claude", "skills")))
		run(t, e)
	})
	t.Run("signed out", func(t *testing.T) {
		e, _, instance := setup(t)
		run(t, e, "--instance", instance)
	})
	t.Run("nothing answers", func(t *testing.T) {
		e, _, _ := setup(t)
		e.http = routeTo("127.0.0.1:1", &dialled{}, nil)
		run(t, e, "--instance", "https://mark-host.example.com")
	})
	t.Run("name does not resolve", func(t *testing.T) {
		e, _, _ := setup(t)
		e.http = routeTo("127.0.0.1:1", &dialled{}, func(string) bool { return true })
		run(t, e, "--instance", "https://mark-host.example.com")
	})
	t.Run("rejected sign-in", func(t *testing.T) {
		e, _, instance := setup(t)
		require.NoError(t, e.creds.Put(instance, &Credentials{AccessToken: "mark-token", PAT: true}))
		run(t, e, "--instance", instance)
	})
	t.Run("an address that cannot be read", func(t *testing.T) {
		e, _, _ := setup(t)
		for _, args := range [][]string{{"--full"}, {"--full", "--json"}, {}} {
			e.run(append([]string{"doctor", "--instance", "https://alice:mark-secret@drop.example.com/%zz"}, args...)...)
			require.NotContains(t, e.out.String(), "mark-secret", args)
		}
	})
	t.Run("versions it cannot read", func(t *testing.T) {
		e, s, instance := setup(t)
		s.InstanceVersion = "mark-host.example.com"
		run(t, e, "--instance", instance)
	})
	t.Run("agent files that cannot be read", func(t *testing.T) {
		e, _, instance := setup(t)
		for _, x := range agents {
			path, _ := mcpFile(t, x.ID, e.vars["HOME"], "")
			writeFile(t, path, "mark: not json")
		}
		run(t, e, "--instance", instance)
	})
}

// movingStore is a sign-in store whose reading changes which instance the environment names, as a
// shell or a folder's link can between two reads in one run.
type movingStore struct {
	CredStore
	vars map[string]string
	to   string
}

func (m movingStore) Get(instance string) (*Credentials, error) {
	m.vars["DROPSHELF_URL"] = m.to
	return m.CredStore.Get(instance)
}

// The sign-in goes to the instance the run chose and named in its report, never to one chosen
// again on the way.
func TestDoctorSendsTheSignInOnlyToTheChosenInstance(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	other := clitest.New(t)
	e.http = nil // each server answers on its own address
	e.vars["DROPSHELF_URL"] = s.URL
	e.credStore = movingStore{CredStore: e.creds, vars: e.vars, to: other.URL}
	_, r := e.doctorJSON()
	require.Equal(t, "ok", r.check("signin.signed_in").Status)
	require.NotContains(t, other.SawURLs(), "/api/v1/me", "the sign-in went to another instance")
}

func TestDoctorConnectionFailuresNameAFix(t *testing.T) {
	for reason, fix := range map[string]string{
		"the certificate is not valid": "check the instance's certificate, or the address's scheme; --full shows the error",
		"the name does not resolve":    "check the instance address and your DNS; --full shows the error",
		"nothing answers":              "check the instance address, and that the server is running; --full shows the error",
		"the request failed":           "check the instance address; --full shows the error",
	} {
		require.Equal(t, fix, connectionFix(reason), reason)
	}
}

// A CLI the server no longer accepts is a failure, whatever the server calls its own version.
func TestDoctorTooOldEvenWhenTheServerVersionIsUnreadable(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.signedIn(s)
	s.InstanceVersion = "v1.3.0-17-gacbefc0-dirty"
	s.MinCLI = "v1.3.0"
	_, r := e.doctorJSON("--instance", s.URL)
	c := r.check("instance.versions")
	require.Equal(t, "fail", c.Status, c.Summary)
	require.Equal(t, "the server no longer supports this CLI", c.Summary)
}
