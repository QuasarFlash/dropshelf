package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func ptr[T any](v T) *T { return &v }

// seedUserAndDrop creates the two rows a deploy references, through the store, so the fixture goes
// through the same writes production does rather than through SQL of its own.
func seedUserAndDrop(t *testing.T, s store.Store) (*store.User, *store.Drop) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	u := &store.User{ID: "U-1", Email: "two-indexes@example.com", CreatedAt: now, LastLoginAt: now}
	require.NoError(t, s.Users().Create(ctx, u))
	drop := &store.Drop{Type: store.TypeSite, ID: "S-1", Slug: "two-indexes", OwnerID: u.ID, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, s.Drops().Create(ctx, drop))
	return u, drop
}

// The two indexes must not collapse into one error. Both halves use errors the database really
// produced, because the whole risk is that a driver's own message or SQLSTATE does not look the way
// the classifier assumes.
func TestCreateTellsTheTwoUniqueIndexesApart(t *testing.T) {
	ctx := context.Background()
	// open(t) is declared in this package and returns store.Store; the concrete type is *DB, whose
	// unexported db field is reachable from inside the package.
	st := open(t)
	// open(t) in this package does not register cleanup, unlike the conformance suite's openStore, so the pool
	// would stay open for the rest of the package's tests.
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	d := st.(*DB)
	u, drop := seedUserAndDrop(t, st)

	first := &store.Deploy{ID: "D-1", DropID: drop.ID, Status: store.DeployPending, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC(), LeaseUntil: ptr(time.Now().UTC().Add(time.Minute))}
	require.NoError(t, st.Deploys().Create(ctx, first))
	require.Equal(t, 1, first.Version)

	// A visible pending row stops another upload, but leaves room for a plan.
	second := *first
	second.ID = "D-2"
	require.ErrorIs(t, st.Deploys().Create(ctx, &second), store.ErrConflict)
	second.Status, second.LeaseUntil = store.DeployPlanned, nil
	require.NoError(t, st.Deploys().Create(ctx, &second))

	// Bypass Create's check to exercise the index that catches concurrent inserts.
	_, pending := d.db.ExecContext(ctx, `INSERT INTO deploys (id, drop_id, status, source, created_by, created_at, lease_until, version)
		VALUES ('D-race', $1, 'pending', 'api', $2, $3, $4, 2)`, drop.ID, u.ID, first.CreatedAt, first.LeaseUntil)
	require.ErrorIs(t, createDeployErr(pending, drop.ID), store.ErrConflict)

	// A real version collision, captured raw from the database and put through the same translation
	// Create uses. Raw SQL because Create assigns the number itself, so only a direct insert can
	// name one that is already taken.
	_, raw := d.db.ExecContext(ctx, `INSERT INTO deploys (id, drop_id, status, file_count, total_bytes,
		source, created_by, error, created_at, finished_at, superseded_at, purged_at, lease_until, version)
		VALUES ('D-3', $1, 'failed', 0, 0, 'api', $2, NULL, $3, NULL, NULL, NULL, NULL, 1)`,
		drop.ID, u.ID, ms(time.Now().UTC()))
	require.Error(t, raw)

	got := createDeployErr(raw, drop.ID)
	require.ErrorContains(t, got, "deploy version conflict", "the raw insert has to be the version index firing, or this test proves nothing")
	require.Error(t, got)
	require.NotErrorIs(t, got, store.ErrConflict,
		"a broken version invariant must not be reported as a deploy already in progress")
	require.ErrorIs(t, got, raw, "and the database's own error is kept for the log")

	// The same real error through the retry, which is the other half of what Create does with it.
	// An attempt that loses once and then succeeds is a lost race, and the caller never sees it.
	attempts := 0
	require.NoError(t, retryOnVersionConflict(ctx, d.db, func() error {
		attempts++
		if attempts == 1 {
			return raw
		}
		return nil
	}))
	require.Equal(t, 2, attempts, "the statement is re-run once, under a snapshot that sees the winner")

	// Twice is where it stops. A second conflict does not prove the invariant is broken, since the
	// retry can lose its own race, but it is where guessing stops paying: the error goes to an
	// operator rather than into a loop against a number that may never come free.
	attempts = 0
	require.ErrorIs(t, retryOnVersionConflict(ctx, d.db, func() error { attempts++; return raw }), raw)
	require.Equal(t, 2, attempts)
}

// TestRetryKeepsTheOriginalConflictInsideATransaction pins the error the retry surfaces when it runs
// on a transaction rather than on the pool. On this driver a failed statement aborts the
// transaction, so an unguarded second attempt comes back with 25P02, "current transaction is
// aborted", and that placeholder is what would reach createDeployErr and the log instead of the
// 23505 and the constraint name that say what fired.
//
// Both attempts are made to collide, on purpose and deterministically: the version under test is not
// whether a race is retried, which TestCreateRetriesTheVersionItLost already runs, but which error a
// failing retry produces. The insert names version 1, which the deploy above already holds, so it
// can only ever fail on deploys_drop_version.
func TestRetryKeepsTheOriginalConflictInsideATransaction(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	d := st.(*DB)
	u, drop := seedUserAndDrop(t, st)

	// Failed rather than pending, so deploys_one_pending is free and the version index is the only
	// one the attempts below can trip.
	first := &store.Deploy{ID: "D-1", DropID: drop.ID, Status: store.DeployFailed, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.Deploys().Create(ctx, first))
	require.Equal(t, 1, first.Version)

	tx, err := d.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	attempts := 0
	takeVersionOne := func() error {
		attempts++
		_, err := tx.ExecContext(ctx, `INSERT INTO deploys (id, drop_id, status, file_count, total_bytes,
			source, created_by, error, created_at, finished_at, superseded_at, purged_at, lease_until, version)
			VALUES ($1, $2, 'failed', 0, 0, 'api', $3, NULL, $4, NULL, NULL, NULL, NULL, 1)`,
			fmt.Sprintf("D-retry-%d", attempts), drop.ID, u.ID, ms(time.Now().UTC()))
		return err
	}

	err = retryOnVersionConflict(ctx, tx, takeVersionOne)
	require.Equal(t, 2, attempts, "the statement is re-run once inside a transaction as well")

	var pg *pgconn.PgError
	require.ErrorAs(t, err, &pg)
	require.Equal(t, "23505", pg.Code,
		"the retry has to report the violation it hit, not 25P02 from a transaction the first attempt aborted")
	require.Equal(t, "deploys_drop_version", pg.ConstraintName)
	require.True(t, isVersionConflict(err), "which is what keeps the translation working at all")
	require.ErrorContains(t, createDeployErr(err, drop.ID), "deploy version conflict")

	// The rollback to the savepoint is also what leaves the transaction able to do anything after the
	// second failure. An aborted one refuses this read.
	var n int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM deploys WHERE drop_id = $1`, drop.ID).Scan(&n))
	require.Equal(t, 1, n, "and neither failed attempt left a row behind")
}

// TestCreateRetriesTheVersionItLost is the race the retry exists for, run rather than argued. Two
// inserts read the same MAX because the first is still uncommitted when the second takes its
// snapshot, and the second has to come back with the next free number instead of an error.
//
// The interleaving is forced rather than raced for: the winner holds its row in an open transaction,
// so the loser's insert waits on that index entry and cannot get past it until the commit below.
// Waiting for the block to exist, rather than sleeping, is what makes this deterministic; a loser
// that never blocks fails the wait instead of passing by accident.
//
// The first deploy is failed rather than pending so that deploys_one_pending is free throughout.
// Otherwise the loser would be refused by that index first and the version race would never be
// reached, which is the very argument this retry was added to stop depending on.
func TestCreateRetriesTheVersionItLost(t *testing.T) {
	st := open(t)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	d := st.(*DB)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	u, drop := seedUserAndDrop(t, st)

	first := &store.Deploy{ID: "D-1", DropID: drop.ID, Status: store.DeployFailed, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.Deploys().Create(ctx, first))
	require.Equal(t, 1, first.Version)

	// The winner: v2 taken on a connection of its own and held uncommitted.
	tx, err := d.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }() // a no-op once the commit below has run
	var winner int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&winner))
	_, err = tx.ExecContext(ctx, `INSERT INTO deploys (id, drop_id, status, file_count, total_bytes,
		source, created_by, error, created_at, finished_at, superseded_at, purged_at, lease_until, version)
		VALUES ('D-2', $1, 'failed', 0, 0, 'api', $2, NULL, $3, NULL, NULL, NULL, NULL, 2)`,
		drop.ID, u.ID, ms(time.Now().UTC()))
	require.NoError(t, err)

	// The loser reads MAX = 1, picks 2, and stops on the winner's index entry.
	loser := &store.Deploy{ID: "D-3", DropID: drop.ID, Status: store.DeployPending, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC(), LeaseUntil: ptr(time.Now().UTC().Add(time.Minute))}
	done := make(chan error, 1)
	go func() { done <- st.Deploys().Create(ctx, loser) }()

	requireBlockedOn(t, ctx, d.db, winner)

	require.NoError(t, tx.Commit())
	require.NoError(t, <-done, "a lost version race is retried, not handed to the author as a 500")
	require.Equal(t, 3, loser.Version, "and the retry takes the number after the one it lost")

	stored, err := st.Deploys().Get(ctx, loser.ID)
	require.NoError(t, err)
	require.Equal(t, 3, stored.Version, "the row carries the number the struct was given")
}

// requireBlockedOn waits until some session is blocked by pid, on the caller's own goroutine so that
// a failure to ask the question is a failure rather than a condition that is quietly never met.
func requireBlockedOn(t *testing.T, ctx context.Context, db *sql.DB, pid int) {
	t.Helper()
	var waiting int
	for deadline := time.Now().Add(30 * time.Second); waiting == 0 && time.Now().Before(deadline); {
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting))
		if waiting == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	require.NotZero(t, waiting, "the second insert has to be waiting on the first's index entry")
}

// TestCreateRetriesTheVersionItLostInsideATransaction is TestCreateRetriesTheVersionItLost's
// interleaving with the loser's Create inside a transaction, which is how the first-deploy path
// calls it (internal/deploy/service.go, inside Store.Tx).
//
// Without a rollback boundary the retry is worse than useless there. The first attempt's unique
// violation aborts the transaction, so the second fails with 25P02 before it reaches the index, the
// number is never taken, and the author is handed a 500 whose text is "current transaction is
// aborted" rather than anything about versions.
func TestCreateRetriesTheVersionItLostInsideATransaction(t *testing.T) {
	st := open(t)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	d := st.(*DB)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	u, drop := seedUserAndDrop(t, st)

	// Failed rather than pending, so deploys_one_pending stays free and the loser below reaches the
	// version race instead of being refused before it.
	first := &store.Deploy{ID: "D-1", DropID: drop.ID, Status: store.DeployFailed, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.Deploys().Create(ctx, first))
	require.Equal(t, 1, first.Version)

	// The winner: v2 taken on a connection of its own and held uncommitted.
	tx, err := d.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }() // a no-op once the commit below has run
	var winner int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&winner))
	_, err = tx.ExecContext(ctx, `INSERT INTO deploys (id, drop_id, status, file_count, total_bytes,
		source, created_by, error, created_at, finished_at, superseded_at, purged_at, lease_until, version)
		VALUES ('D-2', $1, 'failed', 0, 0, 'api', $2, NULL, $3, NULL, NULL, NULL, NULL, 2)`,
		drop.ID, u.ID, ms(time.Now().UTC()))
	require.NoError(t, err)

	// The loser reads MAX = 1, picks 2, and stops on the winner's index entry, all inside its own
	// transaction.
	loser := &store.Deploy{ID: "D-3", DropID: drop.ID, Status: store.DeployPending, Source: "api",
		CreatedBy: u.ID, CreatedAt: time.Now().UTC(), LeaseUntil: ptr(time.Now().UTC().Add(time.Minute))}
	done := make(chan error, 1)
	go func() {
		done <- st.Tx(ctx, func(tx store.Store) error { return tx.Deploys().Create(ctx, loser) })
	}()

	requireBlockedOn(t, ctx, d.db, winner)

	require.NoError(t, tx.Commit())
	require.NoError(t, <-done, "a lost version race is retried inside a transaction too, not turned into a 500")
	require.Equal(t, 3, loser.Version, "and the retry takes the number after the one it lost")

	stored, err := st.Deploys().Get(ctx, loser.ID)
	require.NoError(t, err, "the transaction committed, so the row is there to read")
	require.Equal(t, 3, stored.Version, "the row carries the number the struct was given")
}

func TestDeployPlansFollowStatus(t *testing.T) {
	ctx := context.Background()
	st := openStore(t, open)
	db := st.(*DB)
	u, drop := seedUserAndDrop(t, st)
	now := time.Now().UTC()
	plan := []byte(`{"files":{},"expiresAt":"2000-01-01T00:00:00Z"}`)
	renewed := []byte(`{"files":{"index.html":{}},"expiresAt":"2099-01-01T00:00:00Z"}`)
	check := func(d *store.Deploy, want []byte) {
		t.Helper()
		got, err := st.Deploys().Get(ctx, d.ID)
		require.NoError(t, err)
		status, err := st.Deploys().StatusOf(ctx, d.ID)
		require.NoError(t, err)
		require.Equal(t, d.Status, status)
		var isNull bool
		require.NoError(t, db.q.QueryRowContext(ctx, `SELECT plan IS NULL FROM deploys WHERE id = $1`, d.ID).Scan(&isNull))
		require.Equal(t, want == nil, isNull)
		if want == nil {
			require.Nil(t, got.Plan)
		} else {
			require.JSONEq(t, string(want), string(got.Plan))
		}
	}
	_, err := st.Deploys().StatusOf(ctx, "missing")
	require.ErrorIs(t, err, store.ErrNotFound)
	for _, status := range []store.DeployStatus{store.DeployLive, store.DeployReady, store.DeploySuperseded, store.DeployFailed} {
		t.Run(string(status), func(t *testing.T) {
			d := &store.Deploy{ID: "transition-" + string(status), DropID: drop.ID, CreatedBy: u.ID,
				CreatedAt: now, Status: store.DeployPlanned, Plan: plan}
			require.NoError(t, st.Deploys().Create(ctx, d))
			check(d, plan)
			d.Plan = renewed
			require.NoError(t, st.Deploys().Update(ctx, d))
			check(d, renewed)
			fired, err := st.Deploys().Transition(ctx, d, store.DeployPlanned)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, renewed)
			d.Status, d.LeaseUntil = store.DeployPending, ptr(now.Add(time.Minute))
			fired, err = st.Deploys().Transition(ctx, d, store.DeployPlanned)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, renewed)
			d.Plan = plan
			fired, err = st.Deploys().Transition(ctx, d, store.DeployPending)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, plan)
			from := store.DeployPending
			if status == store.DeploySuperseded {
				d.Status, d.LeaseUntil = store.DeployLive, nil
				fired, err = st.Deploys().Transition(ctx, d, from)
				require.NoError(t, err)
				require.True(t, fired)
				check(d, nil)
				from = store.DeployLive
			}
			d.Status, d.LeaseUntil = status, nil
			fired, err = st.Deploys().Transition(ctx, d, from)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, nil)

			// A direct insert or a stale whole-row write must not restore a finished plan.
			d.ID = "insert-" + string(status)
			require.NoError(t, st.Deploys().Create(ctx, d))
			check(d, nil)
			require.NoError(t, st.Deploys().Update(ctx, d))
			check(d, nil)
			fired, err = st.Deploys().TransitionUnleased(ctx, d, status, now)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, nil)
		})
	}
	for _, close := range []string{"expired", "abandoned"} {
		t.Run(close, func(t *testing.T) {
			d := &store.Deploy{ID: close, DropID: drop.ID, CreatedBy: u.ID, CreatedAt: now,
				Status: store.DeployPlanned, Plan: plan}
			require.NoError(t, st.Deploys().Create(ctx, d))
			if close == "expired" {
				claimed, err := st.Deploys().ClaimExpiredPlans(ctx, now, now.Add(time.Minute), 10)
				require.NoError(t, err)
				require.Len(t, claimed, 1)
				d = &claimed[0]
				check(d, plan)
			}
			d.Status, d.LeaseUntil = store.DeployFailed, nil
			fired, err := st.Deploys().Transition(ctx, d, store.DeployPlanned)
			require.NoError(t, err)
			require.True(t, fired)
			check(d, nil)
		})
	}
}

func TestDeployGetManyMatchesPointReads(t *testing.T) {
	st := open(t)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	ctx := context.Background()
	u, drop := seedUserAndDrop(t, st)
	at := time.Now().UTC().Truncate(time.Millisecond)
	base := &store.Deploy{ID: "batch-base", DropID: drop.ID, Status: store.DeploySuperseded,
		CreatedBy: u.ID, Source: "cli", CreatedAt: at, FinishedAt: &at, SupersededAt: &at,
		FileCount: 3, TotalBytes: 123, Note: "A complete version"}
	require.NoError(t, st.Deploys().Create(ctx, base))
	planned := &store.Deploy{ID: "batch-planned", DropID: drop.ID, Status: store.DeployPlanned,
		CreatedBy: u.ID, Source: "api", CreatedAt: at, LeaseUntil: &at, BaseID: &base.ID,
		FileCount: 7, TotalBytes: 456, ReservedBytes: 789, Error: "A stored diagnostic",
		Note: "A planned version", Plan: []byte(`{"files":[]}`), PublishWanted: true}
	require.NoError(t, st.Deploys().Create(ctx, planned))
	planned.HeldBy = &base.ID
	require.NoError(t, st.Deploys().Update(ctx, planned))
	got, err := st.Deploys().GetMany(ctx, []string{planned.ID, "missing", base.ID, planned.ID})
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, id := range []string{planned.ID, base.ID} {
		one, err := st.Deploys().Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, one, got[id], "every stored field is returned by both paths")
	}
	for _, ids := range [][]string{nil, {}, {"missing"}} {
		got, err := st.Deploys().GetMany(ctx, ids)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	}
}
