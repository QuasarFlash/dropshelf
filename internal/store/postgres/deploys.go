package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type deploys struct{ q querier }

// reserved_bytes is in the column list, so Create writes it and every read returns it, and not in
// the SET list of the writes below, so no later write can change what a pending row reserves.
//
// purging_at is read with the rest and inserted with none of it: MarkPurging is its only writer.
const deployInsertCols = "id, drop_id, status, file_count, total_bytes, source, created_by, error, created_at, finished_at, superseded_at, purged_at, lease_until, reserved_bytes, note, base_id, plan, publish_wanted, version"

const deployCols = deployInsertCols + ", purging_at, held_by"

func scanDeploy(r scanner) (*store.Deploy, error) {
	var d store.Deploy
	var status string
	var errText sql.NullString
	var finished, superseded, purged, lease, purging sql.NullTime
	var base, held sql.NullString
	if err := r.Scan(&d.ID, &d.DropID, &status, &d.FileCount, &d.TotalBytes, &d.Source, &d.CreatedBy, &errText,
		&d.CreatedAt, &finished, &superseded, &purged, &lease, &d.ReservedBytes, &d.Note, &base, &d.Plan, &d.PublishWanted, &d.Version, &purging, &held); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	d.Status = store.DeployStatus(status)
	d.Error = errText.String
	d.CreatedAt = d.CreatedAt.UTC()
	d.FinishedAt, d.SupersededAt, d.PurgedAt, d.LeaseUntil = timePtr(finished), timePtr(superseded), timePtr(purged), timePtr(lease)
	d.PurgingAt = timePtr(purging)
	if base.Valid {
		d.BaseID = &base.String
	}
	if held.Valid {
		d.HeldBy = &held.String
	}
	return &d, nil
}

func scanDeploys(rows *sql.Rows) ([]store.Deploy, error) {
	// rows.Err below is what reports a failure in the iteration; Close only releases the connection
	// and repeats that same error, so it has nothing of its own to say.
	defer func() { _ = rows.Close() }()
	var out []store.Deploy
	for rows.Next() {
		d, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (r *deploys) Create(ctx context.Context, d *store.Deploy) error {
	// The version is assigned in the insert, rather than by the caller. A separate SELECT MAX would
	// be a second statement under a second snapshot, and nothing makes the caller hold a lock that
	// serialises two inserts for one drop: Create and Redeploy insert under the owner lock, but an
	// admin's upload takes none, and the store cannot know which it is serving. This driver's
	// statements are READ COMMITTED, so two overlapping inserts can read the same MAX and the loser
	// is refused by deploys_drop_version.
	//
	// A conflict here is a lost race, so it is retried once with a fresh snapshot: the retry is a
	// new statement, its MAX includes the row it lost to, and it takes the number after it. Nothing
	// rests on which of the two indexes fires first.
	err := retryOnVersionConflict(ctx, r.q, func() error { return r.insert(ctx, d) })
	// Both unique indexes on this table can fire here and they mean opposite things, so the
	// translation lives in one tested function rather than inline.
	return createDeployErr(err, d.DropID)
}

// insert is one attempt at Create's insert. It is a method of its own so the retry above re-runs
// the whole statement, subquery included, rather than reusing a number read under the snapshot that
// has just been beaten.
func (r *deploys) insert(ctx context.Context, d *store.Deploy) error {
	// A redeploy holds the drop lock. If a flip needs that lock to commit, waiting
	// on its pending index entry would deadlock. Refuse a visible pending row
	// before inserting. The unique index still guards concurrent inserts.
	err := r.q.QueryRowContext(ctx, `INSERT INTO deploys (`+deployInsertCols+`)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, CASE WHEN $3 IN ('planned', 'pending') THEN $17::jsonb ELSE NULL END, $18,
		       CASE WHEN $3 = 'planned' THEN 0 ELSE (SELECT COALESCE(MAX(version), 0) + 1 FROM deploys WHERE drop_id = $19) END
		WHERE $3 <> 'pending' OR NOT EXISTS (SELECT 1 FROM deploys WHERE drop_id = $19 AND status = 'pending')
		RETURNING version`,
		d.ID, d.DropID, string(d.Status), d.FileCount, d.TotalBytes, d.Source, d.CreatedBy, nullStr(d.Error),
		ms(d.CreatedAt), msPtr(d.FinishedAt), msPtr(d.SupersededAt), msPtr(d.PurgedAt), msPtr(d.LeaseUntil),
		d.ReservedBytes, d.Note, nullStrPtr(d.BaseID), nullBytes(d.Plan), d.PublishWanted, d.DropID).Scan(&d.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrConflict
	}
	return err
}

// retryOnVersionConflict runs attempt, and runs it a second time if the first lost the version
// race. The usual loser waits on the winner's index entry and so only sees the conflict after the
// winner has committed, which means the retry's MAX already includes it.
//
// One retry is a bound, not a proof that the second attempt cannot lose too. A third writer can
// take the next number during the retry's own window between its subquery and its index check,
// which is the original race again. So a second conflict does not establish a broken invariant; it
// only makes that overwhelmingly the likely explanation, since it takes a second lost race inside
// one retry to produce it any other way. It is returned rather than retried further because an
// error an operator reads is the better answer to a state nobody predicted: createDeployErr puts it
// in front of them instead of spinning against a number that may never come free.
func retryOnVersionConflict(ctx context.Context, q querier, attempt func() error) error {
	usable, err := attemptOnce(ctx, q, attempt)
	if usable && isVersionConflict(err) {
		_, err = attemptOnce(ctx, q, attempt)
	}
	return err
}

// attemptOnce runs attempt, inside a savepoint when q is a transaction, and reports whether the
// transaction is still usable afterwards, which is what decides whether the retry above may run at
// all.
//
// The savepoint is what keeps the retry's error legible. On this driver a failed statement aborts
// the transaction around it, so a second attempt on the same *sql.Tx fails with 25P02, "current
// transaction is aborted", and that placeholder is then what reaches createDeployErr and the log
// instead of the 23505 and the constraint name that say what actually fired, in exactly the case
// the retry exists to make legible. Rolling back to a savepoint puts the transaction back where the
// attempt found it, so the retry runs for real and its own error is the database's.
//
// Outside a transaction there is nothing to abort and nothing to establish, so the attempt runs as
// it is. The name is the one this driver uses everywhere; savepointName says why establishing it
// again inside an enclosing DB.Savepoint behaves like the stack it is.
func attemptOnce(ctx context.Context, q querier, attempt func() error) (usable bool, err error) {
	tx, inTx := q.(*sql.Tx)
	if !inTx {
		return true, attempt()
	}
	if _, serr := tx.ExecContext(ctx, "SAVEPOINT "+savepointName); serr != nil {
		return false, fmt.Errorf("postgres: savepoint: %w", serr)
	}
	err = attempt()
	if err != nil {
		// The rollback is what makes the transaction usable again, so a rollback that itself fails is
		// reported alongside the attempt's error rather than hidden behind it, and the transaction is
		// reported unusable so that no retry runs against it.
		if _, rerr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+savepointName); rerr != nil {
			return false, errors.Join(err, fmt.Errorf("postgres: rollback to savepoint: %w", rerr))
		}
	}
	// Rolling back to a savepoint leaves it established, so a second attempt would stack another of
	// the same name. The scope is over on both paths, so it is released on both.
	if _, rerr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+savepointName); rerr != nil {
		return false, errors.Join(err, fmt.Errorf("postgres: release savepoint: %w", rerr))
	}
	return true, err
}

// createDeployErr translates an insert failure. The deploys table has two unique indexes and they
// mean opposite things: deploys_one_pending is a state the author can act on, "wait for the deploy
// that is running", and deploys_drop_version is a broken invariant that has to reach a log instead
// of being dressed up as that state.
func createDeployErr(err error, dropID string) error {
	if isVersionConflict(err) {
		return fmt.Errorf("postgres: deploy version conflict for drop %s: %w", dropID, err)
	}
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r *deploys) Get(ctx context.Context, id string) (*store.Deploy, error) {
	return scanDeploy(r.q.QueryRowContext(ctx, `SELECT `+deployCols+` FROM deploys WHERE id = $1`, id))
}

func (r *deploys) GetMany(ctx context.Context, ids []string) (map[string]*store.Deploy, error) {
	out := map[string]*store.Deploy{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.q.QueryContext(ctx, `SELECT `+deployCols+` FROM deploys WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		d, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out[d.ID] = d
	}
	return out, rows.Err()
}

func (r *deploys) StatusOf(ctx context.Context, id string) (store.DeployStatus, error) {
	var status store.DeployStatus
	err := r.q.QueryRowContext(ctx, `SELECT status FROM deploys WHERE id = $1`, id).Scan(&status)
	return status, notFoundIfNoRows(err)
}

func (r *deploys) DeployByVersion(ctx context.Context, dropID string, version int) (*store.Deploy, error) {
	row := r.q.QueryRowContext(ctx, `SELECT `+deployCols+` FROM deploys WHERE drop_id = $1 AND version = $2 AND version > 0`, dropID, version)
	return scanDeploy(row)
}

// deploySet and deployArgs are the mutable columns and their values, shared by the whole-row write
// and the conditional one so the two can never come to write different columns.
//
// purged_at only ever goes from null to a time. A caller holding a copy read before the purge
// finished carries a null there, and writing it back would say the objects are still present when
// they are gone, so the stored stamp wins over a null.
//
// plan is kept only while the row is planned or pending, which is all the upload path reads it for.
// Any write that leaves the row in another status stores NULL instead, whatever the caller's copy
// still holds, so a finished version does not carry its file map into every later read of the
// drop's history.
const deploySet = `status = $1, file_count = $2, total_bytes = $3, source = $4, error = $5,
	finished_at = $6, superseded_at = $7, purged_at = COALESCE(purged_at, $8), lease_until = $9, held_by = $10,
	plan = CASE WHEN $1 IN ('planned', 'pending') THEN $11::jsonb ELSE NULL END`

func deployArgs(d *store.Deploy) []any {
	return []any{string(d.Status), d.FileCount, d.TotalBytes, d.Source, nullStr(d.Error),
		msPtr(d.FinishedAt), msPtr(d.SupersededAt), msPtr(d.PurgedAt), msPtr(d.LeaseUntil), nullStrPtr(d.HeldBy), nullBytes(d.Plan), d.ID}
}

func (r *deploys) Update(ctx context.Context, d *store.Deploy) error {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET `+deploySet+` WHERE id = $12`, deployArgs(d)...)
	if isUnique(err) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// Transition is Update with the status the caller read in the WHERE clause, which is the whole of
// the difference: this driver's transactions are READ COMMITTED, so a re-read inside one takes no
// row lock and the row can move between the read and the write. store.DeployRepo has the two
// interleavings that made this conditional rather than careful.
func (r *deploys) Transition(ctx context.Context, d *store.Deploy, from store.DeployStatus) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET `+deploySet+` WHERE id = $12 AND status = $13`,
		append(deployArgs(d), string(from))...)
	if isUnique(err) {
		return false, store.ErrConflict
	}
	if err != nil {
		return false, err
	}
	return affected(res)
}

// TransitionUnleased is Transition with the reaper's claim excluded in the same statement: the
// stored row must hold no lease that is still live at now. store.DeployRepo says why the lease is
// the only thing that says a finished version is being purged, and why this is a method of its own
// rather than a condition on Transition.
//
// A row whose purge has started or finished is refused as well, lease or none: its objects are going
// or gone, and a lease that lapsed mid-purge must not make it publishable.
func (r *deploys) TransitionUnleased(ctx context.Context, d *store.Deploy, from store.DeployStatus, now time.Time) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET `+deploySet+`
		WHERE id = $12 AND status = $13 AND (lease_until IS NULL OR lease_until < $14)
			AND purging_at IS NULL AND purged_at IS NULL`,
		append(deployArgs(d), string(from), ms(now))...)
	if isUnique(err) {
		return false, store.ErrConflict
	}
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *deploys) MarkPurging(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET purging_at = COALESCE(purging_at, $1)
		WHERE id = $2 AND status NOT IN ('live', 'pending') AND purged_at IS NULL
            AND (status='failed' OR EXISTS (SELECT 1 FROM drops WHERE id=deploys.drop_id AND archived_at IS NULL FOR SHARE))
			AND lease_until IS NOT NULL AND lease_until >= $1`, ms(now), id)
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *deploys) RenewLease(ctx context.Context, id string, until time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET lease_until = $1 WHERE id = $2`, ms(until), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// RenewLeaseHeld is RenewLease with the caller's claim in the WHERE clause: the stored lease has to
// be one that is still live at now. store.DeployRepo says why a pass that has outrun its lease must
// not be able to extend it.
func (r *deploys) RenewLeaseHeld(ctx context.Context, id string, now, until time.Time) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET lease_until = $1
		WHERE id = $2 AND lease_until IS NOT NULL AND lease_until >= $3`, ms(until), id, ms(now))
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *deploys) Reserve(ctx context.Context, id string, bytes int64) error {
	res, err := r.q.ExecContext(ctx, `UPDATE deploys SET reserved_bytes = $1 WHERE id = $2 AND status IN ('pending', 'planned')`, bytes, id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// AssignVersion numbers a planned deploy as Create numbers an insert, in one statement whose
// subquery reads the drop's highest number, retried once on a lost race (retryOnVersionConflict says
// why once). A row that already has a number keeps it.
func (r *deploys) AssignVersion(ctx context.Context, id string) (int, error) {
	var n int
	err := retryOnVersionConflict(ctx, r.q, func() error {
		return r.q.QueryRowContext(ctx, `UPDATE deploys d SET version = CASE WHEN d.version > 0 THEN d.version
				ELSE (SELECT COALESCE(MAX(x.version), 0) + 1 FROM deploys x WHERE x.drop_id = d.drop_id) END
			WHERE d.id = $1 RETURNING d.version`, id).Scan(&n)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	if isVersionConflict(err) {
		return 0, fmt.Errorf("postgres: version of deploy %s: %w", id, err)
	}
	return n, err
}

// ListByDrop leaves out planned rows, which are not versions yet, and the closed plans that never
// became one (abandoned or expired, failed with no number). It orders by version rather than by created_at: created_at is taken before the insert, so
// two redeploys that stall between timestamp and commit can land in the opposite order to their
// timestamps. The version is strictly monotonic and is what the reader is looking at.
func (r *deploys) ListByDrop(ctx context.Context, dropID string) ([]store.Deploy, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+deployCols+` FROM deploys WHERE drop_id = $1 AND status <> 'planned' AND version > 0 ORDER BY version DESC`, dropID)
	if err != nil {
		return nil, err
	}
	return scanDeploys(rows)
}

func (r *deploys) ClaimExpiredPlans(ctx context.Context, now, leaseUntil time.Time, limit int) ([]store.Deploy, error) {
	rows, err := r.q.QueryContext(ctx, `UPDATE deploys SET lease_until = $1
		WHERE id IN (SELECT id FROM deploys WHERE status = 'planned' AND (plan->>'expiresAt')::timestamptz <= $2
			AND (lease_until IS NULL OR lease_until < $2)
			ORDER BY created_at LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING `+deployCols, ms(leaseUntil), ms(now), limit)
	if err != nil {
		return nil, err
	}
	return scanDeploys(rows)
}

func (r *deploys) ClaimLapsedPending(ctx context.Context, now, leaseUntil time.Time, limit int) ([]store.Deploy, error) {
	rows, err := r.q.QueryContext(ctx, `UPDATE deploys SET lease_until = $1
		WHERE id IN (SELECT id FROM deploys WHERE status = 'pending' AND lease_until IS NOT NULL AND lease_until < $2
			ORDER BY lease_until LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING `+deployCols, ms(leaseUntil), ms(now), limit)
	if err != nil {
		return nil, err
	}
	return scanDeploys(rows)
}

// ClaimUnpurged ranks each drop's candidates by creation, newest first, and claims only those beyond
// keep, past the cutoff and unleased.
//
// The rank cannot be locked where it is computed: FOR UPDATE over a query carrying a window function
// is refused outright, with "FOR UPDATE is not allowed with window functions". What is refused is
// that direct form, and only it. Selecting the ranked ids and then locking the rows they name, which
// is the layer between the ranked subquery and the outer UPDATE below, is an ordinary locked scan of
// deploys and is accepted: the plan puts LockRows under the Limit, so the limit counts rows actually
// locked, and SKIP LOCKED passes over a row another replica holds instead of queueing behind it.
//
// Two things follow, and both of them are why the lock is here rather than left out. A contending
// replica skips rather than blocks, so a pass does not spend its tick waiting on rows somebody else
// is already purging. And two multi-row claims cannot deadlock against each other: without the lock
// each UPDATE takes its target rows in whatever order its own HashAggregate yields them, two
// snapshots can yield different orders, and Postgres breaks that cycle with a 40P01 after
// deadlock_timeout. The versions pass runs this claim outside a transaction, so a 40P01 would fail
// the whole pass and leave the work until the next tick.
//
// The lease condition is repeated in the outer UPDATE all the same. SKIP LOCKED only passes over
// locks a transaction still holds; a replica that committed a moment ago holds nothing, and its
// lease is visible only in the committed row. Under READ COMMITTED an UPDATE that meets a row
// another transaction has just written re-evaluates its own WHERE clause against that committed
// version, and the outer condition is what sees the winner's lease there and drops the row. Nothing
// but lease_until is ever written here, and lease_until is in no part of the ranking, so the
// candidate set cannot shift underneath a caller either.
func (r *deploys) ClaimUnpurged(ctx context.Context, statuses []store.DeployStatus, cutoff, now, leaseUntil time.Time, keep, limit int) ([]store.Deploy, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	in := make([]string, len(statuses))
	args := []any{ms(leaseUntil)}
	for i, s := range statuses {
		in[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, string(s))
	}
	n := len(statuses)
	args = append(args, keep, ms(cutoff), ms(now), limit, ms(now))
	rows, err := r.q.QueryContext(ctx, fmt.Sprintf(`UPDATE deploys SET lease_until = $1
		WHERE id IN (
			SELECT id FROM deploys WHERE id IN (
				SELECT id FROM (
					SELECT id, COALESCE(superseded_at, finished_at, created_at) AS ended,
						ROW_NUMBER() OVER (PARTITION BY drop_id ORDER BY created_at DESC, id DESC) AS rank
					FROM deploys WHERE status IN (%s) AND purged_at IS NULL
				) c WHERE rank > $%d AND ended <= $%d
			) AND (lease_until IS NULL OR lease_until < $%d)
			ORDER BY COALESCE(superseded_at, finished_at, created_at) LIMIT $%d
			FOR UPDATE SKIP LOCKED
		) AND (lease_until IS NULL OR lease_until < $%d)
		RETURNING `+deployCols, strings.Join(in, ", "), n+2, n+3, n+4, n+5, n+6), args...)
	if err != nil {
		return nil, err
	}
	return scanDeploys(rows)
}

func (r *deploys) DeleteByDrop(ctx context.Context, dropID string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM deploys WHERE drop_id = $1`, dropID)
	return err
}

// Waiting reads every listed drop's waiting version in one statement: DISTINCT ON keeps the viewer's
// newest draft per drop. A draft is its author's branch (design 2026-11-11 section 6.9), so another
// member's publish does not end its wait; a version the viewer published after it does.
func (r *deploys) Waiting(ctx context.Context, dropIDs []string, viewerID string) (map[string]store.WaitingVersion, error) {
	out := map[string]store.WaitingVersion{}
	if len(dropIDs) == 0 {
		return out, nil
	}
	rows, err := r.q.QueryContext(ctx, `SELECT DISTINCT ON (d.drop_id) d.drop_id, d.id, d.version
		FROM deploys d
		WHERE d.drop_id = ANY($1) AND d.status = 'ready' AND d.purged_at IS NULL AND d.purging_at IS NULL
			AND d.created_by = $2
			AND NOT EXISTS (SELECT 1 FROM deploys m WHERE m.drop_id = d.drop_id AND m.created_by = $2
				AND m.status IN ('live', 'superseded') AND m.version > d.version)
		ORDER BY d.drop_id, d.version DESC`, dropIDs, viewerID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var dropID string
		var w store.WaitingVersion
		if err := rows.Scan(&dropID, &w.ID, &w.Version); err != nil {
			return nil, err
		}
		out[dropID] = w
	}
	return out, rows.Err()
}

// Root follows base_id from id to the first version that is or was live (design 2026-11-11 section
// 6.2). The walk is bounded, so a cycle no write can make still cannot hang a request.
func (r *deploys) Root(ctx context.Context, id string) (*store.Deploy, error) {
	row := r.q.QueryRowContext(ctx, `WITH RECURSIVE chain(id, base_id, status, depth) AS (
			SELECT id, base_id, status, 0 FROM deploys WHERE id = $1
			UNION ALL
			SELECT d.id, d.base_id, d.status, c.depth + 1 FROM deploys d JOIN chain c ON d.id = c.base_id
			WHERE c.status NOT IN ('live', 'superseded') AND c.depth < 1000
		)
		SELECT `+deployCols+` FROM deploys WHERE id = (
			SELECT id FROM chain WHERE status IN ('live', 'superseded') ORDER BY depth LIMIT 1)`, id)
	d, err := scanDeploy(row)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return d, err
}

// ClaimPrunable is store.DeployRepo's. The rows it may take are found first, then leased with the
// same skip-locked, lease-checked update ClaimUnpurged uses.
func (r *deploys) ClaimPrunable(ctx context.Context, q store.PruneQuery) ([]store.Deploy, error) {
	rows, err := r.q.QueryContext(ctx, `WITH RECURSIVE walk(cur, depth) AS (
			SELECT base_id, 0 FROM deploys WHERE status = 'ready' AND purged_at IS NULL AND base_id IS NOT NULL
			UNION
			SELECT x.base_id, w.depth + 1 FROM walk w JOIN deploys x ON x.id = w.cur
			WHERE x.status NOT IN ('live', 'superseded') AND x.base_id IS NOT NULL AND w.depth < 1000
		), roots AS (
			SELECT x.id FROM walk w JOIN deploys x ON x.id = w.cur WHERE x.status IN ('live', 'superseded')
		), candidates AS (
			-- Files may already be gone. Finish interrupted purges even if the
			-- version now ranks higher or a new draft names it as its base.
			SELECT id FROM deploys WHERE status IN ('ready', 'superseded') AND purging_at IS NOT NULL AND purged_at IS NULL
			UNION
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY drop_id ORDER BY COALESCE(superseded_at, finished_at, created_at) DESC, id DESC) AS rank
				FROM deploys WHERE status = 'superseded' AND purged_at IS NULL
			) s WHERE rank > $1 AND id NOT IN (SELECT id FROM roots)
			UNION
			SELECT id FROM (
				SELECT r.id, ROW_NUMBER() OVER (PARTITION BY r.drop_id ORDER BY r.created_at DESC, r.id DESC) AS rank
				FROM deploys r WHERE r.status = 'ready' AND r.purged_at IS NULL
				-- A draft its own author built on again is replaced: it goes by the rule below, and does
				-- not count against keepDrafts while it waits out the grace.
				AND NOT EXISTS (SELECT 1 FROM deploys n WHERE n.base_id = r.id AND n.drop_id = r.drop_id AND n.created_by = r.created_by
					AND n.status IN ('ready', 'live', 'superseded'))
			) d WHERE rank > $2
			UNION
			SELECT d.id FROM deploys d JOIN deploys n ON n.base_id = d.id AND n.drop_id = d.drop_id AND n.created_by = d.created_by
			WHERE d.status = 'ready' AND d.purged_at IS NULL AND n.status IN ('ready', 'live', 'superseded') AND n.finished_at <= $3
		)
		UPDATE deploys SET lease_until = $4
		WHERE id IN (
			SELECT id FROM deploys WHERE id IN (SELECT id FROM candidates)
            AND NOT EXISTS (SELECT 1 FROM drops s WHERE s.id = deploys.drop_id AND s.archived_at IS NOT NULL)
			AND purged_at IS NULL AND status IN ('ready', 'superseded')
			AND COALESCE(superseded_at, finished_at, created_at) <= $3
			AND (lease_until IS NULL OR lease_until < $5)
			ORDER BY COALESCE(superseded_at, finished_at, created_at) LIMIT $6
			FOR UPDATE SKIP LOCKED
		) AND (lease_until IS NULL OR lease_until < $5)
		RETURNING `+deployCols,
		q.KeepHistory, q.KeepDrafts, ms(q.Cutoff), ms(q.LeaseUntil), ms(q.Now), q.Limit)
	if err != nil {
		return nil, err
	}
	return scanDeploys(rows)
}
