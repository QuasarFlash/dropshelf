package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type notifications struct{ q querier }

const notificationCols = "n.id, n.user_id, n.kind, n.drop_id, n.comment_id, n.source_id, n.actor_id, n.count, n.excerpt, n.query_source_id, n.query_hash, n.query_name, n.created_at, n.read_at"

func scanNotification(row scanner) (*store.Notification, error) {
	var n store.Notification
	var read sql.NullTime
	var comment, source, qSource, qHash, qName sql.NullString
	if err := row.Scan(&n.ID, &n.UserID, &n.Kind, &n.DropID, &comment, &source, &n.ActorID, &n.Count, &n.Excerpt, &qSource, &qHash, &qName, &n.CreatedAt, &read); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	n.CommentID = comment.String
	n.QuerySourceID, n.QueryHash, n.QueryName = qSource.String, qHash.String, qName.String
	n.CreatedAt = n.CreatedAt.UTC()
	n.ReadAt = timePtr(read)
	n.SourceID = source.String
	return &n, nil
}

// Notify bumps exactly one row, the newest that matches, so two rows a race left behind are never
// both counted again. Two first notifications racing can still both insert; that is two items where
// one would have said "2 comments", which is accepted.
func (r *notifications) Notify(ctx context.Context, n *store.Notification, groupWithin time.Duration) error {
	var id string
	if groupWithin <= 0 {
		// A window of zero never groups: a line that says what was decided is its own.
		return r.insert(ctx, n)
	}
	// Replies group per thread. Resolved and reopened lines group per drop, as an agent's run over
	// several comments is one line, but naming the same comment again does not add to the count.
	err := r.q.QueryRowContext(ctx, `UPDATE notifications SET
			count = count + CASE WHEN kind IN ('resolved', 'reopened') AND comment_id = $5 THEN 0 ELSE 1 END,
			created_at = $6, comment_id = $5, source_id = $9, excerpt = $7,
			query_source_id = $10, query_hash = $11, query_name = $12
		WHERE id = (SELECT id FROM notifications WHERE user_id = $1 AND kind = $2 AND drop_id = $3 AND actor_id = $4
			AND ($2 <> 'reply' OR comment_id = $5)
			AND read_at IS NULL AND created_at >= $8 ORDER BY created_at DESC, id DESC LIMIT 1)
		RETURNING id`, n.UserID, n.Kind, n.DropID, n.ActorID, nullStr(n.CommentID), ms(n.CreatedAt), n.Excerpt, ms(n.CreatedAt.Add(-groupWithin)), nullStr(n.SourceID),
		nullStr(n.QuerySourceID), nullStr(n.QueryHash), nullStr(n.QueryName)).Scan(&id)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}
	return r.insert(ctx, n)
}

func (r *notifications) insert(ctx context.Context, n *store.Notification) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO notifications (id, user_id, kind, drop_id, comment_id, source_id, actor_id, count, excerpt, query_source_id, query_hash, query_name, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, $9, $10, $11, $12)`, n.ID, n.UserID, n.Kind, n.DropID, nullStr(n.CommentID), nullStr(n.SourceID), n.ActorID, n.Excerpt,
		nullStr(n.QuerySourceID), nullStr(n.QueryHash), nullStr(n.QueryName), ms(n.CreatedAt))
	if isUnique(err) {
		// Only notifications_access_ask can fire here: the id is a fresh ULID.
		return store.ErrConflict
	}
	return err
}

// visibleClause is ListBookmarked's visibility rule on the joined drop, with the viewer as $idx.
func visibleClause(idx int) string {
	return fmt.Sprintf(`(drops.visibility = 'public' OR drops.owner_id = $%d
			OR (drops.visibility = 'restricted' AND EXISTS (SELECT 1 FROM drop_grants g WHERE g.drop_id = drops.id AND g.user_id = $%d)))`, idx, idx)
}

func (r *notifications) List(ctx context.Context, userID string, opts store.ListOptions) (store.Page[store.Notification], error) {
	limit := clampLimit(opts.Limit)
	cu, cid, hasCursor, err := decodeCursor(opts.Cursor)
	if err != nil {
		return store.Page[store.Notification]{}, err
	}
	args := []any{userID}
	conds := []string{"n.user_id = $1", "drops.deleted_at IS NULL", "drops.archived_at IS NULL"}
	if opts.VisibleTo != "" {
		args = append(args, opts.VisibleTo)
		conds = append(conds, visibleClause(len(args)))
	}
	if hasCursor {
		args = append(args, cu, cid)
		conds = append(conds, fmt.Sprintf("(n.created_at < $%d OR (n.created_at = $%d AND n.id < $%d))", len(args)-1, len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	rows, err := r.q.QueryContext(ctx, `SELECT `+notificationCols+` FROM notifications n JOIN drops ON drops.id = n.drop_id
		WHERE `+strings.Join(conds, " AND ")+fmt.Sprintf(` ORDER BY n.created_at DESC, n.id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return store.Page[store.Notification]{}, err
	}
	defer func() { _ = rows.Close() }()
	var items []store.Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return store.Page[store.Notification]{}, err
		}
		items = append(items, *n)
	}
	if err := rows.Err(); err != nil {
		return store.Page[store.Notification]{}, err
	}
	page := store.Page[store.Notification]{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = encodeCursor(items[limit-1].CreatedAt, items[limit-1].ID)
	}
	return page, nil
}

func (r *notifications) CountUnread(ctx context.Context, userID, visibleTo string) (store.Unread, error) {
	args := []any{userID}
	conds := []string{"n.user_id = $1", "n.read_at IS NULL", "drops.deleted_at IS NULL", "drops.archived_at IS NULL"}
	if visibleTo != "" {
		args = append(args, visibleTo)
		conds = append(conds, visibleClause(len(args)))
	}
	var u store.Unread
	err := r.q.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE n.kind = '`+store.NotifyChangeRequest+`') FROM notifications n JOIN drops ON drops.id = n.drop_id WHERE `+strings.Join(conds, " AND "), args...).Scan(&u.All, &u.ChangeRequests)
	return u, err
}

func (r *notifications) MarkRead(ctx context.Context, userID string, ids []string, at time.Time) error {
	if ids == nil {
		_, err := r.q.ExecContext(ctx, `UPDATE notifications SET read_at = $2 WHERE user_id = $1 AND read_at IS NULL`, userID, ms(at))
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := r.q.ExecContext(ctx, `UPDATE notifications SET read_at = $2 WHERE user_id = $1 AND read_at IS NULL AND id = ANY($3)`, userID, ms(at), ids)
	return err
}

func (r *notifications) DeleteReadBefore(ctx context.Context, before time.Time, limit int) (int, error) {
	res, err := r.q.ExecContext(ctx, `DELETE FROM notifications WHERE id IN (SELECT id FROM notifications WHERE read_at < $1 LIMIT $2)`, ms(before), limit)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (r *notifications) DeleteByDrop(ctx context.Context, dropID string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM notifications WHERE drop_id = $1`, dropID)
	return err
}

func (r *notifications) LatestFrom(ctx context.Context, userID, kind, dropID, actorID string) (*store.Notification, error) {
	return scanNotification(r.q.QueryRowContext(ctx, `SELECT `+notificationCols+` FROM notifications n
		WHERE n.user_id = $1 AND n.kind = $2 AND n.drop_id = $3 AND n.actor_id = $4
		ORDER BY n.created_at DESC, n.id DESC LIMIT 1`, userID, kind, dropID, actorID))
}

func (r *notifications) MarkReadFrom(ctx context.Context, kind, dropID, actorID string, at time.Time) error {
	_, err := r.q.ExecContext(ctx, `UPDATE notifications SET read_at = $4
		WHERE kind = $1 AND drop_id = $2 AND actor_id = $3 AND read_at IS NULL`, kind, dropID, actorID, ms(at))
	return err
}
