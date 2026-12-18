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

	// A parameter the query does not take, or one left out.
	require.Equal(t, ExitFailure, e.run("queries", "ask", "by_day", "--param", "week=3"))
	require.Contains(t, e.err.String(), "dropshelf queries -d sales shows what each query takes")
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
	for _, args := range [][]string{
		{"queries", "find"},
		{"queries", "ask"},
		{"queries", "ask", "a", "b"},
		{"queries", "ask", "me", "--param", "day"},
		{"queries", "ask", "me", "--param", "=1"},
		{"queries", "ask", "me", "--param", "day=1", "--param", "day=2"},
		{"queries", "nope"},
	} {
		require.Equal(t, ExitUsage, e.run(args...), args)
	}
	require.Equal(t, ExitUsage, e.run("queries", "find"))
	require.Contains(t, e.err.String(), "dropshelf queries find <question>")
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
	require.Contains(t, text, "Cut: 70 rows were left out. Ask with narrower parameters to get the rest.")
	require.Contains(t, text, "From signups, version 4")

	one := client.AskAnswer{Result: json.RawMessage(`"long text"`), Drop: client.AskAnswerDrop{Slug: "notes", Version: 1}, LeftOut: map[string]int{"bytes": 1}}
	require.Contains(t, askText(one), "Cut: 1 byte was left out.")
	whole := client.AskAnswer{Result: json.RawMessage(`"long text"`), Complete: true, Drop: client.AskAnswerDrop{Slug: "notes", Version: 1}}
	require.NotContains(t, askText(whole), "Cut:")
}
