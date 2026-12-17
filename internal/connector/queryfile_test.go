package connector

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const specExample = `queries:
  daily_signups:
    source: sales
    sql: |
      SELECT day, channel, signups
      FROM marketing.daily_signups
      WHERE day >= :from AND day < :to
      ORDER BY day
    params:
      from: { type: date }
      to:   { type: date, default: today }
    cache: 1h

  my_region_revenue:
    source: sales
    sql: |
      SELECT month, revenue FROM sales.revenue_by_region
      WHERE region IN (SELECT region FROM sales.region_owners WHERE email = :viewer_email)
    params: {}
`

func TestParseQueryFile(t *testing.T) {
	qs, err := ParseQueryFile([]byte(specExample))
	require.NoError(t, err)
	require.Len(t, qs, 2)
	require.Equal(t, "daily_signups", qs[0].Name, "sorted by name")
	require.Equal(t, "sales", qs[0].Source)
	require.Equal(t, time.Hour, qs[0].Cache)
	today := "today"
	require.Equal(t, []Param{{Name: "from", Type: ParamDate}, {Name: "to", Type: ParamDate, Default: &today}}, qs[0].Params)
	require.Equal(t, "my_region_revenue", qs[1].Name)
	require.Zero(t, qs[1].Cache, "the source's default")
	require.Empty(t, qs[1].Params)

	none, err := ParseQueryFile([]byte("queries: {}\n"))
	require.NoError(t, err)
	require.Empty(t, none)

	many := &strings.Builder{}
	many.WriteString("queries:\n")
	for i := 0; i < 101; i++ {
		fmt.Fprintf(many, "  q%d: { source: s, sql: SELECT 1 }\n", i)
	}
	big := "queries:\n  q: { source: s, sql: '" + strings.Repeat("x", 257<<10) + "' }\n"
	for name, tc := range map[string]struct{ doc, want string }{
		"bad name":            {"queries:\n  Bad-Name: { source: s, sql: SELECT 1 }\n", "Bad-Name"},
		"101 queries":         {many.String(), "100"},
		"a 257 KiB file":      {big, "256 KiB"},
		"viewer param":        {"queries:\n  q: { source: s, sql: 'SELECT :viewer_email', params: { viewer_email: { type: string } } }\n", "query q"},
		"unknown type":        {"queries:\n  q: { source: s, sql: 'SELECT :a', params: { a: { type: money } } }\n", "query q"},
		"enum without values": {"queries:\n  q: { source: s, sql: 'SELECT :a', params: { a: { type: enum } } }\n", "query q"},
		"today on an int":     {"queries:\n  q: { source: s, sql: 'SELECT :a', params: { a: { type: int, default: today } } }\n", "query q"},
		"bad default":         {"queries:\n  q: { source: s, sql: 'SELECT :a', params: { a: { type: int, default: 1.5 } } }\n", "query q"},
		"enum default":        {"queries:\n  q: { source: s, sql: 'SELECT :a', params: { a: { type: enum, values: [x], default: y } } }\n", "query q"},
		"unknown key":         {"queries:\n  q: { source: s, sql: SELECT 1, cahce: 1h }\n", "cahce"},
		"no source":           {"queries:\n  q: { sql: SELECT 1 }\n", "query q"},
		"no sql":              {"queries:\n  q: { source: s }\n", "query q"},
		"bad cache":           {"queries:\n  q: { source: s, sql: SELECT 1, cache: soon }\n", "query q"},
		"bad param name":      {"queries:\n  q: { source: s, sql: 'SELECT 1', params: { 'a-b': { type: int } } }\n", "query q"},
		"not yaml":            {"queries: [\n", "queries.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile([]byte(tc.doc))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAnEmptyQueriesFileIsNoQueries(t *testing.T) {
	qs, err := ParseQueryFile(nil)
	require.NoError(t, err)
	require.Empty(t, qs)
}

// as: names the grant a query runs under: a kind and a value, everyone, or role.
func TestQueryFileAs(t *testing.T) {
	doc := func(as string) []byte {
		return []byte("queries:\n  q:\n    source: s\n    sql: SELECT 1\n    as: \"" + as + "\"\n")
	}
	for as, want := range map[string]string{
		"crew:sales":             "crew:sales",
		"email:Kari@Example.com": "email:kari@example.com",
		"everyone":               "everyone",
		"role":                   "role",
		"crew: sales":            "crew:sales",
	} {
		defs, err := ParseQueryFile(doc(as))
		require.NoError(t, err, as)
		require.Equal(t, want, defs[0].As, as)
	}
	for _, bad := range []string{"team:sales", "crew:", "email:", "everyone:x", "role:x"} {
		_, err := ParseQueryFile(doc(bad))
		require.ErrorContains(t, err, "query q", bad)
	}
}

const callExample = `queries:
  sales_by_day:
    source: company-mcp
    tool: metrics_run_query
    args:
      query: '{"exploreName":"orders","operator":"{{channel_op}}","values":["{{channel}}"],"limit":1000}'
      limit: 1000
      from: 2026-11-01
      nested: { b: [1, true, null, 2.5], a: "x" }
    params:
      channel:    { type: enum, values: ["", Partner, Online], default: "" }
      channel_op: { type: enum, values: [equals, notEquals], default: notEquals }
    cache: 15m
`

func TestParseCall(t *testing.T) {
	qs, err := ParseQueryFile([]byte(callExample))
	require.NoError(t, err)
	require.Len(t, qs, 1)
	q := qs[0]
	require.Equal(t, "metrics_run_query", q.Tool)
	require.Equal(t, "", q.SQL)
	require.Equal(t, 15*time.Minute, q.Cache)
	// Canonical JSON: keys sorted at every depth, a YAML date kept as the text that was written.
	require.Equal(t, `{"from":"2026-11-01","limit":1000,"nested":{"a":"x","b":[1,true,null,2.5]},`+
		`"query":"{\"exploreName\":\"orders\",\"operator\":\"{{channel_op}}\",\"values\":[\"{{channel}}\"],\"limit\":1000}"}`, string(q.Args))
	require.Len(t, q.Params, 2)
}

func TestParseCallWithoutArgs(t *testing.T) {
	qs, err := ParseQueryFile([]byte("queries:\n  q: { source: s, tool: whoami }\n"))
	require.NoError(t, err)
	require.Equal(t, `{}`, string(qs[0].Args), "a tool that takes nothing is called with an empty object")
}

func TestParseNeitherSQLNorTool(t *testing.T) {
	for name, tc := range map[string]struct{ doc, want string }{
		"neither":        {"queries:\n  q: { source: s }\n", "has no sql and no tool"},
		"both":           {"queries:\n  q: { source: s, sql: SELECT 1, tool: t }\n", "both sql and tool"},
		"args with sql":  {"queries:\n  q: { source: s, sql: SELECT 1, args: { a: 1 } }\n", "args"},
		"args not a map": {"queries:\n  q: { source: s, tool: t, args: [1, 2] }\n", "mapping"},
		"non-string key": {"queries:\n  q: { source: s, tool: t, args: { 1: a } }\n", "key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile([]byte(tc.doc))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Contains(t, err.Error(), "query q")
		})
	}
}

func TestSQLKindRefusesTool(t *testing.T) {
	qs, err := ParseQueryFile([]byte("queries:\n  q: { source: s, tool: whoami }\n"))
	require.NoError(t, err)
	err = sqlKind{}.ValidateDef(qs[0])
	require.Error(t, err)
	require.Contains(t, err.Error(), "tool")
	sqlDefs, err := ParseQueryFile([]byte("queries:\n  q: { source: s, sql: SELECT 1 }\n"))
	require.NoError(t, err)
	require.NoError(t, sqlKind{}.ValidateDef(sqlDefs[0]))
}

// Anchors and aliases have no use in a call's arguments, and a YAML node is read without the cycle
// and growth checks a decode into Go values gets: an alias to its own parent would never end, and a
// few hundred bytes of nested aliases expand to gigabytes.
func TestParseCallRefusesAliases(t *testing.T) {
	for name, doc := range map[string]string{
		"an alias to its own parent": "queries:\n  q:\n    source: s\n    tool: t\n    args: &a {x: [*a]}\n",
		"nested aliases": "queries:\n  q:\n    source: s\n    tool: t\n    args:\n      l0: &l0 [1,1,1,1,1,1,1,1,1,1]\n" +
			"      l1: &l1 [*l0,*l0,*l0,*l0,*l0,*l0,*l0,*l0,*l0,*l0]\n      l2: &l2 [*l1,*l1,*l1,*l1,*l1,*l1,*l1,*l1,*l1,*l1]\n" +
			"      l3: [*l2,*l2,*l2,*l2,*l2,*l2,*l2,*l2,*l2,*l2]\n",
		"a plain alias": "queries:\n  q:\n    source: s\n    tool: t\n    args:\n      a: &v x\n      b: *v\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile([]byte(doc))
			require.Error(t, err)
			require.Contains(t, err.Error(), "anchor")
			require.Contains(t, err.Error(), "query q")
		})
	}
}

func TestParseCallArgsLimits(t *testing.T) {
	for name, tc := range map[string]struct{ doc, want string }{
		"a key twice": {"queries:\n  q: { source: s, tool: t, args: { a: 1, a: 2 } }\n", "twice"},
		"a merge key": {"queries:\n  q:\n    source: s\n    tool: t\n    args:\n      <<: { a: 1 }\n", "merge"},
		"over 64 KiB": {"queries:\n  q: { source: s, tool: t, args: { a: '" + strings.Repeat("x", 65<<10) + "' } }\n", "64 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile([]byte(tc.doc))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
	deep := strings.Repeat("[", 200) + "1" + strings.Repeat("]", 200)
	_, err := ParseQueryFile([]byte("queries:\n  q: { source: s, tool: t, args: { a: " + deep + " } }\n"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "deep")
}

// A number written with a huge exponent is a few bytes here and megabytes of digits wherever a
// store or a server writes it out in full, so it is not taken as a number at all.
func TestParseCallRefusesNumbersNoFloatHolds(t *testing.T) {
	_, err := ParseQueryFile([]byte("queries:\n  q: { source: s, tool: t, args: { a: !!float 1e131000 } }\n"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "number")
	qs, err := ParseQueryFile([]byte("queries:\n  q: { source: s, tool: t, args: { a: 2.5, b: 12, c: 1e3 } }\n"))
	require.NoError(t, err)
	require.JSONEq(t, `{"a":2.5,"b":12,"c":1e3}`, string(qs[0].Args))
}

// An args key with nothing under it, or only commented-out lines, is no arguments, as a left-out
// key is: an entry whose optional arguments are commented out deploys as it is.
func TestParseCallReadsAnEmptyArgsAsNone(t *testing.T) {
	for name, file := range map[string]string{
		"empty":         "queries:\n  q:\n    source: s\n    tool: t\n    args:\n",
		"only comments": "queries:\n  q:\n    source: s\n    tool: t\n    args:\n      # status: \"open\"   # optional\n",
		"null":          "queries:\n  q: { source: s, tool: t, args: null }\n",
	} {
		qs, err := ParseQueryFile([]byte(file))
		require.NoError(t, err, name)
		require.JSONEq(t, `{}`, string(qs[0].Args), name)
	}
	qs, err := ParseQueryFile([]byte("queries:\n  q:\n    source: s\n    sql: SELECT 1\n    args:\n"))
	require.NoError(t, err, "an empty args is no args, on a statement too")
	require.Empty(t, qs[0].Args)
}

func listingFile(fields string) []byte {
	return []byte("queries:\n  churn:\n    source: sales\n    sql: SELECT 1\n" + fields)
}

func TestParseListing(t *testing.T) {
	one := func(t *testing.T, fields string) QueryDef {
		t.Helper()
		qs, err := ParseQueryFile(listingFile(fields))
		require.NoError(t, err)
		require.Len(t, qs, 1)
		return qs[0]
	}
	t.Run("listed with a description", func(t *testing.T) {
		q := one(t, "    listed: true\n    description: \"  Churn per month.  \"\n")
		require.True(t, q.Listed)
		require.Equal(t, "Churn per month.", q.Description, "trimmed")
		require.Empty(t, q.Note)
	})
	t.Run("a note keeps its own line breaks", func(t *testing.T) {
		q := one(t, "    listed: true\n    description: Churn per month.\n    note: |\n      Trials are left out.\n      Status is given.\n\n")
		require.Equal(t, "Trials are left out.\nStatus is given.", q.Note)
	})
	t.Run("a description without listed is a draft", func(t *testing.T) {
		q := one(t, "    description: Churn per month.\n")
		require.False(t, q.Listed)
		require.Equal(t, "Churn per month.", q.Description)
	})
	t.Run("neither is today's query", func(t *testing.T) {
		q := one(t, "")
		require.False(t, q.Listed)
		require.Empty(t, q.Description)
		require.Empty(t, q.Note)
	})
	t.Run("lengths count characters, not bytes", func(t *testing.T) {
		q := one(t, "    listed: true\n    description: \""+strings.Repeat("å", 200)+"\"\n    note: \""+strings.Repeat("ø", 2000)+"\"\n")
		require.Len(t, []rune(q.Description), 200)
		require.Len(t, []rune(q.Note), 2000)
	})
	for name, c := range map[string]struct{ fields, want string }{
		"listed without a description": {"    listed: true\n", "listed: true needs a description"},
		"listed with a blank one":      {"    listed: true\n    description: \"   \"\n", "listed: true needs a description"},
		"a description of two lines":   {"    description: \"Churn\\nper month\"\n", "description is one line"},
		"a line separator":             {"    description: \"Churn\\Lper month\"\n", "description is one line"},
		"a next line":                  {"    description: \"Churn\\Nper month\"\n", "description is one line"},
		"a description too long":       {"    description: \"" + strings.Repeat("a", 201) + "\"\n", "description may be at most 200 characters"},
		"a note too long":              {"    note: \"" + strings.Repeat("a", 2001) + "\"\n", "note may be at most 2000 characters"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseQueryFile(listingFile(c.fields))
			require.ErrorContains(t, err, "query churn: ")
			require.ErrorContains(t, err, c.want)
		})
	}
}

// A listing is no part of what a query is: the hash that approvals and stats are kept under reads
// the statement and its parameters, and a description beside them changes neither.
func TestListingStaysOutOfTheHash(t *testing.T) {
	const listing = "    listed: true\n    description: Churn per month.\n    note: Trials are left out.\n"
	body := "    params:\n      month: { type: date }\n"
	sql := "queries:\n  churn:\n    source: sales\n    sql: SELECT :month\n" + body
	hash := func(file string) string {
		qs, err := ParseQueryFile([]byte(file))
		require.NoError(t, err)
		p, _, err := Prepare(qs[0], BindNumbered, nil)
		require.NoError(t, err)
		return Hash("src1", p)
	}
	require.Equal(t, hash(sql), hash(sql+listing))
	require.NotEqual(t, hash(sql), hash(strings.Replace(sql, "SELECT :month", "SELECT :month, 1", 1)), "the statement is in it")
}
