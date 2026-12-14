package supportbundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/servercheck"
	"github.com/dropshelf/dropshelf/internal/store"
	"github.com/dropshelf/dropshelf/internal/version"
)

// metricsTimeout is how long the scrape of the metrics listener waits for an answer.
const metricsTimeout = 2 * time.Second

// maxMetricsBytes is the most of a metrics answer the bundle takes. A dropshelf server's is far
// smaller; a larger answer is not one.
const maxMetricsBytes = 16 << 20

func init() {
	Register(Section{"version.json", "version, commit, Go version, operating system and architecture", fillVersion})
	Register(Section{"doctor.json", "the doctor's full report, with each check's detail", fillDoctor})
	Register(Section{"config.yaml", "the configuration with its secrets redacted and each email address list replaced by a count", fillConfig})
	Register(Section{"database.json", "Postgres version, schema state, database size and rows per table", fillDatabase})
	Register(Section{"instance.json", "counts of members, drops, versions, assets and failed deploys in the last 7 days", fillInstance})
	Register(Section{"features.json", "which features the configuration turns on", fillFeatures})
	Register(Section{"metrics.txt", "one reading of the server's metrics, when a server answers on this host", fillMetrics})
	Register(Section{"env.txt", "the names of the DROPSHELF_ environment variables that are set, never their values", fillEnv})
}

func indented(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func fillVersion(context.Context, *servercheck.Env) ([]byte, error) {
	return indented(map[string]string{"version": version.Version, "commit": version.Commit, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH})
}

func fillDoctor(ctx context.Context, e *servercheck.Env) ([]byte, error) {
	var b bytes.Buffer
	if err := servercheck.Report(ctx, e).WriteJSON(&b, true); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var errNoConfig = errors.New("the configuration does not load: doctor.json says why")

func fillConfig(_ context.Context, e *servercheck.Env) ([]byte, error) {
	if e.Cfg == nil {
		return nil, errNoConfig
	}
	r := e.Cfg.Redacted()
	b, err := yaml.Marshal(r)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	// The admins' list is a count whatever its entries look like: it is the one list that holds
	// people's addresses by what it is for.
	if n := find(&doc, "auth", "admins", "emails"); n != nil {
		*n = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: addresses(len(r.Auth.Admins.Emails))}
	}
	countEmails(&doc)
	scrubURLs(&doc)
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return out.Bytes(), enc.Close()
}

// find is the value at the path of mapping keys under the document n, or nil.
func find(n *yaml.Node, path ...string) *yaml.Node {
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	for _, key := range path {
		if n.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				next = n.Content[i+1]
			}
		}
		if next == nil {
			return nil
		}
		n = next
	}
	return n
}

// countEmails replaces every list of email addresses with how many it holds, and a lone address
// with "1 address". Email domains stay, as hostnames do.
func countEmails(n *yaml.Node) {
	for _, c := range n.Content {
		switch {
		case c.Kind == yaml.SequenceNode && len(c.Content) > 0 && !slices.ContainsFunc(c.Content, func(i *yaml.Node) bool { return !isEmail(i) }):
			*c = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: addresses(len(c.Content))}
		case isEmail(c):
			*c = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: addresses(1)}
		default:
			countEmails(c)
		}
	}
}

// scrubURLs takes the password and every credential query parameter out of each address in the
// configuration. Redacted covers the settings that are secrets; an address is not one, and an
// operator can still have written a credential into it.
func scrubURLs(n *yaml.Node) {
	for _, c := range n.Content {
		if c.Kind == yaml.ScalarNode && strings.Contains(c.Value, "://") {
			c.Value = scrubURL(c.Value)
		}
		scrubURLs(c)
	}
}

// scrubURL answers raw with its credentials taken out, or "[redacted]" whole when it does not
// parse, since then there is no telling where a credential in it would be.
func scrubURL(raw string) string {
	// Redacted has already put [redacted] where a password was, which does not parse as userinfo:
	// it is read as a word here and written back as [redacted] below, so the host stays.
	u, err := url.Parse(strings.Replace(raw, ":[redacted]@", ":redacted@", 1))
	if err != nil {
		return "[redacted]"
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "[redacted]"
	}
	changed := false
	if _, has := u.User.Password(); has {
		u.User = url.UserPassword(u.User.Username(), "[redacted]")
		changed = true
	}
	for k := range q {
		if servercheck.CredentialParam(k) {
			q.Set(k, "[redacted]")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return strings.ReplaceAll(u.String(), "%5Bredacted%5D", "[redacted]")
}

func isEmail(n *yaml.Node) bool {
	if n.Kind != yaml.ScalarNode || strings.Contains(n.Value, "://") || !strings.Contains(n.Value, "@") {
		return false
	}
	_, err := mail.ParseAddress(n.Value)
	return err == nil
}

func addresses(n int) string {
	if n == 1 {
		return "1 address"
	}
	return fmt.Sprintf("%d addresses", n)
}

var errNoDatabase = errors.New("the database could not be opened: doctor.json says why")

// diagnostics is the store's diagnostics, read once per bundle: database.json and instance.json
// both come from it.
func diagnostics(ctx context.Context, e *servercheck.Env) (*store.Diagnostics, error) {
	m, _ := ctx.Value(diagnosticsKey{}).(*diagnosticsMemo)
	if m == nil {
		return e.Store.Diagnostics(ctx, time.Now())
	}
	m.once.Do(func() { m.d, m.err = e.Store.Diagnostics(ctx, time.Now()) })
	return m.d, m.err
}

type diagnosticsKey struct{}

type diagnosticsMemo struct {
	once sync.Once
	d    *store.Diagnostics
	err  error
}

func fillDatabase(ctx context.Context, e *servercheck.Env) ([]byte, error) {
	if e.Store == nil {
		return nil, errNoDatabase
	}
	info, err := e.Store.ServerInfo(ctx)
	if err != nil {
		return nil, err
	}
	applied, known, err := e.Store.SchemaVersion(ctx)
	if err != nil {
		return nil, err
	}
	d, err := diagnostics(ctx, e)
	if err != nil {
		return nil, err
	}
	return indented(map[string]any{
		"postgres":      info.Version,
		"schema":        map[string]int{"applied": applied, "expected": known},
		"databaseBytes": d.DatabaseBytes,
		"tableRows":     d.TableRows,
	})
}

func fillInstance(ctx context.Context, e *servercheck.Env) ([]byte, error) {
	if e.Store == nil {
		return nil, errNoDatabase
	}
	d, err := diagnostics(ctx, e)
	if err != nil {
		return nil, err
	}
	// Failed deploys are one number: no failure code is stored to break them down by, and the
	// error text a deploy keeps may quote the files it was given.
	return indented(map[string]any{
		"members":           d.Members,
		"membersDisabled":   d.MembersDisabled,
		"dropsByType":       d.DropsByType,
		"dropsByVisibility": d.DropsByVisibility,
		"versions":          d.Versions,
		"assets":            d.Assets,
		"failedDeploys7d":   d.FailedDeploys7d,
	})
}

// fillFeatures reads the switches from the configuration. In this process the feature registry
// does not know what a running server would answer. Browser links and OAuth are on only with
// sign-in, since the server ignores both switches when auth.provider is none.
func fillFeatures(_ context.Context, e *servercheck.Env) ([]byte, error) {
	if e.Cfg == nil {
		return nil, errNoConfig
	}
	c := e.Cfg
	signIn := c.Auth.Provider != "none"
	return indented(map[string]bool{
		"connectors":   c.Connectors.Enabled,
		"db":           c.Platform.DB.Enabled,
		"assets":       c.Platform.Assets.Enabled,
		"browserLinks": signIn && c.Auth.BrowserLinks.Enabled,
		"oauth":        signIn && c.Auth.OAuth.Enabled,
	})
}

// fillMetrics reads the metrics listener of a server running on this host, at the port the
// configuration gives it.
func fillMetrics(ctx context.Context, e *servercheck.Env) ([]byte, error) {
	if e.Cfg == nil {
		return nil, errNoConfig
	}
	_, port, err := net.SplitHostPort(e.Cfg.Server.MetricsListen)
	if err != nil || port == "" {
		return nil, errors.New("server.metricsListen names no port")
	}
	ctx, cancel := context.WithTimeout(ctx, metricsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/metrics", nil)
	if err != nil {
		return nil, err
	}
	// A redirect is not followed: whatever it points at is not this server's metrics.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no answer in %s on port %s", metricsTimeout, port)
	}
	if err != nil {
		return nil, fmt.Errorf("no server answers on port %s", port)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the metrics listener answered %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetricsBytes+1))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no answer in %s on port %s", metricsTimeout, port)
	}
	if err != nil {
		return nil, err
	}
	if len(b) > maxMetricsBytes {
		return nil, fmt.Errorf("the answer on port %s is larger than dropshelf's metrics are", port)
	}
	if !dropshelfMetrics(b) {
		return nil, fmt.Errorf("the answer on port %s is not dropshelf's metrics", port)
	}
	return b, nil
}

// dropshelfMetrics says whether b is a metrics page with at least one of dropshelf's own series,
// so that another program on the port is not taken into the bundle.
func dropshelfMetrics(b []byte) bool {
	own := false
	for _, line := range strings.Split(string(b), "\n") {
		name := line
		if rest, ok := strings.CutPrefix(line, "# HELP "); ok {
			name = rest
		} else if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name = rest
		} else if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Every series is dropshelf's own or the Go runtime's and the process's, which its
		// registry adds: anything else is another program's page, and none of it is taken.
		switch {
		case strings.HasPrefix(name, "dropshelf_"):
			own = true
		case strings.HasPrefix(name, "go_"), strings.HasPrefix(name, "process_"), strings.HasPrefix(name, "promhttp_"):
		default:
			return false
		}
	}
	return own
}

func fillEnv(_ context.Context, e *servercheck.Env) ([]byte, error) {
	var names []string
	if e.Environ != nil {
		for _, kv := range e.Environ() {
			if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "DROPSHELF_") {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return []byte{}, nil
	}
	return []byte(strings.Join(names, "\n") + "\n"), nil
}
