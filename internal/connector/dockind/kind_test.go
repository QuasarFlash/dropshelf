package dockind_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/store"
)

type fixture struct {
	st      store.Store
	rt      *connector.Runtime
	checker *connector.Checker
	owner   *store.User
	drop    *store.Drop
	src     *store.ConnectorSource
	now     time.Time
	stats   *statsLog
}

// statsLog keeps the run counters the runtime writes.
type statsLog struct{ rows []store.QueryStat }

func (s *statsLog) AddStats(_ context.Context, rows []store.QueryStat) error {
	s.rows = append(s.rows, rows...)
	return nil
}

func (s *statsLog) DeleteStatsBefore(context.Context, time.Time) (int, error) { return 0, nil }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	f := &fixture{st: st, now: at, stats: &statsLog{}}
	require.NoError(t, dockind.Ensure(ctx, st, at))
	dockind.Setup(dockind.Options{Docs: st.Docs(), Users: st.Users()})
	t.Cleanup(func() { dockind.Setup(dockind.Options{}) })
	rt, err := connector.NewRuntime(connector.RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 1000, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		f.stats, func() time.Time { return f.now }, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	f.rt, f.checker = rt, &connector.Checker{Store: st, Runtime: rt}
	f.owner = &store.User{ID: ulid.Make().String(), Email: "owner@example.com", Name: "O", CreatedAt: at, LastLoginAt: at}
	require.NoError(t, st.Users().Create(ctx, f.owner))
	f.drop = f.newDrop(t, "lunch")
	f.src, err = st.Connectors().GetSourceByName(ctx, connector.DocsSource)
	require.NoError(t, err)
	return f
}

func (f *fixture) newDrop(t *testing.T, slug string) *store.Drop {
	t.Helper()
	d := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: slug, OwnerID: f.owner.ID, CreatedAt: at, UpdatedAt: at}
	require.NoError(t, f.st.Drops().Create(context.Background(), d))
	return d
}

// put writes one document of a collection of a drop.
func (f *fixture) put(t *testing.T, drop *store.Drop, collection, id, data string) {
	t.Helper()
	lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 5000, MaxBytesPerDrop: 8 << 20, MaxDocBytes: 4096}
	_, err := f.st.Docs().Create(context.Background(), &store.Doc{DropID: drop.ID, Collection: collection, ID: id, Data: json.RawMessage(data),
		CreatedBy: f.owner.ID, UpdatedBy: f.owner.ID, CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: f.owner.ID}, lim)
	require.NoError(t, err)
}

// check is the one query of a queries file, as a publish checks it.
func (f *fixture) check(t *testing.T, file string) store.DropQuery {
	t.Helper()
	out, err := f.checker.Check(context.Background(), auth.Principal{UserID: f.owner.ID}, f.drop.ID, store.VisibilityRestricted, []byte(file))
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, f.src.ID, out[0].Source.ID)
	return out[0].Query
}

type answer struct {
	Columns []connector.Column  `json:"columns"`
	Rows    [][]json.RawMessage `json:"rows"`
	Skipped *int64              `json:"skipped"`
}

func (a answer) text() []string {
	out := make([]string, len(a.Rows))
	for i, r := range a.Rows {
		for j, v := range r {
			if j > 0 {
				out[i] += " "
			}
			out[i] += string(v)
		}
	}
	return out
}

// run is one run of q for drop with these values, as the page's route or an ask makes it.
func (f *fixture) run(ctx context.Context, q store.DropQuery, drop *store.Drop, values url.Values) (answer, error) {
	k, err := connector.KindOf(f.src)
	if err != nil {
		return answer{}, err
	}
	args, err := k.Args(&q, f.src, values, connector.Viewer{}, f.now)
	if err != nil {
		return answer{}, err
	}
	got, err := f.rt.Run(ctx, connector.RunRequest{Source: f.src, Query: &q, DropID: drop.ID, Args: args, CacheFor: f.src.CacheDefault})
	if err != nil {
		return answer{}, err
	}
	var a answer
	return a, json.Unmarshal(got.Body, &a)
}

func (f *fixture) mustRun(t *testing.T, q store.DropQuery, values url.Values) answer {
	t.Helper()
	a, err := f.run(context.Background(), q, f.drop, values)
	require.NoError(t, err)
	return a
}

const totals = `queries:
  totals:
    collection: orders
    group_by: place
    count: true
    sum: amount
    order_by: count
    order: desc
`

func (f *fixture) seedOrders(t *testing.T) {
	t.Helper()
	for i, data := range []string{
		`{"place":"Taco Truck","amount":10}`, `{"place":"Taco Truck","amount":5.5}`, `{"place":"Taco Truck","amount":"n/a"}`,
		`{"place":"Pho","amount":7}`, `{"place":"Pho","amount":"two"}`,
		`{"place":"Salad Bar","amount":2}`,
	} {
		f.put(t, f.drop, "orders", fmt.Sprintf("o%d", i), data)
	}
}

func TestCheckStoresACollectionQuery(t *testing.T) {
	f := newFixture(t)
	q := f.check(t, totals)
	require.Equal(t, "totals", q.Name)
	require.Equal(t, f.src.ID, q.SourceID)
	require.Empty(t, q.SQL)
	require.Empty(t, q.Tool)
	require.NotEmpty(t, q.SQLHash)
	var def connector.DocsDef
	require.NoError(t, json.Unmarshal(q.Docs, &def))
	require.Equal(t, "orders", def.Collection)
	require.Equal(t, "place", def.GroupBy)
	require.JSONEq(t, `[{"name":"place","type":"json"},{"name":"count","type":"int"},{"name":"sum_amount","type":"number"}]`, string(q.Columns))
	require.JSONEq(t, `[]`, string(q.Params))
	require.Empty(t, q.ViewerParams)
	require.Nil(t, q.Cache)

	// Nobody approves it, and any drop may have one: it reads the drop's own documents.
	k, err := connector.KindOf(f.src)
	require.NoError(t, err)
	require.False(t, k.Holds(q, f.src))
	require.False(t, k.RestrictedOnly(q, f.src))
	require.False(t, k.SecretRequired())
	require.True(t, k.Owns("documents"))
	require.False(t, k.Owns("postgres"))
	require.ErrorContains(t, k.ValidateSource("documents", []byte(`{}`), nil), "built in")

	fields := f.check(t, "queries:\n  goals:\n    collection: goals\n    fields: [goal, id, updatedAt]\n")
	require.JSONEq(t, `[{"name":"goal","type":"json"},{"name":"id","type":"json"},{"name":"updatedAt","type":"timestamp"}]`, string(fields.Columns))
}

func TestCheckRefusesAStatementOnTheBuiltInSource(t *testing.T) {
	f := newFixture(t)
	_, err := f.checker.Check(context.Background(), auth.Principal{UserID: f.owner.ID}, f.drop.ID, store.VisibilityRestricted,
		[]byte("queries:\n  q:\n    source: documents\n    sql: SELECT 1\n"))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Msg, "collection")
}

func TestRunReturnsChosenFieldsInOrder(t *testing.T) {
	f := newFixture(t)
	f.put(t, f.drop, "goals", "g1", `{"a":1,"b":"x","rank":2}`)
	f.put(t, f.drop, "goals", "g2", `{"a":2,"rank":3}`)
	f.put(t, f.drop, "goals", "g3", `{"a":{"deep":true},"b":"z","rank":1}`)
	q := f.check(t, "queries:\n  goals:\n    collection: goals\n    order_by: rank\n    fields: [b, a, id]\n")
	a := f.mustRun(t, q, nil)
	require.Equal(t, []connector.Column{{Name: "b", Type: connector.TypeString}, {Name: "a", Type: connector.TypeJSON}, {Name: "id", Type: connector.TypeString}}, a.Columns,
		"a column is typed by the values it answers with: text where a value is missing, json where they differ")
	require.Equal(t, []string{`"z" {"deep":true} "g3"`, `"x" 1 "g1"`, `null 2 "g2"`}, a.text())
	require.Nil(t, a.Skipped)

	typed := f.check(t, "queries:\n  goals:\n    collection: goals\n    fields: [rank, done, createdAt, nowhere]\n")
	f.put(t, f.drop, "goals", "g4", `{"rank":4,"done":true}`)
	require.Equal(t, []connector.Column{{Name: "rank", Type: connector.TypeNumber}, {Name: "done", Type: connector.TypeBool},
		{Name: "createdAt", Type: connector.TypeTimestamp}, {Name: "nowhere", Type: connector.TypeJSON}}, f.mustRun(t, typed, nil).Columns)

	desc := f.check(t, "queries:\n  goals:\n    collection: goals\n    order_by: rank\n    order: desc\n    fields: [id]\n")
	require.Equal(t, []string{`"g4"`, `"g2"`, `"g1"`, `"g3"`}, f.mustRun(t, desc, nil).text())
}

// A fields read pages through the store, whose page is smaller than the source's most rows.
func TestRunReadsPastOnePageUpToTheSourcesRows(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 230; i++ {
		f.put(t, f.drop, "items", fmt.Sprintf("i%03d", i), fmt.Sprintf(`{"n":%d}`, i))
	}
	q := f.check(t, "queries:\n  items:\n    collection: items\n    order_by: n\n    fields: [n]\n")
	a := f.mustRun(t, q, nil)
	require.Len(t, a.Rows, 230)
	require.Equal(t, "229", string(a.Rows[229][0]))

}

func TestRunCountsPerGroup(t *testing.T) {
	f := newFixture(t)
	f.seedOrders(t)
	q := f.check(t, "queries:\n  per_place:\n    collection: orders\n    group_by: place\n    count: true\n")
	a := f.mustRun(t, q, nil)
	require.Equal(t, []connector.Column{{Name: "place", Type: connector.TypeString}, {Name: "count", Type: connector.TypeInt}}, a.Columns)
	require.Equal(t, []string{`"Pho" 2`, `"Salad Bar" 1`, `"Taco Truck" 3`}, a.text())
	require.Nil(t, a.Skipped, "nothing is summed, so nothing is skipped")

	// A collection nobody has written to yet answers, and counts nothing.
	none := f.check(t, "queries:\n  n:\n    collection: nothing_yet\n    count: true\n")
	require.Equal(t, []string{`0`}, f.mustRun(t, none, nil).text())
}

func TestRunCountsDistinctValues(t *testing.T) {
	f := newFixture(t)
	f.seedOrders(t)
	q := f.check(t, "queries:\n  q:\n    collection: orders\n    count: true\n    count_distinct: place\n")
	require.JSONEq(t, `[{"name":"count","type":"int"},{"name":"count_distinct_place","type":"int"}]`, string(q.Columns))
	a := f.mustRun(t, q, nil)
	require.Equal(t, []connector.Column{{Name: "count", Type: connector.TypeInt}, {Name: "count_distinct_place", Type: connector.TypeInt}}, a.Columns)
	require.Equal(t, []string{`6 3`}, a.text(), "six orders at three places")
	require.Nil(t, a.Skipped, "a distinct count skips nothing")

	// Per group, ordered by it: text and numbers in amount are each a value.
	per := f.check(t, "queries:\n  q:\n    collection: orders\n    group_by: place\n    count_distinct: amount\n    order_by: count_distinct_amount\n    order: desc\n")
	require.Equal(t, []string{`"Taco Truck" 3`, `"Pho" 2`, `"Salad Bar" 1`}, f.mustRun(t, per, nil).text())

	// Who wrote the documents is counted by member, never shown.
	who := f.check(t, "queries:\n  q:\n    collection: orders\n    count_distinct: createdBy\n")
	require.Equal(t, []string{`1`}, f.mustRun(t, who, nil).text())
}

func TestRunSumsAndReportsSkipped(t *testing.T) {
	f := newFixture(t)
	f.seedOrders(t)
	a := f.mustRun(t, f.check(t, totals), nil)
	require.Equal(t, []connector.Column{{Name: "place", Type: connector.TypeString}, {Name: "count", Type: connector.TypeInt}, {Name: "sum_amount", Type: connector.TypeNumber}}, a.Columns)
	require.Equal(t, []string{`"Taco Truck" 3 15.5`, `"Pho" 2 7`, `"Salad Bar" 1 2`}, a.text())
	require.NotNil(t, a.Skipped)
	require.EqualValues(t, 2, *a.Skipped)

	clean := f.check(t, "queries:\n  c:\n    collection: orders\n    where:\n      - [place, eq, Salad Bar]\n    sum: amount\n    max: amount\n")
	a = f.mustRun(t, clean, nil)
	require.Equal(t, []string{`2 2`}, a.text())
	require.Equal(t, []connector.Column{{Name: "sum_amount", Type: connector.TypeNumber}, {Name: "max_amount", Type: connector.TypeNumber}}, a.Columns)
	require.Nil(t, a.Skipped, "absent when nothing was skipped")
}

func TestRunFiltersByAParamOfItsType(t *testing.T) {
	f := newFixture(t)
	f.put(t, f.drop, "goals", "num", `{"year":2026,"code":7,"done":true,"big":1000}`)
	f.put(t, f.drop, "goals", "text", `{"year":"2026","code":"007","done":"true","big":"1e3"}`)
	one := func(field, typ, value string) []string {
		q := f.check(t, fmt.Sprintf("queries:\n  q:\n    collection: goals\n    where:\n      - [%s, eq, \"{{v}}\"]\n    fields: [id]\n    params:\n      v: { type: %s }\n", field, typ))
		return f.mustRun(t, q, url.Values{"v": {value}}).text()
	}
	require.Equal(t, []string{`"num"`}, one("year", "int", "2026"), "an int is the number, never the text")
	require.Equal(t, []string{`"text"`}, one("year", "string", "2026"))
	require.Equal(t, []string{`"text"`}, one("code", "string", "007"), "text that looks like a number stays text")
	require.Equal(t, []string{`"num"`}, one("code", "int", "7"))
	require.Equal(t, []string{`"num"`}, one("done", "bool", "true"))
	require.Equal(t, []string{`"text"`}, one("done", "string", "true"))
	require.Equal(t, []string{`"num"`}, one("big", "number", "1e3"))
	require.Equal(t, []string{`"text"`}, one("big", "string", "1e3"))

	// A value that is not of the parameter's type is the caller's mistake, and names the parameter.
	q := f.check(t, "queries:\n  q:\n    collection: goals\n    where:\n      - [year, eq, \"{{v}}\"]\n    fields: [id]\n    params:\n      v: { type: int }\n")
	_, err := f.run(context.Background(), q, f.drop, url.Values{"v": {"twenty"}})
	var pe *connector.ParamError
	require.ErrorAs(t, err, &pe)
	require.Equal(t, "v", pe.Name)
	_, err = f.run(context.Background(), q, f.drop, url.Values{"other": {"1"}})
	require.ErrorAs(t, err, &pe)

	// An enum is one of its values, as text.
	enum := f.check(t, "queries:\n  q:\n    collection: goals\n    where:\n      - [code, eq, \"{{v}}\"]\n    fields: [id]\n    params:\n      v: { type: enum, values: [\"007\", \"008\"] }\n")
	require.Equal(t, []string{`"text"`}, f.mustRun(t, enum, url.Values{"v": {"007"}}).text())
	_, err = f.run(context.Background(), enum, f.drop, url.Values{"v": {"7"}})
	require.ErrorAs(t, err, &pe)

	// A default fills a parameter left out, and a written value keeps its own type.
	def := f.check(t, "queries:\n  q:\n    collection: goals\n    where:\n      - [year, eq, \"{{v}}\"]\n      - [code, in, [7, 8]]\n    fields: [id]\n    params:\n      v: { type: int, default: 2026 }\n")
	require.Equal(t, []string{`"num"`}, f.mustRun(t, def, nil).text())

	// A date and a time compare as the text a page stores.
	f.put(t, f.drop, "days", "d1", `{"day":"2026-12-18","at":"2026-12-18T09:00:00Z"}`)
	day := f.check(t, "queries:\n  q:\n    collection: days\n    where:\n      - [day, eq, \"{{d}}\"]\n      - [at, lte, \"{{t}}\"]\n    fields: [id]\n    params:\n      d: { type: date }\n      t: { type: timestamp }\n")
	require.Equal(t, []string{`"d1"`}, f.mustRun(t, day, url.Values{"d": {"2026-12-18"}, "t": {"2026-12-18T10:00:00+01:00"}}).text())
	require.Empty(t, f.mustRun(t, day, url.Values{"d": {"2026-12-18"}, "t": {"2026-12-18T08:59:59Z"}}).text())
	// A reserved column takes a time too.
	made := f.check(t, "queries:\n  q:\n    collection: days\n    where:\n      - [createdAt, lte, \"{{t}}\"]\n    fields: [id]\n    params:\n      t: { type: timestamp }\n")
	require.Equal(t, []string{`"d1"`}, f.mustRun(t, made, url.Values{"t": {"2026-12-18T09:00:00Z"}}).text())
	require.Empty(t, f.mustRun(t, made, url.Values{"t": {"2026-12-18T08:00:00Z"}}).text())
}

func TestRunReadsOnlyItsOwnDrop(t *testing.T) {
	f := newFixture(t)
	other := f.newDrop(t, "other")
	f.put(t, f.drop, "orders", "mine", `{"place":"Pho","amount":7}`)
	f.put(t, other, "orders", "theirs", `{"place":"Pho","amount":100}`)
	f.put(t, other, "orders", "theirs2", `{"place":"Secret","amount":1}`)
	sum := f.check(t, totals)
	require.Equal(t, []string{`"Pho" 1 7`}, f.mustRun(t, sum, nil).text())
	list := f.check(t, "queries:\n  l:\n    collection: orders\n    fields: [id]\n")
	require.Equal(t, []string{`"mine"`}, f.mustRun(t, list, nil).text())
	a, err := f.run(context.Background(), list, other, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{`"theirs"`, `"theirs2"`}, a.text(), "the drop is the request's, never the query's word")
}

func TestRunPastTheTimeoutIsATimeout(t *testing.T) {
	f := newFixture(t)
	f.seedOrders(t)
	for _, file := range []string{totals, "queries:\n  l:\n    collection: orders\n    fields: [id]\n"} {
		q := f.check(t, file)
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		_, err := f.run(ctx, q, f.drop, nil)
		cancel()
		require.Error(t, err)
		require.True(t, errors.Is(err, connector.ErrTimeout), "%v", err)
	}
	// The source's own timeout ends a read that runs over it the same way.
	dockind.Setup(dockind.Options{Docs: stuckDocs{f.st.Docs()}})
	short := *f.src
	short.Timeout = 50 * time.Millisecond
	f.src = &short
	for _, file := range []string{totals, "queries:\n  l:\n    collection: orders\n    fields: [id]\n"} {
		_, err := f.run(context.Background(), f.check(t, file), f.drop, nil)
		require.True(t, errors.Is(err, connector.ErrTimeout), "%v", err)
	}
}

// stuckDocs is a store whose reads never answer: they end when their context does.
type stuckDocs struct{ store.DocRepo }

func (stuckDocs) List(ctx context.Context, _, _ string, _ store.DocQuery) (store.DocPage, error) {
	<-ctx.Done()
	return store.DocPage{}, ctx.Err()
}

func (stuckDocs) Aggregate(ctx context.Context, _, _ string, _ store.DocAggregate) ([]store.DocGroup, int64, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

// An instance whose document database is off has nothing for a query published earlier to read.
func TestRunWithoutTheDocumentDatabaseIsAnError(t *testing.T) {
	f := newFixture(t)
	q := f.check(t, totals)
	dockind.Setup(dockind.Options{})
	_, err := f.run(context.Background(), q, f.drop, nil)
	require.ErrorContains(t, err, "no document database")
}

// A read stops as soon as its answer is over the source's size, and reads no further page.
func TestRunStopsAtTheSourcesSize(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 450; i++ {
		f.put(t, f.drop, "items", fmt.Sprintf("i%03d", i), fmt.Sprintf(`{"n":%d,"text":"%0100d"}`, i, i))
	}
	counting := &countingDocs{DocRepo: f.st.Docs()}
	dockind.Setup(dockind.Options{Docs: counting})
	small := *f.src
	small.MaxBytes = 4096
	f.src = &small
	_, err := f.run(context.Background(), f.check(t, "queries:\n  items:\n    collection: items\n    fields: [n, text]\n"), f.drop, nil)
	require.ErrorIs(t, err, connector.ErrTooLarge)
	require.Equal(t, 1, counting.lists, "the first page was already too much")
}

type countingDocs struct {
	store.DocRepo
	lists int
}

func (c *countingDocs) List(ctx context.Context, dropID, collection string, q store.DocQuery) (store.DocPage, error) {
	c.lists++
	return c.DocRepo.List(ctx, dropID, collection, q)
}

func TestRunIsNotCached(t *testing.T) {
	f := newFixture(t)
	q := f.check(t, "queries:\n  n:\n    collection: orders\n    count: true\n")
	require.Equal(t, []string{`0`}, f.mustRun(t, q, nil).text())
	f.put(t, f.drop, "orders", "o1", `{"place":"Pho"}`)
	require.Equal(t, []string{`1`}, f.mustRun(t, q, nil).text())
}

func TestRunIsCounted(t *testing.T) {
	f := newFixture(t)
	q := f.check(t, "queries:\n  n:\n    collection: orders\n    count: true\n")
	f.mustRun(t, q, nil)
	f.mustRun(t, q, nil)
	f.rt.Flush(context.Background())
	var runs, hits int64
	for _, row := range f.stats.rows {
		require.Equal(t, q.SQLHash, row.SQLHash)
		require.Equal(t, f.drop.ID, row.DropID)
		runs, hits = runs+row.Runs, hits+row.CacheHits
	}
	require.EqualValues(t, 2, runs)
	require.Zero(t, hits)
}

func TestListingKeepsTheQuerysIdentity(t *testing.T) {
	f := newFixture(t)
	plain := f.check(t, totals)
	listed := f.check(t, totals+"    listed: true\n    description: How much each place was ordered from.\n    note: Amounts are in kroner.\n")
	require.True(t, listed.Listed)
	require.Equal(t, plain.SQLHash, listed.SQLHash)
	require.JSONEq(t, string(plain.Docs), string(listed.Docs))

	// What it reads is its identity.
	other := f.check(t, "queries:\n  totals:\n    collection: orders\n    group_by: place\n    count: true\n    sum: amount\n    order_by: count\n")
	require.NotEqual(t, plain.SQLHash, other.SQLHash)
	typed := "queries:\n  q:\n    collection: goals\n    where:\n      - [year, eq, \"{{v}}\"]\n    fields: [id]\n    params:\n      v: { type: %s }\n"
	require.NotEqual(t, f.check(t, fmt.Sprintf(typed, "int")).SQLHash, f.check(t, fmt.Sprintf(typed, "string")).SQLHash)
}

// A read that answers more rows than the source allows is refused, as a statement's is: an answer
// that stopped at the limit would look whole.
func TestRunRefusesMoreRowsThanTheSourceAllows(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 4; i++ {
		f.put(t, f.drop, "items", fmt.Sprintf("i%d", i), fmt.Sprintf(`{"n":%d}`, i))
	}
	fields := f.check(t, "queries:\n  items:\n    collection: items\n    order_by: n\n    fields: [n]\n")
	groups := f.check(t, "queries:\n  items:\n    collection: items\n    group_by: n\n    count: true\n")
	small := *f.src
	small.MaxRows = 4
	f.src = &small
	require.Len(t, f.mustRun(t, fields, nil).Rows, 4)
	require.Len(t, f.mustRun(t, groups, nil).Rows, 4)

	small.MaxRows = 3
	_, err := f.run(context.Background(), fields, f.drop, nil)
	require.ErrorIs(t, err, connector.ErrTooManyRows)
	_, err = f.run(context.Background(), groups, f.drop, nil)
	require.ErrorIs(t, err, connector.ErrTooManyRows)
}

// A grouped read stops while its groups are read, not after all of them are held.
func TestRunStopsAGroupedReadAtTheSourcesSize(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 40; i++ {
		f.put(t, f.drop, "items", fmt.Sprintf("i%02d", i), fmt.Sprintf(`{"k":"%0200d"}`, i))
	}
	spy := &aggSpy{DocRepo: f.st.Docs()}
	dockind.Setup(dockind.Options{Docs: spy})
	small := *f.src
	small.MaxBytes = 2048
	f.src = &small
	_, err := f.run(context.Background(), f.check(t, "queries:\n  items:\n    collection: items\n    group_by: k\n    count: true\n"), f.drop, nil)
	require.ErrorIs(t, err, connector.ErrTooLarge)
	require.Equal(t, int64(2048), spy.maxBytes, "the store is told where to stop")
	require.ErrorIs(t, spy.err, store.ErrAggregateTooLarge)
}

type aggSpy struct {
	store.DocRepo
	maxBytes int64
	err      error
}

func (s *aggSpy) Aggregate(ctx context.Context, dropID, collection string, q store.DocAggregate) ([]store.DocGroup, int64, error) {
	s.maxBytes = q.MaxBytes
	gs, skipped, err := s.DocRepo.Aggregate(ctx, dropID, collection, q)
	s.err = err
	return gs, skipped, err
}

// A server whose document database was switched off keeps the built-in source's row. A publish
// there is refused in words that say why, not accepted and then failed at every read.
func TestCheckRefusesWithoutTheDocumentDatabase(t *testing.T) {
	f := newFixture(t)
	dockind.Setup(dockind.Options{})
	_, err := f.checker.Check(context.Background(), auth.Principal{UserID: f.owner.ID}, f.drop.ID, store.VisibilityRestricted, []byte(totals))
	var ce *connector.CheckError
	require.ErrorAs(t, err, &ce)
	require.Contains(t, ce.Msg, "platform.db.enabled")
	require.False(t, dockind.Ready())
}

// A condition on a parameter is checked as far as a publish can know: one no value could meet is
// refused then, not at every ask.
func TestCheckRefusesAParameterConditionNoValueCanMeet(t *testing.T) {
	f := newFixture(t)
	file := func(field, op, typ string) []byte {
		return []byte(fmt.Sprintf("queries:\n  q:\n    collection: items\n    where:\n      - [%s, %s, \"{{v}}\"]\n    fields: [n]\n    params:\n      v: { type: %s }\n", field, op, typ))
	}
	for _, c := range []struct{ field, op, typ, says string }{
		{"id", "gt", "string", "id takes eq, ne or in only"},
		{"rev", "eq", "string", "rev takes an integer"},
		{"createdBy", "eq", "int", "createdBy takes a string"},
		{"createdAt", "gte", "bool", "RFC 3339"},
		// A date parameter is a day, and a document's time is compared as a time.
		{"updatedAt", "lt", "date", "RFC 3339"},
	} {
		_, err := f.checker.Check(context.Background(), auth.Principal{UserID: f.owner.ID}, f.drop.ID, store.VisibilityRestricted, file(c.field, c.op, c.typ))
		var ce *connector.CheckError
		require.ErrorAs(t, err, &ce, "%+v", c)
		require.Contains(t, ce.Msg, c.says, "%+v", c)
		require.Contains(t, ce.Msg, "{{v}}", "%+v", c)
	}
	for _, c := range []struct{ field, op, typ string }{
		{"id", "eq", "string"}, {"rev", "gt", "int"}, {"createdAt", "gte", "timestamp"}, {"createdAt", "gte", "string"},
		{"day", "lt", "date"}, {"n", "gt", "number"}, {"n", "eq", "bool"}, {"place", "ne", "string"},
	} {
		_, err := f.checker.Check(context.Background(), auth.Principal{UserID: f.owner.ID}, f.drop.ID, store.VisibilityRestricted, file(c.field, c.op, c.typ))
		require.NoError(t, err, "%+v", c)
	}
}

// Who wrote a document is given as the member's name, never the id the store keeps.
func TestRunGivesTheWritersName(t *testing.T) {
	f := newFixture(t)
	f.put(t, f.drop, "items", "a", `{"n":1}`)
	q := f.check(t, "queries:\n  items:\n    collection: items\n    order_by: n\n    fields: [n, createdBy, updatedBy, id]\n")
	require.Equal(t, []string{`1 "O" "O" "a"`}, f.mustRun(t, q, nil).text())

	// A member who is gone has no name, and the id is not given in its place.
	dockind.Setup(dockind.Options{Docs: f.st.Docs(), Users: noUsers{}})
	require.Equal(t, []string{`1 null null "a"`}, f.mustRun(t, q, nil).text())
	dockind.Setup(dockind.Options{Docs: f.st.Docs()})
	require.Equal(t, []string{`1 null null "a"`}, f.mustRun(t, q, nil).text())

	// The condition still compares the id.
	mine := f.check(t, "queries:\n  items:\n    collection: items\n    where:\n      - [createdBy, eq, \""+f.owner.ID+"\"]\n    fields: [n]\n")
	require.Equal(t, []string{"1"}, f.mustRun(t, mine, nil).text())
}

type noUsers struct{}

func (noUsers) GetMany(context.Context, []string) (map[string]*store.User, error) { return nil, nil }
