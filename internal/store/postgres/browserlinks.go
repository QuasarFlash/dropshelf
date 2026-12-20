package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type browserLinks struct{ q querier }

const browserLinkCols = "id, user_id, code_hash, drop_id, version, path, token_id, grant_id, expires_at, used_at, created_at, archive_generation"

func (r *browserLinks) Create(ctx context.Context, l *store.BrowserLink) error {
	var version sql.NullInt64
	if l.Version != nil {
		version = sql.NullInt64{Int64: int64(*l.Version), Valid: true}
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO browser_links (`+browserLinkCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		l.ID, l.UserID, l.CodeHash, l.DropID, version, l.Path, nullStrPtr(l.TokenID), nullStrPtr(l.GrantID), ms(l.ExpiresAt), msPtr(l.UsedAt), ms(l.CreatedAt), l.ArchiveGeneration)
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r *browserLinks) Redeem(ctx context.Context, hash string, now time.Time) (*store.BrowserLink, error) {
	var l store.BrowserLink
	var version sql.NullInt64
	var tokenID, grantID sql.NullString
	var used sql.NullTime
	// The credential that asked must still be good, not merely present: a revoked one has taken the
	// row with it, but an expired token or sign-in stays until something deletes it.
	err := r.q.QueryRowContext(ctx, `UPDATE browser_links SET used_at = $2
WHERE code_hash = $1 AND used_at IS NULL AND expires_at > $2
  AND (token_id IS NULL OR EXISTS (SELECT 1 FROM api_tokens t WHERE t.id = token_id AND t.expires_at > $2))
  AND (grant_id IS NULL OR EXISTS (SELECT 1 FROM oauth_grants g WHERE g.id = grant_id AND g.idle_expires_at > $2 AND g.expires_at > $2))
RETURNING `+browserLinkCols, hash, ms(now)).
		Scan(&l.ID, &l.UserID, &l.CodeHash, &l.DropID, &version, &l.Path, &tokenID, &grantID, &l.ExpiresAt, &used, &l.CreatedAt, &l.ArchiveGeneration)
	if err != nil {
		return nil, notFoundIfNoRows(err)
	}
	l.ExpiresAt, l.CreatedAt = l.ExpiresAt.UTC(), l.CreatedAt.UTC()
	l.UsedAt = timePtr(used)
	if version.Valid {
		v := int(version.Int64)
		l.Version = &v
	}
	if tokenID.Valid {
		l.TokenID = &tokenID.String
	}
	if grantID.Valid {
		l.GrantID = &grantID.String
	}
	return &l, nil
}

func (r *browserLinks) DeleteExpired(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	// A LIMIT of zero selects nothing and a negative one is an error; either is a caller bug, answered
	// with nothing done.
	if limit <= 0 {
		return 0, nil
	}
	res, err := r.q.ExecContext(ctx, `DELETE FROM browser_links WHERE id IN (
  SELECT id FROM browser_links WHERE expires_at <= $1 ORDER BY expires_at LIMIT $2)`, ms(cutoff), limit)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
