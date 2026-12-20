package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type uploadTickets struct{ q querier }

const uploadTicketCols = "id, user_id, token_hash, slug, drop_id, retention, visibility, source, expires_at, used_at, created_at, type, base_id, note, archive_generation"

func (r *uploadTickets) Create(ctx context.Context, t *store.UploadTicket) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO upload_tickets (`+uploadTicketCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		t.ID, t.UserID, t.TokenHash, t.Slug, nullStrPtr(t.DropID), t.Retention, t.Visibility, t.Source, ms(t.ExpiresAt), msPtr(t.UsedAt), ms(t.CreatedAt),
		ticketType(t.Type), nullStrPtr(t.BaseID), t.Note, t.ArchiveGeneration)
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r *uploadTickets) Redeem(ctx context.Context, hash string, now time.Time) (*store.UploadTicket, error) {
	var t store.UploadTicket
	var used sql.NullTime
	var dropID, baseID sql.NullString
	err := r.q.QueryRowContext(ctx, `UPDATE upload_tickets SET used_at = $2
WHERE token_hash = $1 AND used_at IS NULL AND expires_at > $2
RETURNING `+uploadTicketCols, hash, ms(now)).
		Scan(&t.ID, &t.UserID, &t.TokenHash, &t.Slug, &dropID, &t.Retention, &t.Visibility, &t.Source, &t.ExpiresAt, &used, &t.CreatedAt,
			&t.Type, &baseID, &t.Note, &t.ArchiveGeneration)
	if err != nil {
		return nil, notFoundIfNoRows(err)
	}
	t.ExpiresAt, t.CreatedAt = t.ExpiresAt.UTC(), t.CreatedAt.UTC()
	t.UsedAt = timePtr(used)
	if dropID.Valid {
		t.DropID = &dropID.String
	}
	if baseID.Valid {
		t.BaseID = &baseID.String
	}
	return &t, nil
}

func (r *uploadTickets) Release(ctx context.Context, id string) error {
	res, err := r.q.ExecContext(ctx, `UPDATE upload_tickets SET used_at = NULL WHERE id = $1`, id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *uploadTickets) DeleteExpired(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	// Only expiry counts, not use: a spent ticket whose upload is still streaming must still be there for
	// Release if that upload is refused. It is gone within the ticket's lifetime anyway.
	//
	// A LIMIT of zero selects nothing and a negative one is an error; either is a caller bug, answered
	// with nothing done.
	if limit <= 0 {
		return 0, nil
	}
	res, err := r.q.ExecContext(ctx, `DELETE FROM upload_tickets WHERE id IN (
  SELECT id FROM upload_tickets WHERE expires_at <= $1 ORDER BY expires_at LIMIT $2)`, ms(cutoff), limit)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ticketType is the type a ticket's upload is made with, site when none was named.
func ticketType(t string) string {
	if t == "" {
		return store.TypeSite
	}
	return t
}
