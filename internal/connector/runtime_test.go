package connector

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// The registry is global, so one fake driver serves every runtime test; each test sets its run.
var fake = func() *fakeDriver { d := &fakeDriver{}; Register(d); return d }()

func resetFake(t *testing.T, run func(ctx context.Context, q Prepared, args []any, w RowWriter) error) {
	t.Helper()
	fake.mu.Lock()
	fake.opened, fake.run, fake.closeGate = nil, run, nil
	fake.mu.Unlock()
	fake.runs.Store(0)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type statsSink struct {
	mu   sync.Mutex
	rows [][]store.QueryStat
	fail bool
	// during, when set, runs while a write is in flight.
	during func()
}

func (s *statsSink) AddStats(_ context.Context, rows []store.QueryStat) error {
	if s.during != nil {
		s.during()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("store down")
	}
	s.rows = append(s.rows, rows)
	return nil
}
func (s *statsSink) DeleteStatsBefore(context.Context, time.Time) (int, error) { return 0, nil }

func newTestRuntime(t *testing.T, runs int) (*Runtime, *clock, *statsSink) {
	t.Helper()
	c := &clock{t: time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)}
	sink := &statsSink{}
	rt, err := NewRuntime(RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: runs, Secrets: []string{keyA}, Getenv: func(string) string { return "pw" }},
		sink, c.now, nil, nil)
	require.NoError(t, err)
	t.Cleanup(rt.Close)
	return rt, c, sink
}

func fakeSourceRow(id string) *store.ConnectorSource {
	return &store.ConnectorSource{ID: id, Name: id, Kind: "sql", Driver: "fake", SecretRef: "${DROPSHELF_CONNECTOR_FAKE}", Config: json.RawMessage(`{}`),
		CacheDefault: time.Minute, CacheMin: time.Second, Timeout: 200 * time.Millisecond, MaxRows: 100, MaxBytes: 1 << 20, MaxConcurrent: 4,
		UpdatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
}

func request(src *store.ConnectorSource, hash string, args ...any) RunRequest {
	return RunRequest{Source: src, Query: &store.DropQuery{Name: "q", SourceID: src.ID, SQL: "SELECT 1", SQLHash: hash}, DropID: "D1",
		Args: args, CacheFor: time.Minute, Info: RunInfo{DropSlug: "dash", Query: "q"}}
}

func TestTheAnswerIsJSON(t *testing.T) {
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}, {Name: "at", Type: TypeTimestamp}, {Name: "b", Type: TypeBytes}, {Name: "j", Type: TypeJSON}, {Name: "x", Type: TypeString}}); err != nil {
			return err
		}
		return w.Row([]any{int64(7), time.Date(2026, 10, 26, 8, 0, 0, 0, time.UTC), []byte{1, 2}, json.RawMessage(`{"a":1}`), nil})
	})
	rt, c, _ := newTestRuntime(t, 100)
	a, err := rt.Run(context.Background(), request(fakeSourceRow("S"), "h"))
	require.NoError(t, err)
	require.JSONEq(t, `{"columns":[{"name":"n","type":"int"},{"name":"at","type":"timestamp"},{"name":"b","type":"bytes"},{"name":"j","type":"json"},{"name":"x","type":"string"}],
		"rows":[[7,"2026-10-26T08:00:00Z","AQI=",{"a":1},null]]}`, string(a.Body))
	require.True(t, a.FetchedAt.Equal(c.now()))
	require.True(t, a.CachedUntil.Equal(c.now().Add(time.Minute)))
}

func TestAnAnswerOverTheByteCapIsTooLarge(t *testing.T) {
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		if err := w.Columns([]Column{{Name: "s", Type: TypeString}}); err != nil {
			return err
		}
		for i := 0; i < 1000; i++ {
			if err := w.Row([]any{"0123456789"}); err != nil {
				return err
			}
		}
		return nil
	})
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	src.MaxBytes = 500
	_, err := rt.Run(context.Background(), request(src, "h"))
	require.ErrorIs(t, err, ErrTooLarge)
}

func TestTheCacheKey(t *testing.T) {
	resetFake(t, nil)
	rt, _, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	_, err := rt.Run(ctx, request(src, "h", "2026-10-01"))
	require.NoError(t, err)
	_, err = rt.Run(ctx, request(src, "h", "2026-10-01"))
	require.NoError(t, err)
	require.EqualValues(t, 1, fake.runs.Load(), "same source, hash and arguments: a hit")
	_, err = rt.Run(ctx, request(src, "h", "2026-10-02"))
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load(), "other arguments: a miss")
	other := request(src, "h", "2026-10-01")
	other.DropID = "D2"
	_, err = rt.Run(ctx, other)
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load(), "the drop is not in the key")

	viewer := request(src, "hv", "kari@example.com")
	viewer.Query.ViewerParams = []string{"viewer_email"}
	viewer.ViewerID = "U1"
	_, err = rt.Run(ctx, viewer)
	require.NoError(t, err)
	viewer2 := request(src, "hv", "kari@example.com")
	viewer2.Query.ViewerParams = []string{"viewer_email"}
	viewer2.ViewerID = "U2"
	_, err = rt.Run(ctx, viewer2)
	require.NoError(t, err)
	require.EqualValues(t, 4, fake.runs.Load(), "a query that uses viewer parameters is cached per visitor")

	nocache := request(src, "h", "2026-10-01")
	nocache.CacheFor = 0
	_, err = rt.Run(ctx, nocache)
	require.NoError(t, err)
	require.EqualValues(t, 5, fake.runs.Load(), "CacheFor 0 neither reads nor fills the cache")
}

func TestConcurrentMissesRunOnce(t *testing.T) {
	release := make(chan struct{})
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		<-release
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := rt.Run(context.Background(), request(src, "h"))
			errs <- err
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, fake.runs.Load())
}

func TestCacheTimes(t *testing.T) {
	resetFake(t, nil)
	rt, c, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	req := request(src, "h")
	req.CacheFor = 10 * time.Minute
	a, err := rt.Run(context.Background(), req)
	require.NoError(t, err)
	require.True(t, a.CachedUntil.Equal(a.FetchedAt.Add(10*time.Minute)))
	c.add(9 * time.Minute)
	b, err := rt.Run(context.Background(), req)
	require.NoError(t, err)
	require.True(t, b.FetchedAt.Equal(a.FetchedAt), "a hit keeps the time it was fetched")
	c.add(2 * time.Minute)
	_, err = rt.Run(context.Background(), req)
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load(), "expired entries run again")
}

func TestAFillAfterInvalidationIsNotCached(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		if first {
			first = false
			close(started)
			<-release
		}
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	done := make(chan error)
	go func() {
		_, err := rt.Run(context.Background(), request(src, "h"))
		done <- err
	}()
	<-started
	rt.Invalidate(Invalidation{SourceID: "S", SQLHash: "h"})
	close(release)
	require.NoError(t, <-done)
	_, err := rt.Run(context.Background(), request(src, "h"))
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load(), "the answer that was in flight across the purge was not kept")

	_, err = rt.Run(context.Background(), request(src, "h"))
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load())
	rt.Invalidate(Invalidation{SourceID: "S"})
	_, err = rt.Run(context.Background(), request(src, "h"))
	require.NoError(t, err)
	require.EqualValues(t, 3, fake.runs.Load(), "a whole-source purge drops its answers")
	require.Equal(t, 2, fake.openCount(), "and closes its pool")
}

func TestSlotsAndRateLimit(t *testing.T) {
	block := make(chan struct{})
	resetFake(t, func(ctx context.Context, q Prepared, _ []any, w RowWriter) error {
		if q.SQL == "SELECT 'slow'" {
			<-block
		}
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	src.MaxConcurrent = 1
	slow := request(src, "slow")
	slow.Query.SQL = "SELECT 'slow'"
	slowDone := make(chan struct{})
	go func() { _, _ = rt.Run(context.Background(), slow); close(slowDone) }()
	time.Sleep(30 * time.Millisecond)
	start := time.Now()
	_, err := rt.Run(context.Background(), request(src, "other"))
	require.ErrorIs(t, err, ErrBusy)
	require.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond, "it waited about the source's timeout")
	close(block)
	<-slowDone

	resetFake(t, nil)
	rl, c, _ := newTestRuntime(t, 2)
	ctx := context.Background()
	for _, h := range []string{"a", "b"} {
		_, err := rl.Run(ctx, request(src, h))
		require.NoError(t, err)
	}
	_, err = rl.Run(ctx, request(src, "a"))
	require.NoError(t, err, "a hit does not count")
	_, err = rl.Run(ctx, request(src, "c"))
	var limited *RateLimitError
	require.ErrorAs(t, err, &limited)
	require.Positive(t, limited.RetryAfter)
	c.add(time.Minute)
	_, err = rl.Run(ctx, request(src, "c"))
	require.NoError(t, err, "a minute later")
}

func TestPoolReopensWhenTheSourceChanges(t *testing.T) {
	resetFake(t, nil)
	rt, _, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	use := func(s *store.ConnectorSource) error { return rt.With(ctx, s, func(Source) error { return nil }) }
	require.NoError(t, use(src))
	require.NoError(t, use(src))
	require.Equal(t, 1, fake.openCount(), "pooled")
	changed := *src
	changed.UpdatedAt = src.UpdatedAt.Add(time.Hour)
	err := use(&changed)
	require.NoError(t, err)
	require.Equal(t, 2, fake.openCount())
	require.True(t, fake.opened[0].closed.Load(), "the old pool is closed")
	require.Equal(t, "pw", fake.opened[1].secret, "the credential resolves through ResolveSecret")
}

func TestIdlePoolsClose(t *testing.T) {
	block := make(chan struct{})
	resetFake(t, func(_ context.Context, q Prepared, _ []any, w RowWriter) error {
		if q.SQL == "SELECT 'slow'" {
			<-block
		}
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, c, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	idle, busy := fakeSourceRow("IDLE"), fakeSourceRow("BUSY")
	busy.Timeout = 5 * time.Second
	_, err := rt.Run(ctx, request(idle, "h"))
	require.NoError(t, err)
	slow := request(busy, "slow")
	slow.Query.SQL = "SELECT 'slow'"
	done := make(chan struct{})
	go func() { _, _ = rt.Run(ctx, slow); close(done) }()
	time.Sleep(30 * time.Millisecond)
	c.add(11 * time.Minute)
	rt.sweep()
	require.True(t, fake.opened[0].closed.Load(), "unused for ten minutes")
	require.False(t, fake.opened[1].closed.Load(), "a run in flight keeps its pool")
	close(block)
	<-done
	_, err = rt.Run(ctx, request(idle, "h2"))
	require.NoError(t, err)
	require.Equal(t, 3, fake.openCount(), "the next run reopens it")
}

func TestStatsFlush(t *testing.T) {
	resetFake(t, func(_ context.Context, q Prepared, _ []any, w RowWriter) error {
		if q.SQL == "SELECT 'bad'" {
			return &SourceError{Msg: "relation does not exist"}
		}
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, sink := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	_, err := rt.Run(ctx, request(src, "h"))
	require.NoError(t, err)
	_, err = rt.Run(ctx, request(src, "h"))
	require.NoError(t, err)
	bad := request(src, "bad")
	bad.Query.SQL = "SELECT 'bad'"
	_, err = rt.Run(ctx, bad)
	require.Error(t, err)

	sink.fail = true
	rt.flush(ctx)
	require.Empty(t, sink.rows)
	sink.fail = false
	rt.flush(ctx)
	require.Len(t, sink.rows, 1, "one call")
	byHash := map[string]store.QueryStat{}
	for _, r := range sink.rows[0] {
		byHash[r.SQLHash] = r
	}
	require.EqualValues(t, 1, byHash["h"].Runs, "a failed flush kept the counters")
	require.EqualValues(t, 1, byHash["h"].CacheHits)
	require.Equal(t, "D1", byHash["h"].DropID)
	require.EqualValues(t, 1, byHash["bad"].Errors)
	require.Equal(t, "relation does not exist", byHash["bad"].LastError)
	require.NotNil(t, byHash["bad"].LastRunAt)
	rt.flush(ctx)
	require.Len(t, sink.rows, 1, "nothing new, nothing written")
}

// Closing a retired pool waits for its connections; it must never hold the runtime's lock while it
// does, or every run on every source waits too.
func TestRetiringAPoolNeverHoldsTheLock(t *testing.T) {
	resetFake(t, nil)
	rt, _, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	a, b := fakeSourceRow("A"), fakeSourceRow("B")
	_, err := rt.Run(ctx, request(a, "h"))
	require.NoError(t, err)
	gate := make(chan struct{})
	fake.mu.Lock()
	fake.closeGate = gate
	fake.mu.Unlock()
	done := make(chan struct{})
	go func() { rt.Invalidate(Invalidation{SourceID: "A"}); close(done) }()
	time.Sleep(20 * time.Millisecond)
	ran := make(chan error, 1)
	go func() { _, err := rt.Run(ctx, request(b, "h")); ran <- err }()
	select {
	case err := <-ran:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("a run on another source waited for a pool to close")
	}
	close(gate)
	<-done
	fake.mu.Lock()
	fake.closeGate = nil
	fake.mu.Unlock()
}

// With keeps the pool open while fn runs: a retire or a sweep in the middle waits for it.
func TestWithKeepsThePoolOpen(t *testing.T) {
	resetFake(t, nil)
	rt, c, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan error)
	go func() {
		done <- rt.With(ctx, src, func(s Source) error {
			close(inside)
			<-release
			_, err := s.Catalog(ctx)
			return err
		})
	}()
	<-inside
	rt.Invalidate(Invalidation{SourceID: "S"})
	c.add(time.Hour)
	rt.sweep()
	require.False(t, fake.opened[0].closed.Load(), "still in use")
	close(release)
	require.NoError(t, <-done)
	require.True(t, fake.opened[0].closed.Load(), "closed once fn returned")
}

// An answer filled under one cache time is a hit for another only within that other's own window.
func TestAHitHonoursTheRequestersCacheTime(t *testing.T) {
	resetFake(t, nil)
	rt, c, _ := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	long := request(src, "h")
	long.CacheFor = 10 * time.Minute
	_, err := rt.Run(ctx, long)
	require.NoError(t, err)
	c.add(5 * time.Minute)
	short := request(src, "h")
	short.DropID, short.CacheFor = "D2", time.Minute
	a, err := rt.Run(ctx, short)
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load(), "five minutes old is too old for a one-minute cache")
	require.True(t, a.CachedUntil.Equal(a.FetchedAt.Add(time.Minute)))
	b, err := rt.Run(ctx, long)
	require.NoError(t, err)
	require.EqualValues(t, 2, fake.runs.Load())
	require.True(t, b.CachedUntil.Equal(b.FetchedAt.Add(10*time.Minute)), "each caller sees its own window")
}

// A caller that joins a run in flight counts as a hit, and can leave when its request ends.
func TestJoinedCallers(t *testing.T) {
	release := make(chan struct{})
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		<-release
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, sink := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	first := make(chan error)
	go func() { _, err := rt.Run(context.Background(), request(src, "h")); first <- err }()
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan error)
	go func() { _, err := rt.Run(ctx, request(src, "h")); left <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-left:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("a joined caller could not leave")
	}
	joined := make(chan error)
	go func() { _, err := rt.Run(context.Background(), request(src, "h")); joined <- err }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-joined)
	rt.flush(context.Background())
	var runs, hits int64
	for _, r := range sink.rows[0] {
		runs, hits = runs+r.Runs, hits+r.CacheHits
	}
	require.EqualValues(t, 1, runs)
	require.EqualValues(t, 2, hits, "the two that joined, the one that left included")
}

// A page's run that joins one an ask started does not take the ask's failure for its own: an ask is
// held to more than a page is, so the page runs for itself, under its own rules.
func TestAPageThatJoinedAFailedAskRunsForItself(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		if calls.Add(1) == 1 {
			<-release
			return errors.New("refused for an ask")
		}
		if err := w.Columns([]Column{{Name: "n", Type: TypeInt}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	ask := request(src, "h")
	ask.Ask = true
	asked := make(chan error)
	go func() { _, err := rt.Run(context.Background(), ask); asked <- err }()
	time.Sleep(20 * time.Millisecond)
	page := make(chan error)
	go func() { _, err := rt.Run(context.Background(), request(src, "h")); page <- err }()
	another := make(chan error)
	go func() { _, err := rt.Run(context.Background(), ask); another <- err }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	require.Error(t, <-asked)
	require.Error(t, <-another, "an ask that joined an ask shares its answer, a failure too")
	require.NoError(t, <-page, "the page ran for itself")
	require.EqualValues(t, 2, calls.Load())
}

func TestAFailedFlushMergesWithNewCounts(t *testing.T) {
	resetFake(t, nil)
	rt, _, sink := newTestRuntime(t, 100)
	ctx := context.Background()
	src := fakeSourceRow("S")
	_, err := rt.Run(ctx, request(src, "h", 1))
	require.NoError(t, err)
	sink.fail = true
	rt.flush(ctx)
	_, err = rt.Run(ctx, request(src, "h", 2))
	require.NoError(t, err)
	sink.fail = false
	rt.flush(ctx)
	require.Len(t, sink.rows, 1)
	require.EqualValues(t, 2, sink.rows[0][0].Runs, "the failed batch and the new run are one row")
}

type countingMetrics struct {
	mu   sync.Mutex
	runs map[string]int
}

func (m *countingMetrics) ConnectorRun(_, result string, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[result]++
}
func (m *countingMetrics) ConnectorCacheHit(string)      {}
func (m *countingMetrics) ConnectorInFlight(string, int) {}

func TestBusyRunsAreCounted(t *testing.T) {
	block := make(chan struct{})
	resetFake(t, func(_ context.Context, q Prepared, _ []any, w RowWriter) error {
		<-block
		return w.Columns(nil)
	})
	m := &countingMetrics{runs: map[string]int{}}
	rt, err := NewRuntime(RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 100, Secrets: []string{keyA}, Getenv: func(string) string { return "pw" }},
		&statsSink{}, time.Now, nil, m)
	require.NoError(t, err)
	defer rt.Close()
	src := fakeSourceRow("S")
	src.MaxConcurrent = 1
	slowDone := make(chan struct{})
	go func() { _, _ = rt.Run(context.Background(), request(src, "slow")); close(slowDone) }()
	time.Sleep(20 * time.Millisecond)
	_, err = rt.Run(context.Background(), request(src, "other"))
	require.ErrorIs(t, err, ErrBusy)
	close(block)
	<-slowDone
	m.mu.Lock()
	defer m.mu.Unlock()
	require.Equal(t, 1, m.runs["busy"])
}

func TestTheRunBudgetForgetsIdleDrops(t *testing.T) {
	resetFake(t, nil)
	rt, c, _ := newTestRuntime(t, 100)
	_, err := rt.Run(context.Background(), request(fakeSourceRow("S"), "h"))
	require.NoError(t, err)
	c.add(2 * time.Minute)
	rt.sweep()
	rt.mu.Lock()
	_, kept := rt.budget["D1"]
	rt.mu.Unlock()
	require.False(t, kept, "a drop with no runs in the window is forgotten")
}

// Joining a run another visitor started costs the drop nothing: only the run spends its budget, so
// a crowd opening a dashboard at once is not refused (final review, Fable 3).
func TestJoiningARunSpendsNoBudget(t *testing.T) {
	release := make(chan struct{})
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		<-release
		return w.Columns([]Column{{Name: "n", Type: TypeInt}})
	})
	rt, _, _ := newTestRuntime(t, 1)
	src := fakeSourceRow("S")
	first := make(chan error)
	go func() { _, err := rt.Run(context.Background(), request(src, "h")); first <- err }()
	time.Sleep(20 * time.Millisecond)
	joined := make(chan error)
	go func() { _, err := rt.Run(context.Background(), request(src, "h")); joined <- err }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-joined, "the second visitor joined the run the first started")
}

// Two runs that differ only in whose connection they use never share a cached answer.
func TestRunKeyCarriesConnectionOwner(t *testing.T) {
	rt, err := NewRuntime(RuntimeConfig{CacheBytes: 1 << 20, RunsPerMinutePerDrop: 10, Secrets: []string{"0123456789abcdef0123456789abcdef"}},
		nil, time.Now, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	req := RunRequest{Source: &store.ConnectorSource{ID: "s"}, Query: &store.DropQuery{SQLHash: "h"}, Args: []any{"a"}}
	asA, asB := req, req
	asA.As, asB.As = "member-a", "member-b"
	ka, _ := rt.key(asA)
	kb, _ := rt.key(asB)
	kNone, _ := rt.key(req)
	if ka == kb || ka == kNone {
		t.Fatalf("keys collide across connection owners: %q %q %q", ka, kb, kNone)
	}
	again, _ := rt.key(asA)
	if ka != again {
		t.Fatal("the key is not stable")
	}
}

// Clearing one member's answers leaves every other member's cached.
func TestMemberInvalidationClearsOnlyThatMembersAnswers(t *testing.T) {
	resetFake(t, nil)
	rt, _, _ := newTestRuntime(t, 100)
	src := fakeSourceRow("S")
	run := func(as string) {
		req := request(src, "h")
		req.As = as
		_, err := rt.Run(context.Background(), req)
		require.NoError(t, err)
	}
	run("A")
	run("B")
	require.EqualValues(t, 2, fake.runs.Load())
	rt.Invalidate(Invalidation{SourceID: "S", Member: "A"})
	run("A")
	require.EqualValues(t, 3, fake.runs.Load(), "A's answer was cleared")
	run("B")
	require.EqualValues(t, 3, fake.runs.Load(), "B's answer is still cached")
}

// An ask reads the same cache as the page: Ask is no part of the key, so an answer the page
// fetched serves an ask, and nothing is run or checked again for it.
func TestAskIsAnsweredFromThePagesCache(t *testing.T) {
	resetFake(t, nil)
	rt, _, _ := newTestRuntime(t, 0)
	src := fakeSourceRow("S1")
	ctx := context.Background()
	page := request(src, "h1")
	_, err := rt.Run(ctx, page)
	require.NoError(t, err)
	ask := page
	ask.Ask = true
	a, err := rt.Run(ctx, ask)
	require.NoError(t, err)
	require.NotEmpty(t, a.Body)
	require.EqualValues(t, 1, fake.runs.Load())
}

// Asks are counted apart from runs: two asks inside the cache time are two asks, one run and one
// hit, and an ask that found no connection to run on is a stopped one and no run at all.
func TestCountAsk(t *testing.T) {
	resetFake(t, nil)
	rt, _, sink := newTestRuntime(t, 0)
	src := fakeSourceRow("S1")
	ctx := context.Background()
	ask := request(src, "h1")
	ask.Ask = true
	for range 2 {
		_, err := rt.Run(ctx, ask)
		require.NoError(t, err)
		rt.CountAsk(ask, false)
	}
	other := request(src, "h2")
	other.Ask = true
	rt.CountAsk(other, true)
	rt.Flush(ctx)
	require.Len(t, sink.rows, 1)
	got := map[string]store.QueryStat{}
	for _, r := range sink.rows[0] {
		got[r.SQLHash] = r
	}
	require.EqualValues(t, 2, got["h1"].Asks)
	require.EqualValues(t, 0, got["h1"].AsksStopped)
	require.EqualValues(t, 1, got["h1"].Runs)
	require.EqualValues(t, 1, got["h1"].CacheHits)
	require.EqualValues(t, 1, got["h2"].Asks)
	require.EqualValues(t, 1, got["h2"].AsksStopped)
	require.EqualValues(t, 0, got["h2"].Runs)
	require.Nil(t, got["h2"].LastRunAt, "an ask is no run")
}

// Counters a failed write kept are added to what came after, asks among them.
func TestCountAskSurvivesAFailedFlush(t *testing.T) {
	resetFake(t, nil)
	rt, _, sink := newTestRuntime(t, 0)
	ask := request(fakeSourceRow("S1"), "h1")
	ctx := context.Background()
	rt.CountAsk(ask, true)
	// One more ask arrives while the write that fails is in flight.
	sink.fail, sink.during = true, func() { rt.CountAsk(ask, true) }
	rt.Flush(ctx)
	sink.fail, sink.during = false, nil
	rt.Flush(ctx)
	require.Len(t, sink.rows, 1)
	require.Len(t, sink.rows[0], 1)
	require.EqualValues(t, 2, sink.rows[0][0].Asks)
	require.EqualValues(t, 2, sink.rows[0][0].AsksStopped)
}

// An ask and the page asking for the same answer at once share one run.
func TestAskAndPageTogetherRunOnce(t *testing.T) {
	started, release := make(chan struct{}, 2), make(chan struct{})
	resetFake(t, func(_ context.Context, _ Prepared, _ []any, w RowWriter) error {
		started <- struct{}{}
		<-release
		if err := w.Columns([]Column{{Name: "n", Type: "int"}}); err != nil {
			return err
		}
		return w.Row([]any{int64(1)})
	})
	rt, _, _ := newTestRuntime(t, 0)
	page := request(fakeSourceRow("S1"), "h1")
	ask := page
	ask.Ask = true
	var wg sync.WaitGroup
	bodies := make([]string, 2)
	for i, req := range []RunRequest{page, ask} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := rt.Run(context.Background(), req)
			if err == nil {
				bodies[i] = string(a.Body)
			}
		}()
	}
	<-started
	time.Sleep(50 * time.Millisecond) // the second request has joined the first's run, or will find its answer cached
	close(release)
	wg.Wait()
	require.NotEmpty(t, bodies[0])
	require.Equal(t, bodies[0], bodies[1])
	require.EqualValues(t, 1, fake.runs.Load())
}
