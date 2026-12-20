package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

type fakeMetrics struct{ overflows, evictions, reconnects int }

func (f *fakeMetrics) Subscribers(int)   {}
func (f *fakeMetrics) Event(string)      {}
func (f *fakeMetrics) ReplayBytes(int64) {}
func (f *fakeMetrics) Eviction()         { f.evictions++ }
func (f *fakeMetrics) Overflow()         { f.overflows++ }
func (f *fakeMetrics) ListenerUp(bool)   {}
func (f *fakeMetrics) Reconnect()        { f.reconnects++ }
func (f *fakeMetrics) Lag(time.Duration) {}

func testBus(t *testing.T, cfg Config, docs map[string]*store.Doc) (*Bus, *fakeMetrics) {
	t.Helper()
	m := &fakeMetrics{}
	read := func(_ context.Context, drop, collection, id string) (*store.Doc, error) {
		return docs[drop+"/"+collection+"/"+id], nil
	}
	b := New(cfg, "postgres://unused", "dropshelf_docs_test", read, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.now = func() time.Time { return time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC) }
	return b, m
}

func payload(seq int64, drop, collection, id, op string) string {
	b, _ := json.Marshal(map[string]any{"seq": seq, "drop": drop, "collection": collection, "id": id, "op": op, "t": time.Now().UnixMilli()})
	return string(b)
}

func doc(drop, collection, id string, rev int64, data string) *store.Doc {
	return &store.Doc{DropID: drop, Collection: collection, ID: id, Rev: rev, Data: json.RawMessage(data)}
}

// repr is a document as the API writes it; written is what a stream writes for a change.
func repr(t *testing.T, d *store.Doc) string {
	t.Helper()
	b, err := json.Marshal(d.Repr())
	require.NoError(t, err)
	return string(b)
}

func written(t *testing.T, ev *Event) string {
	t.Helper()
	b, err := ev.ChangeJSON()
	require.NoError(t, err)
	return string(b)
}

var small = Config{MaxSubscribersPerDrop: 2, MaxSubscribersPerMember: 1, MaxSubscribers: 3, SubscriberQueue: 16, ReplayBufferBytes: 1 << 20, IdleEviction: 5 * time.Minute}

func drain(t *testing.T, s *Subscription, n int) []*Event {
	t.Helper()
	var out []*Event
	for len(out) < n {
		select {
		case ev, ok := <-s.Events:
			require.True(t, ok, "closed early: %s", s.Reason())
			out = append(out, ev)
		case <-time.After(2 * time.Second):
			t.Fatalf("got %d of %d events", len(out), n)
		}
	}
	return out
}

func TestSubscribeAttachesAtTheLastSeqAndDeliversLiveEvents(t *testing.T) {
	docs := map[string]*store.Doc{"S/votes/a": doc("S", "votes", "a", 11, `{"place":"Taco Truck"}`)}
	b, _ := testBus(t, small, docs)
	b.connected(10)
	s, attach, err := b.Subscribe("S", "votes", "U", nil, 0, false)
	require.NoError(t, err)
	defer s.Close()
	require.Equal(t, int64(10), attach.Ready)
	require.False(t, attach.Reset)
	require.Empty(t, attach.Replay)
	b.handle(context.Background(), payload(11, "S", "votes", "a", "create"))
	b.handle(context.Background(), payload(12, "S", "votes", "a", "delete"))
	b.handle(context.Background(), payload(13, "S", "other", "x", "delete"))
	got := drain(t, s, 2)
	require.Equal(t, "change", got[0].Type)
	require.Equal(t, int64(11), got[0].Seq)
	require.Equal(t, "a", got[0].ID)
	require.JSONEq(t, repr(t, docs["S/votes/a"]), written(t, got[0]))
	require.Equal(t, "delete", got[1].Type)
	require.Equal(t, "a", got[1].ID)
	select {
	case ev := <-s.Events:
		t.Fatalf("another collection's event arrived: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestReplayIsPositionalWithinCoverageAndResetsOutsideIt(t *testing.T) {
	docs := map[string]*store.Doc{}
	for i := 11; i <= 15; i++ {
		id := fmt.Sprint("d", i)
		docs["S/votes/"+id] = doc("S", "votes", id, int64(i), `{}`)
	}
	b, _ := testBus(t, small, docs)
	b.connected(10)
	first, _, err := b.Subscribe("S", "votes", "A", nil, 0, false) // creates the drop's buffer at seq 10
	require.NoError(t, err)
	for _, seq := range []int64{11, 12, 14, 13, 15} { // 13 commits late and arrives after 14
		b.handle(context.Background(), payload(seq, "S", "votes", fmt.Sprint("d", seq), "create"))
	}
	first.Close()

	// A tab that saw 12 gets everything after 12's position, the late 13 included.
	s, attach, err := b.Subscribe("S", "votes", "B", nil, 12, true)
	require.NoError(t, err)
	require.False(t, attach.Reset)
	var seqs []int64
	for _, ev := range attach.Replay {
		seqs = append(seqs, ev.Seq)
	}
	require.Equal(t, []int64{14, 13, 15}, seqs)
	require.Equal(t, int64(15), attach.Ready)
	s.Close()

	// since equal to the coverage start replays everything; since before it resets.
	s, attach, err = b.Subscribe("S", "votes", "B", nil, 10, true)
	require.NoError(t, err)
	require.Len(t, attach.Replay, 5)
	s.Close()
	s, attach, err = b.Subscribe("S", "votes", "B", nil, 9, true)
	require.NoError(t, err)
	require.True(t, attach.Reset)
	s.Close()
	// A drop this replica holds no buffer for resumes when nothing of it can have passed unseen: it
	// has had no notification since the listener connected at 10, so a tab that saw 12 missed nothing.
	// One that saw 9 may have missed what committed before the connect, and resets.
	s, attach, err = b.Subscribe("T", "votes", "B", nil, 12, true)
	require.NoError(t, err)
	require.False(t, attach.Reset)
	s.Close()
	s, attach, err = b.Subscribe("U", "votes", "B", nil, 9, true)
	require.NoError(t, err)
	require.True(t, attach.Reset)
	s.Close()
}

// Ready is the last seq of the drop's own (design 8.3), so a stream that saw nothing of its own
// resumes from it rather than from another drop's write, which its buffer cannot place.
func TestReadyIsTheDropsOwnSeqSoAQuietStreamResumes(t *testing.T) {
	b, _ := testBus(t, small, map[string]*store.Doc{})
	b.connected(10)
	s, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	b.handle(context.Background(), payload(11, "T", "votes", "x", "delete"))
	s.Close()
	s, attach, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	require.Equal(t, int64(10), attach.Ready, "another drop's write is not this drop's position")
	s.Close()
	s, attach, err = b.Subscribe("S", "votes", "A", nil, attach.Ready, true)
	require.NoError(t, err)
	require.False(t, attach.Reset, "a quiet stream resumes from its ready")
	s.Close()
}

// Seqs are ordered within a drop, not across drops: V can commit 50 after T commits 51. A tab that
// resumes on a replica which saw V's 50 before it held a buffer for V must re-list, not skip it.
func TestAResumeAcrossACrossDropReorderMissesNothing(t *testing.T) {
	a, _ := testBus(t, small, map[string]*store.Doc{})
	a.connected(10)
	a.handle(context.Background(), payload(51, "T", "votes", "t", "delete"))
	sa, attach, err := a.Subscribe("V", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	sa.Close()

	other, _ := testBus(t, small, map[string]*store.Doc{})
	other.connected(10)
	other.handle(context.Background(), payload(51, "T", "votes", "t", "delete"))
	other.handle(context.Background(), payload(50, "V", "votes", "v", "delete")) // before any buffer for V
	sb, resumed, err := other.Subscribe("V", "votes", "A", nil, attach.Ready, true)
	require.NoError(t, err)
	defer sb.Close()
	require.True(t, resumed.Reset, "V's 50 passed this replica unbuffered, after the tab's position")
}

// The listener's wait before a reconnect: 1s after a connection that worked, doubling while the
// database stays away, never past 30s (design 8.2).
func TestReconnectBackoff(t *testing.T) {
	var got []time.Duration
	wait := time.Duration(0)
	for _, connected := range []bool{false, false, false, false, false, false, false, true, false} {
		wait = nextWait(wait, connected)
		got = append(got, wait)
	}
	require.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, time.Second, 2 * time.Second}, got)
}

func TestAListenerReconnectRestartsCoverageAndResetsEveryStream(t *testing.T) {
	b, m := testBus(t, small, map[string]*store.Doc{"S/votes/a": doc("S", "votes", "a", 11, `{}`)})
	b.connected(10)
	s, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	b.handle(context.Background(), payload(11, "S", "votes", "a", "create"))
	drain(t, s, 1)
	b.disconnected()
	b.connected(20)
	_, ok := <-s.Events
	require.False(t, ok, "the stream is closed")
	require.Equal(t, "reset", s.Reason())
	require.Equal(t, 1, m.reconnects)
	// The buffer was emptied: a resume from before the gap resets.
	s2, attach, err := b.Subscribe("S", "votes", "B", nil, 11, true)
	require.NoError(t, err)
	require.True(t, attach.Reset)
	s2.Close()
}

func TestFilteredSubscribersGetDeletesForNonMatchesAndEveryDelete(t *testing.T) {
	docs := map[string]*store.Doc{"S/votes/a": doc("S", "votes", "a", 11, `{"place":"Taco Truck"}`), "S/votes/b": doc("S", "votes", "b", 12, `{"place":"Salad Bar"}`)}
	b, _ := testBus(t, small, docs)
	b.connected(10)
	conds := []store.DocCond{{Field: "place", Op: "eq", Value: json.RawMessage(`"Taco Truck"`)}}
	s, _, err := b.Subscribe("S", "votes", "A", conds, 0, false)
	require.NoError(t, err)
	defer s.Close()
	b.handle(context.Background(), payload(11, "S", "votes", "a", "create"))
	b.handle(context.Background(), payload(12, "S", "votes", "b", "create"))
	b.handle(context.Background(), payload(13, "S", "votes", "b", "delete"))
	got := drain(t, s, 3)
	require.Equal(t, "change", got[0].Type)
	require.Equal(t, "delete", got[1].Type, "a change that does not match is a delete to a filtered subscriber")
	require.Equal(t, "b", got[1].ID)
	require.Equal(t, "delete", got[2].Type, "deletes are unfiltered")
}

func TestFullQueuesDrainEachSubscribersEventsBeforeReset(t *testing.T) {
	cfg := small
	cfg.SubscriberQueue = 2
	docs := map[string]*store.Doc{"S/votes/a": doc("S", "votes", "a", 11, `{"place":"Taco Truck"}`)}
	b, m := testBus(t, cfg, docs)
	b.connected(10)
	all, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	conds := []store.DocCond{{Field: "place", Op: "eq", Value: json.RawMessage(`"Salad Bar"`)}}
	filtered, _, err := b.Subscribe("S", "votes", "B", conds, 0, false)
	require.NoError(t, err)

	b.handle(t.Context(), payload(11, "S", "votes", "a", "create"))
	b.handle(t.Context(), payload(12, "S", "votes", "b", "delete"))
	require.Zero(t, m.overflows)
	b.handle(t.Context(), payload(13, "S", "votes", "c", "delete"))
	require.Equal(t, 2, m.overflows)

	for _, sub := range []*Subscription{all, filtered} {
		events := drain(t, sub, 2)
		first, last := events[0], events[1]
		require.Equal(t, int64(11), first.Seq)
		require.Equal(t, "a", first.ID)
		if sub == filtered {
			require.Equal(t, "delete", first.Type)
			require.Nil(t, first.Doc)
		} else {
			require.Equal(t, "change", first.Type)
			require.JSONEq(t, repr(t, docs["S/votes/a"]), written(t, first))
		}
		require.Equal(t, int64(12), last.Seq)
		require.Equal(t, "delete", last.Type)
		require.Equal(t, "b", last.ID)
		_, open := <-sub.Events
		require.False(t, open)
		require.Equal(t, "reset", sub.Reason())
	}
}

func TestWipeAndReadFailureResetTheCollectionAndRestartCoverage(t *testing.T) {
	b, _ := testBus(t, small, map[string]*store.Doc{})
	b.connected(10)
	votes, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	other, _, err := b.Subscribe("S", "config", "B", nil, 0, false)
	require.NoError(t, err)
	b.handle(context.Background(), payload(11, "S", "votes", "", "wipe"))
	_, ok := <-votes.Events
	require.False(t, ok)
	require.Equal(t, "reset", votes.Reason())
	select {
	case <-other.Events:
		t.Fatal("another collection's stream was reset by a wipe")
	case <-time.After(50 * time.Millisecond):
	}
	s, attach, err := b.Subscribe("S", "votes", "C", nil, 10, true)
	require.NoError(t, err)
	require.True(t, attach.Reset, "coverage restarted at the wipe")
	s.Close()
	other.Close()

	failing := New(small, "x", "c", func(context.Context, string, string, string) (*store.Doc, error) { return nil, fmt.Errorf("down") }, &fakeMetrics{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	failing.connected(10)
	s, _, err = failing.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	failing.handle(context.Background(), payload(11, "S", "votes", "a", "create"))
	_, ok = <-s.Events
	require.False(t, ok)
	require.Equal(t, "reset", s.Reason())
}

func TestCapsQueuesAndBudget(t *testing.T) {
	cfg := small
	cfg.SubscriberQueue = 16
	cfg.ReplayBufferBytes = 2048
	docs := map[string]*store.Doc{}
	for i := 0; i < 64; i++ {
		id := fmt.Sprint("d", i)
		docs["S/votes/"+id] = doc("S", "votes", id, int64(11+i), `{"pad":"`+string(make([]byte, 200))+`"}`)
	}
	b, m := testBus(t, cfg, docs)
	b.connected(10)
	a, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	_, _, err = b.Subscribe("S", "votes", "A", nil, 0, false)
	require.ErrorIs(t, err, ErrFull, "one per member")
	c, _, err := b.Subscribe("S", "votes", "C", nil, 0, false)
	require.NoError(t, err)
	_, _, err = b.Subscribe("S", "votes", "D", nil, 0, false)
	require.ErrorIs(t, err, ErrFull, "two per drop")
	_, _, err = b.Subscribe("T", "votes", "E", nil, 0, false)
	require.NoError(t, err)
	_, _, err = b.Subscribe("V", "votes", "F", nil, 0, false)
	require.ErrorIs(t, err, ErrFull, "three per replica")

	// A slow consumer: nobody reads a's queue, so after 16 events it is reset and closed; c, read
	// promptly, gets everything. handle enqueues before it returns, so c is read here after each
	// event rather than in a goroutine, whose progress would depend on the scheduler.
	for i := 0; i < 40; i++ {
		b.handle(context.Background(), payload(int64(11+i), "S", "votes", fmt.Sprint("d", i), "create"))
		ev, ok := <-c.Events
		require.True(t, ok, "c was reset after %d events", i)
		require.Equal(t, int64(11+i), ev.Seq)
	}
	_, ok := <-a.Events
	for ok { // drain what fit before the close
		_, ok = <-a.Events
	}
	require.Equal(t, "reset", a.Reason())
	require.Equal(t, 1, m.overflows)
	// The byte budget trimmed the drop's own buffer and moved its coverage start up.
	b.mu.Lock()
	sb := b.drops["S"]
	require.LessOrEqual(t, sb.bytes, int64(2048))
	require.Greater(t, sb.coverageStart, int64(10))
	b.mu.Unlock()
}

func TestReplayEvictionReleasesTheDocument(t *testing.T) {
	entries := []*entry{{Event: Event{Seq: 1}, size: 100}, {Event: Event{Seq: 2}, size: 100}}
	current := &dropBuffer{entries: entries, bytes: 200}
	b := &Bus{cfg: Config{ReplayBufferBytes: 100}, totalBytes: current.bytes}
	b.enforceBudget(current)
	require.Nil(t, entries[0], "the backing array must not keep the evicted entry alive")
	require.Equal(t, []*entry{entries[1]}, current.entries)
}

func TestIdleBuffersAreEvicted(t *testing.T) {
	b, m := testBus(t, small, map[string]*store.Doc{})
	b.connected(10)
	s, _, err := b.Subscribe("S", "votes", "A", nil, 0, false)
	require.NoError(t, err)
	s.Close()
	at := b.now()
	b.now = func() time.Time { return at.Add(6 * time.Minute) }
	b.evictIdle()
	b.mu.Lock()
	_, present := b.drops["S"]
	b.mu.Unlock()
	require.False(t, present)
	require.Equal(t, 1, m.evictions)
}

// docBus is a bus whose reader makes every document anew, filled with fill, so nothing but the
// bus itself keeps a document alive.
func docBus(cfg Config, bytes int, fill string) *Bus {
	read := func(_ context.Context, drop, collection, id string) (*store.Doc, error) {
		return doc(drop, collection, id, 1, `{"text":"`+strings.Repeat(fill, bytes)+`"}`), nil
	}
	return New(cfg, "postgres://unused", "dropshelf_docs_test", read, &fakeMetrics{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func heapInUse() int64 {
	var m runtime.MemStats
	for range 3 { // the encoder's pooled buffers are freed by the second collection
		runtime.GC()
	}
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// A stream nobody reads is bounded by its queue times the largest document, the product the
// configuration is validated against. A stream beside it that is read must not raise that: once
// its change is encoded, the queue holds the encoding in the document's place, and an encoding
// that outgrows its document (every <, > and & is written as six bytes) is not kept at all.
func TestAStalledStreamHoldsNoMoreThanItsQueueOfDocuments(t *testing.T) {
	const queue, docBytes = 256, 64 << 10
	for name, fill := range map[string]string{"plain text": "a", "text that grows when encoded": "<"} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{MaxSubscribersPerDrop: 2, MaxSubscribersPerMember: 1, MaxSubscribers: 2, SubscriberQueue: queue, IdleEviction: time.Minute}
			cfg.ReplayBufferBytes = 1 // the replay buffer keeps nothing: the queue is all that holds a change
			b := docBus(cfg, docBytes, fill)
			b.connected(0)
			stalled, _, err := b.Subscribe("S", "notes", "A", nil, 0, false)
			require.NoError(t, err)
			read, _, err := b.Subscribe("S", "notes", "B", nil, 0, false)
			require.NoError(t, err)

			before := heapInUse()
			for i := range queue {
				b.handle(t.Context(), payload(int64(i+1), "S", "notes", fmt.Sprint("d", i), "create"))
				body, err := (<-read.Events).ChangeJSON()
				require.NoError(t, err)
				require.Greater(t, len(body), docBytes)
			}
			held := heapInUse() - before
			t.Logf("the stalled queue holds %.1f MB", float64(held)/(1<<20))
			require.Less(t, held, int64(queue*(docBytes+1024))*5/4, "the stalled queue holds %d MB", held>>20)

			// The stalled stream is still owed every change, whole.
			for i, ev := range drain(t, stalled, queue) {
				body, err := ev.ChangeJSON()
				require.NoError(t, err)
				var got struct{ ID, Text string }
				require.NoError(t, json.Unmarshal(body, &got))
				require.Equal(t, fmt.Sprint("d", i), got.ID)
				require.Equal(t, strings.Repeat(fill, docBytes), got.Text)
			}
			runtime.KeepAlive(b)
		})
	}
}

// Streams that are owed the same change share one encoding of it, however many ask at once.
func TestStreamsShareOneEncodingOfAChange(t *testing.T) {
	cfg := small
	cfg.MaxSubscribersPerDrop, cfg.MaxSubscribers = 8, 8
	b := docBus(cfg, 2048, "a")
	b.connected(0)
	subs := make([]*Subscription, 8)
	for i := range subs {
		s, _, err := b.Subscribe("S", "notes", fmt.Sprint("member", i), nil, 0, false)
		require.NoError(t, err)
		subs[i] = s
	}
	b.handle(t.Context(), payload(1, "S", "notes", "a", "create"))

	bodies := make([][]byte, len(subs))
	var wg sync.WaitGroup
	for i, s := range subs {
		wg.Go(func() {
			body, err := (<-s.Events).ChangeJSON()
			if err == nil {
				bodies[i] = body
			}
		})
	}
	wg.Wait()
	for _, body := range bodies {
		require.NotEmpty(t, body)
		require.Same(t, &bodies[0][0], &body[0], "every stream writes the same bytes, encoded once")
	}
}

func TestChangeJSONOfAnEventWithoutADocumentIsAnError(t *testing.T) {
	_, err := (&Event{Seq: 3, Type: "delete", ID: "a"}).ChangeJSON()
	require.Error(t, err)
}
