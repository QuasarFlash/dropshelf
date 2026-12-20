package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func TestArchiveStorage(t *testing.T) {
	db := newSchema(t)
	defer db.Close()
	ctx := context.Background()
	require.NoError(t, db.Migrate(ctx))
	_, err := db.db.ExecContext(ctx, `
 INSERT INTO users (id,email,created_at,last_login_at) VALUES ('u','u@example.com',now(),now()),('v','v@example.com',now(),now());
 INSERT INTO drops (id,slug,owner_id,type,created_at,updated_at) VALUES ('a','alpha','u','site',now(),now()),('b','bravo','u','site',now(),now());
 INSERT INTO deploys (id,drop_id,status,total_bytes,source,created_by,created_at,version) VALUES
 ('one','a','live',10,'web','u',now(),1),('two','a','ready',4,'web','u',now(),2),('old','a','superseded',2,'web','u',now(),3);
 UPDATE drops SET current_deploy_id='one' WHERE id='a';
 INSERT INTO db_usage(drop_id,bytes) VALUES ('a',5);
 INSERT INTO drop_assets(drop_id,id,name,content_type,size,sha256,status,created_by,created_at) VALUES ('a','img','img','image/png',6,'x','ready','u',now()),('a','tmp','tmp','image/png',8,null,'pending','u',now());`)
	require.NoError(t, err)
	repo := db.Drops()
	n, err := repo.RetainedBytes(ctx, "a")
	require.NoError(t, err)
	require.EqualValues(t, 27, n)
	_, err = db.db.ExecContext(ctx, `UPDATE drops SET archived_at=now(), archived_bytes=27 WHERE id='a'`)
	require.NoError(t, err)
	require.ErrorIs(t, db.Assets().Release(ctx, "a", "img"), store.ErrNotFound)
	require.ErrorIs(t, db.Assets().Reserve(ctx, &store.Asset{DropID: "a", ID: "new", Size: 1}, 100), store.ErrNotFound)
	_, err = db.Docs().DeleteCollection(ctx, "a", "notes")
	require.ErrorIs(t, err, store.ErrNotFound)
	count, err := repo.CountLiveByOwner(ctx, "u")
	require.NoError(t, err)
	require.Equal(t, 1, count)
	used, err := repo.SumUsedBytesByOwner(ctx, "u", "")
	require.NoError(t, err)
	require.Zero(t, used)
	names, err := repo.ExistingSlugs(ctx, []string{"alpha"})
	require.NoError(t, err)
	require.True(t, names["alpha"])
	active, err := repo.ListByOwner(ctx, "u", store.ListOptions{})
	require.NoError(t, err)
	require.Len(t, active.Items, 1)
	require.Equal(t, "unpublished", active.Items[0].State())
	page, err := repo.ListAll(ctx, store.ListOptions{State: "archived", WithStateCounts: true, MinLiveBytes: 12})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "archived", page.Items[0].State())
	require.EqualValues(t, 27, page.Items[0].ArchivedBytes)
	all, err := repo.ListAll(ctx, store.ListOptions{State: "all", WithStateCounts: true, Limit: 1})
	require.NoError(t, err)
	require.Len(t, all.Items, 1)
	require.Equal(t, 1, all.StateCounts["archived"])
	require.Equal(t, 1, all.StateCounts["unpublished"])
	require.Equal(t, 2, all.StateCounts["all"])
	require.NoError(t, repo.SetOwner(ctx, "a", "v", time.Now()))
	stats, err := repo.OwnerStats(ctx, []string{"u", "v"})
	require.NoError(t, err)
	require.Zero(t, stats["u"].ArchivedBytes)
	require.EqualValues(t, 27, stats["v"].ArchivedBytes)
	require.Zero(t, stats["v"].LiveBytes)
}
