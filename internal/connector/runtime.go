package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/dropshelf/dropshelf/internal/lru"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The runtime's fixed intervals (design sections 6.5, 10.2 and 13).
const (
	catalogTTL = 10 * time.Minute
	poolIdle   = 10 * time.Minute
	statsEvery = 30 * time.Second
	statsKeep  = 90 * 24 * time.Hour
	rateWindow = time.Minute
	busyRetry  = time.Second
)

// RuntimeConfig is connectors' per-replica configuration.
type RuntimeConfig struct {
	CacheBytes           int64
	RunsPerMinutePerDrop int
	Secrets              []string
	// Getenv reads a credential reference; nil is os.Getenv.
	Getenv func(string) string
}

// StatsStore is where run counters go: store.ConnectorRepo's two stats methods.
type StatsStore interface {
	AddStats(ctx context.Context, rows []store.QueryStat) error
	DeleteStatsBefore(ctx context.Context, day time.Time) (int, error)
}

// Metrics is the part of the server's metrics the runtime writes; nil writes nothing.
type Metrics interface {
	ConnectorRun(source, result string, d time.Duration)
	ConnectorCacheHit(source string)
	ConnectorInFlight(source string, delta int)
}

// RunRequest is one run of one stored query. Args are bound in order, viewer values filled in;
// ViewerID keys the cache per visitor when the query uses viewer parameters. CacheFor zero neither
// reads nor fills the cache.
type RunRequest struct {
	Source   *store.ConnectorSource
	Query    *store.DropQuery
	DropID   string
	Args     []any
	ViewerID string
	CacheFor time.Duration
	Manager  bool
	Info     RunInfo
	// Ask marks a run started by a member's agent asking a listed query, with nobody looking at a
	// page: a kind that calls tools then runs only a tool that says it only reads. It is no part
	// of the cache key, so an ask is served by what the page fetched, which runs nothing.
	Ask bool
	// As is the member whose connection the run uses, for a kind whose sources sign each member
	// in; it is part of the cache key. Empty for a source with a credential of its own.
	As string
}

// Answer is an encoded answer and when it was fetched; Body holds columns and rows, and the caller
// adds the times.
type Answer struct {
	Body        []byte
	FetchedAt   time.Time
	CachedUntil time.Time
}

// RateLimitError is a drop over its runs per minute on this replica.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("connector: this drop ran too many queries; retry in %s", e.RetryAfter.Round(time.Second))
}

// ErrBusy is a source with every slot taken for longer than its timeout.
var ErrBusy = errors.New("connector: the source is busy; retry shortly")

// BusyRetryAfter is what a caller tells a client to wait after ErrBusy.
const BusyRetryAfter = busyRetry

// Invalidation is what an admin change does to every replica's state: a whole source (its pool, its
// catalog and every answer) when SQLHash and Member are empty, one query's answers, or the answers
// one member's connection gave.
type Invalidation struct {
	SourceID string `json:"source"`
	SQLHash  string `json:"hash,omitempty"`
	Member   string `json:"member,omitempty"`
}

type pool struct {
	src       Source
	updatedAt time.Time
	slots     chan struct{}
	inFlight  int
	lastUsed  time.Time
	retired   bool
}

type catalogEntry struct {
	updatedAt time.Time
	at        time.Time
	cat       Catalog
}

type statKey struct {
	drop, source, hash string
	day                string
}

// Runtime is one replica's connectors: pools per source, the answer cache, slots and run budgets,
// and run counters (design sections 10 and 11).
type Runtime struct {
	cfg    RuntimeConfig
	sealer *Sealer
	stats  StatsStore
	now    func() time.Time
	log    *slog.Logger
	m      Metrics

	cache *lru.LRU[*Answer]
	sf    singleflight.Group

	mu       sync.Mutex
	pools    map[string]*pool
	catalogs map[string]catalogEntry
	// lastCatalogs keeps every source's last catalog read, however old and whatever ForgetCatalog
	// did, for a re-check whose fresh read fails (grants addendum 5).
	lastCatalogs map[string]catalogEntry
	gens         map[string]uint64 // by source id, and by source id + "|" + hash
	epoch        uint64            // bumped when notifications may have been missed
	budget       map[string][]time.Time
	counters     map[statKey]*store.QueryStat
	lastPrune    time.Time
	// slots are the concurrent-run limits of sources whose kind keeps no pool, by source and limit.
	slots map[string]chan struct{}
}

// NewRuntime builds a replica's runtime. Close it at shutdown.
func NewRuntime(cfg RuntimeConfig, stats StatsStore, now func() time.Time, log *slog.Logger, m Metrics) (*Runtime, error) {
	sealer, err := NewSealer(cfg.Secrets)
	if err != nil {
		return nil, err
	}
	if cfg.Getenv == nil {
		cfg.Getenv = os.Getenv
	}
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	if cfg.CacheBytes <= 0 {
		cfg.CacheBytes = 64 << 20
	}
	return &Runtime{cfg: cfg, sealer: sealer, stats: stats, now: now, log: log, m: m,
		cache: lru.New(cfg.CacheBytes, func(a *Answer) int64 { return int64(len(a.Body)) + 64 }),
		pools: map[string]*pool{}, catalogs: map[string]catalogEntry{}, gens: map[string]uint64{},
		budget: map[string][]time.Time{}, counters: map[statKey]*store.QueryStat{}}, nil
}

// Sealer is the runtime's sealer, for the admin service's writes.
func (rt *Runtime) Sealer() *Sealer { return rt.sealer }

// Close closes every pool.
func (rt *Runtime) Close() {
	rt.mu.Lock()
	var closing []Source
	for id, p := range rt.pools {
		if s := rt.retireLocked(id, p); s != nil {
			closing = append(closing, s)
		}
	}
	rt.mu.Unlock()
	closeAll(closing)
}

// closeAll closes retired pools. It runs outside rt.mu: a pool's Close waits for its connections
// to come back, and every run on every source takes rt.mu.
func closeAll(srcs []Source) {
	for _, s := range srcs {
		_ = s.Close()
	}
}

// acquire is the source's pool, opened or reopened when the source's row changed, with one more run
// in flight. release must follow.
func (rt *Runtime) acquire(ctx context.Context, src *store.ConnectorSource) (*pool, error) {
	rt.mu.Lock()
	p := rt.pools[src.ID]
	if p != nil && p.updatedAt.Equal(src.UpdatedAt) {
		p.inFlight++
		p.lastUsed = rt.now()
		rt.mu.Unlock()
		return p, nil
	}
	rt.mu.Unlock()

	d, ok := LookupDriver(src.Driver)
	if !ok {
		return nil, fmt.Errorf("connector: no driver %q in this build", src.Driver)
	}
	secret, err := ResolveSecret(src, rt.sealer, rt.cfg.Getenv)
	if err != nil {
		return nil, err
	}
	opened, err := d.Open(ctx, src.Config, secret, OpenOptions{MaxConns: src.MaxConcurrent, Timeout: src.Timeout})
	if err != nil {
		return nil, err
	}
	rt.mu.Lock()
	var closing []Source
	defer func() { closeAll(closing) }()
	defer rt.mu.Unlock()
	if cur := rt.pools[src.ID]; cur != nil {
		if cur.updatedAt.Equal(src.UpdatedAt) {
			// Another caller opened it first.
			closing = append(closing, opened)
			cur.inFlight++
			cur.lastUsed = rt.now()
			return cur, nil
		}
		if s := rt.retireLocked(src.ID, cur); s != nil {
			closing = append(closing, s)
		}
	}
	slots := max(src.MaxConcurrent, 1)
	p = &pool{src: opened, updatedAt: src.UpdatedAt, slots: make(chan struct{}, slots), inFlight: 1, lastUsed: rt.now()}
	rt.pools[src.ID] = p
	return p, nil
}

// retireLocked takes p out of service and returns it for the caller to close after unlocking when
// nothing uses it, or nil: then its last user closes it.
func (rt *Runtime) retireLocked(id string, p *pool) Source {
	if rt.pools[id] == p {
		delete(rt.pools, id)
	}
	if p.retired {
		return nil
	}
	p.retired = true
	if p.inFlight == 0 {
		return p.src
	}
	return nil
}

func (rt *Runtime) release(p *pool) {
	rt.mu.Lock()
	p.inFlight--
	p.lastUsed = rt.now()
	done := p.retired && p.inFlight == 0
	rt.mu.Unlock()
	if done {
		_ = p.src.Close()
	}
}

// With runs fn on the source's pooled connection and keeps the pool open until fn returns, through
// a retire or an idle sweep in the meantime.
func (rt *Runtime) With(ctx context.Context, src *store.ConnectorSource, fn func(Source) error) error {
	p, err := rt.acquire(ctx, src)
	if err != nil {
		return err
	}
	defer rt.release(p)
	return fn(p.src)
}

// Catalog is the source's catalog, read at most every ten minutes per replica.
func (rt *Runtime) Catalog(ctx context.Context, src *store.ConnectorSource) (Catalog, error) {
	rt.mu.Lock()
	e, ok := rt.catalogs[src.ID]
	rt.mu.Unlock()
	if ok && e.updatedAt.Equal(src.UpdatedAt) && rt.now().Sub(e.at) < catalogTTL {
		return e.cat, nil
	}
	var cat Catalog
	err := rt.With(ctx, src, func(s Source) error {
		var err error
		cat, err = s.Catalog(ctx)
		return err
	})
	if err != nil {
		return Catalog{}, err
	}
	rt.mu.Lock()
	e = catalogEntry{updatedAt: src.UpdatedAt, at: rt.now(), cat: cat}
	rt.catalogs[src.ID] = e
	if rt.lastCatalogs == nil {
		rt.lastCatalogs = map[string]catalogEntry{}
	}
	rt.lastCatalogs[src.ID] = e
	rt.mu.Unlock()
	return cat, nil
}

// Probe signs in to a source that may not be saved yet and reads its catalog on a connection of its
// own, closed after: nothing is pooled or cached.
func (rt *Runtime) Probe(ctx context.Context, src *store.ConnectorSource) (Catalog, error) {
	d, ok := LookupDriver(src.Driver)
	if !ok {
		return Catalog{}, fmt.Errorf("connector: no driver %q in this build", src.Driver)
	}
	secret, err := ResolveSecret(src, rt.sealer, rt.cfg.Getenv)
	if err != nil {
		return Catalog{}, err
	}
	opened, err := d.Open(ctx, src.Config, secret, OpenOptions{MaxConns: 1, Timeout: src.Timeout})
	if err != nil {
		return Catalog{}, err
	}
	defer func() { _ = opened.Close() }()
	if err := opened.Ping(ctx); err != nil {
		return Catalog{}, err
	}
	return opened.Catalog(ctx)
}

// LastCatalog is the last catalog this replica read for a source and when, whether or not it has
// expired.
func (rt *Runtime) LastCatalog(sourceID string) (Catalog, time.Time, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	e, ok := rt.lastCatalogs[sourceID]
	return e.cat, e.at, ok
}

// ForgetCatalog drops a source's cached catalog, so Test connection reads it fresh.
func (rt *Runtime) ForgetCatalog(sourceID string) {
	rt.mu.Lock()
	delete(rt.catalogs, sourceID)
	rt.mu.Unlock()
}

// key is the cache and single-flight key: source, the generations that invalidation bumps, hash,
// arguments and, for a query that uses viewer parameters, the visitor (design section 11.1).
func (rt *Runtime) key(req RunRequest) (string, error) {
	args, err := json.Marshal(req.Args)
	if err != nil {
		return "", err
	}
	rt.mu.Lock()
	gs, gh, ep := rt.gens[req.Source.ID], rt.gens[req.Source.ID+"|"+req.Query.SQLHash], rt.epoch
	var gm uint64
	if req.As != "" {
		gm = rt.gens[memberGen(req.Source.ID, req.As)]
	}
	rt.mu.Unlock()
	viewer := ""
	if len(req.Query.ViewerParams) > 0 {
		viewer = req.ViewerID
	}
	return req.Source.ID + "|" + strconv.FormatUint(ep, 10) + "." + strconv.FormatUint(gs, 10) + "." + strconv.FormatUint(gh, 10) +
		"|" + req.Query.SQLHash + "|" + viewer + "|" + string(args) + "|" + req.As + "." + strconv.FormatUint(gm, 10), nil
}

// memberGen is the generation key of the answers one member's connection to a source gave.
func memberGen(sourceID, member string) string { return sourceID + "|m|" + member }

// Run answers a stored query from the cache or from the source (design sections 9 to 11).
func (rt *Runtime) Run(ctx context.Context, req RunRequest) (*Answer, error) {
	key, err := rt.key(req)
	if err != nil {
		return nil, err
	}
	if req.CacheFor > 0 {
		// A hit is judged by this request's cache time, not by the one the answer was filled under:
		// another drop, or another version, may share the entry and ask for a shorter one.
		if a, ok := rt.cache.Get(key); ok && rt.now().Before(a.FetchedAt.Add(req.CacheFor)) {
			rt.hit(req)
			return &Answer{Body: a.Body, FetchedAt: a.FetchedAt, CachedUntil: a.FetchedAt.Add(req.CacheFor)}, nil
		}
	}
	if req.CacheFor <= 0 {
		if err := rt.spend(req.DropID); err != nil {
			return nil, err
		}
		return rt.runOnce(ctx, req, key)
	}
	return rt.fly(ctx, req, key, key)
}

// askFailed is the failure of a run an ask started, as those who joined the run receive it.
type askFailed struct{ err error }

func (e *askFailed) Error() string { return e.err.Error() }
func (e *askFailed) Unwrap() error { return e.err }

// fly runs the query once for everyone who asks for it under flight at the same moment, and fills
// the cache under key.
func (rt *Runtime) fly(ctx context.Context, req RunRequest, key, flight string) (*Answer, error) {
	var mine atomic.Bool
	// Only the request that runs the query spends the drop's budget: one that joins a run in
	// flight costs the source nothing, as a cache hit does (spec 9 step 6).
	ch := rt.sf.DoChan(flight, func() (any, error) {
		mine.Store(true)
		if err := rt.spend(req.DropID); err != nil {
			return nil, err
		}
		a, err := rt.runOnce(context.WithoutCancel(ctx), req, key)
		if err != nil && req.Ask {
			return nil, &askFailed{err}
		}
		return a, err
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			var af *askFailed
			if !errors.As(res.Err, &af) {
				return nil, res.Err
			}
			if req.Ask || mine.Load() {
				return nil, af.err
			}
			// A page's run joined one an ask started, and the ask's failed. An ask is held to
			// more than a page is (its tool must say it only reads), so the failure is not the
			// page's: it runs for itself, with the other page runs of this moment.
			return rt.fly(ctx, req, key, key+"|page")
		}
		a := res.Val.(*Answer)
		if !mine.Load() {
			rt.hit(req) // joined a run another request started
		}
		return &Answer{Body: a.Body, FetchedAt: a.FetchedAt, CachedUntil: a.FetchedAt.Add(req.CacheFor)}, nil
	case <-ctx.Done():
		if !mine.Load() {
			rt.hit(req)
		}
		return nil, ctx.Err()
	}
}

func (rt *Runtime) hit(req RunRequest) {
	rt.count(req, 0, true, nil)
	if rt.m != nil {
		rt.m.ConnectorCacheHit(req.Source.Name)
	}
}

// spend takes one of the drop's runs for this minute (design section 9 step 6); a cache hit never
// gets here.
func (rt *Runtime) spend(dropID string) error {
	max := rt.cfg.RunsPerMinutePerDrop
	if max <= 0 {
		return nil
	}
	now := rt.now()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	kept := rt.budget[dropID][:0]
	for _, t := range rt.budget[dropID] {
		if now.Sub(t) < rateWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) >= max {
		rt.budget[dropID] = kept
		return &RateLimitError{RetryAfter: rateWindow - now.Sub(kept[0])}
	}
	rt.budget[dropID] = append(kept, now)
	return nil
}

// pruneBudgetsLocked forgets drops with no run in the window, so the map holds the drops running
// now and not every drop the replica ever served.
func (rt *Runtime) pruneBudgetsLocked(now time.Time) {
	for id, ts := range rt.budget {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= rateWindow {
			delete(rt.budget, id)
		}
	}
}

func (rt *Runtime) runOnce(ctx context.Context, req RunRequest, key string) (*Answer, error) {
	k, err := KindOf(req.Source)
	if err != nil {
		rt.count(req, 0, false, err)
		if rt.m != nil {
			rt.m.ConnectorRun(req.Source.Name, "error", 0)
		}
		return nil, err
	}
	body, err := k.Run(ctx, rt, req)
	if err != nil {
		return nil, err
	}
	fetched := rt.now()
	a := &Answer{Body: body, FetchedAt: fetched, CachedUntil: fetched.Add(req.CacheFor)}
	if req.CacheFor > 0 {
		// Stored under the key computed before the run: an invalidation since then bumped a
		// generation, so this entry can never be found again (Review Focus 1).
		if now, err := rt.key(req); err == nil && now == key {
			rt.cache.Add(key, a)
		}
	}
	return a, nil
}

func resultLabel(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrTimeout):
		return "timeout"
	case errors.Is(err, ErrTooManyRows), errors.Is(err, ErrTooLarge):
		return "too_large"
	}
	return "error"
}

// Invalidate applies an admin change on this replica.
func (rt *Runtime) Invalidate(inv Invalidation) {
	rt.mu.Lock()
	if inv.Member != "" {
		rt.gens[memberGen(inv.SourceID, inv.Member)]++
		rt.mu.Unlock()
		return
	}
	if inv.SQLHash != "" {
		rt.gens[inv.SourceID+"|"+inv.SQLHash]++
		rt.mu.Unlock()
		return
	}
	rt.gens[inv.SourceID]++
	delete(rt.catalogs, inv.SourceID)
	var closing Source
	if p := rt.pools[inv.SourceID]; p != nil {
		closing = rt.retireLocked(inv.SourceID, p)
	}
	rt.mu.Unlock()
	if closing != nil {
		_ = closing.Close()
	}
}

// invalidateAll is what a lost listener connection does: notifications may have been missed, so
// every answer and catalog is dropped.
func (rt *Runtime) invalidateAll() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.epoch++
	rt.catalogs = map[string]catalogEntry{}
}

// sweep closes pools nobody has used for ten minutes (design section 10.2).
func (rt *Runtime) sweep() {
	now := rt.now()
	rt.mu.Lock()
	var closing []Source
	for id, p := range rt.pools {
		if p.inFlight == 0 && now.Sub(p.lastUsed) >= poolIdle {
			if s := rt.retireLocked(id, p); s != nil {
				closing = append(closing, s)
			}
		}
	}
	rt.pruneBudgetsLocked(now)
	rt.mu.Unlock()
	closeAll(closing)
}

// counterLocked is the day's counters for req's query, made when there are none. rt.mu is held.
func (rt *Runtime) counterLocked(req RunRequest, now time.Time) *store.QueryStat {
	k := statKey{drop: req.DropID, source: req.Source.ID, hash: req.Query.SQLHash, day: now.Format("2006-01-02")}
	s := rt.counters[k]
	if s == nil {
		day, _ := time.Parse("2006-01-02", k.day)
		s = &store.QueryStat{DropID: k.drop, SourceID: k.source, SQLHash: k.hash, Day: day}
		rt.counters[k] = s
	}
	return s
}

// CountAsk adds one ask of req's query to this replica's counters, and one stopped ask when the
// ask found no connection to run on. An ask is counted apart from the run or the hit it may have
// been, which Run counts as it does for a page.
func (rt *Runtime) CountAsk(req RunRequest, stopped bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s := rt.counterLocked(req, rt.now().UTC())
	s.Asks++
	if stopped {
		s.AsksStopped++
	}
}

// count adds a run or a hit to this replica's counters.
func (rt *Runtime) count(req RunRequest, took time.Duration, hit bool, err error) {
	now := rt.now().UTC()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s := rt.counterLocked(req, now)
	if hit {
		s.CacheHits++
		return
	}
	s.Runs++
	ms := took.Milliseconds()
	s.TotalMS += ms
	s.MaxMS = max(s.MaxMS, ms)
	at := now
	s.LastRunAt = &at
	if err != nil {
		s.Errors++
		s.LastError = statError(err)
	}
}

// statError is what the Queries list shows for a failed run: the database's message, or the
// connector's own words. Never a parameter value.
func statError(err error) string {
	var se *SourceError
	if errors.As(err, &se) {
		return se.Msg
	}
	return err.Error()
}

// Flush writes the counters now; the server calls it on its way out, after the last request.
func (rt *Runtime) Flush(ctx context.Context) { rt.flush(ctx) }

// flush writes the counters in one call; on failure they stay for the next.
func (rt *Runtime) flush(ctx context.Context) {
	rt.mu.Lock()
	if len(rt.counters) == 0 {
		rt.mu.Unlock()
		return
	}
	batch := rt.counters
	rt.counters = map[statKey]*store.QueryStat{}
	rt.mu.Unlock()
	rows := make([]store.QueryStat, 0, len(batch))
	for _, s := range batch {
		rows = append(rows, *s)
	}
	if rt.stats == nil {
		return
	}
	if err := rt.stats.AddStats(ctx, rows); err != nil {
		rt.log.Warn("connector stats could not be written, keeping them for the next flush", "error", err)
		rt.mu.Lock()
		for k, s := range batch {
			if cur := rt.counters[k]; cur != nil {
				s.Runs += cur.Runs
				s.CacheHits += cur.CacheHits
				s.Asks += cur.Asks
				s.AsksStopped += cur.AsksStopped
				s.Errors += cur.Errors
				s.TotalMS += cur.TotalMS
				s.MaxMS = max(s.MaxMS, cur.MaxMS)
				if cur.LastRunAt != nil {
					s.LastRunAt = cur.LastRunAt
					if cur.LastError != "" {
						s.LastError = cur.LastError
					}
				}
			}
			rt.counters[k] = s
		}
		rt.mu.Unlock()
	}
}

// FlushLoop writes counters every 30 seconds, closes idle pools, and once a day deletes counters
// older than 90 days. It returns when ctx ends, after a last flush.
func (rt *Runtime) FlushLoop(ctx context.Context) {
	t := time.NewTicker(statsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			rt.flush(context.WithoutCancel(ctx))
			return
		case <-t.C:
			rt.flush(ctx)
			rt.sweep()
			if now := rt.now(); rt.stats != nil && now.Sub(rt.lastPrune) >= 24*time.Hour {
				rt.lastPrune = now
				if _, err := rt.stats.DeleteStatsBefore(ctx, now.Add(-statsKeep)); err != nil {
					rt.log.Warn("old connector stats could not be deleted", "error", err)
				}
			}
		}
	}
}

// Slot takes one of a source's concurrent runs for a kind that keeps no pool of its own, waiting up
// to the source's timeout: ErrBusy when none frees in time. release must follow.
func (rt *Runtime) Slot(ctx context.Context, src *store.ConnectorSource) (release func(), err error) {
	n := max(src.MaxConcurrent, 1)
	rt.mu.Lock()
	if rt.slots == nil {
		rt.slots = map[string]chan struct{}{}
	}
	key := src.ID + "|" + strconv.Itoa(n)
	ch := rt.slots[key]
	if ch == nil {
		ch = make(chan struct{}, n)
		rt.slots[key] = ch
	}
	rt.mu.Unlock()
	timer := time.NewTimer(src.Timeout)
	defer timer.Stop()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-timer.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Observe counts one run that reached its source and records its metrics, for a kind outside this
// package: what the sql kind does for itself.
func (rt *Runtime) Observe(req RunRequest, start time.Time, err error) {
	took := rt.now().Sub(start)
	rt.count(req, took, false, err)
	if rt.m != nil {
		label := resultLabel(err)
		if errors.Is(err, ErrBusy) {
			label = "busy"
		}
		rt.m.ConnectorRun(req.Source.Name, label, took)
	}
}

// Clock is the runtime's clock, for a kind that times its own runs.
func (rt *Runtime) Clock() time.Time { return rt.now() }
