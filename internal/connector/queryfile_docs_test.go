package connector

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const goalsExample = `queries:
  goals:
    collection: goals
    where:
      - [year, eq, "{{year}}"]
      - [team, eq, "{{team}}"]
    order_by: track
    fields: [track, team, goal, target, latest, status]
    params:
      year: { type: int, default: 2026 }
      team: { type: string }
    listed: true
    description: Every goal for one year with its target, latest figure and status.
    note: Status is given. Do not recompute it from the figures.
`

const totalsExample = `queries:
  totals:
    collection: votes
    group_by: place
    count: true
    listed: true
    description: How many votes each lunch place has.
`

func TestParseCollectionQuery(t *testing.T) {
	qs, err := ParseQueryFile([]byte(goalsExample))
	require.NoError(t, err)
	require.Len(t, qs, 1)
	q := qs[0]
	require.Equal(t, DocsSource, q.Source)
	require.Empty(t, q.SQL)
	require.Empty(t, q.Tool)
	require.NotNil(t, q.Docs)
	require.Equal(t, "goals", q.Docs.Collection)
	require.Equal(t, []DocsCond{{Field: "year", Op: "eq", Value: "{{year}}"}, {Field: "team", Op: "eq", Value: "{{team}}"}}, q.Docs.Where)
	require.Equal(t, "track", q.Docs.OrderBy)
	require.False(t, q.Docs.Desc)
	require.Equal(t, []string{"track", "team", "goal", "target", "latest", "status"}, q.Docs.Fields)
	require.Len(t, q.Params, 2)
}

// A value written in the file keeps its type: a number is a number, text is text, and a list is
// for in.
func TestParseCollectionLiterals(t *testing.T) {
	_, err := ParseQueryFile([]byte(`queries:
  q:
    collection: goals
    where:
      - [year, gte, 2026]
      - [code, eq, "007"]
      - [done, eq, true]
      - [status, in, [Rød, Gul]]
      - [note, eq, "{{x}} and more"]
    order_by: updatedAt
    order: desc
    fields: [id, goal, createdBy]
`))
	require.Error(t, err, "a placeholder is a whole value")
	require.Contains(t, err.Error(), "whole value")

	qs, err := ParseQueryFile([]byte(`queries:
  q:
    collection: goals
    where:
      - [year, gte, 2026]
      - [code, eq, "007"]
      - [done, eq, true]
      - [status, in, [Rød, Gul]]
    order_by: updatedAt
    order: desc
    fields: [id, goal, createdBy]
`))
	require.NoError(t, err)
	d := qs[0].Docs
	require.Equal(t, []DocsCond{{"year", "gte", `2026`}, {"code", "eq", `"007"`}, {"done", "eq", `true`}, {"status", "in", `["Rød","Gul"]`}}, d.Where)
	require.Equal(t, "updatedAt", d.OrderBy)
	require.True(t, d.Desc)
}

func TestParseCollectionAggregates(t *testing.T) {
	qs, err := ParseQueryFile([]byte(totalsExample))
	require.NoError(t, err)
	require.Equal(t, "place", qs[0].Docs.GroupBy)
	require.True(t, qs[0].Docs.Count)
	require.Empty(t, qs[0].Docs.Aggs)

	qs, err = ParseQueryFile([]byte("queries:\n  q: { collection: orders, avg: amount, sum: amount, order_by: sum_amount, order: desc, group_by: place }\n"))
	require.NoError(t, err)
	require.Equal(t, []DocsAgg{{Fn: "sum", Field: "amount"}, {Fn: "avg", Field: "amount"}}, qs[0].Docs.Aggs, "in the order sum, min, max, avg")
	require.Equal(t, "sum_amount", qs[0].Docs.OrderBy)
	require.True(t, qs[0].Docs.Desc)
	require.False(t, qs[0].Docs.Count)

	// A distinct count is the last aggregate, has a column of its own, and is enough to answer.
	qs, err = ParseQueryFile([]byte("queries:\n  q: { collection: orders, group_by: place, count: true, count_distinct: customer, sum: amount, order_by: count_distinct_customer }\n"))
	require.NoError(t, err)
	require.Equal(t, []DocsAgg{{Fn: "sum", Field: "amount"}, {Fn: "count_distinct", Field: "customer"}}, qs[0].Docs.Aggs)
	require.Equal(t, "count_distinct_customer", qs[0].Docs.Aggs[1].Column())
	require.Equal(t, "count_distinct_customer", qs[0].Docs.OrderBy)
	for _, who := range []string{"createdBy", "updatedBy"} {
		qs, err = ParseQueryFile([]byte("queries:\n  q: { collection: votes, count_distinct: " + who + " }\n"))
		require.NoError(t, err, who)
		require.Equal(t, []DocsAgg{{Fn: "count_distinct", Field: who}}, qs[0].Docs.Aggs)
	}
	// The group's own field is allowed: every row answers 1.
	_, err = ParseQueryFile([]byte("queries:\n  q: { collection: orders, group_by: place, count_distinct: place }\n"))
	require.NoError(t, err)

	for _, by := range []string{"place", "count"} {
		qs, err = ParseQueryFile([]byte("queries:\n  q: { collection: orders, count: true, group_by: place, order_by: " + by + " }\n"))
		require.NoError(t, err, by)
		require.Equal(t, by, qs[0].Docs.OrderBy)
	}
}

func TestParseCollectionRefusals(t *testing.T) {
	many := make([]string, 21)
	for i := range many {
		many[i] = "f" + string(rune('a'+i))
	}
	for name, tc := range map[string]struct{ doc, want string }{
		"with a source":            {"{ collection: c, source: s, fields: [a] }", "names a collection and a source"},
		"with sql":                 {"{ collection: c, sql: SELECT 1 }", "a query is one statement, one tool call or one collection"},
		"with a tool":              {"{ collection: c, tool: t }", "a query is one statement, one tool call or one collection"},
		"with args":                {"{ collection: c, fields: [a], args: { a: 1 } }", "args"},
		"nothing to answer":        {"{ collection: c }", "needs fields, or count, sum, min, max, avg or count_distinct"},
		"group with fields":        {"{ collection: c, group_by: a, count: true, fields: [b] }", "fields"},
		"fields with a count":      {"{ collection: c, count: true, fields: [b] }", "fields"},
		"group alone":              {"{ collection: c, group_by: a }", "group_by needs count, sum, min, max, avg or count_distinct"},
		"sum of nothing":           {"{ collection: c, sum: }", "sum names no field"},
		"an unknown op":            {"{ collection: c, fields: [a], where: [[a, like, x]] }", "op must be one of eq, ne, gt, gte, lt, lte, in"},
		"a short condition":        {"{ collection: c, fields: [a], where: [[a, eq]] }", "is [field, op, value]"},
		"where not a list":         {"{ collection: c, fields: [a], where: { a: 1 } }", "is a list of [field, op, value]"},
		"an unknown param":         {"{ collection: c, fields: [a], where: [[a, eq, \"{{who}}\"]] }", "{{who}} is not a declared parameter"},
		"a param for in":           {"{ collection: c, fields: [a], where: [[a, in, \"{{p}}\"]], params: { p: { type: string } } }", "in takes a list"},
		"a param in a list":        {"{ collection: c, fields: [a], where: [[a, in, [x, \"{{p}}\"]]], params: { p: { type: string } } }", "a {{parameter}} cannot be an item of a list"},
		"a stray param in a list":  {"{ collection: c, fields: [a], where: [[a, in, [x, \"pre {{missing}}\"]]] }", "a {{parameter}} cannot be an item of a list"},
		"a group named count":      {"{ collection: c, group_by: count, count: true }", "has the name of another column"},
		"a group named a sum":      {"{ collection: c, group_by: sum_amount, sum: amount }", "has the name of another column"},
		"a list for eq":            {"{ collection: c, fields: [a], where: [[a, eq, [1, 2]]] }", "takes one value"},
		"a nested value":           {"{ collection: c, fields: [a], where: [[a, eq, { b: 1 }]] }", "takes one value"},
		"a nested field":           {"{ collection: c, fields: [a.b] }", "is not a top-level field"},
		"a nested where field":     {"{ collection: c, fields: [a], where: [[a.b, eq, 1]] }", "is not a top-level field"},
		"a sideways order":         {"{ collection: c, fields: [a], order: sideways }", "order must be asc or desc"},
		"order by an unknown":      {"{ collection: c, count: true, group_by: a, order_by: b }", "order_by b is not the group, count or one of the query's sums"},
		"too many fields":          {"{ collection: c, fields: [" + strings.Join(many, ", ") + "] }", "at most 20 fields"},
		"a field twice":            {"{ collection: c, fields: [a, a] }", "field a is given twice"},
		"too many conditions":      {"{ collection: c, fields: [a], where: [[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1],[a,eq,1]] }", "at most 8 where conditions"},
		"a cache":                  {"{ collection: c, fields: [a], cache: 5m }", "cache"},
		"an as":                    {"{ collection: c, fields: [a], as: everyone }", "as"},
		"a bad collection":         {"{ collection: Goals!, fields: [a] }", "collection"},
		"a sum of a column":        {"{ collection: c, sum: rev }", "sum reads a field of the document"},
		"a group by a column":      {"{ collection: c, group_by: createdBy, count: true }", "group_by reads a field of the document"},
		"distinct of nothing":      {"{ collection: c, count_distinct: }", "count_distinct names no field"},
		"distinct of a list":       {"{ collection: c, count_distinct: [a, b] }", "count_distinct names no field"},
		"distinct of the id":       {"{ collection: c, count_distinct: id }", "every document has its own id, so count answers the same"},
		"distinct of the rev":      {"{ collection: c, count_distinct: rev }", "every document has its own rev, so count answers the same"},
		"distinct of a time":       {"{ collection: c, count_distinct: createdAt }", "count_distinct reads a field of the document, createdBy or updatedBy, not createdAt"},
		"distinct of a change":     {"{ collection: c, count_distinct: updatedAt }", "count_distinct reads a field of the document, createdBy or updatedBy, not updatedAt"},
		"distinct of a nested":     {"{ collection: c, count_distinct: a.b }", "is not a top-level field of a document"},
		"distinct with fields":     {"{ collection: c, fields: [a], count_distinct: b }", "has fields beside a count or a sum"},
		"a group named a distinct": {"{ collection: c, group_by: count_distinct_who, count_distinct: who }", "has the name of another column of the answer"},
		"distinct without one":     {"{ source: s, sql: SELECT 1, count_distinct: a }", "count_distinct is for a collection query"},
		"keys without one":         {"{ source: s, sql: SELECT 1, group_by: a }", "group_by is for a collection query"},
		"where without one":        {"{ source: s, tool: t, where: [[a, eq, 1]] }", "where is for a collection query"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile([]byte("queries:\n  q: " + tc.doc + "\n"))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Contains(t, err.Error(), "query q")
		})
	}
}

func TestCollectionQueryIsListedLikeAnyOther(t *testing.T) {
	qs, err := ParseQueryFile([]byte(goalsExample))
	require.NoError(t, err)
	require.True(t, qs[0].Listed)
	require.Equal(t, "Every goal for one year with its target, latest figure and status.", qs[0].Description)
	require.Equal(t, "Status is given. Do not recompute it from the figures.", qs[0].Note)

	_, err = ParseQueryFile([]byte("queries:\n  q: { collection: c, count: true, listed: true }\n"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "listed: true needs a description")
}
