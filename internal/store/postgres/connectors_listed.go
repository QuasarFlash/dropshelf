package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/store"
)

// listedCols is queryCols with every column named as q's, for a statement that joins the drop,
// whose own name and description would otherwise be the ones read.
const listedCols = "q.deploy_id, q.name, q.source_id, COALESCE(q.sql, ''), COALESCE(q.tool, ''), q.args, q.sql_hash, q.params, to_json(q.viewer_params), q.cache_ms, q.columns, q.relations, q.named, q.bound_to, q.listed, q.description, q.note, q.docs"

// listedFrom is the listed queries that may be found at $1: of a live version, of a drop out of the
// trash and not expired, approved, and not denied as a listing.
const listedFrom = `FROM drop_queries q
	JOIN drops ON drops.current_deploy_id = q.deploy_id
	JOIN query_approvals a ON a.drop_id = drops.id AND a.source_id = q.source_id AND a.sql_hash = q.sql_hash AND a.state = 'approved'
	WHERE q.listed AND drops.deleted_at IS NULL AND drops.archived_at IS NULL AND (drops.expires_at IS NULL OR drops.expires_at > $1)
		AND NOT EXISTS (SELECT 1 FROM listing_denials n WHERE n.drop_id = drops.id AND n.name = q.name)`

// wordsAsWritten and hyphensClosed are the two readings listing_tsv keeps of a description, for
// text, an expression: its words as written, which parts a hyphenated word, and its hyphenated
// words alone with their hyphens closed. The migration that makes listing_tsv spells the same two
// out for description, which a test holds.
func wordsAsWritten(text string) string { return `to_tsvector('english', ` + text + `)` }

func hyphensClosed(text string) string {
	return `to_tsvector('english', regexp_replace(regexp_replace(` + text + `, '(^|\s)[^\s-]+(?=\s|$)', ' ', 'g'), '(\w)-(\w)', '\1\2', 'g'))`
}

const dropTitle = `COALESCE(drops.name, '')`

// listedTitle is the words of a drop's title, read as listing_tsv reads a description.
var listedTitle = `(` + wordsAsWritten(dropTitle) + ` || ` + hyphensClosed(dropTitle) + `)`

// A match in the description or the name counts twice a match in the drop's title.
var listedRank = `(ts_rank(q.listing_tsv, (SELECT anyword FROM ask)) * 2 + ts_rank(` + listedTitle + `, (SELECT anyword FROM ask)))`

// The most words of a question that are searched by.
const maxListedWords = 16

// The most words of a question that are read at all, before the ones too common to search by are
// left out and the rest are counted.
const maxAskedWords = 64

// listedWords is a question as the words it is searched by: lower case, each run of letters and
// digits, and a hyphenated word also as one word. A word of four letters or more also finds the
// longer words it starts, so retro finds retrospective. One letter alone is no word; a digit is.
func listedWords(question string) []string {
	var out []string
	add := func(w string) {
		if r, size := utf8.DecodeRuneInString(w); size == len(w) && !unicode.IsDigit(r) {
			return
		}
		if slices.Contains(out, w) || len(out) == maxAskedWords {
			return
		}
		out = append(out, w)
	}
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for _, chunk := range strings.FieldsFunc(strings.ToLower(question), func(r rune) bool { return !isWord(r) && r != '-' }) {
		parts := strings.FieldsFunc(chunk, func(r rune) bool { return r == '-' })
		for _, p := range parts {
			add(p)
		}
		if len(parts) > 1 {
			add(strings.Join(parts, ""))
		}
	}
	for i, w := range out {
		if utf8.RuneCountInString(w) >= 4 {
			out[i] = w + ":*"
		}
	}
	return out
}

func (r *connectors) SearchListed(ctx context.Context, question string, now time.Time, limit, offset int) ([]store.ListedQuery, error) {
	return r.SearchListedIn(ctx, "", question, now, limit, offset)
}

func (r *connectors) SearchListedIn(ctx context.Context, dropID, question string, now time.Time, limit, offset int) ([]store.ListedQuery, error) {
	words := listedWords(question)
	if len(words) == 0 {
		return []store.ListedQuery{}, nil
	}
	// The question is read once, as each of its words and as any of them. A word too common to
	// search by reads as no query at all and is left out first, so the words that are searched by
	// are counted without it.
	return r.listed(ctx, `WITH word AS (SELECT w, one FROM (SELECT w, to_tsquery('english', w) AS one, n
			FROM unnest(string_to_array($2, ' ')) WITH ORDINALITY AS asked(w, n)) each WHERE numnode(one) > 0 ORDER BY n LIMIT $6),
		ask AS (SELECT to_tsquery('english', COALESCE(string_agg(w, ' | '), '')) AS anyword FROM word)
		SELECT `+listedCols+`, drops.id, `+listedRank+` AS rank `+listedFrom+`
		AND numnode((SELECT anyword FROM ask)) > 0
		AND (q.listing_tsv @@ (SELECT anyword FROM ask) OR `+listedTitle+` @@ (SELECT anyword FROM ask))
		AND ($5 = '' OR drops.id = $5)
		ORDER BY (SELECT count(*) FROM word WHERE (q.listing_tsv || `+listedTitle+`) @@ word.one) DESC, rank DESC, drops.slug, q.name
		LIMIT $3 OFFSET $4`, ms(now), strings.Join(words, " "), limit, offset, dropID, maxListedWords)
}

func (r *connectors) ListedByDrop(ctx context.Context, dropID string, now time.Time) ([]store.ListedQuery, error) {
	return r.listed(ctx, `SELECT `+listedCols+`, drops.id, 0::float8 `+listedFrom+` AND drops.id = $2 ORDER BY q.name`, ms(now), dropID)
}

// ListedAll reads on from a row's own place, never from a count of rows: a page is cut out of what
// one caller may open, and where it ended must say nothing of the rows between that they may not.
func (r *connectors) ListedAll(ctx context.Context, now time.Time, limit int, afterSlug, afterName string) ([]store.ListedQuery, error) {
	return r.listed(ctx, `SELECT `+listedCols+`, drops.id, 0::float8 `+listedFrom+`
		AND ($3 = '' OR (drops.slug, q.name) > ($3, $4)) ORDER BY drops.slug, q.name LIMIT $2`, ms(now), limit, afterSlug, afterName)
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
	return r.withDropAndSource(ctx, out, dropIDs)
}

// withDropAndSource gives each row its drop, dropIDs[i] for rows[i], and its source. They are read
// after the rows, so either may have gone since: a row whose drop or source is no longer there, or
// whose drop went to the trash, is left out, as the next read of the rows would leave it out.
func (r *connectors) withDropAndSource(ctx context.Context, rows []store.ListedQuery, dropIDs []string) ([]store.ListedQuery, error) {
	// nil marks one that was looked for and is gone, so it is read once too.
	drops, sources := map[string]*store.Drop{}, map[string]*store.ConnectorSource{}
	out := make([]store.ListedQuery, 0, len(rows))
	for i := range rows {
		d, ok := drops[dropIDs[i]]
		if !ok {
			var err error
			if d, err = r.db.Drops().Get(ctx, dropIDs[i]); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if err != nil || d.DeletedAt != nil {
				d = nil
			}
			drops[dropIDs[i]] = d
		}
		s, ok := sources[rows[i].Query.SourceID]
		if !ok {
			var err error
			if s, err = r.GetSource(ctx, rows[i].Query.SourceID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if err != nil {
				s = nil
			}
			sources[rows[i].Query.SourceID] = s
		}
		if d == nil || s == nil {
			continue
		}
		rows[i].Drop, rows[i].Source = *d, *s
		out = append(out, rows[i])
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
