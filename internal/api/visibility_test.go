package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/store"
)

func TestVisibilityGatesEveryRead(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "secret")

	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "bob"})
	require.Equal(t, 404, rr.Code, "a private drop is an unknown name to a stranger")
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "alice"})
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "restricted", out["visibility"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "admin"})
	require.Equal(t, 200, rr.Code, "admins see everything")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "bob", body: `{"retention":"forever"}`})
	require.Equal(t, 404, rr.Code, "management of an invisible drop is 404 too, not 403")

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "bob"})
	require.Equal(t, 404, rr.Code, "restricted without a grant is still unknown")

	rr, out = f.do(t, call{method: "POST", path: "/api/v1/drops/secret/people", user: "alice", body: `{"email":"Bob@Example.com"}`})
	require.Equal(t, 201, rr.Code, rr.Body.String())
	require.Equal(t, "bob@example.com", out["email"], "stored canonical")
	require.Equal(t, "BOB", out["user"].(map[string]any)["id"], "a known address resolves at once")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "bob"})
	require.Equal(t, 200, rr.Code, "a grantee sees the drop")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "bob", body: `{"retention":"forever"}`})
	require.Equal(t, 403, rr.Code, "sight is not management")
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret/people", user: "bob"})
	require.Equal(t, 403, rr.Code, "the viewer list is the manager's")

	rr, out = f.do(t, call{method: "POST", path: "/api/v1/drops/secret/people", user: "alice", body: `{"email":"nobody-yet@example.com"}`})
	require.Equal(t, 201, rr.Code)
	require.Nil(t, out["user"], "an address with no account is stored unresolved")
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/secret/people", user: "alice", body: `{"email":"bob@example.com"}`})
	require.Equal(t, 200, rr.Code, "twice is an update")
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops/secret/people", user: "alice", body: `{"email":"not an address"}`})
	require.Equal(t, 400, rr.Code)

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/secret/people", user: "alice"})
	require.Equal(t, 200, rr.Code)
	require.Len(t, out["items"].([]any), 2)

	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/drops/secret/people/bob%40example.com", user: "alice"})
	require.Equal(t, 204, rr.Code)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "bob"})
	require.Equal(t, 404, rr.Code, "removal is immediate")
	rr, _ = f.do(t, call{method: "DELETE", path: "/api/v1/drops/secret/people/bob%40example.com", user: "alice"})
	require.Equal(t, 404, rr.Code)

	// Removal took the one address it was given, not the drop's list: the other grant is still there.
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/secret/people", user: "alice"})
	require.Equal(t, 200, rr.Code)
	items := out["items"].([]any)
	require.Len(t, items, 1, "DELETE takes one address, not the whole list")
	require.Equal(t, "nobody-yet@example.com", items[0].(map[string]any)["email"])

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"friends"}`})
	require.Equal(t, 400, rr.Code)
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{}`})
	require.Equal(t, 400, rr.Code, "a patch has to change something")
}

// gatedDeployID stands in for the {id} of the publish route below. It names no deploy, which is the
// point: the drop has to be refused before the id is looked at, so this call must answer exactly
// what an unknown slug answers rather than "unknown deploy".
const gatedDeployID = "01J000000000000000000000ZZ"

// gatedCommentID is the {id} of the comment route below, and names no comment for the same reason:
// the drop has to be refused before the comment is looked up, so a caller who may not see the drop
// cannot learn whether an id is a comment of it.
const gatedCommentID = "01J000000000000000000000YY"

// dropPathRoutes is every route whose slug names a drop: the set an unauthorised caller must be
// unable to tell apart from an unknown name. It is checked against the route table below, so a route
// added later without a line here fails rather than going untested.
var dropPathRoutes = []call{
	{method: "DELETE", path: "/api/v1/drops/%s/archive"},
	{method: "POST", path: "/api/v1/drops/%s/archive", body: `{"revision":"x"}`},
	{method: "POST", path: "/api/v1/drops/%s/restore", body: `{"revision":"x"}`},
	{method: "GET", path: "/api/v1/drops/%s"},
	{method: "PATCH", path: "/api/v1/drops/%s", body: `{"retention":"forever"}`},
	{method: "DELETE", path: "/api/v1/drops/%s"},
	{method: "POST", path: "/api/v1/drops/%s/deploys", contentType: "application/zip"},
	{method: "GET", path: "/api/v1/drops/%s/deploys"},
	{method: "POST", path: "/api/v1/drops/%s/deploys/" + gatedDeployID + "/publish", contentType: publishContentType},
	{method: "GET", path: "/api/v1/drops/%s/deploys/" + gatedDeployID + "/files"},
	{method: "GET", path: "/api/v1/drops/%s/deploys/" + gatedDeployID + "/files/index.html"},
	{method: "GET", path: "/api/v1/drops/%s/deploys/" + gatedDeployID + "/archive"},
	{method: "GET", path: "/api/v1/drops/%s/mentionable"},
	{method: "GET", path: "/api/v1/drops/%s/invitable"},
	{method: "GET", path: "/api/v1/drops/%s/people"},
	{method: "POST", path: "/api/v1/drops/%s/people", body: `{"email":"x@example.com"}`},
	{method: "DELETE", path: "/api/v1/drops/%s/people/x%%40example.com"},
	{method: "PUT", path: "/api/v1/drops/%s/like", contentType: "application/json"},
	{method: "DELETE", path: "/api/v1/drops/%s/like"},
	{method: "PUT", path: "/api/v1/drops/%s/bookmark", contentType: "application/json"},
	{method: "DELETE", path: "/api/v1/drops/%s/bookmark"},
	{method: "GET", path: "/api/v1/drops/%s/comments"},
	{method: "POST", path: "/api/v1/drops/%s/comments", body: `{"body":"hello"}`},
	{method: "PATCH", path: "/api/v1/drops/%s/comments/" + gatedCommentID, body: `{"body":"x"}`},
	{method: "DELETE", path: "/api/v1/drops/%s/comments/" + gatedCommentID},
	{method: "PUT", path: "/api/v1/drops/%s/comments/" + gatedCommentID + "/resolved", contentType: "application/json"},
	{method: "DELETE", path: "/api/v1/drops/%s/comments/" + gatedCommentID + "/resolved"},
	{method: "PUT", path: "/api/v1/drops/%s/comments/" + gatedCommentID + "/reactions/heart", contentType: "application/json"},
	{method: "DELETE", path: "/api/v1/drops/%s/comments/" + gatedCommentID + "/reactions/heart"},
	{method: "GET", path: "/api/v1/drops/%s/db"},
	{method: "GET", path: "/api/v1/drops/%s/db/" + gatedCollection + "/export"},
	{method: "DELETE", path: "/api/v1/drops/%s/db/" + gatedCollection},
	{method: "POST", path: "/api/v1/drops/%s/db/" + gatedCollection + "/import", body: "{}", contentType: "application/x-ndjson"},
	{method: "GET", path: "/api/v1/drops/%s/db/" + gatedCollection + "/docs"},
	{method: "DELETE", path: "/api/v1/drops/%s/db/" + gatedCollection + "/docs", body: `{"ids":["a"]}`},
	{method: "PUT", path: "/api/v1/drops/%s/db/" + gatedCollection + "/shared", contentType: "application/json"},
	{method: "DELETE", path: "/api/v1/drops/%s/db/" + gatedCollection + "/shared"},
	{method: "GET", path: "/api/v1/drops/%s/assets"},
	{method: "DELETE", path: "/api/v1/drops/%s/assets/" + gatedCommentID},
	{method: "GET", path: "/api/v1/drops/%s/queries"},
	{method: "POST", path: "/api/v1/drops/%s/queries/signups/ask", contentType: "application/json"},
	{method: "GET", path: "/api/v1/drops/%s/access"},
	{method: "POST", path: "/api/v1/drops/%s/browser-links", contentType: "application/json"},
}

// gatedCollection is the {collection} of the drop database routes above; the drop is refused
// before the collection is read.
const gatedCollection = "votes"

// TestEveryStopRouteIsGated is the enumeration the rule needs: every route that takes a drop's slug
// answers a caller who may not see the drop exactly what it answers for a name that was never used,
// body included. A status-only assertion would pass on a 404 whose detail said "you are not a
// viewer of secret", which is the leak the rule exists to prevent.
func TestEveryStopRouteIsGated(t *testing.T) {
	// Files on, so the files routes reach their drop check rather than the switch's 404.
	f := newFixture(t).withAssets().withBrowserLinks()
	// Listed queries on, so the ask route reaches its drop check too.
	withListed(t, f)
	f.deployDrop(t, "alice", "secret")
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())

	// The table is the source of truth: every {slug} route in it has a line above. The admin
	// transfer route is the one {slug} route outside /drops: it answers every non-admin 403 before
	// the slug is read, so it names nothing, and an admin may see every drop.
	h := &handlers{Deps: f.deps}
	for _, slugName := range []string{"secret", "never-existed"} {
		rr, _ := f.do(t, call{method: "POST", path: "/api/v1/admin/drops/" + slugName + "/transfer", user: "bob", body: `{"email":"bob@example.com"}`})
		require.Equal(t, 403, rr.Code, slugName)
	}
	var mounted []string
	for _, rt := range h.routes() {
		if strings.HasPrefix(rt.path, "/api/v1/drops/{slug}") {
			mounted = append(mounted, rt.method+" "+rt.path)
		}
	}
	var covered []string
	replace := strings.NewReplacer("%s", "{slug}", "/queries/signups/ask", "/queries/{name}/ask", "x%%40example.com", "{email}", gatedDeployID, "{id}", gatedCommentID, "{id}", "/db/"+gatedCollection, "/db/{collection}", "/reactions/heart", "/reactions/{emoji}", "/files/index.html", "/files/{path...}")
	for _, c := range dropPathRoutes {
		covered = append(covered, c.method+" "+replace.Replace(c.path))
	}
	require.ElementsMatch(t, mounted, covered, "every route under /drops/{slug} is exercised here")

	for _, c := range dropPathRoutes {
		hidden := c
		hidden.path = fmt.Sprintf(c.path, "secret")
		hidden.user = "bob"
		absent := c
		absent.path = fmt.Sprintf(c.path, "never-existed")
		absent.user = "bob"
		if hidden.contentType == "application/zip" {
			hidden.body = zipOf(t, map[string]string{"index.html": "x"})
			absent.body = hidden.body
		}
		hiddenRR, _ := f.do(t, hidden)
		absentRR, _ := f.do(t, absent)
		require.Equal(t, 404, hiddenRR.Code, "%s %s: a drop the caller may not see is an unknown name", c.method, hidden.path)
		require.Equal(t, absentRR.Code, hiddenRR.Code, "%s %s", c.method, hidden.path)
		require.JSONEq(t, strings.Replace(absentRR.Body.String(), "never-existed", "secret", 1), hiddenRR.Body.String(),
			"%s %s: the two answers differ only in the path echoed back", c.method, hidden.path)
		require.NotContains(t, hiddenRR.Body.String(), "alice", "%s %s: no owner leaks", c.method, hidden.path)
		require.NotContains(t, hiddenRR.Body.String(), "drop.example.com", "%s %s: no url leaks", c.method, hidden.path)
		require.Equal(t, absentRR.Header().Get("Content-Type"), hiddenRR.Header().Get("Content-Type"))
	}
}

// TestDeployStatusIsGated covers the one other route that renders a drop: getDeploy embeds the drop
// in a live deploy's answer, so a deploy id is a second way to read a drop's metadata.
func TestDeployStatusIsGated(t *testing.T) {
	f := newFixture(t)
	id := f.deployDrop(t, "alice", "secret")
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/deploys/" + id, user: "bob"})
	require.Equal(t, 200, rr.Code, "a public drop's deploy is readable")
	require.NotNil(t, out["drop"])

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/deploys/" + id, user: "bob"})
	require.Equal(t, 404, rr.Code, "the deploy of a drop bob may not see is an unknown id")
	require.NotContains(t, rr.Body.String(), "secret", "the slug does not leak through the deploy")
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/deploys/" + id, user: "alice"})
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "secret", out["drop"].(map[string]any)["slug"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/deploys/" + id, user: "admin"})
	require.Equal(t, 200, rr.Code, "an admin keeps the access an ordinary non-owner does not get")
}

// TestGrantOpensOnlyWhenResolved is the other half of the restricted rule: access is decided by
// user_id, never by email, so a grant whose address has no user row yet opens nothing even once that
// address has an account. It opens at the resolve the login path runs.
func TestGrantOpensOnlyWhenResolved(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "secret")
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/secret", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())

	// Invited before the account exists, so Add finds no user row and stores the grant unresolved.
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/secret/people", user: "alice", body: `{"email":"carol@example.com"}`})
	require.Equal(t, 201, rr.Code, rr.Body.String())
	require.Nil(t, out["user"])

	ctx := context.Background()
	require.NoError(t, f.st.Users().Create(ctx, &store.User{ID: "CAROL", Email: "carol@example.com", Name: "Carol",
		CreatedAt: f.now, LastLoginAt: f.now}))
	f.users["carol"] = &auth.Principal{UserID: "CAROL", Email: "carol@example.com", Name: "Carol", Kind: auth.KindSession}

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "carol"})
	require.Equal(t, 404, rr.Code, "an unresolved grant is not access, even once the address has an account")

	require.NoError(t, f.st.Grants().ResolveForUser(ctx, "CAROL", "carol@example.com"))
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/secret", user: "carol"})
	require.Equal(t, 200, rr.Code, "the grant opens at the resolve")

	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/secret/people", user: "alice"})
	require.Equal(t, 200, rr.Code)
	items := out["items"].([]any)
	require.Len(t, items, 1)
	require.Equal(t, "CAROL", items[0].(map[string]any)["user"].(map[string]any)["id"])
}

func TestCreateWithVisibility(t *testing.T) {
	f := newFixture(t)
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=hidden&visibility=restricted", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "restricted", out["drop"].(map[string]any)["visibility"])
	f.svc.Wait()
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/hidden", user: "bob"})
	require.Equal(t, 404, rr.Code)
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=odd&visibility=friends", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 400, rr.Code)

	// The default is public, and a public drop is every member's to read.
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=open", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "public", out["drop"].(map[string]any)["visibility"])
	f.svc.Wait()
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/open", user: "bob"})
	require.Equal(t, 200, rr.Code)
}

func TestRename(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "old-name")
	f.deployDrop(t, "bob", "theirs")
	var changed []string
	deps := f.deps
	deps.OnChange = func(s string) { changed = append(changed, s) }
	f.h = New(deps)

	rr, out := f.do(t, call{method: "PATCH", path: "/api/v1/drops/old-name", user: "alice", body: `{"slug":"new-name"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	require.Equal(t, "new-name", out["slug"])
	require.Equal(t, "https://new-name.drop.example.com", out["url"])
	require.NotNil(t, out["currentDeploy"], "a rename carries the deploy pointer untouched")
	require.ElementsMatch(t, []string{"old-name", "new-name"}, changed, "both names leave the slug cache")

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/old-name", user: "alice"})
	require.Equal(t, 404, rr.Code, "the old name is free at once")
	// The title and detail matter as much as the status: the store's bare conflict is also a 409, so
	// a status-only assertion would pass on an answer that said only "Conflict" and left the client
	// guessing which of the request's fields was the problem.
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/drops/new-name", user: "alice", body: `{"slug":"theirs"}`})
	require.Equal(t, 409, rr.Code, "taken")
	require.Equal(t, "Slug taken", out["title"])
	require.Equal(t, "Another live drop uses this name.", out["detail"])
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/drops/new-name", user: "alice", body: `{"slug":"admin"}`})
	require.Equal(t, 409, rr.Code, "reserved")
	require.Equal(t, "Slug reserved", out["title"])
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/new-name", user: "alice", body: `{"slug":"Bad Name"}`})
	require.Equal(t, 400, rr.Code, "invalid")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/new-name", user: "bob", body: `{"slug":"mine-now"}`})
	require.Equal(t, 403, rr.Code)
	// Retention and slug in one request: both land.
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/drops/new-name", user: "alice", body: `{"slug":"final","retention":"forever"}`})
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "final", out["slug"])
	require.Equal(t, "forever", out["retention"])

	// The freed name is free for someone else to take, which is what "free at once" has to mean.
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=old-name", user: "bob",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	f.svc.Wait()

	// A rejected rename writes nothing: the drop kept the name it had.
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/final", user: "alice"})
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "forever", out["retention"])
}

// TestPatchWritesNothingWhenAFieldIsRejected is the promise the handler's comment makes: validation
// runs on the whole body before the first write, so a request that is half right changes nothing.
func TestPatchWritesNothingWhenAFieldIsRejected(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "keep")
	rr, _ := f.do(t, call{method: "PATCH", path: "/api/v1/drops/keep", user: "alice",
		body: `{"slug":"renamed","retention":"nonsense"}`})
	require.Equal(t, 400, rr.Code)
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/drops/keep", user: "alice"})
	require.Equal(t, 200, rr.Code, "the rename did not happen")
	require.Equal(t, "public", out["visibility"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/renamed", user: "alice"})
	require.Equal(t, 404, rr.Code)

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/keep", user: "alice",
		body: `{"visibility":"restricted","slug":"Bad Name"}`})
	require.Equal(t, 400, rr.Code)
	rr, out = f.do(t, call{method: "GET", path: "/api/v1/drops/keep", user: "bob"})
	require.Equal(t, 200, rr.Code, "the visibility change did not happen either")
	require.Equal(t, "public", out["visibility"])
}

// TestPrivateIsAcceptedEverywhere: private is the third value on every surface that takes a
// visibility (design 2026-10-18 section 4), and a word that is none of the three names all three.
func TestPrivateIsAcceptedEverywhere(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "old")
	rr, out := f.do(t, call{method: "PATCH", path: "/api/v1/drops/old", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	require.Equal(t, "private", out["visibility"])
	rr, _ = f.do(t, call{method: "POST", path: "/api/v1/upload-tickets", user: "alice", body: `{"slug":"newer","visibility":"private"}`})
	require.Equal(t, 201, rr.Code, rr.Body.String())
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=newest&visibility=private", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 202, rr.Code, rr.Body.String())
	require.Equal(t, "private", out["drop"].(map[string]any)["visibility"])
	f.svc.Wait()
	rr, out = f.do(t, call{method: "PATCH", path: "/api/v1/drops/old", user: "alice", body: `{"visibility":"friends"}`})
	require.Equal(t, 400, rr.Code)
	require.Contains(t, out["detail"], "public, restricted or private")
}

// TestPrivateIsTheOwnersAlone: a grantee sees a private drop as gone, in the drop itself and in
// Shared with me, and sees it again once it is restricted; an admin lists it with all=true
// (design 2026-10-18 section 4).
func TestPrivateIsTheOwnersAlone(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "mine")
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/drops/mine/people", user: "alice", body: `{"email":"bob@example.com","role":"editor"}`})
	require.Equal(t, 201, rr.Code)
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/mine", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, 200, rr.Code)

	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/mine", user: "bob"})
	require.Equal(t, 404, rr.Code, "an editor on the list sees nothing while it is private")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/mine", user: "bob", body: `{"retention":"forever"}`})
	require.Equal(t, 404, rr.Code, "and edits nothing")
	_, out := f.do(t, call{method: "GET", path: "/api/v1/drops?shared=true", user: "bob"})
	require.Empty(t, out["items"], "Shared with me leaves it out")
	_, out = f.do(t, call{method: "GET", path: "/api/v1/drops?all=true", user: "bob"})
	require.Empty(t, out["items"])
	_, out = f.do(t, call{method: "GET", path: "/api/v1/drops?all=true", user: "admin"})
	require.Len(t, out["items"].([]any), 1, "an admin sees every drop")
	_, out = f.do(t, call{method: "GET", path: "/api/v1/drops/mine/people", user: "alice"})
	require.Len(t, out["items"].([]any), 1, "the row on the people list stays")

	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/mine", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code)
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/mine", user: "bob"})
	require.Equal(t, 200, rr.Code, "restricted again, the editor is back")
	_, out = f.do(t, call{method: "GET", path: "/api/v1/drops?shared=true", user: "bob"})
	require.Len(t, out["items"].([]any), 1)
}

// TestPrivateWaitsForTheSetting: while visibility.allowPrivate is off, every surface that writes a
// visibility refuses private with a sentence naming the setting, and a drop that is private already
// is still read as private (the N-1 rule, https://dropshelf.ai/docs/self-host/operate/upgrade).
func TestPrivateWaitsForTheSetting(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "early")
	f.svc.AllowPrivate = false
	rr, out := f.do(t, call{method: "PATCH", path: "/api/v1/drops/early", user: "alice", body: `{"visibility":"private"}`})
	require.Equal(t, 400, rr.Code)
	require.Equal(t, "Private is not turned on for this instance yet; an operator turns it on with visibility.allowPrivate.", out["detail"],
		"one sentence a person reads, not the package's prefix")
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/upload-tickets", user: "alice", body: `{"slug":"later","visibility":"private"}`})
	require.Equal(t, 400, rr.Code, rr.Body.String())
	require.Contains(t, out["detail"], "visibility.allowPrivate")
	rr, out = f.do(t, call{method: "POST", path: "/api/v1/drops?type=site&slug=later&visibility=private", user: "alice",
		body: zipOf(t, map[string]string{"index.html": "x"}), contentType: "application/zip"})
	require.Equal(t, 400, rr.Code, rr.Body.String())
	require.Contains(t, out["detail"], "visibility.allowPrivate")
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/early", user: "alice", body: `{"visibility":"restricted"}`})
	require.Equal(t, 200, rr.Code, "the other two are unaffected")
}
