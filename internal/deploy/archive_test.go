package deploy

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func TestArchiveLifecycle(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	d, v := e.liveDrop(t, "launch", site...)
	draft := e.on(t, d, v.ID, true, zfile{name: "index.html", body: "newer"})
	days := 30
	until := e.now.Add(48 * time.Hour)
	require.NoError(t, e.st.Drops().SetRetention(ctx, d.ID, &days, &until, e.now))
	d, err := e.st.Drops().Get(ctx, d.ID)
	require.NoError(t, err)
	e.svc.ArchiveMaxAge = 90 * 24 * time.Hour
	e.svc.MaxArchivedBytesPerUser = v.TotalBytes + draft.TotalBytes - 1
	_, err = e.svc.ChangeArchive(ctx, e.user, d, true)
	require.ErrorIs(t, err, ErrArchiveQuota)
	e.svc.MaxArchivedBytesPerUser++
	a, err := e.svc.ChangeArchive(ctx, e.user, d, true)
	require.NoError(t, err)
	require.NotNil(t, a.ArchivedAt)
	require.Nil(t, a.ExpiresAt)
	require.Equal(t, e.now.Add(e.svc.ArchiveMaxAge), *a.ArchiveExpiresAt)
	require.Equal(t, v.TotalBytes+draft.TotalBytes, a.ArchivedBytes)
	_, err = e.svc.ChangeArchive(ctx, e.user, d, true)
	require.ErrorIs(t, err, ErrArchiveConflict)
	future := e.now.Add(31 * 24 * time.Hour)
	e.svc.Now = func() time.Time { return future }
	expired, err := e.st.Drops().ClaimExpired(ctx, future, 30)
	require.NoError(t, err)
	require.Empty(t, expired)
	prune, err := e.st.Deploys().ClaimPrunable(ctx, store.PruneQuery{Now: future, Cutoff: future, LeaseUntil: future.Add(time.Hour), Limit: 5})
	require.NoError(t, err)
	require.Empty(t, prune)
	e.svc.MaxLiveBytesPerUser = v.TotalBytes - 1
	_, err = e.svc.ChangeArchive(ctx, e.admin, a, false)
	require.ErrorIs(t, err, ErrByteQuota)
	e.svc.MaxLiveBytesPerUser++
	restored, err := e.svc.ChangeArchive(ctx, e.user, a, false)
	require.NoError(t, err)
	require.Nil(t, restored.ArchivedAt)
	require.Zero(t, restored.ArchivedBytes)
	require.Equal(t, v.ID, *restored.CurrentDeployID)
	require.Equal(t, future.Add(30*24*time.Hour), *restored.ExpiresAt)
	again, err := e.svc.ChangeArchive(ctx, e.user, restored, true)
	require.NoError(t, err)
	_, err = e.svc.ChangeArchive(ctx, e.user, a, false)
	require.ErrorIs(t, err, ErrArchiveConflict)
	future = *again.ArchiveExpiresAt
	_, err = e.svc.ChangeArchive(ctx, e.user, again, false)
	require.ErrorIs(t, err, ErrArchiveConflict)
	expired, err = e.st.Drops().ClaimExpired(ctx, future, 10)
	require.NoError(t, err)
	require.Len(t, expired, 1)
	require.Equal(t, d.ID, expired[0].ID)
}

func TestArchiveLifecycleFinalSlot(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	e.svc.ArchiveMaxAge = 24 * time.Hour
	one, _ := e.liveDrop(t, "first", site...)
	two, _ := e.liveDrop(t, "second", site...)
	a, err := e.svc.ChangeArchive(ctx, e.user, one, true)
	require.NoError(t, err)
	b, err := e.svc.ChangeArchive(ctx, e.user, two, true)
	require.NoError(t, err)
	require.NotNil(t, a.ArchiveExpiresAt)
	e.svc.MaxDropsPerUser = 1
	results := make(chan error, 2)
	for _, candidate := range []*store.Drop{a, b} {
		go func() { _, err := e.svc.ChangeArchive(ctx, e.user, candidate, false); results <- err }()
	}
	x, y := <-results, <-results
	if y == nil {
		x, y = y, x
	}
	require.NoError(t, x)
	require.ErrorIs(t, y, ErrDropLimit)
	left := 0
	for _, original := range []*store.Drop{a, b} {
		d, err := e.st.Drops().Get(ctx, original.ID)
		require.NoError(t, err)
		if d.ArchivedAt != nil {
			left++
			require.Equal(t, original.ArchiveExpiresAt, d.ArchiveExpiresAt)
		}
	}
	require.Equal(t, 1, left)
}

func TestArchiveLifecycleDraftAndPending(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	body, n := zipBody(t, site...)
	res, err := e.svc.Create(ctx, Request{Type: store.TypeSite, Principal: e.user, Slug: "draft", Retention: "forever", Draft: true, Source: "api", Body: body, ContentLength: n})
	require.NoError(t, err)
	e.svc.Wait()
	d, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	a, err := e.svc.ChangeArchive(ctx, e.user, d, true)
	require.NoError(t, err)
	e.svc.MaxLiveBytesPerUser = 1
	d, err = e.svc.ChangeArchive(ctx, e.user, a, false)
	require.NoError(t, err)
	require.Nil(t, d.CurrentDeployID)
	require.Nil(t, d.ExpiresAt)
	lease := e.now.Add(time.Minute)
	require.NoError(t, e.st.Deploys().Create(ctx, &store.Deploy{ID: "pending-deploy", LeaseUntil: &lease, DropID: d.ID, CreatedBy: d.OwnerID, Status: store.DeployPending, Source: "api", CreatedAt: e.now}))
	_, err = e.svc.ChangeArchive(ctx, e.user, d, true)
	require.ErrorIs(t, err, ErrPending)
}

func TestArchiveReviewStale(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	d, v := e.liveDrop(t, "delayed", site...)
	e.on(t, d, v.ID, false, zfile{name: "index.html", body: "new version"})
	_, err := e.svc.ChangeArchive(ctx, e.user, d, true)
	require.ErrorIs(t, err, ErrArchiveConflict)
	d, err = e.st.Drops().Get(ctx, d.ID)
	require.NoError(t, err)
	days := 12
	until := e.now.Add(12 * 24 * time.Hour)
	require.NoError(t, e.st.Drops().SetRetention(ctx, d.ID, &days, &until, e.now))
	_, err = e.svc.ChangeArchive(ctx, e.user, d, true)
	require.ErrorIs(t, err, ErrArchiveConflict)
}

func TestArchiveReviewDeadline(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	d, _ := e.liveDrop(t, "delayed", site...)
	e.svc.ArchiveMaxAge = 24 * time.Hour
	a, err := e.svc.ChangeArchive(ctx, e.user, d, true)
	require.NoError(t, err)
	n := 0
	e.svc.Now = func() time.Time {
		n++
		if n == 1 {
			return e.now
		}
		return *a.ArchiveExpiresAt
	}
	_, err = e.svc.ChangeArchive(ctx, e.user, a, false)
	require.ErrorIs(t, err, ErrArchiveConflict)
	page, err := e.st.Drops().ListAll(ctx, store.ListOptions{State: "all", WithStateCounts: true, ActiveAt: a.ArchiveExpiresAt})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Zero(t, page.StateCounts["all"])
}
