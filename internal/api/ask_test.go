package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// askAPI is the API fixture with listed queries on, the database source "sales" that alice may
// use on the marketing schema, and deploys that check their queries file as a real one does.
func askAPI(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	withListed(t, f)
	sqlSource(t, f)
	f.svc.Queries = &connector.Checker{Store: f.st, Runtime: f.deps.Admin.Connectors, Groups: func(ctx context.Context, id string) ([]string, error) {
		u, err := f.st.Users().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return u.Groups, nil
	}}
	return f
}

const signups = `queries:
  signups:
    source: sales
    sql: SELECT channel, sum(signups) AS n FROM marketing.daily_signups WHERE day = :day GROUP BY channel ORDER BY channel
    params:
      day: { type: date, default: "2026-10-26" }
    listed: true
    description: Sign-ups per channel on one day.
    note: Email channels only.
`

// publishQueries makes file the queries of slug's live version: alice's new drop, or its next version.
func (f *fixture) publishQueries(t *testing.T, slug, file string) *store.Drop {
	t.Helper()
	ctx := context.Background()
	files := map[string]string{"index.html": "hi", "_dropshelf/queries.yaml": file}
	if d, err := f.st.Drops().GetBySlug(ctx, slug); err == nil {
		f.redeployOn(t, "alice", slug, *d.CurrentDeployID, true, files)
	} else {
		rr, _ := f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=" + slug, user: "alice", body: zipOf(t, files), contentType: "application/zip"})
		require.Equal(t, http.StatusAccepted, rr.Code, rr.Body.String())
		f.svc.Wait()
	}
	d, err := f.st.Drops().GetBySlug(ctx, slug)
	require.NoError(t, err)
	require.NotNil(t, d.CurrentDeployID)
	return d
}

func (f *fixture) ask(t *testing.T, user, slug, name, body string) (int, map[string]any, string) {
	t.Helper()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/" + slug + "/queries/" + name + "/ask", user: user, body: body, contentType: "application/json"})
	return rr.Code, out, rr.Body.String()
}

// asks7d is the last seven days of one query's counters, once the runtime has written them.
func (f *fixture) asks7d(t *testing.T, slug, name string) store.QueryStat {
	t.Helper()
	ctx := context.Background()
	f.deps.Admin.Connectors.Flush(ctx)
	d, err := f.st.Drops().GetBySlug(ctx, slug)
	require.NoError(t, err)
	page, err := f.st.Connectors().ListApprovals(ctx, store.ApprovalListOptions{DropID: d.ID, Limit: 50, Now: f.now})
	require.NoError(t, err)
	for _, row := range page.Items {
		if row.FirstName == name {
			return row.Stats7d
		}
	}
	t.Fatalf("no approval for %s/%s", slug, name)
	return store.QueryStat{}
}

func TestAskAnswers(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	code, out, body := f.ask(t, "bob", "dash", "signups", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	res := out["result"].(map[string]any)
	require.Equal(t, []any{map[string]any{"name": "channel", "type": "string"}, map[string]any{"name": "n", "type": "int"}}, res["columns"])
	rows := res["rows"].([]any)
	require.Len(t, rows, 3)
	require.Equal(t, "app", rows[0].([]any)[0])
	require.Equal(t, "Sign-ups per channel on one day.", out["description"])
	require.Equal(t, "Email channels only.", out["note"])
	require.Equal(t, map[string]any{"slug": "dash", "url": "https://dash.drop.example.com", "version": float64(1)}, out["drop"])
	at, err := time.Parse(time.RFC3339Nano, out["fetchedAt"].(string))
	require.NoError(t, err)
	require.True(t, at.Equal(f.now))
	require.Equal(t, true, out["complete"])
	require.NotContains(t, out, "leftOut")
	require.NotContains(t, body, "daily_signups", "never the statement")

	code, out, body = f.ask(t, "bob", "dash", "signups", `{"params":{"day":"2026-10-27"}}`)
	require.Equal(t, http.StatusOK, code, body)
	require.NotEqual(t, rows, out["result"].(map[string]any)["rows"], "another day's numbers")
	code, _, body = f.ask(t, "bob", "dash", "signups", ``)
	require.Equal(t, http.StatusOK, code, "no body is no parameters: "+body)
}

// Review Focus 1: whatever the reason an ask cannot be answered, the caller reads the same thing,
// so a name kept from an earlier search tells nothing about a drop they may not open.
func TestAskRefusesTheSameWay(t *testing.T) {
	f := askAPI(t)
	ctx := context.Background()
	f.publishQueries(t, "dash", signups+`  quiet:
    source: sales
    sql: SELECT count(*) AS n FROM marketing.daily_signups
  barred:
    source: sales
    sql: SELECT count(*) AS n FROM marketing.daily_signups WHERE channel = 'tv'
    listed: true
    description: TV sign-ups.
`)
	f.publishQueries(t, "hidden", signups)
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/hidden", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, http.StatusOK, rr.Code)
	f.publishQueries(t, "gone", signups)
	f.publishQueries(t, "gone", strings.Replace(signups, "    listed: true\n", "", 1))
	d, err := f.st.Drops().GetBySlug(ctx, "dash")
	require.NoError(t, err)
	require.NoError(t, f.st.Connectors().DenyListing(ctx, d.ID, "barred", "ADMIN", "Not for agents.", f.now))

	code, _, body := f.ask(t, "bob", "dash", "signups", `{}`)
	require.Equal(t, http.StatusOK, code, body)

	same := func(slug, name, why string) {
		t.Helper()
		code, out, body := f.ask(t, "bob", slug, name, `{}`)
		require.Equal(t, http.StatusNotFound, code, why+": "+body)
		require.Equal(t, "No such listed query", out["title"], why)
		require.Equal(t, "No listed query "+name+" on that drop, or no such drop that you may open; find_queries has those you may ask.", out["detail"], why)
		require.Equal(t, "/api/v1/drops/"+slug+"/queries/"+name+"/ask", out["instance"], why)
		require.Len(t, out, 5, why+": type, title, status, detail and instance, nothing that tells the cases apart")
	}
	same("nowhere", "signups", "no such drop")
	same("hidden", "signups", "a drop the caller may not open")
	same("dash", "never", "a name the live version does not have")
	same("dash", "quiet", "a query that is not listed")
	same("gone", "signups", "a query a newer version unlisted")
	same("dash", "barred", "a listing an admin denied")
	f.now = f.now.AddDate(1, 0, 0)
	same("dash", "signups", "an expired drop")
}

// Denying a listing takes the query from agents and leaves the page alone: its approval, which
// the page's route reads, is as it was.
func TestAskDeniedListingLeavesThePage(t *testing.T) {
	f := askAPI(t)
	ctx := context.Background()
	d := f.publishQueries(t, "dash", signups)
	require.NoError(t, f.st.Connectors().DenyListing(ctx, d.ID, "signups", "ADMIN", "", f.now))
	code, _, _ := f.ask(t, "alice", "dash", "signups", `{}`)
	require.Equal(t, http.StatusNotFound, code, "its owner too")
	sq, err := connector.Served(ctx, f.st, connector.ServedInput{Drop: d, DeployID: *d.CurrentDeployID, Name: "signups", VisitorID: "BOB"})
	require.NoError(t, err)
	require.Equal(t, store.QueryApproved, sq.State, "what the page's route serves by")
	require.NoError(t, f.st.Connectors().AllowListing(ctx, d.ID, "signups"))
	code, _, body := f.ask(t, "alice", "dash", "signups", `{}`)
	require.Equal(t, http.StatusOK, code, body)
}

func TestAskQueryStates(t *testing.T) {
	f := askAPI(t)
	ctx := context.Background()
	d := f.publishQueries(t, "dash", signups)
	sq, err := connector.Served(ctx, f.st, connector.ServedInput{Drop: d, DeployID: *d.CurrentDeployID, Name: "signups"})
	require.NoError(t, err)
	set := func(state, reason string) {
		t.Helper()
		require.NoError(t, f.st.Connectors().SetApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: sq.Source.ID, SQLHash: sq.Query.SQLHash,
			State: state, Reason: reason, DecidedBy: "ADMIN", DecidedAt: f.now}))
	}
	for state, want := range map[string]string{
		store.QueryPending: "Query signups is waiting for approval by an admin, so it cannot show data yet.",
		store.QueryDenied:  "An admin denied query signups. Reads too much.",
		store.QueryBlocked: "Query signups is blocked since its source's access changed.",
	} {
		set(state, "Reads too much.")
		code, out, body := f.ask(t, "bob", "dash", "signups", `{}`)
		require.Equal(t, http.StatusForbidden, code, state+": "+body)
		require.Equal(t, state, out["code"])
		if state == store.QueryBlocked {
			require.Equal(t, want, out["detail"], "why it is blocked names tables, which are the drop's managers' to read")
			continue
		}
		require.Equal(t, want, out["detail"])
	}
	set(store.QueryApproved, "")
	code, _, body := f.ask(t, "bob", "dash", "signups", `{}`)
	require.Equal(t, http.StatusOK, code, body)
}

func TestAskReplacedUnderTheSameName(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	_, first, _ := f.ask(t, "bob", "dash", "signups", `{}`)
	f.publishQueries(t, "dash", `queries:
  signups:
    source: sales
    sql: SELECT count(*) AS total FROM marketing.daily_signups
    listed: true
    description: Every sign-up there is.
`)
	code, out, body := f.ask(t, "bob", "dash", "signups", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "Every sign-up there is.", out["description"])
	require.Equal(t, "", out["note"], "the new version has no note")
	require.Equal(t, float64(2), out["drop"].(map[string]any)["version"])
	require.NotEqual(t, first["result"], out["result"], "the new statement's answer, not the old one's from the cache")
	require.Equal(t, []any{map[string]any{"name": "total", "type": "int"}}, out["result"].(map[string]any)["columns"])
}

func TestAskViewerParameters(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", `queries:
  me:
    source: sales
    sql: SELECT :viewer_email AS who FROM marketing.daily_signups LIMIT 1
    listed: true
    description: Who is asking.
`)
	for user, email := range map[string]string{"bob": "bob@example.com", "alice": "alice@example.com"} {
		code, out, body := f.ask(t, user, "dash", "me", `{}`)
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, []any{[]any{email}}, out["result"].(map[string]any)["rows"], "the caller's own address")
	}
	code, out, body := f.ask(t, "bob", "dash", "me", `{"params":{"viewer_email":"admin@example.com"}}`)
	require.Equal(t, http.StatusBadRequest, code, "nobody passes for somebody else: "+body)
	require.Equal(t, "bad_parameter", out["code"])
}

func TestAskBadParameter(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	for _, body := range []string{`{"params":{"day":"yesterday-ish"}}`, `{"params":{"day":["2026-10-26"]}}`, `{"params":{"day":{"is":"2026-10-26"}}}`} {
		code, out, raw := f.ask(t, "bob", "dash", "signups", body)
		require.Equal(t, http.StatusBadRequest, code, body+": "+raw)
		require.Equal(t, "bad_parameter", out["code"], body)
		require.Contains(t, out["detail"], "day", body)
	}
	for _, body := range []string{`{"params":`, `[]`, `{"params":"day"}`, `{"sql":"SELECT 1"}`, `{}}`, `{}]`, `{} {}`, `null`, `"params"`, `7`} {
		code, out, raw := f.ask(t, "bob", "dash", "signups", body)
		require.Equal(t, http.StatusBadRequest, code, body+": "+raw)
		require.Equal(t, "Invalid body", out["title"], body)
	}
	for _, body := range []string{`{"params":{"day":7}}`, `{"params":{"day":true}}`} {
		code, out, raw := f.ask(t, "bob", "dash", "signups", body)
		require.Equal(t, http.StatusBadRequest, code, body+": "+raw)
		require.Equal(t, "bad_parameter", out["code"], "a number or a boolean is read as its text, which is no date: "+body)
	}
	code, out, raw := f.ask(t, "bob", "dash", "signups", `{"params":{"day":"2026-10-26","extra":"x"}}`)
	require.Equal(t, http.StatusBadRequest, code, raw)
	require.Contains(t, out["detail"], "extra", "a name the query does not take is refused, as the page's route refuses it")
	code, _, raw = f.ask(t, "bob", "dash", "signups", `{"params":{"day":null}}`)
	require.Equal(t, http.StatusOK, code, "null is a parameter left out: "+raw)
}

func TestAskCountsApartFromRuns(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	for range 2 {
		code, _, body := f.ask(t, "bob", "dash", "signups", `{}`)
		require.Equal(t, http.StatusOK, code, body)
	}
	code, _, _ := f.ask(t, "bob", "dash", "signups", `{"params":{"day":"never"}}`)
	require.Equal(t, http.StatusBadRequest, code)
	code, _, _ = f.ask(t, "bob", "dash", "nothing", `{}`)
	require.Equal(t, http.StatusNotFound, code)
	st := f.asks7d(t, "dash", "signups")
	require.EqualValues(t, 3, st.Asks, "every ask that named a listed query the caller may ask, the refused one too")
	require.EqualValues(t, 0, st.AsksStopped)
	require.EqualValues(t, 1, st.Runs)
	require.EqualValues(t, 1, st.CacheHits)
}

func TestAskCutsALongAnswer(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", `queries:
  long:
    source: sales
    sql: SELECT a.day FROM marketing.daily_signups a CROSS JOIN marketing.daily_signups b ORDER BY a.day LIMIT 580
    listed: true
    description: Many days.
`)
	code, out, body := f.ask(t, "bob", "dash", "long", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Len(t, out["result"].(map[string]any)["rows"], 200)
	require.Equal(t, false, out["complete"])
	require.Equal(t, map[string]any{"rows": float64(380)}, out["leftOut"])
	hint, _ := out["hint"].(string)
	require.Contains(t, hint, "takes no parameters", "nothing to narrow by, and the hint says so")
	require.Contains(t, hint, "counts or totals")
	require.NotContains(t, hint, "narrower")
}

func TestAskCutHintNamesTheParametersThereAre(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", `queries:
  long:
    source: sales
    sql: SELECT a.day, :viewer_email AS who FROM marketing.daily_signups a CROSS JOIN marketing.daily_signups b WHERE a.day >= :from AND a.channel <> :skip ORDER BY a.day LIMIT 580
    params:
      from: { type: date, default: "2000-01-01" }
      skip: { type: string, default: none }
    listed: true
    description: Many days.
  short:
    source: sales
    sql: SELECT count(*) AS n FROM marketing.daily_signups
    listed: true
    description: How many.
`)
	code, out, body := f.ask(t, "bob", "dash", "long", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, false, out["complete"])
	hint, _ := out["hint"].(string)
	require.Contains(t, hint, "from and skip", "the parameters an asker may pass, and not the viewer's own")
	require.NotContains(t, hint, "viewer_email")
	require.Contains(t, hint, "counts or totals")

	code, out, body = f.ask(t, "bob", "dash", "short", `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, true, out["complete"])
	require.NotContains(t, out, "hint", "a whole answer has none")
}

func TestAskSwitchedOff(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	f.deps.Admin.ListedQueries = false
	f.h = New(f.deps)
	code, out, _ := f.ask(t, "alice", "dash", "signups", `{}`)
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, "Listed queries are off on this instance.", out["detail"], "what find answers too; the switch is the instance's own and tells nothing of a drop")
	code, out, _ = f.ask(t, "alice", "nowhere", "signups", `{}`)
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, "Listed queries are off on this instance.", out["detail"], "the same for a drop that is not there")
}

// The answer is cut by the size it is sent at: what an agent reads is what was measured. Marks
// that an encoder would escape for HTML, six bytes for one, are counted at that size, so the answer
// fits after the MCP server has written it again, and are sent as they are.
func TestAskSendsTheResultAsItWasMeasured(t *testing.T) {
	m := newMCPAPI(t, "token")
	m.deps.Admin.ListedQueries = true
	m.h = New(m.deps)
	m.connect(t, "admin")
	m.allow(t, "words")
	m.connect(t, "bob")
	listOn(t, m.fixture, "board", m.sourceID, lq{name: "text", description: "Words <marked> & more.", tool: "words"})
	m.srv.Words = strings.Repeat("<&>", 30000)

	rr, _ := m.do(t, call{method: "POST", path: "/api/v1/drops/board/queries/text/ask", user: "bob", body: `{}`, contentType: "application/json"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String()[:min(300, rr.Body.Len())])
	var got struct {
		Result      json.RawMessage  `json:"result"`
		Description string           `json:"description"`
		Complete    bool             `json:"complete"`
		LeftOut     map[string]int64 `json:"leftOut"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	var text string
	require.NoError(t, json.Unmarshal(got.Result, &text))
	escaped, err := json.Marshal(text)
	require.NoError(t, err)
	require.LessOrEqual(t, len(escaped), askMaxBytes, "the result as an escaping encoder writes it")
	require.Greater(t, len(escaped), askMaxBytes-8, "and nearly all that fits")
	require.Contains(t, string(got.Result), "<&>", "sent as it is")
	require.True(t, strings.HasPrefix(m.srv.Words, text))
	require.False(t, got.Complete)
	require.Equal(t, map[string]int64{"bytes": int64(len(m.srv.Words) - len(text))}, got.LeftOut)
	require.Equal(t, "Words <marked> & more.", got.Description)
	require.Less(t, rr.Body.Len(), askMaxBytes+1024, "the whole answer is the result and a little around it")
}
