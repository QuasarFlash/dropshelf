package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type tokens struct{ q querier }

const tokenCols = "id, user_id, name, token_hash, prefix, expires_at, last_used_at, created_at, grant_id"

func scanToken(r scanner) (*store.Token, error) {
	var t store.Token
	var used sql.NullTime
	var grant sql.NullString
	if err := r.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.Prefix, &t.ExpiresAt, &used, &t.CreatedAt, &grant); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	t.ExpiresAt, t.CreatedAt = t.ExpiresAt.UTC(), t.CreatedAt.UTC()
	t.LastUsedAt = timePtr(used)
	if grant.Valid {
		t.GrantID = &grant.String
	}
	return &t, nil
}

// insertToken is Create on any querier, so the OAuth grant repository can add a grant's access
// token inside its own transaction.
func insertToken(ctx context.Context, q querier, t *store.Token) error {
	_, err := q.ExecContext(ctx, `INSERT INTO api_tokens (`+tokenCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		t.ID, t.UserID, t.Name, t.TokenHash, t.Prefix, ms(t.ExpiresAt), msPtr(t.LastUsedAt), ms(t.CreatedAt), nullStrPtr(t.GrantID))
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r *tokens) Create(ctx context.Context, t *store.Token) error { return insertToken(ctx, r.q, t) }

func (r *tokens) GetByHash(ctx context.Context, hash string) (*store.Token, error) {
	return scanToken(r.q.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE token_hash = $1`, hash))
}

func (r *tokens) IdentityByHash(ctx context.Context, hash string) (*store.TokenIdentity, error) {
	var identity store.TokenIdentity
	err := r.q.QueryRowContext(ctx, `
		SELECT t.id, t.user_id, t.expires_at, t.grant_id, u.email, u.name, u.is_admin
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = $1 AND u.disabled_at IS NULL`, hash).Scan(
		&identity.TokenID, &identity.UserID, &identity.ExpiresAt, &identity.GrantID,
		&identity.Email, &identity.Name, &identity.IsAdmin)
	if err != nil {
		return nil, notFoundIfNoRows(err)
	}
	return &identity, nil
}

// listTokens is the one listing query. An OAuth sign-in holds a token row per refresh, and only its
// newest is listed, dated by the sign-in rather than by the refresh, so the entry neither multiplies
// nor jumps to the top of the list every hour. Its last use is the latest of all its rows: a refresh
// leaves the newest row unused until the client next calls, and the sign-in was in use until then.
const listTokens = `SELECT t.id, t.user_id, t.name, t.token_hash, t.prefix, t.expires_at,
  CASE WHEN t.grant_id IS NULL THEN t.last_used_at ELSE (SELECT max(u.last_used_at) FROM api_tokens u WHERE u.grant_id = t.grant_id) END,
  t.created_at, t.grant_id,
  g.created_at, g.expires_at
FROM api_tokens t LEFT JOIN oauth_grants g ON g.id = t.grant_id
WHERE (t.grant_id IS NULL OR t.id = (SELECT n.id FROM api_tokens n WHERE n.grant_id = t.grant_id ORDER BY n.created_at DESC, n.id DESC LIMIT 1))`

const listOrder = ` ORDER BY COALESCE(g.created_at, t.created_at) DESC, t.id DESC`

func (r *tokens) ListByUser(ctx context.Context, userID string) ([]store.Token, error) {
	rows, err := r.q.QueryContext(ctx, listTokens+` AND t.user_id = $1`+listOrder, userID)
	if err != nil {
		return nil, err
	}
	return scanListedTokens(rows)
}

// ListAll is ListByUser without the owner condition, for the operator toolbox.
func (r *tokens) ListAll(ctx context.Context) ([]store.Token, error) {
	rows, err := r.q.QueryContext(ctx, listTokens+listOrder)
	if err != nil {
		return nil, err
	}
	return scanListedTokens(rows)
}

func scanListedTokens(rows *sql.Rows) ([]store.Token, error) {
	// rows.Err below is what reports a failure in the iteration; Close only releases the connection
	// and repeats that same error, so it has nothing of its own to say.
	defer func() { _ = rows.Close() }()
	var out []store.Token
	for rows.Next() {
		var t store.Token
		var used, grantCreated, grantExpires sql.NullTime
		var grant sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.Prefix, &t.ExpiresAt, &used, &t.CreatedAt, &grant,
			&grantCreated, &grantExpires); err != nil {
			return nil, err
		}
		t.ExpiresAt, t.CreatedAt = t.ExpiresAt.UTC(), t.CreatedAt.UTC()
		t.LastUsedAt = timePtr(used)
		if grant.Valid {
			t.GrantID = &grant.String
			t.Grant = &store.TokenGrant{CreatedAt: grantCreated.Time.UTC(), ExpiresAt: grantExpires.Time.UTC()}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *tokens) Delete(ctx context.Context, id, userID string) error {
	return r.remove(ctx, `id = $1 AND user_id = $2`, id, userID)
}

// Revoke is Delete without the owner condition: an operator removing any member's token.
func (r *tokens) Revoke(ctx context.Context, id string) error {
	return r.remove(ctx, `id = $1`, id)
}

// remove deletes the token named by cond, or the OAuth sign-in it belongs to, whose access tokens go
// with it by cascade. Revoking only the access token would last until the client next refreshed. The
// two statements cover disjoint rows, a token with a grant and one without, so neither can undo or
// double the other's work.
func (r *tokens) remove(ctx context.Context, cond string, args ...any) error {
	res, err := r.q.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id = (SELECT grant_id FROM api_tokens WHERE `+cond+`)`, args...)
	if err != nil {
		return err
	}
	if ok, err := affected(res); err != nil || ok {
		return err
	}
	res, err = r.q.ExecContext(ctx, `DELETE FROM api_tokens WHERE grant_id IS NULL AND `+cond, args...)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *tokens) TouchUsed(ctx context.Context, id string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = $1 WHERE id = $2`, ms(at), id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}
