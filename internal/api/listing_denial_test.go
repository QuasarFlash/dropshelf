package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const denial = "/api/v1/admin/drops/dash/queries/signups/listing-denial"

// queryOf is one query of a drop as its managers read it.
func (f *fixture) queryOf(t *testing.T, user, slug, name string) map[string]any {
	t.Helper()
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/" + slug + "/queries", user: user})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	for _, q := range out["queries"].([]any) {
		if q := q.(map[string]any); q["name"] == name {
			return q
		}
	}
	t.Fatalf("no query %s on %s", name, slug)
	return nil
}

// approvalOf is one line of the admins' Queries list.
func (f *fixture) approvalOf(t *testing.T, name string) map[string]any {
	t.Helper()
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/admin/queries", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	for _, q := range out["items"].([]any) {
		if q := q.(map[string]any); q["name"] == name {
			return q
		}
	}
	t.Fatalf("no approval %s", name)
	return nil
}

func TestListingDenialByAnAdmin(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups+`  quiet:
    source: sales
    sql: SELECT count(*) AS n FROM marketing.daily_signups
`)
	listing := map[string]any{"name": "signups", "description": "Sign-ups per channel on one day.", "note": "Email channels only.", "denied": false}
	require.Equal(t, listing, f.queryOf(t, "alice", "dash", "signups")["listing"], "what the drop's managers read")
	require.Equal(t, listing, f.approvalOf(t, "signups")["listing"], "and the admins")
	require.NotContains(t, f.queryOf(t, "alice", "dash", "quiet"), "listing", "a query that is not listed has none")
	require.NotContains(t, f.approvalOf(t, "quiet"), "listing")

	rr, _ := f.do(t, call{method: "PUT", path: denial, user: "admin", body: `{"reason":"  Not for agents yet.  "}`, contentType: "application/json"})
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
	listing["denied"], listing["deniedReason"] = true, "Not for agents yet."
	require.Equal(t, listing, f.queryOf(t, "alice", "dash", "signups")["listing"], "its owner sees that it is stopped, and why")
	require.Equal(t, listing, f.approvalOf(t, "signups")["listing"])
	require.Equal(t, "approved", f.queryOf(t, "alice", "dash", "signups")["state"], "the query itself is as it was")
	_, ms, _ := f.find(t, "bob", "sign-ups", "")
	require.Empty(t, ms, "no longer found")
	code, _, _ := f.ask(t, "bob", "dash", "signups", `{}`)
	require.Equal(t, http.StatusNotFound, code, "nor asked")

	rr, _ = f.do(t, call{method: "PUT", path: denial, user: "admin", body: `{}`, contentType: "application/json"})
	require.Equal(t, http.StatusNoContent, rr.Code, "again, with no reason, replaces it")
	require.Equal(t, map[string]any{"name": "signups", "description": "Sign-ups per channel on one day.", "note": "Email channels only.", "denied": true}, f.queryOf(t, "alice", "dash", "signups")["listing"])

	rr, _ = f.do(t, call{method: "DELETE", path: denial, user: "admin"})
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
	_, ms, _ = f.find(t, "bob", "sign-ups", "")
	require.Len(t, ms, 1, "found again")
	require.Equal(t, false, f.queryOf(t, "alice", "dash", "signups")["listing"].(map[string]any)["denied"])
	rr, _ = f.do(t, call{method: "DELETE", path: denial, user: "admin"})
	require.Equal(t, http.StatusNoContent, rr.Code, "allowing what is allowed changes nothing")
}

func TestListingDenialRefusals(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	for _, user := range []string{"alice", "bob"} {
		rr, _ := f.do(t, call{method: "PUT", path: denial, user: user, body: `{}`, contentType: "application/json"})
		require.Equal(t, http.StatusForbidden, rr.Code, "%s: admins only, the drop's owner included", user)
		rr, _ = f.do(t, call{method: "DELETE", path: denial, user: user})
		require.Equal(t, http.StatusForbidden, rr.Code, user)
	}
	_, ms, _ := f.find(t, "bob", "sign-ups", "")
	require.Len(t, ms, 1, "nothing was denied")

	for _, path := range []string{"/api/v1/admin/drops/nowhere/queries/signups/listing-denial", "/api/v1/admin/drops/dash/queries/never/listing-denial"} {
		rr, _ := f.do(t, call{method: "PUT", path: path, user: "admin", body: `{}`, contentType: "application/json"})
		require.Equal(t, http.StatusNotFound, rr.Code, path)
	}
	rr, out := f.do(t, call{method: "PUT", path: denial, user: "admin", body: `{"reason":"` + strings.Repeat("x", 501) + `"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, out["detail"], "500")
	rr, _ = f.do(t, call{method: "PUT", path: denial, user: "admin", body: `{"why":"x"}`, contentType: "application/json"})
	require.Equal(t, http.StatusBadRequest, rr.Code, "an unknown field")
	for _, body := range []string{``, `null`, `[]`, `{}garbage`, `{"reason":"a"}{"reason":"b"}`, `{"reason":3}`, `{}}`, `{}]`, `{} ,`,
		`{}` + strings.Repeat(" ", 5000) + `}`, `{"reason":"a"}` + strings.Repeat(" ", 5000)} {
		rr, _ = f.do(t, call{method: "PUT", path: denial, user: "admin", body: body, contentType: "application/json"})
		require.Equal(t, http.StatusBadRequest, rr.Code, "body %q", body)
	}
	_, ms, _ = f.find(t, "bob", "sign-ups", "")
	require.Len(t, ms, 1, "a refused request denies nothing")

	f.deps.Admin.ListedQueries = false
	f.h = New(f.deps)
	rr, _ = f.do(t, call{method: "PUT", path: denial, user: "admin", body: `{}`, contentType: "application/json"})
	require.Equal(t, http.StatusNotFound, rr.Code, "listed queries off")
}

func TestListingAsksAreCountedForTheOwnerAndTheAdmins(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	for range 3 {
		code, _, body := f.ask(t, "bob", "dash", "signups", `{}`)
		require.Equal(t, http.StatusOK, code, body)
	}
	f.deps.Admin.Connectors.Flush(t.Context())
	runs := f.queryOf(t, "alice", "dash", "signups")["runs7d"].(map[string]any)
	require.EqualValues(t, 3, runs["asks"])
	require.EqualValues(t, 0, runs["asksStopped"])
	require.EqualValues(t, 1, runs["runs"])
	stats := f.approvalOf(t, "signups")["stats7d"].(map[string]any)
	require.EqualValues(t, 3, stats["asks"])
	require.EqualValues(t, 0, stats["asksStopped"])
}

// A query keeps its decision when it is renamed, so the admins' row carries the name it first had.
// The listing is addressed by the name the live version gives it.
func TestListingDenialFollowsARename(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	f.publishQueries(t, "dash", strings.Replace(signups, "  signups:", "  joined:", 1)+`  signups:
    source: sales
    listed: true
    description: Sign-ups counted.
    sql: SELECT count(*) AS n FROM marketing.daily_signups
`)
	rows := map[string]string{}
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/admin/queries", user: "admin"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	for _, q := range out["items"].([]any) {
		l := q.(map[string]any)["listing"].(map[string]any)
		rows[l["description"].(string)] = l["name"].(string)
	}
	require.Equal(t, map[string]string{"Sign-ups per channel on one day.": "joined", "Sign-ups counted.": "signups"}, rows)

	rr, _ = f.do(t, call{method: "PUT", path: "/api/v1/admin/drops/dash/queries/joined/listing-denial", user: "admin", body: `{}`, contentType: "application/json"})
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
	require.Equal(t, true, f.queryOf(t, "alice", "dash", "joined")["listing"].(map[string]any)["denied"])
	require.Equal(t, false, f.queryOf(t, "alice", "dash", "signups")["listing"].(map[string]any)["denied"], "the query that took the old name is not the one denied")
}

// With listed queries switched off nothing is offered to agents, so no list says a query is.
func TestListingIsNotReportedWhenListedQueriesAreOff(t *testing.T) {
	f := askAPI(t)
	f.publishQueries(t, "dash", signups)
	require.Contains(t, f.queryOf(t, "alice", "dash", "signups"), "listing")
	f.deps.Admin.ListedQueries = false
	f.h = New(f.deps)
	require.NotContains(t, f.queryOf(t, "alice", "dash", "signups"), "listing")
	require.NotContains(t, f.approvalOf(t, "signups"), "listing")
}
