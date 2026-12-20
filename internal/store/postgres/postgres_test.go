package postgres

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// newSchema returns a store on a schema of its own with nothing applied to it, so every subtest
// starts empty and the suite can run in parallel with itself. The schema is dropped when the test
// ends. Migrating is the caller's, because one test drives Migrate itself.
func newSchema(t *testing.T) *DB {
	db, err := Open(schemaURL(t))
	require.NoError(t, err)
	return db
}

// schemaURL is the address of an empty schema of the test's own, dropped when the test ends.
func schemaURL(t *testing.T) string {
	base := os.Getenv("DROPSHELF_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("DROPSHELF_TEST_POSTGRES_URL is not set")
	}
	schema := "test_" + strings.ToLower(ulid.Make().String())
	admin, err := sql.Open("pgx", base)
	require.NoError(t, err)
	_, err = admin.ExecContext(context.Background(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close()
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%ssearch_path=%s", base, sep, schema)
}

// open returns a migrated store in a schema of its own.
func open(t *testing.T) store.Store {
	db := newSchema(t)
	require.NoError(t, db.Migrate(context.Background()))
	return db
}

// migrationCount is how many migration files this driver embeds. Assertions count against it rather
// than a literal, so they stay "each migration is recorded exactly once" as migrations are added.
func migrationCount(t *testing.T) int {
	t.Helper()
	entries, err := migrationFS.ReadDir("migrations")
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	return len(entries)
}

func TestConformance(t *testing.T) { runConformance(t, open) }

// A replica keeps the connections of a burst for the next one, the whole pool if the burst used
// it, and hands them back to Postgres once nobody has used them for the idle time.
func TestThePoolKeepsABurstsConnectionsUntilTheyGoUnused(t *testing.T) {
	db, err := openPool(schemaURL(t), 300*time.Millisecond)
	require.NoError(t, err)
	defer db.Close()
	stats := db.DB().Stats
	require.Equal(t, 16, stats().MaxOpenConnections)

	const burst = 16
	func() {
		for range burst {
			conn, err := db.DB().Conn(t.Context())
			require.NoError(t, err)
			defer conn.Close()
		}
	}()
	require.Equal(t, burst, stats().Idle, "the burst's connections wait for the next one")

	// database/sql looks for unused connections once a second at the most.
	require.Eventually(t, func() bool { return stats().OpenConnections == 0 }, 10*time.Second, 100*time.Millisecond,
		"connections nobody used for the idle time are handed back")
	require.EqualValues(t, burst, stats().MaxIdleTimeClosed)
}

func TestMigrateIsIdempotentAndSerialised(t *testing.T) {
	s := open(t)
	defer s.Close()
	ctx := context.Background()
	// Two concurrent migrators against one schema: the advisory lock serialises them and the second
	// finds every version already applied. This starts from a migrated schema, so what it pins is
	// idempotence; TestConcurrentMigratorsRaceFromAnEmptySchema below is the concurrency case.
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- s.Migrate(ctx) }()
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	var n int
	require.NoError(t, s.(*DB).db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n))
	require.Equal(t, migrationCount(t), n)
}

// SchemaVersion is what the operator toolbox reads before it runs a verb, so it has to answer for a
// schema with nothing in it without creating the migrations table, and see a database that is one
// migration behind the binary.
func TestSchemaVersionReadsWithoutWriting(t *testing.T) {
	ctx := context.Background()
	db := newSchema(t)
	defer db.Close()

	applied, known, err := db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Zero(t, applied, "nothing is applied to a schema that was never migrated")
	require.Equal(t, migrationCount(t), known, "the migrations are numbered from 1 without gaps")
	var exists bool
	require.NoError(t, db.db.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists))
	require.False(t, exists, "reading the version does not create the migrations table")

	require.NoError(t, db.Migrate(ctx))
	applied, _, err = db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, known, applied)

	_, err = db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = $1`, known)
	require.NoError(t, err)
	applied, _, err = db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, known-1, applied, "a database behind the binary reports the last migration it has")
}

// TestConcurrentMigratorsRaceFromAnEmptySchema is the race pg_advisory_xact_lock exists for: several
// replicas rolling out at once, all reaching an unmigrated database together. The idempotence test
// above cannot see it, because open has already migrated before its migrators start, so every one of
// them finds nothing to do and never runs a migration at all. This one has them all contend to be
// the first, which is the only path that can apply a file twice or two files at once.
//
// It is worth its own test because the lock was rewritten during Plan 2: a session lock plus a
// best-effort unlock became one pg_advisory_xact_lock inside the transaction that applies the
// migrations, and only a hand-run probe ever exercised the concurrent path.
func TestConcurrentMigratorsRaceFromAnEmptySchema(t *testing.T) {
	db := newSchema(t)
	defer db.Close()
	// A deadline on the migrators, so a lock that blocks rather than queues fails this test instead
	// of hanging the package until the go test timeout kills it.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Below the pool's 16 connections, so a migrator queues on the advisory lock and never on the
	// pool: waiting for a connection would serialise them for the wrong reason.
	const migrators = 6
	start := make(chan struct{})
	errs := make(chan error, migrators)
	for range migrators {
		go func() {
			<-start // released together, so they arrive at the lock at once
			errs <- db.Migrate(ctx)
		}()
	}
	close(start)
	for i := range migrators {
		require.NoError(t, <-errs, "migrator %d", i)
	}

	// Every version recorded exactly once. A lock that stopped serialising shows up here as a
	// duplicate-key failure above, or as a second row for one version.
	var rows, versions int
	require.NoError(t, db.db.QueryRowContext(ctx, "SELECT COUNT(*), COUNT(DISTINCT version) FROM schema_migrations").Scan(&rows, &versions))
	require.Equal(t, migrationCount(t), rows, "each migration recorded exactly once")
	require.Equal(t, rows, versions)

	// And the schema the race left behind is the right one: the users table and its case-insensitive
	// unique index both have to be there and working.
	u := &store.User{ID: ulid.Make().String(), Email: "concurrent@example.com", CreatedAt: T, LastLoginAt: T}
	require.NoError(t, db.Users().Create(ctx, u))
	got, err := db.Users().GetByEmail(ctx, "CONCURRENT@Example.com")
	require.NoError(t, err)
	require.Equal(t, u.ID, got.ID)
	dup := &store.User{ID: ulid.Make().String(), Email: "Concurrent@example.com", CreatedAt: T, LastLoginAt: T}
	require.ErrorIs(t, db.Users().Create(ctx, dup), store.ErrConflict, "the lowercased unique index landed")
}

// TestTwoReapersCannotBothClaimOneVersion is the argument ClaimUnpurged's comment makes, run rather
// than asserted, and it pins both halves of that argument.
//
// The first half is that a contending replica skips rather than queues. The first transaction claims
// the only candidate and stays open, holding its row lock; the second runs the same claim while that
// lock is held and has to come back, empty, before the first is released. That is what FOR UPDATE
// SKIP LOCKED buys, and it is what the wrapped locking layer exists for: the direct lock over the
// window subquery is refused by Postgres, and without any lock at all the second caller would wait
// on the row instead, and two multi-row claims taking their rows in different orders could deadlock.
//
// The second half is that the row is never handed out twice. The second caller returns without it
// here because the lock is held; a caller arriving after the first commits is stopped instead by the
// lease it can now see, which is what the lease condition in the outer UPDATE and in the locking
// layer is for. Both routes end the same way and the assertions below cover both: nothing for the
// second caller, and the winner's lease in the row afterwards.
//
// The deadline on the second caller is the one timing assertion here, and it only ever fails a
// statement that queues: a skip returns in microseconds, while a claim that blocks cannot return at
// all until the release below, which is seconds later. There is no interleaving in which a correct
// implementation misses it.
func TestTwoReapersCannotBothClaimOneVersion(t *testing.T) {
	s := open(t)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	now := T.Add(time.Hour)
	u := &store.User{ID: ulid.Make().String(), Email: "race@example.com", CreatedAt: T, LastLoginAt: T}
	require.NoError(t, s.Users().Create(ctx, u))
	drop := &store.Drop{Type: store.TypeSite, ID: ulid.Make().String(), Slug: "race", OwnerID: u.ID, CreatedAt: T, UpdatedAt: T}
	require.NoError(t, s.Drops().Create(ctx, drop))
	ended := now.Add(-time.Hour)
	d := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeploySuperseded, Source: "api",
		CreatedBy: u.ID, CreatedAt: T, FinishedAt: &ended, SupersededAt: &ended}
	require.NoError(t, s.Deploys().Create(ctx, d))

	versions := []store.DeployStatus{store.DeployReady, store.DeploySuperseded}
	claim := func(tx store.Store, lease time.Time) ([]store.Deploy, error) {
		return tx.Deploys().ClaimUnpurged(ctx, versions, now, now, lease, 0, 10)
	}
	// claimer runs one claim in a transaction of its own and reports the rows and the transaction's
	// outcome on one channel, so a claim that fails is a failing test rather than a receive that
	// never completes. hold, when it is not nil, keeps the transaction open until it is closed.
	type result struct {
		got []store.Deploy
		err error
	}
	claimer := func(lease time.Time, hold <-chan struct{}) (<-chan result, <-chan error) {
		claimed, done := make(chan result, 1), make(chan error, 1)
		go func() {
			done <- s.Tx(ctx, func(tx store.Store) error {
				got, err := claim(tx, lease)
				claimed <- result{got, err}
				if err != nil {
					return err
				}
				if hold != nil {
					<-hold
				}
				return nil
			})
		}()
		return claimed, done
	}

	release := make(chan struct{})
	firstClaimed, firstDone := claimer(now.Add(10*time.Minute), release)
	first := <-firstClaimed
	require.NoError(t, first.err)
	require.Len(t, first.got, 1, "the first caller leases the only candidate")
	require.Equal(t, d.ID, first.got[0].ID)

	// The second caller runs while the first still holds the row, and has to finish anyway.
	secondClaimed, secondDone := claimer(now.Add(20*time.Minute), nil)
	var second result
	select {
	case second = <-secondClaimed:
	case <-time.After(20 * time.Second):
		close(release)
		<-firstDone
		t.Fatal("the second claim queued behind the first caller's row lock instead of skipping it")
	}
	require.NoError(t, second.err)
	require.Empty(t, second.got, "a row one caller has leased is not leased to a second")

	close(release)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)

	held, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.True(t, held.LeaseUntil.Equal(now.Add(10*time.Minute)), "and the lease stored is the winner's")

	// And a caller arriving after the winner committed, which meets no lock at all, is stopped by the
	// lease it can now see rather than by the lock it cannot.
	late, err := s.Deploys().ClaimUnpurged(ctx, versions, now, now, now.Add(30*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Empty(t, late, "a committed lease is as good as a held lock")
}

// The cursor is client-supplied, so both halves are checked: a decodable but nonsense cursor must
// still be ErrInvalidCursor, which the API layer turns into 400 rather than a 500.
func TestDecodeCursorChecksBothHalves(t *testing.T) {
	const id = "01J9ZQ0000000000000000000A" // 26 characters, like a ULID
	good := encodeCursor(T, id)
	gotAt, gotID, ok, err := decodeCursor(good)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, gotAt.Equal(ms(T)))
	require.Equal(t, id, gotID)

	_, _, ok, err = decodeCursor("")
	require.NoError(t, err, "an empty cursor starts at the newest row")
	require.False(t, ok)

	stamp := T.UTC().Format(cursorLayout)
	for name, bad := range map[string]string{
		"not base64":    "not-base64!!",
		"no separator":  base64.RawURLEncoding.EncodeToString([]byte(stamp + id)),
		"unparsed time": base64.RawURLEncoding.EncodeToString([]byte("2026-13-45T99:99:99.000Z|" + id)),
		"short id":      encodeCursor(T, "tooshort"),
		"long id":       encodeCursor(T, id+"X"),
	} {
		_, _, _, err := decodeCursor(bad)
		require.ErrorIs(t, err, store.ErrInvalidCursor, name)
	}
}

// A panicking callback must roll back on the way out, so its connection goes back to the pool. An
// unrolled-back transaction holds a connection, and once sixteen have leaked the pool is exhausted.
// Twenty panics is more than the pool holds.
func TestTxPanicRollsBackAndKeepsTheStoreUsable(t *testing.T) {
	s := open(t)
	defer s.Close()
	// Bounded so a leak fails the test instead of blocking on a checked-out connection forever.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	for range 20 {
		func() {
			defer func() {
				require.Equal(t, "boom", recover(), "the panic reaches the caller unchanged")
			}()
			_ = s.Tx(ctx, func(store.Store) error { panic("boom") })
		}()
	}

	require.NoError(t, s.Ping(ctx), "the store still works after the panics")
	u := &store.User{ID: ulid.Make().String(), Email: "panic@example.com", CreatedAt: T, LastLoginAt: T}
	require.NoError(t, s.Users().Create(ctx, u), "and still accepts writes")
}

// Foreign keys mean the purge path has to delete a drop's deploys before the drop itself.
// DeleteByDrop is what makes that ordering possible, and it is not an error when nothing is left.
func TestHardDeleteNeedsTheDeploysGoneFirst(t *testing.T) {
	s := open(t)
	defer s.Close()
	ctx := context.Background()
	u, drop := seedUserAndDrop(t, s)
	d := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeployLive, Source: "api", CreatedBy: u.ID, CreatedAt: T}
	require.NoError(t, s.Deploys().Create(ctx, d))

	require.Error(t, s.Drops().HardDelete(ctx, drop.ID), "the deploy rows still reference the drop")

	require.NoError(t, s.Deploys().DeleteByDrop(ctx, drop.ID))
	require.NoError(t, s.Drops().HardDelete(ctx, drop.ID))
	require.NoError(t, s.Deploys().DeleteByDrop(ctx, drop.ID), "deleting nothing is not an error")
}
