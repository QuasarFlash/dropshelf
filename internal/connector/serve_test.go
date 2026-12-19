package connector_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// mcpSource adds a source that is an MCP server; nothing calls it.
func (e *checkEnv) mcpSource(t *testing.T, name string, cfg mcpkind.Config) *store.ConnectorSource {
	t.Helper()
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	s := &store.ConnectorSource{ID: ulid.Make().String(), Name: name, Kind: "mcp", Driver: "mcp", Config: raw,
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 30 * time.Second, MaxRows: 1000, MaxBytes: 1 << 20, MaxConcurrent: 2,
		CreatedBy: e.admin.UserID, CreatedAt: t0, UpdatedAt: t0}
	require.NoError(t, e.st.Connectors().CreateSource(context.Background(), s))
	return s
}

// stored gives the version one query and, with a state, its approval.
func (e *checkEnv) stored(t *testing.T, d *store.Drop, dep *store.Deploy, q store.DropQuery, state, reason string) {
	t.Helper()
	ctx := context.Background()
	q.Params, q.Columns = json.RawMessage(`[]`), json.RawMessage(`[]`)
	require.NoError(t, e.st.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{q}))
	if state == "" {
		return
	}
	_, err := e.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: q.SourceID, SQLHash: q.SQLHash, State: state, Reason: reason, FirstName: q.Name, DecidedAt: t0})
	require.NoError(t, err)
}

func TestServedNoSuchQuery(t *testing.T) {
	e := newCheckEnv(t)
	d, dep := e.drop(t, "dash", store.VisibilityPublic)
	_, err := connector.Served(context.Background(), e.st, connector.ServedInput{Drop: d, DeployID: dep.ID, Name: "nope", VisitorID: e.owner.UserID})
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = connector.Served(context.Background(), e.st, connector.ServedInput{Drop: d, DeployID: "", Name: "nope", VisitorID: e.owner.UserID})
	require.ErrorIs(t, err, store.ErrNotFound, "a drop with no version has no query")
}

func TestServedReadsTheApprovalNow(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, dep := e.drop(t, "dash", store.VisibilityPublic)
	q := store.DropQuery{Name: "q", SourceID: e.warehouse.ID, SQL: "SELECT 1", SQLHash: "h1", Listed: true, Description: "One."}
	e.stored(t, d, dep, q, "", "")
	in := connector.ServedInput{Drop: d, DeployID: dep.ID, Name: "q", VisitorID: e.stranger.UserID}

	s, err := connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, store.QueryPending, s.State, "a query nobody decided on waits")
	require.Equal(t, "q", s.Query.Name)
	require.True(t, s.Query.Listed)
	require.Equal(t, e.warehouse.ID, s.Source.ID)
	require.Equal(t, connector.RunAs{}, s.RunAs, "a database signs nobody in")
	require.False(t, s.Own)

	_, err = e.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: q.SourceID, SQLHash: "h1", State: store.QueryApproved, FirstName: "q", DecidedAt: t0})
	require.NoError(t, err)
	s, err = connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, s.State)

	require.NoError(t, e.st.Connectors().SetApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: q.SourceID, SQLHash: "h1", State: store.QueryDenied, Reason: "Reads too much.", DecidedBy: e.admin.UserID, DecidedAt: t0}))
	s, err = connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, store.QueryDenied, s.State, "the approval as it is now, not as the version was deployed")
	require.Equal(t, "Reads too much.", s.Reason)
}

func TestServedBlocksWhatTheSourceStoppedAllowing(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	src := e.mcpSource(t, "company-mcp", mcpkind.Config{URL: "https://mcp.example.com/mcp", Auth: mcpkind.AuthToken, Tools: []string{"whoami"}})
	d, dep := e.drop(t, "dash", store.VisibilityPublic)
	e.stored(t, d, dep, store.DropQuery{Name: "note", SourceID: src.ID, Tool: "create_note", Args: json.RawMessage(`{}`), SQLHash: "h-note"}, store.QueryApproved, "kept")
	in := connector.ServedInput{Drop: d, DeployID: dep.ID, Name: "note", VisitorID: e.stranger.UserID}

	s, err := connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, store.QueryBlocked, s.State, "approved, and the source's list no longer has its tool")
	require.Empty(t, s.Reason)

	require.NoError(t, e.st.Connectors().SetApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: src.ID, SQLHash: "h-note", State: store.QueryDenied, Reason: "No.", DecidedBy: e.admin.UserID, DecidedAt: t0}))
	s, err = connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, store.QueryDenied, s.State, "a denial stays a denial")
	require.Equal(t, "No.", s.Reason)
}

func TestServedCarriesWhoseConnectionServes(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	src := e.mcpSource(t, "company-mcp", mcpkind.Config{URL: "https://mcp.example.com/mcp", Auth: mcpkind.AuthToken, Tools: []string{"whoami"}})
	open := e.mcpSource(t, "open-mcp", mcpkind.Config{URL: "https://open.example.com/mcp", Auth: mcpkind.AuthNone, Tools: []string{"whoami"}})
	d, dep := e.drop(t, "dash", store.VisibilityPublic)
	require.NoError(t, e.st.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{
		{Name: "who", SourceID: src.ID, Tool: "whoami", Args: json.RawMessage(`{}`), SQLHash: "h-who", Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`)},
		{Name: "anyone", SourceID: open.ID, Tool: "whoami", Args: json.RawMessage(`{}`), SQLHash: "h-any", Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`)},
	}))
	in := connector.ServedInput{Drop: d, DeployID: dep.ID, Name: "who", VisitorID: e.stranger.UserID}

	s, err := connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, connector.RunAs{Member: e.stranger.UserID, Access: "viewer"}, s.RunAs)
	require.True(t, s.Own, "the visitor's own connection")

	anon := in
	anon.VisitorID = ""
	s, err = connector.Served(ctx, e.st, anon)
	require.NoError(t, err)
	require.True(t, s.Own, "a visitor who is not signed in is still asked for their own")

	in.Name = "anyone"
	s, err = connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, connector.RunAs{Access: "none"}, s.RunAs)
	require.False(t, s.Own, "nobody's connection")

	t.Cleanup(func() { connector.RegisterAccess(nil) })
	var asked connector.Call
	connector.RegisterAccess(func(_ context.Context, _ store.Store, c connector.Call) (connector.RunAs, error) {
		asked = c
		return connector.RunAs{Member: e.owner.UserID, Access: "other"}, nil
	})
	in.Name = "who"
	s, err = connector.Served(ctx, e.st, in)
	require.NoError(t, err)
	require.Equal(t, connector.RunAs{Member: e.owner.UserID, Access: "other"}, s.RunAs, "the registered resolver's answer")
	require.False(t, s.Own)
	require.Equal(t, d.ID, asked.DropID)
	require.Equal(t, e.stranger.UserID, asked.VisitorID)
	require.Equal(t, "who", asked.Query.Name)
}

// What may not be served is refused before anything that can fail for another reason is asked, so
// a query that is not there, not listed or not offered reads as not found whatever else is wrong.
func TestServedRefusesBeforeItResolves(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	src := e.mcpSource(t, "company-mcp", mcpkind.Config{URL: "https://mcp.example.com/mcp", Auth: mcpkind.AuthToken, Tools: []string{"whoami"}})
	d, dep := e.drop(t, "dash", store.VisibilityPublic)
	call := func(name string, listed bool) store.DropQuery {
		return store.DropQuery{Name: name, SourceID: src.ID, Tool: "whoami", Args: json.RawMessage(`{}`), SQLHash: "h-" + name,
			Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`), Listed: listed, Description: "Who."}
	}
	require.NoError(t, e.st.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{call("quiet", false), call("barred", true), call("offered", true)}))
	require.NoError(t, e.st.Connectors().DenyListing(ctx, d.ID, "barred", e.admin.UserID, "", t0))
	down := errors.New("the resolver is down")
	t.Cleanup(func() { connector.RegisterAccess(nil) })
	connector.RegisterAccess(func(context.Context, store.Store, connector.Call) (connector.RunAs, error) {
		return connector.RunAs{}, down
	})
	in := func(name string) connector.ServedInput {
		return connector.ServedInput{Drop: d, DeployID: dep.ID, Name: name, VisitorID: e.stranger.UserID}
	}

	listed := in("quiet")
	listed.ListedOnly = true
	_, err := connector.Served(ctx, e.st, listed)
	require.ErrorIs(t, err, store.ErrNotFound, "not listed")
	listed.Name = "barred"
	_, err = connector.Served(ctx, e.st, listed)
	require.ErrorIs(t, err, store.ErrNotFound, "a listing that was denied")
	elsewhere := in("offered")
	elsewhere.SourceName = "another-source"
	_, err = connector.Served(ctx, e.st, elsewhere)
	require.ErrorIs(t, err, store.ErrNotFound, "a query asked for on a source that is not its own")

	listed.Name = "offered"
	listed.SourceName = "company-mcp"
	_, err = connector.Served(ctx, e.st, listed)
	require.ErrorIs(t, err, down, "what may be served goes on to the resolver")
	_, err = connector.Served(ctx, e.st, in("quiet"))
	require.ErrorIs(t, err, down, "a page serves a query that is not listed")
	_, err = connector.Served(ctx, e.st, in("barred"))
	require.ErrorIs(t, err, down, "and one whose listing was denied")
}

// A page and an ask word a failed run for their own readers, and both read which failure it is
// here: an error that is two of them is the first, whoever asks.
func TestFailureOf(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want connector.Failure
	}{
		{&connector.RateLimitError{RetryAfter: time.Second}, connector.FailedRateLimited},
		{fmt.Errorf("slot: %w", connector.ErrBusy), connector.FailedBusy},
		{connector.ErrTimeout, connector.FailedTimeout},
		{connector.ErrTooManyRows, connector.FailedTooManyRows},
		{connector.ErrTooLarge, connector.FailedTooLarge},
		{&connector.SourceError{Msg: "relation does not exist"}, connector.FailedSource},
		{fmt.Errorf("%w: it writes", connector.ErrToolNotAllowed), connector.FailedToolNotAllowed},
		{fmt.Errorf("%w: no", connector.ErrToolFailed), connector.FailedTool},
		{connector.ErrNotConnected, connector.FailedNotConnected},
		{connector.ErrNeedsReauth, connector.FailedNeedsReauth},
		{errors.Join(connector.ErrNeedsReauth, connector.ErrTimeout), connector.FailedTimeout},
		{errors.New("anything else"), connector.FailedOther},
	} {
		require.Equal(t, tc.want, connector.FailureOf(tc.err), "%v", tc.err)
	}
}

// An answer is kept for the query's own time, else its source's default, and never for less than
// the source's least.
func TestServedQueryCacheFor(t *testing.T) {
	src := &store.ConnectorSource{CacheDefault: 15 * time.Minute, CacheMin: time.Minute}
	short, long := 10*time.Second, time.Hour
	require.Equal(t, 15*time.Minute, (&connector.ServedQuery{Source: src, Query: &store.DropQuery{}}).CacheFor())
	require.Equal(t, time.Hour, (&connector.ServedQuery{Source: src, Query: &store.DropQuery{Cache: &long}}).CacheFor())
	require.Equal(t, time.Minute, (&connector.ServedQuery{Source: src, Query: &store.DropQuery{Cache: &short}}).CacheFor())
}
