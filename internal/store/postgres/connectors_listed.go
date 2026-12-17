package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// listedCols is queryCols with every column named as q's, for a statement that joins the drop,
// whose own name and description would otherwise be the ones read.
const listedCols = "q.deploy_id, q.name, q.source_id, COALESCE(q.sql, ''), COALESCE(q.tool, ''), q.args, q.sql_hash, q.params, to_json(q.viewer_params), q.cache_ms, q.columns, q.relations, q.named, q.bound_to, q.listed, q.description, q.note"

// listedFrom is the listed queries that may be found at $1: of a live version, of a drop out of the
// trash and not expired, approved, and not denied as a listing.
const listedFrom = `FROM drop_queries q
	JOIN drops ON drops.current_deploy_id = q.deploy_id
	JOIN query_approvals a ON a.drop_id = drops.id AND a.source_id = q.source_id AND a.sql_hash = q.sql_hash AND a.state = 'approved'
	WHERE q.listed AND drops.deleted_at IS NULL AND (drops.expires_at IS NULL OR drops.expires_at > $1)
		AND NOT EXISTS (SELECT 1 FROM listing_denials n WHERE n.drop_id = drops.id AND n.name = q.name)`

// A match in the description or the name counts twice a match in the drop's title.
const listedRank = `(ts_rank(q.listing_tsv, websearch_to_tsquery('simple', $2)) * 2
	+ ts_rank(to_tsvector('simple', COALESCE(drops.name, '')), websearch_to_tsquery('simple', $2)))`

func (r *connectors) SearchListed(ctx context.Context, question string, now time.Time, limit, offset int) ([]store.ListedQuery, error) {
	return r.SearchListedIn(ctx, "", question, now, limit, offset)
}

func (r *connectors) SearchListedIn(ctx context.Context, dropID, question string, now time.Time, limit, offset int) ([]store.ListedQuery, error) {
	if strings.TrimSpace(question) == "" {
		return []store.ListedQuery{}, nil
	}
	return r.listed(ctx, `SELECT `+listedCols+`, drops.id, `+listedRank+` AS rank `+listedFrom+`
		AND (q.listing_tsv @@ websearch_to_tsquery('simple', $2)
			OR to_tsvector('simple', COALESCE(drops.name, '')) @@ websearch_to_tsquery('simple', $2))
		AND ($5 = '' OR drops.id = $5)
		ORDER BY rank DESC, drops.slug, q.name LIMIT $3 OFFSET $4`, ms(now), question, limit, offset, dropID)
}

func (r *connectors) ListedByDrop(ctx context.Context, dropID string, now time.Time) ([]store.ListedQuery, error) {
	return r.listed(ctx, `SELECT `+listedCols+`, drops.id, 0::float8 `+listedFrom+` AND drops.id = $2 ORDER BY q.name`, ms(now), dropID)
}

// listed runs a statement that selects listedCols, the drop's id and a rank, and reads each row's
// drop and source: a page holds few of either, so each is read once.
func (r *connectors) listed(ctx context.Context, stmt string, args ...any) ([]store.ListedQuery, error) {
	rows, err := r.q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	out := []store.ListedQuery{}
	var dropIDs []string
	for rows.Next() {
		var dropID string
		var rank float64
		q, err := scanQuery(rows, &dropID, &rank)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, store.ListedQuery{Query: *q, Rank: rank})
		dropIDs = append(dropIDs, dropID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	// Closed before the reads below: inside a transaction the connection is the one they need.
	if err := rows.Close(); err != nil {
		return nil, err
	}
	drops, sources := map[string]*store.Drop{}, map[string]*store.ConnectorSource{}
	for i := range out {
		d, ok := drops[dropIDs[i]]
		if !ok {
			if d, err = r.db.Drops().Get(ctx, dropIDs[i]); err != nil {
				return nil, err
			}
			drops[dropIDs[i]] = d
		}
		s, ok := sources[out[i].Query.SourceID]
		if !ok {
			if s, err = r.GetSource(ctx, out[i].Query.SourceID); err != nil {
				return nil, err
			}
			sources[out[i].Query.SourceID] = s
		}
		out[i].Drop, out[i].Source = *d, *s
	}
	return out, nil
}

func (r *connectors) DenyListing(ctx context.Context, dropID, name, by, reason string, at time.Time) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO listing_denials (drop_id, name, denied_by, denied_at, reason) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (drop_id, name) DO UPDATE SET denied_by = EXCLUDED.denied_by, denied_at = EXCLUDED.denied_at, reason = EXCLUDED.reason`,
		dropID, name, nullStr(by), ms(at), reason)
	return err
}

func (r *connectors) AllowListing(ctx context.Context, dropID, name string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM listing_denials WHERE drop_id = $1 AND name = $2`, dropID, name)
	return err
}

func (r *connectors) ListingDenied(ctx context.Context, dropID, name string) (bool, error) {
	var denied bool
	err := r.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM listing_denials WHERE drop_id = $1 AND name = $2)`, dropID, name).Scan(&denied)
	return denied, err
}

func (r *connectors) ListingDenials(ctx context.Context, dropID string) (map[string]string, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT name, reason FROM listing_denials WHERE drop_id = $1`, dropID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var name, reason string
		if err := rows.Scan(&name, &reason); err != nil {
			return nil, err
		}
		out[name] = reason
	}
	return out, rows.Err()
}
