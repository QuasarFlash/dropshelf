package postgres

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/store"
)

// connectors is the connector tables (design 2026-10-26 sections 6.1, 8.5, 8.6 and 13).
type connectors struct {
	db      *DB
	q       querier
	channel string
}

const sourceCols = "id, name, kind, driver, config, secret_sealed, secret_ref, cache_default_ms, cache_min_ms, timeout_ms, max_rows, max_bytes, max_concurrent, created_by, created_at, updated_at, grants_version"

func scanSource(r scanner) (*store.ConnectorSource, error) {
	var s store.ConnectorSource
	var config []byte
	var ref, createdBy sql.NullString
	var cacheDefault, cacheMin, timeout int64
	if err := r.Scan(&s.ID, &s.Name, &s.Kind, &s.Driver, &config, &s.SecretSealed, &ref,
		&cacheDefault, &cacheMin, &timeout, &s.MaxRows, &s.MaxBytes, &s.MaxConcurrent, &createdBy, &s.CreatedAt, &s.UpdatedAt, &s.GrantsVersion); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	s.CreatedBy = createdBy.String
	s.Config = json.RawMessage(config)
	s.SecretRef = ref.String
	s.CacheDefault, s.CacheMin, s.Timeout = msDur(cacheDefault), msDur(cacheMin), msDur(timeout)
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	s.Grants = []store.SourceGrant{}
	return &s, nil
}

func msDur(n int64) time.Duration { return time.Duration(n) * time.Millisecond }
func durMS(d time.Duration) int64 { return d.Milliseconds() }
func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

func (r *connectors) CreateSource(ctx context.Context, s *store.ConnectorSource) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO connector_sources (`+sourceCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		s.ID, s.Name, s.Kind, s.Driver, string(s.Config), nullBytes(s.SecretSealed), nullStr(s.SecretRef),
		durMS(s.CacheDefault), durMS(s.CacheMin), durMS(s.Timeout), s.MaxRows, s.MaxBytes, s.MaxConcurrent, nullStr(s.CreatedBy), ms(s.CreatedAt), ms(s.UpdatedAt),
		s.GrantsVersion)
	if isUnique(err) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	for _, g := range s.Grants {
		if _, err := r.q.ExecContext(ctx, `INSERT INTO connector_grants (id, source_id, kind, value, all_tables, scope, policy, visibility, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			grantID(g), s.ID, g.Kind, g.Value, g.All, grantScope(g), orDefault(g.Policy, store.PolicyOpen), orDefault(g.Visibility, store.GrantVisibilityAny), g.Note); err != nil {
			return err
		}
	}
	return nil
}

func (r *connectors) UpdateSource(ctx context.Context, s *store.ConnectorSource) error {
	res, err := r.q.ExecContext(ctx, `UPDATE connector_sources SET name = $2, kind = $3, driver = $4, config = $5, secret_sealed = $6, secret_ref = $7,
			cache_default_ms = $8, cache_min_ms = $9, timeout_ms = $10, max_rows = $11, max_bytes = $12,
			max_concurrent = $13, updated_at = $14
		WHERE id = $1`,
		s.ID, s.Name, s.Kind, s.Driver, string(s.Config), nullBytes(s.SecretSealed), nullStr(s.SecretRef),
		durMS(s.CacheDefault), durMS(s.CacheMin), durMS(s.Timeout), s.MaxRows, s.MaxBytes, s.MaxConcurrent, ms(s.UpdatedAt))
	if isUnique(err) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// grantID is a grant's id, a new one for a grant not saved yet.
func grantID(g store.SourceGrant) string {
	if g.ID != "" {
		return g.ID
	}
	return ulid.Make().String()
}

// grantScope is a grant's entries as stored, [] for none. An all grant with entries is stored as
// given, so the table's CHECK refuses it rather than the store quietly dropping them.
func grantScope(g store.SourceGrant) string {
	if len(g.Scope) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(g.Scope)
	return string(b)
}

// fillGrants reads the grants of every source in srcs.
func (r *connectors) fillGrants(ctx context.Context, srcs []*store.ConnectorSource) error {
	if len(srcs) == 0 {
		return nil
	}
	ids := make([]string, len(srcs))
	byID := make(map[string]*store.ConnectorSource, len(srcs))
	for i, s := range srcs {
		ids[i] = s.ID
		byID[s.ID] = s
	}
	rows, err := r.q.QueryContext(ctx, `SELECT source_id, id, kind, value, all_tables, scope, policy, visibility, note FROM connector_grants
		WHERE source_id = ANY($1) ORDER BY kind, value`, ids)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var g store.SourceGrant
		var scope []byte
		if err := rows.Scan(&id, &g.ID, &g.Kind, &g.Value, &g.All, &scope, &g.Policy, &g.Visibility, &g.Note); err != nil {
			return err
		}
		if err := json.Unmarshal(scope, &g.Scope); err != nil {
			return fmt.Errorf("postgres: source %s grant scope: %w", id, err)
		}
		if len(g.Scope) == 0 {
			g.Scope = nil
		}
		byID[id].Grants = append(byID[id].Grants, g)
	}
	return rows.Err()
}

// SetGrants is one statement, so a CHECK that refuses one grant leaves the version and the list as
// they were. Grants the new list does not name are deleted and the rest upserted, which never deletes
// and inserts one key in the same statement.
func (r *connectors) SetGrants(ctx context.Context, sourceID string, g []store.SourceGrant, want int64) (int64, error) {
	type row struct {
		ID         string          `json:"id"`
		Kind       string          `json:"kind"`
		Value      string          `json:"value"`
		All        bool            `json:"all_tables"`
		Scope      json.RawMessage `json:"scope"`
		Policy     string          `json:"policy"`
		Visibility string          `json:"visibility"`
		Note       string          `json:"note"`
	}
	in := make([]row, len(g))
	for i, x := range g {
		in[i] = row{ID: grantID(x), Kind: x.Kind, Value: x.Value, All: x.All, Scope: json.RawMessage(grantScope(x)),
			Policy: orDefault(x.Policy, store.PolicyOpen), Visibility: orDefault(x.Visibility, store.GrantVisibilityAny), Note: x.Note}
	}
	list, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	var version int64
	err = r.q.QueryRowContext(ctx, `WITH bump AS (
			UPDATE connector_sources SET grants_version = grants_version + 1 WHERE id = $1 AND grants_version = $2 RETURNING grants_version),
		g AS (SELECT * FROM jsonb_to_recordset($3::jsonb) AS x(id text, kind text, value text, all_tables boolean, scope jsonb, policy text, visibility text, note text)),
		del AS (DELETE FROM connector_grants c WHERE c.source_id = $1 AND EXISTS (SELECT 1 FROM bump)
			AND NOT EXISTS (SELECT 1 FROM g WHERE g.id = c.id)),
		up AS (INSERT INTO connector_grants (id, source_id, kind, value, all_tables, scope, policy, visibility, note)
			SELECT id, $1, kind, value, all_tables, scope, policy, visibility, note FROM g WHERE EXISTS (SELECT 1 FROM bump)
			ON CONFLICT (id) DO UPDATE SET kind = EXCLUDED.kind, value = EXCLUDED.value, all_tables = EXCLUDED.all_tables, scope = EXCLUDED.scope,
				policy = EXCLUDED.policy, visibility = EXCLUDED.visibility, note = EXCLUDED.note
				WHERE connector_grants.source_id = $1)
		SELECT grants_version FROM bump`, sourceID, want, string(list)).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		var n int
		if err := r.q.QueryRowContext(ctx, `SELECT count(*) FROM connector_sources WHERE id = $1`, sourceID).Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, store.ErrNotFound
		}
		return 0, store.ErrConflict
	}
	return version, err
}

func (r *connectors) GrantsVersion(ctx context.Context, sourceID string) (int64, error) {
	var v int64
	// FOR SHARE waits for a grant change in flight to commit or roll back, so a deploy recording
	// inside a transaction never reads the version before a change that is about to land.
	err := r.q.QueryRowContext(ctx, `SELECT grants_version FROM connector_sources WHERE id = $1 FOR SHARE`, sourceID).Scan(&v)
	return v, notFoundIfNoRows(err)
}

func (r *connectors) getOne(ctx context.Context, where string, arg any) (*store.ConnectorSource, error) {
	s, err := scanSource(r.q.QueryRowContext(ctx, `SELECT `+sourceCols+` FROM connector_sources WHERE `+where, arg))
	if err != nil {
		return nil, err
	}
	return s, r.fillGrants(ctx, []*store.ConnectorSource{s})
}

func (r *connectors) GetSource(ctx context.Context, id string) (*store.ConnectorSource, error) {
	return r.getOne(ctx, "id = $1", id)
}

func (r *connectors) LockSource(ctx context.Context, id string) (*store.ConnectorSource, error) {
	return r.getOne(ctx, "id = $1 FOR UPDATE", id)
}

func (r *connectors) DeleteSourceConsents(ctx context.Context, sourceID string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM query_consents WHERE source_id = $1`, sourceID)
	return err
}

func (r *connectors) GetSourceByName(ctx context.Context, name string) (*store.ConnectorSource, error) {
	return r.getOne(ctx, "name = $1", name)
}

func (r *connectors) ListSources(ctx context.Context) ([]store.ConnectorSource, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+sourceCols+` FROM connector_sources ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ptrs []*store.ConnectorSource
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		ptrs = append(ptrs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	if err := r.fillGrants(ctx, ptrs); err != nil {
		return nil, err
	}
	out := make([]store.ConnectorSource, len(ptrs))
	for i, s := range ptrs {
		out[i] = *s
	}
	return out, nil
}

func (r *connectors) DeleteSource(ctx context.Context, id string) error {
	// A drop in the trash can be restored, so its versions still hold the source; it is named as
	// deleted because its slug may now belong to a live drop as well.
	rows, err := r.q.QueryContext(ctx, `SELECT DISTINCT drops.slug || CASE WHEN drops.deleted_at IS NULL THEN '' ELSE ' (deleted)' END
		FROM drop_queries q JOIN deploys d ON d.id = q.deploy_id JOIN drops ON drops.id = d.drop_id
		WHERE q.source_id = $1 AND d.purged_at IS NULL ORDER BY 1`, id)
	if err != nil {
		return err
	}
	var slugs []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			_ = rows.Close()
			return err
		}
		slugs = append(slugs, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	if len(slugs) > 0 {
		return &store.InUseError{Slugs: slugs}
	}
	// Rows of purged versions are what a purge left behind before it deleted queries itself; they
	// hold nothing. Only those go: a version a deploy recorded after the check above keeps its rows,
	// and the foreign key then refuses the delete rather than the version losing its queries.
	if _, err := r.q.ExecContext(ctx, `DELETE FROM drop_queries q USING deploys d
		WHERE q.deploy_id = d.id AND q.source_id = $1 AND d.purged_at IS NOT NULL`, id); err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx, `DELETE FROM query_stats WHERE source_id = $1`, id); err != nil {
		return err
	}
	res, err := r.q.ExecContext(ctx, `DELETE FROM connector_sources WHERE id = $1`, id)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

const queryCols = "deploy_id, name, source_id, COALESCE(sql, ''), COALESCE(tool, ''), args, sql_hash, params, to_json(viewer_params), cache_ms, columns, relations, named, bound_to, listed, description, note, docs"

// scanQuery reads queryCols, and after them whatever more the statement selected, into more.
func scanQuery(r scanner, more ...any) (*store.DropQuery, error) {
	var q store.DropQuery
	var params, viewer, columns, relations, named, bound, args, docs []byte
	var cache sql.NullInt64
	dest := append([]any{&q.DeployID, &q.Name, &q.SourceID, &q.SQL, &q.Tool, &args, &q.SQLHash, &params, &viewer, &cache, &columns, &relations, &named, &bound, &q.Listed, &q.Description, &q.Note, &docs}, more...)
	if err := r.Scan(dest...); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	q.Params, q.Columns = json.RawMessage(params), json.RawMessage(columns)
	if len(args) > 0 {
		q.Args = json.RawMessage(args)
	}
	if len(docs) > 0 {
		q.Docs = json.RawMessage(docs)
	}
	q.Relations, q.Named = json.RawMessage(relations), json.RawMessage(named)
	if err := json.Unmarshal(bound, &q.BoundTo); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(viewer, &q.ViewerParams); err != nil {
		return nil, err
	}
	if q.ViewerParams == nil {
		q.ViewerParams = []string{}
	}
	if cache.Valid {
		d := msDur(cache.Int64)
		q.Cache = &d
	}
	return &q, nil
}

func jsonOrEmpty(b json.RawMessage, empty string) string {
	if len(b) == 0 {
		return empty
	}
	return string(b)
}

func (r *connectors) PutDeployQueries(ctx context.Context, deployID string, qs []store.DropQuery) error {
	for _, q := range qs {
		var cache any
		if q.Cache != nil {
			cache = durMS(*q.Cache)
		}
		viewer := q.ViewerParams
		if viewer == nil {
			viewer = []string{}
		}
		bound := q.BoundTo
		if bound == nil {
			bound = []store.GrantRef{}
		}
		boundJSON, err := json.Marshal(bound)
		if err != nil {
			return err
		}
		// A row is a statement, a call or a read of a collection: the empty ones are stored as NULL,
		// and the table refuses a row that is not exactly one of the three.
		var stmt, tool, args, docs any
		if len(q.Docs) > 0 {
			docs = string(q.Docs)
		}
		if q.SQL != "" {
			stmt = q.SQL
		}
		if q.Tool != "" {
			tool, args = q.Tool, jsonOrEmpty(q.Args, "{}")
		}
		if _, err := r.q.ExecContext(ctx, `INSERT INTO drop_queries (deploy_id, name, source_id, sql, sql_hash, params, viewer_params, cache_ms, columns,
				relations, named, bound_to, tool, args, listed, description, note, docs)
			VALUES ($1, $2, $3, $4, $5, $6, $7::text[], $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
			deployID, q.Name, q.SourceID, stmt, q.SQLHash, jsonOrEmpty(q.Params, "[]"), viewer, cache, jsonOrEmpty(q.Columns, "[]"),
			jsonOrEmpty(q.Relations, "[]"), jsonOrEmpty(q.Named, "[]"), string(boundJSON), tool, args, q.Listed, q.Description, q.Note, docs); err != nil {
			return err
		}
	}
	return nil
}

func (r *connectors) DeployQueries(ctx context.Context, deployID string) ([]store.DropQuery, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+queryCols+` FROM drop_queries WHERE deploy_id = $1 ORDER BY name`, deployID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.DropQuery{}
	for rows.Next() {
		q, err := scanQuery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *q)
	}
	return out, rows.Err()
}

func (r *connectors) DeployQuery(ctx context.Context, deployID, name string) (*store.DropQuery, error) {
	return scanQuery(r.q.QueryRowContext(ctx, `SELECT `+queryCols+` FROM drop_queries WHERE deploy_id = $1 AND name = $2`, deployID, name))
}

func (r *connectors) DeleteDeployQueries(ctx context.Context, deployID string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM drop_queries WHERE deploy_id = $1`, deployID)
	return err
}

const approvalCols = "a.drop_id, a.source_id, a.sql_hash, a.state, a.reason, a.note, a.prior_state, a.decided_by, a.decided_at, a.first_name"

func scanApprovalInto(a *store.QueryApproval, dest ...any) []any {
	return append([]any{&a.DropID, &a.SourceID, &a.SQLHash, &a.State, &a.Reason, &a.Note}, dest...)
}

func scanApproval(r scanner) (*store.QueryApproval, error) {
	var a store.QueryApproval
	var prior, by sql.NullString
	if err := r.Scan(scanApprovalInto(&a, &prior, &by, &a.DecidedAt, &a.FirstName)...); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	a.PriorState, a.DecidedBy, a.DecidedAt = prior.String, by.String, a.DecidedAt.UTC()
	return &a, nil
}

func (r *connectors) EnsureApproval(ctx context.Context, a *store.QueryApproval) (bool, error) {
	res, err := r.q.ExecContext(ctx, `INSERT INTO query_approvals (drop_id, source_id, sql_hash, state, reason, prior_state, decided_by, decided_at, first_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
		a.DropID, a.SourceID, a.SQLHash, a.State, a.Reason, nullStr(a.PriorState), nullStr(a.DecidedBy), ms(a.DecidedAt), a.FirstName)
	if err != nil {
		return false, err
	}
	created, err := affected(res)
	if err != nil {
		return false, err
	}
	stored, err := r.GetApproval(ctx, a.DropID, a.SourceID, a.SQLHash)
	if err != nil {
		return false, err
	}
	*a = *stored
	return created, nil
}

func (r *connectors) GetApproval(ctx context.Context, dropID, sourceID, hash string) (*store.QueryApproval, error) {
	return scanApproval(r.q.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM query_approvals a WHERE a.drop_id = $1 AND a.source_id = $2 AND a.sql_hash = $3`,
		dropID, sourceID, hash))
}

func (r *connectors) SetApproval(ctx context.Context, a *store.QueryApproval) error {
	res, err := r.q.ExecContext(ctx, `UPDATE query_approvals SET state = $4, reason = $5, prior_state = $6, decided_by = $7, decided_at = $8
		WHERE drop_id = $1 AND source_id = $2 AND sql_hash = $3`,
		a.DropID, a.SourceID, a.SQLHash, a.State, a.Reason, nullStr(a.PriorState), nullStr(a.DecidedBy), ms(a.DecidedAt))
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

// servingRow is the serving version's row of a drop's query with this source and hash (grants
// addendum 3): the live version when it has it, else the newest kept one; a pending, failed or purged
// version never serves. It needs the drops row joined as drops.
const servingRow = `FROM drop_queries q JOIN deploys d ON d.id = q.deploy_id
	WHERE d.drop_id = a.drop_id AND q.source_id = a.source_id AND q.sql_hash = a.sql_hash
	  AND d.purged_at IS NULL AND d.status IN ('live', 'ready', 'superseded')
	ORDER BY COALESCE(d.id = drops.current_deploy_id, false) DESC, d.version DESC LIMIT 1`

// latestQuery is a drop's query's SQL and who deployed it, from its serving version, or from its
// newest version of any status when none serves it, so a list never shows a query without its SQL.
const latestQuery = `(SELECT COALESCE(q.sql, '') AS sql, COALESCE(q.tool, '') AS tool, q.docs, d.created_by, q.params, q.bound_to, q.name,
		(q.listed AND COALESCE(d.id = drops.current_deploy_id, false)) AS listed, q.description, q.note FROM drop_queries q JOIN deploys d ON d.id = q.deploy_id
	WHERE d.drop_id = a.drop_id AND q.source_id = a.source_id AND q.sql_hash = a.sql_hash
	ORDER BY (d.purged_at IS NULL AND d.status IN ('live', 'ready', 'superseded')) DESC,
		COALESCE(d.id = drops.current_deploy_id, false) DESC, d.version DESC, q.listed DESC, q.name LIMIT 1)`

// Grant changes apply to retained queries even while archived. A restore can
// serve them before its background recheck runs.
const servedCols = `SELECT a.drop_id, drops.slug, a.source_id, a.sql_hash, s.name, a.state, COALESCE(a.prior_state, ''), a.reason, s.created_by,
	s.relations, s.named, s.bound_to, s.tool
	FROM query_approvals a JOIN drops ON drops.id = a.drop_id
	JOIN LATERAL (SELECT q.name, d.created_by, q.relations, q.named, q.bound_to, COALESCE(q.tool, '') AS tool ` + servingRow + `) s ON true
	WHERE a.state <> 'denied' AND drops.deleted_at IS NULL AND `

func (r *connectors) served(ctx context.Context, where string, arg any) ([]store.ServedQuery, error) {
	rows, err := r.q.QueryContext(ctx, servedCols+where+` ORDER BY drops.slug, a.source_id, a.sql_hash`, arg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.ServedQuery{}
	for rows.Next() {
		var q store.ServedQuery
		var relations, named, bound []byte
		if err := rows.Scan(&q.DropID, &q.DropSlug, &q.SourceID, &q.SQLHash, &q.Name, &q.State, &q.PriorState, &q.Reason, &q.DeployedBy,
			&relations, &named, &bound, &q.Tool); err != nil {
			return nil, err
		}
		q.Relations, q.Named = json.RawMessage(relations), json.RawMessage(named)
		if err := json.Unmarshal(bound, &q.BoundTo); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (r *connectors) ServedQueries(ctx context.Context, sourceID string) ([]store.ServedQuery, error) {
	return r.served(ctx, `a.source_id = $1`, sourceID)
}

func (r *connectors) ServedByDrop(ctx context.Context, dropID string) ([]store.ServedQuery, error) {
	return r.served(ctx, `a.drop_id = $1`, dropID)
}

func (r *connectors) PlannedQuery(ctx context.Context, dropID, sourceID, hash string) (json.RawMessage, json.RawMessage, json.RawMessage, error) {
	var cols, rels, named []byte
	err := r.q.QueryRowContext(ctx, `SELECT q.columns, q.relations, q.named FROM drop_queries q JOIN deploys d ON d.id = q.deploy_id
		WHERE d.drop_id = $1 AND q.source_id = $2 AND q.sql_hash = $3 ORDER BY d.version DESC LIMIT 1`, dropID, sourceID, hash).Scan(&cols, &rels, &named)
	if err != nil {
		return nil, nil, nil, notFoundIfNoRows(err)
	}
	return json.RawMessage(cols), json.RawMessage(rels), json.RawMessage(named), nil
}

func approvalKey(a store.QueryApproval) string { return a.DropID + "|" + a.SourceID + "|" + a.SQLHash }

// decodeApprovalCursor is decodeCursor for an approval's key, drop|source|hash, which is not one id.
func decodeApprovalCursor(c string) (time.Time, string, bool, error) {
	if c == "" {
		return time.Time{}, "", false, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("%w: not base64url", store.ErrInvalidCursor)
	}
	ts, key, found := strings.Cut(string(b), "|")
	if !found || strings.Count(key, "|") != 2 {
		return time.Time{}, "", false, fmt.Errorf("%w: expected decidedAt|drop|source|hash", store.ErrInvalidCursor)
	}
	at, err := time.Parse(cursorLayout, ts)
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("%w: bad timestamp", store.ErrInvalidCursor)
	}
	return at, key, true, nil
}

func (r *connectors) ListApprovals(ctx context.Context, opts store.ApprovalListOptions) (store.Page[store.ApprovalRow], error) {
	limit := clampLimit(opts.Limit)
	cu, cid, hasCursor, err := decodeApprovalCursor(opts.Cursor)
	if err != nil {
		return store.Page[store.ApprovalRow]{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	since := now.UTC().AddDate(0, 0, -6).Format("2006-01-02")
	args := []any{since}
	var conds []string
	for _, f := range []struct{ col, v string }{{"a.source_id", opts.SourceID}, {"a.drop_id", opts.DropID}, {"a.state", opts.State}} {
		if f.v != "" {
			args = append(args, f.v)
			conds = append(conds, fmt.Sprintf("%s = $%d", f.col, len(args)))
		}
	}
	if opts.DropSlugHas != "" {
		args = append(args, opts.DropSlugHas)
		conds = append(conds, fmt.Sprintf("strpos(drops.slug, $%d) > 0 AND drops.deleted_at IS NULL", len(args)))
	}
	switch {
	case opts.Under != nil && opts.Under.Role:
		args = append(args, store.GrantRole)
		conds = append(conds, fmt.Sprintf("EXISTS (SELECT 1 FROM jsonb_array_elements(l.bound_to) e WHERE e->>'kind' = $%d)", len(args)))
	case opts.Under != nil:
		args = append(args, opts.Under.IDs)
		conds = append(conds, fmt.Sprintf("EXISTS (SELECT 1 FROM jsonb_array_elements(l.bound_to) e WHERE e->>'id' = ANY($%d))", len(args)))
	}
	if hasCursor {
		args = append(args, cu, cid)
		conds = append(conds, fmt.Sprintf("(a.decided_at < $%d OR (a.decided_at = $%d AND (a.drop_id || '|' || a.source_id || '|' || a.sql_hash) < $%d))",
			len(args)-1, len(args)-1, len(args)))
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit+1)
	rows, err := r.q.QueryContext(ctx, `SELECT `+approvalCols+`, drops.slug, s.name, COALESCE(l.sql, ''), COALESCE(l.tool, ''), COALESCE(l.created_by, ''), COALESCE(l.bound_to, '[]'),
			COALESCE(st.runs, 0), COALESCE(st.cache_hits, 0), COALESCE(st.errors, 0), COALESCE(st.total_ms, 0), COALESCE(st.max_ms, 0), st.last_run_at,
			COALESCE(st.last_error, ''), COALESCE(st.asks, 0), COALESCE(st.asks_stopped, 0),
			COALESCE(l.name, ''), COALESCE(l.listed, false), COALESCE(l.description, ''), COALESCE(l.note, ''), ld.name IS NOT NULL, COALESCE(ld.reason, ''), l.docs
		FROM query_approvals a JOIN drops ON drops.id = a.drop_id JOIN connector_sources s ON s.id = a.source_id
		LEFT JOIN LATERAL `+latestQuery+` l ON true
		LEFT JOIN listing_denials ld ON ld.drop_id = a.drop_id AND ld.name = l.name
		LEFT JOIN LATERAL (SELECT SUM(runs) runs, SUM(cache_hits) cache_hits, SUM(errors) errors, SUM(total_ms) total_ms, MAX(max_ms) max_ms,
				MAX(last_run_at) last_run_at, SUM(asks) asks, SUM(asks_stopped) asks_stopped,
				(SELECT x.last_error FROM query_stats x WHERE x.drop_id = a.drop_id AND x.source_id = a.source_id AND x.sql_hash = a.sql_hash
					AND x.day >= $1::date AND x.last_error <> '' ORDER BY x.day DESC LIMIT 1) last_error
			FROM query_stats y WHERE y.drop_id = a.drop_id AND y.source_id = a.source_id AND y.sql_hash = a.sql_hash AND y.day >= $1::date) st ON true
		`+where+fmt.Sprintf(` ORDER BY a.decided_at DESC, (a.drop_id || '|' || a.source_id || '|' || a.sql_hash) DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return store.Page[store.ApprovalRow]{}, err
	}
	defer func() { _ = rows.Close() }()
	var items []store.ApprovalRow
	for rows.Next() {
		var row store.ApprovalRow
		var prior, by sql.NullString
		var last sql.NullTime
		var bound, docs []byte
		if err := rows.Scan(scanApprovalInto(&row.QueryApproval, &prior, &by, &row.DecidedAt, &row.FirstName, &row.DropSlug, &row.SourceName,
			&row.SQL, &row.Tool, &row.DeployedBy, &bound, &row.Stats7d.Runs, &row.Stats7d.CacheHits, &row.Stats7d.Errors, &row.Stats7d.TotalMS, &row.Stats7d.MaxMS,
			&last, &row.Stats7d.LastError, &row.Stats7d.Asks, &row.Stats7d.AsksStopped,
			&row.Name, &row.Listing.Listed, &row.Listing.Description, &row.Listing.Note, &row.Listing.Denied, &row.Listing.DeniedReason, &docs)...); err != nil {
			return store.Page[store.ApprovalRow]{}, err
		}
		if len(docs) > 0 {
			row.Docs = json.RawMessage(docs)
		}
		row.PriorState, row.DecidedBy, row.DecidedAt = prior.String, by.String, row.DecidedAt.UTC()
		if err := json.Unmarshal(bound, &row.BoundTo); err != nil {
			return store.Page[store.ApprovalRow]{}, err
		}
		row.Stats7d.DropID, row.Stats7d.SourceID, row.Stats7d.SQLHash = row.DropID, row.SourceID, row.SQLHash
		row.Stats7d.LastRunAt = timePtr(last)
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return store.Page[store.ApprovalRow]{}, err
	}
	page := store.Page[store.ApprovalRow]{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := items[limit-1]
		page.NextCursor = encodeCursor(last.DecidedAt, approvalKey(last.QueryApproval))
	}
	return page, nil
}

func (r *connectors) QueriesForSource(ctx context.Context, sourceID string) ([]store.SourceQuery, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT a.drop_id, drops.slug, a.sql_hash, l.sql, a.state, COALESCE(a.prior_state, ''), l.params, l.bound_to
		FROM query_approvals a JOIN drops ON drops.id = a.drop_id
		JOIN LATERAL `+latestQuery+` l ON true
		WHERE a.source_id = $1 ORDER BY drops.slug, a.sql_hash`, sourceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.SourceQuery{}
	for rows.Next() {
		var q store.SourceQuery
		var params, bound []byte
		if err := rows.Scan(&q.DropID, &q.DropSlug, &q.SQLHash, &q.SQL, &q.State, &q.PriorState, &params, &bound); err != nil {
			return nil, err
		}
		q.Params = json.RawMessage(params)
		if err := json.Unmarshal(bound, &q.BoundTo); err != nil {
			return nil, fmt.Errorf("postgres: query %s bound_to: %w", q.SQLHash, err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (r *connectors) ResealSecret(ctx context.Context, sourceID string, from, to []byte) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE connector_sources SET secret_sealed = $3 WHERE id = $1 AND secret_sealed = $2`, sourceID, from, to)
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *connectors) SourceUsage(ctx context.Context, day time.Time) (map[string]store.SourceUsage, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT s.id,
			(SELECT count(DISTINCT d.drop_id) FROM drop_queries q JOIN deploys d ON d.id = q.deploy_id JOIN drops dr ON dr.id = d.drop_id
				WHERE q.source_id = s.id AND d.purged_at IS NULL AND d.status IN ('live', 'ready', 'superseded') AND dr.deleted_at IS NULL),
			(SELECT count(*) FROM query_approvals a JOIN drops dr ON dr.id = a.drop_id
				WHERE a.source_id = s.id AND a.state = 'pending' AND dr.deleted_at IS NULL),
			(SELECT count(*) FROM query_approvals a JOIN drops dr ON dr.id = a.drop_id
				WHERE a.source_id = s.id AND a.state = 'blocked' AND dr.deleted_at IS NULL),
			(SELECT COALESCE(sum(st.errors), 0) FROM query_stats st WHERE st.source_id = s.id AND st.day = $1::date)
		FROM connector_sources s`, day.UTC().Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]store.SourceUsage{}
	for rows.Next() {
		var id string
		var u store.SourceUsage
		if err := rows.Scan(&id, &u.Drops, &u.Waiting, &u.Blocked, &u.ErrorsDay); err != nil {
			return nil, err
		}
		out[id] = u
	}
	return out, rows.Err()
}

func (r *connectors) AddStats(ctx context.Context, rows []store.QueryStat) error {
	// The runtime retries the whole batch on failure, so no part may commit on its own.
	// An existing transaction owns the commit when the caller supplied one.
	if r.db.tx == nil {
		return r.db.Tx(ctx, func(tx store.Store) error { return tx.Connectors().AddStats(ctx, rows) })
	}
	for _, s := range rows {
		if _, err := r.q.ExecContext(ctx, `INSERT INTO query_stats (drop_id, source_id, sql_hash, day, runs, cache_hits, errors, total_ms, max_ms, last_run_at, last_error, asks, asks_stopped)
			VALUES ($1, $2, $3, $4::date, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (drop_id, source_id, sql_hash, day) DO UPDATE SET
				runs = query_stats.runs + EXCLUDED.runs, cache_hits = query_stats.cache_hits + EXCLUDED.cache_hits,
				errors = query_stats.errors + EXCLUDED.errors, total_ms = query_stats.total_ms + EXCLUDED.total_ms,
				asks = query_stats.asks + EXCLUDED.asks, asks_stopped = query_stats.asks_stopped + EXCLUDED.asks_stopped,
				max_ms = GREATEST(query_stats.max_ms, EXCLUDED.max_ms),
				last_run_at = GREATEST(query_stats.last_run_at, EXCLUDED.last_run_at),
				last_error = CASE WHEN EXCLUDED.last_error <> '' AND COALESCE(EXCLUDED.last_run_at, 'infinity') >= COALESCE(query_stats.last_run_at, '-infinity')
					THEN EXCLUDED.last_error ELSE query_stats.last_error END`,
			s.DropID, s.SourceID, s.SQLHash, s.Day.UTC().Format("2006-01-02"), s.Runs, s.CacheHits, s.Errors, s.TotalMS, s.MaxMS, msPtr(s.LastRunAt), s.LastError, s.Asks, s.AsksStopped); err != nil {
			return err
		}
	}
	return nil
}

func (r *connectors) DeleteStatsBefore(ctx context.Context, day time.Time) (int, error) {
	res, err := r.q.ExecContext(ctx, `DELETE FROM query_stats WHERE day < $1::date`, day.UTC().Format("2006-01-02"))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (r *connectors) DeleteByDrop(ctx context.Context, dropID string) error {
	if _, err := r.q.ExecContext(ctx, `DELETE FROM query_approvals WHERE drop_id = $1`, dropID); err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx, `DELETE FROM query_stats WHERE drop_id = $1`, dropID); err != nil {
		return err
	}
	_, err := r.q.ExecContext(ctx, `DELETE FROM listing_denials WHERE drop_id = $1`, dropID)
	return err
}

func (r *connectors) NotifyInvalidation(ctx context.Context, payload string) error {
	_, err := r.q.ExecContext(ctx, `SELECT pg_notify($1, $2)`, r.channel, payload)
	return err
}

func (r *connectors) SetApprovalNote(ctx context.Context, dropID, sourceID, hash, note string) error {
	res, err := r.q.ExecContext(ctx, `UPDATE query_approvals SET note = $4 WHERE drop_id = $1 AND source_id = $2 AND sql_hash = $3`,
		dropID, sourceID, hash, note)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *connectors) SetApprovalIf(ctx context.Context, a *store.QueryApproval, want string) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE query_approvals SET state = $4, reason = $5, prior_state = $6, decided_by = $7, decided_at = $8
		WHERE drop_id = $1 AND source_id = $2 AND sql_hash = $3 AND state = $9`,
		a.DropID, a.SourceID, a.SQLHash, a.State, a.Reason, nullStr(a.PriorState), nullStr(a.DecidedBy), ms(a.DecidedAt), want)
	if err != nil {
		return false, err
	}
	return affected(res)
}

// orDefault is v, or def when v is empty.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

const connectionCols = "source_id, user_id, secret_sealed, state, expires_at, connected_at, last_used_at, last_error"

func scanConnection(r scanner) (*store.Connection, error) {
	var c store.Connection
	var expires sql.NullTime
	if err := r.Scan(&c.SourceID, &c.UserID, &c.SecretSealed, &c.State, &expires, &c.ConnectedAt, &c.LastUsedAt, &c.LastError); err != nil {
		return nil, notFoundIfNoRows(err)
	}
	if expires.Valid {
		t := expires.Time
		c.ExpiresAt = &t
	}
	return &c, nil
}

func (r *connectors) PutConnection(ctx context.Context, c *store.Connection) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO connector_connections (`+connectionCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (source_id, user_id) DO UPDATE SET secret_sealed = EXCLUDED.secret_sealed, state = EXCLUDED.state,
			expires_at = EXCLUDED.expires_at, connected_at = EXCLUDED.connected_at, last_used_at = EXCLUDED.last_used_at,
			last_error = EXCLUDED.last_error`,
		c.SourceID, c.UserID, c.SecretSealed, c.State, c.ExpiresAt, c.ConnectedAt, c.LastUsedAt, c.LastError)
	return err
}

func (r *connectors) GetConnection(ctx context.Context, sourceID, userID string) (*store.Connection, error) {
	return scanConnection(r.q.QueryRowContext(ctx, `SELECT `+connectionCols+` FROM connector_connections WHERE source_id = $1 AND user_id = $2`,
		sourceID, userID))
}

func (r *connectors) LockConnection(ctx context.Context, sourceID, userID string) (*store.Connection, error) {
	return scanConnection(r.q.QueryRowContext(ctx, `SELECT `+connectionCols+` FROM connector_connections
		WHERE source_id = $1 AND user_id = $2 FOR UPDATE`, sourceID, userID))
}

func (r *connectors) connections(ctx context.Context, query string, args ...any) ([]store.Connection, error) {
	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (r *connectors) ConnectionsByUser(ctx context.Context, userID string) ([]store.Connection, error) {
	return r.connections(ctx, `SELECT `+connectionCols+` FROM connector_connections WHERE user_id = $1 ORDER BY source_id`, userID)
}

func (r *connectors) ConnectionsBySource(ctx context.Context, sourceID string) ([]store.Connection, error) {
	return r.connections(ctx, `SELECT `+connectionCols+` FROM connector_connections WHERE source_id = $1 ORDER BY connected_at, user_id`, sourceID)
}

func (r *connectors) AllConnections(ctx context.Context) ([]store.Connection, error) {
	return r.connections(ctx, `SELECT `+connectionCols+` FROM connector_connections ORDER BY source_id, user_id`)
}

func (r *connectors) CountConnections(ctx context.Context, sourceID string) (int, error) {
	var n int
	err := r.q.QueryRowContext(ctx, `SELECT count(*) FROM connector_connections WHERE source_id = $1`, sourceID).Scan(&n)
	return n, err
}

func (r *connectors) SetConnectionState(ctx context.Context, sourceID, userID, state, lastError string) error {
	res, err := r.q.ExecContext(ctx, `UPDATE connector_connections SET state = $3, last_error = $4 WHERE source_id = $1 AND user_id = $2`,
		sourceID, userID, state, lastError)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *connectors) TouchConnection(ctx context.Context, sourceID, userID string, at time.Time) error {
	res, err := r.q.ExecContext(ctx, `UPDATE connector_connections SET last_used_at = $3 WHERE source_id = $1 AND user_id = $2`,
		sourceID, userID, at)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *connectors) DeleteConnection(ctx context.Context, sourceID, userID string) error {
	res, err := r.q.ExecContext(ctx, `DELETE FROM connector_connections WHERE source_id = $1 AND user_id = $2`, sourceID, userID)
	if err != nil {
		return err
	}
	return affectedOrNotFound(res)
}

func (r *connectors) DeleteConnections(ctx context.Context, sourceID string) (int, error) {
	res, err := r.q.ExecContext(ctx, `DELETE FROM connector_connections WHERE source_id = $1`, sourceID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (r *connectors) ResealConnection(ctx context.Context, sourceID, userID string, from, to []byte) (bool, error) {
	res, err := r.q.ExecContext(ctx, `UPDATE connector_connections SET secret_sealed = $4
		WHERE source_id = $1 AND user_id = $2 AND secret_sealed = $3`, sourceID, userID, from, to)
	if err != nil {
		return false, err
	}
	return affected(res)
}

func (r *connectors) PutConsents(ctx context.Context, dropID, userID string, keys []store.ConsentKey, at time.Time) error {
	for _, k := range keys {
		if _, err := r.q.ExecContext(ctx, `INSERT INTO query_consents (drop_id, source_id, sql_hash, user_id, confirmed_at)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, dropID, k.SourceID, k.SQLHash, userID, at); err != nil {
			return err
		}
	}
	return nil
}

func (r *connectors) MissingConsents(ctx context.Context, dropID, userID string, keys []store.ConsentKey) ([]store.ConsentKey, error) {
	missing := []store.ConsentKey{}
	for _, k := range keys {
		var one int
		err := r.q.QueryRowContext(ctx, `SELECT 1 FROM query_consents WHERE drop_id = $1 AND source_id = $2 AND sql_hash = $3 AND user_id = $4`,
			dropID, k.SourceID, k.SQLHash, userID).Scan(&one)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			missing = append(missing, k)
		case err != nil:
			return nil, err
		}
	}
	return missing, nil
}

func (r *connectors) QueryConsents(ctx context.Context, dropID string) ([]store.Consent, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT drop_id, source_id, sql_hash, user_id, confirmed_at FROM query_consents
		WHERE drop_id = $1 ORDER BY confirmed_at DESC, user_id, source_id, sql_hash`, dropID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.Consent{}
	for rows.Next() {
		var c store.Consent
		if err := rows.Scan(&c.DropID, &c.SourceID, &c.SQLHash, &c.UserID, &c.ConfirmedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *connectors) DeleteDropConsents(ctx context.Context, dropID, userID string) error {
	if userID == "" {
		_, err := r.q.ExecContext(ctx, `DELETE FROM query_consents WHERE drop_id = $1`, dropID)
		return err
	}
	_, err := r.q.ExecContext(ctx, `DELETE FROM query_consents WHERE drop_id = $1 AND user_id = $2`, dropID, userID)
	return err
}

func (r *connectors) AccessChoice(ctx context.Context, dropID, userID string) (string, error) {
	var access string
	err := r.q.QueryRowContext(ctx, `SELECT access FROM drop_access_choices WHERE drop_id = $1 AND user_id = $2`, dropID, userID).Scan(&access)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return access, err
}

func (r *connectors) SetAccessChoice(ctx context.Context, dropID, userID, access string) error {
	if access == "" {
		_, err := r.q.ExecContext(ctx, `DELETE FROM drop_access_choices WHERE drop_id = $1 AND user_id = $2`, dropID, userID)
		return err
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO drop_access_choices (drop_id, user_id, access) VALUES ($1, $2, $3)
		ON CONFLICT (drop_id, user_id) DO UPDATE SET access = EXCLUDED.access`, dropID, userID, access)
	return err
}
