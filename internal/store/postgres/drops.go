package postgres

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// drops reads and writes the drops table. inTx says whether q is a transaction, which is what
// LockOwner requires; see store.DropRepo.
type drops struct {
	q    querier
	inTx bool
}

const dropCols = "id, slug, owner_id, current_deploy_id, retention_days, expires_at, created_at, updated_at, deleted_at, deleted_reason, lease_until, visibility, type, name, description, archived_at, archive_expires_at, archive_generation, archived_bytes"

// Listings can append a total or a bookmark time after the drop columns.
func scanDrop(r scanner, extra ...any) (*store.Drop, error) {
	var s store.Drop
	var cur, reason, name, description sql.NullString
	var days sql.NullInt64
	var expires, deleted, lease, archived, deadline sql.NullTime
	dest := append([]any{&s.ID, &s.Slug, &s.OwnerID, &cur, &days, &expires, &s.CreatedAt, &s.UpdatedAt,
		&deleted, &reason, &lease, &s.Visibility, &s.Type, &name, &description,
		&archived, &deadline, &s.ArchiveGeneration, &s.ArchivedBytes}, extra...)
	if err := r.Scan(dest...); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	if cur.Valid {
		v := cur.String
		s.CurrentDeployID = &v
	}
	if name.Valid {
		v := name.String
		s.Name = &v
	}
	if description.Valid {
		v := description.String
		s.Description = &v
	}
	if days.Valid {
		v := int(days.Int64)
		s.RetentionDays = &v
	}
	s.DeletedReason = reason.String
	s.ArchivedAt, s.ArchiveExpiresAt = timePtr(archived), timePtr(deadline)
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	s.ExpiresAt, s.DeletedAt, s.LeaseUntil = timePtr(expires), timePtr(deleted), timePtr(lease)
	return &s, nil
}

func scanDrops(rows *sql.Rows, extra ...any) ([]store.Drop, error) {
	// rows.Err below is what reports a failure in the iteration; Close only releases the connection
	// and repeats that same error, so it has nothing of its own to say.
	defer func() { _ = rows.Close() }()
	var out []store.Drop
	for rows.Next() {
		s, err := scanDrop(rows, extra...)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (r *drops) Create(ctx context.Context, s *store.Drop) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO drops (`+dropCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,$16,$17,$18,$19)`,
		s.ID, s.Slug, s.OwnerID, nullStrPtr(s.CurrentDeployID), nullInt(s.RetentionDays), msPtr(s.ExpiresAt),
		ms(s.CreatedAt), ms(s.UpdatedAt), msPtr(s.DeletedAt), nullStr(s.DeletedReason), msPtr(s.LeaseUntil), visibilityOrPublic(s.Visibility), s.Type,
		nullStrPtr(s.Name), nullStrPtr(s.Description), msPtr(s.ArchivedAt), msPtr(s.ArchiveExpiresAt), s.ArchiveGeneration, s.ArchivedBytes)
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r *drops) Get(ctx context.Context, id string) (*store.Drop, error) {
	return scanDrop(r.q.QueryRowContext(ctx, `SELECT `+dropCols+` FROM drops WHERE id = $1`, id))
}

func (r *drops) GetBySlug(ctx context.Context, slug string) (*store.Drop, error) {
	d, err := r.Reserved(ctx, slug)
	if err == nil && d.ArchivedAt != nil {
		return nil, store.ErrNotFound
	}
	return d, err
}

func (r *drops) Reserved(ctx context.Context, slug string) (*store.Drop, error) {
	return scanDrop(r.q.QueryRowContext(ctx, `SELECT `+dropCols+` FROM drops WHERE slug = $1 AND deleted_at IS NULL`, slug))
}

// GetBySlugIncludingDeleted answers the drop host's lookup: the live row when there is one, else the
// newest deleted one. The first sort key is a boolean, false for a live row, so ascending puts that
// row ahead of every deleted one, and drops_slug_live allows at most one of them, so nothing after
// the first key can change the answer when a live row exists. Among deleted rows the second key
// orders by deleted_at descending; their deleted_at is never null, so the driver's choice of where
// nulls sort never comes into it.
func (r *drops) GetBySlugIncludingDeleted(ctx context.Context, slug string) (*store.Drop, error) {
	return scanDrop(r.q.QueryRowContext(ctx, `SELECT `+dropCols+` FROM drops WHERE slug = $1
		ORDER BY (deleted_at IS NOT NULL), deleted_at DESC LIMIT 1`, slug))
}

func (r *drops) CountLiveByOwner(ctx context.Context, ownerID string) (int, error) {
	var n int
	err := r.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM drops WHERE owner_id = $1 AND deleted_at IS NULL AND archived_at IS NULL`, ownerID).Scan(&n)
	return n, err
}

func (r *drops) CountLiveByType(ctx context.Context) (map[string]int, error) {
	out := make(map[string]int, len(store.Types))
	for _, t := range store.Types {
		out[t] = 0
	}
	rows, err := r.q.QueryContext(ctx, `SELECT type, COUNT(*) FROM drops WHERE deleted_at IS NULL AND archived_at IS NULL GROUP BY type`)
	if err != nil {
		return nil, err
	}
	// rows.Err below reports a failure in the iteration; Close only releases the connection.
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, rows.Err()
}

// SumLiveBytesByOwner joins each live drop to its current deploy, so a drop that has never
// published, a kept version and a draft all contribute nothing. SUM over no rows is NULL, which
// scans as zero. SUM of a bigint is numeric, so it is cast back to fit an int64.
func (r *drops) SumLiveBytesByOwner(ctx context.Context, ownerID, excludeDropID string) (int64, error) {
	var n sql.NullInt64
	err := r.q.QueryRowContext(ctx, `SELECT SUM(d.total_bytes)::bigint FROM drops s JOIN deploys d ON d.id = s.current_deploy_id
		WHERE s.owner_id = $1 AND s.deleted_at IS NULL AND s.archived_at IS NULL AND s.id <> $2`, ownerID, excludeDropID).Scan(&n)
	return n.Int64, err
}

// SumUsedBytesByOwner adds the two sums inside one statement, so both read the one snapshot the
// statement is given: store.DropRepo says why that matters on this driver. Each half is cast back
// from numeric before the addition.
func (r *drops) SumUsedBytesByOwner(ctx context.Context, ownerID, excludeDropID string) (int64, error) {
	var n int64
	err := r.q.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(SUM(d.total_bytes), 0)::bigint FROM drops s JOIN deploys d ON d.id = s.current_deploy_id
			WHERE s.owner_id = $1 AND s.deleted_at IS NULL AND s.archived_at IS NULL AND s.id <> $2)
		+ (SELECT COALESCE(SUM(d.reserved_bytes), 0)::bigint FROM drops s JOIN deploys d ON d.drop_id = s.id
			WHERE s.owner_id = $1 AND s.deleted_at IS NULL AND s.archived_at IS NULL AND s.id <> $2 AND d.status = 'pending')`,
		ownerID, excludeDropID).Scan(&n)
	return n, err
}

func (r *drops) OwnerStats(ctx context.Context, ownerIDs []string) (map[string]store.OwnerStats, error) {
	out := make(map[string]store.OwnerStats, len(ownerIDs))
	if len(ownerIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(ownerIDs))
	ph := make([]string, len(ownerIDs))
	for i, id := range ownerIDs {
		args[i] = id
		ph[i] = fmt.Sprintf("$%d", i+1)
	}
	rows, err := r.q.QueryContext(ctx, `SELECT s.owner_id, COUNT(*), COALESCE(SUM(d.total_bytes) FILTER (WHERE s.archived_at IS NULL), 0)::bigint,
        COUNT(s.archived_at),SUM(s.archived_bytes)::bigint
		FROM drops s LEFT JOIN deploys d ON d.id = s.current_deploy_id
		WHERE s.deleted_at IS NULL AND s.owner_id IN (`+strings.Join(ph, ", ")+`) GROUP BY s.owner_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var st store.OwnerStats
		if err := rows.Scan(&id, &st.Drops, &st.LiveBytes, &st.ArchivedDrops, &st.ArchivedBytes); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// SetOwner writes the transfer's own column and updated_at, by id, on a live row.
func (r *drops) SetOwner(ctx context.Context, id, ownerID string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET owner_id = $1, updated_at = $2 WHERE id = $3 AND deleted_at IS NULL`, ownerID, ms(at), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// LockOwner takes the transaction-scoped advisory lock that makes CountLiveByOwner authoritative
// for this owner. hashtext maps the owner id onto the single bigint an advisory lock is keyed by; a
// collision serialises two owners who have nothing to do with each other, which costs one of them a
// wait and can never admit a drop the limit should have refused.
func (r *drops) LockOwner(ctx context.Context, ownerID string) error {
	if !r.inTx {
		return store.ErrOutsideTx
	}
	_, err := r.q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, ownerID)
	return err
}

// SetCurrentDeploy writes the flip's own column and updated_at, by id, on a live row whose pointer
// is still expectPrev. It names them in the statement rather than taking a Drop, so no column a
// caller read earlier can ride along: the retention columns are not in this UPDATE at all.
//
// IS NOT DISTINCT FROM is the null-safe comparison, so a nil expectPrev matches a row that points
// nowhere yet and nothing else; a plain = would evaluate to null there and match no row at all.
// Under READ COMMITTED an UPDATE that has to wait for another transaction's lock re-evaluates its
// condition against the row that transaction committed, which is what makes this the exclusion two
// publications on a drop with no live deploy meet.
//
// A statement that fires also takes the row's write lock for the rest of the transaction it runs
// in, which is what lets the flip read the retention the row actually holds afterwards.
// store.DropRepo says why a publication needs that.
//
// A write that does not fire is two different facts, and the read below tells them apart: a row
// that is gone or soft-deleted is ErrNotFound, and a row that is there with a different pointer is
// false. It is only made on that path, so the firing path is one statement as before.
func (r *drops) SetCurrentDeploy(ctx context.Context, id, deployID string, expectPrev *string, at time.Time) (bool, error) {
	generation, requireGeneration := store.DropGeneration(ctx)
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET current_deploy_id = $1, updated_at = $2
		WHERE id = $3 AND deleted_at IS NULL AND archived_at IS NULL AND current_deploy_id IS NOT DISTINCT FROM $4 AND (NOT $5 OR archive_generation = $6)`,
		deployID, ms(at), id, nullStrPtr(expectPrev), requireGeneration, generation)
	if err != nil {
		return false, err
	}
	fired, err := affected(res)
	if err != nil || fired {
		return fired, err
	}
	var found string
	err = r.q.QueryRowContext(ctx, `SELECT id FROM drops WHERE id = $1 AND deleted_at IS NULL AND archived_at IS NULL`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	return false, nil
}

// SetRetention writes the retention change's own two columns and updated_at, by id, on a live row.
// It names them in the statement rather than taking a Drop, so no column a caller read earlier can
// ride along: the deploy pointer is not in this UPDATE at all.
func (r *drops) SetRetention(ctx context.Context, id string, days *int, expiresAt *time.Time, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET retention_days = $1, expires_at = $2, updated_at = $3
		WHERE id = $4 AND deleted_at IS NULL AND archived_at IS NULL`, nullInt(days), msPtr(expiresAt), ms(at), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// visibilityOrPublic is the column default applied in Go too, so a Drop built without the field,
// which every caller from before the column is, stores what the migration gave existing rows.
func visibilityOrPublic(v string) string {
	if v == "" {
		return store.VisibilityPublic
	}
	return v
}

// SetSlug writes the rename's own column and updated_at, by id, on a live row. The partial unique
// index on live slugs is what decides a conflict, so a deleted row's name is free here as it is for
// Create.
func (r *drops) SetSlug(ctx context.Context, id, slug string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET slug = $1, updated_at = $2 WHERE id = $3 AND deleted_at IS NULL AND archived_at IS NULL`, slug, ms(at), id)
	if isUnique(err) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// SetVisibility writes visibility and updated_at, by id, on a live row, and nothing else.
func (r *drops) SetNameDescription(ctx context.Context, id string, name, description *string, at time.Time) error {
	// A nil field keeps its column: COALESCE with the column itself when the argument is NULL. An
	// empty string is a value, carried as itself, so "none" reaches the row.
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET name = COALESCE($1, name), description = COALESCE($2, description), updated_at = $3
		WHERE id = $4 AND deleted_at IS NULL AND archived_at IS NULL`, nullStrPtr(name), nullStrPtr(description), ms(at), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *drops) FillNameDescription(ctx context.Context, id string, name, description string, _ time.Time) error {
	// COALESCE(column, value): a column that holds anything, "" included, wins; an empty value is
	// written as NULL so it fills nothing.
	_, err := r.q.ExecContext(ctx, `UPDATE drops SET name = COALESCE(name, $1), description = COALESCE(description, $2)
		WHERE id = $3 AND deleted_at IS NULL AND archived_at IS NULL`, nullStr(name), nullStr(description), id)
	return err
}

func (r *drops) SetVisibility(ctx context.Context, id, visibility string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET visibility = $1, updated_at = $2 WHERE id = $3 AND deleted_at IS NULL AND archived_at IS NULL`, visibility, ms(at), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// ExistingSlugs answers for the live rows among the given names in one query, so the suggester makes
// one round trip for a dozen candidates rather than a dozen.
func (r *drops) ExistingSlugs(ctx context.Context, slugs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(slugs) == 0 {
		return out, nil
	}
	args := make([]any, len(slugs))
	ph := make([]string, len(slugs))
	for i, s := range slugs {
		args[i] = s
		ph[i] = fmt.Sprintf("$%d", i+1)
	}
	rows, err := r.q.QueryContext(ctx, `SELECT slug FROM drops WHERE deleted_at IS NULL AND slug IN (`+strings.Join(ph, ", ")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out[s] = true
	}
	return out, rows.Err()
}

func (r *drops) SoftDelete(ctx context.Context, id, reason string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET deleted_at = $1, deleted_reason = $2, updated_at = $1 WHERE id = $3 AND deleted_at IS NULL`,
		ms(at), reason, id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// SoftDeleteUnpublished is SoftDelete with the never-published condition in the same statement, so
// a flip that commits while a failure path is deciding cannot have its drop deleted underneath it.
// A draft counts as something to lose as much as a live deploy does, so a drop holding a ready
// deploy is refused here too, and by the same statement for the same reason. So is one with a deploy
// still pending or planned: another writer's version of the drop is on its way (design 2026-11-11
// section 6.3).
func (r *drops) SoftDeleteUnpublished(ctx context.Context, id, failing, reason string, at time.Time) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE drops SET deleted_at = $1, deleted_reason = $2, updated_at = $1
		WHERE id = $3 AND deleted_at IS NULL AND archived_at IS NULL AND current_deploy_id IS NULL
		AND NOT EXISTS (SELECT 1 FROM deploys d WHERE d.drop_id = drops.id
			AND (d.status = 'ready' OR (d.status IN ('pending', 'planned') AND d.id <> $4)))`, ms(at), reason, id, failing)
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *drops) ClaimExpired(ctx context.Context, now time.Time, limit int) ([]store.Drop, error) {
	rows, err := r.q.QueryContext(ctx, `UPDATE drops SET deleted_at = $1, deleted_reason = $2, updated_at = $1
		WHERE id IN (SELECT id FROM drops WHERE deleted_at IS NULL AND (
                (archived_at IS NULL AND expires_at < $1) OR (archived_at IS NOT NULL AND archive_expires_at <= $1))
            ORDER BY COALESCE(expires_at,archive_expires_at) LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING `+dropCols, ms(now), store.ReasonExpired, limit)
	if err != nil {
		return nil, err
	}
	return scanDrops(rows)
}

func (r *drops) ClaimForPurge(ctx context.Context, deletedBefore, now, leaseUntil time.Time, limit int) ([]store.Drop, error) {
	rows, err := r.q.QueryContext(ctx, `UPDATE drops SET lease_until = $1
		WHERE id IN (SELECT id FROM drops WHERE deleted_at IS NOT NULL AND deleted_at <= $2
			AND (lease_until IS NULL OR lease_until < $3) ORDER BY deleted_at LIMIT $4 FOR UPDATE SKIP LOCKED)
		RETURNING `+dropCols, ms(leaseUntil), ms(deletedBefore), ms(now), limit)
	if err != nil {
		return nil, err
	}
	return scanDrops(rows)
}

func (r *drops) HardDelete(ctx context.Context, id string) error {
	res, err := r.q.ExecContext(ctx, `DELETE FROM drops WHERE id = $1`, id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// Listing: keyset pagination on (updated_at DESC, id DESC). The cursor carries the timestamp in a
// fixed-width layout, so every cursor has one shape, and the millisecond truncation on write keeps
// the comparison exact.

const cursorLayout = "2006-01-02T15:04:05.000Z"

func clampLimit(n int) int {
	switch {
	case n <= 0:
		return 50
	case n > 200:
		return 200
	}
	return n
}

func encodeCursor(updatedAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(updatedAt.UTC().Format(cursorLayout) + "|" + id))
}

// idLen is the length of a ULID in Crockford base32, the form every id column holds.
const idLen = 26

// decodeCursor reverses encodeCursor. Every failure wraps store.ErrInvalidCursor so the API layer
// can answer 400 instead of 500, and the halves are checked rather than trusted: a nonsense cursor
// should be rejected, not silently paginate from an impossible position.
func decodeCursor(c string) (updatedAt time.Time, id string, ok bool, err error) {
	if c == "" {
		return time.Time{}, "", false, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("%w: not base64url", store.ErrInvalidCursor)
	}
	ts, id, found := strings.Cut(string(b), "|")
	if !found {
		return time.Time{}, "", false, fmt.Errorf("%w: expected updatedAt|id", store.ErrInvalidCursor)
	}
	updatedAt, err = time.Parse(cursorLayout, ts)
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("%w: bad timestamp", store.ErrInvalidCursor)
	}
	if len(id) != idLen {
		return time.Time{}, "", false, fmt.Errorf("%w: bad id", store.ErrInvalidCursor)
	}
	return updatedAt, id, true, nil
}

// likeEscaper neutralises the LIKE metacharacters in a user-supplied query, so Query: "_" matches a
// literal underscore instead of every one-character slug. Paired with ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (r *drops) list(ctx context.Context, where string, args []any, opts store.ListOptions) (store.Page[store.Drop], error) {
	limit := clampLimit(opts.Limit)
	cu, cid, hasCursor, err := decodeCursor(opts.Cursor)
	if err != nil {
		return store.Page[store.Drop]{}, err
	}
	conds := []string{"deleted_at IS NULL"}
	if opts.ActiveAt != nil {
		args = append(args, ms(*opts.ActiveAt))
		conds = append(conds, fmt.Sprintf("(COALESCE(expires_at,archive_expires_at) IS NULL OR COALESCE(expires_at,archive_expires_at) > $%d)", len(args)))
	}
	if where != "" {
		conds = append(conds, fmt.Sprintf(where, 1))
	}
	if opts.Query != "" {
		args = append(args, "%"+likeEscaper.Replace(strings.ToLower(opts.Query))+"%")
		conds = append(conds, fmt.Sprintf(`slug LIKE $%d ESCAPE '\'`, len(args)))
	}
	if len(opts.Types) > 0 {
		args = append(args, opts.Types)
		conds = append(conds, fmt.Sprintf("type = ANY($%d)", len(args)))
	}
	if opts.VisibleTo != "" {
		args = append(args, opts.VisibleTo)
		// A grant counts on a restricted drop only: private is the owner's (design 2026-10-18 section 4).
		conds = append(conds, fmt.Sprintf(`(visibility = 'public' OR owner_id = $%d
			OR (visibility = 'restricted' AND EXISTS (SELECT 1 FROM drop_grants g WHERE g.drop_id = drops.id AND g.user_id = $%d)))`, len(args), len(args)))
	}
	if opts.SharedWith != "" {
		args = append(args, opts.SharedWith)
		conds = append(conds, fmt.Sprintf(`owner_id <> $%d AND visibility <> 'private'
			AND EXISTS (SELECT 1 FROM drop_grants g WHERE g.drop_id = drops.id AND g.user_id = $%d)`, len(args), len(args)))
	}
	if opts.OwnerID != "" {
		args = append(args, opts.OwnerID)
		conds = append(conds, fmt.Sprintf("owner_id = $%d", len(args)))
	}
	if opts.ExpiringBefore != nil {
		args = append(args, ms(*opts.ExpiringBefore))
		conds = append(conds, fmt.Sprintf("expires_at IS NOT NULL AND expires_at <= $%d", len(args)))
	}
	if opts.MinLiveBytes > 0 {
		args = append(args, opts.MinLiveBytes)
		conds = append(conds, fmt.Sprintf("(CASE WHEN archived_at IS NOT NULL THEN archived_bytes ELSE (SELECT total_bytes FROM deploys WHERE id = drops.current_deploy_id) END) >= $%d", len(args)))
	}
	// State counts include all states matching the other filters, before pagination.
	var counts map[string]int
	if opts.WithStateCounts {
		counts, err = r.stateCounts(ctx, strings.Join(conds, " AND "), args)
		if err != nil {
			return store.Page[store.Drop]{}, err
		}
	}
	switch opts.State {
	case store.StateAll:
	case store.StateArchived:
		conds = append(conds, "archived_at IS NOT NULL")
	case store.StateOnline:
		conds = append(conds, "archived_at IS NULL AND current_deploy_id IS NOT NULL")
	case store.StateUnpublished:
		conds = append(conds, "archived_at IS NULL AND current_deploy_id IS NULL")
	default:
		conds = append(conds, "archived_at IS NULL")
	}
	columns := dropCols
	filterArgs := args
	var countQuery string
	var total *int
	var extra []any
	if opts.WithTotal {
		// Postgres evaluates this once per page, including the state filter but excluding the cursor.
		countQuery = "SELECT count(*) FROM drops WHERE " + strings.Join(conds, " AND ")
		columns += ", (" + countQuery + ")"
		total = new(int)
		extra = []any{total}
	}
	if hasCursor {
		args = append(args, cu, cid)
		conds = append(conds, fmt.Sprintf("(updated_at < $%d OR (updated_at = $%d AND id < $%d))", len(args)-1, len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	rows, err := r.q.QueryContext(ctx, `SELECT `+columns+` FROM drops WHERE `+strings.Join(conds, " AND ")+
		fmt.Sprintf(` ORDER BY updated_at DESC, id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return store.Page[store.Drop]{}, err
	}
	items, err := scanDrops(rows, extra...)
	if err != nil {
		return store.Page[store.Drop]{}, err
	}
	// With no row to carry the count, an empty first page has total zero. A later page may not.
	if total != nil && hasCursor && len(items) == 0 {
		if err := r.q.QueryRowContext(ctx, countQuery, filterArgs...).Scan(total); err != nil {
			return store.Page[store.Drop]{}, err
		}
	}
	page := store.Page[store.Drop]{Items: items, Total: total, StateCounts: counts}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		page.NextCursor = encodeCursor(last.UpdatedAt, last.ID)
	}
	return page, nil
}

// ListByOwner passes its condition with a %d for the placeholder number, which list fills in from the
// argument position, so the same helper serves a query with and without a leading argument.
func (r *drops) ListByOwner(ctx context.Context, ownerID string, opts store.ListOptions) (store.Page[store.Drop], error) {
	return r.list(ctx, "owner_id = $%d", []any{ownerID}, opts)
}

func (r *drops) ListAll(ctx context.Context, opts store.ListOptions) (store.Page[store.Drop], error) {
	return r.list(ctx, "", nil, opts)
}
