package servercheck

import (
	"net/url"
	"slices"
	"strings"

	"github.com/dropshelf/dropshelf/internal/doctor"
)

const redactedValue = "[redacted]"

// secretValues is every secret this instance is configured with, as it could appear in a driver's
// error: the configuration's secrets, passwords inside its addresses, and the values of environment
// variables that hold credentials. A check's detail is private but never secret-bearing, and a
// driver's error can quote what it was given, so each of these is taken out of every result
// before it is printed. These are the instance's own values, matched exactly: this is not a
// pattern scrubber.
func secretValues(e *Env) []string {
	var out []string
	add := func(vs ...string) {
		for _, v := range vs {
			// A short value takes ordinary letters out of the detail with it, which is the price of
			// never showing it.
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
	}
	addURL := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			// There is no telling where a credential sits in an address that does not parse.
			add(raw)
			return
		}
		if p, ok := u.User.Password(); ok {
			add(p)
		}
		for k, vs := range u.Query() {
			if CredentialParam(k) {
				add(vs...)
			}
		}
	}
	if c := e.Cfg; c != nil {
		add(c.Auth.OIDC.ClientSecret, c.Storage.Azure.ConnectionString)
		add(c.Auth.Session.Secrets...)
		add(c.Connectors.Secrets...)
		for _, part := range strings.Split(c.Storage.Azure.ConnectionString, ";") {
			k, v, _ := strings.Cut(part, "=")
			if strings.EqualFold(k, "AccountKey") || strings.EqualFold(k, "SharedAccessSignature") {
				add(v)
				addURL("x:?" + v)
			}
		}
		addURL(c.Database.URL)
		addURL(c.Auth.OIDC.Issuer)
		addURL(c.Storage.S3.Endpoint)
		addURL(c.Storage.GCS.Endpoint)
		addURL(c.Storage.Azure.Endpoint)
		for _, cl := range c.Auth.OAuth.Clients {
			for _, r := range cl.RedirectURIs {
				addURL(r)
			}
		}
	}
	if e.Environ != nil {
		for _, kv := range e.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			if credentialVariable(k) {
				add(v)
			}
		}
	}
	// Longest first, so that a secret containing another is taken out whole.
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(out)
}

// credentialParams are the query parameters an address carries a credential in.
var credentialParams = []string{"password", "sslpassword", "sig", "token", "access_token", "client_secret", "secret", "key", "apikey", "api_key"}

// CredentialParam says whether a query parameter of this name carries a credential, whatever its
// case. The support bundle takes the same ones out of the addresses it shows.
func CredentialParam(name string) bool {
	return slices.Contains(credentialParams, strings.ToLower(name))
}

// credentialVariable says whether an environment variable's name says it holds a credential.
func credentialVariable(name string) bool {
	n := strings.ToUpper(name)
	if strings.HasPrefix(n, "DROPSHELF_CONNECTOR_") {
		return true
	}
	for _, w := range []string{"SECRET", "PASSWORD", "TOKEN", "KEY", "CONNECTION_STRING", "CREDENTIAL"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// redact takes every secret out of s, as written and as an address would escape it.
func redact(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, v := range secrets {
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
			s = strings.ReplaceAll(s, form, redactedValue)
		}
	}
	return s
}

// redactOutcomes takes the secrets out of each result's detail. The public fields are written by
// the checks from fixed text, and the leak test holds them to that: redacting them too would only
// take ordinary words out when a secret is one, as a database password of "dropshelf" is.
func redactOutcomes(out []doctor.Outcome, secrets []string) {
	for i := range out {
		out[i].Detail = redact(out[i].Detail, secrets)
	}
}

// Redact takes every secret this instance is configured with out of s: the same values the
// doctor takes out of its detail. Other code that writes what it learned about the instance uses it.
func (e *Env) Redact(s string) string { return redact(s, secretValues(e)) }
