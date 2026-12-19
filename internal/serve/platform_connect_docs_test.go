package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// docsFixture is a drop, lunch, on an instance with the document database and connectors on, whose
// live version has the queries of file, checked as a publish checks them and approved as a publish
// approves what nobody holds.
func docsFixture(t *testing.T, file string) *fixture {
	t.Helper()
	f := newFixture(t, nil, 5<<20).withPlatform(true)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	f.withConnectors(t, nil)
	ctx := context.Background()
	require.NoError(t, dockind.Ensure(ctx, f.st, f.now))
	dockind.Setup(dockind.Options{Docs: f.st.Docs()})
	t.Cleanup(func() { dockind.Setup(dockind.Options{}) })
	checker := &connector.Checker{Store: f.st, Runtime: f.plat.Connectors}
	checked, err := checker.Check(ctx, auth.Principal{UserID: "U"}, f.drop.ID, store.VisibilityRestricted, []byte(file))
	require.NoError(t, err)
	qs := make([]store.DropQuery, 0, len(checked))
	for _, c := range checked {
		qs = append(qs, c.Query)
		_, err := f.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: f.drop.ID, SourceID: c.Source.ID, SQLHash: c.Query.SQLHash,
			State: store.QueryApproved, FirstName: c.Query.Name, DecidedAt: f.now})
		require.NoError(t, err)
	}
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, f.live.ID, qs))
	for i, place := range []string{"Taco Truck", "Pho", "Taco Truck"} {
		_, err := f.st.Docs().Create(ctx, &store.Doc{DropID: f.drop.ID, Collection: "votes", ID: fmt.Sprintf("v%d", i), Data: json.RawMessage(fmt.Sprintf(`{"place":%q,"n":%d}`, place, i)),
			CreatedBy: "U", UpdatedBy: "U", CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: "U"}, f.plat.Cfg.Limits)
		require.NoError(t, err)
	}
	return f
}

const lunchQueries = `queries:
  totals:
    collection: votes
    group_by: place
    count: true
    order_by: count
    order: desc
    listed: true
    description: Votes per place.
  ballots:
    collection: votes
    order_by: n
    fields: [id, place]
`

func TestThePageReadsACollectionQuery(t *testing.T) {
	f := docsFixture(t, lunchQueries)
	rr := f.platform("GET", "lunch", "/_dropshelf/connect/documents/totals", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var a struct {
		Columns     []connector.Column `json:"columns"`
		Rows        [][]any            `json:"rows"`
		FetchedAt   string             `json:"fetchedAt"`
		CachedUntil string             `json:"cachedUntil"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &a), rr.Body.String())
	require.Equal(t, []connector.Column{{Name: "place", Type: connector.TypeString}, {Name: "count", Type: connector.TypeInt}}, a.Columns)
	require.Equal(t, [][]any{{"Taco Truck", float64(2)}, {"Pho", float64(1)}}, a.Rows)
	require.NotEmpty(t, a.FetchedAt)
	require.Equal(t, a.FetchedAt, a.CachedUntil, "an answer is never kept")

	// A vote written since is in the next answer.
	_, err := f.st.Docs().Create(context.Background(), &store.Doc{DropID: f.drop.ID, Collection: "votes", ID: "late", Data: json.RawMessage(`{"place":"Pho"}`),
		CreatedBy: "U", UpdatedBy: "U", CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: "U"}, f.plat.Cfg.Limits)
	require.NoError(t, err)
	rr = f.platform("GET", "lunch", "/_dropshelf/connect/documents/totals", "ALICE", "", nil)
	require.Contains(t, rr.Body.String(), `["Pho",2]`)

	// An admin who denies its listing stops agents asking it; the page reads on.
	require.NoError(t, f.st.Connectors().DenyListing(context.Background(), f.drop.ID, "totals", "ADMIN", "Not for agents.", f.now))
	rr = f.platform("GET", "lunch", "/_dropshelf/connect/documents/totals", "ALICE", "", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `["Pho",2]`)

	// The source in the address is the built-in one, and no other.
	rr = f.platform("GET", "lunch", "/_dropshelf/connect/sales/totals", "ALICE", "", nil)
	require.Equal(t, http.StatusNotFound, rr.Code)
}

// Review Focus: a query on the drop's documents answers a visitor what the document route answers
// them, and refuses where that refuses.
func TestAnAnonymousVisitorGetsWhatTheDocumentRouteGives(t *testing.T) {
	f := docsFixture(t, lunchQueries)
	ids := func(body []byte, rows bool) []string {
		out := []string{}
		if rows {
			var a struct{ Rows [][]any }
			require.NoError(t, json.Unmarshal(body, &a), string(body))
			for _, r := range a.Rows {
				out = append(out, r[0].(string)+"|"+r[1].(string))
			}
			return out
		}
		var page struct{ Items []map[string]any }
		require.NoError(t, json.Unmarshal(body, &page), string(body))
		for _, d := range page.Items {
			out = append(out, d["id"].(string)+"|"+d["place"].(string))
		}
		return out
	}
	// Both routes sit behind the same door: who the drop answers is settled before either is
	// reached, so they agree for everyone, on a restricted drop and on one that everyone may open.
	agree := func(label string) (answered int) {
		for _, who := range []string{"", "BOB", "ALICE"} {
			query := f.platform("GET", "lunch", "/_dropshelf/connect/documents/ballots", who, "", nil)
			route := f.platform("GET", "lunch", "/_dropshelf/db/votes?orderBy=n", who, "", nil)
			require.Equal(t, route.Code, query.Code, "%s, as %q: %s", label, who, query.Body.String())
			if route.Code == http.StatusOK {
				answered++
				require.Equal(t, ids(route.Body.Bytes(), false), ids(query.Body.Bytes(), true), who)
				require.Len(t, ids(query.Body.Bytes(), true), 3)
			}
		}
		return answered
	}
	restricted := agree("restricted")
	require.Positive(t, restricted)
	anon := f.platform("GET", "lunch", "/_dropshelf/connect/documents/ballots", "", "", nil)
	require.NotEqual(t, http.StatusOK, anon.Code, "a restricted drop answers nobody who is not signed in")

	require.NoError(t, f.st.Drops().SetVisibility(context.Background(), f.drop.ID, store.VisibilityPublic, f.now))
	f.drops.Invalidate("lunch")
	require.GreaterOrEqual(t, agree("public"), restricted)
}
