package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func TestServerInfo(t *testing.T) {
	db := newSchema(t)
	info, err := db.ServerInfo(context.Background())
	require.NoError(t, err)
	require.Regexp(t, `^\d+(\.\d+)?$`, info.Version)
	require.WithinDuration(t, time.Now(), info.Now, 5*time.Second)
}

func TestDiagnostics(t *testing.T) {
	ctx := context.Background()
	db := newSchema(t)
	require.NoError(t, db.Migrate(ctx))
	now := time.Now().UTC().Truncate(time.Second)
	users := db.Users()
	require.NoError(t, users.Create(ctx, &store.User{ID: "U1", Email: "a@example.com", CreatedAt: now, LastLoginAt: now}))
	require.NoError(t, users.Create(ctx, &store.User{ID: "U2", Email: "b@example.com", CreatedAt: now, LastLoginAt: now}))
	require.NoError(t, users.SetDisabled(ctx, "U2", &now))

	drop := func(id, vis string) {
		require.NoError(t, db.Drops().Create(ctx, &store.Drop{ID: id, Slug: "s-" + id, Type: store.TypeSite, OwnerID: "U1",
			Visibility: vis, CreatedAt: now, UpdatedAt: now}))
	}
	drop("D1", store.VisibilityPublic)
	drop("D2", store.VisibilityPublic)
	drop("D3", store.VisibilityPrivate)
	drop("D4", store.VisibilityPublic)
	_, err := db.db.ExecContext(ctx, `UPDATE drops SET deleted_at = $1 WHERE id = 'D4'`, now)
	require.NoError(t, err)

	deploy := func(id, drop string, st store.DeployStatus, at time.Time) *store.Deploy {
		d := &store.Deploy{ID: id, DropID: drop, Status: st, Source: "api", CreatedBy: "U1", CreatedAt: at}
		if st == store.DeployFailed {
			fin := at
			d.FinishedAt = &fin
		}
		if st == store.DeployPending {
			lease := now.Add(time.Hour)
			d.LeaseUntil = &lease
		}
		require.NoError(t, db.Deploys().Create(ctx, d))
		return d
	}
	deploy("V1", "D1", store.DeployLive, now)
	deploy("V2", "D1", store.DeployReady, now)
	deploy("V3", "D1", store.DeploySuperseded, now)
	purged := deploy("V4", "D2", store.DeploySuperseded, now)
	purged.PurgedAt = &now
	require.NoError(t, db.Deploys().Update(ctx, purged))
	deploy("V5", "D2", store.DeployPending, now)
	deploy("V6", "D3", store.DeployFailed, now.Add(-2*24*time.Hour))
	deploy("V7", "D3", store.DeployFailed, now.Add(-10*24*time.Hour))
	late := deploy("V9", "D3", store.DeployFailed, now.Add(-10*24*time.Hour)) // made ten days ago, failed yesterday
	yesterday := now.Add(-24 * time.Hour)
	late.FinishedAt = &yesterday
	require.NoError(t, db.Deploys().Update(ctx, late))
	deploy("V10", "D3", store.DeployFailed, now.Add(time.Hour)) // after now
	late2 := deploy("V13", "D3", store.DeployFailed, now.Add(-9*24*time.Hour))
	late2.FinishedAt = &yesterday
	require.NoError(t, db.Deploys().Update(ctx, late2))
	deploy("V11", "D1", store.DeploySuperseded, now)
	_, err = db.db.ExecContext(ctx, `UPDATE deploys SET purging_at = $1 WHERE id = 'V11'`, now)
	require.NoError(t, err)
	deploy("V12", "D1", store.DeployPlanned, now)
	_, err = db.db.ExecContext(ctx, `CREATE TABLE someone_elses_customers (id int)`)
	require.NoError(t, err)
	deploy("V8", "D4", store.DeployLive, now) // a deleted drop's version is not kept

	asset := func(dropID, id string) *store.Asset {
		a := &store.Asset{DropID: dropID, ID: id, Name: id + ".png", ContentType: "image/png", Size: 1, Status: store.AssetPending, CreatedBy: "U1", CreatedAt: now}
		require.NoError(t, db.Assets().Reserve(ctx, a, 100))
		return a
	}
	asset("D1", "A1")
	asset("D1", "A2")
	asset("D4", "A3")
	require.NoError(t, db.Assets().MarkReady(ctx, "D1", "A1", "abc"))
	require.NoError(t, db.Assets().MarkReady(ctx, "D4", "A3", "def"))

	d, err := db.Diagnostics(ctx, now)
	require.NoError(t, err)
	require.Equal(t, 2, d.Members)
	require.Equal(t, 1, d.MembersDisabled)
	require.Equal(t, map[string]int{store.TypeSite: 3}, d.DropsByType)
	require.Equal(t, map[string]int{store.VisibilityPublic: 2, store.VisibilityPrivate: 1}, d.DropsByVisibility)
	require.Equal(t, 3, d.Versions, "live, ready and superseded, not purged, pending, failed or of a deleted drop")
	require.Equal(t, 1, d.Assets, "ready, and not of a deleted drop")
	require.Equal(t, 3, d.FailedDeploys7d, "failed in the 7 days before now, by when they failed")
	require.Positive(t, d.DatabaseBytes)
	require.Contains(t, d.TableRows, "drops")
	require.NotContains(t, d.TableRows, "", "rows are keyed by table name")
	require.NotContains(t, d.TableRows, "someone_elses_customers", "only dropshelf's own tables are counted")
}
