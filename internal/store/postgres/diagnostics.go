package postgres

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// ServerInfo reads the database server's version and clock. It only reads.
func (d *DB) ServerInfo(ctx context.Context) (store.ServerInfo, error) {
	var info store.ServerInfo
	var version string
	if err := d.q.QueryRowContext(ctx, `SELECT current_setting('server_version'), clock_timestamp()`).Scan(&version, &info.Now); err != nil {
		return info, fmt.Errorf("postgres: server info: %w", err)
	}
	// "16.4 (Debian 16.4-1.pgdg120+2)": the number alone, since the rest names the build's host.
	info.Version, _, _ = strings.Cut(version, " ")
	return info, nil
}

// Diagnostics counts what the instance holds, and nothing that names a thing of anyone's. It only
// reads.
func (d *DB) Diagnostics(ctx context.Context, now time.Time) (*store.Diagnostics, error) {
	out := &store.Diagnostics{TableRows: map[string]int64{}, DropsByType: map[string]int{}, DropsByVisibility: map[string]int{}}
	wrap := func(err error) error { return fmt.Errorf("postgres: diagnostics: %w", err) }
	if err := d.q.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&out.DatabaseBytes); err != nil {
		return nil, wrap(err)
	}
	// The statistics collector's live-row estimates: counting every table exactly would scan them.
	// Only the tables the migrations create: a schema an instance shares may hold other tables,
	// whose names are not dropshelf's to report.
	tables, err := ownTables()
	if err != nil {
		return nil, wrap(err)
	}
	rows, err := d.q.QueryContext(ctx, `SELECT relname, n_live_tup FROM pg_stat_user_tables
		WHERE schemaname = current_schema() AND relname = ANY($1)`, tables)
	if err != nil {
		return nil, wrap(err)
	}
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			_ = rows.Close()
			return nil, wrap(err)
		}
		out.TableRows[name] = n
	}
	if err := rows.Close(); err != nil {
		return nil, wrap(err)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(err)
	}
	if err := d.q.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE disabled_at IS NOT NULL) FROM users`).
		Scan(&out.Members, &out.MembersDisabled); err != nil {
		return nil, wrap(err)
	}
	// One read for both, so the two breakdowns always count the same drops.
	drops, err := d.q.QueryContext(ctx, `SELECT type, visibility, count(*) FROM drops WHERE deleted_at IS NULL GROUP BY 1, 2`)
	if err != nil {
		return nil, wrap(err)
	}
	for drops.Next() {
		var typ, vis string
		var n int
		if err := drops.Scan(&typ, &vis, &n); err != nil {
			_ = drops.Close()
			return nil, wrap(err)
		}
		out.DropsByType[typ] += n
		out.DropsByVisibility[vis] += n
	}
	if err := drops.Close(); err != nil {
		return nil, wrap(err)
	}
	if err := drops.Err(); err != nil {
		return nil, wrap(err)
	}
	if err := d.q.QueryRowContext(ctx, `
		SELECT count(*) FROM deploys v JOIN drops s ON s.id = v.drop_id
		WHERE s.deleted_at IS NULL AND v.status IN ('live', 'ready', 'superseded')
		  AND v.purged_at IS NULL AND v.purging_at IS NULL`).Scan(&out.Versions); err != nil {
		return nil, wrap(err)
	}
	if err := d.q.QueryRowContext(ctx, `
		SELECT count(*) FROM drop_assets a JOIN drops s ON s.id = a.drop_id
		WHERE s.deleted_at IS NULL AND a.status = 'ready'`).Scan(&out.Assets); err != nil {
		return nil, wrap(err)
	}
	if err := d.q.QueryRowContext(ctx, `SELECT count(*) FROM deploys WHERE status = 'failed'
		AND COALESCE(finished_at, created_at) > $1 AND COALESCE(finished_at, created_at) <= $2`,
		now.Add(-7*24*time.Hour), now).Scan(&out.FailedDeploys7d); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

var createTable = regexp.MustCompile(`(?i)CREATE TABLE (?:IF NOT EXISTS )?([a-z_][a-z0-9_]*)`)

// ownTables is every table the migrations create, and the one Migrate keeps its record in.
func ownTables() ([]string, error) {
	files, err := migrations()
	if err != nil {
		return nil, err
	}
	names := []string{"schema_migrations"}
	for _, f := range files {
		text, err := migrationFS.ReadFile("migrations/" + f.name)
		if err != nil {
			return nil, err
		}
		for _, m := range createTable.FindAllStringSubmatch(string(text), -1) {
			names = append(names, strings.ToLower(m[1]))
		}
	}
	return names, nil
}
