package connector_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/connectortest"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	_ "github.com/dropshelf/dropshelf/internal/connector/postgres"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/store"
)

var t0 = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

type checkEnv struct {
	st                     store.Store
	rt                     *connector.Runtime
	c                      *connector.Checker
	admin, owner, stranger auth.Principal
	// marketer is in group marketing, which the warehouse source grants the marketing schema.
	marketer  auth.Principal
	warehouse *store.ConnectorSource
}

func newCheckEnv(t *testing.T) *checkEnv {
	t.Helper()
	u := connectortest.PostgresFixture(t)
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 100, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		st.Connectors(), func() time.Time { return t0 }, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	e := &checkEnv{st: st, rt: rt}
	mk := func(email string, admin bool, groups ...string) auth.Principal {
		usr := &store.User{ID: ulid.Make().String(), Email: email, Name: email, IsAdmin: admin, Groups: groups, CreatedAt: t0, LastLoginAt: t0}
		require.NoError(t, st.Users().Create(ctx, usr))
		return auth.Principal{UserID: usr.ID, Email: email, Admin: admin}
	}
	e.admin = mk("admin@example.com", true)
	e.owner = mk("owner@example.com", false, "sales")
	e.stranger = mk("stranger@example.com", false)
	e.marketer = mk("marketer@example.com", false, "marketing")
	e.c = &connector.Checker{Store: st, Runtime: rt, Groups: func(ctx context.Context, id string) ([]string, error) {
		usr, err := st.Users().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return usr.Groups, nil
	}}
	sealed, err := rt.Sealer().Seal([]byte("reader"))
	require.NoError(t, err)
	for _, s := range []*store.ConnectorSource{
		{Name: "sales", Grants: salesGrant([]store.ScopeEntry{{Schema: "marketing"}, {Schema: "sales", Table: "revenue_by_region"}, {Schema: "sales", Table: "region_owners"}},
			store.PolicyOpen, store.GrantVisibilityAny)},
		{Name: "held", Grants: salesGrant([]store.ScopeEntry{{Schema: "marketing"}}, "held", store.GrantVisibilityAny)},
		{Name: "narrow", Grants: salesGrant([]store.ScopeEntry{{Schema: "sales", Table: "revenue_by_region"}}, store.PolicyOpen, store.GrantVisibilityAny)},
		{Name: "secret", Grants: salesGrant([]store.ScopeEntry{{Schema: "marketing"}}, store.PolicyOpen, store.GrantVisibilityRestricted)},
	} {
		s.ID, s.Kind, s.Driver = ulid.Make().String(), "sql", "postgres"
		s.Config = connectortest.PostgresConfig(t, u, "dropshelf_reader")
		s.SecretSealed = sealed
		s.CacheDefault, s.CacheMin, s.Timeout = 15*time.Minute, time.Minute, 30*time.Second
		s.MaxRows, s.MaxBytes, s.MaxConcurrent = 1000, 1<<20, 2
		s.CreatedBy, s.CreatedAt, s.UpdatedAt = e.admin.UserID, t0, t0
		require.NoError(t, st.Connectors().CreateSource(ctx, s))
	}
	// One source, two teams: sales reads everything, marketing its schema (grants addendum).
	w := &store.ConnectorSource{ID: ulid.Make().String(), Name: "warehouse", Kind: "sql", Driver: "postgres", Config: connectortest.PostgresConfig(t, u, "dropshelf_reader"), SecretSealed: sealed,
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 30 * time.Second, MaxRows: 1000, MaxBytes: 1 << 20, MaxConcurrent: 2,
		Grants: []store.SourceGrant{{Kind: "crew", Value: "sales", All: true},
			{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}}},
		CreatedBy: e.admin.UserID, CreatedAt: t0, UpdatedAt: t0}
	require.NoError(t, st.Connectors().CreateSource(ctx, w))
	e.warehouse = w
	return e
}

// salesGrant is the sales team's grant of scope.
func salesGrant(scope []store.ScopeEntry, policy, visibility string) []store.SourceGrant {
	return []store.SourceGrant{{Kind: "crew", Value: "sales", Scope: scope, Policy: policy, Visibility: visibility}}
}

// drop makes a drop and one deploy of it, owned by the owner.
func (e *checkEnv) drop(t *testing.T, slug, visibility string) (*store.Drop, *store.Deploy) {
	t.Helper()
	ctx := context.Background()
	d := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: slug, OwnerID: e.owner.UserID, Visibility: visibility, CreatedAt: t0, UpdatedAt: t0}
	require.NoError(t, e.st.Drops().Create(ctx, d))
	return d, e.deploy(t, d)
}

func (e *checkEnv) deploy(t *testing.T, d *store.Drop) *store.Deploy {
	t.Helper()
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: d.ID, Status: store.DeployReady, Source: "api", CreatedBy: e.owner.UserID, CreatedAt: t0}
	require.NoError(t, e.st.Deploys().Create(context.Background(), dep))
	return dep
}

// deployFile checks and records file as a version of d, the way the deploy service does.
func (e *checkEnv) deployFile(t *testing.T, p auth.Principal, d *store.Drop, file string) []connector.QueryState {
	t.Helper()
	ctx := context.Background()
	qs, err := e.c.Check(ctx, p, d.ID, d.Visibility, []byte(file))
	require.NoError(t, err)
	dep := e.deploy(t, d)
	var states []connector.QueryState
	require.NoError(t, e.st.Tx(ctx, func(tx store.Store) error {
		var err error
		states, err = e.c.Record(ctx, tx, d.ID, dep.ID, p.UserID, qs, t0)
		return err
	}))
	return states
}

const signups = `queries:
  signups:
    source: sales
    sql: SELECT day, channel, signups FROM marketing.daily_signups WHERE day >= :from AND channel = :viewer_email
    params:
      from: { type: date }
`

func TestCheckerAcceptsAQuery(t *testing.T) {
	e := newCheckEnv(t)
	qs, err := e.c.Check(context.Background(), e.owner, "", store.VisibilityPublic, []byte(signups))
	require.NoError(t, err)
	require.Len(t, qs, 1)
	q := qs[0].Query
	require.Equal(t, "signups", q.Name)
	require.Equal(t, "sales", qs[0].Source.Name)
	require.Equal(t, qs[0].Source.ID, q.SourceID)
	require.Len(t, q.SQLHash, 64)
	require.Equal(t, []string{"viewer_email"}, q.ViewerParams)
	require.JSONEq(t, `[{"name":"day","type":"date"},{"name":"channel","type":"string"},{"name":"signups","type":"int"}]`, string(q.Columns))
	require.JSONEq(t, `[{"name":"from","type":"date"}]`, string(q.Params))
	require.Contains(t, q.SQL, ":from", "the author's SQL is stored")
}

func TestCheckerRefusals(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	q := func(source, sql string, extra ...string) string {
		doc := "queries:\n  q:\n    source: " + source + "\n    sql: \"" + sql + "\"\n"
		for _, x := range extra {
			doc += "    " + x + "\n"
		}
		return doc
	}
	for name, tc := range map[string]struct {
		file, visibility string
		p                auth.Principal
		want             string
	}{
		"unknown source":        {q("nope", "SELECT 1"), store.VisibilityPublic, e.owner, "nope"},
		"may not use":           {q("sales", "SELECT 1"), store.VisibilityPublic, e.stranger, "may not use"},
		"restricted only":       {q("secret", "SELECT day FROM marketing.daily_signups"), store.VisibilityPublic, e.owner, "restricted or private"},
		"out of scope via view": {q("narrow", "SELECT * FROM marketing.signups_by_channel"), store.VisibilityPublic, e.owner, "marketing.daily_signups"},
		"out of scope via cte":  {q("narrow", "WITH x AS (SELECT * FROM marketing.daily_signups) SELECT * FROM x"), store.VisibilityPublic, e.owner, "marketing.daily_signups"},
		"out of scope via subquery": {q("narrow", "SELECT * FROM sales.revenue_by_region WHERE region IN (SELECT channel FROM marketing.daily_signups)"),
			store.VisibilityPublic, e.owner, "marketing.daily_signups"},
		"ungranted table":   {q("sales", "SELECT * FROM sales.secret_costs"), store.VisibilityPublic, e.owner, "secret_costs"},
		"a write":           {q("sales", "WITH x AS (DELETE FROM marketing.daily_signups RETURNING *) SELECT count(*) FROM x"), store.VisibilityPublic, e.owner, "single SELECT"},
		"two statements":    {q("sales", "SELECT 1; SELECT 2"), store.VisibilityPublic, e.owner, "single SELECT"},
		"a denied function": {q("sales", "SELECT query_to_xml('select 1', true, true, '')"), store.VisibilityPublic, e.owner, "query_to_xml"},
		"cache too short":   {q("sales", "SELECT 1", "cache: 10s"), store.VisibilityPublic, e.owner, "cache"},
		"bad file":          {"queries: [", store.VisibilityPublic, e.owner, "queries.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.c.Check(ctx, tc.p, "", tc.visibility, []byte(tc.file))
			var ce *connector.CheckError
			require.ErrorAs(t, err, &ce)
			require.Contains(t, ce.Error(), tc.want)
		})
	}
	_, err := e.c.Check(ctx, e.owner, "", store.VisibilityRestricted, []byte(q("secret", "SELECT day FROM marketing.daily_signups")))
	require.NoError(t, err, "a restricted drop may use a restricted-only source")
}

func TestCheckerRefusesAnUnchangedQueryToSomeoneWhoMayNotUseItsSource(t *testing.T) {
	e := newCheckEnv(t)
	d, _ := e.drop(t, "dash", store.VisibilityPublic)
	e.deployFile(t, e.owner, d, signups)
	_, err := e.c.Check(context.Background(), e.stranger, d.ID, d.Visibility, []byte(signups))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce, "whoever deploys a drop with a source on it must be allowed to use it (6.2)")
	require.Contains(t, ce.Error(), "sales")
}

func TestApprovalOnDeploy(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "dash", store.VisibilityPublic)
	states := e.deployFile(t, e.owner, d, signups)
	states[0].BoundTo = whoOnly(states[0].BoundTo)
	require.Equal(t, []connector.QueryState{{Name: "signups", Source: "sales", State: store.QueryApproved,
		BoundTo: []store.GrantRef{{Kind: "crew", Value: "sales"}}}}, states, "bound to the sales team's grant")
	page, err := e.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: d.ID})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "", page.Items[0].DecidedBy, "an automatic decision")

	held := "queries:\n  k:\n    source: held\n    sql: SELECT channel FROM marketing.daily_signups WHERE channel = :kind\n    params:\n      kind: { type: enum, values: [web, app] }\n"
	states = e.deployFile(t, e.owner, d, held)
	require.Equal(t, store.QueryPending, states[0].State)
	n, err := e.st.Notifications().CountUnread(ctx, e.admin.UserID, "")
	require.NoError(t, err)
	require.Equal(t, 1, n.All, "the admin is told")
	list, err := e.st.Notifications().List(ctx, e.admin.UserID, store.ListOptions{})
	require.NoError(t, err)
	require.Equal(t, "query_held", list.Items[0].Kind)
	require.Equal(t, "k", list.Items[0].QueryName)
	require.Equal(t, e.owner.UserID, list.Items[0].ActorID)

	states = e.deployFile(t, e.owner, d, held)
	require.Equal(t, store.QueryPending, states[0].State)
	page, err = e.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: d.ID})
	require.NoError(t, err)
	require.Len(t, page.Items, 2, "the same SQL and parameters again add nothing")
	n, err = e.st.Notifications().CountUnread(ctx, e.admin.UserID, "")
	require.NoError(t, err)
	require.Equal(t, 1, n.All, "and tell nobody again")

	widened := "queries:\n  k:\n    source: held\n    sql: SELECT channel FROM marketing.daily_signups WHERE channel = :kind\n    params:\n      kind: { type: enum, values: [web, app, tv] }\n"
	states = e.deployFile(t, e.owner, d, widened)
	require.Equal(t, store.QueryPending, states[0].State)
	page, err = e.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: d.ID})
	require.NoError(t, err)
	require.Len(t, page.Items, 3, "widening an enum is held again")
}

func TestSameSQLInTwoDropsIsApprovedSeparately(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	file := "queries:\n  q:\n    source: held\n    sql: SELECT count(*) AS n FROM marketing.daily_signups\n"
	a, _ := e.drop(t, "a", store.VisibilityPublic)
	b, _ := e.drop(t, "b", store.VisibilityPublic)
	e.deployFile(t, e.owner, a, file)
	e.deployFile(t, e.owner, b, file)
	pa, err := e.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: a.ID})
	require.NoError(t, err)
	pb, err := e.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: b.ID})
	require.NoError(t, err)
	require.Equal(t, pa.Items[0].SQLHash, pb.Items[0].SQLHash)
	row := pa.Items[0].QueryApproval
	row.State, row.DecidedBy, row.DecidedAt = store.QueryApproved, e.admin.UserID, t0
	require.NoError(t, e.st.Connectors().SetApproval(ctx, &row))
	got, err := e.st.Connectors().GetApproval(ctx, b.ID, row.SourceID, row.SQLHash)
	require.NoError(t, err)
	require.Equal(t, store.QueryPending, got.State, "the other drop has other viewers")
}

func TestPublishAllowed(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "dash", store.VisibilityRestricted)
	e.deployFile(t, e.owner, d, "queries:\n  q:\n    source: secret\n    sql: SELECT day FROM marketing.daily_signups\n")
	deps, err := e.st.Deploys().ListByDrop(ctx, d.ID)
	require.NoError(t, err)
	var withQuery string
	for _, dep := range deps {
		if qs, _ := e.st.Connectors().DeployQueries(ctx, dep.ID); len(qs) > 0 {
			withQuery = dep.ID
		}
	}
	require.NoError(t, e.c.PublishAllowed(ctx, d, withQuery))
	public := *d
	public.Visibility = store.VisibilityPublic
	err = e.c.PublishAllowed(ctx, &public, withQuery)
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "secret")
}

// The review's exploit, end to end: an escape string must not hide a call that reads outside the
// scope, nor a second statement.
func TestAnEscapeStringHidesNothing(t *testing.T) {
	e := newCheckEnv(t)
	for _, sql := range []string{
		`SELECT E'\'', query_to_xml('SELECT email FROM sales.region_owners', true, false, '')`,
		`SELECT E'\''; DELETE FROM marketing.daily_signups`,
	} {
		file := "queries:\n  q:\n    source: sales\n    sql: |\n      " + sql + "\n"
		_, err := e.c.Check(context.Background(), e.owner, "", store.VisibilityPublic, []byte(file))
		var ce *connector.CheckError
		require.ErrorAs(t, err, &ce, sql)
	}
}

func warehouseQuery(sql string) string {
	return "queries:\n  q:\n    source: warehouse\n    sql: \"" + sql + "\"\n"
}

// A grant of the marketing schema reads a sales table through the marketing view over it, and is
// refused the table itself, at deploy and in run_query (Review Focus 2).
func TestAViewsTablesAreReadOnlyThroughIt(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	qs, err := e.c.Check(ctx, e.marketer, "", store.VisibilityPublic, []byte(warehouseQuery("SELECT * FROM marketing.region_totals")))
	require.NoError(t, err)
	require.Equal(t, []store.GrantRef{{Kind: "crew", Value: "marketing"}}, whoOnly(qs[0].Query.BoundTo))
	require.Contains(t, string(qs[0].Query.Relations), "revenue_by_region", "the planner reports the table behind the view")
	require.Contains(t, string(qs[0].Query.Named), "region_totals")

	_, err = e.c.Check(ctx, e.marketer, "", store.VisibilityPublic, []byte(warehouseQuery("SELECT * FROM sales.revenue_by_region")))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "sales.revenue_by_region")
	require.Contains(t, ce.Error(), "only through a view")

	who := connector.WhoOf(e.marketer, []string{"marketing"})
	_, err = e.c.CheckAdHoc(ctx, e.warehouse, who, "SELECT * FROM sales.revenue_by_region")
	require.ErrorAs(t, err, &ce)
	_, err = e.c.CheckAdHoc(ctx, e.warehouse, who, "SELECT * FROM sales.region_owners")
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "your scope: marketing.*")
	_, err = e.c.CheckAdHoc(ctx, e.warehouse, who, "SELECT * FROM marketing.region_totals")
	require.NoError(t, err)

	// Unicode-escaped names spell the table without its name showing (review of G1-G2, C1).
	for _, sql := range []string{`SELECT * FROM sales.U&"revenue\005fby\005fregion"`, `SELECT * FROM U&"sales".U&"revenue\005fby\005fregion"`,
		`SELECT * FROM sales.u&"revenue\005fby\005fregion"`} {
		_, err = e.c.CheckAdHoc(ctx, e.warehouse, who, sql)
		require.ErrorAs(t, err, &ce, sql)
		require.Contains(t, ce.Error(), "Unicode", sql)
		_, err = e.c.Check(ctx, e.marketer, "", store.VisibilityPublic, []byte(warehouseQuery(strings.ReplaceAll(sql, `"`, `\"`))))
		require.ErrorAs(t, err, &ce, sql)
	}
}

// The grants-version read waits for a grant change in flight: a deploy recording while the grants
// change does not record under the old ones (review of G1-G2, I3).
func TestTheGrantsVersionWaitsForAChangeInFlight(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "race2", store.VisibilityPublic)
	qs, err := e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte(warehouseQuery("SELECT * FROM marketing.daily_signups")))
	require.NoError(t, err)
	changing, commit := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.st.Tx(ctx, func(tx store.Store) error {
			if _, err := tx.Connectors().SetGrants(ctx, e.warehouse.ID, []store.SourceGrant{{Kind: "crew", Value: "sales", All: true}}, e.warehouse.GrantsVersion); err != nil {
				return err
			}
			close(changing)
			<-commit
			return nil
		})
	}()
	<-changing
	dep := e.deploy(t, d)
	recorded := make(chan error, 1)
	go func() {
		recorded <- e.st.Tx(ctx, func(tx store.Store) error {
			_, err := e.c.Record(ctx, tx, d.ID, dep.ID, e.owner.UserID, qs, t0)
			return err
		})
	}()
	time.Sleep(200 * time.Millisecond)
	close(commit)
	require.NoError(t, <-done)
	err = <-recorded
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce, "the record waited for the change and then saw it")
}

// A drop's unchanged sales query, redeployed by a marketing member, is refused from its recorded
// relations without planning, and a sales member's redeploy records them again (Review Focus 2 of
// the plan's first draft, kept).
func TestAnUnchangedQueryIsBoundByTheNewDeployer(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "board", store.VisibilityPublic)
	file := warehouseQuery("SELECT region, email FROM sales.region_owners")
	e.deployFile(t, e.owner, d, file)

	_, err := e.c.Check(ctx, e.marketer, d.ID, d.Visibility, []byte(file))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "query q reads sales.region_owners, which none of your grants on source warehouse covers; your scope: marketing.*")

	qs, err := e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte(file))
	require.NoError(t, err)
	require.Equal(t, []store.GrantRef{{Kind: "crew", Value: "sales"}}, whoOnly(qs[0].Query.BoundTo))
	require.Contains(t, string(qs[0].Query.Relations), "region_owners", "an unchanged query carries its recorded relations")
	require.Contains(t, string(qs[0].Query.Named), "region_owners")
}

// A deploy checked under one version of a source's grants records nothing once they move.
func TestADeployRacingAGrantChangeIsRefused(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "race", store.VisibilityPublic)
	qs, err := e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte(warehouseQuery("SELECT * FROM marketing.daily_signups")))
	require.NoError(t, err)
	_, err = e.st.Connectors().SetGrants(ctx, e.warehouse.ID, []store.SourceGrant{{Kind: "crew", Value: "sales", All: true}}, e.warehouse.GrantsVersion)
	require.NoError(t, err)
	dep := e.deploy(t, d)
	err = e.st.Tx(ctx, func(tx store.Store) error {
		_, err := e.c.Record(ctx, tx, d.ID, dep.ID, e.owner.UserID, qs, t0)
		return err
	})
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "source warehouse's grants changed while this deploy ran; deploy again")
	got, err := e.st.Connectors().DeployQueries(ctx, dep.ID)
	require.NoError(t, err)
	require.Empty(t, got, "nothing was recorded")
}

// A query's rules are its grant's (grants addendum 10): the marketing grant is held and for
// restricted and private drops only, the sales grant open and for any drop.
func TestRulesComeFromTheGrant(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	ok, err := e.st.Connectors().SetGrants(ctx, e.warehouse.ID, []store.SourceGrant{
		{Kind: "crew", Value: "sales", All: true, Policy: store.PolicyOpen, Visibility: store.GrantVisibilityAny},
		{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}, Policy: "held", Visibility: store.GrantVisibilityRestricted},
	}, e.warehouse.GrantsVersion)
	require.NoError(t, err)
	_ = ok
	file := warehouseQuery("SELECT * FROM marketing.daily_signups")

	_, err = e.c.Check(ctx, e.marketer, "", store.VisibilityPublic, []byte(file))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce, "the marketing grant is for restricted and private drops")
	require.Contains(t, ce.Error(), "crew:marketing")
	require.Contains(t, ce.Error(), "restricted or private")

	d, _ := e.drop(t, "mkt", store.VisibilityRestricted)
	states := e.deployFile(t, e.marketer, d, file)
	require.Equal(t, store.QueryPending, states[0].State, "the marketing grant is held")

	pub, _ := e.drop(t, "sales-pub", store.VisibilityPublic)
	states = e.deployFile(t, e.owner, pub, file)
	require.Equal(t, store.QueryApproved, states[0].State, "the sales grant is open, for any drop")

	// Publishing the marketing version to a public drop is refused.
	public := *d
	public.Visibility = store.VisibilityPublic
	deps, err := e.st.Deploys().ListByDrop(ctx, d.ID)
	require.NoError(t, err)
	var withQuery string
	for _, dep := range deps {
		if qs, _ := e.st.Connectors().DeployQueries(ctx, dep.ID); len(qs) > 0 {
			withQuery = dep.ID
		}
	}
	err = e.c.PublishAllowed(ctx, &public, withQuery)
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Error(), "warehouse")
}

// A redeploy binds an unchanged query again: waiting under a held grant, it is approved once it
// runs under open grants only; approved, it stays approved under a held one, since the drop
// serves the same SQL on the same data (Revision 2 review, ruling).
func TestARedeployUnderOpenGrantsApprovesWhatWaited(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	_, err := e.st.Connectors().SetGrants(ctx, e.warehouse.ID, []store.SourceGrant{
		{Kind: "crew", Value: "sales", All: true, Policy: store.PolicyOpen},
		{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}, Policy: "held"},
	}, e.warehouse.GrantsVersion)
	require.NoError(t, err)
	file := warehouseQuery("SELECT * FROM marketing.daily_signups")
	d, _ := e.drop(t, "mkt", store.VisibilityRestricted)
	require.Equal(t, store.QueryPending, e.deployFile(t, e.marketer, d, file)[0].State)
	require.Equal(t, store.QueryApproved, e.deployFile(t, e.owner, d, file)[0].State, "bound again under the open sales grant")
	require.Equal(t, store.QueryApproved, e.deployFile(t, e.marketer, d, file)[0].State, "an approval stands for the same SQL in the same drop")
}

// whoOnly is a binding without its grant ids, for comparing with who a test expects.
func whoOnly(refs []store.GrantRef) []store.GrantRef {
	out := make([]store.GrantRef, len(refs))
	for i, r := range refs {
		r.ID = ""
		out[i] = r
	}
	return out
}

// TestCarryKeepsTheQueriesAndTheirApprovals: a version built on another with the same queries file
// takes that version's rows as they are and answers the approvals the drop already has, checking
// nothing (design 2026-11-11 section 6.4).
func TestCarryKeepsTheQueriesAndTheirApprovals(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	d, _ := e.drop(t, "carry", store.VisibilityPublic)
	first := e.deployFile(t, e.owner, d, signups)
	require.Len(t, first, 1)
	var base string
	{
		deps, err := e.st.Deploys().ListByDrop(ctx, d.ID)
		require.NoError(t, err)
		base = deps[0].ID
	}
	rows, err := e.st.Connectors().DeployQueries(ctx, base)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	next := e.deploy(t, d)
	var states []connector.QueryState
	require.NoError(t, e.st.Tx(ctx, func(tx store.Store) error {
		var err error
		states, err = e.c.Carry(ctx, tx, d.ID, next.ID, rows, t0)
		return err
	}))
	require.Equal(t, first, states, "the same states, from the same approvals")
	got, err := e.st.Connectors().DeployQueries(ctx, next.ID)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, next.ID, got[0].DeployID)
	require.Equal(t, rows[0].SQLHash, got[0].SQLHash)
	require.Equal(t, rows[0].BoundTo, got[0].BoundTo, "still bound to the grants it was deployed under")
}

// One file may hold a statement on a database and a call on an MCP source: each is checked by its
// own source's kind, and a statement given a tool, or a call given sql, is refused.
func TestMixedFileSQLAndCall(t *testing.T) {
	e := newCheckEnv(t)
	ctx := context.Background()
	mcp := &store.ConnectorSource{ID: ulid.Make().String(), Name: "company-mcp", Kind: "mcp", Driver: mcpkind.Driver,
		Config:       json.RawMessage(`{"url":"https://mcp.example.internal/mcp","auth":"token","tools":["whoami"],"access":"own-check"}`),
		CacheDefault: 15 * time.Minute, CacheMin: time.Minute, Timeout: 30 * time.Second, MaxRows: 1, MaxBytes: 1 << 20, MaxConcurrent: 2,
		CreatedBy: e.admin.UserID, CreatedAt: t0, UpdatedAt: t0}
	require.NoError(t, e.st.Connectors().CreateSource(ctx, mcp))
	d, _ := e.drop(t, "mixed", store.VisibilityRestricted)
	file := `queries:
  signups:
    source: sales
    sql: SELECT day FROM marketing.daily_signups
  me:
    source: company-mcp
    tool: whoami
`
	qs, err := e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte(file))
	require.NoError(t, err)
	require.Len(t, qs, 2)
	require.Equal(t, "whoami", qs[0].Query.Tool)
	require.Equal(t, "", qs[0].Query.SQL)
	require.Empty(t, qs[0].Query.BoundTo, "a source whose access mode this build lacks shares nobody's access")
	require.NotEmpty(t, qs[1].Query.SQL)
	require.Equal(t, "", qs[1].Query.Tool)
	require.NotEmpty(t, qs[1].Query.BoundTo)

	_, err = e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte("queries:\n  q: { source: sales, tool: whoami }\n"))
	require.ErrorContains(t, err, "tool")
	_, err = e.c.Check(ctx, e.owner, d.ID, d.Visibility, []byte("queries:\n  q: { source: company-mcp, sql: SELECT 1 }\n"))
	require.ErrorContains(t, err, "sql")
}

// A listing travels with the checked query, so the version that stores it stores the listing too.
func TestCheckerKeepsTheListing(t *testing.T) {
	e := newCheckEnv(t)
	qs, err := e.c.Check(context.Background(), e.owner, "", store.VisibilityPublic,
		[]byte(signups+"    listed: true\n    description: Signups per day and channel.\n    note: Email channels only.\n"))
	require.NoError(t, err)
	require.Len(t, qs, 1)
	require.True(t, qs[0].Query.Listed)
	require.Equal(t, "Signups per day and channel.", qs[0].Query.Description)
	require.Equal(t, "Email channels only.", qs[0].Query.Note)

	plain, err := e.c.Check(context.Background(), e.owner, "", store.VisibilityPublic, []byte(signups))
	require.NoError(t, err)
	require.Equal(t, plain[0].Query.SQLHash, qs[0].Query.SQLHash, "and is no part of its hash")
}
