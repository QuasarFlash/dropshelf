package mcpkind_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/store"
)

const twoCalls = `queries:
  by_day:
    source: company-mcp
    tool: sales_by_day
    args: { day: "{{day}}", op: "{{op}}" }
    params:
      day: { type: date }
      op:  { type: enum, values: [equals, notEquals], default: equals }
  me:
    source: company-mcp
    tool: whoami
`

// kindEnv is a fixture with the checker over it, as the deploy service uses it.
type kindEnv struct {
	*fixture
	c *connector.Checker
}

func newKindEnv(t *testing.T) *kindEnv {
	t.Helper()
	f := newFixture(t, mcpkind.AuthToken)
	mcpkind.Setup(mcpkind.Options{Client: f.c, PublicURL: "https://dropshelf.example.com", AllowHTTP: true})
	t.Cleanup(func() { mcpkind.Setup(mcpkind.Options{}) })
	return &kindEnv{fixture: f, c: &connector.Checker{Store: f.st}}
}

func (e *kindEnv) principal() auth.Principal {
	return auth.Principal{UserID: e.user.ID, Email: e.user.Email}
}

func (e *kindEnv) drop(visibility string) *store.Drop {
	e.t.Helper()
	d := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: "sales-" + ulid.Make().String()[20:], OwnerID: e.user.ID,
		Visibility: visibility, CreatedAt: t0, UpdatedAt: t0}
	d.Slug = "s" + string([]byte(d.Slug)[6:])
	require.NoError(e.t, e.st.Drops().Create(context.Background(), d))
	return d
}

// record stores checked queries as a new version of d.
func (e *kindEnv) record(d *store.Drop, by string, qs []connector.CheckedQuery) []connector.QueryState {
	e.t.Helper()
	ctx := context.Background()
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: d.ID, Status: store.DeployReady, Source: "api", CreatedBy: by, CreatedAt: t0}
	require.NoError(e.t, e.st.Deploys().Create(ctx, dep))
	var states []connector.QueryState
	require.NoError(e.t, e.st.Tx(ctx, func(tx store.Store) error {
		var err error
		states, err = e.c.Record(ctx, tx, d.ID, dep.ID, by, qs, t0)
		return err
	}))
	return states
}

func checkErr(t *testing.T, err error) *connector.CheckError {
	t.Helper()
	var ce *connector.CheckError
	require.True(t, errors.As(err, &ce), "got %v", err)
	return ce
}

// A call on a server that signs members in is published by a member with no connection to it, and
// by an operator, and is bound to no one: each visitor's call runs on their own connection.
func TestPublishBindsNoOneAndNeedsNoConnection(t *testing.T) {
	e := newKindEnv(t)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	for name, p := range map[string]auth.Principal{"a member": e.principal(), "an operator": {Admin: true}} {
		qs, err := e.c.Check(ctx, p, d.ID, d.Visibility, []byte(twoCalls))
		require.NoError(t, err, name)
		require.Len(t, qs, 2, name)
		for _, q := range qs {
			require.Empty(t, q.Query.BoundTo, name)
			require.NotEmpty(t, q.Query.SQLHash, name)
		}
		require.Equal(t, "sales_by_day", qs[0].Query.Tool)
		require.JSONEq(t, `{"day":"{{day}}","op":"{{op}}"}`, string(qs[0].Query.Args))
	}
	qs, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(twoCalls))
	require.NoError(t, err)
	states := e.record(d, e.user.ID, qs)
	require.Equal(t, store.QueryApproved, states[0].State)
	require.Empty(t, states[0].BoundTo)
	missing, err := e.st.Connectors().MissingConsents(ctx, d.ID, e.user.ID, []store.ConsentKey{{SourceID: e.src.ID, SQLHash: qs[0].Query.SQLHash}})
	require.NoError(t, err)
	require.Len(t, missing, 1, "publishing records no consent")
}

// A source saved by a build with another access mode reads as own here: its config loads, an edit
// that keeps the mode is accepted, and a call on it is bound to no one.
func TestStoredUnknownAccessModeReadsAsOwn(t *testing.T) {
	c, err := mcpkind.ParseConfig(json.RawMessage(`{"url":"https://mcp.example.com/mcp","auth":"token","tools":[]}`))
	require.NoError(t, err)
	require.Equal(t, connector.AccessOwn, c.Access, "a new source is own unless it says otherwise")

	e := newKindEnv(t)
	ctx := context.Background()
	for _, mode := range []string{"shared", "viewer"} {
		raw := json.RawMessage(`{"url":"` + e.srv.URL() + `","auth":"token","tools":["whoami","sales_by_day"],"access":"` + mode + `"}`)
		_, err := mcpkind.StoredConfig(raw)
		require.NoError(t, err, mode)
		k, ok := connector.KindForDriver(mcpkind.Driver)
		require.True(t, ok)
		require.NoError(t, k.ValidateSource(mcpkind.Driver, raw, raw), "an edit that keeps %s is accepted", mode)

		e.src.Config = raw
		require.NoError(t, e.st.Connectors().UpdateSource(ctx, e.src))
		d := e.drop(store.VisibilityRestricted)
		qs, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(twoCalls))
		require.NoError(t, err, mode)
		for _, q := range qs {
			require.Empty(t, q.Query.BoundTo, mode)
		}
	}
}

func TestCallRefusals(t *testing.T) {
	e := newKindEnv(t)
	e.withToken("kari")
	d := e.drop(store.VisibilityRestricted)
	for name, tc := range map[string]struct{ file, want string }{
		"a tool the source does not allow": {"queries:\n  q: { source: company-mcp, tool: create_note }\n", "allow"},
		"a statement on an MCP source":     {"queries:\n  q: { source: company-mcp, sql: SELECT 1 }\n", "tool"},
		"as on a call":                     {"queries:\n  q: { source: company-mcp, tool: whoami, as: everyone }\n", "as"},
		"a free string inside text":        {"queries:\n  q:\n    source: company-mcp\n    tool: whoami\n    args: { a: \"x {{n}}\" }\n    params: { n: { type: string } }\n", "free string"},
		"an undeclared placeholder":        {"queries:\n  q: { source: company-mcp, tool: whoami, args: { a: \"{{n}}\" } }\n", "declares"},
		"a cache below the minimum":        {"queries:\n  q: { source: company-mcp, tool: whoami, cache: 1s }\n", "minimum"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.c.Check(context.Background(), e.principal(), d.ID, d.Visibility, []byte(tc.file))
			ce := checkErr(t, err)
			require.Contains(t, ce.Msg, tc.want)
			require.Contains(t, ce.Msg, "query q")
		})
	}
}

func TestRestrictedSourceRefusesPublicDrop(t *testing.T) {
	e := newKindEnv(t)
	e.withToken("kari")
	ctx := context.Background()
	cfg, err := mcpkind.StoredConfig(e.src.Config)
	require.NoError(t, err)
	cfg.Drops = mcpkind.DropsRestricted
	e.src.Config, err = json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, e.st.Connectors().UpdateSource(ctx, e.src))

	pub := e.drop(store.VisibilityPublic)
	_, err = e.c.Check(ctx, e.principal(), pub.ID, pub.Visibility, []byte(twoCalls))
	require.Contains(t, checkErr(t, err).Msg, "restricted or private drops only")

	// A version written while the drop was restricted may not go live once it is public.
	d := e.drop(store.VisibilityRestricted)
	qs, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(twoCalls))
	require.NoError(t, err)
	e.record(d, e.user.ID, qs)
	deps, err := e.st.Connectors().ServedByDrop(ctx, d.ID)
	require.NoError(t, err)
	require.NotEmpty(t, deps)
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: d.ID, Status: store.DeployReady, Source: "api", CreatedBy: e.user.ID, CreatedAt: t0}
	require.NoError(t, e.st.Deploys().Create(ctx, dep))
	rows := make([]store.DropQuery, len(qs))
	for i, q := range qs {
		rows[i] = q.Query
		rows[i].DeployID = dep.ID
	}
	require.NoError(t, e.st.Connectors().PutDeployQueries(ctx, dep.ID, rows))
	require.NoError(t, e.c.PublishAllowed(ctx, d, dep.ID))
	d.Visibility = store.VisibilityPublic
	require.Error(t, e.c.PublishAllowed(ctx, d, dep.ID))
}

// A source saved by a build with a policy this one lacks holds its new calls: waiting is the safe
// reading of a rule this build cannot apply.
func TestUnknownPolicyHolds(t *testing.T) {
	e := newKindEnv(t)
	e.withToken("kari")
	ctx := context.Background()
	e.src.Config = json.RawMessage(`{"url":"` + e.srv.URL() + `","auth":"token","tools":["whoami"],"policy":"elsewhere"}`)
	require.NoError(t, e.st.Connectors().UpdateSource(ctx, e.src))
	d := e.drop(store.VisibilityRestricted)
	qs, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  me: { source: company-mcp, tool: whoami }\n"))
	require.NoError(t, err)
	states := e.record(d, e.user.ID, qs)
	require.Equal(t, store.QueryPending, states[0].State)
}

func TestSourceValidation(t *testing.T) {
	newKindEnv(t)
	k, ok := connector.KindForDriver(mcpkind.Driver)
	require.True(t, ok)
	require.Equal(t, "mcp", k.Name())
	require.False(t, k.SecretRequired())
	require.NoError(t, k.ValidateSource(mcpkind.Driver, json.RawMessage(`{"url":"http://mcp.internal/mcp","auth":"oauth","tools":[]}`), nil))
	require.Error(t, k.ValidateSource(mcpkind.Driver, json.RawMessage(`{"url":"https://a.example/mcp","auth":"basic","tools":[]}`), nil))
	mcpkind.Setup(mcpkind.Options{AllowHTTP: false})
	require.Error(t, k.ValidateSource(mcpkind.Driver, json.RawMessage(`{"url":"http://mcp.internal/mcp","auth":"oauth","tools":[]}`), nil),
		"http is refused unless the instance allows it")
	require.Contains(t, connector.SourceDrivers(), mcpkind.Driver)
}

// On a server that asks nobody to sign in and takes every read-only tool, a writer is told at
// once when a call names a tool that does not say so.
func TestPublishOnAReadOnlySourceLooksAtTheTool(t *testing.T) {
	e := newKindEnv(t)
	e.srv.Open = true
	e.readOnlySource("any-read", mcpkind.AuthNone)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  note: { source: any-read, tool: create_note }\n"))
	require.Contains(t, checkErr(t, err).Msg, "only reads")
	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  me: { source: any-read, tool: whoami }\n"))
	require.NoError(t, err)
}

// On a server that asks nobody to sign in and takes all tools, a call to a tool that writes is
// published, and one to a tool the server does not have is refused.
func TestPublishOnAnAllToolsSourceTakesAToolThatWrites(t *testing.T) {
	e := newKindEnv(t)
	e.srv.Open = true
	e.f().sourceAllowing("any-tool", mcpkind.AuthNone, mcpkind.AllowAll)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  note: { source: any-tool, tool: create_note }\n"))
	require.NoError(t, err)
	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  gone: { source: any-tool, tool: no_such_tool }\n"))
	require.Contains(t, checkErr(t, err).Msg, "does not have")
}

// A server that asks nobody to sign in: a call is published by a member who has no connection, is
// bound to no one, and nothing is asked or confirmed.
func TestPublishOnAnOpenServerBindsNoOne(t *testing.T) {
	e := newKindEnv(t)
	e.srv.Open = true
	e.readOnlySource("open", mcpkind.AuthNone)
	d := e.drop(store.VisibilityRestricted)
	qs, err := e.c.Check(context.Background(), e.principal(), d.ID, d.Visibility, []byte("queries:\n  me: { source: open, tool: whoami }\n"))
	require.NoError(t, err)
	require.Len(t, qs, 1)
	require.Empty(t, qs[0].Query.BoundTo)
}

func (e *kindEnv) f() *fixture { return e.fixture }

// A file of many calls reads the server's tools once, and a server that does not answer is asked
// once: publishing does not wait on it call by call.
func TestPublishLooksAtTheServerOncePerSource(t *testing.T) {
	e := newKindEnv(t)
	e.srv.Open = true
	e.readOnlySource("any-read", mcpkind.AuthNone)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	count := func(file string) int {
		before := len(e.srv.Requests())
		_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(file))
		require.NoError(t, err)
		return len(e.srv.Requests()) - before
	}
	one := count("queries:\n  a: { source: any-read, tool: whoami }\n")
	require.Positive(t, one)
	mcpkind.ForgetLooks()
	three := count("queries:\n  a: { source: any-read, tool: whoami }\n  b: { source: any-read, tool: words }\n  c: { source: any-read, tool: sales_by_day }\n")
	require.Equal(t, one, three)
}

const listedNote = "queries:\n  notes:\n    source: %s\n    tool: %s\n    listed: true\n    description: Notes, newest first.\n"

// A listed call is one a member's agent may run by asking, so its tool must say that it only
// reads, even on a source that lets a drop's page call any tool.
func TestPublishRefusesAListedWriter(t *testing.T) {
	e := newKindEnv(t)
	e.srv.Open = true
	e.f().sourceAllowing("any-tool", mcpkind.AuthNone, mcpkind.AllowAll)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(fmt.Sprintf(listedNote, "any-tool", "create_note")))
	ce := checkErr(t, err)
	require.Equal(t, "notes", ce.Query)
	require.Contains(t, ce.Msg, "query notes is listed and calls tool create_note, which does not say that it only reads")
	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(fmt.Sprintf(listedNote, "any-tool", "unlabelled")))
	require.Contains(t, checkErr(t, err).Msg, "does not say that it only reads", "a tool that says nothing has not said it")

	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte("queries:\n  notes: { source: any-tool, tool: create_note }\n"))
	require.NoError(t, err, "the same call, not listed, is the page's to make")
	qs, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(fmt.Sprintf(listedNote, "any-tool", "whoami")))
	require.NoError(t, err)
	require.True(t, qs[0].Query.Listed)
}

// On a server that signs members in, the tool's word is read with the writer's own connection when
// they have one. With none it cannot be read, and the publish goes through: the run holds the rule.
func TestPublishOfAListingWhenToolsCannotBeRead(t *testing.T) {
	e := newKindEnv(t)
	src := e.f().sourceAllowing("signed", mcpkind.AuthToken, mcpkind.AllowAll)
	ctx := context.Background()
	d := e.drop(store.VisibilityRestricted)
	file := []byte(fmt.Sprintf(listedNote, "signed", "create_note"))
	_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, file)
	require.NoError(t, err, "a writer with no connection")

	e.srv.AddToken("tok-kari", "kari")
	require.NoError(t, e.f().c.UseToken(ctx, src, e.user.ID, "tok-kari"))
	// Nothing is cleared in between: having no connection was not a reading of the server, so the
	// check right after connecting reads it.
	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, file)
	require.Contains(t, checkErr(t, err).Msg, "is listed and calls tool create_note")

	e.srv.FailToolsList = true
	mcpkind.ForgetLooks()
	_, err = e.c.Check(ctx, e.principal(), d.ID, d.Visibility, file)
	require.NoError(t, err, "a server that does not answer stops nothing")
}

// A run for an ask reaches the tool only when the tool says it only reads; the page's own run of
// the same call on the same source goes through.
func TestRunForAnAskCallsOnlyAToolThatReads(t *testing.T) {
	e := newKindEnv(t)
	src := e.f().sourceAllowing("any-tool", mcpkind.AuthToken, mcpkind.AllowAll)
	e.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, e.f().c.UseToken(ctx, src, e.user.ID, "tok-kari"))
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		e.st.Connectors(), func() time.Time { return t0 }, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	req := func(tool string, ask bool) connector.RunRequest {
		return connector.RunRequest{Source: src, Query: &store.DropQuery{Name: "q", SourceID: src.ID, Tool: tool, SQLHash: "h-" + tool},
			DropID: "D1", Args: []any{json.RawMessage(`{}`)}, As: e.user.ID, Ask: ask, Info: connector.RunInfo{DropSlug: "dash", Query: "q"}}
	}
	_, err = rt.Run(ctx, req("create_note", true))
	require.ErrorIs(t, err, connector.ErrToolNotAllowed)
	require.Zero(t, e.srv.Calls("create_note"))

	a, err := rt.Run(ctx, req("whoami", true))
	require.NoError(t, err)
	require.JSONEq(t, `{"result":{"subject":"kari"}}`, string(a.Body))

	_, err = rt.Run(ctx, req("create_note", false))
	require.NoError(t, err)
	require.Equal(t, 1, e.srv.Calls("create_note"))
}

// A tool that stops saying it only reads while its answer is cached: an ask inside the cache time
// is served what the page fetched, which calls nothing; a fresh run for an ask is refused; and the
// page's own run goes on, since its source lets it call any tool.
func TestAToolLosesItsMarkingWhileItsAnswerIsCached(t *testing.T) {
	e := newKindEnv(t)
	src := e.f().sourceAllowing("any-tool", mcpkind.AuthToken, mcpkind.AllowAll)
	e.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, e.f().c.UseToken(ctx, src, e.user.ID, "tok-kari"))
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		e.st.Connectors(), func() time.Time { return t0 }, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	req := func(ask bool, cache time.Duration) connector.RunRequest {
		return connector.RunRequest{Source: src, Query: &store.DropQuery{Name: "q", SourceID: src.ID, Tool: "whoami", SQLHash: "h"},
			DropID: "D1", Args: []any{json.RawMessage(`{}`)}, As: e.user.ID, Ask: ask, CacheFor: cache, Info: connector.RunInfo{DropSlug: "dash", Query: "q"}}
	}
	_, err = rt.Run(ctx, req(false, time.Hour))
	require.NoError(t, err)
	require.Equal(t, 1, e.srv.Calls("whoami"))

	e.srv.Unmarked = true
	before := len(e.srv.Requests())
	a, err := rt.Run(ctx, req(true, time.Hour))
	require.NoError(t, err)
	require.JSONEq(t, `{"result":{"subject":"kari"}}`, string(a.Body))
	require.Equal(t, before, len(e.srv.Requests()), "the cache answers, and the server is not asked anything")

	_, err = rt.Run(ctx, req(true, 0))
	require.ErrorIs(t, err, connector.ErrToolNotAllowed)
	require.Equal(t, 1, e.srv.Calls("whoami"), "a fresh run for an ask does not reach the tool")

	_, err = rt.Run(ctx, req(false, 0))
	require.NoError(t, err)
	require.Equal(t, 2, e.srv.Calls("whoami"), "the page's run does")
}

// A file of many listed calls on a server that signs members in reads its tools once with the
// writer's connection, so a server that is slow to answer is waited for once.
func TestPublishOfListingsLooksOncePerSourceAndWriter(t *testing.T) {
	e := newKindEnv(t)
	src := e.f().sourceAllowing("signed", mcpkind.AuthToken, mcpkind.AllowAll)
	e.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, e.f().c.UseToken(ctx, src, e.user.ID, "tok-kari"))
	d := e.drop(store.VisibilityRestricted)
	listed := func(names ...string) string {
		file := "queries:\n"
		for _, n := range names {
			file += "  " + n + ": { source: signed, tool: whoami, listed: true, description: Who asks. }\n"
		}
		return file
	}
	count := func(file string) int {
		mcpkind.ForgetLooks()
		before := len(e.srv.Requests())
		_, err := e.c.Check(ctx, e.principal(), d.ID, d.Visibility, []byte(file))
		require.NoError(t, err)
		return len(e.srv.Requests()) - before
	}
	one := count(listed("a"))
	require.Positive(t, one)
	require.Equal(t, one, count(listed("a", "b", "c")))
}
