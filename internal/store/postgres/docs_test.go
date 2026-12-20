package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// Every write announces itself on the schema's own channel, on commit and never on rollback.
func TestDocWritesNotifyOnCommitOnTheSchemaChannel(t *testing.T) {
	db := newSchema(t)
	defer db.Close()
	ctx := context.Background()
	require.NoError(t, db.Migrate(ctx))
	require.Regexp(t, `^dropshelf_docs_test_[0-9a-z]+$`, db.NotifyChannel())

	listener, err := pgx.Connect(ctx, db.url)
	require.NoError(t, err)
	defer listener.Close(ctx)
	_, err = listener.Exec(ctx, `LISTEN "`+db.NotifyChannel()+`"`)
	require.NoError(t, err)

	u, drop := seedUserAndDrop(t, db)
	by := store.Actor{UserID: u.ID}
	lim := store.DocLimits{MaxCollectionsPerDrop: 5, MaxDocsPerDrop: 5, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
	d, err := db.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "c", ID: "d", Data: json.RawMessage(`{"a":1}`), CreatedBy: u.ID, UpdatedBy: u.ID, CreatedAt: T, UpdatedAt: T}, by, lim)
	require.NoError(t, err)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := listener.WaitForNotification(wctx)
	require.NoError(t, err)
	var payload struct {
		Seq        int64  `json:"seq"`
		Drop       string `json:"drop"`
		Collection string `json:"collection"`
		ID         string `json:"id"`
		Op         string `json:"op"`
		T          int64  `json:"t"`
	}
	require.NoError(t, json.Unmarshal([]byte(n.Payload), &payload))
	require.Equal(t, d.Rev, payload.Seq)
	require.Equal(t, drop.ID, payload.Drop)
	require.Equal(t, "c", payload.Collection)
	require.Equal(t, "d", payload.ID)
	require.Equal(t, "create", payload.Op)
	require.Positive(t, payload.T)

	// A write inside a transaction that rolls back announces nothing.
	_ = db.Tx(ctx, func(tx store.Store) error {
		_, err := tx.Docs().Patch(ctx, drop.ID, "c", "d", json.RawMessage(`{"a":2}`), by, T, lim)
		require.NoError(t, err)
		return context.Canceled
	})
	short, cancel2 := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel2()
	_, err = listener.WaitForNotification(short)
	require.ErrorIs(t, err, context.DeadlineExceeded, "nothing for the rolled-back write")
}

func TestConcurrentFirstUsageLockReadsCommittedCounters(t *testing.T) {
	db := newSchema(t)
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.Migrate(ctx))
	_, drop := seedUserAndDrop(t, db)

	first, err := db.DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	defer first.Rollback()
	docs, size, err := lockUsage(ctx, first, drop.ID)
	require.NoError(t, err)
	require.Zero(t, docs)
	require.Zero(t, size)
	_, err = first.ExecContext(ctx, `UPDATE db_usage SET docs = 1, bytes = 17 WHERE drop_id = $1`, drop.ID)
	require.NoError(t, err)

	second, err := db.DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	defer second.Rollback()
	var pid int
	require.NoError(t, second.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	type result struct {
		docs, size int64
		err        error
	}
	locked := make(chan result, 1)
	go func() {
		docs, size, err := lockUsage(ctx, second, drop.ID)
		locked <- result{docs, size, err}
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.DB().QueryRowContext(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, first.Commit())
	got := <-locked
	require.NoError(t, got.err)
	require.Equal(t, int64(1), got.docs)
	require.Equal(t, int64(17), got.size)
}

func TestExistingUsageRowRespectsArchiveGeneration(t *testing.T) {
	s := openStore(t, open)
	_, member, drop := docDrop(t, s)
	ctx := t.Context()
	by := store.Actor{UserID: member.ID}
	create := func(ctx context.Context, id string) error {
		_, err := s.Docs().Create(ctx, &store.Doc{
			DropID: drop.ID, Collection: "notes", ID: id, Data: raw(`{}`), CreatedAt: T,
		}, by, docLimits)
		return err
	}
	before := store.WithDropGeneration(ctx, drop.ArchiveGeneration)
	require.NoError(t, create(before, "one"))
	usage, err := s.Docs().Usage(ctx, drop.ID)
	require.NoError(t, err)

	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		return tx.Drops().SetArchive(ctx, drop.ID, &T, nil, nil, usage.Bytes, T)
	}))
	require.ErrorIs(t, create(ctx, "two"), store.ErrNotFound)
	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		return tx.Drops().SetArchive(ctx, drop.ID, nil, nil, nil, 0, T.Add(time.Hour))
	}))
	require.ErrorIs(t, create(before, "two"), store.ErrNotFound)
	after, err := s.Docs().Usage(ctx, drop.ID)
	require.NoError(t, err)
	require.Equal(t, usage, after)
	restored, err := s.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.NoError(t, create(store.WithDropGeneration(ctx, restored.ArchiveGeneration), "two"))
}

func TestCreateChecksQuotasBeforeReservedIDs(t *testing.T) {
	s := openStore(t, open)
	owner, member, drop := docDrop(t, s)
	by := store.Actor{UserID: member.ID}
	lim := docLimits
	lim.MaxCollectionsPerDrop, lim.MaxDocsPerMember = 1, 1
	create := func(collection, id string) error {
		_, err := s.Docs().Create(t.Context(), &store.Doc{
			DropID: drop.ID, Collection: collection, ID: id, Data: raw(`{}`), CreatedAt: T,
		}, by, lim)
		return err
	}
	require.NoError(t, create("one", member.ID), "a member may use their own id")
	before, err := s.Docs().Usage(t.Context(), drop.ID)
	require.NoError(t, err)

	var quota *store.QuotaExceeded
	require.ErrorAs(t, create("two", owner.ID), &quota)
	require.Equal(t, "collections", quota.Quota)
	require.ErrorAs(t, create("one", owner.ID), &quota)
	require.Equal(t, "memberDocs", quota.Quota)
	lim.MaxDocsPerMember = 0
	require.ErrorIs(t, create("one", owner.ID), store.ErrReservedID)
	after, err := s.Docs().Usage(t.Context(), drop.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.NoError(t, create("one", "another"), "an unlimited member may add to the existing collection")
}

func TestDocUpdatesAccountForStoredJSONBytes(t *testing.T) {
	for _, method := range []string{"patch", "put"} {
		t.Run(method, func(t *testing.T) {
			db := newSchema(t)
			defer db.Close()
			ctx := context.Background()
			require.NoError(t, db.Migrate(ctx))
			u, drop := seedUserAndDrop(t, db)
			by := store.Actor{UserID: u.ID}
			lim := store.DocLimits{MaxCollectionsPerDrop: 5, MaxDocsPerDrop: 5, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
			for _, id := range []string{"target", "other"} {
				_, err := db.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "c", ID: id,
					Data: raw(`{"keep":true,"remove":"old"}`), CreatedAt: T}, by, lim)
				require.NoError(t, err)
			}

			assertUsage := func() store.DocUsage {
				t.Helper()
				usage, err := db.Docs().Usage(ctx, drop.ID)
				require.NoError(t, err)
				var count int
				var size int64
				require.NoError(t, db.DB().QueryRowContext(ctx,
					`SELECT COUNT(*), COALESCE(SUM(octet_length(data::text)), 0) FROM docs WHERE drop_id = $1`, drop.ID).Scan(&count, &size))
				require.Equal(t, count, usage.Docs)
				require.Equal(t, size, usage.Bytes)
				return usage
			}
			update := func(data json.RawMessage, limits store.DocLimits) (*store.Doc, error) {
				t.Helper()
				at := T.Add(time.Hour).In(time.FixedZone("offset", 3600))
				if method == "patch" {
					return db.Docs().Patch(ctx, drop.ID, "c", "target", data, by, at, limits)
				}
				out, created, err := db.Docs().Put(ctx, drop.ID, "c", "target", data, by, at, limits)
				require.False(t, created, "put replaces the existing document")
				return out, err
			}
			before, err := db.Docs().Get(ctx, drop.ID, "c", "target")
			require.NoError(t, err)
			beforeUsage := assertUsage()
			assertUnchanged := func() {
				t.Helper()
				got, err := db.Docs().Get(ctx, drop.ID, "c", "target")
				require.NoError(t, err)
				require.Equal(t, before, got, "a rejected update preserves data, revision and metadata")
				require.Equal(t, beforeUsage, assertUsage())
			}

			// PostgreSQL expands exponents, preserves decimal scale and decodes Unicode escapes.
			body := raw(`{"unicode":"\u00e9\u65e5\ud83d\ude80","nested":{"items":[{"n":1e3},[1.2300,-0.0]],"escaped":"line\n\t\"\\"},"remove":null}`)
			expected := body
			if method == "patch" {
				expected = raw(`{"keep":true,"unicode":"\u00e9\u65e5\ud83d\ude80","nested":{"items":[{"n":1e3},[1.2300,-0.0]],"escaped":"line\n\t\"\\"}}`)
			}
			var canonical string
			var newSize, oldSize int64
			require.NoError(t, db.DB().QueryRowContext(ctx, `SELECT $1::jsonb::text, octet_length($1::jsonb::text)`, string(expected)).Scan(&canonical, &newSize))
			require.NoError(t, db.DB().QueryRowContext(ctx, `SELECT octet_length(data::text) FROM docs WHERE drop_id = $1 AND collection = 'c' AND id = 'target'`, drop.ID).Scan(&oldSize))
			require.Greater(t, newSize, oldSize)
			exactBytes := beforeUsage.Bytes + newSize - oldSize

			tight := lim
			tight.MaxDocBytes = newSize - 1
			_, err = update(body, tight)
			require.ErrorIs(t, err, store.ErrDocTooLarge)
			assertUnchanged()

			tight = lim
			tight.MaxBytesPerDrop = exactBytes - 1
			_, err = update(body, tight)
			var quota *store.QuotaExceeded
			require.ErrorAs(t, err, &quota)
			require.Equal(t, "bytes", quota.Quota)
			assertUnchanged()

			tight.MaxBytesPerDrop = exactBytes
			tight.MaxDocBytes = newSize
			out, err := update(body, tight)
			require.NoError(t, err, "the exact document and drop byte limits fit")
			require.Equal(t, canonical, string(out.Data))
			require.Greater(t, out.Rev, before.Rev)
			require.Equal(t, before.CreatedAt, out.CreatedAt)
			require.Equal(t, time.UTC, out.CreatedAt.Location())
			require.Equal(t, time.UTC, out.UpdatedAt.Location())
			require.Equal(t, exactBytes, assertUsage().Bytes)

			shrink := raw(`{"small":"\u00e9"}`)
			if method == "patch" {
				shrink = raw(`{"keep":null,"unicode":null,"nested":null,"small":"\u00e9"}`)
			}
			tight.MaxBytesPerDrop = 1 // Shrinking remains allowed when the drop is over its cap.
			smaller, err := update(shrink, tight)
			require.NoError(t, err)
			require.JSONEq(t, `{"small":"\u00e9"}`, string(smaller.Data))
			require.Greater(t, smaller.Rev, out.Rev)
			require.Less(t, assertUsage().Bytes, exactBytes)
		})
	}
}

// An export holds no connection while its callback runs. The callback is where the API writes a line
// to the client, so a held connection is one a slow download keeps from every other request. With a
// pool of one, a store call from inside the callback can only succeed if the export let go first.
func TestExportHoldsNoConnectionAcrossItsCallback(t *testing.T) {
	db := newSchema(t)
	defer db.Close()
	ctx := context.Background()
	require.NoError(t, db.Migrate(ctx))
	u, drop := seedUserAndDrop(t, db)
	by := store.Actor{UserID: u.ID}
	lim := store.DocLimits{MaxCollectionsPerDrop: 5, MaxDocsPerDrop: 50, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
	const n = 7
	for i := 0; i < n; i++ {
		at := T.Add(time.Duration(i/2) * time.Second) // pairs share a created_at, and a page boundary splits one pair
		_, err := db.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "c", ID: fmt.Sprintf("d%d", i), Data: json.RawMessage(`{"a":1}`),
			CreatedBy: u.ID, UpdatedBy: u.ID, CreatedAt: at, UpdatedAt: at}, by, lim)
		require.NoError(t, err)
	}
	defer func(page int) { exportPage = page }(exportPage)
	exportPage = 3 // several pages, and a last one that is short

	db.DB().SetMaxOpenConns(1)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var got []string
	err := db.Docs().Export(wctx, drop.ID, "c", func(d *store.Doc) error {
		got = append(got, d.ID)
		_, err := db.Docs().Get(wctx, drop.ID, "c", d.ID)
		return err
	})
	require.NoError(t, err, "the callback's own store call found a connection")
	require.Equal(t, []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6"}, got, "every document once, in created order")
}
