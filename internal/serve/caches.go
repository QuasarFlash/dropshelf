package serve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lru"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/store"
)

// fetchTimeout bounds one shared blob fetch. A flight's fetch is detached from the request that
// started it, so it needs a deadline of its own: without one, a driver that hangs would hold every
// waiter for as long as it liked, and the request timeouts they each arrived with would mean nothing.
const fetchTimeout = 30 * time.Second

// flightContext is the context a singleflight's fetch runs on. The leader is whichever caller reached
// the flight first, and its request context belongs to that one visitor: if they hang up mid-fetch,
// running on it fails the Get with context canceled and every waiter sharing the flight gets a 503.
// Cancellation is dropped and a deadline of the flight's own put in its place. The values survive, so
// a request id still reaches the driver's logs.
func flightContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
}

// ManifestCache keeps parsed manifests keyed by deploy id. Deploys are immutable, so entries never expire.
type ManifestCache struct {
	blob      blob.Store
	manifests *lru.LRU[*sizedManifest]
	sf        singleflight.Group
	metrics   *obs.Metrics
}

type sizedManifest struct {
	m    *deploy.Manifest
	size int64
}

func NewManifestCache(b blob.Store, maxBytes int64, m *obs.Metrics) *ManifestCache {
	return &ManifestCache{blob: b, manifests: lru.New(maxBytes, func(s *sizedManifest) int64 { return s.size }), metrics: m}
}

// Get returns the deploy's manifest, loading it from the object store once for all concurrent
// callers. The returned manifest is shared by every caller and must be treated as read only.
func (c *ManifestCache) Get(ctx context.Context, dropID, deployID string) (*deploy.Manifest, error) {
	if v, ok := c.manifests.Get(deployID); ok {
		c.hit("manifest")
		return v.m, nil
	}
	c.miss("manifest")
	v, err, _ := c.sf.Do(deployID, func() (any, error) {
		// The cache is read a second time here, inside the flight, and the read above is not enough on
		// its own. A caller that misses above can be descheduled before it reaches Do; by the time it
		// arrives an earlier flight may have finished and cached the manifest, and singleflight
		// collapses only the callers that overlap one flight, so this one would start a fresh flight
		// and refetch a value the earlier flight already retained. Reading here avoids that: it is not
		// a promise of at most one fetch per key overall, since eviction or a value the byte budget
		// declines to keep still sends a later caller back to the store. The miss counted above
		// stands, since the caller did miss the cache when it looked.
		if v, ok := c.manifests.Get(deployID); ok {
			return v, nil
		}
		fctx, cancel := flightContext(ctx)
		defer cancel()
		start := time.Now()
		obj, err := c.blob.Get(fctx, deploy.ManifestKey(dropID, deployID), blob.GetOptions{})
		if c.metrics != nil {
			c.metrics.ObserveBlob("get", time.Since(start), err)
		}
		if err != nil {
			return nil, err
		}
		// A read-only body: the manifest has been read out of it and its close reports nothing about
		// the manifest.
		defer func() { _ = obj.Body.Close() }()
		body, err := io.ReadAll(obj.Body)
		if err != nil {
			return nil, err
		}
		var m deploy.Manifest
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
		sm := &sizedManifest{m: &m, size: int64(len(body))}
		c.manifests.Add(deployID, sm)
		c.report("manifest", c.manifests)
		return sm, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*sizedManifest).m, nil
}

func (c *ManifestCache) hit(name string) {
	if c.metrics != nil {
		c.metrics.CacheHit(name)
	}
}
func (c *ManifestCache) miss(name string) {
	if c.metrics != nil {
		c.metrics.CacheMiss(name)
	}
}
func (c *ManifestCache) report(name string, l *lru.LRU[*sizedManifest]) {
	if c.metrics != nil {
		b, n := l.Stats()
		c.metrics.SetCacheSize(name, b, n)
	}
}

// slugCacheMax is how many slugs the cache holds. Entries are a few hundred bytes each, so the cap is
// about memory only in the smallest way: what it really bounds is the work done under the lock that
// every request's slug lookup needs.
const slugCacheMax = 10000

// SlugCache memoises slug lookups, including not-found, for a short TTL. Infrastructure errors are not cached.
//
// The store is the LRU, with every entry counting as one: a flood of distinct slugs inside one TTL
// window evicts the coldest entries in constant time rather than growing without bound and scanning
// the whole map on each insert to find nothing expired.
type SlugCache struct {
	ttl     time.Duration
	now     func() time.Time
	lookup  func(ctx context.Context, slug string) (*store.Drop, error)
	entries *lru.LRU[slugEntry]
}

type slugEntry struct {
	drop *store.Drop
	err  error
	at   time.Time
}

func NewSlugCache(lookup func(ctx context.Context, slug string) (*store.Drop, error), ttl time.Duration, now func() time.Time) *SlugCache {
	return &SlugCache{ttl: ttl, now: now, lookup: lookup,
		entries: lru.New(slugCacheMax, func(slugEntry) int64 { return 1 })}
}

func (c *SlugCache) Get(ctx context.Context, slug string) (*store.Drop, error) {
	return c.resolve(ctx, slug, false, false)
}

// The host can reuse a negative lookup, but a positive entry on another replica
// may still point at the published version after archive. Check before any file,
// preview, platform call or conditional response is admitted.
func (c *SlugCache) resolve(ctx context.Context, slug string, fresh, recheckUnpublished bool) (*store.Drop, error) {
	now := c.now()
	if e, ok := c.entries.Get(slug); ok && now.Sub(e.at) < c.ttl {
		// A regular visit to a drop with no published version already re-reads
		// its state in nothingServing. Previews and platform calls bypass it.
		if !fresh || e.err != nil || (recheckUnpublished && e.drop.ArchivedAt == nil && e.drop.DeletedAt == nil && e.drop.CurrentDeployID == nil) {
			return e.drop, e.err
		}
	}
	drop, err := c.lookup(ctx, slug)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	// An entry found expired above is replaced here rather than deleted there: the lookup that
	// refreshes it is the only reason to have looked.
	c.entries.Add(slug, slugEntry{drop: drop, err: err, at: now})
	return drop, err
}

func (c *SlugCache) Invalidate(slug string) { c.entries.Remove(slug) }
