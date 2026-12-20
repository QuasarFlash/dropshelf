// Package bus is the realtime fan-out of the drop database (design section 8.2): one LISTEN
// connection per replica, a replay buffer per drop with a coverage start, bounded queues per
// subscriber and a byte budget per replica. It stores nothing; a subscriber that cannot be caught
// up is told to re-list.
package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dropshelf/dropshelf/internal/docfilter"
	"github.com/dropshelf/dropshelf/internal/store"
)

var ErrFull = errors.New("bus: subscriber limit reached")

type Config struct {
	MaxSubscribersPerDrop   int
	MaxSubscribersPerMember int
	MaxSubscribers          int
	SubscriberQueue         int
	ReplayBufferBytes       int64
	IdleEviction            time.Duration
}

// Reader reads a document by id; nil, nil when it is gone.
type Reader func(ctx context.Context, drop, collection, id string) (*store.Doc, error)

type Metrics interface {
	Subscribers(n int)
	Event(typ string)
	ReplayBytes(n int64)
	Eviction()
	Overflow()
	ListenerUp(up bool)
	Reconnect()
	Lag(d time.Duration)
}

// Event is what a subscriber receives: a document's current state, a deletion, or a reset that
// means re-list. Events are shared between subscribers and must be treated as read-only.
type Event struct {
	Seq        int64
	Type       string
	Collection string
	ID         string
	// Doc is a replayed change's document. A live change keeps its document in live instead.
	Doc  *store.Doc
	live *liveDoc
}

// ChangeJSON is a change's document as the stream writes it. Streams that are sent the same live
// change share the bytes, which are read-only.
func (e *Event) ChangeJSON() ([]byte, error) {
	switch {
	case e.live != nil:
		return e.live.json()
	case e.Doc != nil:
		return json.Marshal(e.Doc.Repr())
	}
	return nil, fmt.Errorf("bus: a %s event has no document", e.Type)
}

// liveDoc is a live change's document for the streams that are sent it. It holds the document
// until a stream asks for its encoding, and from then on the encoding in the document's place, so
// an event waiting in a queue keeps one of the two and never both. An encoding that outgrows its
// document is not kept: <, > and & are each written as six bytes, so text made of them encodes to
// six times its size. Each stream then encodes its own copy and the queues go on holding the
// document alone. Either way a queue nobody reads holds its length times the largest document,
// the product the configuration is validated against, and at most encodingRoom more for each event.
type liveDoc struct {
	// encoded is read without the lock, because every stream of a busy drop asks for it.
	encoded atomic.Pointer[[]byte]
	mu      sync.Mutex
	doc     *store.Doc // nil once encoded holds its place
	grows   bool       // the encoding outgrew the document and is made for each stream
}

// encodingRoom is how much longer than its document's data an encoding may be and still be kept:
// room for the six keys the store adds, with an id of the greatest length.
const encodingRoom = 512

func (l *liveDoc) json() ([]byte, error) {
	if b := l.encoded.Load(); b != nil {
		return *b, nil
	}
	l.mu.Lock()
	if l.grows {
		doc := l.doc
		l.mu.Unlock()
		return json.Marshal(doc.Repr())
	}
	defer l.mu.Unlock()
	if b := l.encoded.Load(); b != nil {
		return *b, nil
	}
	// The first stream encodes while the others wait for it, so the work is done once.
	b, err := json.Marshal(l.doc.Repr())
	if err != nil {
		return nil, err
	}
	if len(b) > len(l.doc.Data)+encodingRoom {
		l.grows = true
		return b, nil
	}
	l.encoded.Store(&b)
	l.doc = nil
	return b, nil
}

// Attach is what a new subscriber is told: the seq its ready event carries, the events replayed
// after its Last-Event-ID, or that it has to re-list.
type Attach struct {
	Ready  int64
	Replay []*Event
	Reset  bool
}

type entry struct {
	Event
	size     int64
	filtered *Event // deletion sent to nonmatching subscribers, initialised under the bus lock
}

type dropBuffer struct {
	entries       []*entry
	bytes         int64
	coverageStart int64 // every seq after this has been buffered continuously
	lastUse       time.Time
	subs          map[*Subscription]struct{}
	perMember     map[string]int
}

type Subscription struct {
	Events <-chan *Event
	ch     chan *Event
	drop   string
	coll   string
	member string
	conds  []store.DocCond
	bus    *Bus
	once   sync.Once
	reason string
}

// Reason is why Events was closed: "reset" when the subscriber has to re-list, "" when the bus is
// shutting down and the browser should simply reconnect.
func (s *Subscription) Reason() string { return s.reason }

func (s *Subscription) fail(reason string) {
	s.once.Do(func() {
		s.reason = reason
		close(s.ch)
	})
}

func (s *Subscription) Close() {
	s.bus.unsubscribe(s)
	s.fail("")
}

type Bus struct {
	cfg     Config
	dsn     string
	channel string
	read    Reader
	m       Metrics
	log     *slog.Logger
	now     func() time.Time

	mu         sync.Mutex
	drops      map[string]*dropBuffer
	total      int
	totalBytes int64
	// connectSeq is the sequence's value when the listener connected; dropLast is the last seq of
	// every drop notified since. Seqs are ordered within a drop, never across drops (a drop can
	// commit 50 after another commits 51), so a drop's position is its own last seq, or connectSeq
	// for a drop not heard from since the connect.
	connectSeq int64
	dropLast   map[string]int64
	up         bool
	everUp     bool
	upCond     *sync.Cond
}

func New(cfg Config, dsn, channel string, read Reader, m Metrics, log *slog.Logger) *Bus {
	b := &Bus{cfg: cfg, dsn: dsn, channel: channel, read: read, m: m, log: log, now: time.Now, drops: map[string]*dropBuffer{}, dropLast: map[string]int64{}}
	b.upCond = sync.NewCond(&b.mu)
	return b
}

// Run is the listener loop: connect, LISTEN, read the sequence's current value so coverage has a
// start, deliver until the connection fails, then back off and start over. Every start over is a
// new coverage: buffers are emptied and every subscriber is reset.
func (b *Bus) Run(ctx context.Context) error {
	var wait time.Duration
	idle := time.NewTicker(time.Minute)
	defer idle.Stop()
	go func() {
		for {
			select {
			case <-idle.C:
				b.evictIdle()
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		connected, err := b.listen(ctx)
		if ctx.Err() != nil {
			b.closeAll("")
			return ctx.Err()
		}
		wait = nextWait(wait, connected)
		b.log.Warn("realtime listener lost, reconnecting", "error", err, "in", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			b.closeAll("")
			return ctx.Err()
		}
	}
}

// nextWait is the wait before the next connection attempt: 1s after a connection that worked, and
// doubling up to 30s while the database stays away (design section 8.2).
func nextWait(prev time.Duration, connected bool) time.Duration {
	if connected || prev == 0 {
		return time.Second
	}
	return min(2*prev, 30*time.Second)
}

// settledSeq is the sequence's value at a moment when every seq at or below it has finished: the
// connect's position, which a drop not heard from since is handed as its ready, is only a position
// if a list taken after it finds every write up to it. Every document write draws its seq while
// holding its drop's db_usage row FOR UPDATE until it commits. The read runs under an EXCLUSIVE
// lock on the table, which conflicts with locking reads and inserts: it waits for the writes
// in flight and holds new ones back for the one statement. It runs after LISTEN, so a write that
// commits after it is heard; one that committed before it is in any list taken after ready.
func settledSeq(ctx context.Context, conn *pgx.Conn) (int64, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// A write stuck in flight fails the connect rather than holding writers back behind it; the
	// listener retries on its backoff.
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE db_usage IN EXCLUSIVE MODE`); err != nil {
		return 0, err
	}
	var last int64
	var called bool
	if err := tx.QueryRow(ctx, `SELECT last_value, is_called FROM docs_events_seq`).Scan(&last, &called); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	if !called {
		return 0, nil
	}
	return last, nil
}

// listen runs one connection, and says whether it got as far as delivering.
func (b *Bus) listen(ctx context.Context) (bool, error) {
	conn, err := pgx.Connect(ctx, b.dsn)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, `LISTEN "`+b.channel+`"`); err != nil {
		return false, err
	}
	last, err := settledSeq(ctx, conn)
	if err != nil {
		return false, err
	}
	b.connected(last)
	defer b.disconnected()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return true, err
		}
		b.handle(ctx, n.Payload)
	}
}

// connected starts a coverage at seq: every buffer is emptied, every subscriber is reset, and a
// resume from before seq will be refused.
func (b *Bus) connected(seq int64) {
	b.mu.Lock()
	reconnect := b.everUp
	b.up, b.everUp = true, true
	b.connectSeq = seq
	b.dropLast = map[string]int64{}
	for _, sb := range b.drops {
		b.totalBytes -= sb.bytes
		sb.entries, sb.bytes, sb.coverageStart = nil, 0, seq
		for s := range sb.subs {
			s.fail("reset")
		}
		sb.subs = map[*Subscription]struct{}{}
		sb.perMember = map[string]int{}
	}
	b.total = 0
	b.m.Subscribers(0)
	b.m.ReplayBytes(0)
	b.upCond.Broadcast()
	b.mu.Unlock()
	b.m.ListenerUp(true)
	if reconnect {
		b.m.Reconnect()
	}
}

func (b *Bus) disconnected() {
	b.mu.Lock()
	b.up = false
	b.mu.Unlock()
	b.m.ListenerUp(false)
}

// WaitConnected blocks until the listener is up, or ctx ends.
func (b *Bus) WaitConnected(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		b.mu.Lock()
		for !b.up && ctx.Err() == nil {
			b.upCond.Wait()
		}
		b.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		b.mu.Lock()
		b.upCond.Broadcast()
		b.mu.Unlock()
		<-done
		return ctx.Err()
	}
}

type notification struct {
	Seq        int64  `json:"seq"`
	Drop       string `json:"drop"`
	Collection string `json:"collection"`
	ID         string `json:"id"`
	Op         string `json:"op"`
	T          int64  `json:"t"`
}

// handle is one notification: read the document for a create or update, then fan out; a delete
// fans out its id; a wipe or a failed read restarts the drop's coverage and resets the affected
// subscribers.
func (b *Bus) handle(ctx context.Context, payload string) {
	var n notification
	if err := json.Unmarshal([]byte(payload), &n); err != nil {
		b.log.Warn("realtime notification unreadable", "error", err)
		return
	}
	b.mu.Lock()
	if n.Seq > b.dropLast[n.Drop] {
		b.dropLast[n.Drop] = n.Seq
	}
	_, watched := b.drops[n.Drop]
	b.mu.Unlock()
	if n.T > 0 {
		b.m.Lag(time.Since(time.UnixMilli(n.T)))
	}
	if !watched {
		return
	}
	switch n.Op {
	case "wipe":
		b.restart(n.Drop, n.Seq, n.Collection)
	case "delete":
		b.deliver(n.Drop, Event{Seq: n.Seq, Type: "delete", Collection: n.Collection, ID: n.ID}, 64)
	default:
		d, err := b.read(ctx, n.Drop, n.Collection, n.ID)
		if err != nil {
			b.log.Error("realtime document read failed", "drop", n.Drop, "error", err)
			b.restart(n.Drop, n.Seq, "")
			return
		}
		if d == nil {
			return // deleted since; the delete's own notification follows
		}
		b.deliver(n.Drop, Event{Seq: n.Seq, Type: "change", Collection: n.Collection, ID: n.ID, Doc: d}, int64(len(d.Data))+256)
	}
}

// restart empties a drop's buffer and moves its coverage start to seq, and resets the subscribers
// of collection, or of every collection when it is empty.
func (b *Bus) restart(drop string, seq int64, collection string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sb := b.drops[drop]
	if sb == nil {
		return
	}
	b.totalBytes -= sb.bytes
	sb.entries, sb.bytes, sb.coverageStart = nil, 0, seq
	for s := range sb.subs {
		if collection == "" || s.coll == collection {
			s.fail("reset")
			b.remove(sb, s)
		}
	}
	b.m.ReplayBytes(b.totalBytes)
}

// passes reports whether a subscriber is sent an entry as it is: every delete, and a change that
// matches its filter. A change that does not match reaches it as a delete (design section 8.4).
func (e *entry) passes(s *Subscription) bool {
	if e.Type != "change" || len(s.conds) == 0 {
		return true
	}
	ok, err := docfilter.Match(e.Doc, s.conds)
	return err == nil && ok
}

// deletion is the delete sent in a change's place. The caller holds the bus lock.
func (e *entry) deletion() *Event {
	if e.filtered == nil {
		e.filtered = &Event{Seq: e.Seq, Type: "delete", Collection: e.Collection, ID: e.ID}
	}
	return e.filtered
}

// eventFor is the event a replaying subscriber receives for a buffered entry.
func (e *entry) eventFor(s *Subscription) *Event {
	if !e.passes(s) {
		return e.deletion()
	}
	return &e.Event
}

func (b *Bus) deliver(drop string, ev Event, size int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sb := b.drops[drop]
	if sb == nil {
		return
	}
	e := &entry{Event: ev, size: size}
	sb.entries = append(sb.entries, e)
	sb.bytes += e.size
	b.totalBytes += e.size
	b.enforceBudget(sb)
	b.m.Event(e.Type)
	// The queues share one event for a change, made for the first subscriber that is owed it. It
	// carries the document as a liveDoc, which bounds what a queue nobody reads can hold. The
	// replay buffer's entry keeps the document itself, inside its own byte budget.
	var change *Event
	for s := range sb.subs {
		if s.coll != e.Collection {
			continue
		}
		out := &e.Event
		switch {
		case !e.passes(s):
			out = e.deletion()
		case e.Doc != nil:
			if change == nil {
				change = &Event{Seq: e.Seq, Type: e.Type, Collection: e.Collection, ID: e.ID, live: &liveDoc{doc: e.Doc}}
			}
			out = change
		}
		select {
		case s.ch <- out:
		default:
			// A slow consumer holds memory for everyone else; it is told to re-list and dropped.
			s.fail("reset")
			b.remove(sb, s)
			b.m.Overflow()
		}
	}
	b.m.ReplayBytes(b.totalBytes)
}

// enforceBudget keeps every buffer inside ReplayBufferBytes: the least recently used other drop's
// buffer goes whole first, then the current drop's oldest entries, which moves its coverage start.
func (b *Bus) enforceBudget(current *dropBuffer) {
	for b.totalBytes > b.cfg.ReplayBufferBytes {
		var victim *dropBuffer
		var victimDrop string
		for drop, sb := range b.drops {
			if sb == current || len(sb.entries) == 0 {
				continue
			}
			if victim == nil || sb.lastUse.Before(victim.lastUse) {
				victim, victimDrop = sb, drop
			}
		}
		if victim != nil {
			b.totalBytes -= victim.bytes
			victim.entries, victim.bytes, victim.coverageStart = nil, 0, b.position(victimDrop)
			b.m.Eviction()
			continue
		}
		if len(current.entries) == 0 {
			return
		}
		oldest := current.entries[0]
		current.entries[0] = nil // The backing array outlives this slot. Release the evicted document.
		current.entries = current.entries[1:]
		current.bytes -= oldest.size
		b.totalBytes -= oldest.size
		current.coverageStart = oldest.Seq
	}
}

// position is a drop's last seq on this replica: its own last notification since the listener
// connected, or the connect's seq for a drop not heard from since. The caller holds the lock.
func (b *Bus) position(drop string) int64 {
	if seq, ok := b.dropLast[drop]; ok {
		return seq
	}
	return b.connectSeq
}

// Subscribe attaches a subscriber and says how it starts: ready at the drop's position, then the
// drop's buffered events after since when since is inside this replica's coverage, and a reset
// otherwise.
//
// Within a drop seqs grow in commit order, and notifications arrive in commit order, so a tab that
// saw since has seen every event of the drop up to it. A position is the drop's own last seq, or the
// connect's settled seq (settledSeq): either way every seq of the drop at or below it has finished,
// so a tab that lists after ready finds all of them. A buffer covers every notification of the
// drop after its coverage start, which is the drop's position when the buffer began: whatever
// passed before it is at or below that position. So since at or after the coverage start misses
// nothing, and the replay is the buffered events after since.
func (b *Bus) Subscribe(drop, collection, member string, conds []store.DocCond, since int64, hasSince bool) (*Subscription, Attach, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.total >= b.cfg.MaxSubscribers {
		return nil, Attach{}, ErrFull
	}
	sb := b.drops[drop]
	if sb == nil {
		sb = &dropBuffer{coverageStart: b.position(drop), subs: map[*Subscription]struct{}{}, perMember: map[string]int{}}
		b.drops[drop] = sb
	}
	if len(sb.subs) >= b.cfg.MaxSubscribersPerDrop || sb.perMember[member] >= b.cfg.MaxSubscribersPerMember {
		return nil, Attach{}, ErrFull
	}
	ch := make(chan *Event, b.cfg.SubscriberQueue)
	s := &Subscription{Events: ch, ch: ch, drop: drop, coll: collection, member: member, conds: conds, bus: b}
	attach := Attach{Ready: b.position(drop)}
	if hasSince {
		if !b.up || since < sb.coverageStart {
			attach.Reset = true
		} else {
			for _, e := range sb.entries {
				if e.Seq > since && e.Collection == collection {
					attach.Replay = append(attach.Replay, e.eventFor(s))
				}
			}
		}
	}
	sb.subs[s] = struct{}{}
	sb.perMember[member]++
	sb.lastUse = b.now()
	b.total++
	b.m.Subscribers(b.total)
	return s, attach, nil
}

func (b *Bus) unsubscribe(s *Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sb := b.drops[s.drop]; sb != nil {
		b.remove(sb, s)
	}
}

// remove drops a subscription from its drop's book-keeping; the caller holds the lock.
func (b *Bus) remove(sb *dropBuffer, s *Subscription) {
	if _, ok := sb.subs[s]; !ok {
		return
	}
	delete(sb.subs, s)
	sb.perMember[s.member]--
	if sb.perMember[s.member] <= 0 {
		delete(sb.perMember, s.member)
	}
	sb.lastUse = b.now()
	b.total--
	b.m.Subscribers(b.total)
}

// evictIdle drops the buffer of every drop with no subscriber for IdleEviction.
func (b *Bus) evictIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for drop, sb := range b.drops {
		if len(sb.subs) == 0 && now.Sub(sb.lastUse) > b.cfg.IdleEviction {
			b.totalBytes -= sb.bytes
			delete(b.drops, drop)
			b.m.Eviction()
		}
	}
	b.m.ReplayBytes(b.totalBytes)
}

// closeAll ends every stream with reason: "" on shutdown, so browsers reconnect to a replica that
// is staying rather than re-listing.
func (b *Bus) closeAll(reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, sb := range b.drops {
		for s := range sb.subs {
			s.fail(reason)
		}
		sb.subs = map[*Subscription]struct{}{}
		sb.perMember = map[string]int{}
	}
	b.total = 0
	b.m.Subscribers(0)
}

// SetCapsForTest rewrites the three subscriber caps, for a test that needs them small.
func (b *Bus) SetCapsForTest(perDrop, perMember, total int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.MaxSubscribersPerDrop, b.cfg.MaxSubscribersPerMember, b.cfg.MaxSubscribers = perDrop, perMember, total
}

// BufferedForTest reports a drop's buffered entries and its coverage start, for a test that waits
// on the listener; zeros when the replica holds no buffer for the drop.
func (b *Bus) BufferedForTest(drop string) (entries int, coverageStart int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sb := b.drops[drop]; sb != nil {
		return len(sb.entries), sb.coverageStart
	}
	return 0, 0
}
