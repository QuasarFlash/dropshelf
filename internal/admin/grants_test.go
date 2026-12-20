package admin

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

var (
	rSignups  = connector.Relation{Schema: "marketing", Name: "signups"}
	rRevenue  = connector.Relation{Schema: "sales", Name: "revenue"}
	rSalaries = connector.Relation{Schema: "hr", Name: "salaries"}
	bSales    = []store.GrantRef{{Kind: "crew", Value: "sales"}}
	bMkt      = []store.GrantRef{{Kind: "crew", Value: "marketing"}}
	bRole     = []store.GrantRef{{Kind: store.GrantRole}}
)

// teams is a source with a sales grant (marketing and sales.revenue) and a marketing grant.
func teams(t *testing.T, e *connEnv) *store.ConnectorSource {
	t.Helper()
	in := input("warehouse")
	in.Grants = []store.SourceGrant{
		{Kind: "crew", Value: "sales", Scope: []store.ScopeEntry{{Schema: "marketing"}, {Schema: "sales", Table: "revenue"}}},
		{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}},
	}
	src, err := e.svc.CreateSource(context.Background(), admin, in)
	require.NoError(t, err)
	return src
}

// withGrants is an update that changes only the grants, at the version src was read at.
func withGrants(src *store.ConnectorSource, g ...store.SourceGrant) SourceInput {
	in := input(src.Name)
	in.Secret, in.Grants, in.GrantsVersion = nil, g, src.GrantsVersion
	return in
}

func TestGrantInputIsChecked(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	scope := []store.ScopeEntry{{Schema: "marketing"}}
	many := make([]store.SourceGrant, 201)
	for i := range many {
		many[i] = store.SourceGrant{Kind: "crew", Value: strings.Repeat("g", i+1), All: true}
	}
	for name, g := range map[string][]store.SourceGrant{
		"unknown kind":        {{Kind: "team", Value: "x", All: true}},
		"not an address":      {{Kind: store.GrantEmail, Value: "kari", All: true}},
		"empty group":         {{Kind: "crew", Value: " ", All: true}},
		"everyone value":      {{Kind: store.GrantEveryone, Value: "x", All: true}},
		"duplicate":           {{Kind: "crew", Value: "x", All: true}, {Kind: "crew", Value: "x", Scope: scope}},
		"duplicate by case":   {{Kind: store.GrantEmail, Value: "a@example.com", All: true}, {Kind: store.GrantEmail, Value: "A@Example.com", All: true}},
		"all with entries":    {{Kind: "crew", Value: "x", All: true, Scope: scope}},
		"nothing chosen":      {{Kind: "crew", Value: "x"}},
		"entry no schema":     {{Kind: "crew", Value: "x", Scope: []store.ScopeEntry{{Table: "t"}}}},
		"two hundred and one": many,
	} {
		in := input("s" + strings.ReplaceAll(name, " ", ""))
		in.Grants = g
		_, err := e.svc.CreateSource(ctx, admin, in)
		var ie *InputError
		require.ErrorAs(t, err, &ie, name)
	}
}

func TestGrantsAreStoredAndAudited(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	require.Len(t, src.Grants, 2)
	e.sent = nil
	before := src.UpdatedAt

	got, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, store.SourceGrant{Kind: store.GrantEmail, Value: "Kari@Example.com", All: true}))
	require.NoError(t, err)
	require.NotNil(t, impact, "grants changed")
	require.Equal(t, []store.SourceGrant{{Kind: store.GrantEmail, Value: "kari@example.com", All: true, Policy: store.PolicyOpen, Visibility: store.GrantVisibilityAny}}, noIDs(got.Grants))
	require.Equal(t, src.GrantsVersion+1, got.GrantsVersion)
	require.True(t, got.UpdatedAt.Equal(before), "a grant change leaves the source's connection alone")
	require.Empty(t, e.sent, "and sends no source-wide invalidation")

	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, store.SourceGrant{Kind: "crew", Value: "x", All: true}))
	require.ErrorIs(t, err, store.ErrConflict, "another admin saved since this one read")

	in := withGrants(got)
	in.Grants, in.MaxRows = nil, ptr(500)
	_, impact, err = e.svc.UpdateSource(ctx, admin, src.ID, in)
	require.NoError(t, err)
	require.Nil(t, impact, "grants not sent: kept, and nothing re-checked")

	var names []string
	for _, ev := range e.events(t) {
		names = append(names, ev["event"].(string))
		if d, ok := ev["details"].(map[string]any); ok && ev["event"] != "query.block" {
			require.Contains(t, d, "grants", "events carry a grant count")
		}
	}
	require.Equal(t, []string{"connector.source.create", "connector.source.update", "connector.source.update"}, names)
	require.NotContains(t, e.log.String(), "kari@example.com", "never a grant's value")
}

func ptr[T any](v T) *T { return &v }

func TestNarrowingAGrantBlocksItsQueries(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	salesDrop, hs := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	mktDrop, hm := e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryApproved, bMkt, rSignups)
	roleDrop, hr := e.deployBound(t, src, "hr-board", "SELECT r", store.QueryApproved, bRole, rSalaries)
	e.sent = nil

	src, err := e.db.Connectors().GetSource(ctx, src.ID)
	require.NoError(t, err)
	narrowed := withGrants(src,
		store.SourceGrant{Kind: "crew", Value: "sales", Scope: []store.ScopeEntry{{Schema: "marketing"}}},
		store.SourceGrant{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}})
	dry, err := e.svc.GrantsImpact(ctx, src.ID, narrowed.Grants)
	require.NoError(t, err)
	require.Equal(t, Impact{Blocked: 1, Drops: 1}, dry)
	require.Equal(t, store.QueryApproved, e.state(t, salesDrop.ID, src.ID, hs).State, "a dry run writes nothing")

	got, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, narrowed)
	require.NoError(t, err)
	require.Equal(t, &Impact{Blocked: 1, Drops: 1}, impact, "the dry run said what the save did")
	blocked := e.state(t, salesDrop.ID, src.ID, hs)
	require.Equal(t, store.QueryBlocked, blocked.State)
	require.Equal(t, store.QueryApproved, blocked.PriorState)
	require.Contains(t, blocked.Reason, "crew:sales")
	require.Contains(t, blocked.Reason, "sales.revenue")
	require.Equal(t, store.QueryApproved, e.state(t, mktDrop.ID, src.ID, hm).State, "bound to another grant")
	require.Equal(t, store.QueryApproved, e.state(t, roleDrop.ID, src.ID, hr).State, "the role always covers")
	require.Contains(t, e.sent, connector.Invalidation{SourceID: src.ID, SQLHash: hs})
	page, err := e.db.Notifications().List(ctx, "ALICE", store.ListOptions{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1, "the drop's owner is told once")
	require.Equal(t, store.NotifyQueryBlocked, page.Items[0].Kind)
	require.Equal(t, salesDrop.ID, page.Items[0].DropID)

	_, impact, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got,
		store.SourceGrant{Kind: "crew", Value: "sales", All: true},
		store.SourceGrant{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}}))
	require.NoError(t, err)
	require.Equal(t, &Impact{Restored: 1, Drops: 1}, impact)
	require.Equal(t, store.QueryApproved, e.state(t, salesDrop.ID, src.ID, hs).State, "widening gives back what the grant took")
}

func TestArchiveRechecksRevokedGrantBeforeRestore(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryApproved, bMkt, rSignups)
	now := time.Now()
	change := func(at *time.Time) {
		require.NoError(t, e.db.Tx(ctx, func(tx store.Store) error {
			return tx.Drops().SetArchive(ctx, d.ID, at, nil, nil, 0, now)
		}))
	}
	change(&now)
	_, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, src.Grants[0]))
	require.NoError(t, err)
	// No background callback has run since the restore.
	change(nil)
	require.Equal(t, store.QueryBlocked, e.state(t, d.ID, src.ID, h).State)
}

func TestRemovingAGrantBlocksWhatRunsUnderIt(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryPending, bMkt, rSignups)
	denied, hd := e.deployBound(t, src, "denied-board", "SELECT d", store.QueryDenied, bMkt, rSignups)
	_, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, src.Grants[0]))
	require.NoError(t, err)
	require.Equal(t, 1, impact.Blocked)
	got := e.state(t, d.ID, src.ID, h)
	require.Equal(t, store.QueryBlocked, got.State)
	require.Equal(t, store.QueryPending, got.PriorState)
	require.Equal(t, "runs under crew:marketing, which was removed", got.Reason)
	require.Equal(t, store.QueryDenied, e.state(t, denied.ID, src.ID, hd).State, "an admin's denial never moves")
}

// A block's reason names what the grant no longer covers, not everything the query reads.
func TestABlockNamesOnlyWhatIsNoLongerCovered(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT both", store.QueryApproved, bSales, rSignups, rRevenue)
	_, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src,
		store.SourceGrant{Kind: "crew", Value: "sales", Scope: []store.ScopeEntry{{Schema: "marketing"}}}, src.Grants[1]))
	require.NoError(t, err)
	require.Equal(t, "runs under crew:sales, which no longer covers sales.revenue", e.state(t, d.ID, src.ID, h).Reason)
}

// An approval made between the re-check's read and its write is blocked too (the 9-10 review).
func TestARecheckBlocksAQueryDecidedMidCheck(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryPending, bSales, rRevenue)
	e.svc.testBeforeWrite = func() {
		ok, err := e.db.Connectors().SetApprovalIf(ctx, &store.QueryApproval{DropID: d.ID, SourceID: src.ID, SQLHash: h, State: store.QueryApproved, DecidedBy: "ADMIN", DecidedAt: T}, store.QueryPending)
		require.NoError(t, err)
		require.True(t, ok)
	}
	_, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, src.Grants[1]))
	require.NoError(t, err)
	require.Equal(t, 1, impact.Blocked)
	got := e.state(t, d.ID, src.ID, h)
	require.Equal(t, store.QueryBlocked, got.State, "approved mid-check, still not covered")
	require.Equal(t, store.QueryApproved, got.PriorState)
}

// Narrowing and widening saves racing each other settle on what the last grants imply.
func TestOverlappingRechecksSettleOnTheLastGrants(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	wide := src.Grants[0]
	narrow := store.SourceGrant{Kind: "crew", Value: "sales", Scope: []store.ScopeEntry{{Schema: "marketing"}}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				cur, err := e.db.Connectors().GetSource(ctx, src.ID)
				if err != nil {
					return
				}
				g := narrow
				if i%2 == 1 {
					g = wide
				}
				if _, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(cur, g)); err == nil {
					return
				}
			}
		}(i)
	}
	wg.Wait()
	final, err := e.db.Connectors().GetSource(ctx, src.ID)
	require.NoError(t, err)
	want := store.QueryApproved
	if len(final.Grants[0].Scope) == 1 {
		want = store.QueryBlocked
	}
	require.Equal(t, want, e.state(t, d.ID, src.ID, h).State, "the state follows the grants that stand")
}

// Without a catalog a re-check decides what the grants admit directly and blocks the rest as not
// checked; with the warehouse back, Check again decides them.
func TestARecheckWithoutACatalogClosesOnDoubt(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	direct, hd := e.deployBound(t, src, "direct", "SELECT d", store.QueryApproved, bMkt, rSignups)
	doubt, hx := e.deployBound(t, src, "doubt", "SELECT x", store.QueryApproved, bSales, rSalaries)
	catalogFails.Store(true)
	t.Cleanup(func() { catalogFails.Store(false) })
	e.rt.ForgetCatalog(src.ID)

	impact, err := e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.Equal(t, 1, impact.Unchecked)
	require.Nil(t, impact.Stale, "no catalog was ever read")
	require.Equal(t, store.QueryApproved, e.state(t, direct.ID, src.ID, hd).State, "marketing.signups is admitted directly")
	got := e.state(t, doubt.ID, src.ID, hx)
	require.Equal(t, store.QueryBlocked, got.State, "closed, not open")
	require.Contains(t, got.Reason, "could not be checked")

	catalogFails.Store(false)
	impact, err = e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.Equal(t, store.QueryBlocked, e.state(t, doubt.ID, src.ID, hx).State, "hr.salaries is outside the sales grant, now known")
	require.Equal(t, 0, impact.Restored)

	// A catalog read once and failing since is used, and said to be old.
	catalogFails.Store(true)
	e.rt.ForgetCatalog(src.ID)
	impact, err = e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.NotNil(t, impact.Stale)
	require.Equal(t, 0, impact.Unchecked)
}

// A version that starts serving a blocked query under a grant that covers it lifts the block.
func TestANewServingVersionLiftsABlock(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "board", "SELECT s", store.QueryApproved, bMkt, rRevenue)
	_, err := e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.Equal(t, store.QueryBlocked, e.state(t, d.ID, src.ID, h).State, "marketing never covered sales.revenue")
	e.deployBound(t, src, "board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	e.svc.ServingChanged(d.ID)
	e.svc.WaitRechecks()
	require.Equal(t, store.QueryApproved, e.state(t, d.ID, src.ID, h).State, "redeployed under the sales grant")
}

// A server shutting down waits for a re-check in flight, up to its deadline.
func TestWaitRechecksForHonoursTheDeadline(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, _ := e.deployBound(t, src, "board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	release := make(chan struct{})
	e.svc.testBeforeWrite = func() { <-release }
	e.svc.ServingChanged(d.ID)
	short, cancel := context.WithTimeout(ctx, 50*1e6)
	defer cancel()
	require.False(t, e.svc.WaitRechecksFor(short), "the re-check is still running")
	close(release)
	require.True(t, e.svc.WaitRechecksFor(ctx))
}

func TestSourcesForCarriesTheCallersScope(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	teams(t, e)
	srcs, err := e.svc.SourcesFor(ctx, principalOf("alice@example.com", false), []string{"marketing"})
	require.NoError(t, err)
	require.Len(t, srcs, 1)
	require.Equal(t, connector.Scope{Entries: []store.ScopeEntry{{Schema: "marketing"}}}, srcs[0].Scope)
	srcs, err = e.svc.SourcesFor(ctx, principalOf("admin@example.com", true), nil)
	require.NoError(t, err)
	require.True(t, srcs[0].Scope.All)
}

// A save whose request goes away mid-re-check still finishes it: the re-check runs on its own
// context (review of G3-G4, 1).
func TestARecheckOutlivesItsRequest(t *testing.T) {
	e := newConnEnv(t)
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	ctx, cancel := context.WithCancel(context.Background())
	e.svc.testBeforeWrite = cancel
	_, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, src.Grants[1]))
	require.NoError(t, err)
	require.Equal(t, 1, impact.Blocked)
	require.Empty(t, impact.Err)
	require.Equal(t, store.QueryBlocked, e.state(t, d.ID, src.ID, h).State, "the client hanging up does not leave the query running")
}

// A query bound to a grant that is gone is blocked for that, not as unchecked, catalog or not
// (review of G3-G4).
func TestARemovedGrantIsDecidedWithoutACatalog(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryApproved, bMkt, rSalaries)
	catalogFails.Store(true)
	t.Cleanup(func() { catalogFails.Store(false) })
	e.rt.ForgetCatalog(src.ID)
	_, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, src.Grants[0]))
	require.NoError(t, err)
	require.Equal(t, 1, impact.Blocked)
	require.Equal(t, 0, impact.Unchecked)
	require.Contains(t, e.state(t, d.ID, src.ID, h).Reason, "crew:marketing")
}

// Queries blocked as not checked are checked again in the background (grants addendum 5).
func TestUncheckedQueriesAreRetried(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "doubt", "SELECT x", store.QueryApproved, bSales, rSalaries)
	e.svc.RetryDelay = 20 * time.Millisecond
	catalogFails.Store(true)
	t.Cleanup(func() { catalogFails.Store(false) })
	e.rt.ForgetCatalog(src.ID)
	impact, err := e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.Equal(t, 1, impact.Unchecked)
	require.Contains(t, e.state(t, d.ID, src.ID, h).Reason, "could not be checked")
	catalogFails.Store(false)
	require.Eventually(t, func() bool {
		return strings.Contains(e.state(t, d.ID, src.ID, h).Reason, "no longer covers")
	}, 5*time.Second, 20*time.Millisecond, "the retry decided it with the catalog")
}

// A block's event names the kind of grant, never a person's email (review of G3-G4).
func TestABlockEventNamesNoPerson(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	in := input("people")
	in.Grants = []store.SourceGrant{{Kind: store.GrantEmail, Value: "kari@example.com", Scope: []store.ScopeEntry{{Schema: "marketing"}}}}
	src, err := e.svc.CreateSource(ctx, admin, in)
	require.NoError(t, err)
	e.deployBound(t, src, "kari-board", "SELECT k", store.QueryApproved, []store.GrantRef{{Kind: store.GrantEmail, Value: "kari@example.com"}}, rRevenue)
	_, err = e.svc.Recheck(ctx, admin, src.ID)
	require.NoError(t, err)
	require.NotContains(t, e.log.String(), "kari@example.com")
}

// The list counts what each grant carries: a query run under two grants counts for both.
func TestSourceUsageCountsQueriesPerGrant(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	e.deployBound(t, src, "sales-board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryPending, bMkt, rSignups)
	e.deployBound(t, src, "both-board", "SELECT b", store.QueryApproved, append(append([]store.GrantRef{}, bSales...), bMkt...), rSignups)
	got, err := e.svc.SourceUsage(ctx, []store.ConnectorSource{*src})
	require.NoError(t, err)
	u := got[src.ID]
	require.Equal(t, store.SourceUsage{Drops: 3, Waiting: 1}, u.SourceUsage)
	id := func(v string) string {
		return src.Grants[slices.IndexFunc(src.Grants, func(g store.SourceGrant) bool { return g.Value == v })].ID
	}
	require.Equal(t, map[string]int{id("sales"): 2, id("marketing"): 2}, u.GrantQueries, "by grant id")
}

// A grant's note is the admin's own words: trimmed, bounded, stored with the grant.
func TestGrantNotes(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	g := src.Grants[0]
	g.Note = "  Sales runs the revenue board.  "
	got, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, g, src.Grants[1]))
	require.NoError(t, err)
	require.Equal(t, "Sales runs the revenue board.", got.Grants[slices.IndexFunc(got.Grants, func(x store.SourceGrant) bool { return x.Value == "sales" })].Note)

	g.Note = strings.Repeat("é", 501)
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, g, got.Grants[1]))
	var ie *InputError
	require.ErrorAs(t, err, &ie)
	require.Contains(t, ie.Msg, "500")
}

// A query's note is set apart from its decision, kept across them, and its event never carries it.
func TestQueryNotes(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryPending, bSales, rRevenue)
	require.NoError(t, e.svc.SetQueryNote(ctx, admin, d.ID, src.ID, h, "  Asked for by finance.  "))
	require.Equal(t, "Asked for by finance.", e.state(t, d.ID, src.ID, h).Note)
	require.NoError(t, e.svc.Approve(ctx, admin, d.ID, src.ID, h))
	require.Equal(t, "Asked for by finance.", e.state(t, d.ID, src.ID, h).Note, "a decision keeps the note")

	var ie *InputError
	require.ErrorAs(t, e.svc.SetQueryNote(ctx, admin, d.ID, src.ID, h, strings.Repeat("x", 501)), &ie)
	require.ErrorIs(t, e.svc.SetQueryNote(ctx, admin, d.ID, src.ID, "nope", "x"), store.ErrNotFound)

	var found bool
	for _, ev := range e.events(t) {
		if ev["event"] == "query.note" {
			found = true
		}
	}
	require.True(t, found)
	require.NotContains(t, e.log.String(), "finance", "the note stays out of the log")
}

// heldMarketing is a source whose one grant, crew:marketing on marketing, is held.
func heldMarketing(t *testing.T, e *connEnv) *store.ConnectorSource {
	t.Helper()
	in := input("warehouse")
	in.Grants = []store.SourceGrant{
		{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}, Policy: "held"},
	}
	src, err := e.svc.CreateSource(context.Background(), admin, in)
	require.NoError(t, err)
	return src
}

// A pending query blocked by a narrowing, then widened and opened in one save, ends approved: the
// block lifts into the open rule, not into the state it waited in (the Revision 2 review).
func TestABlockLiftedUnderAnOpenGrantIsApproved(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := heldMarketing(t, e)
	d, h := e.deployBound(t, src, "mkt", "SELECT m", store.QueryPending, bMkt, rSignups)
	_, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src,
		store.SourceGrant{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "sales"}}, Policy: "held"}))
	require.NoError(t, err)
	require.Equal(t, store.QueryBlocked, e.state(t, d.ID, src.ID, h).State)
	src, err = e.db.Connectors().GetSource(ctx, src.ID)
	require.NoError(t, err)
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src,
		store.SourceGrant{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}, Policy: store.PolicyOpen}))
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, e.state(t, d.ID, src.ID, h).State, "the grant is open and covers it again")
}

// A deploy still in flight has recorded a pending approval under a held grant; opening the grant
// before the flip approves it too (the Revision 2 review).
func TestOpeningAGrantApprovesAnInFlightDeploy(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := heldMarketing(t, e)
	d := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: "inflight", OwnerID: "ALICE", Visibility: store.VisibilityRestricted, CreatedAt: T, UpdatedAt: T}
	require.NoError(t, e.db.Drops().Create(ctx, d))
	lease := T.Add(time.Hour)
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: d.ID, Status: store.DeployPending, Source: "api", CreatedBy: "ALICE", CreatedAt: T, LeaseUntil: &lease}
	require.NoError(t, e.db.Deploys().Create(ctx, dep))
	p, _, err := connector.Prepare(connector.QueryDef{Name: "q", SQL: "SELECT inflight"}, connector.BindNumbered, nil)
	require.NoError(t, err)
	hash := connector.Hash(src.ID, p)
	rels, _ := json.Marshal(connector.Relations{rSignups})
	require.NoError(t, e.db.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{{Name: "q", SourceID: src.ID, SQL: "SELECT inflight", SQLHash: hash,
		Params: json.RawMessage(`[]`), Relations: rels, Named: rels, BoundTo: []store.GrantRef{store.RefOf(src.Grants[0])}}}))
	_, err = e.db.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: src.ID, SQLHash: hash, State: store.QueryPending, FirstName: "q", DecidedAt: T})
	require.NoError(t, err)

	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src,
		store.SourceGrant{Kind: "crew", Value: "marketing", Scope: []store.ScopeEntry{{Schema: "marketing"}}, Policy: store.PolicyOpen}))
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, e.state(t, d.ID, src.ID, hash).State, "its only grant is open now")
}

// A re-check that decided from grants another replica has since changed writes nothing: the newer
// change's own re-check decides (final review, Codex 3).
func TestARecheckFromOlderGrantsWritesNothing(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	d, h := e.deployBound(t, src, "sales-board", "SELECT s", store.QueryApproved, bSales, rRevenue)
	decidedFrom := *src
	_, err := e.db.Connectors().SetGrants(ctx, src.ID, []store.SourceGrant{src.Grants[1]}, src.GrantsVersion)
	require.NoError(t, err, "another replica changed the grants meanwhile")
	qs, err := e.db.Connectors().ServedQueries(ctx, src.ID)
	require.NoError(t, err)
	q := qs[slices.IndexFunc(qs, func(x store.ServedQuery) bool { return x.SQLHash == h })]

	wrote, err := e.svc.block(ctx, admin, &decidedFrom, q, "runs under crew:sales, which no longer covers sales.revenue", T)
	require.NoError(t, err)
	require.False(t, wrote)
	require.Equal(t, store.QueryApproved, e.state(t, d.ID, src.ID, h).State)

	require.NoError(t, e.db.Connectors().SetApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: src.ID, SQLHash: h, State: store.QueryBlocked, PriorState: store.QueryApproved, DecidedAt: T}))
	q.State = store.QueryBlocked
	wrote, err = e.svc.restore(ctx, admin, &decidedFrom, q, T)
	require.NoError(t, err)
	require.False(t, wrote, "a revocation is never undone from older grants")
	require.Equal(t, store.QueryBlocked, e.state(t, d.ID, src.ID, h).State)
}

// whoChanged is src's grants with the grant for from given to to instead: the same grant, by id.
func whoChanged(src *store.ConnectorSource, from store.GrantRef, to store.GrantRef, edit func(*store.SourceGrant)) SourceInput {
	gs := slices.Clone(src.Grants)
	for i := range gs {
		if gs[i].Kind == from.Kind && gs[i].Value == from.Value {
			gs[i].Kind, gs[i].Value = to.Kind, to.Value
			if edit != nil {
				edit(&gs[i])
			}
		}
	}
	return withGrants(src, gs...)
}

// Giving a grant to someone else keeps its id, so its queries stay bound to it and keep running:
// nothing is blocked that the grant still covers, and a dry run says so (grant ids, 2026-10-26).
func TestChangingWhoKeepsTheGrantsQueries(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	mkt := src.Grants[slices.IndexFunc(src.Grants, func(g store.SourceGrant) bool { return g.Value == "marketing" })]
	bound := []store.GrantRef{store.RefOf(mkt)}
	alone, ha := e.deployBound(t, src, "mkt-board", "SELECT m", store.QueryApproved, bound, rSignups)
	ola := store.GrantRef{Kind: store.GrantEmail, Value: "ola@example.com"}
	in := whoChanged(src, bMkt[0], ola, nil)

	dry, err := e.svc.GrantsImpact(ctx, src.ID, in.Grants)
	require.NoError(t, err)
	require.Equal(t, Impact{}, dry, "nothing is blocked: the query goes with the grant")
	got, impact, err := e.svc.UpdateSource(ctx, admin, src.ID, in)
	require.NoError(t, err)
	require.Equal(t, &Impact{}, impact)
	require.Equal(t, store.QueryApproved, e.state(t, alone.ID, src.ID, ha).State)
	moved := got.Grants[slices.IndexFunc(got.Grants, func(g store.SourceGrant) bool { return g.ID == mkt.ID })]
	require.Equal(t, "ola@example.com", moved.Value, "the same grant, for Ola")

	removed := withGrants(got, got.Grants[0])
	if got.Grants[0].ID == mkt.ID {
		removed = withGrants(got, got.Grants[1])
	}
	dry, err = e.svc.GrantsImpact(ctx, src.ID, removed.Grants)
	require.NoError(t, err)
	require.Equal(t, 1, dry.Blocked, "removing the grant still blocks what runs under it")
}

func TestAGrantIDIsTheSources(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	in := withGrants(src, src.Grants[0], store.SourceGrant{ID: "not-ours", Kind: store.GrantEveryone, All: true})
	_, _, err := e.svc.UpdateSource(ctx, admin, src.ID, in)
	var ie *InputError
	require.ErrorAs(t, err, &ie)
}

// Giving a grant to someone else is a grant change like any other: made open it approves what
// waited under it, made restricted-only it is refused while public drops run under it.
func TestChangingWhoFollowsTheGrantsRules(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := heldMarketing(t, e)
	d, h := e.deployBound(t, src, "mkt", "SELECT m", store.QueryPending, []store.GrantRef{store.RefOf(src.Grants[0])}, rSignups)
	ola := store.GrantRef{Kind: store.GrantEmail, Value: "ola@example.com"}
	_, _, err := e.svc.UpdateSource(ctx, admin, src.ID, whoChanged(src, bMkt[0], ola, func(g *store.SourceGrant) { g.Visibility = store.GrantVisibilityRestricted }))
	var pub *PublicDropsError
	require.ErrorAs(t, err, &pub, "the drop is public")
	require.Equal(t, store.QueryPending, e.state(t, d.ID, src.ID, h).State, "nothing changed")

	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, whoChanged(src, bMkt[0], ola, func(g *store.SourceGrant) { g.Policy = store.PolicyOpen }))
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, e.state(t, d.ID, src.ID, h).State, "the grant is open now")
}

// noIDs is grants without their ids, for comparing with grants a test writes without.
func noIDs(gs []store.SourceGrant) []store.SourceGrant {
	out := make([]store.SourceGrant, len(gs))
	for i, g := range gs {
		g.ID = ""
		out[i] = g
	}
	return out
}

// A grant whose kind or policy this server does not use, written by another version, is kept when
// the list is saved back unchanged beside a new grant; a new grant of that kind, or a change to the
// stored one, is refused.
func TestASaveKeepsAGrantThisServerCannotInterpret(t *testing.T) {
	e := newConnEnv(t)
	ctx := context.Background()
	src := teams(t, e)
	foreign := store.SourceGrant{Kind: "unknownkind", Value: "sales", All: true, Policy: "unknownpolicy", Visibility: store.GrantVisibilityAny}
	_, err := e.db.Connectors().SetGrants(ctx, src.ID, append(src.Grants, foreign), src.GrantsVersion)
	require.NoError(t, err)
	src, err = e.db.Connectors().GetSource(ctx, src.ID)
	require.NoError(t, err)

	added := store.SourceGrant{Kind: store.GrantEmail, Value: "kari@example.com", All: true}
	got, _, err := e.svc.UpdateSource(ctx, admin, src.ID, withGrants(src, append(src.Grants, added)...))
	require.NoError(t, err, "the stored grant goes back as it is")
	require.Len(t, got.Grants, len(src.Grants)+1)

	changed := append([]store.SourceGrant{}, got.Grants...)
	for i := range changed {
		if changed[i].Kind == "unknownkind" {
			changed[i].Value = "marketing"
		}
	}
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, changed...))
	require.Error(t, err, "a changed grant of a kind this server does not use is refused")
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, append(got.Grants, store.SourceGrant{Kind: "unknownkind", Value: "x", All: true})...))
	require.Error(t, err, "and so is a new one")

	// Its scope stays as stored, since a wider one would unblock its queries; only its note may change.
	edit := func(f func(g *store.SourceGrant)) []store.SourceGrant {
		out := append([]store.SourceGrant{}, got.Grants...)
		for i := range out {
			if out[i].Kind == "unknownkind" {
				f(&out[i])
			}
		}
		return out
	}
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, edit(func(g *store.SourceGrant) {
		g.All, g.Scope = false, []store.ScopeEntry{{Schema: "sales"}}
	})...))
	require.Error(t, err, "a narrower or wider scope is refused")
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, edit(func(g *store.SourceGrant) { g.Visibility = store.GrantVisibilityRestricted })...))
	require.Error(t, err, "so is a change of who may use it")
	_, _, err = e.svc.UpdateSource(ctx, admin, src.ID, withGrants(got, edit(func(g *store.SourceGrant) { g.Note = "Left from the trial." })...))
	require.NoError(t, err, "a note is the admin's own words and may change")
}
