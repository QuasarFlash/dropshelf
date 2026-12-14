package cli

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"syscall"
	"time"

	"github.com/dropshelf/dropshelf/internal/client"
	"github.com/dropshelf/dropshelf/internal/compat"
	"github.com/dropshelf/dropshelf/internal/doctor"
)

// dropshelf doctor (doctor design section 10): this machine's view of the instance, the member's
// sign-in and the coding agents. It reads and changes nothing, and it talks to the instance and to
// nothing else: no release host, and no address a redirect names.

func init() {
	commands["doctor"] = command{(*app).doctor, "check this machine's setup for the instance, your sign-in and your agents: doctor [--full]"}
}

const (
	groupInstance = "Instance"
	groupSignIn   = "Sign-in"
	groupAgents   = "Agents"
)

const upgradeFix = "dropshelf upgrade, or your package manager"

var errUnreadableInstance = errors.New("the instance address cannot be read")

// reported ends a command whose result is already printed, such as the doctor's report with a
// failure in it: the run loop exits with code and prints nothing more.
type reported struct{ code int }

func (r reported) Error() string { return fmt.Sprintf("exit %d", r.code) }

// doctorEnv is what the checks share: the instance chosen, and what the versions check learned.
type doctorEnv struct {
	a         *app
	instance  string
	source    string
	chosenErr error
	base      *url.URL
	hc        *http.Client
	// server and min are the instance's version and the oldest CLI it accepts.
	server, min string
}

func (a *app) doctor(args []string) error {
	fs := a.flags("doctor")
	full := fs.Bool("full", false, "show each check's detail, which names the instance, your email and the files read")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usage("doctor takes no arguments")
	}
	d := &doctorEnv{a: a}
	d.instance, d.chosenErr = a.instanceURL()
	if d.chosenErr == nil {
		// An address that does not parse is not repeated: it may hold a password.
		if u, err := url.Parse(d.instance); err != nil || u.Host == "" {
			d.instance, d.chosenErr = "", errUnreadableInstance
		} else {
			d.base, d.source = u, a.instanceSource()
		}
	}
	hc := *a.env.HTTP
	// A redirect is not followed, by any request of the run, the sign-in's included: the doctor
	// asks the instance and nothing else.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	d.hc = &hc
	a.env.HTTP = d.hc

	checks := append(instanceChecks(), signInCheck())
	checks = append(checks, a.agentChecks()...)
	rep := doctor.NewReport(doctor.Header{Name: "CLI", Version: a.env.Version, OS: runtime.GOOS, Arch: runtime.GOARCH},
		doctor.Run(a.ctx, checks, d, doctor.Options{}), []string{groupInstance, groupSignIn, groupAgents},
		map[string]string{groupInstance: "<instance>"})
	if a.json {
		err = rep.WriteJSON(a.env.Stdout, *full)
	} else {
		err = rep.WriteText(a.env.Stdout, *full)
	}
	if err != nil {
		return err
	}
	if code := rep.ExitCode(); code != ExitOK {
		return reported{code}
	}
	return nil
}

// instanceSource is where instanceURL found the instance, for the detail.
func (a *app) instanceSource() string {
	switch {
	case a.instance != "":
		return "--instance"
	case a.linked:
		return "this folder's link"
	case a.env.Getenv("DROPSHELF_URL") != "":
		return "DROPSHELF_URL"
	}
	return "the last sign-in"
}

func instanceChecks() []doctor.Check[*doctorEnv] {
	return []doctor.Check[*doctorEnv]{
		{ID: "instance.chosen", Group: groupInstance, Gives: "an instance", Run: checkChosen},
		{ID: "instance.https", Group: groupInstance, Gives: "an instance that answers", Needs: []string{"instance.chosen"}, Run: checkHTTPS},
		{ID: "instance.drop_address", Group: groupInstance, Needs: []string{"instance.https"}, Run: checkDropAddress},
		{ID: "instance.versions", Group: groupInstance, Gives: "the server's version", Needs: []string{"instance.https"}, Run: checkVersions},
		{ID: "instance.older_cli", Group: groupInstance, Needs: []string{"instance.versions"}, Run: checkOlderCLI},
	}
}

func checkChosen(_ context.Context, d *doctorEnv) doctor.Result {
	if errors.Is(d.chosenErr, errUnreadableInstance) {
		return doctor.Result{Status: doctor.Fail, Summary: "the instance address cannot be read", Fix: "dropshelf login <instance>"}
	}
	if d.chosenErr != nil {
		return doctor.Result{Status: doctor.Fail, Summary: "no instance chosen", Fix: "dropshelf login <instance>", Detail: d.chosenErr.Error()}
	}
	return doctor.Result{Status: doctor.OK, Summary: "an instance is chosen", Detail: d.instance + ", from " + d.source}
}

// get asks u with GET and answers the status, reading and closing the body.
func (d *doctorEnv) get(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	// No dropshelf User-Agent: a server that refuses this CLI still names its versions, and its
	// health paths answer whoever asks.
	res, err := d.hc.Do(req)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	_ = res.Body.Close()
	return res, nil
}

// at is the instance's address with path, on host when host is not empty.
func (d *doctorEnv) at(host, path string) string {
	u := *d.base
	if host != "" {
		u.Host = host
	}
	u.Path, u.RawQuery, u.Fragment = path, "", ""
	return u.String()
}

// why is a failed request's reason as the summary says it: which of name, connection and
// certificate failed, with no host in it.
func why(err error) string {
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.As(err, &verify), errors.As(err, &unknown), errors.As(err, &hostname), errors.As(err, &invalid):
		return "the certificate is not valid"
	case errors.As(err, &dns):
		return "the name does not resolve"
	case errors.Is(err, syscall.ECONNREFUSED), errors.As(err, &op) && op.Op == "dial":
		return "nothing answers"
	}
	return "the request failed"
}

// connectionFix is what to do about a request that failed for reason, as why says it.
func connectionFix(reason string) string {
	switch reason {
	case "the certificate is not valid":
		return "check the instance's certificate, or the address's scheme; --full shows the error"
	case "the name does not resolve":
		return "check the instance address and your DNS; --full shows the error"
	case "nothing answers":
		return "check the instance address, and that the server is running; --full shows the error"
	}
	return "check the instance address; --full shows the error"
}

// unreachable is the result for a request to the instance that got no answer.
func unreachable(err error, detail string) doctor.Result {
	r := why(err)
	return doctor.Result{Status: doctor.Fail, Summary: r, Fix: connectionFix(r), Detail: detail}
}

func checkHTTPS(ctx context.Context, d *doctorEnv) doctor.Result {
	res, err := d.get(ctx, d.at("", "/healthz"))
	if err != nil {
		return unreachable(err, d.base.Host+": "+err.Error())
	}
	if res.StatusCode != http.StatusOK {
		return doctor.Result{Status: doctor.Fail, Summary: fmt.Sprintf("the health path answers %d, not 200", res.StatusCode), Detail: d.base.Host}
	}
	if d.base.Scheme == "http" {
		return doctor.Result{Status: doctor.Note, Summary: "plain http: development mode", Detail: d.base.Host}
	}
	return doctor.Result{Status: doctor.OK, Summary: "answers over HTTPS with a valid certificate", Detail: d.base.Host}
}

// checkDropAddress asks a made-up name under the base domain for its health path: the wildcard
// record and certificate are what a drop's address needs, and the server cannot check them itself.
func checkDropAddress(ctx context.Context, d *doctorEnv) doctor.Result {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	host := "dropshelf-doctor-" + hex.EncodeToString(b) + "." + d.base.Hostname()
	if p := d.base.Port(); p != "" {
		host = net.JoinHostPort(host, p)
	}
	fail := func(detail string) doctor.Result {
		return doctor.Result{Status: doctor.Fail, Summary: "a drop address under *.<base domain> does not answer",
			Fix: "check the wildcard DNS record and certificate", Detail: host + ": " + detail}
	}
	res, err := d.get(ctx, d.at(host, "/healthz"))
	if err != nil {
		return fail(why(err) + ": " + err.Error())
	}
	if res.StatusCode != http.StatusOK {
		return fail(fmt.Sprintf("answered %d, not 200", res.StatusCode))
	}
	return doctor.Result{Status: doctor.OK, Summary: "a drop address under *.<base domain> answers", Detail: host}
}

// checkVersions reads the version headers every control-plane answer carries, refusals included,
// so it needs no sign-in.
func checkVersions(ctx context.Context, d *doctorEnv) doctor.Result {
	res, err := d.get(ctx, d.at("", "/api/v1/instance"))
	if err != nil {
		return unreachable(err, err.Error())
	}
	d.server, d.min = res.Header.Get(compat.VersionHeader), res.Header.Get(compat.MinCLIHeader)
	detail := fmt.Sprintf("server %s, this CLI %s", d.server, d.a.env.Version)
	if d.min != "" {
		detail += ", oldest CLI it accepts " + d.min
	}
	// The oldest CLI the server accepts is compared first: it decides whether this CLI works at
	// all, whatever the server calls its own version.
	verdict := compat.Check(d.a.env.Version, d.server, d.min)
	if verdict == compat.TooOld {
		return doctor.Result{Status: doctor.Fail, Summary: "the server no longer supports this CLI", Fix: upgradeFix, Detail: detail}
	}
	if d.server == "" {
		return doctor.Result{Status: doctor.Note, Summary: "the instance did not name its version"}
	}
	// A version that does not parse, such as a development build's, is not printed: it is whatever
	// the answer held.
	if _, ok := compat.Parse(d.server); !ok {
		return doctor.Result{Status: doctor.Note, Summary: "the server did not name a release version: not compared", Detail: d.server}
	}
	switch verdict {
	case compat.Unknown:
		return doctor.Result{Status: doctor.Note, Summary: "server " + d.server + ": a development build of the CLI is not compared", Detail: detail}
	}
	return doctor.Result{Status: doctor.OK, Summary: "server " + d.server + " supports this CLI", Detail: detail}
}

// checkOlderCLI compares with the instance's version only: it asks no release host whether a newer
// CLI exists, as dropshelf upgrade --check does on request.
func checkOlderCLI(_ context.Context, d *doctorEnv) doctor.Result {
	cli, ok := compat.Parse(d.a.env.Version)
	if !ok {
		return doctor.Result{Status: doctor.Note, Summary: "a development build of the CLI: not compared with the server"}
	}
	server, ok := compat.Parse(d.server)
	if !ok {
		return doctor.Result{Status: doctor.Note, Summary: "the server's version could not be compared"}
	}
	if cli.Less(server) {
		return doctor.Result{Status: doctor.Note, Summary: "this CLI is older than the server", Fix: upgradeFix}
	}
	return doctor.Result{Status: doctor.OK, Summary: "this CLI is not older than the server"}
}

func signInCheck() doctor.Check[*doctorEnv] {
	return doctor.Check[*doctorEnv]{ID: "signin.signed_in", Group: groupSignIn, Needs: []string{"instance.chosen"}, Run: checkSignedIn}
}

// checkSignedIn asks the instance who the sign-in is, without renewing it: a sign-in whose access
// token has run out and can renew itself is taken as it is, since renewing would write it.
func checkSignedIn(ctx context.Context, d *doctorEnv) doctor.Result {
	a := d.a
	notSignedIn := doctor.Result{Status: doctor.Fail, Summary: "not signed in", Fix: "dropshelf login"}
	envToken := a.env.Getenv("DROPSHELF_TOKEN") != ""
	var cred *Credentials
	if !envToken {
		var err error
		if cred, err = a.env.Creds.Get(d.instance); err != nil {
			return doctor.Result{Status: doctor.Fail, Summary: "the stored sign-in cannot be read", Fix: "dropshelf login", Detail: err.Error()}
		}
		if cred == nil {
			notSignedIn.Detail = "no sign-in stored for " + d.instance
			return notSignedIn
		}
		// An expired sign-in is renewed by the next command, and only the renewal shows whether the
		// instance still accepts it. The doctor writes nothing, so it does not renew it, and it says
		// so rather than calling the sign-in good.
		if !cred.PAT && cred.RefreshToken != "" && !a.env.Now().Add(30*time.Second).Before(cred.ExpiresAt) {
			return doctor.Result{Status: doctor.Note, Summary: "the sign-in has expired and renews at the next command: not checked",
				Fix: "run dropshelf whoami, then the doctor again", Detail: "on " + d.instance}
		}
	}
	// The client is built on the instance this run chose and reports, never on one chosen again,
	// which a change to the environment or a folder's link could make another host.
	c := &client.Client{BaseURL: d.instance, HTTP: d.hc, UserAgent: compat.UserAgentPrefix + a.env.Version}
	var err error
	// The request carries the sign-in as it stands, never one renewed on the way, which would write
	// the store: a token fixed here, not the run's token function.
	token := ""
	if envToken {
		if token, err = a.token(ctx, c, d.instance); err != nil {
			return doctor.Result{Status: doctor.Fail, Summary: "DROPSHELF_TOKEN is set for another instance",
				Fix: "dropshelf login, or set DROPSHELF_URL to the instance", Detail: err.Error()}
		}
	} else {
		token = cred.AccessToken
	}
	c.Token = func(context.Context) (string, error) { return token, nil }
	me, err := c.Me(ctx)
	var p *client.Problem
	switch {
	case errors.As(err, &p) && p.Status == http.StatusUnauthorized:
		return doctor.Result{Status: doctor.Fail, Summary: "the instance did not accept the sign-in", Fix: "dropshelf login", Detail: d.instance}
	case errors.As(err, &p) && p.Status == http.StatusUpgradeRequired:
		return doctor.Result{Status: doctor.Note, Summary: "the server refuses this CLI, so the sign-in is not checked"}
	case err != nil:
		return doctor.Result{Status: doctor.Warn, Summary: "the instance could not be asked about the sign-in", Detail: err.Error()}
	}
	detail := me.Email + " on " + d.instance
	if envToken {
		detail += ", with DROPSHELF_TOKEN"
	}
	if cred != nil && !cred.PAT && cred.RefreshToken == "" && !cred.ExpiresAt.IsZero() && cred.ExpiresAt.Sub(a.env.Now()) < 24*time.Hour {
		return doctor.Result{Status: doctor.Warn, Summary: "the sign-in ends within a day and cannot renew itself", Fix: "dropshelf login", Detail: detail}
	}
	return doctor.Result{Status: doctor.OK, Summary: "signed in", Detail: detail}
}
