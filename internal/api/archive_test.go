package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/store"
)

func TestArchivedAccess(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	id := f.deployDrop(t, "alice", "museum")
	ticket := f.ticket(t, "alice", `{"slug":"museum"}`)["ticket"].(string)
	d, err := f.st.Drops().GetBySlug(ctx, "museum")
	require.NoError(t, err)
	a, err := f.svc.ChangeArchive(ctx, *f.users["alice"], d, true)
	require.NoError(t, err)
	for _, url := range []string{"/api/v1/drops/museum", "/api/v1/deploys/" + id, "/api/v1/drops/museum/deploys/" + id + "/archive", "/api/v1/drops/museum/deploys", "/api/v1/drops/museum/comments"} {
		rr, _ := f.do(t, call{method: "GET", path: url, user: "alice"})
		require.Equal(t, 404, rr.Code, url)
	}
	_, err = f.st.Drops().GetBySlug(ctx, d.Slug)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, out := f.do(t, call{method: "GET", path: "/api/v1/slugs/museum", user: "bob"})
	require.Equal(t, false, out["available"])
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/upload-tickets", user: "alice", body: `{"slug":"museum"}`})
	require.Equal(t, 409, rr.Code)
	rr, _ = f.do(t, call{method: "PATCH", path: "/api/v1/drops/museum", user: "alice", body: `{"name":"still active?"}`})
	require.Equal(t, 404, rr.Code)
	_, err = f.svc.ChangeArchive(ctx, *f.users["alice"], a, false)
	require.NoError(t, err)
	rr, _ = f.uploadWith(t, ticket, "application/zip", site(t, "old upload"))
	require.Equal(t, 409, rr.Code)
	require.ErrorIs(t, f.svc.Delete(ctx, d), deploy.ErrArchiveConflict)
}

func TestArchivedAccessTransfer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.deployDrop(t, "alice", "museum")
	d, err := f.st.Drops().GetBySlug(ctx, "museum")
	require.NoError(t, err)
	a, err := f.svc.ChangeArchive(ctx, *f.users["alice"], d, true)
	require.NoError(t, err)
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/admin/users/ALICE/transfer", user: "admin", body: `{"to":"BOB"}`})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	after, err := f.st.Drops().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, "BOB", after.OwnerID)
	require.Equal(t, a.ArchivedAt, after.ArchivedAt)
	require.Equal(t, a.ArchivedBytes, after.ArchivedBytes)
}

type changingReader struct {
	*strings.Reader
	before func()
}

func (b *changingReader) Read(p []byte) (int, error) {
	if b.before != nil {
		b.before()
		b.before = nil
	}
	return b.Reader.Read(p)
}

func TestArchiveAdmittedRequest(t *testing.T) {
	for _, tc := range []struct{ path, body string }{{"people", `{"email":"bob@example.com"}`}, {"comments", `{"body":"late"}`}} {
		t.Run(tc.path, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			f.deployDrop(t, "alice", "museum")
			d, err := f.st.Drops().GetBySlug(ctx, "museum")
			require.NoError(t, err)
			b := &changingReader{strings.NewReader(tc.body), func() {
				_, err := f.svc.ChangeArchive(ctx, *f.users["alice"], d, true)
				require.NoError(t, err)
			}}
			req := httptest.NewRequest("POST", origin+"/api/v1/drops/museum/"+tc.path, b)
			req.Header.Set("X-Test-User", "alice")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
			rr := httptest.NewRecorder()
			f.h.ServeHTTP(rr, req)
			require.Equal(t, 404, rr.Code, rr.Body.String())
		})
	}
}

func TestArchiveAPI(t *testing.T) {
	f := newFixture(t)
	f.svc.ArchiveMaxAge = 30 * 24 * time.Hour
	f.deployDrop(t, "alice", "museum")
	f.grant(t, "museum", "bob@example.com", store.RoleEditor)
	f.deployDrop(t, "bob", "market")
	const path = "/api/v1/drops/museum"
	request := func(method, url, user, body string, code int) map[string]any {
		t.Helper()
		rr, data := f.do(t, call{method: method, path: url, user: user, body: body})
		require.Equal(t, code, rr.Code, rr.Body.String())
		return data
	}
	rev := func(data map[string]any) string {
		t.Helper()
		require.NotEmpty(t, data["archiveRevision"])
		return data["archiveRevision"].(string)
	}
	body := func(r string) string { return `{"revision":"` + r + `"}` }
	live := request("GET", path, "alice", "", 200)
	require.Equal(t, "online", live["state"])
	require.Empty(t, request("GET", path, "bob", "", 200)["archiveRevision"])
	b := body(rev(live))
	request("POST", path+"/archive", "bob", b, 403)
	f.users["alice"].Kind = auth.KindToken
	request("POST", path+"/archive", "alice", b, 403)
	f.users["alice"].Kind = auth.KindSession
	f.svc.ArchiveMaxAge = 0
	request("POST", path+"/archive", "alice", b, 409)
	f.svc.ArchiveMaxAge = 30 * 24 * time.Hour
	f.svc.MaxArchivedBytesPerUser = 1
	p := request("POST", path+"/archive", "admin", b, 403)
	require.Contains(t, p["detail"], "bytes")
	f.svc.MaxArchivedBytesPerUser = 0
	a := request("POST", path+"/archive", "alice", b, 200)
	require.Equal(t, "archived", a["state"])
	require.NotEmpty(t, a["archivedAt"])
	require.NotEmpty(t, a["archiveExpiresAt"])
	require.Nil(t, a["currentDeploy"])
	require.NotNil(t, a["archivedDeploy"])
	require.Positive(t, a["archivedBytes"])
	request("POST", path+"/archive", "alice", b, 409)
	request("GET", path, "alice", "", 404)
	const archives = "/api/v1/drops?state=archived"
	require.Empty(t, request("GET", "/api/v1/drops", "alice", "", 200)["items"])
	require.Len(t, request("GET", archives, "alice", "", 200)["items"], 1)
	require.Empty(t, request("GET", archives, "bob", "", 200)["items"])
	request("GET", archives+"&all=true", "bob", "", 400)
	const admin = "/api/v1/admin/drops?limit=1"
	page := request("GET", admin, "admin", "", 200)
	require.NotEmpty(t, page["nextCursor"])
	counts := map[string]any{"all": 2.0, "online": 1.0, "unpublished": 0.0, "archived": 1.0}
	require.Equal(t, counts, page["stateCounts"])
	filtered := request("GET", admin+"&state=archived", "admin", "", 200)
	require.Equal(t, counts, filtered["stateCounts"])
	require.Equal(t, "museum", filtered["items"].([]any)[0].(map[string]any)["slug"])
	counts["all"], counts["online"] = 1.0, 0.0
	require.Equal(t, counts, request("GET", admin+"&q=muse", "admin", "", 200)["stateCounts"])
	request("GET", admin+"&state=typo", "admin", "", 400)
	del := path + "/archive?revision=" + rev(a)
	request("DELETE", path, "alice", "", 404)
	f.users["alice"].Kind = auth.KindToken
	request("DELETE", del, "alice", "", 403)
	request("POST", path+"/restore", "alice", body(rev(a)), 403)
	f.users["alice"].Kind = auth.KindSession
	restored := request("POST", path+"/restore", "admin", body(rev(a)), 200)
	require.Equal(t, live["currentDeploy"], restored["currentDeploy"])
	request("DELETE", del, "alice", "", 409)
	a = request("POST", path+"/archive", "admin", body(rev(restored)), 200)
	request("DELETE", del, "alice", "", 409)
	request("DELETE", path+"/archive?revision="+rev(a), "admin", "", 204)
	f.deployDrop(t, "alice", "museum")
	request("DELETE", del, "alice", "", 409)
	request("GET", path, "alice", "", 200)
}

func TestArchiveIncompleteRevision(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.deployDrop(t, "alice", "museum")
	d, err := f.st.Drops().GetBySlug(ctx, "museum")
	require.NoError(t, err)
	d.ArchivedAt = &f.now
	missing := "missing"
	d.CurrentDeployID = &missing
	b := newReprBuilder(f.st, f.deps.DropURL, f.deps.PreviewURL, d.OwnerID, nil)
	b.deploys = f.svc
	require.Empty(t, b.drop(ctx, d).ArchiveRevision)
}

func TestArchiveAdminReuse(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "museum")
	const path = "/api/v1/drops/museum"
	const admin = "/api/v1/admin/drops/museum"
	do := func(method, url, body string, code int) map[string]any {
		t.Helper()
		rr, out := f.do(t, call{method: method, path: url, user: "admin", body: body})
		require.Equal(t, code, rr.Code, rr.Body.String())
		return out
	}
	rev := func(d map[string]any) string { return d["archiveRevision"].(string) }
	move := func(revision string, code int) map[string]any {
		return do("PUT", admin+"/owner", `{"email":"bob@example.com","revision":"`+revision+`"}`, code)
	}
	live := rev(do("GET", path, "", 200))
	a := rev(do("POST", path+"/archive", `{"revision":"`+live+`"}`, 200))
	moved := move(a, 200)
	require.Equal(t, "archived", moved["state"])
	require.Equal(t, "BOB", moved["owner"].(map[string]any)["id"])
	move(a, 409)
	do("DELETE", path+"/archive?revision="+rev(moved), "", 204)
	f.deployDrop(t, "alice", "museum")
	move(rev(moved), 409)
	do("DELETE", admin+"?revision="+live, "", 409)
	d := do("GET", path, "", 200)
	require.Equal(t, "ALICE", d["owner"].(map[string]any)["id"])
	do("DELETE", admin+"?revision="+rev(d), "", 204)
}
