package serve

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/bus"
	"github.com/dropshelf/dropshelf/internal/store"
	"github.com/dropshelf/dropshelf/internal/store/postgres"
)

// sse is one server-sent event as a browser's EventSource parses it.
type sse struct{ id, event, data, wire string }

// sseStream is an open stream read on a goroutine. sawReset is written by the reader before events
// closes, so it may be read once events is seen closed.
type sseStream struct {
	events   chan sse
	sawReset bool
}

type noBusMetrics struct{}

func (noBusMetrics) Subscribers(int)   {}
func (noBusMetrics) Event(string)      {}
func (noBusMetrics) ReplayBytes(int64) {}
func (noBusMetrics) Eviction()         {}
func (noBusMetrics) Overflow()         {}
func (noBusMetrics) ListenerUp(bool)   {}
func (noBusMetrics) Reconnect()        {}
func (noBusMetrics) Lag(time.Duration) {}

// startBus runs a bus over the fixture's Postgres until the test ends, and waits for its listener.
func (f *fixture) startBus(t *testing.T) *bus.Bus {
	t.Helper()
	pg := f.st.(*postgres.DB)
	b := bus.New(bus.Config{MaxSubscribersPerDrop: 50, MaxSubscribersPerMember: 20, MaxSubscribers: 100, SubscriberQueue: 64,
		ReplayBufferBytes: 1 << 20, IdleEviction: 5 * time.Minute}, pg.URL(), pg.NotifyChannel(),
		func(ctx context.Context, drop, collection, id string) (*store.Doc, error) {
			d, err := f.st.Docs().Get(ctx, drop, collection, id)
			if errors.Is(err, store.ErrNotFound) {
				return nil, nil
			}
			return d, err
		}, noBusMetrics{}, f.log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	wctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	require.NoError(t, b.WaitConnected(wctx))
	return b
}

// withRealtime gives the fixture's platform a bus, a 100 ms heartbeat and a drain channel.
func (f *fixture) withRealtime(t *testing.T) *fixture {
	t.Helper()
	f.bus = f.startBus(t)
	f.draining = make(chan struct{})
	f.plat.Bus, f.plat.Heartbeat, f.plat.Draining = f.bus, 100*time.Millisecond, f.draining
	return f
}

// secondReplica is another Handler, Platform and bus over the same store, the way a second pod is.
func (f *fixture) secondReplica(t *testing.T) *fixture {
	t.Helper()
	g := *f
	g.srv = nil
	g.plat = NewPlatform(f.plat.Cfg, f.st, f.nowFn, f.log)
	g.rebind(f.blob, 5<<20)
	return g.withRealtime(t)
}

// server is a real HTTP server in front of the fixture's handler, so a stream is flushed and read
// the way a browser reads it. The slug comes from the Host header, as the router's does.
func (f *fixture) server() *httptest.Server {
	if f.srv == nil {
		f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			slug, _, _ := strings.Cut(r.Host, ".")
			f.h.ServeHTTP(w, r.WithContext(WithSlug(r.Context(), slug)))
		}))
		srv := f.srv
		f.t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	}
	return f.srv
}

func (f *fixture) openStream(slug, path string, prep func(*http.Request)) (*sseStream, func()) {
	f.t.Helper()
	srv := f.server()
	ctx, cancel := context.WithCancel(context.Background())
	r, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	require.NoError(f.t, err)
	r.Host = slug + ".drop.example.com"
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	prep(r)
	resp, err := srv.Client().Do(r)
	require.NoError(f.t, err)
	require.Equal(f.t, http.StatusOK, resp.StatusCode)
	require.Equal(f.t, "text/event-stream", resp.Header.Get("Content-Type"))
	s := &sseStream{events: make(chan sse, 64)}
	go func() {
		defer close(s.events)
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		var ev sse
		for sc.Scan() {
			line := sc.Text()
			ev.wire += line + "\n"
			switch {
			case line == "":
				if ev.event == "reset" {
					s.sawReset = true
				}
				if ev.event != "" {
					s.events <- ev
				}
				ev = sse{}
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return s, cancel
}

func (f *fixture) stream(slug, path, user string, hdr map[string]string) (*sseStream, func()) {
	return f.openStream(slug, path, func(r *http.Request) {
		if user != "" {
			r.Header.Set("X-Test-User", user)
		}
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
	})
}

func (f *fixture) streamWithCookie(slug, path string, codec *auth.Codec, claims *auth.SessionClaims) (*sseStream, func()) {
	sealed, err := codec.Seal(auth.CookieVisitor, *claims)
	require.NoError(f.t, err)
	return f.openStream(slug, path, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: codec.Name(auth.CookieVisitor), Value: sealed})
	})
}

// nextAny is the next event, heartbeats included; next skips heartbeats, which a 100 ms tick can
// slip between any two events a test expects.
func (f *fixture) nextAny(s *sseStream, timeout time.Duration) sse {
	f.t.Helper()
	select {
	case ev, ok := <-s.events:
		if !ok {
			f.t.Fatalf("the stream closed")
		}
		return ev
	case <-time.After(timeout):
		f.t.Fatalf("no event within %s", timeout)
	}
	return sse{}
}

func (f *fixture) next(s *sseStream, timeout time.Duration) sse {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ev := f.nextAny(s, time.Until(deadline))
		if ev.event != "heartbeat" {
			return ev
		}
	}
}

// closed drains the stream and says whether it closed within timeout.
func (f *fixture) closed(s *sseStream, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func (f *fixture) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// setVisibilityInStoreOnly changes the row the way another replica would: this replica's slug
// cache keeps the old row.
func (f *fixture) setVisibilityInStoreOnly(t *testing.T, slug, visibility string) {
	t.Helper()
	require.NoError(t, f.st.Drops().SetVisibility(context.Background(), "S-"+slug, visibility, f.now))
}

func (f *fixture) disable(t *testing.T, userID string) {
	t.Helper()
	at := f.now
	require.NoError(t, f.st.Users().SetDisabled(context.Background(), userID, &at))
	f.access.(*StoreAccess).Invalidate(userID)
}

func (f *fixture) enable(t *testing.T, userID string) {
	t.Helper()
	require.NoError(t, f.st.Users().SetDisabled(context.Background(), userID, nil))
	f.access.(*StoreAccess).Invalidate(userID)
}

func TestStreamStartsWithReadyAndDeliversWrites(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	ready := f.next(s, 2*time.Second)
	require.Equal(t, "ready", ready.event)
	require.NotEmpty(t, ready.id, "ready carries the last seq")
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{"place":"Taco Truck"}`, nil).Code)
	ev := f.next(s, 2*time.Second)
	require.Equal(t, "change", ev.event)
	require.Contains(t, ev.data, `"id":"a"`)
	require.Contains(t, ev.data, `"rev":`)
	require.Equal(t, http.StatusNoContent, f.platform("DELETE", "lunch", "/_dropshelf/db/votes/a", "ALICE", "", nil).Code)
	ev = f.next(s, 2*time.Second)
	require.Equal(t, "delete", ev.event)
	require.JSONEq(t, `{"id":"a"}`, ev.data)
	hb := f.nextAny(s, 2*time.Second)
	require.Equal(t, "heartbeat", hb.event)
	require.Empty(t, hb.id)
	require.Equal(t, "event: heartbeat\ndata: {}\n\n", hb.wire)
}

func TestLiveAndReplayedChangeBytesRespectEachFilter(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	const path = "/_dropshelf/db/votes/_events"
	all, stop := f.stream("lunch", path, "ALICE", nil)
	defer stop()
	filtered, stopFiltered := f.stream("lunch", path+"?where=place:eq:Oslo", "BOB", nil)
	defer stopFiltered()
	ready := f.next(all, 2*time.Second)
	require.Equal(t, "id: "+ready.id+"\nevent: ready\ndata: {}\n\n", ready.wire)
	require.Equal(t, ready.wire, f.next(filtered, 2*time.Second).wire)

	var frames, filteredFrames []string
	for _, place := range []string{"Oslo", "Bergen"} {
		method, url, status := "POST", "/_dropshelf/db/votes?id=a", http.StatusCreated
		if place == "Bergen" {
			method, url, status = "PATCH", "/_dropshelf/db/votes/a", http.StatusOK
		}
		body := `{"place":"` + place + `","big":9007199254740993,"text":"<a>"}`
		resp := f.platform(method, "lunch", url, "ALICE", body, nil)
		require.Equal(t, status, resp.Code)
		data := strings.TrimSpace(resp.Body.String())
		require.Contains(t, data, `9007199254740993`)
		require.Contains(t, data, `\u003ca\u003e`)
		frame := f.next(all, 2*time.Second)
		want := "id: " + frame.id + "\nevent: change\ndata: " + data + "\n\n"
		require.NotEmpty(t, frame.id)
		require.Equal(t, want, frame.wire)
		frames = append(frames, want)
		if place == "Bergen" {
			want = "id: " + frame.id + "\nevent: delete\ndata: {\"id\":\"a\"}\n\n"
		}
		require.Equal(t, want, f.next(filtered, 2*time.Second).wire)
		filteredFrames = append(filteredFrames, want)
	}

	replay, stopReplay := f.stream("lunch", path+"?since="+ready.id, "ALICE", nil)
	defer stopReplay()
	replayFiltered, stopReplayFiltered := f.stream("lunch", path+"?where=place:eq:Oslo&since="+ready.id, "BOB", nil)
	defer stopReplayFiltered()
	require.Equal(t, ready.wire, f.next(replay, 2*time.Second).wire)
	require.Equal(t, ready.wire, f.next(replayFiltered, 2*time.Second).wire)
	for i, frame := range frames {
		require.Equal(t, frame, f.next(replay, 2*time.Second).wire)
		require.Equal(t, filteredFrames[i], f.next(replayFiltered, 2*time.Second).wire)
	}
}

func TestStreamsShareDropChecksForOneSecond(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.plat.Heartbeat = time.Minute
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	var reads, elapsed atomic.Int64
	cache := f.h.streamDrops
	cache.now = func() time.Time { return f.now.Add(time.Duration(elapsed.Load())) }
	cache.lookup = func(ctx context.Context, id string) (*store.Drop, error) {
		reads.Add(1)
		return f.rows.Drop(ctx, id)
	}

	// Use different collections to send the events one at a time.
	open := func(collection string) *sseStream {
		t.Helper()
		path := "/_dropshelf/db/" + collection
		s, stop := f.stream("lunch", path+"/_events", "ALICE", nil)
		t.Cleanup(stop)
		require.Equal(t, "ready", f.next(s, 2*time.Second).event)
		require.Equal(t, 201, f.platform("POST", "lunch", path+"?id=a", "ALICE", `{}`, nil).Code)
		require.Equal(t, "change", f.next(s, 2*time.Second).event)
		return s
	}
	open("votes")
	notes := open("notes")
	require.Equal(t, int64(1), reads.Load())

	f.archiveCycle(t)
	elapsed.Store(int64(time.Second))
	require.Equal(t, 201, f.platform("POST", "lunch", "/_dropshelf/db/notes?id=b", "ALICE", `{}`, nil).Code)
	require.Equal(t, "event: reset\ndata: {}\n\n", f.next(notes, 2*time.Second).wire)
	require.Equal(t, int64(2), reads.Load())

	// A new stream after another quick restore must not inherit the older row.
	f.archiveCycle(t)
	open("reports")
	require.Equal(t, int64(3), reads.Load())
}

func TestTwoReplicasDeliverEachOthersWrites(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	g := f.secondReplica(t) // a second Handler and bus over the same store
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := g.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{}`, nil).Code)
	require.Equal(t, "change", f.next(s, 2*time.Second).event)
}

func TestResumeReplaysWithinCoverageAndResetsOutsideIt(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{}`, nil).Code)
	first := f.next(s, 2*time.Second)
	stop()
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=b", "ALICE", `{}`, nil).Code)
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=c", "ALICE", `{}`, nil).Code)
	f.waitFor(t, "the bus to buffer b and c while nobody was attached", func() bool { n, _ := f.bus.BufferedForTest("S-lunch"); return n == 3 })
	s2, stop2 := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", map[string]string{"Last-Event-ID": first.id})
	defer stop2()
	ready := f.next(s2, 2*time.Second)
	require.Equal(t, "ready", ready.event)
	require.Equal(t, first.id, ready.id, "a resume's ready stands where the replay starts, so a drop mid-replay loses nothing")
	require.Contains(t, f.next(s2, 2*time.Second).data, `"id":"b"`)
	require.Contains(t, f.next(s2, 2*time.Second).data, `"id":"c"`)
	// A wipe of another collection restarts the drop's coverage, so a tab that saw only 1 is now
	// behind it and has to re-list.
	_, err := f.st.Docs().DeleteCollection(context.Background(), "S-lunch", "other")
	require.NoError(t, err)
	f.waitFor(t, "the wipe to restart coverage", func() bool { _, start := f.bus.BufferedForTest("S-lunch"); return start > 3 })
	s3, stop3 := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", map[string]string{"Last-Event-ID": "1"})
	defer stop3()
	require.Equal(t, "ready", f.next(s3, 2*time.Second).event)
	require.Equal(t, "reset", f.next(s3, 2*time.Second).event)
	rr := f.platform("GET", "lunch", "/_dropshelf/db/votes/_events?since=abc", "ALICE", "", nil)
	require.Equal(t, http.StatusBadRequest, rr.Code)
}

// A stream the client opened with ?since= is later reconnected by the browser itself, which keeps
// the URL and sends the last id it saw as Last-Event-ID; that header is the fresher position.
func TestLastEventIDOutranksSince(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	var seen []string
	for _, id := range []string{"a", "b", "c"} {
		require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id="+id, "ALICE", `{}`, nil).Code)
		seen = append(seen, f.next(s, 2*time.Second).id)
	}
	stop()
	resumed, stop2 := f.stream("lunch", "/_dropshelf/db/votes/_events?since="+seen[0], "ALICE", map[string]string{"Last-Event-ID": seen[1]})
	defer stop2()
	require.Equal(t, "ready", f.next(resumed, 2*time.Second).event)
	ev := f.next(resumed, 2*time.Second)
	require.Equal(t, "change", ev.event)
	require.Equal(t, seen[2], ev.id, "the replay starts after Last-Event-ID, not after since")
}

func TestFilteredStreamAndUnfilteredDeletes(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events?where=place:eq:Taco%20Truck", "ALICE", nil)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=a", "ALICE", `{"place":"Taco Truck"}`, nil).Code)
	require.Equal(t, "change", f.next(s, 2*time.Second).event)
	require.Equal(t, http.StatusOK, f.platform("PATCH", "lunch", "/_dropshelf/db/votes/a", "ALICE", `{"place":"Salad Bar"}`, nil).Code)
	ev := f.next(s, 2*time.Second)
	require.Equal(t, "delete", ev.event, "a change that leaves the filter is a delete")
	require.Equal(t, http.StatusCreated, f.platform("POST", "lunch", "/_dropshelf/db/votes?id=b", "ALICE", `{"place":"Pho"}`, nil).Code)
	require.Equal(t, "delete", f.next(s, 2*time.Second).event, "and one that never matched")
	require.Equal(t, http.StatusNoContent, f.platform("DELETE", "lunch", "/_dropshelf/db/votes/b", "ALICE", "", nil).Code)
	require.Equal(t, "delete", f.next(s, 2*time.Second).event, "every delete")
	rr := f.platform("GET", "lunch", "/_dropshelf/db/votes/_events?where=x:eq:{\"a\":1}", "ALICE", "", nil)
	require.Equal(t, http.StatusBadRequest, rr.Code)
}

func TestTheHeartbeatEndsAStreamWhoseRightHasLapsed(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	// The fixture's clock stands still between the three independent checks.
	f.h.streamDrops.ttl = 0
	f.publish(t, "lunch", map[string]string{"index.html": ""})

	// Visibility, changed on "another replica": the fixture's cache is not invalidated.
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "BOB", nil)
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	f.setVisibilityInStoreOnly(t, "lunch", store.VisibilityRestricted)
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)
	require.True(t, f.closed(s, 2*time.Second))
	stop()
	f.setVisibilityInStoreOnly(t, "lunch", store.VisibilityPublic)

	// A disabled member.
	s, stop = f.stream("lunch", "/_dropshelf/db/votes/_events", "BOB", nil)
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	f.disable(t, "BOB")
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)
	stop()
	f.enable(t, "BOB")

	// A deleted drop.
	s, stop = f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	f.softDelete(t, "lunch")
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)
	stop()
}

func TestAStreamPastHalfItsCookieClosesWithoutReset(t *testing.T) {
	v, codec, db, start := visitorFixture(t)
	// One clock for the cookie, its user reads and the handler, moved by the test while the stream
	// runs, so it is atomic.
	var at atomic.Int64
	at.Store(start.UnixNano())
	clock := func() time.Time { return time.Unix(0, at.Load()).UTC() }
	advance := func(d time.Duration) { at.Add(int64(d)) }
	v.Now, v.Users = clock, NewStoreAccess(db, clock)
	f := newFixture(t, v, 5<<20)
	f.nowFn = clock
	f.withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	claims := &auth.SessionClaims{UserID: "U", IssuedAt: start.Unix(), ExpiresAt: start.Add(time.Hour).Unix()}
	s, stop := f.streamWithCookie("lunch", "/_dropshelf/db/votes/_events", codec, claims)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	advance(31 * time.Minute)
	require.True(t, f.closed(s, 2*time.Second), "closed on the next heartbeat")
	require.False(t, s.sawReset, "without a reset: the reconnect renews and resumes")

	// And an expired cookie is refused with a reset.
	advance(-31 * time.Minute)
	s, stop = f.streamWithCookie("lunch", "/_dropshelf/db/votes/_events", codec, claims)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	advance(2 * time.Hour)
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)

	// The browser's reconnect carries the same cookie and is answered 401, which the client takes as
	// a lost credential and stops on (design section 8.5). It is refused before a subscription
	// exists, so a recorder can take it.
	sealed, err := codec.Seal(auth.CookieVisitor, *claims)
	require.NoError(t, err)
	r := httptest.NewRequest("GET", "https://lunch.drop.example.com/_dropshelf/db/votes/_events", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Accept", "text/event-stream")
	r.AddCookie(&http.Cookie{Name: codec.Name(auth.CookieVisitor), Value: sealed})
	rr := f.serve(r.WithContext(WithSlug(r.Context(), "lunch")))
	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))
}

func TestSubscriberCapsAnswer503(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.bus.SetCapsForTest(1, 1, 1)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	_, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	time.Sleep(50 * time.Millisecond)
	rr := f.platform("GET", "lunch", "/_dropshelf/db/votes/_events", "BOB", "", nil)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
	require.Equal(t, "5", rr.Header().Get("Retry-After"))
}

func TestAWipeResetsTheCollectionsStreams(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	drop, err := f.st.Drops().GetBySlug(context.Background(), "lunch")
	require.NoError(t, err)
	_, err = f.st.Docs().DeleteCollection(context.Background(), drop.ID, "votes")
	require.NoError(t, err)
	require.Equal(t, "reset", f.next(s, 2*time.Second).event)
}

func TestDrainingClosesStreams(t *testing.T) {
	f := newFixture(t, nil, 5<<20).withPlatform(true).withRealtime(t)
	f.publish(t, "lunch", map[string]string{"index.html": ""})
	s, stop := f.stream("lunch", "/_dropshelf/db/votes/_events", "ALICE", nil)
	defer stop()
	require.Equal(t, "ready", f.next(s, 2*time.Second).event)
	close(f.draining)
	require.True(t, f.closed(s, 2*time.Second))
	require.False(t, s.sawReset)
}
