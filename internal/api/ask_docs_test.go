package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// docsAPI is askAPI with the document database on and its built-in source made, as a server that
// has both starts.
func docsAPI(t *testing.T) *fixture {
	t.Helper()
	f := askAPI(t)
	f.withDBLimits(testDBLimits)
	require.NoError(t, dockind.Ensure(context.Background(), f.st, f.now))
	dockind.Setup(dockind.Options{Docs: f.st.Docs()})
	t.Cleanup(func() { dockind.Setup(dockind.Options{}) })
	return f
}

const voteTotals = `queries:
  totals:
    collection: votes
    group_by: place
    count: true
    order_by: count
    order: desc
    listed: true
    description: How many votes each lunch place has.
    note: One vote per person.
  ballots:
    collection: votes
    where:
      - [place, eq, "{{place}}"]
    order_by: createdAt
    fields: [id, place]
    params:
      place: { type: string }
    listed: true
    description: Every vote for one place.
`

// vote writes one vote of slug's drop.
func (f *fixture) vote(t *testing.T, slug, id, data string) {
	t.Helper()
	ctx := context.Background()
	d, err := f.st.Drops().GetBySlug(ctx, slug)
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 20000, MaxBytesPerDrop: 64 << 20, MaxDocBytes: 64 << 10}
	_, err = f.st.Docs().Create(ctx, &store.Doc{DropID: d.ID, Collection: "votes", ID: id, Data: json.RawMessage(data),
		CreatedBy: d.OwnerID, UpdatedBy: d.OwnerID, CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: d.OwnerID}, lim)
	require.NoError(t, err)
}

func (f *fixture) seedVotes(t *testing.T, slug string) {
	t.Helper()
	for i, place := range []string{"Taco Truck", "Pho", "Taco Truck", "Salad Bar", "Taco Truck", "Pho"} {
		f.vote(t, slug, fmt.Sprintf("v%d", i), fmt.Sprintf(`{"place":%q}`, place))
	}
}

func TestPublishTakesACollectionQuery(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)

	// Its owner sees it approved, with nobody having decided anything, and what it reads.
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/lunch/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	byName := map[string]map[string]any{}
	for _, q := range out["queries"].([]any) {
		byName[q.(map[string]any)["name"].(string)] = q.(map[string]any)
	}
	require.Len(t, byName, 2)
	totals := byName["totals"]
	require.Equal(t, "approved", totals["state"])
	require.Equal(t, "documents", totals["source"])
	require.Equal(t, []any{map[string]any{"name": "place", "type": "json"}, map[string]any{"name": "count", "type": "int"}}, totals["columns"])
	docs := totals["docs"].(map[string]any)
	require.Equal(t, "votes", docs["collection"])
	require.Equal(t, "place", docs["groupBy"])
	require.Equal(t, true, docs["count"])
	require.NotContains(t, totals, "tool")
	require.Equal(t, "approved", byName["ballots"]["state"])

	// So does an admin, on the list of every query.
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/admin/queries", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	rows := out["items"].([]any)
	require.Len(t, rows, 2)
	for _, row := range rows {
		row := row.(map[string]any)
		require.Equal(t, "approved", row["state"])
		require.Empty(t, row["sql"])
		require.Equal(t, "votes", row["docs"].(map[string]any)["collection"])
		require.Equal(t, "documents", row["source"].(map[string]any)["name"])
	}
}

// refusedPublish publishes file as alice's new drop slug, which the check must refuse, and returns
// what she is told: the answer itself, or the failed deploy's words when the check ran with it.
func (f *fixture) refusedPublish(t *testing.T, slug, file string) string {
	t.Helper()
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=" + slug, user: "alice",
		body: zipOf(t, map[string]string{"index.html": "hi", "_dropshelf/queries.yaml": file}), contentType: "application/zip"})
	f.svc.Wait()
	body := rr.Body.String()
	if rr.Code == http.StatusAccepted {
		rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/" + slug + "/deploys", user: "alice"})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		body = rr.Body.String()
	} else {
		require.GreaterOrEqual(t, rr.Code, 400, body)
	}
	if d, err := f.st.Drops().GetBySlug(context.Background(), slug); err == nil {
		require.Nil(t, d.CurrentDeployID, "nothing went live")
	}
	return body
}

// Review Focus: an instance where an admin's own source already has the name.
func TestPublishRefusesACollectionQueryWhenTheNameIsTaken(t *testing.T) {
	f := askAPI(t)
	f.withDBLimits(testDBLimits)
	ctx := context.Background()
	src, err := f.st.Connectors().GetSourceByName(ctx, "sales")
	require.NoError(t, err)
	src.Name = connector.DocsSource
	require.NoError(t, f.st.Connectors().UpdateSource(ctx, src))
	require.ErrorIs(t, dockind.Ensure(ctx, f.st, f.now), dockind.ErrNameTaken)

	body := f.refusedPublish(t, "lunch", voteTotals)
	require.Contains(t, body, "a source named documents", body)
	require.Contains(t, body, "rename", body)
	require.Contains(t, body, "restart", body)
}

// An instance with connectors on and the document database off has no built-in source.
func TestPublishRefusesACollectionQueryWithoutTheDocumentDatabase(t *testing.T) {
	f := askAPI(t)
	body := f.refusedPublish(t, "lunch", voteTotals)
	require.Contains(t, body, "built-in source", body)
	require.Contains(t, body, "platform.db.enabled", body)
	require.NotContains(t, body, "list_sources", body)
}

func TestFindListsACollectionQuery(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	code, ms, _ := f.find(t, "bob", "", "lunch")
	require.Equal(t, http.StatusOK, code)
	require.Len(t, ms, 2)
	by := map[string]map[string]any{}
	for _, m := range ms {
		by[m["query"].(string)] = m
	}
	totals := by["totals"]
	require.Equal(t, "documents", totals["kind"])
	require.Equal(t, "documents", totals["source"])
	require.Equal(t, "votes", totals["collection"], "the collection it reads, which the caller may read through the drop too")
	require.Equal(t, "ready", totals["availability"])
	require.NotContains(t, totals, "connectUrl")
	require.Equal(t, "How many votes each lunch place has.", totals["description"])
	require.Empty(t, totals["inputs"])
	require.Equal(t, []any{map[string]any{"name": "place", "type": "string"}}, by["ballots"]["inputs"])
	raw, err := json.Marshal(ms)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "One vote per person", "never the note")
	require.NotContains(t, string(raw), "group", "never how it reads the collection")

	code, ms, _ = f.find(t, "bob", "how many votes each lunch place has", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, found(ms), "lunch/totals")
}

func TestAskACollectionQuery(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	f.seedVotes(t, "lunch")
	code, out, body := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	res := out["result"].(map[string]any)
	require.Equal(t, []any{map[string]any{"name": "place", "type": "string"}, map[string]any{"name": "count", "type": "int"}}, res["columns"])
	require.Equal(t, []any{[]any{"Taco Truck", float64(3)}, []any{"Pho", float64(2)}, []any{"Salad Bar", float64(1)}}, res["rows"])
	require.NotContains(t, res, "skipped")
	require.Equal(t, true, out["complete"])
	require.NotContains(t, out, "leftOut")
	require.Equal(t, "How many votes each lunch place has.", out["description"])
	require.Equal(t, "One vote per person.", out["note"])
	require.Equal(t, "lunch", out["drop"].(map[string]any)["slug"])

	// The answer is today's: a vote written since is counted.
	f.vote(t, "lunch", "late", `{"place":"Salad Bar"}`)
	_, out, _ = f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, []any{"Salad Bar", float64(2)}, out["result"].(map[string]any)["rows"].([]any)[2])

	// A parameter is the caller's to pass, and a bad one is theirs to fix.
	code, out, body = f.ask(t, "bob", "lunch", "ballots", `{"params":{"place":"Pho"}}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, []any{[]any{"v1", "Pho"}, []any{"v5", "Pho"}}, out["result"].(map[string]any)["rows"])
	code, _, body = f.ask(t, "bob", "lunch", "ballots", `{}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "bad_parameter")

	// Someone who may not open the drop reads what anyone reads of a query that is not there.
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/lunch", user: "alice", body: `{"visibility":"private"}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	code, _, _ = f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusNotFound, code)
}

// A distinct count shows the members beside their votes, so an asker tells three votes from two
// members without reading a document. The store and the parser have their own tests: this one
// guards the whole way through the API, for an asker who wrote none of the documents.
func TestAskACollectionQueryCountsDistinctValues(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", "queries:\n  voters:\n    collection: votes\n    group_by: place\n    count: true\n    count_distinct: createdBy\n"+
		"    order_by: count_distinct_createdBy\n    order: desc\n    listed: true\n    description: How many votes and voters each lunch place has.\n")
	f.seedVotes(t, "lunch")
	ctx := context.Background()
	d, err := f.st.Drops().GetBySlug(ctx, "lunch")
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 20000, MaxBytesPerDrop: 64 << 20, MaxDocBytes: 64 << 10}
	_, err = f.st.Docs().Create(ctx, &store.Doc{DropID: d.ID, Collection: "votes", ID: "admins", Data: json.RawMessage(`{"place":"Pho"}`),
		CreatedBy: "ADMIN", UpdatedBy: "ADMIN", CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: "ADMIN"}, lim)
	require.NoError(t, err)

	code, out, body := f.ask(t, "bob", "lunch", "voters", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	res := out["result"].(map[string]any)
	require.Equal(t, []any{map[string]any{"name": "place", "type": "string"}, map[string]any{"name": "count", "type": "int"},
		map[string]any{"name": "count_distinct_createdBy", "type": "int"}}, res["columns"])
	require.Equal(t, []any{[]any{"Pho", float64(3), float64(2)}, []any{"Salad Bar", float64(1), float64(1)}, []any{"Taco Truck", float64(3), float64(1)}}, res["rows"])
	require.NotContains(t, res, "skipped")
	require.NotContains(t, body, "ADMIN", "a member is counted, never named by id")

	// What the query reads says so to its owner.
	rr, list := f.do(t, call{method: "GET", path: "/api/v1/drops/lunch/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	docs := list["queries"].([]any)[0].(map[string]any)["docs"].(map[string]any)
	require.Equal(t, []any{map[string]any{"fn": "count_distinct", "field": "createdBy"}}, docs["aggs"])
}

func TestAskACollectionQuerySaysWhatASumSkipped(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", "queries:\n  spent:\n    collection: votes\n    sum: amount\n    listed: true\n    description: What was spent.\n")
	f.vote(t, "lunch", "a", `{"amount":10}`)
	f.vote(t, "lunch", "b", `{"amount":"ten"}`)
	code, out, body := f.ask(t, "bob", "lunch", "spent", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	res := out["result"].(map[string]any)
	require.Equal(t, []any{[]any{float64(10)}}, res["rows"])
	require.EqualValues(t, 1, res["skipped"])
}

func TestAskACollectionQueryIsCutLikeAnyOther(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", "queries:\n  all:\n    collection: votes\n    order_by: n\n    fields: [n]\n    listed: true\n    description: Every vote.\n")
	f.seedDocs(t, "lunch", "votes", 250)
	code, out, body := f.ask(t, "bob", "lunch", "all", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	rows := out["result"].(map[string]any)["rows"].([]any)
	require.Len(t, rows, 200)
	require.Equal(t, []any{float64(0)}, rows[0])
	require.Equal(t, false, out["complete"])
	require.Equal(t, map[string]any{"rows": float64(50)}, out["leftOut"])
}

func TestAdminDeniesACollectionListing(t *testing.T) {
	f := docsAPI(t)
	d := f.publishQueries(t, "lunch", voteTotals)
	f.seedVotes(t, "lunch")
	rr, _ := f.do(t, call{method: "PUT", path: "/api/v1/admin/drops/lunch/queries/totals/listing-denial", user: "admin", body: `{"reason":"Not for agents."}`, contentType: "application/json"})
	require.Less(t, rr.Code, 300, rr.Body.String())
	code, _, _ := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusNotFound, code)
	_, ms, _ := f.find(t, "bob", "", "lunch")
	require.Equal(t, []string{"lunch/ballots"}, found(ms))
	// The page still reads it: the listing is what was denied, not the query.
	sq, err := connector.Served(context.Background(), f.st, connector.ServedInput{Drop: d, DeployID: *d.CurrentDeployID, Name: "totals", VisitorID: "BOB", SourceName: connector.DocsSource})
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, sq.State)
}

func TestAsksOfACollectionQueryAreCounted(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	code, _, body := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	st := f.asks7d(t, "lunch", "totals")
	require.EqualValues(t, 1, st.Asks)
	require.EqualValues(t, 1, st.Runs)
	require.Zero(t, st.CacheHits, "an answer is never kept")
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/lunch/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	seen := false
	for _, q := range out["queries"].([]any) {
		if q := q.(map[string]any); q["name"] == "totals" {
			seen = true
			require.EqualValues(t, 1, q["runs7d"].(map[string]any)["asks"])
		}
	}
	require.True(t, seen)
}

// A re-check of the built-in source, which an admin may ask for on any source, changes nothing.
func TestRecheckingTheBuiltInSourceLeavesItsQueries(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	src, err := f.st.Connectors().GetSourceByName(context.Background(), connector.DocsSource)
	require.NoError(t, err)
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors/" + src.ID + "/recheck", user: "admin", body: `{}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	code, _, body := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusOK, code, body)
}

func TestTheSchemaSaysWhatACollectionQueryReads(t *testing.T) {
	doc, err := OpenAPIJSON("https://drop.example.com")
	require.NoError(t, err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage
			}
		}
	}
	require.NoError(t, json.Unmarshal(doc, &spec))
	read := spec.Components.Schemas["CollectionRead"].Properties
	for _, name := range []string{"collection", "where", "orderBy", "desc", "fields", "groupBy", "count", "aggs"} {
		require.Contains(t, read, name)
	}
	require.Contains(t, string(read["aggs"]), "sum, min, max, avg or count_distinct.")
	for _, owner := range []string{"DropQuery", "QueryApproval"} {
		require.Contains(t, string(spec.Components.Schemas[owner].Properties["docs"]), "CollectionRead", owner)
	}
}

// A server whose document database is switched off after a drop listed a query: the query is no
// longer found, and a new publish is refused in words that say why. The source's row stays, so
// switching the database on again brings both back.
func TestACollectionQueryWithTheDocumentDatabaseSwitchedOff(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	f.seedVotes(t, "lunch")
	found := func() []map[string]any {
		code, ms, _ := f.find(t, "bob", "", "lunch")
		require.Equal(t, http.StatusOK, code)
		return ms
	}
	require.Len(t, found(), 2)

	dockind.Setup(dockind.Options{})
	require.Empty(t, found())
	code, _, body := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusBadGateway, code, body)
	require.Contains(t, body, "source_failed")
	refused := f.refusedPublish(t, "board", voteTotals)
	require.Contains(t, refused, "platform.db.enabled", refused)

	dockind.Setup(dockind.Options{Docs: f.st.Docs()})
	require.Len(t, found(), 2)
	code, _, body = f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusOK, code, body)
}

// More rows than the source allows is too large an answer, never 200 rows and a wrong count of
// the rest.
func TestAskACollectionQueryOverTheSourcesRowsIsTooLarge(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", voteTotals)
	for i := 0; i < 1001; i++ {
		f.vote(t, "lunch", fmt.Sprintf("w%04d", i), fmt.Sprintf(`{"place":"p%04d"}`, i))
	}
	code, _, body := f.ask(t, "bob", "lunch", "totals", `{}`)
	require.Equal(t, http.StatusUnprocessableEntity, code, body)
	require.Contains(t, body, "too_large")
}

// A condition's value is shown as the value it is: a list reads as a list, never as a string that
// looks as if it could match nothing.
func TestACollectionQuerysConditionsShowTheirValuesAsJSON(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", `queries:
  some:
    collection: votes
    where:
      - [lane, in, [0, 1, 2]]
      - [place, ne, "Pho"]
      - [open, eq, true]
      - [who, eq, "{{who}}"]
    fields: [id, place]
    params:
      who: { type: string }
`)
	want := []any{
		map[string]any{"field": "lane", "op": "in", "value": []any{float64(0), float64(1), float64(2)}},
		map[string]any{"field": "place", "op": "ne", "value": "Pho"},
		map[string]any{"field": "open", "op": "eq", "value": true},
		map[string]any{"field": "who", "op": "eq", "value": "{{who}}"},
	}
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/lunch/queries", user: "alice"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	docs := out["queries"].([]any)[0].(map[string]any)["docs"].(map[string]any)
	require.Equal(t, want, docs["where"])
	require.Equal(t, "votes", docs["collection"])
	require.Equal(t, []any{"id", "place"}, docs["fields"])

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/admin/queries", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, want, out["items"].([]any)[0].(map[string]any)["docs"].(map[string]any)["where"])
}
