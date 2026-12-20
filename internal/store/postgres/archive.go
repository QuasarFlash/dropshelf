package postgres

import (
	"context"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// RetainedBytes counts every stored version once. Pending uploads are reservations,
// and the current version already appears in deploys.
func (r *drops) RetainedBytes(ctx context.Context, id string) (int64, error) {
	var n int64
	err := r.q.QueryRowContext(ctx, `SELECT
  COALESCE((SELECT sum(total_bytes) FROM deploys WHERE drop_id=$1 AND purged_at IS NULL
    AND status IN ('live','superseded','ready')),0)
  + COALESCE((SELECT bytes FROM db_usage WHERE drop_id=$1),0)
  + COALESCE((SELECT sum(size) FROM drop_assets WHERE drop_id=$1 AND status='ready'),0)`, id).Scan(&n)
	return n, err
}

func (r *drops) stateCounts(ctx context.Context, where string, args []any) (map[string]int, error) {
	var online, unpublished, archived int
	err := r.q.QueryRowContext(ctx, `SELECT
 count(*) FILTER (WHERE archived_at IS NULL AND current_deploy_id IS NOT NULL),
 count(*) FILTER (WHERE archived_at IS NULL AND current_deploy_id IS NULL),
 count(*) FILTER (WHERE archived_at IS NOT NULL)
 FROM drops WHERE `+where, args...).Scan(&online, &unpublished, &archived)
	if err != nil {
		return nil, err
	}
	return map[string]int{store.StateOnline: online, store.StateUnpublished: unpublished, store.StateArchived: archived, store.StateAll: online + unpublished + archived}, nil
}

func (r *drops) LockDrop(ctx context.Context, id string) (*store.Drop, error) {
	if !r.inTx {
		return nil, store.ErrOutsideTx
	}
	return scanDrop(r.q.QueryRowContext(ctx, `SELECT `+dropCols+` FROM drops WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id))
}

// ArchiveBusy also covers pruning that has already started. A version with a purging
// marker might already be missing objects, even if the worker lost its lease.
func (r *drops) ArchiveBusy(ctx context.Context, id string, now time.Time) (bool, error) {
	var busy bool
	err := r.q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM deploys WHERE drop_id=$1 AND (status IN ('planned','pending') OR
 (status IN ('ready','superseded') AND purged_at IS NULL AND (purging_at IS NOT NULL OR lease_until >= $2))))
 OR EXISTS(SELECT 1 FROM drop_assets WHERE drop_id=$1 AND status='pending')`, id, ms(now)).Scan(&busy)
	return busy, err
}

func (r *drops) SetArchive(ctx context.Context, id string, at, deadline, expiry *time.Time, bytes int64, now time.Time) error {
	if !r.inTx {
		return store.ErrOutsideTx
	}
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET archived_at=$2,archive_expires_at=$3,expires_at=$4,
 archived_bytes=$5,updated_at=$6,archive_generation=archive_generation+1
 WHERE id=$1 AND deleted_at IS NULL AND (archived_at IS NULL) = ($2::timestamptz IS NOT NULL)`,
		id, msPtr(at), msPtr(deadline), msPtr(expiry), bytes, ms(now))
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// Serialise changes to retained bytes with archive's FOR UPDATE without
// preventing independent document and asset transactions on the same drop.
func lockActiveDrop(ctx context.Context, q querier, id string) error {
	generation, required := store.DropGeneration(ctx)
	var active bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM drops WHERE id=$1 AND archived_at IS NULL AND (NOT $2 OR archive_generation=$3) FOR KEY SHARE)`, id, required, generation).Scan(&active)
	if err == nil && !active {
		return store.ErrNotFound
	}
	return err
}
