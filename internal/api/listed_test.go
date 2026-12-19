package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// lq is one listed query to give a drop's live version.
type lq struct {
	name, description, note string
	sql, tool               string // one of the two; neither is "SELECT 1 AS n"
	args                    string // a tool's arguments; empty is {}
	params                  string
	viewer                  []string
	unlisted                bool
	state                   string // the approval; empty is approved
}

// withListed turns on connectors and the listed queries on top of them.
func withListed(t *testing.T, f *fixture) {
	t.Helper()
	withConnectors(t, f)
	f.deps.Admin.ListedQueries = true
	f.h = New(f.deps)
}

// sqlSource adds the database source "sales", which alice's grant admits to the marketing schema.
func sqlSource(t *testing.T, f *fixture) string {
	t.Helper()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/admin/connectors", user: "admin",
		body:        sourceBody(t, "sales", map[string]any{"grants": []map[string]any{{"kind": "email", "value": "alice@example.com", "all": false, "scope": []map[string]string{{"schema": "marketing"}}}}}),
		contentType: "application/json"})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	return out["id"].(string)
}

// listOn gives slug's live version these queries on the source, creating the drop as alice's when
// there is none. They replace nothing: a name already there is an error.
func listOn(t *testing.T, f *fixture, slug, sourceID string, qs ...lq) *store.Drop {
	t.Helper()
	ctx := context.Background()
	d, err := f.st.Drops().GetBySlug(ctx, slug)
	if err != nil {
		code, _ := createWith(t, f, "type=site&slug="+slug)
		require.Equal(t, http.StatusAccepted, code)
		d, err = f.st.Drops().GetBySlug(ctx, slug)
	}
	require.NoError(t, err)
	rows := make([]store.DropQuery, 0, len(qs))
	for _, q := range qs {
		row := store.DropQuery{Name: q.name, SourceID: sourceID, Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[{"name":"n","type":"int"}]`),
			ViewerParams: q.viewer, Listed: !q.unlisted, Description: q.description, Note: q.note}
		if q.params != "" {
			row.Params = json.RawMessage(q.params)
		}
		if q.tool != "" {
			row.Tool, row.Args, row.Columns = q.tool, json.RawMessage(`{}`), json.RawMessage(`[]`)
			if q.args != "" {
				row.Args = json.RawMessage(q.args)
			}
			row.SQLHash = "tool-" + slug + "-" + q.name
		} else {
			row.SQL, row.SQLHash = q.sql, "sql-"+slug+"-"+q.name
			if row.SQL == "" {
				row.SQL = "SELECT 1 AS n"
			}
		}
		state := q.state
		if state == "" {
			state = store.QueryApproved
		}
		_, err := f.st.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: sourceID, SQLHash: row.SQLHash, State: state, FirstName: q.name, DecidedAt: f.now})
		require.NoError(t, err)
		rows = append(rows, row)
	}
	require.NoError(t, f.st.Connectors().PutDeployQueries(ctx, *d.CurrentDeployID, rows))
	return d
}

func (f *fixture) find(t *testing.T, user, question, drop string) (int, []map[string]any, map[string]any) {
	t.Helper()
	v := url.Values{}
	if question != "" {
		v.Set("question", question)
	}
	if drop != "" {
		v.Set("drop", drop)
	}
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/listed-queries?" + v.Encode(), user: user})
	var matches []map[string]any
	if raw, ok := out["matches"].([]any); ok {
		matches = []map[string]any{}
		for _, m := range raw {
			matches = append(matches, m.(map[string]any))
		}
	}
	return rr.Code, matches, out
}

func found(ms []map[string]any) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m["drop"].(map[string]any)["slug"].(string)+"/"+m["query"].(string))
	}
	return out
}

func TestFindOnlyWhatTheCallerMayOpen(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	listOn(t, f, "open", src, lq{name: "churn", description: "Churn per month."})
	listOn(t, f, "team", src, lq{name: "churn", description: "Churn per team."})
	listOn(t, f, "mine", src, lq{name: "churn", description: "Churn, my own look."})
	for slug, v := range map[string]string{"team": "restricted", "mine": "private"} {
		rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/" + slug, user: "alice", body: `{"visibility":"` + v + `"}`})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	}

	code, ms, _ := f.find(t, "bob", "churn", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"open/churn"}, found(ms), "a member who was added to neither")
	f.grant(t, "team", "bob@example.com", store.RoleViewer)
	_, ms, _ = f.find(t, "bob", "churn", "")
	require.ElementsMatch(t, []string{"open/churn", "team/churn"}, found(ms), "added to the restricted one; a private drop is its owner's")
	_, ms, _ = f.find(t, "alice", "churn", "")
	require.ElementsMatch(t, []string{"open/churn", "team/churn", "mine/churn"}, found(ms), "the owner")
	_, ms, _ = f.find(t, "admin", "churn", "")
	require.ElementsMatch(t, []string{"open/churn", "team/churn", "mine/churn"}, found(ms), "an admin may open every drop")

	m := ms[0]
	require.Equal(t, "sales", m["source"])
	require.Equal(t, "sql", m["kind"])
	require.NotContains(t, m, "collection", "only a query on a drop's own documents names a collection")
	require.Equal(t, "ready", m["availability"])
	require.NotContains(t, m, "connectUrl")
	require.Equal(t, "Alice", m["drop"].(map[string]any)["owner"])
}

func TestFindAtMostThreePerDropAndTen(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	var six []lq
	for i := range 6 {
		six = append(six, lq{name: fmt.Sprintf("churn_%d", i), description: "Churn, one way."})
	}
	listOn(t, f, "aaa", src, six...)
	for i := range 8 {
		listOn(t, f, fmt.Sprintf("board%d", i), src, lq{name: "churn", description: "Churn, one way."})
	}
	_, ms, _ := f.find(t, "alice", "churn", "")
	require.Len(t, ms, 10)
	fromFirst := 0
	for _, name := range found(ms) {
		if name[:4] == "aaa/" {
			fromFirst++
		}
	}
	require.Equal(t, 3, fromFirst, "one drop cannot fill the answer")
}

func TestFindByDropListsAll(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	var twelve []lq
	for i := range 12 {
		twelve = append(twelve, lq{name: fmt.Sprintf("q%02d", i), description: fmt.Sprintf("Number %d.", i)})
	}
	listOn(t, f, "board", src, append(twelve, lq{name: "hidden", description: "Not offered.", unlisted: true})...)
	_, ms, _ := f.find(t, "bob", "", "board")
	require.Len(t, ms, 12, "every listed query of the drop, with no question")
	require.Equal(t, "board/q00", found(ms)[0])
	require.Equal(t, "board/q11", found(ms)[11])
	_, ms, _ = f.find(t, "bob", "number 7", "board")
	require.Equal(t, "board/q07", found(ms)[0], "a question within one drop: the one both words fit comes first")
	_, ms, _ = f.find(t, "bob", "number", "board")
	require.Len(t, ms, 3, "a question brings at most three from one drop, named or not")
	listOn(t, f, "other", src, lq{name: "number", description: "Number of things."})
	_, ms, _ = f.find(t, "bob", "number", "board")
	for _, name := range found(ms) {
		require.Equal(t, "board/", name[:6], "only the drop that was named")
	}

	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/board", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, http.StatusOK, rr.Code)
	for _, drop := range []string{"board", "no-such-drop"} {
		code, ms, out := f.find(t, "bob", "", drop)
		require.Equal(t, http.StatusOK, code, "a drop the caller may not open reads as one that lists nothing")
		require.Empty(t, ms)
		require.Contains(t, out, "matches")
	}
}

func TestFindOddQuestions(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	listOn(t, f, "board", sqlSource(t, f), lq{name: "churn", description: "Churn a month, in % of x."})
	for _, q := range []string{" ", "?", "!!", `"`, "a", "x", "%", " a ", "a ?"} {
		code, ms, out := f.find(t, "alice", q, "")
		require.Equal(t, http.StatusOK, code, "question %q", q)
		require.NotNil(t, ms, "question %q: matches is a list, never null", q)
		require.Empty(t, ms, "question %q: too little to search by, though the description holds it", q)
		require.Contains(t, out["hint"], "a question", "question %q", q)
		require.Contains(t, out["hint"], "a drop's slug", "question %q", q)
	}
	code, ms, _ := f.find(t, "alice", "a & | b", "")
	require.Equal(t, http.StatusOK, code, "the search's own operators are words like any other")
	require.Empty(t, ms)
	_, ms, out := f.find(t, "alice", "churn", "")
	require.Len(t, ms, 1)
	require.NotContains(t, out, "hint")
	_, ms, _ = f.find(t, "alice", "a month", "")
	require.Len(t, ms, 1, "a short word beside a longer one is searched")
}

func TestFindNeverShowsSQLOrNote(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	listOn(t, f, "board", sqlSource(t, f), lq{name: "churn", description: "Churn per month.", note: "Trials are left out, privately.",
		sql: "SELECT count(*) AS n FROM marketing.daily_signups WHERE channel = :channel AND :viewer_email <> ''", viewer: []string{"viewer_email"},
		params: `[{"name":"channel","type":"enum","values":["web","tv"],"default":"web"},{"name":"viewer_email","type":"string"}]`})
	rr, _ := f.do(t, call{method: "GET", path: "/api/v1/listed-queries?question=churn", user: "bob"})
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.NotContains(t, body, "daily_signups")
	require.NotContains(t, body, "privately")
	require.NotContains(t, body, "viewer_email", "a viewer parameter is filled by the server, and is no input")
	_, ms, _ := f.find(t, "bob", "churn", "")
	require.Equal(t, []any{map[string]any{"name": "channel", "type": "enum", "values": []any{"web", "tv"}, "default": "web"}}, ms[0]["inputs"])
}

func TestFindLeavesOutWhatCannotBeAsked(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	listOn(t, f, "board", src, lq{name: "pending", description: "Churn, waiting.", state: store.QueryPending},
		lq{name: "denied", description: "Churn, refused.", state: store.QueryDenied}, lq{name: "fine", description: "Churn per month."})
	_, ms, _ := f.find(t, "alice", "churn", "")
	require.Equal(t, []string{"board/fine"}, found(ms))

	d, err := f.st.Drops().GetBySlug(context.Background(), "board")
	require.NoError(t, err)
	draft := f.pendingDeploy(t, "board")
	require.NoError(t, f.st.Connectors().PutDeployQueries(context.Background(), draft, []store.DropQuery{{Name: "soon", SourceID: src, SQL: "SELECT 1", SQLHash: "soon",
		Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`), Listed: true, Description: "Churn, in a draft."}}))
	_, err = f.st.Connectors().EnsureApproval(context.Background(), &store.QueryApproval{DropID: d.ID, SourceID: src, SQLHash: "soon", State: store.QueryApproved, FirstName: "soon", DecidedAt: f.now})
	require.NoError(t, err)
	_, ms, _ = f.find(t, "alice", "churn", "")
	require.Equal(t, []string{"board/fine"}, found(ms), "a version that is not live lists nothing")

	f.now = f.now.AddDate(1, 0, 0)
	_, ms, _ = f.find(t, "alice", "churn", "")
	require.Empty(t, ms, "an expired drop lists nothing")
}

func TestFindAvailability(t *testing.T) {
	m := newMCPAPI(t, "token")
	m.deps.Admin.ListedQueries = true
	m.h = New(m.deps)
	m.connect(t, "admin")
	m.allow(t, "whoami")
	listOn(t, m.fixture, "board", m.sourceID, lq{name: "who", description: "Who the caller is.", tool: "whoami"})
	_, ms, _ := m.find(t, "bob", "caller", "")
	require.Len(t, ms, 1)
	require.Equal(t, "mcp", ms[0]["kind"])
	require.Equal(t, "connect_required", ms[0]["availability"])
	require.Equal(t, origin+"/connections", ms[0]["connectUrl"])

	m.connect(t, "bob")
	_, ms, _ = m.find(t, "bob", "caller", "")
	require.Equal(t, "ready", ms[0]["availability"])
	require.NotContains(t, ms[0], "connectUrl")

	require.NoError(t, m.st.Connectors().SetConnectionState(context.Background(), m.sourceID, "BOB", store.ConnNeedsReauth, "expired"))
	_, ms, _ = m.find(t, "bob", "caller", "")
	require.Equal(t, "reconnect_required", ms[0]["availability"])
	require.Equal(t, origin+"/connections", ms[0]["connectUrl"])
	_, ms, _ = m.find(t, "alice", "caller", "")
	require.Equal(t, "connect_required", ms[0]["availability"], "each caller's own connection")
}

func TestFindSwitchedOff(t *testing.T) {
	f := newFixture(t)
	withConnectors(t, f)
	code, _, _ := f.find(t, "alice", "churn", "")
	require.Equal(t, http.StatusNotFound, code, "connectors on, listed queries off")
	f = newFixture(t)
	code, _, _ = f.find(t, "alice", "churn", "")
	require.Equal(t, http.StatusNotFound, code, "connectors off")
}

func TestFindOnAServerThatSignsNobodyIn(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	srv, id := withMCPSource(t, f, "open-mcp", "none")
	srv.Open = true
	listOn(t, f, "board", id, lq{name: "who", description: "Who the caller is.", tool: "whoami"})
	_, ms, _ := f.find(t, "bob", "caller", "")
	require.Len(t, ms, 1)
	require.Equal(t, "mcp", ms[0]["kind"])
	require.Equal(t, "ready", ms[0]["availability"], "nobody connects to it")
	require.NotContains(t, ms[0], "connectUrl")
}

// A match the caller cannot be given takes no place in the answer: three calls a source stopped
// allowing do not use up their drop's three, and what the caller may not open does not end the
// search before what they may.
func TestFindCountsOnlyWhatItGives(t *testing.T) {
	m := newMCPAPI(t, "token")
	m.deps.Admin.ListedQueries = true
	m.h = New(m.deps)
	m.connect(t, "admin")
	m.allow(t, "whoami")
	listOn(t, m.fixture, "board", m.sourceID,
		lq{name: "caller_a", description: "Caller caller caller, first.", tool: "create_note"},
		lq{name: "caller_b", description: "Caller caller caller, second.", tool: "create_note"},
		lq{name: "caller_c", description: "Caller caller caller, third.", tool: "create_note"},
		lq{name: "who", description: "The caller.", tool: "whoami", args: `{"region":"args-stay-inside"}`})
	_, ms, _ := m.find(t, "bob", "caller", "")
	require.Equal(t, []string{"board/who"}, found(ms), "the three that rank above it call a tool the source does not allow")
	body, _ := json.Marshal(ms)
	require.NotContains(t, string(body), "args-stay-inside", "a call's arguments are never shown")
}

func TestFindReadsPastWhatTheCallerMayNotOpen(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	listOn(t, f, "hidden", src)
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/hidden", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	// Six hundred matches bob may not open, each ranking above the one he may.
	var many []lq
	for i := range 600 {
		many = append(many, lq{name: fmt.Sprintf("churn_%03d", i), description: "Churn churn churn churn."})
	}
	listOn(t, f, "hidden", src, many...)
	listOn(t, f, "open", src, lq{name: "last", description: "Monthly churn, once."})
	_, ms, _ := f.find(t, "bob", "churn", "")
	require.Equal(t, []string{"open/last"}, found(ms), "the search goes on until its matches run out")
}

func TestFindWithNothingPassedListsEverythingTheCallerMayAsk(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	listOn(t, f, "aaa", src, lq{name: "secret", description: "Alice's own."})
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/aaa", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var many []lq
	for i := range 52 {
		many = append(many, lq{name: fmt.Sprintf("q%02d", i), description: "One of many."})
	}
	listOn(t, f, "big", src, append(many, lq{name: "hidden", description: "Not offered.", unlisted: true})...)
	listOn(t, f, "zzz", src, lq{name: "churn", description: "Churn per month."})

	code, ms, out := f.find(t, "bob", "", "")
	require.Equal(t, http.StatusOK, code)
	require.Len(t, ms, 50, "a page of everything, with no three a drop")
	require.Equal(t, "big/q00", found(ms)[0], "by the drop's slug, then the query's name, and never a drop the caller may not open")
	require.Equal(t, "big/q49", found(ms)[49])
	require.NotContains(t, out, "hint")
	next, _ := out["nextCursor"].(string)
	require.NotEmpty(t, next, "more to read")

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/listed-queries?cursor=" + url.QueryEscape(next), user: "bob"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	rest := out["matches"].([]any)
	require.Len(t, rest, 3)
	require.Equal(t, "zzz", rest[2].(map[string]any)["drop"].(map[string]any)["slug"])
	require.NotContains(t, out, "nextCursor", "the last page")

	_, ms, _ = f.find(t, "alice", "", "")
	require.Equal(t, "aaa/secret", found(ms)[0], "the owner's own drop")

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/listed-queries?cursor=x", user: "bob"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/listed-queries?question=churn&cursor=" + next, user: "bob"})
	require.Equal(t, http.StatusBadRequest, rr.Code, "a search has no pages")
}

// What a member may not open leaves no trace in what they are answered: the pages and their
// cursors are the same before and after a private drop lists queries, wherever it sorts.
func TestTheListOfEverythingIsBlindToWhatTheCallerMayNotOpen(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	src := sqlSource(t, f)
	var many []lq
	for i := range 52 {
		many = append(many, lq{name: fmt.Sprintf("q%02d", i), description: "One of many."})
	}
	listOn(t, f, "big", src, many...)
	listOn(t, f, "zzz", src, lq{name: "churn", description: "Churn per month."})
	pages := func() (string, string, string) {
		_, _, one := f.find(t, "bob", "", "")
		next, _ := one["nextCursor"].(string)
		require.NotEmpty(t, next)
		rr, two := f.do(t, call{method: "GET", path: "/api/v1/listed-queries?cursor=" + url.QueryEscape(next), user: "bob"})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		a, err := json.Marshal(one["matches"])
		require.NoError(t, err)
		b, err := json.Marshal(two)
		require.NoError(t, err)
		return string(a), next, string(b)
	}
	first, cursor, second := pages()
	require.Contains(t, second, `"zzz"`)

	for _, slug := range []string{"aaa", "bij", "yyy"} { // before, within and after what bob sees
		listOn(t, f, slug, src, lq{name: "one", description: "Private."}, lq{name: "two", description: "Private."})
		rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/" + slug, user: "alice", body: `{"visibility":"private"}`})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	}
	firstAfter, cursorAfter, secondAfter := pages()
	require.Equal(t, first, firstAfter)
	require.Equal(t, cursor, cursorAfter, "a cursor counts nothing the caller may not open")
	require.Equal(t, second, secondAfter)

	// A cursor is where the last page ended, and one that is not that is refused.
	for _, bad := range []string{"x", "50", "big", "%00"} {
		rr, _ := f.do(t, call{method: "GET", path: "/api/v1/listed-queries?cursor=" + bad, user: "bob"})
		require.Equal(t, http.StatusBadRequest, rr.Code, bad)
	}
}

func TestFindWithNothingPassedAndNothingListed(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	code, ms, out := f.find(t, "bob", "", "")
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, ms)
	require.Contains(t, out["hint"], "No drop you can open lists a query")
}

func TestFindSaysHowToSeeEverythingWhenAQuestionFindsNothing(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	listOn(t, f, "board", sqlSource(t, f), lq{name: "daily", description: "Sign-ups per day and channel."})
	_, ms, out := f.find(t, "bob", "revenue", "")
	require.Empty(t, ms)
	require.Contains(t, out["hint"], "with no question")
	_, ms, _ = f.find(t, "bob", "signups by channel last seven days", "")
	require.Equal(t, []string{"board/daily"}, found(ms), "a question in the asker's own words")
}
