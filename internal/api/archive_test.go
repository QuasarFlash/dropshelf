package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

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
