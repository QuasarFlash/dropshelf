package mcpkind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Options are what the kind needs from the server it runs in.
type Options struct {
	// Client makes the calls and holds members' connections.
	Client *Client
	// PublicURL is the dashboard's address, for telling a member where to connect.
	PublicURL string
	// AllowHTTP is the instance's connectors.mcp.allowHTTP.
	AllowHTTP bool
}

var options atomic.Pointer[Options]

// Setup gives the kind its server. The kind is registered from init, before any configuration is
// read, so the server calls this once it has one.
func Setup(o Options) { options.Store(&o) }

func opts() Options {
	if o := options.Load(); o != nil {
		return *o
	}
	return Options{}
}

// kind is the connector kind of MCP sources.
type kind struct{}

func init() { connector.RegisterKind(kind{}) }

func (kind) Name() string { return "mcp" }

func (kind) Owns(driver string) bool { return driver == Driver }

// DriverNames is the one driver name a source of this kind has.
func (kind) DriverNames() []string { return []string{Driver} }

func (kind) ValidateSource(_ string, cfg, stored json.RawMessage) error {
	c, err := ParseConfigOver(cfg, stored)
	if err != nil {
		return err
	}
	return c.CheckURL(opts().AllowHTTP)
}

// ValidateSecret takes any client secret: only the sign-in server can say whether it is right.
func (kind) ValidateSecret(string, []byte) error { return nil }

func (kind) SecretRequired() bool { return false }

func (kind) ValidateDef(def connector.QueryDef) error {
	switch {
	case def.SQL != "":
		return fmt.Errorf("query %s has sql, and its source %s calls tools; give it a tool and args", def.Name, def.Source)
	case def.As != "":
		return fmt.Errorf("query %s has as, which is for a statement; a call runs with a member's own access", def.Name)
	case def.Tool == "":
		return fmt.Errorf("query %s names no tool", def.Name)
	}
	return nil
}

func refuse(query, format string, args ...any) error {
	return &connector.CheckError{Query: query, Msg: fmt.Sprintf(format, args...)}
}

// Check holds one call to its source's rules (design section 6.3) and binds it to no one: each
// visitor's call runs on the connection the access resolver answers, so the writer needs no
// connection of their own.
func (kind) Check(ctx context.Context, c *connector.Checker, in connector.CheckInput) (store.DropQuery, error) {
	def, src := in.Def, in.Source
	var none store.DropQuery
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return none, refuse(def.Name, "query %s uses source %s, whose configuration cannot be read", def.Name, src.Name)
	}
	if in.Visibility == store.VisibilityPublic && cfg.Drops == DropsRestricted {
		return none, refuse(def.Name, "query %s uses source %s, which is for restricted or private drops only; restrict the drop first", def.Name, src.Name)
	}
	if def.Cache != 0 && def.Cache < src.CacheMin {
		return none, refuse(def.Name, "query %s asks for cache %s, below source %s's minimum of %s", def.Name, def.Cache, src.Name, src.CacheMin)
	}
	if !cfg.Allows(def.Tool) {
		return none, refuse(def.Name, "query %s calls tool %s, which source %s does not allow; allowed: %s", def.Name, def.Tool, src.Name, toolList(cfg.Tools))
	}
	uses, err := Scan(def.Args, def.Params)
	if err != nil {
		return none, refuse(def.Name, "query %s: %v", def.Name, err)
	}
	q := store.DropQuery{Name: def.Name, SourceID: src.ID, Tool: def.Tool, Args: def.Args,
		SQLHash: Hash(src.ID, def.Tool, def.Args, def.Params), ViewerParams: uses.Viewer}
	if q.ViewerParams == nil {
		q.ViewerParams = []string{}
	}
	params := def.Params
	if params == nil {
		params = []connector.Param{}
	}
	if q.Params, err = json.Marshal(params); err != nil {
		return none, err
	}
	if def.Cache != 0 {
		cache := def.Cache
		q.Cache = &cache
	}
	if cfg.NoSignIn() {
		// Nobody signs in: the tool's word can be read with no credential.
		if err := lookAt(ctx, src, cfg, def); err != nil {
			return none, err
		}
	}
	if def.Listed {
		if err := lookAtListed(ctx, src, cfg, def, in.Principal.UserID); err != nil {
			return none, err
		}
	}
	return q, nil
}

// lookAtListed holds a listed call to a tool that says it only reads, whatever the source lets a
// page call: a listed call is run for a member's agent, with nobody looking at a page. The tool's
// word is read with no credential on a server that asks nobody to sign in, and with the writer's
// own connection on one that does. Like lookAt it only tells a mistake early: a writer with no
// connection, or a server that does not answer just now, stops nothing, and the run holds the rule.
func lookAtListed(ctx context.Context, src *store.ConnectorSource, cfg Config, def connector.QueryDef, userID string) error {
	c := opts().Client
	if c == nil {
		return nil
	}
	if cfg.NoSignIn() {
		userID = ""
	} else if userID == "" {
		return nil
	}
	tools, ok := looked(ctx, c, src, userID)
	if !ok {
		return nil
	}
	for _, t := range tools {
		if t.Name != def.Tool {
			continue
		}
		if !t.ReadOnly {
			return refuse(def.Name, "query %s is listed and calls tool %s, which does not say that it only reads; a listed query may call only a tool that does", def.Name, def.Tool)
		}
		return nil
	}
	return refuse(def.Name, "query %s is listed and calls tool %s, which source %s does not have", def.Name, def.Tool, src.Name)
}

// lookAt reads the tools of a server that asks nobody to sign in, on a source that takes every tool
// that says it only reads or takes them all, so that a writer hears of a mistake when they publish.
// The run holds the rule; this only tells it early, so a server that does not answer just now stops
// nothing.
func lookAt(ctx context.Context, src *store.ConnectorSource, cfg Config, def connector.QueryDef) error {
	c := opts().Client
	if (cfg.Allow != AllowReadOnly && cfg.Allow != AllowAll) || c == nil {
		return nil
	}
	tools, ok := looked(ctx, c, src, "")
	if !ok {
		return nil
	}
	for _, t := range tools {
		if t.Name != def.Tool {
			continue
		}
		if cfg.Allow == AllowReadOnly && !t.ReadOnly {
			return refuse(def.Name, "query %s calls tool %s, which does not say that it only reads; source %s lets a drop call only tools that do", def.Name, def.Tool, src.Name)
		}
		return nil
	}
	return refuse(def.Name, "query %s calls tool %s, which source %s does not have", def.Name, def.Tool, src.Name)
}

const lookTimeout = 10 * time.Second

// lookKept is how long one reading of a server's tools serves the publish checks that follow it:
// long enough for a file of many queries to read the server once, and a server that does not answer
// to be asked once.
const lookKept = 30 * time.Second

type look struct {
	tools []ToolInfo
	ok    bool
	at    time.Time
}

var looks = struct {
	sync.Mutex
	m map[string]look
}{m: map[string]look{}}

// ForgetLooks drops what the publish checks remember of servers' tools.
func ForgetLooks() {
	looks.Lock()
	defer looks.Unlock()
	clear(looks.m)
}

// looked is the tools of src, read at most once in a while: with no credential when userID is
// empty, else with that member's connection, and kept for that member alone.
func looked(ctx context.Context, c *Client, src *store.ConnectorSource, userID string) ([]ToolInfo, bool) {
	key := src.ID + "|" + src.UpdatedAt.String() + "|" + userID
	now := c.now()
	looks.Lock()
	if l, hit := looks.m[key]; hit && now.Sub(l.at) < lookKept {
		looks.Unlock()
		return l.tools, l.ok
	}
	looks.Unlock()
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	tools, err := c.Tools(ctx, src, userID)
	if errors.Is(err, connector.ErrNotConnected) || errors.Is(err, connector.ErrNeedsReauth) {
		// The member has no connection to read with. That is not a reading of the server, and it
		// ends the moment they connect: it is not kept.
		return nil, false
	}
	looks.Lock()
	defer looks.Unlock()
	if len(looks.m) > 256 {
		clear(looks.m)
	}
	looks.m[key] = look{tools: tools, ok: err == nil, at: now}
	return tools, err == nil
}

func toolList(tools []string) string {
	if len(tools) == 0 {
		return "none yet"
	}
	return strings.Join(tools, ", ")
}

// Holds is whether the source's policy holds new calls. A policy this build does not have holds
// them: waiting is the safe reading of a rule it cannot apply.
func (kind) Holds(_ store.DropQuery, src *store.ConnectorSource) bool {
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return true
	}
	p, ok := connector.LookupPolicy(cfg.Policy)
	return !ok || p.Holds
}

func (kind) RestrictedOnly(_ store.DropQuery, src *store.ConnectorSource) bool {
	cfg, err := StoredConfig(src.Config)
	return err != nil || cfg.Drops == DropsRestricted
}

// OwnAccessAllowed is whether a visitor may run the call on their own connection: while the source
// still allows its tool.
func (kind) OwnAccessAllowed(q *store.DropQuery, src *store.ConnectorSource) bool {
	cfg, err := StoredConfig(src.Config)
	return err == nil && q.Tool != "" && cfg.Allows(q.Tool)
}

// NoSignIn is whether the source's server asks nobody to sign in.
func (kind) NoSignIn(src *store.ConnectorSource) bool {
	cfg, err := StoredConfig(src.Config)
	return err == nil && cfg.NoSignIn()
}

// Args fills the call's args from the request: declared parameters parsed to their types, the
// visitor's values added, every placeholder replaced. The one argument is the filled args.
func (kind) Args(q *store.DropQuery, _ *store.ConnectorSource, values url.Values, v connector.Viewer, now time.Time) ([]any, error) {
	var params []connector.Param
	if len(q.Params) > 0 {
		if err := json.Unmarshal(q.Params, &params); err != nil {
			return nil, err
		}
	}
	vals, err := connector.ParseValues(params, values, now)
	if err != nil {
		return nil, err
	}
	for _, name := range q.ViewerParams {
		vals[name] = connector.ViewerValue(name, v)
	}
	filled, err := Fill(q.Args, params, vals)
	if err != nil {
		return nil, err
	}
	return []any{filled}, nil
}

// Run calls the tool once, on the connection of the member the request names, within the source's
// concurrency, timeout and size limits.
func (kind) Run(ctx context.Context, rt *connector.Runtime, req connector.RunRequest) ([]byte, error) {
	start := rt.Clock()
	c := opts().Client
	if c == nil {
		err := errors.New("mcp: this server has no client for MCP sources")
		rt.Observe(req, start, err)
		return nil, err
	}
	args, ok := json.RawMessage(nil), len(req.Args) == 1
	if ok {
		args, ok = req.Args[0].(json.RawMessage)
	}
	if !ok {
		err := errors.New("mcp: a call runs with its filled args")
		rt.Observe(req, start, err)
		return nil, err
	}
	if req.As == "" && !connector.SourceNeedsNoSignIn(req.Source) {
		// Nobody's connection to run on: the same answer as a member who has none.
		return nil, connector.ErrNotConnected
	}
	release, err := rt.Slot(ctx, req.Source)
	if err != nil {
		if errors.Is(err, connector.ErrBusy) {
			rt.Observe(req, start, err)
		}
		return nil, err
	}
	defer release()
	cctx, cancel := context.WithTimeout(ctx, req.Source.Timeout)
	defer cancel()
	call := c.Call
	if req.Ask {
		call = c.CallReadOnly
	}
	out, err := call(cctx, req.Source, req.As, req.Query.Tool, args, req.Source.MaxBytes)
	rt.Observe(req, start, err)
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, len(out)+12)
	body = append(body, `{"result":`...)
	body = append(body, out...)
	return append(body, '}'), nil
}
