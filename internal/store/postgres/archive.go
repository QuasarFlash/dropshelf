package postgres

import (
	"context"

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
