package serve

import (
	"context"
	"io"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func (f *fixture) setArchiveInStoreOnly(t *testing.T, at *time.Time) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, f.st.Tx(ctx, func(tx store.Store) error {
		return tx.Drops().SetArchive(ctx, f.drop.ID, at, nil, nil, 0, f.now)
	}))
}

func TestArchiveVisitorOnAnotherReplica(t *testing.T) {
	f := newFixture(t, asUser{"U"}, 5<<20)
	f.publish(t, "launch", map[string]string{"index.html": "page", "file.txt": "download"})
	now := f.now
	f.drops.now = func() time.Time { return now }
	f.drops.ttl = 5 * time.Second
	warm := f.get("GET", "launch", "/", nil)
	require.Equal(t, 200, warm.Code)
	conditional := map[string]string{"If-None-Match": warm.Header().Get("ETag")}

	// Only the replica handling the change invalidates its own cache.
	f.setArchiveInStoreOnly(t, &f.now)
	now = now.Add(4 * time.Second)
	require.Equal(t, 200, f.get("GET", "launch", "/file.txt", nil).Code)
	require.Equal(t, 304, f.get("GET", "launch", "/", conditional).Code)
	now = now.Add(time.Second)
	require.Equal(t, 404, f.get("GET", "launch", "/", conditional).Code)
	require.Equal(t, 404, f.get("GET", "launch", "/file.txt", nil).Code)

	f.setArchiveInStoreOnly(t, nil)
	now = now.Add(5 * time.Second)
	require.Equal(t, 200, f.get("GET", "launch", "/", nil).Code)
}

func TestArchiveBypassesWarmSlugForProtectedRequests(t *testing.T) {
	for _, kind := range []string{"preview", "platform", "scoped session"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t, asUser{"U"}, 5<<20).withPlatform(true)
			f.publish(t, "launch", map[string]string{"index.html": "page"})
			require.Equal(t, 200, f.get("GET", "launch", mePath, nil).Code)
			require.Equal(t, 200, f.get("GET", "launch", "/", nil).Code)
			f.setArchiveInStoreOnly(t, &f.now)
			switch kind {
			case "preview":
				require.Equal(t, 404, f.onVersion("GET", "launch", f.live.Version, "/", nil).Code)
			case "platform":
				require.Equal(t, 404, f.get("GET", "launch", mePath, nil).Code)
			case "scoped session":
				f.h.visitor = asLink{"U", f.drop.ID}
				require.Equal(t, 418, f.get("GET", "launch", "/", nil).Code)
			}
		})
	}
}

func TestArchiveVisitor(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, asUser{"U"}, 5<<20)
	f.publish(t, "launch", map[string]string{"index.html": "private content", "file.txt": "download content"})
	warm := f.get("GET", "launch", "/", nil)
	require.Equal(t, 200, warm.Code)
	f.setArchiveInStoreOnly(t, &f.now)
	f.drops.Invalidate("launch")
	page := f.get("GET", "launch", "/", map[string]string{"If-None-Match": warm.Header().Get("ETag")})
	require.Equal(t, 404, page.Code)
	require.Contains(t, page.Body.String(), "This drop is archived")
	require.Contains(t, page.Header().Get("Cache-Control"), "no-store")
	require.NotContains(t, page.Body.String(), "Publish something here")
	require.NotContains(t, page.Body.String(), "private content")
	require.NotContains(t, page.Body.String(), "Ada Owner")
	for _, path := range []string{"/file.txt", "/_dropshelf/db/notes", "/_dropshelf/assets", "/_dropshelf/connect"} {
		rr := f.get("GET", "launch", path, nil)
		require.Equal(t, 404, rr.Code, path)
		require.NotContains(t, rr.Body.String(), "download content")
	}
	preview := f.onVersion("GET", "launch", f.live.Version, "/", nil)
	require.Equal(t, 404, preview.Code)
	require.NotContains(t, preview.Body.String(), "archived")
	f.setArchiveInStoreOnly(t, nil)
	f.drops.Invalidate("launch")
	require.Equal(t, 404, f.onVersion("GET", "launch", f.live.Version, "/", nil).Code)
	require.Equal(t, 404, f.onVersion("GET", "launch", f.live.Version, "/_dropshelf/db/notes", nil).Code)
	addr := "https://r" + strconv.FormatInt(10_000_000+int64(f.live.Version), 36) + "--launch.drop.example.com/"
	req := httptest.NewRequest("GET", addr, nil)
	out := httptest.NewRecorder()
	f.h.ServeHTTP(out, req.WithContext(WithPreviewVersion(WithSlug(ctx, "launch"), f.live.Version)))
	require.Equal(t, 200, out.Code)
	require.Equal(t, 200, f.get("GET", "launch", "/", nil).Code)
	f.h.visitor = asLink{"U", f.drop.ID}
	require.Equal(t, 418, f.get("GET", "launch", "/", nil).Code)
}

func TestArchiveVisitorDenials(t *testing.T) {
	for _, v := range []string{store.VisibilityRestricted, store.VisibilityPrivate} {
		t.Run(v, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t, asUser{"V"}, 5<<20)
			require.NoError(t, f.st.Users().Create(ctx, &store.User{ID: "V", Email: "v@example.com", CreatedAt: f.now, LastLoginAt: f.now}))
			f.publish(t, "secret", map[string]string{"index.html": "shh"})
			require.NoError(t, f.st.Drops().SetVisibility(ctx, f.drop.ID, v, f.now))
			f.setArchiveInStoreOnly(t, &f.now)
			rr := f.get("GET", "secret", "/", nil)
			require.Equal(t, 404, rr.Code)
			require.NotContains(t, rr.Body.String(), "archived")
			require.NotContains(t, rr.Body.String(), "Ask for access")
			if v == store.VisibilityRestricted {
				require.Contains(t, rr.Body.String(), "not shared with you")
			} else {
				require.Contains(t, rr.Body.String(), "No drop at this address")
			}
		})
	}
}

type changingReader struct {
	io.ReadCloser
	before func()
}

func (b *changingReader) Read(p []byte) (int, error) {
	if b.before != nil {
		b.before()
		b.before = nil
	}
	return b.ReadCloser.Read(p)
}

func TestArchiveAdmittedWrite(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	req := f.platformRequest("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{"late":true}`, nil)
	req.Body = &changingReader{req.Body, func() { f.archiveCycle(t) }}
	rr := f.serve(req)
	require.Equal(t, 404, rr.Code, rr.Body.String())
}

func (f *fixture) archiveCycle(t *testing.T) {
	f.setArchiveInStoreOnly(t, &f.now)
	f.setArchiveInStoreOnly(t, nil)
}

func TestArchiveAdmittedStream(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.plat.Heartbeat = time.Minute
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	f.archiveCycle(t)
	require.Equal(t, 201, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{"private":true}`, nil).Code)
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)
}
