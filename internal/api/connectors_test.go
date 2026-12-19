package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/connectortest"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	_ "github.com/dropshelf/dropshelf/internal/connector/postgres"
	"github.com/dropshelf/dropshelf/internal/store"
)

const secretPlaintext = "reader"

// withConnectors turns connectors on for the fixture's handler.
func withConnectors(t *testing.T, f *fixture) *connector.Runtime {
	t.Helper()
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 100, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		f.st.Connectors(), func() time.Time { return f.now }, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	svc := *f.deps.Admin
	svc.Connectors, svc.Rechecks = rt, &admin.Rechecks{}
	svc.ConnectorDefaults.Cache.UnmarshalText([]byte("15m"))
	svc.ConnectorDefaults.MinCache.UnmarshalText([]byte("1m"))
	svc.ConnectorDefaults.Timeout.UnmarshalText([]byte("30s"))
	svc.ConnectorDefaults.MaxRows, svc.ConnectorDefaults.MaxConcurrent, svc.ConnectorDefaults.MaxBytes = 10000, 4, 5<<20
	f.deps.Admin = &svc
	f.h = New(f.deps)
	return rt
}

func sourceBody(t *testing.T, name string, extra map[string]any) string {
	t.Helper()
	u := connectortest.PostgresFixture(t)
	body := map[string]any{"name": name, "driver": "postgres", "config": json.RawMessage(connectortest.PostgresConfig(t, u, "dropshelf_reader")),
		"secret": secretPlaintext,
		"grants": []map[string]any{{"kind": "crew", "value": "sales", "all": false, "scope": []map[string]string{{"schema": "marketing"}}}}}
	for k, v := range extra {
		body[k] = v
	}
	b, err := json.Marshal(body)
	require.NoError(t, err)
	return string(b)
}

func TestConnectorRoutesAreOffWithConnectorsOff(t *testing.T) {
	f := newFixture(t)
	for _, c := range []call{
		{method: "GET", path: "/api/v1/admin/connectors"},
		{method: "POST", path: "/api/v1/admin/connectors", body: "{}"},
		{method: "GET", path: "/api/v1/admin/connectors/X"},
		{method: "PATCH", path: "/api/v1/admin/connectors/X", body: "{}"},
		{method: "DELETE", path: "/api/v1/admin/connectors/X"},
		{method: "POST", path: "/api/v1/admin/connectors/X/test", body: "{}"},
		{method: "GET", path: "/api/v1/admin/connectors/X/catalog"},
	} {
		c.user = "admin"
		if c.body != "" {
			c.contentType = "application/json"
		}
		rr, _ := f.do(t, c)
		require.Equal(t, http.StatusNotFound, rr.Code, c.method+" "+c.path)
	}
}

func TestAdminConnectorSources(t *testing.T) {
	f := newFixture(t)
	rt := withConnectors(t, f)
	rr, _ := f.do(t, call{method: "GET", path: "/api/v1/admin/connectors", user: "alice"})
	require.Equal(t, http.StatusForbidden, rr.Code, "admins only")

	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "sales", nil), contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	require.Equal(t, "set", out["secret"])
	require.Equal(t, "15m", out["cacheDefault"])
	require.EqualValues(t, 10000, out["maxRows"])
	id := out["id"].(string)
	src, err := f.st.Connectors().GetSource(context.Background(), id)
	require.NoError(t, err)
	require.NotContains(t, rr.Body.String(), `"`+secretPlaintext+`"`, "the credential never comes back")
	require.NotContains(t, rr.Body.String(), string(src.SecretSealed))
	opened, err := rt.Sealer().Open(src.SecretSealed)
	require.NoError(t, err)
	require.Equal(t, secretPlaintext, string(opened))

	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + id, user: "admin", body: `{"maxRows":50}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NotContains(t, out, "policy", "the rules are the grants'")
	require.Equal(t, "open", out["grants"].([]any)[0].(map[string]any)["policy"], "a grant without rules is open")
	require.Equal(t, "any", out["grants"].([]any)[0].(map[string]any)["visibility"])
	require.EqualValues(t, 50, out["maxRows"])
	require.Equal(t, "set", out["secret"], "an update without a secret keeps it")
	require.Equal(t, "sales", out["name"])

	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + id, user: "admin", body: `{"secret":"${DROPSHELF_CONNECTOR_SALES}"}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "env:DROPSHELF_CONNECTOR_SALES", out["secret"])
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + id, user: "admin", body: `{"secret":"${DROPSHELF_SESSION_SECRET}"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, out["detail"], "DROPSHELF_CONNECTOR_")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + id, user: "admin", body: `{"secret":"` + secretPlaintext + `"}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code)

	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "sales", nil), contentType: "application/json"})
	require.Equal(t, http.StatusConflict, rr.Code, "names are unique")
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "bad", map[string]any{"maxRows": 100001}), contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: `{"name":"x","nope":1}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code, "unknown fields are refused")

	rr, list := f.do(t, call{method: "GET", path: "/api/v1/admin/connectors", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, list["sources"], 1)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/admin/connectors/" + id, user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/admin/connectors/nope", user: "admin"})
	require.Equal(t, http.StatusNotFound, rr.Code)

	rr, out = f.do(t, call{method: "POST", path: "/api/v1/admin/connectors/" + id + "/test", user: "admin", body: "{}", contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, true, out["ok"])
	require.EqualValues(t, 7, out["relations"])
	require.EqualValues(t, 4, out["covered"])
	require.Equal(t, true, out["roleWider"])
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/admin/connectors/" + id + "/catalog", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, out["relations"], 7)

	// A version that uses the source holds it.
	ctx := context.Background()
	d := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: "dash", OwnerID: "ALICE", Visibility: store.VisibilityRestricted, CreatedAt: f.now, UpdatedAt: f.now}
	require.NoError(t, f.st.Drops().Create(ctx, d))
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: d.ID, Status: store.DeployReady, Source: "api", CreatedBy: "ALICE", CreatedAt: f.now}
	require.NoError(t, f.st.Deploys().Create(ctx, dep))
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{{Name: "q", SourceID: id, SQL: "SELECT 1", SQLHash: "h"}}))
	rr, out = f.do(t, call{method: "DELETE", path: "/api/v1/admin/connectors/" + id, user: "admin"})
	require.Equal(t, http.StatusConflict, rr.Code)
	require.Contains(t, out["detail"], "dash")

}

func TestMakingADropPublicRespectsRestrictedGrants(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	ctx := context.Background()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "secret", map[string]any{
		"grants": []map[string]any{{"kind": "crew", "value": "sales", "all": true, "visibility": "restricted"}}}), contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code)
	id := out["id"].(string)
	createWith(t, f, "type=site&slug=dash&visibility=restricted")
	d, err := f.st.Drops().GetBySlug(ctx, "dash")
	require.NoError(t, err)
	src, err := f.st.Connectors().GetSource(ctx, id)
	require.NoError(t, err)
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, *d.CurrentDeployID, []store.DropQuery{{Name: "q", SourceID: id, SQL: "SELECT 1", SQLHash: "h",
		BoundTo: []store.GrantRef{store.RefOf(src.Grants[0])}}}))
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/drops/dash", user: "alice", body: `{"visibility":"public"}`, contentType: "application/json"})
	require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
	require.Contains(t, out["detail"], "secret")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/dash", user: "alice", body: `{"visibility":"private"}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, "restricted to private is fine")
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{15 * time.Minute: "15m", time.Hour: "1h", 30 * time.Second: "30s", 90 * time.Second: "1m30s",
		24 * time.Hour: "1d", 90 * time.Minute: "1h30m", 1500 * time.Millisecond: "1.5s"} {
		require.Equal(t, want, shortDuration(d), d.String())
	}
}

// connectorDrop gives the fixture a source the given access and alice's drop dash with a live
// version whose query q reads marketing.daily_signups, in state.
func connectorDrop(t *testing.T, f *fixture, access, state string) (sourceID, hash string) {
	t.Helper()
	ctx := context.Background()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin",
		body:        sourceBody(t, "sales", map[string]any{"grants": []map[string]any{{"kind": "email", "value": access, "all": false, "scope": []map[string]string{{"schema": "marketing"}}}}}),
		contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	sourceID = out["id"].(string)
	src, err := f.st.Connectors().GetSource(ctx, sourceID)
	require.NoError(t, err)
	createWith(t, f, "type=site&slug=dash")
	d, err := f.st.Drops().GetBySlug(ctx, "dash")
	require.NoError(t, err)
	p, _, err := connector.Prepare(connector.QueryDef{Name: "q", SQL: "SELECT count(*) AS n FROM marketing.daily_signups"}, connector.BindNumbered, nil)
	require.NoError(t, err)
	hash = connector.Hash(sourceID, p)
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, *d.CurrentDeployID, []store.DropQuery{{Name: "q", SourceID: sourceID, SQL: p.SQL, SQLHash: hash,
		Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[{"name":"n","type":"int"}]`),
		Relations: json.RawMessage(`[{"schema":"marketing","name":"daily_signups"}]`), Named: json.RawMessage(`[{"schema":"marketing","name":"daily_signups"}]`),
		BoundTo: []store.GrantRef{store.RefOf(src.Grants[0])}}}))
	_, err = f.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: sourceID, SQLHash: hash, State: state, FirstName: "q", DecidedAt: f.now})
	require.NoError(t, err)
	n := &store.Notification{ID: ulid.Make().String(), UserID: "ADMIN", Kind: "query_held", DropID: d.ID, ActorID: "ALICE",
		QuerySourceID: sourceID, QueryHash: hash, QueryName: "q", Excerpt: "sales", CreatedAt: f.now}
	require.NoError(t, f.st.Notifications().Notify(ctx, n, 0))
	return sourceID, hash
}

func TestTheNewConnectorRoutesAreOffWithConnectorsOff(t *testing.T) {
	f := newFixture(t)
	createWith(t, f, "type=site&slug=dash")
	for _, c := range []call{
		{method: "GET", path: "/api/v1/admin/queries", user: "admin"},
		{method: "POST", path: "/api/v1/admin/queries/D/S/H/approve", user: "admin", body: "{}", contentType: "application/json"},
		{method: "POST", path: "/api/v1/admin/queries/D/S/H/deny", user: "admin", body: "{}", contentType: "application/json"},
		{method: "GET", path: "/api/v1/connectors", user: "alice"},
		{method: "GET", path: "/api/v1/connectors/sales", user: "alice"},
		{method: "POST", path: "/api/v1/connectors/sales/run", user: "alice", body: `{"sql":"SELECT 1"}`, contentType: "application/json"},
		{method: "GET", path: "/api/v1/drops/dash/queries", user: "alice"},
	} {
		rr, _ := f.do(t, c)
		require.Equal(t, http.StatusNotFound, rr.Code, c.method+" "+c.path)
	}
}

func TestAdminQueries(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	ctx := context.Background()
	sourceID, hash := connectorDrop(t, f, "alice@example.com", store.QueryPending)
	d, err := f.st.Drops().GetBySlug(ctx, "dash")
	require.NoError(t, err)

	rr, out := f.do(t, call{method: "GET", path: "/api/v1/admin/queries?state=pending", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	items := out["items"].([]any)
	require.Len(t, items, 1)
	row := items[0].(map[string]any)
	require.Equal(t, "dash", row["drop"].(map[string]any)["slug"])
	require.Equal(t, "sales", row["source"].(map[string]any)["name"])
	require.Equal(t, "q", row["name"])
	require.Equal(t, "pending", row["state"])
	require.Contains(t, row["sql"], "marketing.daily_signups")

	// The drop filter takes part of a slug, in any case, and text no drop has lists nothing: the
	// dashboard sends what the admin has typed so far.
	for _, part := range []string{"dash", "as", "DA"} {
		rr, out = f.do(t, call{method: "GET", path: "/api/v1/admin/queries?drop=" + part, user: "admin"})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.Len(t, out["items"].([]any), 1, part)
	}
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/admin/queries?drop=dail", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Empty(t, out["items"].([]any))
	require.Equal(t, hash, row["hash"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/admin/queries", user: "alice"})
	require.Equal(t, http.StatusForbidden, rr.Code)

	base := "/api/v1/admin/queries/" + d.ID + "/" + sourceID + "/" + hash
	rr, _ = f.do(t, call{method: "POST", path: base + "/deny", user: "admin", body: `{"reason":"costs are private"}`, contentType: "application/json"})
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
	a, err := f.st.Connectors().GetApproval(ctx, d.ID, sourceID, hash)
	require.NoError(t, err)
	require.Equal(t, "denied", a.State)
	require.Equal(t, "costs are private", a.Reason)
	rr, _ = f.do(t, call{method: "POST", path: base + "/approve", user: "admin", body: "{}", contentType: "application/json"})
	require.Equal(t, http.StatusNoContent, rr.Code)
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/admin/queries/" + d.ID + "/" + sourceID + "/nope/approve", user: "admin", body: "{}", contentType: "application/json"})
	require.Equal(t, http.StatusNotFound, rr.Code)

	// The bell names a query line's query; a comment line still works beside it.
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/me/notifications", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	line := out["items"].([]any)[0].(map[string]any)
	require.Equal(t, "query_held", line["kind"])
	require.Equal(t, map[string]any{"source": "sales", "name": "q"}, line["query"])
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/me/notifications", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code)
	var kinds []string
	for _, it := range out["items"].([]any) {
		kinds = append(kinds, it.(map[string]any)["kind"].(string))
	}
	require.Equal(t, []string{"query_decided", "query_decided"}, kinds, "the owner is told of each decision")
}

func TestMemberConnectorRoutes(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	connectorDrop(t, f, "alice@example.com", store.QueryApproved)

	rr, out := f.do(t, call{method: "GET", path: "/api/v1/connectors", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code)
	srcs := out["sources"].([]any)
	require.Len(t, srcs, 1)
	require.Equal(t, "sales", srcs[0].(map[string]any)["name"])
	require.NotContains(t, rr.Body.String(), "secret", "members see no credentials, not even that one is set")
	require.NotContains(t, rr.Body.String(), "dropshelf_reader", "nor the connection's config")
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/connectors", user: "bob"})
	require.Equal(t, http.StatusOK, rr.Code)
	require.Empty(t, out["sources"], "bob may use nothing")

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/connectors/sales", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Len(t, out["relations"], 4, "the scoped catalog, the four relations of marketing")
	require.NotContains(t, rr.Body.String(), "revenue_by_region", "never the table behind the marketing view, not even as what it reads")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/connectors/sales", user: "bob"})
	require.Equal(t, http.StatusNotFound, rr.Code)

	rr, out = f.do(t, call{method: "POST", path: "/api/v1/connectors/sales/run", user: "alice",
		body: `{"sql":"SELECT channel FROM marketing.daily_signups WHERE day = :day ORDER BY channel","params":{"day":"2026-10-26"}}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, []any{[]any{"app"}, []any{"tv"}, []any{"web"}}, out["rows"])
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/connectors/sales/run", user: "alice", body: `{"sql":"SELECT * FROM sales.revenue_by_region"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, out["detail"], "admit only through a view", "the table behind the marketing view")
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/connectors/sales/run", user: "alice", body: `{"sql":"SELECT * FROM sales.region_owners"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, out["detail"], "which none of your grants on source sales covers")
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/connectors/sales/run", user: "alice", body: `{"sql":"SELECT day FROM marketing.daily_signups"}`, contentType: "application/json"})
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	require.Contains(t, out["detail"], "100 rows")
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/connectors/sales/run", user: "bob", body: `{"sql":"SELECT 1"}`, contentType: "application/json"})
	require.Equal(t, http.StatusNotFound, rr.Code)

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/dash/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	q := out["queries"].([]any)[0].(map[string]any)
	require.Equal(t, "q", q["name"])
	require.Equal(t, "sales", q["source"])
	require.Equal(t, "approved", q["state"])
	require.Equal(t, []any{map[string]any{"name": "n", "type": "int"}}, q["columns"])
	require.Contains(t, q, "runs7d")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/dash/queries", user: "bob"})
	require.Equal(t, http.StatusNotFound, rr.Code, "only the drop's managers")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/dash/queries?version=99", user: "alice"})
	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestRestrictingAGrantPublicDropsRunUnderIs409(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	sourceID, _ := connectorDrop(t, f, "alice@example.com", store.QueryApproved)
	d, err := f.st.Drops().GetBySlug(context.Background(), "dash")
	require.NoError(t, err)
	require.Equal(t, store.VisibilityPublic, d.Visibility)
	src, err := f.st.Connectors().GetSource(context.Background(), sourceID)
	require.NoError(t, err)
	body := fmt.Sprintf(`{"grantsVersion":%d,"grants":[{"kind":"email","value":"alice@example.com","all":false,"scope":[{"schema":"marketing"}],"visibility":"restricted"}]}`, src.GrantsVersion)
	rr, out := f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + sourceID, user: "admin", body: body, contentType: "application/json"})
	require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "dash")
	require.Contains(t, rr.Body.String(), "Used by public drops")
	require.Equal(t, []any{"dash"}, out["drops"], "the drops are a list, not only words in the detail")

	// A source kept versions read cannot be deleted, and the refusal lists those drops too.
	rr, out = f.do(t, call{method: "DELETE", path: "/api/v1/admin/connectors/" + sourceID, user: "admin"})
	require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
	require.Equal(t, []any{"dash"}, out["drops"])
}

// A drop's queries read every approval the drop has, not a first page of them: the stable queries of
// the live version, decided long ago, are the ones a page ordered by decision would leave out.
func TestADropsQueriesReadEveryApproval(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	sourceID, _ := connectorDrop(t, f, "alice@example.com", store.QueryApproved)
	ctx := context.Background()
	d, err := f.st.Drops().GetBySlug(ctx, "dash")
	require.NoError(t, err)
	for i := 0; i < 205; i++ {
		_, err := f.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: sourceID, SQLHash: fmt.Sprintf("old%03d", i),
			State: store.QueryDenied, FirstName: "gone", DecidedAt: f.now.Add(time.Duration(i+1) * time.Minute)})
		require.NoError(t, err)
	}
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/dash/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	qs := out["queries"].([]any)
	require.Len(t, qs, 1)
	require.Equal(t, "approved", qs[0].(map[string]any)["state"])
}

// builtInSource is the fixture with connectors on and the documents source there.
func builtInSource(t *testing.T) (*fixture, *store.ConnectorSource) {
	t.Helper()
	f := newFixture(t)
	withConnectors(t, f)
	require.NoError(t, dockind.Ensure(context.Background(), f.st, f.now))
	src, err := f.st.Connectors().GetSourceByName(context.Background(), connector.DocsSource)
	require.NoError(t, err)
	return f, src
}

func TestTheBuiltInSourceIsNotListedForMembers(t *testing.T) {
	f, _ := builtInSource(t)
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/connectors", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Empty(t, out["sources"], "it is not a source a member writes a statement or a call for")
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/connections", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Empty(t, out["connections"], "there is nothing to sign in to")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/connectors/documents", user: "alice"})
	require.Equal(t, http.StatusNotFound, rr.Code, "as a source that is not there")
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/connectors/documents/run", user: "alice", body: `{"sql":"SELECT 1"}`, contentType: "application/json"})
	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestTheBuiltInSourceCannotBeChanged(t *testing.T) {
	f, src := builtInSource(t)
	// An admin sees it, marked as built in.
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/admin/connectors", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	list := out["sources"].([]any)
	require.Len(t, list, 1)
	require.Equal(t, true, list[0].(map[string]any)["builtIn"])
	require.Equal(t, "documents", list[0].(map[string]any)["kind"])

	for name, c := range map[string]call{
		"change": {method: "PATCH", path: "/api/v1/admin/connectors/" + src.ID, body: `{"maxRows":5}`, contentType: "application/json"},
		"rename": {method: "PATCH", path: "/api/v1/admin/connectors/" + src.ID, body: `{"name":"mine"}`, contentType: "application/json"},
		"delete": {method: "DELETE", path: "/api/v1/admin/connectors/" + src.ID},
		"test":   {method: "POST", path: "/api/v1/admin/connectors/" + src.ID + "/test", body: `{}`, contentType: "application/json"},
		"typed":  {method: "POST", path: "/api/v1/admin/connectors/test?source=" + src.ID, body: `{"driver":"postgres","config":{"host":"db"}}`, contentType: "application/json"},
	} {
		c.user = "admin"
		rr, _ := f.do(t, c)
		require.Equal(t, http.StatusConflict, rr.Code, "%s: %s", name, rr.Body.String())
		require.Contains(t, rr.Body.String(), "built in", name)
	}
	got, err := f.st.Connectors().GetSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.Equal(t, 1000, got.MaxRows)
	require.Equal(t, connector.DocsSource, got.Name)
}

func TestASourceCannotTakeTheReservedName(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "documents", nil), contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "kept for the built-in source")

	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "sales", nil), contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + out["id"].(string), user: "admin", body: `{"name":"documents"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "kept for the built-in source")
}

// An instance may have had a source of that name before the name was kept: it stays the admin's.
func TestAnOlderSourceWithTheReservedNameIsStillTheAdmins(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	ctx := context.Background()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "sales", nil), contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	id := out["id"].(string)
	src, err := f.st.Connectors().GetSource(ctx, id)
	require.NoError(t, err)
	src.Name = connector.DocsSource
	require.NoError(t, f.st.Connectors().UpdateSource(ctx, src))

	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/admin/connectors/" + id, user: "admin", body: `{"maxRows":50}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.EqualValues(t, 50, out["maxRows"])
	require.NotContains(t, out, "builtIn")
	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/admin/connectors/" + id, user: "admin"})
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
}

func TestTheSchemaSaysASourceMayBeBuiltIn(t *testing.T) {
	doc, err := OpenAPIJSON("https://drop.example.com")
	require.NoError(t, err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Description string }
			}
		}
	}
	require.NoError(t, json.Unmarshal(doc, &spec))
	props := spec.Components.Schemas["ConnectorSource"].Properties
	require.Contains(t, props["builtIn"].Description, "built in")
	require.Contains(t, props["kind"].Description, "documents")
}
