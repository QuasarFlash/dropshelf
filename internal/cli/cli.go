// Package cli is the dropshelf command (design 2026-11-11 section 7): it signs in, links a folder to
// a drop, pushes what the folder changed, publishes, pulls and merges, and reads and writes a drop's
// documents and assets. It talks to an instance only through internal/client.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/client"
	"github.com/dropshelf/dropshelf/internal/compat"
)

// Exit codes (section 7.6).
const (
	ExitOK         = 0
	ExitFailure    = 1
	ExitUsage      = 2
	ExitSignIn     = 3
	ExitConflict   = 4
	ExitLimit      = 5
	ExitFeatureOff = 6
)

// Env is everything the command reads from and writes to, so a test can run it in process.
type Env struct {
	Stdout, Stderr io.Writer
	Stdin          io.Reader
	Dir            string
	Getenv         func(string) string
	IsTerminal     bool
	OpenBrowser    func(url string) error
	Creds          CredStore
	// HTTP and Now are the network and the clock; nil is http.DefaultClient and time.Now.
	HTTP *http.Client
	Now  func() time.Time
	// Version and Commit are the build's, for dropshelf version and the User-Agent.
	Version, Commit string
	// Executable is the path the CLI runs from, which dropshelf upgrade replaces; nil is os.Executable.
	Executable func() (string, error)
	// ReadSecret reads one line from the terminal without echo, for a token typed by hand. The binary
	// sets it when stdin is a terminal, whatever stdout is; nil reads Stdin as it is, for a pipe.
	ReadSecret func() (string, error)
	// LookPath finds a program on the PATH, and Euid is the effective user id; nil is exec.LookPath
	// and os.Geteuid. Finding agents and refusing to write as root under sudo read them.
	LookPath func(string) (string, error)
	Euid     func() int
	// After is how a run waits before it tries again; nil is time.After.
	After func(time.Duration) <-chan time.Time
}

// exitError ends a command with a code and a message for the person.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usage(format string, args ...any) error {
	return &exitError{code: ExitUsage, msg: fmt.Sprintf(format, args...)}
}

func conflict(format string, args ...any) error {
	return &exitError{code: ExitConflict, msg: fmt.Sprintf(format, args...)}
}

func failure(format string, args ...any) error {
	return &exitError{code: ExitFailure, msg: fmt.Sprintf(format, args...)}
}

var errSignIn = &exitError{code: ExitSignIn, msg: "not signed in: run dropshelf login <instance>, or set DROPSHELF_TOKEN"}

// exitFor is the exit code an error ends the command with (section 7.6).
func exitFor(err error) int {
	if err == nil {
		return ExitOK
	}
	var xe *exitError
	if errors.As(err, &xe) {
		return xe.code
	}
	if errors.Is(err, client.ErrNotSignedIn) {
		return ExitSignIn
	}
	var p *client.Problem
	if errors.As(err, &p) {
		switch {
		case p.Status == http.StatusUnauthorized:
			return ExitSignIn
		case p.Status == http.StatusConflict:
			return ExitConflict
		case p.Status == http.StatusInsufficientStorage, p.Status == http.StatusRequestEntityTooLarge,
			p.Status == http.StatusForbidden && (strings.Contains(strings.ToLower(p.Title), "limit") || strings.Contains(strings.ToLower(p.Title), "quota")):
			return ExitLimit
		case p.Status == http.StatusNotFound && featureOff(p):
			return ExitFeatureOff
		}
	}
	return ExitFailure
}

// featureOff says a 404 is an instance switch that is off rather than a missing thing.
func featureOff(p *client.Problem) bool {
	text := strings.ToLower(p.Title + " " + p.Detail)
	return strings.Contains(text, "not enabled") || strings.Contains(text, "does not enable") || strings.Contains(text, "is off") ||
		strings.Contains(text, "are off")
}

// app is one run of the command.
type app struct {
	env      Env
	ctx      context.Context
	json     bool
	instance string
	drop     string
	refresh  bool // whether this run has refreshed its access token already
	linked   bool // whether the instance came from the folder's link
	// replacingLink is link --force over a link that cannot be read: only its instance is read.
	replacingLink bool
	seen          seenVersion
	stdin         *bufio.Reader
	parsed        *flag.FlagSet // the flag set a.flags made last, which completion reads
	// cachedCred is the stored sign-in once read, and cachedFor the instance it was read for: a
	// command reads it once, since on macOS each read starts /usr/bin/security. Its expiry is still
	// checked on every request.
	cachedCred *Credentials
	cachedFor  string
	// tokenMu serializes token: a pull fetches files in parallel, and one refresh must serve them all.
	tokenMu sync.Mutex
}

// input is stdin read line by line, one reader for the whole run, so a second question reads the
// second answer rather than what the first reader buffered past.
func (a *app) input() *bufio.Reader {
	if a.stdin == nil {
		a.stdin = bufio.NewReader(a.env.Stdin)
	}
	return a.stdin
}

type command struct {
	run     func(a *app, args []string) error
	summary string
}

// commands is every command; each file of the package adds its own in an init.
var commands = map[string]command{}

func init() {
	commands["login"] = command{(*app).login, "sign in to an instance: login [instance] [--token]"}
	commands["logout"] = command{(*app).logout, "sign out of the instance"}
	commands["whoami"] = command{(*app).whoami, "the member and instance you are signed in as"}
}

// Run runs one command line and answers its exit code.
func Run(ctx context.Context, env Env, args []string) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	if env.Now == nil {
		env.Now = time.Now
	}
	if env.After == nil {
		env.After = time.After
	}
	if env.HTTP == nil {
		env.HTTP = http.DefaultClient
	}
	if env.Creds == nil {
		env.Creds = DefaultCredStore(env.Getenv)
	}
	a := &app{env: env, ctx: ctx}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		a.help(env.Stdout)
		if len(args) == 0 {
			return ExitUsage
		}
		return ExitOK
	}
	if args[0] == "--version" {
		_, _ = fmt.Fprintln(env.Stdout, a.versionLine())
		return ExitOK
	}
	cmd, ok := commands[args[0]]
	if !ok {
		msg := fmt.Sprintf("unknown command %q; dropshelf help lists them", args[0])
		if strings.HasPrefix(args[0], "-") {
			msg = fmt.Sprintf("%s is not a command: flags go after the command, as in dropshelf push %s", args[0], args[0])
		}
		if jsonRequested(args) {
			writeErrorDoc(env.Stdout, nil, ExitUsage, msg)
		}
		_, _ = fmt.Fprintln(env.Stderr, "dropshelf: "+msg)
		return ExitUsage
	}
	err := cmd.run(a, args[1:])
	// A report already printed is the whole answer, a failure in it included.
	var rep reported
	if errors.As(err, &rep) {
		return rep.code
	}
	if args[0] != "version" && args[0] != "upgrade" && args[0] != "doctor" {
		a.versionHint(err)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		msg := a.describe(err) + a.fetchPointer(args[0], err)
		if a.json || jsonRequested(args[1:]) {
			writeErrorDoc(env.Stdout, err, exitFor(err), msg)
		}
		_, _ = fmt.Fprintln(env.Stderr, "dropshelf: "+msg)
	}
	return exitFor(err)
}

// describe is an error as the person reads it.
func (a *app) describe(err error) string {
	var p *client.Problem
	if errors.As(err, &p) && p.Status == http.StatusUnauthorized {
		return "the instance did not accept your sign-in: run dropshelf login, or check DROPSHELF_TOKEN"
	}
	return err.Error()
}

// fetchPointer follows a refusal of a command only a drop's owner or editor runs, where fetch
// reads the same thing for anybody who may open the drop: a member who asks a question of a
// drop they do not edit is otherwise left with no way on.
func (a *app) fetchPointer(cmd string, err error) string {
	var p *client.Problem
	if !errors.As(err, &p) || p.Status != http.StatusForbidden || !strings.Contains(p.Detail, "Only the owner, an editor or an admin") {
		return ""
	}
	path := map[string]string{"db": "/_dropshelf/db/<collection>", "ls": "/<path>", "cat": "/<path>"}[cmd]
	if path == "" {
		return ""
	}
	drop := ""
	if a.drop != "" {
		drop = " -d " + a.drop
	}
	return "\nIf you may open the drop, dropshelf fetch " + path + drop + " reads what its pages read."
}

// helpGroups is the order root help lists the commands in: by the job a person has in mind, since
// an alphabetical list puts completion beside checkout and leaves the reader to find the workflow.
// Every command is in exactly one group, which a test holds.
var helpGroups = []struct {
	title string
	names []string
}{
	{"Work on a folder", []string{"push", "publish", "pull", "status", "diff", "link", "unlink", "checkout"}},
	{"Look at a drop", []string{"list", "get", "versions", "ls", "cat", "open", "fetch"}},
	{"Share it and answer feedback", []string{"share", "comments", "set", "rename", "rm"}},
	{"A drop's data", []string{"db", "assets", "sources", "queries", "connections", "migrate"}},
	{"Guides and setup", []string{"guide", "types", "skills", "login", "logout", "whoami", "doctor", "version", "upgrade", "completion"}},
}

func (a *app) help(w io.Writer) {
	_, _ = fmt.Fprintln(w, "dropshelf: push a folder to a drop, publish it, and pull what others published.")
	_, _ = fmt.Fprintln(w, "\nPublish a new drop from its built folder, live at once:")
	_, _ = fmt.Fprintln(w, "  dropshelf push --type site --slug lunch-votes --note \"First version\"")
	_, _ = fmt.Fprintln(w, "\nChange a drop that exists, starting in an empty folder:")
	_, _ = fmt.Fprintln(w, "  dropshelf link lunch-votes                  brings its published files")
	_, _ = fmt.Fprintln(w, "  dropshelf push --note \"Fixed the header\"    a draft, with only what changed")
	_, _ = fmt.Fprintln(w, "  dropshelf publish                           makes that draft live")
	for _, g := range helpGroups {
		_, _ = fmt.Fprintf(w, "\n%s:\n", g.title)
		for _, n := range g.names {
			_, _ = fmt.Fprintf(w, "  %-11s %s\n", n, commands[n].summary)
		}
	}
	_, _ = fmt.Fprintln(w, "\nEvery command takes --json, --instance URL and -d SLUG. dropshelf <command> -h shows its flags.")
}

// flags is a command's flag set with the global flags on it.
func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.env.Stderr)
	fs.BoolVar(&a.json, "json", false, "print JSON")
	fs.StringVar(&a.instance, "instance", "", "the instance's URL")
	fs.StringVar(&a.drop, "d", "", "the drop, by its slug, instead of the folder's link")
	a.parsed = fs
	fs.Usage = func() { a.printUsage(name, fs) }
	return fs
}

// printUsage is a command's -h: how it is called, positional arguments included, then its flags.
func (a *app) printUsage(name string, fs *flag.FlagSet) {
	w := fs.Output()
	cmd, _, _ := strings.Cut(name, " ")
	// A command with subcommands prints its usage lines, the subcommand's own when one is named.
	if text, ok := map[string]string{"db": dbUsage, "connections": connectionsUsage, "sources": sourcesUsage, "queries": queriesUsage, "migrate": migrateUsage}[cmd]; ok {
		for _, line := range strings.Split(text, "\n") {
			if name == cmd || strings.HasPrefix(line, "dropshelf "+name+" ") {
				_, _ = fmt.Fprintln(w, line)
			}
		}
	} else if c, ok := commands[cmd]; ok {
		_, _ = fmt.Fprintf(w, "dropshelf %s: %s\n", cmd, c.summary)
	}
	_, _ = fmt.Fprintln(w, "\nFlags:")
	fs.PrintDefaults()
}

// subcommand finds a command's subcommand, the first argument that is not a global flag or its
// value, so flags may come before it as they may everywhere else: "db -d votes find ballots" is a
// find. It answers "" when there is none, and the arguments without it.
func (a *app) subcommand(args []string) (string, []string) {
	// a.flags binds the global flags' values; defining them resets those, so they are put back.
	json, instance, drop := a.json, a.instance, a.drop
	globals := a.flags("")
	a.json, a.instance, a.drop = json, instance, drop
	for i := 0; i < len(args); i++ {
		x := args[i]
		if x == "--" {
			break
		}
		if strings.HasPrefix(x, "-") {
			name := strings.TrimLeft(x, "-")
			if f := globals.Lookup(name); f != nil && !strings.Contains(name, "=") {
				if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
					i++ // its value is the next argument
				}
			}
			continue
		}
		return x, append(append([]string{}, args[:i]...), args[i+1:]...)
	}
	return "", args
}

// parse parses flags wherever they appear among the arguments, and answers the positional ones.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		dd := -1
		for i, x := range args {
			if x == "--" {
				dd = i
				break
			}
		}
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usage("%v", err)
		}
		rest := fs.Args()
		// The parse stopped at "--" and consumed it: everything after it is positional.
		if dd >= 0 && len(rest) == len(args)-dd-1 {
			return append(pos, rest...), nil
		}
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// out writes v as JSON with --json, else the sentence or table text.
func (a *app) out(v any, text string) error {
	if a.json {
		enc := json.NewEncoder(a.env.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_, err := io.WriteString(a.env.Stdout, text)
	return err
}

// note writes a line for the person to stderr, which --json output never mixes with.
func (a *app) note(format string, args ...any) {
	_, _ = fmt.Fprintf(a.env.Stderr, format+"\n", args...)
}

// configDir is $XDG_CONFIG_HOME/dropshelf, or ~/.config/dropshelf.
func configDir(getenv func(string) string) string {
	if d := getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "dropshelf")
	}
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".config", "dropshelf")
}

// config is the CLI's config.json. Every CLI on the machine shares it, so a write keeps the keys it
// does not know (extra), such as one a newer CLI added: it is read, changed and written back whole.
type config struct {
	Instance string
	Skills   skillsConfig
	extra    map[string]json.RawMessage
}

// skillsConfig is what the person decided about the CLI's skill: the agents they declined it for,
// which login does not ask about again.
type skillsConfig struct {
	Declined []string `json:"declined,omitempty"`
}

func (a *app) readConfig() config {
	c := config{extra: map[string]json.RawMessage{}}
	b, err := os.ReadFile(filepath.Join(configDir(a.env.Getenv), "config.json"))
	if err != nil || json.Unmarshal(b, &c.extra) != nil {
		c.extra = map[string]json.RawMessage{}
		return c
	}
	if raw, ok := c.extra["instance"]; ok {
		_ = json.Unmarshal(raw, &c.Instance)
	}
	if raw, ok := c.extra["skills"]; ok {
		_ = json.Unmarshal(raw, &c.Skills)
	}
	return c
}

// writeConfig writes c over what it read, atomically: a temporary file beside config.json, then a
// rename, so a write cut short leaves the old one.
func (a *app) writeConfig(c config) error {
	dir := configDir(a.env.Getenv)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	all := map[string]json.RawMessage{}
	for k, v := range c.extra {
		all[k] = v
	}
	set := func(key string, v any, empty bool) {
		if empty {
			delete(all, key)
			return
		}
		b, _ := json.Marshal(v)
		all[key] = b
	}
	set("instance", c.Instance, c.Instance == "")
	set("skills", c.Skills, len(c.Skills.Declined) == 0)
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	// A config.json kept as a symlink (by a dotfile manager) is written through: its target is
	// replaced, and the link stays.
	path := filepath.Join(dir, "config.json")
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".config.json.*")
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(f.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(f.Name(), 0o600); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return nil
}

// normalInstance is an instance URL as the CLI keys it: a scheme and host in lower case, no query,
// no trailing slash.
func normalInstance(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return strings.TrimRight(s, "/")
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.RawQuery, u.Fragment, u.User = "", "", nil
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

// instanceURL is the instance this run talks to: --instance, then the folder's link, then
// DROPSHELF_URL, then the last one signed in to.
func (a *app) instanceURL() (string, error) {
	if a.instance != "" {
		return normalInstance(a.instance), nil
	}
	l, err := a.folderLink()
	if err != nil {
		return "", err
	}
	if l != nil && l.Instance != "" {
		a.linked = true
		return normalInstance(l.Instance), nil
	}
	if u := a.env.Getenv("DROPSHELF_URL"); u != "" {
		return normalInstance(u), nil
	}
	if c := a.readConfig(); c.Instance != "" {
		return normalInstance(c.Instance), nil
	}
	return "", usage("no instance: run dropshelf login <instance>, or pass --instance")
}

// folderLink is the link of the folder the command runs in; Task 22 fills it in.
var folderLinkHook func(a *app) (*Link, error)

func (a *app) folderLink() (*Link, error) {
	if folderLinkHook == nil {
		return nil, nil
	}
	return folderLinkHook(a)
}

// client is a client for the instance, signed in as this machine's stored login or DROPSHELF_TOKEN.
func (a *app) client() (*client.Client, string, error) {
	instance, err := a.instanceURL()
	if err != nil {
		return nil, "", err
	}
	c := &client.Client{BaseURL: instance, HTTP: a.watchVersion(instance), UserAgent: compat.UserAgentPrefix + a.env.Version}
	c.Token = func(ctx context.Context) (string, error) { return a.token(ctx, c, instance) }
	return c, instance, nil
}

// token is the bearer credential: DROPSHELF_TOKEN, which is never stored, or the stored login,
// refreshed once when its access token has expired.
func (a *app) token(ctx context.Context, c *client.Client, instance string) (string, error) {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	if t := a.env.Getenv("DROPSHELF_TOKEN"); t != "" {
		// An environment token goes only to the instance it was given for, never to one a folder's
		// link names: a checked-out link.json could otherwise name any host.
		bound := normalInstance(a.env.Getenv("DROPSHELF_URL"))
		if a.instance != "" {
			bound = normalInstance(a.instance)
		}
		if bound == "" || bound != instance {
			return "", usage("DROPSHELF_TOKEN is sent only to the instance DROPSHELF_URL or --instance names, and %s is not it", instance)
		}
		return t, nil
	}
	cred := a.cachedCred
	if cred == nil || a.cachedFor != instance {
		var err error
		if cred, err = a.env.Creds.Get(instance); err != nil {
			return "", err
		}
	}
	if cred == nil {
		if a.linked {
			// A folder can arrive with a link naming any host: send it nothing, not even a plan
			// carrying files, until someone signs in there on purpose.
			return "", &exitError{code: ExitSignIn, msg: fmt.Sprintf("not signed in to %s, which this folder's link names: run dropshelf login %s first", instance, instance)}
		}
		return "", nil
	}
	a.cachedCred, a.cachedFor = cred, instance
	if cred.PAT || cred.RefreshToken == "" || a.env.Now().Add(30*time.Second).Before(cred.ExpiresAt) || a.refresh {
		return cred.AccessToken, nil
	}
	a.refresh = true
	t, err := c.Refresh(ctx, cred.RefreshToken, a.env.Now())
	if err != nil {
		return "", errSignIn
	}
	next := &Credentials{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, ExpiresAt: t.ExpiresAt}
	if err := a.env.Creds.Put(instance, next); err != nil {
		return "", err
	}
	a.cachedCred = next
	return next.AccessToken, nil
}
