package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/connectortest"
	_ "github.com/dropshelf/dropshelf/internal/connector/postgres"
	"github.com/dropshelf/dropshelf/internal/store"
)

// withConnectors gives the fixture a runtime and one source, sales, over the fixture warehouse.
func (f *fixture) withConnectors(t *testing.T, edit func(*store.ConnectorSource)) *store.ConnectorSource {
	t.Helper()
	u := connectortest.PostgresFixture(t)
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 1000, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		f.st.Connectors(), f.nowFn, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	sealed, err := rt.Sealer().Seal([]byte("reader"))
	require.NoError(t, err)
	src := &store.ConnectorSource{ID: ulid.Make().String(), Name: "sales", Kind: "sql", Driver: "postgres", Config: connectortest.PostgresConfig(t, u, "dropshelf_reader"),
		SecretSealed: sealed,
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 10 * time.Second, MaxRows: 1000, MaxBytes: 1 << 20, MaxConcurrent: 2,
		CreatedBy: "U", CreatedAt: f.now, UpdatedAt: f.now}
	if edit != nil {
		edit(src)
	}
	require.NoError(t, f.st.Connectors().CreateSource(context.Background(), src))
	f.plat.Connectors = rt
	return src
}

// query stores a query on a deploy with an approval in state.
func (f *fixture) query(t *testing.T, depID string, src *store.ConnectorSource, name, sql, state string, params ...connector.Param) string {
	t.Helper()
	ctx := context.Background()
	p, _, err := connector.Prepare(connector.QueryDef{Name: name, SQL: sql, Params: params}, connector.BindNumbered, nil)
	require.NoError(t, err)
	hash := connector.Hash(src.ID, p)
	raw, err := json.Marshal(p.Params)
	require.NoError(t, err)
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, depID, []store.DropQuery{{Name: name, SourceID: src.ID, SQL: sql, SQLHash: hash,
		Params: raw, ViewerParams: p.ViewerParams, Columns: json.RawMessage(`[]`)}}))
	a := &store.QueryApproval{DropID: f.drop.ID, SourceID: src.ID, SQLHash: hash, State: state, Reason: "costs are private", FirstName: name, DecidedAt: f.now}
	if _, err := f.st.Connectors().EnsureApproval(ctx, a); err != nil {
		require.NoError(t, err)
	}
	a.State, a.Reason = state, "costs are private"
	require.NoError(t, f.st.Connectors().SetApproval(ctx, a))
	return hash
}

func detail(t *testing.T, body []byte) string {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p))
	d, _ := p["detail"].(string)
	return d
}

func connectFixture(t *testing.T) (*fixture, *store.ConnectorSource) {
	f := newFixture(t, nil, 5<<20).withPlatform(true)
	f.publish(t, "dash", map[string]string{"index.html": ""})
	src := f.withConnectors(t, nil)
	return f, src
}

func TestRunningAQueryByItsState(t *testing.T) {
	f, src := connectFixture(t)
	f.query(t, f.live.ID, src, "signups", "SELECT channel, sum(signups) AS n FROM marketing.daily_signups GROUP BY channel ORDER BY channel", store.QueryApproved)
	f.query(t, f.live.ID, src, "waiting", "SELECT 1 AS one", store.QueryPending)
	f.query(t, f.live.ID, src, "refused", "SELECT 2 AS two", store.QueryDenied)
	f.query(t, f.live.ID, src, "blocked", "SELECT 3 AS three", store.QueryBlocked)

	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/signups", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	var a struct {
		Columns     []connector.Column `json:"columns"`
		Rows        [][]any            `json:"rows"`
		FetchedAt   time.Time          `json:"fetchedAt"`
		CachedUntil time.Time          `json:"cachedUntil"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &a))
	require.Equal(t, []connector.Column{{Name: "channel", Type: connector.TypeString}, {Name: "n", Type: connector.TypeInt}}, a.Columns)
	require.Len(t, a.Rows, 3)
	require.Equal(t, []any{"app"}, a.Rows[0][:1])
	require.True(t, a.CachedUntil.Equal(a.FetchedAt.Add(15*time.Minute)), "the source's default cache time")

	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/waiting", "ALICE", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "waiting for approval")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/refused", "ALICE", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "costs are private", "the admin's reason")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/blocked", "ALICE", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "blocked")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/nope", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code)
	rr = f.platform("GET", "dash", "/_dropshelf/connect/other/signups", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code, "the query names another source than the path")

	// The owner on the version's own preview address may run what is waiting, never what an admin
	// refused or a scope change blocked.
	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/waiting", "U", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/refused", "U", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/blocked", "U", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
}

// A blocked query's reason names a grant and tables, which are its drop's managers' to read; a
// viewer is told only that its source's access changed (grants addendum 6).
func TestABlockedQuerysReasonIsForItsManagers(t *testing.T) {
	f, src := connectFixture(t)
	ctx := context.Background()
	hash := f.query(t, f.live.ID, src, "blocked", "SELECT 3 AS three", store.QueryBlocked)
	a, err := f.st.Connectors().GetApproval(ctx, f.drop.ID, src.ID, hash)
	require.NoError(t, err)
	a.Reason = "runs under crew:sales, which no longer covers sales.revenue_by_region"
	require.NoError(t, f.st.Connectors().SetApproval(ctx, a))

	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/blocked", "ALICE", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "blocked since its source's access changed")
	require.NotContains(t, rr.Body.String(), "crew:sales")
	require.NotContains(t, rr.Body.String(), "revenue_by_region")

	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/blocked", "U", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "crew:sales", "the owner reads why")
	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/waiting", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code, "a non-editor has no preview address")

	rr = f.platform("GET", "dash", "/_dropshelf/queries.yaml", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code, "the queries file is never served")
}

func TestAnOlderVersionAnswersByTodaysApproval(t *testing.T) {
	f, src := connectFixture(t)
	ctx := context.Background()
	hash := f.query(t, f.live.ID, src, "q", "SELECT 1 AS one", store.QueryApproved)
	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/q", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code)
	a, err := f.st.Connectors().GetApproval(ctx, f.drop.ID, src.ID, hash)
	require.NoError(t, err)
	a.State, a.Reason = store.QueryDenied, "no"
	require.NoError(t, f.st.Connectors().SetApproval(ctx, a))
	// Version 2 without queries goes live, then version 1 again.
	v2 := f.pendingDeploy("D-v2")
	v2.DropID = f.drop.ID
	require.NoError(t, f.st.Deploys().Create(ctx, v2))
	f.goLive(t, f.drop, v2, map[string]string{"index.html": "2"})
	f.drops.Invalidate("dash")
	f.pointAt(t, f.drop, f.live.ID)
	f.drops.Invalidate("dash")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/q", "ALICE", "", nil)
	require.Equal(t, http.StatusForbidden, rr.Code, "today's denial, not the approval the version was deployed under")
}

func TestQueryParameters(t *testing.T) {
	f, src := connectFixture(t)
	f.query(t, f.live.ID, src, "web", "SELECT count(*) AS n FROM marketing.daily_signups WHERE day >= :from AND channel = :channel", store.QueryApproved,
		connector.Param{Name: "from", Type: connector.ParamDate}, connector.Param{Name: "channel", Type: connector.ParamEnum, Values: []string{"web", "app"}})
	// The seed's days move with the calendar: a from long past finds every day, one far ahead none.
	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/web?from=2000-01-01&channel=web", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NotContains(t, rr.Body.String(), `"rows":[[0]]`)
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/web?from=2999-01-01&channel=web", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"rows":[[0]]`, "from reaches the query")
	for q, name := range map[string]string{
		"from=2026-13-40&channel=web":                    "from",
		"from=2026-10-20&channel=Web":                    "channel",
		"from=2026-10-20&channel=web&viewer_email=a%40b": "viewer_email",
		"channel=web": "from",
	} {
		rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/web?"+q, "ALICE", "", nil)
		require.Equal(t, http.StatusBadRequest, rr.Code, q)
		require.Contains(t, detail(t, rr.Body.Bytes()), name, q)
	}
}

func TestViewerParametersAreTheVisitors(t *testing.T) {
	f, src := connectFixture(t)
	f.query(t, f.live.ID, src, "me", "SELECT CAST(:viewer_email AS text) AS me", store.QueryApproved)
	for user, email := range map[string]string{"ALICE": "alice@example.com", "BOB": "bob@example.com"} {
		rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/me", user, "", nil)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.Contains(t, rr.Body.String(), `"rows":[["`+email+`"]]`, "each visitor gets their own rows, never another's cached ones")
	}
}

func TestConnectErrors(t *testing.T) {
	f, src := connectFixture(t)
	ctx := context.Background()
	f.query(t, f.live.ID, src, "many", "SELECT day FROM marketing.daily_signups", store.QueryApproved)
	f.query(t, f.live.ID, src, "broken", "SELECT no_such_column FROM marketing.daily_signups", store.QueryApproved)
	f.query(t, f.live.ID, src, "slow", "SELECT pg_sleep(2) IS NULL AS slept", store.QueryApproved)
	f.query(t, f.live.ID, src, "empty", "SELECT day, channel FROM marketing.daily_signups WHERE false", store.QueryApproved)
	src.MaxRows, src.Timeout, src.UpdatedAt = 3, 300*time.Millisecond, f.now.Add(time.Second)
	require.NoError(t, f.st.Connectors().UpdateSource(ctx, src))

	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/many", "ALICE", "", nil)
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "aggregate it or add a LIMIT")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/slow", "ALICE", "", nil)
	require.Equal(t, http.StatusGatewayTimeout, rr.Code)
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/broken", "ALICE", "", nil)
	require.Equal(t, http.StatusBadGateway, rr.Code)
	require.NotContains(t, detail(t, rr.Body.Bytes()), "no_such_column", "a viewer is not told the database's words")
	rr = f.platformOnVersion("GET", "dash", f.live.Version, "/_dropshelf/connect/sales/broken", "U", "", nil)
	require.Equal(t, http.StatusBadGateway, rr.Code)
	require.Contains(t, detail(t, rr.Body.Bytes()), "no_such_column", "a manager on the preview address is")
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/empty", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"columns":[{"name":"day","type":"date"},{"name":"channel","type":"string"}],"rows":[]`)
}

// stubRunner answers every run with err, for the answers a real source cannot be made to give on cue.
type stubRunner struct{ err error }

func (s stubRunner) Run(context.Context, connector.RunRequest) (*connector.Answer, error) {
	return nil, s.err
}

func TestBusyAndRateLimitedAnswers(t *testing.T) {
	f, src := connectFixture(t)
	f.query(t, f.live.ID, src, "q", "SELECT 1 AS one", store.QueryApproved)
	f.plat.Runner = stubRunner{err: &connector.RateLimitError{RetryAfter: 12500 * time.Millisecond}}
	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/q", "ALICE", "", nil)
	require.Equal(t, http.StatusTooManyRequests, rr.Code)
	require.Equal(t, "13", rr.Header().Get("Retry-After"))
	f.plat.Runner = stubRunner{err: connector.ErrBusy}
	rr = f.platform("GET", "dash", "/_dropshelf/connect/sales/q", "ALICE", "", nil)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
	require.Equal(t, "1", rr.Header().Get("Retry-After"))
}

func TestConnectorsOffIs404(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true)
	f.publish(t, "dash", map[string]string{"index.html": ""})
	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/q", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code)
}

// An admin who stops a query being offered to agents leaves the drop's page as it was.
func TestADeniedListingLeavesThePage(t *testing.T) {
	f, src := connectFixture(t)
	f.query(t, f.live.ID, src, "signups", "SELECT count(*) AS n FROM marketing.daily_signups", store.QueryApproved)
	require.NoError(t, f.st.Connectors().DenyListing(context.Background(), f.drop.ID, "signups", "ADMIN", "Not for agents.", f.now))
	rr := f.platform("GET", "dash", "/_dropshelf/connect/sales/signups", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"rows":[[`)
	rr = f.platform("GET", "dash", "/_dropshelf/connect/another/signups", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code, "the query's own source, as before")
}
