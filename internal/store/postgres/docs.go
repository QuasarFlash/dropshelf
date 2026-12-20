package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

type docs struct{ db *DB }

const docCols = "drop_id, collection, id, rev, data, created_by, updated_by, created_at, updated_at"

func scanDoc(r scanner) (*store.Doc, error) { return scanDocAnd(r) }

// scanDocAnd scans docCols and then any columns a statement returns after them, such as the stored
// size an update measures in the same statement.
func scanDocAnd(r scanner, extra ...any) (*store.Doc, error) {
	var d store.Doc
	var data []byte
	dest := append([]any{&d.DropID, &d.Collection, &d.ID, &d.Rev, &data, &d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt}, extra...)
	if err := r.Scan(dest...); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	d.Data = json.RawMessage(data)
	d.CreatedAt, d.UpdatedAt = d.CreatedAt.UTC(), d.UpdatedAt.UTC()
	return &d, nil
}

// write runs fn in a transaction: the caller's when there is one, a fresh one otherwise. Every
// write below goes through it, so the usage lock, the statement and the notify are one commit.
func (r *docs) write(ctx context.Context, fn func(q querier) error) error {
	if r.db.tx != nil {
		return fn(r.db.q)
	}
	return r.db.Tx(ctx, func(tx store.Store) error { return fn(tx.(*DB).q) })
}

// lockUsage takes the drop's usage row for update, creating it on the drop's first write. It is the
// per-drop write lock (design section 4): two concurrent creates queue here rather than both seeing
// room for the last document.
func lockUsage(ctx context.Context, q querier, dropID string) (docs, bytes int64, err error) {
	if err := lockActiveDrop(ctx, q, dropID); err != nil {
		return 0, 0, err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO db_usage (drop_id) VALUES ($1) ON CONFLICT (drop_id) DO NOTHING`, dropID); err != nil {
		return 0, 0, err
	}
	err = q.QueryRowContext(ctx, `SELECT docs, bytes FROM db_usage WHERE drop_id = $1 FOR UPDATE`, dropID).Scan(&docs, &bytes)
	return docs, bytes, err
}

// storedSize is octet_length of jsonb's own text form, which is what db_usage.bytes sums.
func storedSize(ctx context.Context, q querier, data json.RawMessage) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, `SELECT octet_length($1::jsonb::text)`, string(data)).Scan(&n)
	return n, err
}

func (r *docs) notify(ctx context.Context, q querier, seq int64, dropID, collection, id, op string) error {
	payload, err := json.Marshal(map[string]any{"seq": seq, "drop": dropID, "collection": collection, "id": id, "op": op, "t": time.Now().UnixMilli()})
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `SELECT pg_notify($1, $2)`, r.db.channel, string(payload))
	return err
}

// checkRoom applies the drop and member quotas to a create of size bytes, under the usage lock. The
// drop's caps come first and the member's share last, so a 507 names the drop's cap when both are full.
func checkRoom(ctx context.Context, q querier, dropID, collection, by string, size, docsNow, bytesNow int64, lim store.DocLimits) error {
	if size > lim.MaxDocBytes {
		return store.ErrDocTooLarge
	}
	if docsNow+1 > int64(lim.MaxDocsPerDrop) {
		return &store.QuotaExceeded{Quota: "docs"}
	}
	if bytesNow+size > lim.MaxBytesPerDrop {
		return &store.QuotaExceeded{Quota: "bytes"}
	}
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM docs WHERE drop_id = $1 AND collection = $2)`, dropID, collection).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(DISTINCT collection) FROM docs WHERE drop_id = $1`, dropID).Scan(&n); err != nil {
			return err
		}
		if n+1 > lim.MaxCollectionsPerDrop {
			return &store.QuotaExceeded{Quota: "collections"}
		}
	}
	if lim.MaxDocsPerMember > 0 {
		var mine int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM docs WHERE drop_id = $1 AND created_by = $2`, dropID, by).Scan(&mine); err != nil {
			return err
		}
		if mine+1 > lim.MaxDocsPerMember {
			return &store.QuotaExceeded{Quota: "memberDocs"}
		}
	}
	return nil
}

func (r *docs) insert(ctx context.Context, q querier, d *store.Doc, by store.Actor, lim store.DocLimits, docsNow, bytesNow int64) (*store.Doc, error) {
	size, err := storedSize(ctx, q, d.Data)
	if err != nil {
		return nil, err
	}
	if err := checkRoom(ctx, q, d.DropID, d.Collection, by.UserID, size, docsNow, bytesNow, lim); err != nil {
		return nil, err
	}
	// A user's id is that user's: decided here, under the usage lock and in the creating transaction,
	// so a create cannot race a check made before it.
	if d.ID != by.UserID {
		var taken bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, d.ID).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			return nil, store.ErrReservedID
		}
	}
	out, err := scanDoc(q.QueryRowContext(ctx, `INSERT INTO docs (`+docCols+`) VALUES ($1, $2, $3, nextval('docs_events_seq'), $4::jsonb, $5, $5, $6, $6) RETURNING `+docCols,
		d.DropID, d.Collection, d.ID, string(d.Data), by.UserID, ms(d.CreatedAt)))
	if isUnique(err) {
		return nil, store.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, `UPDATE db_usage SET docs = docs + 1, bytes = bytes + $2 WHERE drop_id = $1`, d.DropID, size); err != nil {
		return nil, err
	}
	return out, r.notify(ctx, q, out.Rev, d.DropID, d.Collection, d.ID, "create")
}

func (r *docs) Create(ctx context.Context, d *store.Doc, by store.Actor, lim store.DocLimits) (*store.Doc, error) {
	var out *store.Doc
	err := r.write(ctx, func(q querier) error {
		docsNow, bytesNow, err := lockUsage(ctx, q, d.DropID)
		if err != nil {
			return err
		}
		out, err = r.insert(ctx, q, d, by, lim, docsNow, bytesNow)
		return err
	})
	return out, err
}

func (r *docs) Get(ctx context.Context, dropID, collection, id string) (*store.Doc, error) {
	return scanDoc(r.db.q.QueryRowContext(ctx, `SELECT `+docCols+` FROM docs WHERE drop_id = $1 AND collection = $2 AND id = $3`, dropID, collection, id))
}

// current reads a document's creator and stored size under a row lock, for the writes that change
// one: the ownership decision and the byte accounting both come from this read, and the UPDATE
// below repeats the ownership condition so a row the lock did not cover cannot be written either.
func current(ctx context.Context, q querier, dropID, collection, id string) (createdBy string, size int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT created_by, octet_length(data::text) FROM docs WHERE drop_id = $1 AND collection = $2 AND id = $3 FOR UPDATE`, dropID, collection, id).Scan(&createdBy, &size)
	return createdBy, size, notFoundIfNoRows(err)
}

// mayChange decides whether by may update or delete a document that createdBy created: its creator
// and an editor always, and anyone in a shared collection unless the document sits under a user's
// own id, which stays that user's. The caller holds the document's row lock, and its statement
// names createdBy again, so the row the decision was made for is the row that changes.
func mayChange(ctx context.Context, q querier, dropID, collection, id, createdBy string, by store.Actor) (bool, error) {
	if createdBy == by.UserID || by.Editor {
		return true, nil
	}
	var shared, reserved bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shared_collections WHERE drop_id = $1 AND collection = $2),
		EXISTS (SELECT 1 FROM users WHERE id = $3 AND id <> $4)`, dropID, collection, id, by.UserID).Scan(&shared, &reserved)
	return shared && !reserved, err
}

// SetShared writes or removes the collection's row in shared_collections, under the drop's usage
// lock, which every document write holds before it reads the rule: a write that started before an
// unshare has finished by the time the unshare answers, and one that starts after sees it.
func (r *docs) SetShared(ctx context.Context, dropID, collection string, shared bool, by string, now time.Time) (bool, error) {
	changed := false
	err := r.write(ctx, func(q querier) error {
		if _, _, err := lockUsage(ctx, q, dropID); err != nil {
			return err
		}
		var res sql.Result
		var err error
		if shared {
			res, err = q.ExecContext(ctx, `INSERT INTO shared_collections (drop_id, collection, shared_by, shared_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (drop_id, collection) DO NOTHING`, dropID, collection, by, ms(now))
		} else {
			res, err = q.ExecContext(ctx, `DELETE FROM shared_collections WHERE drop_id = $1 AND collection = $2`, dropID, collection)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		changed = n > 0
		return err
	})
	return changed, err
}

// nullKeys is the top-level keys a patch removes: the ones whose value is JSON null. `||` alone would
// keep them with a null value.
func nullKeys(merge json.RawMessage) ([]string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(merge, &m); err != nil {
		return nil, err
	}
	keys := []string{}
	for k, v := range m {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

// grow applies a size change to the usage row and refuses one that takes the drop over its cap.
func grow(ctx context.Context, q querier, dropID string, delta int64, bytesNow int64, lim store.DocLimits) error {
	if delta > 0 && bytesNow+delta > lim.MaxBytesPerDrop {
		return &store.QuotaExceeded{Quota: "bytes"}
	}
	_, err := q.ExecContext(ctx, `UPDATE db_usage SET bytes = bytes + $2 WHERE drop_id = $1`, dropID, delta)
	return err
}

func (r *docs) Patch(ctx context.Context, dropID, collection, id string, merge json.RawMessage, by store.Actor, now time.Time, lim store.DocLimits) (*store.Doc, error) {
	keys, err := nullKeys(merge)
	if err != nil {
		return nil, fmt.Errorf("postgres: patch body: %w", err)
	}
	var out *store.Doc
	err = r.write(ctx, func(q querier) error {
		_, bytesNow, err := lockUsage(ctx, q, dropID)
		if err != nil {
			return err
		}
		createdBy, oldSize, err := current(ctx, q, dropID, collection, id)
		if err != nil {
			return err
		}
		may, err := mayChange(ctx, q, dropID, collection, id, createdBy, by)
		if err != nil {
			return err
		}
		if !may {
			return store.ErrForbidden
		}
		var newSize int64
		out, err = scanDocAnd(q.QueryRowContext(ctx, `UPDATE docs SET data = (data - $4::text[]) || ($5::jsonb - $4::text[]), rev = nextval('docs_events_seq'), updated_by = $6, updated_at = $7
			WHERE drop_id = $1 AND collection = $2 AND id = $3 AND created_by = $8 AND $9 RETURNING `+docCols+`, octet_length(data::text)`,
			dropID, collection, id, keys, string(merge), by.UserID, ms(now), createdBy, may), &newSize)
		if err != nil {
			return err
		}
		if newSize > lim.MaxDocBytes {
			return store.ErrDocTooLarge
		}
		if err := grow(ctx, q, dropID, newSize-oldSize, bytesNow, lim); err != nil {
			return err
		}
		return r.notify(ctx, q, out.Rev, dropID, collection, id, "update")
	})
	return out, err
}

func (r *docs) Put(ctx context.Context, dropID, collection, id string, data json.RawMessage, by store.Actor, now time.Time, lim store.DocLimits) (*store.Doc, bool, error) {
	var out *store.Doc
	created := false
	err := r.write(ctx, func(q querier) error {
		docsNow, bytesNow, err := lockUsage(ctx, q, dropID)
		if err != nil {
			return err
		}
		createdBy, oldSize, err := current(ctx, q, dropID, collection, id)
		if errors.Is(err, store.ErrNotFound) {
			created = true
			out, err = r.insert(ctx, q, &store.Doc{DropID: dropID, Collection: collection, ID: id, Data: data, CreatedAt: now}, by, lim, docsNow, bytesNow)
			return err
		}
		if err != nil {
			return err
		}
		may, err := mayChange(ctx, q, dropID, collection, id, createdBy, by)
		if err != nil {
			return err
		}
		if !may {
			return store.ErrForbidden
		}
		var newSize int64
		out, err = scanDocAnd(q.QueryRowContext(ctx, `UPDATE docs SET data = $4::jsonb, rev = nextval('docs_events_seq'), updated_by = $5, updated_at = $6
			WHERE drop_id = $1 AND collection = $2 AND id = $3 AND created_by = $7 AND $8 RETURNING `+docCols+`, octet_length(data::text)`,
			dropID, collection, id, string(data), by.UserID, ms(now), createdBy, may), &newSize)
		if err != nil {
			return err
		}
		if newSize > lim.MaxDocBytes {
			return store.ErrDocTooLarge
		}
		if err := grow(ctx, q, dropID, newSize-oldSize, bytesNow, lim); err != nil {
			return err
		}
		return r.notify(ctx, q, out.Rev, dropID, collection, id, "update")
	})
	return out, created, err
}

func (r *docs) Delete(ctx context.Context, dropID, collection, id string, by store.Actor) error {
	return r.write(ctx, func(q querier) error {
		if _, _, err := lockUsage(ctx, q, dropID); err != nil {
			return err
		}
		createdBy, size, err := current(ctx, q, dropID, collection, id)
		if err != nil {
			return err
		}
		may, err := mayChange(ctx, q, dropID, collection, id, createdBy, by)
		if err != nil {
			return err
		}
		if !may {
			return store.ErrForbidden
		}
		res, err := q.ExecContext(ctx, `DELETE FROM docs WHERE drop_id = $1 AND collection = $2 AND id = $3 AND created_by = $4 AND $5`, dropID, collection, id, createdBy, may)
		if err != nil {
			return err
		}
		if err := affectedOrNotFound(res); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE db_usage SET docs = docs - 1, bytes = bytes - $2 WHERE drop_id = $1`, dropID, size); err != nil {
			return err
		}
		var seq int64
		if err := q.QueryRowContext(ctx, `SELECT nextval('docs_events_seq')`).Scan(&seq); err != nil {
			return err
		}
		return r.notify(ctx, q, seq, dropID, collection, id, "delete")
	})
}

func (r *docs) Usage(ctx context.Context, dropID string) (store.DocUsage, error) {
	return usageIn(ctx, r.db.q, dropID)
}

func (r *docs) Collections(ctx context.Context, dropID string) ([]store.CollectionStat, error) {
	// A shared collection is listed with no documents too: its rule is there to be seen and undone.
	rows, err := r.db.q.QueryContext(ctx, `SELECT COALESCE(d.collection, s.collection) AS name, COALESCE(d.docs, 0), COALESCE(d.bytes, 0), s.collection IS NOT NULL
		FROM (SELECT collection, COUNT(*) AS docs, COALESCE(SUM(octet_length(data::text)), 0) AS bytes FROM docs WHERE drop_id = $1 GROUP BY collection) d
		FULL OUTER JOIN (SELECT collection FROM shared_collections WHERE drop_id = $1) s ON s.collection = d.collection
		ORDER BY name`, dropID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.CollectionStat
	for rows.Next() {
		var c store.CollectionStat
		if err := rows.Scan(&c.Name, &c.Docs, &c.Bytes, &c.Shared); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteCollection is the wipe: one transaction under the usage lock, and one notification with
// op wipe, which every replica turns into an emptied buffer and a reset for the collection's
// subscribers (design section 10).
func (r *docs) DeleteCollection(ctx context.Context, dropID, collection string) (int, error) {
	n := 0
	err := r.write(ctx, func(q querier) error {
		if _, _, err := lockUsage(ctx, q, dropID); err != nil {
			return err
		}
		var freed int64
		if err := q.QueryRowContext(ctx, `WITH gone AS (DELETE FROM docs WHERE drop_id = $1 AND collection = $2 RETURNING octet_length(data::text) AS b) SELECT COUNT(*), COALESCE(SUM(b), 0) FROM gone`, dropID, collection).Scan(&n, &freed); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE db_usage SET docs = docs - $2, bytes = bytes - $3 WHERE drop_id = $1`, dropID, n, freed); err != nil {
			return err
		}
		var seq int64
		if err := q.QueryRowContext(ctx, `SELECT nextval('docs_events_seq')`).Scan(&seq); err != nil {
			return err
		}
		return r.notify(ctx, q, seq, dropID, collection, "", "wipe")
	})
	return n, err
}

// DeleteByDrop is the reaper's step: every document and the usage row. No notification; a purged
// drop's streams end on their next heartbeat.
func (r *docs) DeleteByDrop(ctx context.Context, dropID string) error {
	if _, err := r.db.q.ExecContext(ctx, `DELETE FROM docs WHERE drop_id = $1`, dropID); err != nil {
		return err
	}
	_, err := r.db.q.ExecContext(ctx, `DELETE FROM db_usage WHERE drop_id = $1`, dropID)
	return err
}

// exportPage is how many documents an export reads per query. A variable so a test can make it small.
var exportPage = 500

// Export reads the collection a page at a time and calls fn only once a page's rows are closed. fn
// is where the API writes a line to a client that may be reading slowly, and a cursor held open
// across it would keep a pooled connection for the whole download: a few slow exports would then
// take the pool, and every other request on the replica with it. Each page starts after the last
// document of the one before, by (created_at, id), which the docs_drop_collection_created index
// orders, so a document written mid-export is either in a later page or after the end, never twice.
func (r *docs) Export(ctx context.Context, dropID, collection string, fn func(*store.Doc) error) error {
	var after *store.Doc
	for {
		page, err := r.exportPage(ctx, dropID, collection, after)
		if err != nil {
			return err
		}
		for _, d := range page {
			if err := fn(d); err != nil {
				return err
			}
		}
		if len(page) < exportPage {
			return nil
		}
		after = page[len(page)-1]
	}
}

func (r *docs) exportPage(ctx context.Context, dropID, collection string, after *store.Doc) ([]*store.Doc, error) {
	q, args := `SELECT `+docCols+` FROM docs WHERE drop_id = $1 AND collection = $2`, []any{dropID, collection}
	if after != nil {
		q += ` AND (created_at, id) > ($3, $4)`
		args = append(args, after.CreatedAt, after.ID)
	}
	q += fmt.Sprintf(` ORDER BY created_at ASC, id ASC LIMIT %d`, exportPage)
	rows, err := r.db.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	// rows.Err below reports a failure in the iteration; Close only releases the connection.
	defer func() { _ = rows.Close() }()
	out := make([]*store.Doc, 0, exportPage)
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
