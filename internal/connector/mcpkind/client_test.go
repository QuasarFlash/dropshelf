package mcpkind_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind/mcptest"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/store"
)

var t0 = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)

const redirectURI = "https://dropshelf.example.com/api/v1/connections/callback"

// fixture is a test MCP server, a store with one member and one source that points at the server,
// and a client over both.
type fixture struct {
	t      *testing.T
	st     store.Store
	srv    *mcptest.Server
	c      *mcpkind.Client
	src    *store.ConnectorSource
	user   *store.User
	now    atomic.Pointer[time.Time]
	lostMu sync.Mutex
	lost   []string
}

func newFixture(t *testing.T, auth string) *fixture {
	t.Helper()
	f := &fixture{t: t, st: lifecycletest.Postgres(t), srv: mcptest.New()}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.Handler().ServeHTTP(w, r) }))
	t.Cleanup(hs.Close)
	f.srv.Base = hs.URL
	handler := f.srv.Handler()
	hs.Config.Handler = handler
	now := t0
	f.now.Store(&now)
	sealer, err := connector.NewSealer([]string{"0123456789abcdef0123456789abcdef"})
	require.NoError(t, err)
	f.c = &mcpkind.Client{Store: f.st, Sealer: sealer, Now: func() time.Time { return *f.now.Load() }, AllowHTTP: true,
		OnLost: func(sourceID, userID string) {
			f.lostMu.Lock()
			f.lost = append(f.lost, sourceID+"|"+userID)
			f.lostMu.Unlock()
		}}
	ctx := context.Background()
	f.user = f.member("kari@example.com")
	f.src = f.source("company-mcp", auth, "")
	_ = ctx
	return f
}

func (f *fixture) member(email string) *store.User {
	f.t.Helper()
	u := &store.User{ID: ulid.Make().String(), Email: email, Name: email, CreatedAt: t0, LastLoginAt: t0}
	require.NoError(f.t, f.st.Users().Create(context.Background(), u))
	return u
}

func (f *fixture) source(name, auth, clientID string) *store.ConnectorSource {
	f.t.Helper()
	issuer := ""
	if clientID != "" {
		issuer = f.srv.Base
	}
	cfg, err := json.Marshal(mcpkind.Config{URL: f.srv.URL(), Auth: auth, OAuthClientID: clientID, OAuthIssuer: issuer,
		Tools: []string{"sales_by_day", "whoami", "words", "slow", "big", "fails"}})
	require.NoError(f.t, err)
	src := &store.ConnectorSource{ID: ulid.Make().String(), Name: name, Kind: "mcp", Driver: mcpkind.Driver, Config: cfg,
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 5 * time.Second, MaxRows: 1, MaxConcurrent: 4, MaxBytes: 1 << 20,
		CreatedAt: t0, UpdatedAt: t0}
	require.NoError(f.t, f.st.Connectors().CreateSource(context.Background(), src))
	return src
}

// withToken connects the fixture's member with a pasted token that names subject.
func (f *fixture) withToken(subject string) {
	f.t.Helper()
	f.srv.AddToken("tok-"+subject, subject)
	require.NoError(f.t, f.c.UseToken(context.Background(), f.src, f.user.ID, "tok-"+subject))
}

func (f *fixture) lostCount() int {
	f.lostMu.Lock()
	defer f.lostMu.Unlock()
	return len(f.lost)
}

func (f *fixture) state() string {
	f.t.Helper()
	c, err := f.st.Connectors().GetConnection(context.Background(), f.src.ID, f.user.ID)
	require.NoError(f.t, err)
	return c.State
}

func TestCallReturnsStructuredContent(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	out, err := f.c.Call(context.Background(), f.src, f.user.ID, "sales_by_day", json.RawMessage(`{"day":"2026-11-01","op":"equals"}`), 1<<20)
	require.NoError(t, err)
	var got struct {
		Rows  []map[string]any  `json:"rows"`
		Asked map[string]string `json:"asked"`
		As    string            `json:"as"`
	}
	require.NoError(t, json.Unmarshal(out, &got))
	require.Len(t, got.Rows, 2)
	require.Equal(t, map[string]string{"day": "2026-11-01", "op": "equals"}, got.Asked, "the arguments reached the tool as they were sent")
	require.Equal(t, "kari", got.As, "the call ran on this member's token")
}

func TestCallTextParsedAsJSONElseString(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	out, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.NoError(t, err)
	require.JSONEq(t, `{"subject":"kari"}`, string(out), "text that is JSON is the answer as JSON")
	out, err = f.c.Call(context.Background(), f.src, f.user.ID, "words", json.RawMessage(`{}`), 1<<20)
	require.NoError(t, err)
	require.JSONEq(t, `"twelve drops today"`, string(out), "text that is not JSON is a JSON string")
}

func TestCallToolError(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "fails", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrToolFailed)
	require.Contains(t, err.Error(), "the warehouse is closed")
	require.Equal(t, store.ConnConnected, f.state(), "a tool's own failure says nothing about the connection")
}

func TestCallTooLarge(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "big", json.RawMessage(`{"n":5000}`), 1000)
	require.ErrorIs(t, err, connector.ErrTooLarge)
	out, err := f.c.Call(context.Background(), f.src, f.user.ID, "big", json.RawMessage(`{"n":500}`), 1000)
	require.NoError(t, err)
	require.Len(t, out, 502, "five hundred characters and their quotes")
}

func TestCallTimeout(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := f.c.Call(ctx, f.src, f.user.ID, "slow", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, connector.ErrTimeout)
	require.Equal(t, 1, f.srv.Calls("slow"), "a call that ran out of time is not sent again")
}

func TestCallNotConnected(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrNotConnected)
	require.Empty(t, f.srv.Requests(), "nothing is sent for a member with no connection")
}

func TestCall401MarksNeedsReauthAndCallsOnLost(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	f.srv.Revoke("kari")
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrNeedsReauth)
	require.Equal(t, store.ConnNeedsReauth, f.state())
	require.Equal(t, 1, f.lostCount())

	seen := len(f.srv.Requests())
	_, err = f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrNeedsReauth)
	require.Len(t, f.srv.Requests(), seen, "a connection that needs a sign-in is not tried again")
	require.Equal(t, 1, f.lostCount(), "and is reported lost once")
}

func TestTokenNotSentAcrossOrigins(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	var mu sync.Mutex
	var seen []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, "nothing here", http.StatusNotFound)
	}))
	defer other.Close()
	f.srv.RedirectTo(other.URL + "/mcp")
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.Error(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, seen, "a redirect to another origin is not followed, so the member's token cannot go there")
	require.Equal(t, store.ConnConnected, f.state())
}

func TestToolsHints(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	tools, err := f.c.Tools(context.Background(), f.src, f.user.ID)
	require.NoError(t, err)
	by := map[string]mcpkind.ToolInfo{}
	for _, tl := range tools {
		by[tl.Name] = tl
	}
	require.True(t, by["sales_by_day"].ReadOnly)
	require.False(t, by["sales_by_day"].Writes)
	require.Equal(t, "Sales per day.", by["sales_by_day"].Description)
	require.True(t, json.Valid(by["sales_by_day"].InputSchema))
	require.True(t, by["create_note"].Writes, "a tool that labels itself and does not say read-only may write")
	require.False(t, by["unlabelled"].ReadOnly)
	require.False(t, by["unlabelled"].Writes, "a tool that says nothing is neither")
}

func TestUseTokenVerifies(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	err := f.c.UseToken(context.Background(), f.src, f.user.ID, "not-a-token")
	require.ErrorIs(t, err, mcpkind.ErrNeedsReauth)
	_, err = f.st.Connectors().GetConnection(context.Background(), f.src.ID, f.user.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "a token the server refuses is not stored")
	require.Zero(t, f.lostCount(), "there was no connection to lose")
}

func TestStoredSecretIsSealed(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	c, err := f.st.Connectors().GetConnection(context.Background(), f.src.ID, f.user.ID)
	require.NoError(t, err)
	require.False(t, bytes.Contains(c.SecretSealed, []byte("tok-kari")), "the stored bytes hold the token in the clear")
	require.NotEmpty(t, c.SecretSealed)
}

func TestDisconnect(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	require.NoError(t, f.c.Disconnect(context.Background(), f.src.ID, f.user.ID))
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrNotConnected)
	require.True(t, errors.Is(f.c.Disconnect(context.Background(), f.src.ID, f.user.ID), store.ErrNotFound))
}

// A 401 that does not ask for a bearer token is not the server refusing the member's sign-in: a
// proxy in front of it answers like that. The connection stays as it is.
func TestBare401DoesNotLoseTheConnection(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	f.srv.Bare401 = true
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.Error(t, err)
	require.NotErrorIs(t, err, mcpkind.ErrNeedsReauth)
	require.Equal(t, store.ConnConnected, f.state())
	require.Zero(t, f.lostCount())
}

// A tool's error often repeats what it was asked, at any length. It is shown to people and kept
// with the query's statistics, so only its beginning is.
func TestCallToolErrorIsKeptShort(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.withToken("kari")
	f.srv.FailText = strings.Repeat("the argument was secret-value; ", 4000)
	_, err := f.c.Call(context.Background(), f.src, f.user.ID, "fails", json.RawMessage(`{}`), 1<<20)
	require.ErrorIs(t, err, mcpkind.ErrToolFailed)
	require.Less(t, len(err.Error()), 600)
}

// readOnlySource is a source that allows every tool that says it only reads.
func (f *fixture) readOnlySource(name, auth string) *store.ConnectorSource {
	f.t.Helper()
	return f.sourceAllowing(name, auth, mcpkind.AllowReadOnly)
}

// sourceAllowing is a source with no ticked tools and the given rule.
func (f *fixture) sourceAllowing(name, auth, allow string) *store.ConnectorSource {
	f.t.Helper()
	cfg, err := json.Marshal(mcpkind.Config{URL: f.srv.URL(), Auth: auth, Allow: allow, Tools: []string{}})
	require.NoError(f.t, err)
	src := &store.ConnectorSource{ID: ulid.Make().String(), Name: name, Kind: "mcp", Driver: mcpkind.Driver, Config: cfg,
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 5 * time.Second, MaxRows: 1, MaxConcurrent: 4, MaxBytes: 1 << 20,
		CreatedAt: t0, UpdatedAt: t0}
	require.NoError(f.t, f.st.Connectors().CreateSource(context.Background(), src))
	return src
}

// On a source that allows every read-only tool, the tool's own word is read before it is called: a
// tool that writes, or says nothing, is never called, and one that only reads is.
func TestReadOnlySourceCallsOnlyToolsThatSaySo(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	src := f.readOnlySource("any-read", mcpkind.AuthToken)
	f.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, f.c.UseToken(ctx, src, f.user.ID, "tok-kari"))

	out, err := f.c.Call(ctx, src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.NoError(t, err)
	require.JSONEq(t, `{"subject":"kari"}`, string(out))

	for _, tool := range []string{"create_note", "unlabelled", "no_such_tool"} {
		_, err := f.c.Call(ctx, src, f.user.ID, tool, json.RawMessage(`{}`), 1<<20)
		require.ErrorIs(t, err, connector.ErrToolNotAllowed, tool)
		require.Zero(t, f.srv.Calls(tool), tool)
	}
}

// On a source that allows all tools, a tool runs whatever it says of itself: one that writes and one
// that says nothing are called. A tool the server does not have is still refused, by the server.
func TestAllToolsSourceCallsToolsThatWrite(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	src := f.sourceAllowing("any-tool", mcpkind.AuthToken, mcpkind.AllowAll)
	f.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, f.c.UseToken(ctx, src, f.user.ID, "tok-kari"))
	for _, tool := range []string{"whoami", "create_note", "unlabelled"} {
		_, err := f.c.Call(ctx, src, f.user.ID, tool, json.RawMessage(`{}`), 1<<20)
		require.NotErrorIs(t, err, connector.ErrToolNotAllowed, tool)
		require.Equal(t, 1, f.srv.Calls(tool), tool)
	}
	_, err := f.c.Call(ctx, src, f.user.ID, "no_such_tool", json.RawMessage(`{}`), 1<<20)
	require.Error(t, err)
}

// A server that asks nobody to sign in is called with no credential, by nobody in particular.
func TestOpenServerIsCalledWithNoCredential(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	f.srv.Open = true
	src := f.readOnlySource("open", mcpkind.AuthNone)
	ctx := context.Background()
	out, err := f.c.Call(ctx, src, "", "whoami", json.RawMessage(`{}`), 1<<20)
	require.NoError(t, err)
	require.JSONEq(t, `{"subject":"anyone"}`, string(out))
	for _, r := range f.srv.Requests() {
		require.Empty(t, r.Authorization, "no credential is sent to a server that asks for none")
	}
	require.Error(t, f.c.UseToken(ctx, src, f.user.ID, "tok"), "there is nothing to connect to")
	tools, err := f.c.Tools(ctx, src, "")
	require.NoError(t, err)
	require.NotEmpty(t, tools)
}

// A call for an ask reads the tool's own word first, whatever the source lets a page call: a tool
// that writes, or says nothing, is never called.
func TestAskRefusesAWriterOnAnAllowAllSource(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	src := f.sourceAllowing("any-tool", mcpkind.AuthToken, mcpkind.AllowAll)
	f.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, f.c.UseToken(ctx, src, f.user.ID, "tok-kari"))

	for _, tool := range []string{"create_note", "unlabelled"} {
		_, err := f.c.CallReadOnly(ctx, src, f.user.ID, tool, json.RawMessage(`{}`), 1<<20)
		require.ErrorIs(t, err, connector.ErrToolNotAllowed, tool)
		require.Zero(t, f.srv.Calls(tool), tool)
	}
	out, err := f.c.CallReadOnly(ctx, src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.NoError(t, err)
	require.JSONEq(t, `{"subject":"kari"}`, string(out))

	_, err = f.c.Call(ctx, src, f.user.ID, "create_note", json.RawMessage(`{}`), 1<<20)
	require.NotErrorIs(t, err, connector.ErrToolNotAllowed, "the page's own call is the source's to allow")
	require.Equal(t, 1, f.srv.Calls("create_note"))
}

// When the tool's word cannot be read, a call for an ask is not made.
func TestAskRefusesWhenTheMarkingCannotBeRead(t *testing.T) {
	f := newFixture(t, mcpkind.AuthToken)
	src := f.sourceAllowing("any-tool", mcpkind.AuthToken, mcpkind.AllowAll)
	f.srv.AddToken("tok-kari", "kari")
	ctx := context.Background()
	require.NoError(t, f.c.UseToken(ctx, src, f.user.ID, "tok-kari"))
	f.srv.FailToolsList = true
	_, err := f.c.CallReadOnly(ctx, src, f.user.ID, "whoami", json.RawMessage(`{}`), 1<<20)
	require.Error(t, err)
	require.Zero(t, f.srv.Calls("whoami"))
}
