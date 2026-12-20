package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/store"
)

// events returns every event record the fixture's logger wrote, newest last.
func events(buf *bytes.Buffer) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "event" {
			out = append(out, rec)
		}
	}
	return out
}

// eventFixture is a fixture whose API logger writes JSON into the returned buffer, so a test can read
// back the event lines a request produced.
func eventFixture(t *testing.T) (*fixture, *bytes.Buffer) {
	t.Helper()
	f := newFixture(t)
	var buf bytes.Buffer
	f.deps.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	// The admin routes emit through the admin service, so it writes to the same buffer. A copy, so
	// the fixture's own service keeps its logger.
	svc := *f.deps.Admin
	svc.Log = f.deps.Log
	f.deps.Admin = &svc
	// The full database limits, so an import is checked against real ones.
	lim := testDBLimits
	f.deps.Instance.Platform.DB = PlatformDBRepr{Enabled: true, Limits: &lim}
	f.h = New(f.deps)
	return f, &buf
}

// TestEveryWriteRouteEmitsOneEvent walks the route table. Every route that is not a GET is either
// driven here and seen to emit its event, or listed as exempt with the reason. A new write route that
// is in neither list fails, so nobody adds one without deciding.
func TestEveryWriteRouteEmitsOneEvent(t *testing.T) {
	f, buf := eventFixture(t)
	f.withAssets()
	f.withBrowserLinks()
	withConnectors(t, f)

	exempt := map[string]string{
		"likeDrop": "a reaction, not a change anyone asks about", "unlikeDrop": "same",
		"addReaction": "an emoji on a comment, not a change anyone asks about", "removeReaction": "same",
		"bookmarkDrop": "private to the member", "unbookmarkDrop": "same",
		"addComment": "content, listed on the drop itself", "editComment": "the author's own words, as writing them is", "markNotificationsRead": "private to the member", "updateMe": "a bio", "putAvatar": "a picture", "deleteAvatar": "same",
		"uploadWithTicket":       "runs createDrop or redeployDrop, whose drop.draft is its event; uploads_test checks it",
		"sendPlanFile":           "bytes for an open plan; commitPlan's event is the version's (plans_test checks it)",
		"sendPlanFiles":          "same",
		"testConnectorSource":    "signs in and reads the catalog; it changes nothing",
		"testConnectorFields":    "signs in with typed fields and reads the catalog; it stores nothing",
		"probeConnectorServer":   "asks an address how it signs members in; it stores nothing",
		"runQuery":               "a read; it is counted in the query stats, not the event log",
		"askListedQuery":         "a read, as the drop's page is; it is counted in the query stats, not the event log",
		"recheckConnectorSource": "its events are per query it blocks or restores (query.block, query.unblock), none when nothing changes",
	}
	drop := zipOf(t, map[string]string{"index.html": "<h1>hi</h1>"})
	// Later cases name ids that earlier answers carried: the draft to publish, the token to revoke,
	// the comment to delete.
	var revision string
	var draftID, tokenID, memberTokenID, commentID, resolveID, sourceID, decidePath, planID string
	cases := []struct {
		op     string
		setup  func() // runs before the buffer is reset, so its own writes are not counted
		call   func() call
		event  string
		target func() string
		keep   func(out map[string]any)
	}{
		{op: "createDrop", call: func() call {
			return call{method: "POST", path: "/api/v1/drops?type=site&slug=ev-one", user: "alice", body: drop, contentType: "application/zip"}
		}, event: "drop.create", target: func() string { return "ev-one" }},
		{op: "redeployDrop", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/deploys?publish=false", user: "alice", body: drop, contentType: "application/zip"}
		}, event: "drop.draft", target: func() string { return "ev-one" },
			keep: func(out map[string]any) { draftID = out["deploy"].(map[string]any)["id"].(string) }},
		{op: "createUploadTicket", call: func() call {
			return call{method: "POST", path: "/api/v1/upload-tickets", user: "alice", body: `{"slug":"ev-one"}`}
		}, event: "upload.ticket.create", target: func() string { return "ev-one" }},
		{op: "createBrowserLink", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/browser-links", user: "alice", body: `{"version": 2}`}
		}, event: "drop.link.create", target: func() string { return "ev-one" }},
		{op: "publishVersion", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/deploys/" + draftID + "/publish", user: "alice", contentType: publishContentType}
		}, event: "drop.publish", target: func() string { return "ev-one" }},
		{op: "updateDrop", call: func() call {
			return call{method: "PATCH", path: "/api/v1/drops/ev-one", user: "alice", body: `{"retention":"forever"}`}
		}, event: "drop.retention", target: func() string { return "ev-one" }},
		{op: "addPerson", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/people", user: "alice", body: `{"email":"c@example.com"}`}
		}, event: "grant.add", target: func() string { return "c@example.com" }},
		{op: "removePerson", call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/people/C@Example.com", user: "alice"}
		}, event: "grant.remove", target: func() string { return "c@example.com" }},
		{op: "deleteComment", setup: func() {
			rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/ev-one/comments", user: "bob", body: `{"body":"hi"}`})
			require.Equal(t, 201, rr.Code, rr.Body.String())
			commentID = out["id"].(string)
		}, call: func() call {
			// An admin, the one who may delete someone else's comment.
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/comments/" + commentID, user: "admin"}
		}, event: "comment.delete", target: func() string { return commentID }},
		{op: "resolveComment", setup: func() {
			rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/ev-one/comments", user: "bob", body: `{"body":"fix","changeRequest":true}`})
			require.Equal(t, 201, rr.Code, rr.Body.String())
			resolveID = out["id"].(string)
		}, call: func() call {
			return call{method: "PUT", path: "/api/v1/drops/ev-one/comments/" + resolveID + "/resolved", user: "alice", contentType: "application/json"}
		}, event: "comment.resolve", target: func() string { return resolveID }},
		{op: "reopenComment", call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/comments/" + resolveID + "/resolved", user: "alice"}
		}, event: "comment.reopen", target: func() string { return resolveID }},
		{op: "createToken", call: func() call {
			return call{method: "POST", path: "/api/v1/tokens", user: "alice", body: `{"name":"t"}`}
		}, event: "token.create", target: func() string { return tokenID },
			keep: func(out map[string]any) { tokenID = out["id"].(string) }},
		{op: "deleteToken", call: func() call {
			return call{method: "DELETE", path: "/api/v1/tokens/" + tokenID, user: "alice"}
		}, event: "token.revoke", target: func() string { return tokenID }},
		// An admin revoking a token of Bob's, which deleteToken cannot: the event names the admin.
		{op: "revokeMemberToken", setup: func() {
			rr, out := f.do(t, call{method: "POST", path: "/api/v1/tokens", user: "bob", body: `{"name":"b"}`})
			require.Equal(t, 201, rr.Code, rr.Body.String())
			memberTokenID = out["id"].(string)
		}, call: func() call {
			return call{method: "DELETE", path: "/api/v1/admin/tokens/" + memberTokenID, user: "admin"}
		}, event: "token.revoke", target: func() string { return memberTokenID }},
		{op: "updateUser", call: func() call {
			return call{method: "PATCH", path: "/api/v1/admin/users/BOB", user: "admin", body: `{"disabled":true}`}
		}, event: "user.disable", target: func() string { return "BOB" }},
		// The drop goes to Bob and every drop of Bob's comes back, so Alice owns it again for the delete.
		{op: "transferDrop", call: func() call {
			return call{method: "POST", path: "/api/v1/admin/drops/ev-one/transfer", user: "admin", body: `{"email":"bob@example.com"}`}
		}, event: "drop.transfer", target: func() string { return "ev-one" }},
		{op: "transferAllDrops", call: func() call {
			return call{method: "POST", path: "/api/v1/admin/users/BOB/transfer", user: "admin", body: `{"to":"ALICE"}`}
		}, event: "drop.transfer", target: func() string { return "ev-one" }},
		{op: "importCollection", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/db/votes/import", user: "alice", body: `{"id":"a"}`, contentType: "application/x-ndjson"}
		}, event: "drop.db.import", target: func() string { return "ev-one" }},
		// Its own document, so the row does not depend on the import row before it.
		{op: "deleteDocuments", setup: func() { f.seedDocs(t, "ev-one", "gone", 1) }, call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/db/gone/docs", user: "alice", body: `{"ids":["gone-0"]}`}
		}, event: "drop.db.delete", target: func() string { return "ev-one" }},
		{op: "wipeCollection", call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/db/votes", user: "alice"}
		}, event: "drop.db.wipe", target: func() string { return "ev-one" }},
		{op: "shareCollection", call: func() call {
			return call{method: "PUT", path: "/api/v1/drops/ev-one/db/items/shared", user: "alice", contentType: "application/json"}
		}, event: "drop.db.share", target: func() string { return "ev-one" }},
		{op: "unshareCollection", call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/db/items/shared", user: "alice"}
		}, event: "drop.db.unshare", target: func() string { return "ev-one" }},
		{op: "deleteDropAsset", setup: func() { f.seedAsset(t, "ev-one", "01EVFILEEVFILEEVFILEEVFILE", "ALICE", 3, f.now) }, call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one/assets/01EVFILEEVFILEEVFILEEVFILE", user: "alice"}
		}, event: "drop.asset.delete", target: func() string { return "ev-one" }},
		{op: "createConnectorSource", call: func() call {
			return call{method: "POST", path: "/api/v1/admin/connectors", user: "admin", body: sourceBody(t, "ev-src", nil), contentType: "application/json"}
		}, event: "connector.source.create", target: func() string { return "ev-src" },
			keep: func(out map[string]any) { sourceID = out["id"].(string) }},
		{op: "updateConnectorSource", call: func() call {
			return call{method: "PATCH", path: "/api/v1/admin/connectors/" + sourceID, user: "admin", body: `{"maxRows":50}`, contentType: "application/json"}
		}, event: "connector.source.update", target: func() string { return "ev-src" }},
		{op: "connectSource", setup: func() { withMCPSource(t, f, "ev-mcp", "token") }, call: func() call {
			return call{method: "POST", path: "/api/v1/connections/ev-mcp/connect", user: "alice", body: `{"token":"tok-alice"}`, contentType: "application/json"}
		}, event: "connector.connection.create", target: func() string { return "ev-mcp" }},
		{op: "disconnectSource", call: func() call {
			return call{method: "DELETE", path: "/api/v1/connections/ev-mcp", user: "alice"}
		}, event: "connector.connection.delete", target: func() string { return "ev-mcp" }},
		{op: "approveQuery", setup: func() {
			sourceID2, hash2 := connectorDrop(t, f, "alice@example.com", store.QueryPending)
			d, err := f.st.Drops().GetBySlug(context.Background(), "dash")
			require.NoError(t, err)
			decidePath = "/api/v1/admin/queries/" + d.ID + "/" + sourceID2 + "/" + hash2
		}, call: func() call {
			return call{method: "POST", path: decidePath + "/approve", user: "admin", body: "{}", contentType: "application/json"}
		}, event: "query.approve", target: func() string { return "dash" }},
		{op: "setQueryNote", call: func() call {
			return call{method: "PUT", path: decidePath + "/note", user: "admin", body: `{"note":"why"}`, contentType: "application/json"}
		}, event: "query.note", target: func() string { return "dash" }},
		{op: "denyQuery", call: func() call {
			return call{method: "POST", path: decidePath + "/deny", user: "admin", body: `{"reason":"no"}`, contentType: "application/json"}
		}, event: "query.deny", target: func() string { return "dash" }},
		{op: "denyListing", setup: func() {
			f.deps.Admin.ListedQueries = true
			f.h = New(f.deps)
		}, call: func() call {
			return call{method: "PUT", path: "/api/v1/admin/drops/dash/queries/q/listing-denial", user: "admin", body: `{"reason":"no"}`, contentType: "application/json"}
		}, event: "query.listing.deny", target: func() string { return "dash" }},
		{op: "allowListing", call: func() call {
			return call{method: "DELETE", path: "/api/v1/admin/drops/dash/queries/q/listing-denial", user: "admin"}
		}, event: "query.listing.allow", target: func() string { return "dash" }},
		{op: "deleteConnectorSource", call: func() call {
			return call{method: "DELETE", path: "/api/v1/admin/connectors/" + sourceID, user: "admin"}
		}, event: "connector.source.delete", target: func() string { return "ev-src" }},
		{op: "commitPlan", setup: func() {
			planID = f.planFor(t, "alice", "ev-one", "<p>planned</p>")
		}, call: func() call {
			return call{method: "POST", path: "/api/v1/deploys/" + planID + "/commit", user: "alice", contentType: "application/json"}
		}, event: "drop.draft", target: func() string { return "ev-one" }},
		{op: "abandonPlan", setup: func() {
			planID = f.planFor(t, "alice", "ev-one", "<p>abandoned</p>")
		}, call: func() call {
			return call{method: "DELETE", path: "/api/v1/deploys/" + planID, user: "alice"}
		}, event: "drop.plan.abandon", target: func() string { return "ev-one" }},
		{op: "archiveDrop", setup: func() {
			_, d := f.do(t, call{method: "GET", path: "/api/v1/drops/ev-one", user: "alice"})
			revision = d["archiveRevision"].(string)
		}, call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/archive", user: "alice", body: `{"revision":"` + revision + `"}`}
		}, keep: func(d map[string]any) { revision = d["archiveRevision"].(string) }, event: "drop.archive", target: func() string { return "ev-one" }},
		{op: "restoreDrop", call: func() call {
			return call{method: "POST", path: "/api/v1/drops/ev-one/restore", user: "alice", body: `{"revision":"` + revision + `"}`}
		}, event: "drop.restore", target: func() string { return "ev-one" }},
		{op: "setDropOwner", setup: func() {
			f.deployDrop(t, "alice", "ev-owner")
			_, d := f.do(t, call{method: "GET", path: "/api/v1/drops/ev-owner", user: "admin"})
			revision = d["archiveRevision"].(string)
		}, call: func() call {
			return call{method: "PUT", path: "/api/v1/admin/drops/ev-owner/owner", user: "admin", body: `{"email":"bob@example.com","revision":"` + revision + `"}`}
		}, keep: func(d map[string]any) { revision = d["archiveRevision"].(string) }, event: "drop.transfer", target: func() string { return "ev-owner" }},
		{op: "setDropRetention", call: func() call {
			return call{method: "PUT", path: "/api/v1/admin/drops/ev-owner/retention", user: "admin", body: `{"retention":"1d","revision":"` + revision + `"}`}
		}, keep: func(d map[string]any) { revision = d["archiveRevision"].(string) }, event: "drop.retention", target: func() string { return "ev-owner" }},
		{op: "adminDeleteDrop", call: func() call {
			return call{method: "DELETE", path: "/api/v1/admin/drops/ev-owner?revision=" + revision, user: "admin"}
		}, event: "admin.force_delete", target: func() string { return "ev-owner" }},
		{op: "deleteArchivedDrop", setup: func() {
			f.deployDrop(t, "alice", "ev-archived")
			_, d := f.do(t, call{method: "GET", path: "/api/v1/drops/ev-archived", user: "alice"})
			_, ar := f.do(t, call{method: "POST", path: "/api/v1/drops/ev-archived/archive", user: "alice", body: `{"revision":"` + d["archiveRevision"].(string) + `"}`})
			revision = ar["archiveRevision"].(string)
		}, call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-archived/archive?revision=" + revision, user: "alice"}
		}, event: "drop.delete", target: func() string { return "ev-archived" }},
		{op: "deleteDrop", call: func() call {
			return call{method: "DELETE", path: "/api/v1/drops/ev-one", user: "alice"}
		}, event: "drop.delete", target: func() string { return "ev-one" }},
	}
	covered := map[string]bool{}
	for _, c := range cases {
		if c.setup != nil {
			c.setup()
		}
		buf.Reset()
		cl := c.call()
		rr, out := f.do(t, cl)
		require.Less(t, rr.Code, 300, "%s: %s", c.op, rr.Body.String())
		if c.keep != nil {
			c.keep(out)
		}
		// The event fires on the answer, not on the finished deploy, so it is already in the buffer.
		// The wait is for the next case: a second upload, a publish and a delete all refuse a drop
		// that still has a pending deploy.
		f.svc.Wait()
		got := events(buf)
		require.Len(t, got, 1, "%s emitted %d events", c.op, len(got))
		require.Equal(t, c.event, got[0]["event"], c.op)
		require.Equal(t, "user", got[0]["actor_kind"], c.op)
		require.Equal(t, f.users[cl.user].UserID, got[0]["actor"], c.op)
		require.Equal(t, "web", got[0]["source"], c.op)
		require.Equal(t, c.target(), got[0]["target"], c.op)
		require.NotEmpty(t, got[0]["target_kind"], c.op)
		require.NotEmpty(t, got[0]["ip"], c.op)
		// A drop's events name the drop and carry its type (design 2026-10-02 section 4.8).
		if strings.HasPrefix(c.event, "drop.") {
			require.Equal(t, "drop", got[0]["target_kind"], c.op)
			details, _ := got[0]["details"].(map[string]any)
			require.Equal(t, "site", details["type"], c.op)
		}
		covered[c.op] = true
	}
	for _, rt := range f.h.(*routedHandler).routes {
		if rt.method == "GET" {
			continue
		}
		if _, ok := exempt[rt.operationID]; ok {
			continue
		}
		require.True(t, covered[rt.operationID], "write route %s is neither covered nor exempt", rt.operationID)
	}
}

func TestPatchDropEmitsOneEventPerFieldWrite(t *testing.T) {
	f, buf := eventFixture(t)
	f.deployDrop(t, "alice", "ev-two")
	buf.Reset()

	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/ev-two", user: "alice", body: `{"slug":"ev-three","visibility":"restricted","retention":"forever"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	got := events(buf)
	require.Len(t, got, 3)
	require.Equal(t, "drop.rename", got[0]["event"])
	require.Equal(t, "ev-three", got[0]["target"])
	require.Equal(t, map[string]any{"type": "site", "from": "ev-two", "to": "ev-three"}, got[0]["details"])
	require.Equal(t, "drop.visibility", got[1]["event"])
	require.Equal(t, "ev-three", got[1]["target"])
	require.Equal(t, map[string]any{"type": "site", "from": "public", "to": "restricted"}, got[1]["details"])
	require.Equal(t, "drop.retention", got[2]["event"])
	require.Equal(t, map[string]any{"type": "site", "from": "30d", "to": "forever"}, got[2]["details"])

	// A field sent at the value the drop already has is still written, so it is still an event. The
	// slug is the exception because it is not written: a rename to the current name is skipped.
	buf.Reset()
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/ev-three", user: "alice", body: `{"slug":"ev-three","visibility":"restricted","retention":"forever"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	got = events(buf)
	require.Len(t, got, 2)
	require.Equal(t, "drop.visibility", got[0]["event"])
	require.Equal(t, map[string]any{"type": "site", "from": "restricted", "to": "restricted"}, got[0]["details"])
	require.Equal(t, "drop.retention", got[1]["event"])
	require.Equal(t, map[string]any{"type": "site", "from": "forever", "to": "forever"}, got[1]["details"])

	// And back from forever to a number of days, which is the direction the old word could hide in.
	buf.Reset()
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/ev-three", user: "alice", body: `{"retention":"7d"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	got = events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "drop.retention", got[0]["event"])
	require.Equal(t, map[string]any{"type": "site", "from": "forever", "to": "7d"}, got[0]["details"])
}

func TestDeleteCommentByAnotherEmitsAndByAuthorDoesNot(t *testing.T) {
	f, buf := eventFixture(t)
	f.deployDrop(t, "alice", "ev-c")
	_, c := f.do(t, call{method: "POST", path: "/api/v1/drops/ev-c/comments", user: "bob", body: `{"body":"hi"}`})
	buf.Reset()
	rr, _ := f.do(t, call{method: "DELETE", path: "/api/v1/drops/ev-c/comments/" + c["id"].(string), user: "bob"})
	require.Equal(t, 204, rr.Code, rr.Body.String())
	require.Empty(t, events(buf), "an author deleting their own comment is not an event")

	_, c = f.do(t, call{method: "POST", path: "/api/v1/drops/ev-c/comments", user: "bob", body: `{"body":"again"}`})
	buf.Reset()
	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/drops/ev-c/comments/" + c["id"].(string), user: "admin"})
	require.Equal(t, 204, rr.Code, rr.Body.String())
	got := events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "comment.delete", got[0]["event"])
	require.Equal(t, "comment", got[0]["target_kind"])
	require.Equal(t, map[string]any{"author": "BOB", "drop": "ev-c"}, got[0]["details"])
}

func TestPublishVersionEventNamesTheDeployAndItsVersion(t *testing.T) {
	f, buf := eventFixture(t)
	first := f.deployDrop(t, "alice", "ev-p")
	// A published redeploy is drop.deploy; the walk's redeploy is a draft.
	buf.Reset()
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/ev-p/deploys", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "two"}), contentType: "application/zip"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	f.svc.Wait()
	got := events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "drop.deploy", got[0]["event"])
	require.Equal(t, map[string]any{"type": "site", "deploy": out["deploy"].(map[string]any)["id"], "version": float64(2), "via": "zip"}, got[0]["details"])
	buf.Reset()

	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/ev-p/deploys/" + first + "/publish", user: "alice", contentType: publishContentType})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	got = events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "drop.publish", got[0]["event"])
	require.Equal(t, map[string]any{"type": "site", "deploy": first, "version": float64(1), "root": first}, got[0]["details"], "a version that was live is its own root")

	// A refused publish writes nothing, so it says nothing: one already live, an id that does not
	// exist, and a deploy of a drop the caller does not name.
	buf.Reset()
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/ev-p/deploys/" + first + "/publish", user: "alice", contentType: publishContentType})
	require.Equal(t, 409, rr.Code, rr.Body.String())
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/ev-p/deploys/NOPE/publish", user: "alice", contentType: publishContentType})
	require.Equal(t, 404, rr.Code, rr.Body.String())
	require.Empty(t, events(buf))
	other := f.deployDrop(t, "alice", "ev-q")
	buf.Reset()
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/ev-p/deploys/" + other + "/publish", user: "alice", contentType: publishContentType})
	require.Equal(t, 404, rr.Code, rr.Body.String())
	require.Empty(t, events(buf))
}

func TestDeleteTokenEventOnlyWhenATokenWasRevoked(t *testing.T) {
	f, buf := eventFixture(t)
	_, tok := f.do(t, call{method: "POST", path: "/api/v1/tokens", user: "alice", body: `{"name":"ci"}`})
	id := tok["id"].(string)

	// Bob cannot revoke Alice's token: a 404 and no event.
	buf.Reset()
	rr, _ := f.do(t, call{method: "DELETE", path: "/api/v1/tokens/" + id, user: "bob"})
	require.Equal(t, 404, rr.Code, rr.Body.String())
	require.Empty(t, events(buf))

	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/tokens/" + id, user: "alice"})
	require.Equal(t, 204, rr.Code, rr.Body.String())
	got := events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "token.revoke", got[0]["event"])
	require.Equal(t, "token", got[0]["target_kind"])
	require.Equal(t, id, got[0]["target"])
	require.Equal(t, "ALICE", got[0]["actor"])
}

func TestUpdateUserEmitsOnlyOnAChange(t *testing.T) {
	f, buf := eventFixture(t)
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/admin/users/BOB", user: "admin", body: `{"disabled":false}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	require.Empty(t, events(buf), "enabling an enabled user changes nothing")

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/admin/users/BOB", user: "admin", body: `{"disabled":true}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/admin/users/BOB", user: "admin", body: `{"disabled":true}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/admin/users/BOB", user: "admin", body: `{"disabled":false}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	got := events(buf)
	require.Len(t, got, 2)
	require.Equal(t, "user.disable", got[0]["event"])
	require.Equal(t, "user.enable", got[1]["event"])
	for _, e := range got {
		require.Equal(t, "user", e["target_kind"])
		require.Equal(t, "BOB", e["target"])
		require.Equal(t, "ADMIN", e["actor"])
		require.Equal(t, map[string]any{"email": "bob@example.com"}, e["details"])
	}
}

func TestClientSource(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	require.Equal(t, obs.SourceWeb, clientSource(r, auth.Principal{Kind: auth.KindSession}))
	require.Equal(t, obs.SourceAPI, clientSource(r, auth.Principal{Kind: auth.KindToken}))
	r.Header.Set(ClientHeader, MCPClientPrefix+"1.0.0")
	require.Equal(t, obs.SourceMCP, clientSource(r, auth.Principal{Kind: auth.KindToken}))
	require.Equal(t, obs.SourceWeb, clientSource(r, auth.Principal{Kind: auth.KindSession}), "a session cannot claim mcp")
}

// The MCP server is a token client that names itself in ClientHeader, and its deploys say mcp. The
// token requests carry a real Authorization header and no Origin, which is what the in-process client
// sends: without the header the CSRF gate would refuse them before the handler ever read the source.
func TestABearerRequestNamingTheMCPClientRecordsTheMCPSource(t *testing.T) {
	f := newFixture(t)
	drop := zipOf(t, map[string]string{"index.html": "x"})
	f.users["agent"] = &auth.Principal{UserID: "ALICE", Email: "alice@example.com", Name: "Alice", Kind: auth.KindToken}
	bearer := func(client string) map[string]string {
		return map[string]string{"Authorization": "Bearer odp_test", ClientHeader: client}
	}

	rr, out := f.doWithHeaders(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=from-mcp", user: "agent", body: drop, contentType: "application/zip", noOrigin: true},
		bearer(MCPClientPrefix+"1.0.0"))
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "mcp", out["deploy"].(map[string]any)["source"])

	rr, out = f.doWithHeaders(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=from-api", user: "agent", body: drop, contentType: "application/zip", noOrigin: true},
		bearer("something-else/1"))
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "api", out["deploy"].(map[string]any)["source"], "an unknown client is a plain api caller")

	rr, out = f.doWithHeaders(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=from-web", user: "alice", body: drop, contentType: "application/zip"},
		map[string]string{ClientHeader: MCPClientPrefix + "1.0.0"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "web", out["deploy"].(map[string]any)["source"], "a session cannot claim to be the MCP server")
}

func TestEventForUpload(t *testing.T) {
	require.Equal(t, "drop.draft", eventForUpload(true, true))
	require.Equal(t, "drop.draft", eventForUpload(true, false))
	require.Equal(t, "drop.create", eventForUpload(false, true))
	require.Equal(t, "drop.deploy", eventForUpload(false, false))
}

// An admin deleting a drop they do not own is admin.force_delete, the event the toolbox's delete
// emits, and not drop.delete as well: one write, one line. An admin deleting their own drop is the
// owner's delete.
func TestAdminDeleteOfAnotherMembersDropIsAForceDelete(t *testing.T) {
	f, buf := eventFixture(t)
	f.deployDrop(t, "alice", "ev-f")
	f.deployDrop(t, "admin", "ev-g")
	buf.Reset()

	rr, _ := f.do(t, call{method: "DELETE", path: "/api/v1/drops/ev-f", user: "admin"})
	require.Equal(t, 204, rr.Code, rr.Body.String())
	got := events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "admin.force_delete", got[0]["event"])
	require.Equal(t, "ADMIN", got[0]["actor"])
	require.Equal(t, "web", got[0]["source"])
	require.Equal(t, "ev-f", got[0]["target"])
	require.Equal(t, map[string]any{"type": "site", "owner": "ALICE"}, got[0]["details"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/ev-f", user: "alice"})
	require.Equal(t, 404, rr.Code, "the drop is gone")

	buf.Reset()
	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/drops/ev-g", user: "admin"})
	require.Equal(t, 204, rr.Code, rr.Body.String())
	got = events(buf)
	require.Len(t, got, 1)
	require.Equal(t, "drop.delete", got[0]["event"])
}
