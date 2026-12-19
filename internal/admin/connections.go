package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// kindSQL is the kind whose sources are databases; every other kind's sources sign each member in.
const kindSQL = "sql"

// toolsFor is how long the list of a server's tools, as one member sees it, is kept.
const toolsFor = 10 * time.Minute

type toolsEntry struct {
	tools []mcpkind.ToolInfo
	at    time.Time
}

// toolsCache keeps each member's view of each source's tools for a while: describing a source and
// checking a change to its tools both read it.
type toolsCache struct {
	mu sync.Mutex
	m  map[string]toolsEntry
}

func (s *Service) needMCP() error {
	if err := s.needConnectors(); err != nil {
		return err
	}
	if s.MCP == nil {
		return errors.New("admin: this server has no client for MCP sources")
	}
	return nil
}

// mcpSource is the MCP source named name; any other kind of source is not found.
func (s *Service) mcpSource(ctx context.Context, name string) (*store.ConnectorSource, mcpkind.Config, error) {
	src, err := s.Store.Connectors().GetSourceByName(ctx, name)
	if err != nil {
		return nil, mcpkind.Config{}, err
	}
	if src.Kind == kindSQL || connector.BuiltIn(src) {
		return nil, mcpkind.Config{}, store.ErrNotFound
	}
	cfg, err := mcpkind.StoredConfig(src.Config)
	if err != nil {
		return nil, mcpkind.Config{}, err
	}
	return src, cfg, nil
}

// MemberConnection is one MCP source as a member sees it: whether they are connected.
type MemberConnection struct {
	Source, URL, Auth string
	// State is the connection's state, empty when the member has none.
	State       string
	LastError   string
	ConnectedAt *time.Time
}

// Connections lists every MCP source with p's connection to it. Every member may connect to every
// MCP source: the server decides what each of them sees.
func (s *Service) Connections(ctx context.Context, p auth.Principal) ([]MemberConnection, error) {
	if err := s.needConnectors(); err != nil {
		return nil, err
	}
	all, err := s.Store.Connectors().ListSources(ctx)
	if err != nil {
		return nil, err
	}
	conns, err := s.Store.Connectors().ConnectionsByUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	bySource := map[string]store.Connection{}
	for _, c := range conns {
		bySource[c.SourceID] = c
	}
	out := []MemberConnection{}
	for _, src := range all {
		if src.Kind == kindSQL || connector.BuiltIn(&src) || connector.SourceNeedsNoSignIn(&src) {
			// Nothing to connect to: a database, or a server that asks nobody to sign in.
			continue
		}
		cfg, err := mcpkind.StoredConfig(src.Config)
		if err != nil {
			continue
		}
		mc := MemberConnection{Source: src.Name, URL: cfg.URL, Auth: cfg.Auth}
		if c, ok := bySource[src.ID]; ok {
			at := c.ConnectedAt
			mc.State, mc.LastError, mc.ConnectedAt = c.State, c.LastError, &at
		}
		out = append(out, mc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, nil
}

// connected records a connection made. Answers cached for an earlier connection of this member go,
// since the new one may see something else; nobody else's do.
func (s *Service) connected(ctx context.Context, a Actor, src *store.ConnectorSource) {
	s.forgetTools(src.ID, a.UserID)
	s.invalidate(ctx, connector.Invalidation{SourceID: src.ID, Member: a.UserID})
	s.event(a, "connector.connection.create", "source", src.Name, nil)
}

// ConnectWithToken connects a member to a source with a token they pasted.
func (s *Service) ConnectWithToken(ctx context.Context, a Actor, source, token string) error {
	if err := s.needMCP(); err != nil {
		return err
	}
	src, cfg, err := s.mcpSource(ctx, source)
	if err != nil {
		return err
	}
	if cfg.NoSignIn() {
		return inputErr("Source %s asks nobody to sign in: there is nothing to connect to.", src.Name)
	}
	if cfg.Auth != mcpkind.AuthToken {
		return inputErr("Source %s signs members in with OAuth; it takes no pasted token.", src.Name)
	}
	if strings.TrimSpace(token) == "" {
		return inputErr("The token is empty.")
	}
	if err := s.MCP.UseToken(ctx, src, a.UserID, strings.TrimSpace(token)); err != nil {
		if errors.Is(err, connector.ErrNeedsReauth) {
			return inputErr("Source %s did not accept that token.", src.Name)
		}
		return inputErr("Source %s could not be reached with that token: %s", src.Name, sourceWords(err))
	}
	s.connected(ctx, a, src)
	return nil
}

// BeginConnect starts a member's OAuth sign-in to a source and returns where to send them.
func (s *Service) BeginConnect(ctx context.Context, a Actor, source, redirectURI, returnTo string) (string, mcpkind.Pending, error) {
	if err := s.needMCP(); err != nil {
		return "", mcpkind.Pending{}, err
	}
	src, cfg, err := s.mcpSource(ctx, source)
	if err != nil {
		return "", mcpkind.Pending{}, err
	}
	if cfg.NoSignIn() {
		return "", mcpkind.Pending{}, inputErr("Source %s asks nobody to sign in: there is nothing to connect to.", src.Name)
	}
	if cfg.Auth != mcpkind.AuthOAuth {
		return "", mcpkind.Pending{}, inputErr("Source %s takes a token, not a sign-in; paste one to connect.", src.Name)
	}
	authURL, p, err := s.MCP.Begin(ctx, src, a.UserID, redirectURI, returnTo)
	if err != nil {
		return "", mcpkind.Pending{}, inputErr("The sign-in to source %s could not be started: %s", src.Name, sourceWords(err))
	}
	return authURL, p, nil
}

// FinishConnect completes the sign-in p began, for the member who returned. It answers the source's
// name, for the page the member lands on.
func (s *Service) FinishConnect(ctx context.Context, a Actor, p mcpkind.Pending, redirectURI, state, code string) (string, error) {
	if err := s.needMCP(); err != nil {
		return "", err
	}
	src, err := s.Store.Connectors().GetSource(ctx, p.SourceID)
	if err != nil {
		return "", err
	}
	if err := s.MCP.Finish(ctx, src, p, a.UserID, redirectURI, state, code); err != nil {
		return src.Name, inputErr("The sign-in to source %s did not finish: %s", src.Name, sourceWords(err))
	}
	s.connected(ctx, a, src)
	return src.Name, nil
}

// Disconnect forgets a member's connection to a source. Drops that call it stop loading data for
// that member until they connect again.
func (s *Service) Disconnect(ctx context.Context, a Actor, source string) error {
	if err := s.needMCP(); err != nil {
		return err
	}
	src, _, err := s.mcpSource(ctx, source)
	if err != nil {
		return err
	}
	if err := s.MCP.Disconnect(ctx, src.ID, a.UserID); err != nil {
		return err
	}
	s.forgetTools(src.ID, a.UserID)
	// The answers cached for this member's connection go too, so their next call finds it gone.
	s.invalidate(ctx, connector.Invalidation{SourceID: src.ID, Member: a.UserID})
	s.event(a, "connector.connection.delete", "source", src.Name, nil)
	return nil
}

func (s *Service) forgetTools(sourceID, userID string) {
	s.rechecks().tools.mu.Lock()
	delete(s.rechecks().tools.m, sourceID+"|"+userID)
	s.rechecks().tools.mu.Unlock()
}

// toolsOf is the server's tools as userID sees them, from the cache unless fresh.
func (s *Service) toolsOf(ctx context.Context, src *store.ConnectorSource, userID string, fresh bool) ([]mcpkind.ToolInfo, error) {
	key := src.ID + "|" + userID
	if !fresh {
		s.rechecks().tools.mu.Lock()
		e, ok := s.rechecks().tools.m[key]
		s.rechecks().tools.mu.Unlock()
		if ok && s.Now().Sub(e.at) < toolsFor {
			return e.tools, nil
		}
	}
	tools, err := s.MCP.Tools(ctx, src, userID)
	if err != nil {
		return nil, err
	}
	s.rechecks().tools.mu.Lock()
	if s.rechecks().tools.m == nil {
		s.rechecks().tools.m = map[string]toolsEntry{}
	}
	s.rechecks().tools.m[key] = toolsEntry{tools: tools, at: s.Now()}
	s.rechecks().tools.mu.Unlock()
	return tools, nil
}

// SourceTools is what a member's agent reads to write a call: the tools drops may call on the
// source, each with its description and input schema, read with p's own connection. An admin gets
// every tool the server offers, to choose among them. connector.ErrNotConnected and ErrNeedsReauth
// are p's to fix by connecting.
func (s *Service) SourceTools(ctx context.Context, p auth.Principal, source string) ([]mcpkind.ToolInfo, error) {
	if err := s.needMCP(); err != nil {
		return nil, err
	}
	src, cfg, err := s.mcpSource(ctx, source)
	if err != nil {
		return nil, err
	}
	tools, err := s.toolsOf(ctx, src, p.UserID, false)
	if err != nil {
		return nil, err
	}
	if p.Admin {
		return tools, nil
	}
	out := []mcpkind.ToolInfo{}
	for _, t := range tools {
		// What a drop may call: a listed tool, or on a source that takes them all, one that says
		// it only reads.
		if cfg.Allows(t.Name) && (cfg.Allow != mcpkind.AllowReadOnly || t.ReadOnly) {
			out = append(out, t)
		}
	}
	return out, nil
}

// RunTool is run_query on an MCP source: one allowed tool, called once on p's own connection, never
// cached, counted under the drop "-".
func (s *Service) RunTool(ctx context.Context, p auth.Principal, source, tool string, args json.RawMessage) (json.RawMessage, error) {
	if err := s.needMCP(); err != nil {
		return nil, err
	}
	src, cfg, err := s.mcpSource(ctx, source)
	if err != nil {
		return nil, err
	}
	if !cfg.Allows(tool) {
		// The same refusal as a tool the server stops for not saying it only reads, so a caller reads
		// one problem for both: the source does not allow it, and an admin decides that.
		return nil, fmt.Errorf("%w: tool %s is not one source %s allows; allowed: %s", connector.ErrToolNotAllowed, tool, src.Name, strings.Join(cfg.Tools, ", "))
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if len(args) > mcpkind.MaxArgsBytes {
		return nil, inputErr("The args are larger than 64 KiB.")
	}
	cctx, cancel := context.WithTimeout(ctx, src.Timeout)
	defer cancel()
	return s.MCP.Call(cctx, src, p.UserID, tool, args, src.MaxBytes)
}

// checkMCPInput holds a change to an MCP source to what such a source may be: no grants, and tools
// added only by an admin who is connected and can see what each one says about itself.
func (s *Service) checkMCPInput(ctx context.Context, a Actor, cur *store.ConnectorSource, in SourceInput) error {
	if in.Driver != mcpkind.Driver {
		return nil
	}
	if len(in.Grants) > 0 {
		return inputErr("An MCP source takes no grants: the server decides what each member may see.")
	}
	var stored json.RawMessage
	if cur != nil && cur.Kind != kindSQL {
		stored = cur.Config
	}
	cfg, err := mcpkind.ParseConfigOver(in.Config, stored)
	if err != nil {
		return inputErr("%v", err)
	}
	had := map[string]bool{}
	if cur != nil {
		if old, err := mcpkind.StoredConfig(cur.Config); err == nil {
			if !sameServer(old, cfg) {
				// Another server: what was allowed on the old one says nothing about this one, and
				// nobody is connected to it yet to say what its tools are.
				if len(cfg.Tools) > 0 {
					return inputErr("Changing a source's address or how members sign in forgets every member's connection and its tools: save the change with no tools (and allow listed, to choose them again), then connect and choose them again.")
				}
				return nil
			}
			for _, t := range old.Tools {
				had[t] = true
			}
		}
	}
	var added []string
	for _, t := range cfg.Tools {
		if !had[t] {
			added = append(added, t)
		}
	}
	if len(added) == 0 {
		return nil
	}
	if cur == nil {
		return inputErr("A new MCP source starts with no tools: save it, connect to it, then choose its tools.")
	}
	if a.UserID == "" || s.MCP == nil {
		return inputErr("Tools are added by an admin who is connected to the source.")
	}
	offered, err := s.toolsOf(ctx, cur, a.UserID, true)
	if errors.Is(err, connector.ErrNotConnected) || errors.Is(err, connector.ErrNeedsReauth) {
		return inputErr("Connect to source %s to choose its tools: the list is read with your own connection.", cur.Name)
	}
	if err != nil {
		return inputErr("Source %s's tools could not be read: %s", cur.Name, sourceWords(err))
	}
	byName := map[string]mcpkind.ToolInfo{}
	for _, t := range offered {
		byName[t.Name] = t
	}
	for _, name := range added {
		t, ok := byName[name]
		switch {
		case !ok:
			return inputErr("Tool %s is not one source %s offers.", name, cur.Name)
		case t.Writes:
			return inputErr("Tool %s does not say it only reads, so a drop may not call it.", name)
		}
	}
	return nil
}

// recheckNow re-decides a source's served queries before the caller answers.
func (s *Service) recheckNow(ctx context.Context, a Actor, sourceID string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recheckTimeout)
	defer cancel()
	if _, err := s.recheck(rctx, a, sourceID, "", nil); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log().Error("a source's queries could not be re-checked", "source", sourceID, "error", err)
	}
}

// ConnectionLost forgets what a member's connection to a source was known to offer, once a run
// finds that it needs a sign-in again.
func (s *Service) ConnectionLost(sourceID, userID string) {
	if s.Connectors == nil {
		return
	}
	s.forgetTools(sourceID, userID)
}

// recheckMembers decides the served queries of a source whose members each sign in. A query may run
// while its tool is one the source allows: each visitor's call runs on their own connection.
func (s *Service) recheckMembers(ctx context.Context, a Actor, src *store.ConnectorSource, qs []store.ServedQuery) (Impact, error) {
	var impact Impact
	cfg, cfgErr := mcpkind.StoredConfig(src.Config)
	drops := map[string]bool{}
	blockedIn := map[string]store.ServedQuery{}
	now := s.Now()
	failed := 0
	for _, q := range qs {
		reason := ""
		switch {
		case cfgErr != nil:
			reason = fmt.Sprintf("source %s's configuration cannot be read", src.Name)
		case q.Tool != "" && !cfg.Allows(q.Tool):
			reason = fmt.Sprintf("calls tool %s, which source %s no longer allows", q.Tool, src.Name)
		}
		switch {
		case reason != "" && q.State != store.QueryBlocked:
			wrote, err := s.block(ctx, a, src, q, reason, now)
			if err != nil {
				failed++
			}
			if !wrote {
				continue
			}
			impact.Blocked++
			drops[q.DropID] = true
			if _, ok := blockedIn[q.DropID]; !ok {
				blockedIn[q.DropID] = q
			}
		case reason != "" && q.Reason != reason:
			// Blocked for another reason before: it stays blocked, for today's.
			if err := s.reblock(ctx, src, q, reason, now); err != nil {
				failed++
				continue
			}
			impact.Blocked++
			drops[q.DropID] = true
		case reason == "" && q.State == store.QueryBlocked:
			wrote, err := s.restore(ctx, a, src, q, now)
			if err != nil {
				failed++
			}
			if !wrote {
				continue
			}
			impact.Restored++
			drops[q.DropID] = true
		}
	}
	impact.Drops = len(drops)
	for dropID, q := range blockedIn {
		s.notifyBlocked(ctx, a, src, dropID, q, now)
	}
	if failed > 0 {
		impact.Err = fmt.Sprintf("%d queries could not be updated", failed)
	}
	return impact, nil
}

// DropAccessSource is one source a drop's calls sign each visitor in to, and whether the visitor
// asking is connected to it.
type DropAccessSource struct {
	Name      string
	Connected bool
}

// ErrNoSignIn is a drop none of whose served calls signs a member in: there is nothing to connect to.
var ErrNoSignIn = errors.New("admin: this drop has no call that signs a member in")

// DropSources lists the sources the served version's calls sign each visitor in to, by name, with
// p's connection to each. ErrNoSignIn when there are none.
func (s *Service) DropSources(ctx context.Context, p auth.Principal, drop *store.Drop) ([]DropAccessSource, error) {
	if err := s.needConnectors(); err != nil {
		return nil, err
	}
	if drop.CurrentDeployID == nil {
		return nil, ErrNoSignIn
	}
	qs, err := s.Store.Connectors().DeployQueries(ctx, *drop.CurrentDeployID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []DropAccessSource{}
	for i := range qs {
		q := &qs[i]
		if seen[q.SourceID] {
			continue
		}
		seen[q.SourceID] = true
		src, err := s.Store.Connectors().GetSource(ctx, q.SourceID)
		if err != nil {
			return nil, err
		}
		if !connector.OwnAccessAllowed(q, src) || connector.SourceNeedsNoSignIn(src) {
			continue
		}
		conn, err := s.Store.Connectors().GetConnection(ctx, src.ID, p.UserID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out = append(out, DropAccessSource{Name: src.Name, Connected: err == nil && conn.State == store.ConnConnected})
	}
	if len(out) == 0 {
		return nil, ErrNoSignIn
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// sameServer reports whether two configurations name the same server, signed in to the same way: a
// token a member was given under one may go to the other only then. The whole address counts, not
// only its host: one host can serve several servers at different paths.
func sameServer(a, b mcpkind.Config) bool {
	return a.Endpoint() != "" && a.Endpoint() == b.Endpoint() && a.Auth == b.Auth && strings.TrimSuffix(a.OAuthIssuer, "/") == strings.TrimSuffix(b.OAuthIssuer, "/") &&
		a.OAuthClientID == b.OAuthClientID
}

// movedServer reports whether a change to an MCP source points it at another server.
func movedServer(before, after *store.ConnectorSource) bool {
	if before.Kind == kindSQL {
		// A database has no member's connection to lose.
		return false
	}
	if after.Kind == kindSQL {
		return true
	}
	old, err1 := mcpkind.StoredConfig(before.Config)
	now, err2 := mcpkind.StoredConfig(after.Config)
	// A config that cannot be read vouches for no server, so it is another one.
	return err1 != nil || err2 != nil || !sameServer(old, now)
}

// forgetSourceTools drops every member's cached view of a source's tools.
func (s *Service) forgetSourceTools(sourceID string) {
	t := &s.rechecks().tools
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.m {
		if strings.HasPrefix(k, sourceID+"|") {
			delete(t.m, k)
		}
	}
}
