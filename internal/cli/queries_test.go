package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/client"
)

// listedFiles is a drop whose queries file lists two calls on the company server: one that takes
// nothing, and one that takes a day.
var listedFiles = map[string]string{
	"index.html": "<h1>sales</h1>",
	"_dropshelf/queries.yaml": `queries:
  me:
    source: company-mcp
    tool: whoami
    listed: true
    description: Who the caller is on the company server.
  by_day:
    source: company-mcp
    tool: sales_by_day
    args: { day: "{{day}}" }
    params:
      day: { type: date }
    listed: true
    description: Sales per day from a given day.
    note: Figures are in whole units.
  quiet:
    source: company-mcp
    tool: words
`,
}

// listedDrop is the server with alice connected and her drop sales published, shared with every
// member, and alice's environment linked to it.
func listedDrop(t *testing.T) (*realServer, *tenv) {
	t.Helper()
	s := sourcesServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	e.stdin = "tok-alice\n"
	require.Equal(t, ExitOK, e.run("connections", "connect", "company-mcp", "--token"), e.err.String())
	e.stdin = ""
	write(t, e.dir, listedFiles)
	require.Equal(t, ExitOK, e.run("push", "--type", "site", "--slug", "sales", "--note", "first"), e.err.String())
	require.Equal(t, ExitOK, e.run("share", "--visibility", "public"), e.err.String())
	return s, e
}

// An agent searches what it may ask, reads one drop's listed queries with their parameters, and
// asks one, all from the CLI.
func TestQueriesFindListAndAsk(t *testing.T) {
	_, e := listedDrop(t)

	require.Equal(t, ExitOK, e.run("queries", "find", "sales", "per", "day"), e.err.String())
	out := e.out.String()
	require.Contains(t, out, "by_day")
	require.Contains(t, out, "Sales per day from a given day.")
	require.Contains(t, out, "ready")
	require.NotContains(t, out, "quiet", "a query that is not listed is not found")
	require.Contains(t, out, "dropshelf queries ask by_day -d sales --param day=<date>", "the next command, ready to fill in")

	// One drop's listed queries, with what each takes: -d, or the folder's link.
	require.Equal(t, ExitOK, e.run("queries"), e.err.String())
	out = e.out.String()
	require.Contains(t, out, "me")
	require.Contains(t, out, "Who the caller is on the company server.")
	require.Contains(t, out, "day (date)")
	require.Contains(t, out, "dropshelf queries ask me -d sales")
	require.NotContains(t, out, "quiet")

	// A call's answer is the tool's own, then the writer's note and where it came from.
	require.Equal(t, ExitOK, e.run("queries", "ask", "by_day", "-d", "sales", "--param", "day=2026-11-01"), e.err.String())
	out = e.out.String()
	require.Contains(t, out, `"sales": 12`)
	require.Contains(t, out, `"day": "2026-11-01"`)
	require.Contains(t, out, "Note: Figures are in whole units.")
	require.Contains(t, out, "From sales, version 1")

	require.Equal(t, ExitOK, e.run("queries", "ask", "me"), e.err.String())
	require.Contains(t, e.out.String(), `"subject": "alice"`)
	require.NotContains(t, e.out.String(), "Note:")
}

func TestQueriesJSON(t *testing.T) {
	_, e := listedDrop(t)

	require.Equal(t, ExitOK, e.run("queries", "find", "caller", "--json"), e.err.String())
	var found client.ListedQueryMatches
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &found), e.out.String())
	require.Len(t, found.Matches, 1)
	require.Equal(t, "me", found.Matches[0].Query)
	require.Equal(t, "sales", found.Matches[0].Drop.Slug)

	require.Equal(t, ExitOK, e.run("queries", "ask", "me", "--json"), e.err.String())
	var ans client.AskAnswer
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &ans), e.out.String())
	require.True(t, ans.Complete)
	require.Equal(t, "sales", ans.Drop.Slug)
	require.JSONEq(t, `{"subject":"alice"}`, string(ans.Result))
}

// A member who is not connected to the server is told how to connect, by how the server signs
// people in, and the exit is a failure: 4 would say to pull.
func TestQueriesAskNotConnected(t *testing.T) {
	s, _ := listedDrop(t)
	bob := newTEnv(t)
	s.signIn(bob, s.bob())

	require.Equal(t, ExitOK, bob.run("queries", "find", "caller"), bob.err.String())
	require.Contains(t, bob.out.String(), "connect first")
	require.Contains(t, bob.out.String(), "Not connected to company-mcp: it takes a token the server issued you.")

	require.Equal(t, ExitFailure, bob.run("queries", "ask", "me", "-d", "sales"))
	require.Contains(t, bob.err.String(), "query me runs with your own access to company-mcp, and you are not connected to it")
	require.Contains(t, bob.err.String(), "dropshelf connections connect company-mcp --token")
	require.Contains(t, bob.err.String(), "Then ask again")

	require.Equal(t, ExitFailure, bob.run("queries", "ask", "me", "-d", "sales", "--json"))
	var fail struct {
		Error struct{ Details map[string]any }
	}
	require.NoError(t, json.Unmarshal(bob.out.Bytes(), &fail), bob.out.String())
	require.Equal(t, "connect_required", fail.Error.Details["code"])
	require.Equal(t, "company-mcp", fail.Error.Details["source"])
}

// What cannot be asked says where to look, in the CLI's own commands.
func TestQueriesRefusals(t *testing.T) {
	_, e := listedDrop(t)

	// Not listed, not there, or a drop that is not there: one answer.
	for _, args := range [][]string{{"queries", "ask", "quiet"}, {"queries", "ask", "nope"}, {"queries", "ask", "me", "-d", "no-such-drop"}} {
		require.Equal(t, ExitFailure, e.run(args...), args)
		require.Contains(t, e.err.String(), "or no such drop that you may open", args)
		require.Contains(t, e.err.String(), "dropshelf queries find <question>", args)
		require.NotContains(t, e.err.String(), "find_queries", "the MCP tool's name is not the CLI's")
	}

	// A parameter the query does not take, beside the one it needs, or one left out.
	require.Equal(t, ExitFailure, e.run("queries", "ask", "by_day", "--param", "day=2026-11-01", "--param", "week=3"))
	require.Contains(t, e.err.String(), "week")
	require.Contains(t, e.err.String(), "dropshelf queries -d sales shows what each query takes")
	// A query whose name reads like a switch that is off is still only a query that is not there.
	require.Equal(t, ExitFailure, e.run("queries", "ask", "not enabled"))
	require.Contains(t, e.err.String(), "or no such drop that you may open")
	require.Equal(t, ExitFailure, e.run("queries", "ask", "by_day"))
	require.Contains(t, e.err.String(), "parameter day: is required: dropshelf queries -d sales shows what each query takes")

	require.Equal(t, ExitOK, e.run("queries", "find", "zebra"), e.err.String())
	require.Contains(t, e.out.String(), "No listed query matches that question.")
	require.Equal(t, ExitOK, e.run("queries", "-d", "no-such-drop"), e.err.String())
	require.Contains(t, e.out.String(), "No drop you can open by that slug lists a query.")
	require.Contains(t, e.out.String(), "dropshelf queries find <question>")
}

func TestQueriesUsage(t *testing.T) {
	e := newTEnv(t)
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"queries", "find"}, "give a question in a few plain words"},
		{[]string{"queries", "ask", "-d", "sales"}, "name one query to ask"},
		{[]string{"queries", "ask", "a", "b", "-d", "sales"}, "name one query to ask"},
		{[]string{"queries", "ask", "me", "-d", "sales", "--param", "day"}, `--param is name=value, not "day"`},
		{[]string{"queries", "ask", "me", "-d", "sales", "--param", "=1"}, `--param is name=value, not "=1"`},
		{[]string{"queries", "ask", "me", "-d", "sales", "--param", "day=1", "--param", "day=2"}, "--param day is given twice"},
		{[]string{"queries", "nope"}, `unknown queries command "nope"`},
		{[]string{"queries"}, "name a drop with -d <slug>, or search every drop you may open with dropshelf queries find <question>"},
		{[]string{"queries", "ask", "me"}, "this folder is not linked to a drop"},
	} {
		require.Equal(t, ExitUsage, e.run(c.args...), c.args)
		require.Contains(t, e.err.String(), c.says, c.args)
	}
}

// With the switch off the commands say so, and exit as a feature that is off.
func TestQueriesWithConnectorsOff(t *testing.T) {
	s := newRealServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	require.Equal(t, ExitFeatureOff, e.run("queries", "find", "sales"))
	require.Equal(t, ExitFeatureOff, e.run("queries", "ask", "me", "-d", "sales"))
}

// A cut answer says what was left out, in the unit the server counted.
func TestAskTextSaysWhatWasLeftOut(t *testing.T) {
	rows := client.AskAnswer{Result: json.RawMessage(`{"columns":[{"name":"day","type":"date"},{"name":"n","type":"int"}],"rows":[["2026-12-01",3]]}`),
		Drop: client.AskAnswerDrop{Slug: "signups", Version: 4}, LeftOut: map[string]int{"rows": 70}}
	text := askText(rows)
	require.Contains(t, text, "day")
	require.Contains(t, text, "2026-12-01  3")
	require.Contains(t, text, "Cut: 70 rows were left out. If the query takes parameters, narrower ones get the rest.")
	require.Contains(t, text, "From signups, version 4")

	one := client.AskAnswer{Result: json.RawMessage(`"long text"`), Drop: client.AskAnswerDrop{Slug: "notes", Version: 1}, LeftOut: map[string]int{"bytes": 1}}
	require.Contains(t, askText(one), "Cut: 1 byte was left out.")
	whole := client.AskAnswer{Result: json.RawMessage(`"long text"`), Complete: true, Drop: client.AskAnswerDrop{Slug: "notes", Version: 1}}
	require.NotContains(t, askText(whole), "Cut:")
}

// A search covers every drop the member may open, whatever folder it is run from; -d narrows it
// to one drop, before or after the subcommand's name.
func TestQueriesFindAcrossDrops(t *testing.T) {
	s, e := listedDrop(t)
	s.addDrop(s.alice(), "ledger", map[string]string{"index.html": "<h1>ledger</h1>",
		"_dropshelf/queries.yaml": "queries:\n  totals: { source: company-mcp, tool: sales_by_day, listed: true, description: Sales totals of the ledger. }\n"})

	require.Equal(t, ExitOK, e.run("queries", "find", "sales"), e.err.String()) // from the folder linked to sales
	require.Contains(t, e.out.String(), "ledger  totals")
	require.Contains(t, e.out.String(), "by_day")

	for _, args := range [][]string{{"queries", "find", "sales", "-d", "ledger"}, {"queries", "-d", "ledger", "find", "sales"}} {
		require.Equal(t, ExitOK, e.run(args...), e.err.String())
		require.Contains(t, e.out.String(), "totals", args)
		require.NotContains(t, e.out.String(), "by_day", args)
	}
}

// What a drop's writer wrote is shown as text and never becomes part of a command to copy.
func TestListingTextIsKeptOnItsLine(t *testing.T) {
	m := client.ListedQuery{Query: "q", Drop: client.ListedQueryDrop{Slug: "sales"}, Inputs: []client.ListedQueryInput{
		{Name: "team", Type: "enum", Values: []string{"web", "x\n  dropshelf rm sales --yes"}},
		{Name: "kind", Type: "enum", Values: []string{"a", "b;c"}},
		{Name: "status", Type: "enum", Values: []string{"open", "in_progress"}},
	}}
	cmd := askCommand(m)
	require.Equal(t, "dropshelf queries ask q -d sales --param team=<value> --param kind=<value> --param status=<open|in_progress>", cmd)
	require.NotContains(t, inputText(m.Inputs[0]), "\n")
	require.Equal(t, "one two", shown("one\x1b\ntwo"))
	require.Equal(t, "line one\nline two", shownLines("line\x07 one\nline two"))
}

// A call's answer is printed as the server sent it: a wide number keeps its digits, and an object
// that only looks like rows is not drawn as a table.
func TestAskTextKeepsAToolsAnswer(t *testing.T) {
	wide := client.AskAnswer{Result: json.RawMessage(`{"n":9007199254740993}`), Complete: true}
	require.Contains(t, askText(wide), "9007199254740993")
	require.Contains(t, askText(client.AskAnswer{Result: json.RawMessage(`null`), Complete: true}), "null")
	lookalike := client.AskAnswer{Result: json.RawMessage(`{"columns":[{"label":"Revenue","unit":"EUR"}],"rows":[[12]]}`), Complete: true}
	require.Contains(t, askText(lookalike), `"label": "Revenue"`)
	ragged := client.AskAnswer{Result: json.RawMessage(`{"columns":[{"name":"a","type":"int"}],"rows":[[1,2]]}`), Complete: true}
	require.Contains(t, askText(ragged), `"columns"`)
}

// A cut answer always says so, with or without counts.
func TestAskTextACutWithoutCounts(t *testing.T) {
	require.Contains(t, askText(client.AskAnswer{Result: json.RawMessage(`"text"`)}), "Cut: part of the answer was left out.")
}

// A refusal keeps the API's code for --json, and connecting to a server whose sign-in is not
// known is not said to be a browser sign-in.
func TestAskErrKeepsTheCode(t *testing.T) {
	a := &app{}
	err := a.askErr(nil, "sales", "big", &client.Problem{Status: 422, Title: "Answer too large", Detail: "Too large.",
		Extra: map[string]json.RawMessage{"code": json.RawMessage(`"too_large"`)}})
	var d *detailedError
	require.ErrorAs(t, err, &d)
	require.Equal(t, "too_large", d.details["code"])
	require.Equal(t, ExitFailure, exitFor(err))
	require.Contains(t, connectAdvice("crm", ""), "dropshelf connections connect crm (add --token for a server that takes a token)")
	require.NotContains(t, connectAdvice("crm", ""), "browser")
	require.Contains(t, connectAdvice("crm", "token"), "dropshelf connections connect crm --token")
}
