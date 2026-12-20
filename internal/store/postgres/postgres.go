// Package postgres implements store.Store on PostgreSQL 14 or later through pgx and database/sql.
// The conformance suite in conformance_test.go is the specification of the interface it
// implements.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/dropshelf/dropshelf/internal/store"
)

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type scanner interface{ Scan(dest ...any) error }

// DB implements store.Store. Inside Tx, q is the transaction.
type DB struct {
	db *sql.DB
	q  querier
	tx *sql.Tx
	// url is the connection string Open was given, for the bus's listener connection; channel is
	// dropshelf_docs_<current_schema()>, read once at Open.
	url     string
	channel string
	// connChannel carries connectors' invalidations: dropshelf_connectors_<schema>.
	connChannel string
}

// The pool of one replica. It opens up to maxConns connections and keeps every one of them between
// bursts, so a burst does not wait for new connections. A connection nobody has used for
// connIdleTime is closed, so a replica that has gone quiet hands the pool back to Postgres, whose
// own limit every replica shares.
const (
	maxConns     = 16
	connIdleTime = time.Minute
	connLifetime = 30 * time.Minute
)

// Open connects and pings. The URL is passed to pgx as is, so sslmode, search_path and every other
// libpq parameter work.
func Open(url string) (*DB, error) { return openPool(url, connIdleTime) }

// openPool is Open with the idle time named, for a test that cannot wait a minute.
func openPool(url string, idleTime time.Duration) (*DB, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("postgres: open: %w", err)
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxIdleTime(idleTime)
	db.SetConnMaxLifetime(connLifetime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		// The ping failure is what Open reports; a pool that also fails to close adds nothing to it.
		_ = db.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	var schema string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("postgres: current schema: %w", err)
	}
	d := &DB{db: db, q: db, url: url, channel: "dropshelf_docs_" + schema, connChannel: "dropshelf_connectors_" + schema}
	return d, nil
}

// DB is the underlying pool, for tests outside this package that need a raw statement.
func (d *DB) DB() *sql.DB { return d.db }

func (d *DB) Users() store.UserRepo          { return &users{q: d.q} }
func (d *DB) Identities() store.IdentityRepo { return &identities{q: d.q} }

// Drops tells the repository whether it is transaction-scoped, because DropRepo.LockOwner may only
// run inside a transaction. d.tx is non-nil exactly for the store Tx
// hands its callback.
func (d *DB) Drops() store.DropRepo { return &drops{q: d.q, inTx: d.tx != nil} }

func (d *DB) Deploys() store.DeployRepo             { return &deploys{q: d.q} }
func (d *DB) Tokens() store.TokenRepo               { return &tokens{q: d.q} }
func (d *DB) Grants() store.GrantRepo               { return &grants{q: d.q} }
func (d *DB) OAuthGrants() store.OAuthGrantRepo     { return &oauthGrants{db: d} }
func (d *DB) UploadTickets() store.UploadTicketRepo { return &uploadTickets{q: d.q} }
func (d *DB) BrowserLinks() store.BrowserLinkRepo   { return &browserLinks{q: d.q} }
func (d *DB) Social() store.SocialRepo              { return &social{q: d.q} }
func (d *DB) Notifications() store.NotificationRepo { return &notifications{q: d.q} }
func (d *DB) Quotas() store.QuotaRepo               { return &quotas{q: d.q} }

func (d *DB) Docs() store.DocRepo              { return &docs{db: d} }
func (d *DB) Assets() store.AssetRepo          { return &assets{db: d} }
func (d *DB) DropLimits() store.DropLimitsRepo { return &dropLimits{q: d.q} }
func (d *DB) Connectors() store.ConnectorRepo {
	return &connectors{db: d, q: d.q, channel: d.connChannel}
}

// NotifyChannel is the channel every document write announces itself on: dropshelf_docs_<schema>,
// so an instance on public listens on dropshelf_docs_public and a test schema never hears another's.
func (d *DB) NotifyChannel() string { return d.channel }

// ConnectorsChannel is the channel admin changes to connectors are announced on, so every replica
// drops what they invalidate (connectors design 2026-10-26 section 11.3).
func (d *DB) ConnectorsChannel() string { return d.connChannel }

// URL is the connection string Open was given, for the listener connection the bus opens outside
// the pool.
func (d *DB) URL() string { return d.url }

// NotifyQueueUsage is pg_notification_queue_usage(): the fraction of the notification queue in use.
// A stalled listener fills it, and then every write fails.
func (d *DB) NotifyQueueUsage(ctx context.Context) (float64, error) {
	var f float64
	err := d.db.QueryRowContext(ctx, `SELECT pg_notification_queue_usage()`).Scan(&f)
	return f, err
}

// Tx runs fn in a transaction at the default READ COMMITTED level, which the claim queries rely on.
// A nested call reuses the enclosing transaction. A panicking callback is rolled back and re-panicked.
func (d *DB) Tx(ctx context.Context, fn func(tx store.Store) error) error {
	if d.tx != nil {
		return fn(d)
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("postgres: begin: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	scoped := &DB{db: d.db, q: tx, tx: tx, url: d.url, channel: d.channel, connChannel: d.connChannel}
	if err := fn(scoped); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// savepointName is the one name this driver's savepoints take. Postgres lets the same name be
// established more than once and resolves ROLLBACK TO and RELEASE against the most recent, so a
// nested Savepoint behaves like the stack it is without the names having to be generated.
const savepointName = "dropshelf_sp"

// Savepoint is why store.Store has the method: on this driver a failed statement aborts the whole
// transaction, so a retry loop around an insert needs a boundary to roll back to. The rollback is
// what makes the transaction usable again, so a rollback that itself fails is reported alongside
// fn's error rather than hidden behind it, because the caller's next attempt is not going to work.
func (d *DB) Savepoint(ctx context.Context, fn func(tx store.Store) error) error {
	if d.tx == nil {
		return store.ErrOutsideTx
	}
	if _, err := d.q.ExecContext(ctx, "SAVEPOINT "+savepointName); err != nil {
		return fmt.Errorf("postgres: savepoint: %w", err)
	}
	if err := fn(d); err != nil {
		if _, rerr := d.q.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+savepointName); rerr != nil {
			return errors.Join(err, fmt.Errorf("postgres: rollback to savepoint: %w", rerr))
		}
		// Rolling back to a savepoint leaves it established, so a retry would stack a second one of
		// the same name. The scope is over either way, so it is released here too.
		if _, rerr := d.q.ExecContext(ctx, "RELEASE SAVEPOINT "+savepointName); rerr != nil {
			return errors.Join(err, fmt.Errorf("postgres: release savepoint: %w", rerr))
		}
		return err
	}
	if _, err := d.q.ExecContext(ctx, "RELEASE SAVEPOINT "+savepointName); err != nil {
		return fmt.Errorf("postgres: release savepoint: %w", err)
	}
	return nil
}

func (d *DB) Ping(ctx context.Context) error {
	var one int
	return d.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

func (d *DB) Close() error { return d.db.Close() }

// isUnique detects unique-constraint violations, SQLSTATE 23505.
func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// isForeignKey detects foreign-key violations, SQLSTATE 23503: a row that names one that is gone.
func isForeignKey(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

// isVersionConflict is a violation of deploys_drop_version specifically. isUnique cannot tell the
// constraints apart, and the two mean opposite things: one is a user-facing state, the other is a
// broken invariant that has to reach a log.
func isVersionConflict(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "deploys_drop_version"
}

func notFoundIfNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

// affected reports whether a conditional write fired. A zero count is the condition not holding,
// which is a fact the caller acts on rather than an error, so it is kept apart from
// affectedOrNotFound below.
func affected(res sql.Result) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func affectedOrNotFound(res sql.Result) error {
	ok, err := affected(res)
	if err != nil {
		return err
	}
	if !ok {
		return store.ErrNotFound
	}
	return nil
}

// ms truncates to millisecond precision. It is the precision the store has always kept, and the
// keyset cursor built from updated_at compares exactly because of it.
func ms(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ms(*t)
}

func timePtr(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time.UTC()
	return &t
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullStrPtr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
