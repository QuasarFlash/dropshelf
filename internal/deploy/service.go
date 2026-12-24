package deploy

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/limits"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

var (
	ErrBusy      = errors.New("deploy: too many deploys in flight on this replica")
	ErrTooLarge  = errors.New("deploy: zip exceeds the size limit")
	ErrSlugTaken = errors.New("deploy: slug is taken")
	ErrPending   = errors.New("deploy: a deploy is already in progress")
	ErrDropLimit = errors.New("deploy: drop limit reached")
	// ErrByteQuota refuses an upload or a publish that would take its owner past their storage quota:
	// the bytes of their drops' current deploys plus what their uploads in flight have reserved. It is
	// never returned bare; a refusal is a *QuotaError, which carries the numbers and matches this.
	ErrByteQuota = errors.New("deploy: storage quota reached")
	ErrForbidden = errors.New("deploy: not the owner")
	// ErrDropDeleted rejects a deploy for a drop whose row has been deleted. It wraps store.ErrNotFound
	// because that is what the slug resolves to now: the row is invisible to GetBySlug and the name is
	// free again, so the not-found answer the API already gives an unknown slug, a 404, is the right one
	// here too.
	ErrDropDeleted = fmt.Errorf("deploy: drop has been deleted: %w", store.ErrNotFound)
	// ErrLeaseLost ends a run whose lease this replica could no longer renew. The deploy belongs to
	// whoever claims the lapsed lease next, so this run stops rather than finishing work it no longer
	// owns.
	ErrLeaseLost = errors.New("deploy: lease expired while the deploy was running")
	// ErrShuttingDown is the cause recorded on a deploy the process cancelled while draining. It
	// stands in for the bare context error so the row tells an operator, and the client polling it,
	// what actually happened.
	ErrShuttingDown = errors.New("deploy: server shutting down")
	// ErrDraining refuses a deploy on a replica that has begun draining. It is a sentinel of its own
	// rather than ErrBusy because the two are different facts and both end up in a log line and a
	// problem document: the slots are not full, the replica is leaving. Both answer 503 with a
	// Retry-After, because in both cases retrying is the right move and behind more than one replica
	// the retry lands somewhere that can serve it.
	ErrDraining = errors.New("deploy: this replica is shutting down")
	// ErrInvalidVisibility refuses a visibility that is not one of the three values.
	ErrInvalidVisibility = errors.New("deploy: visibility must be public, restricted or private")
	// ErrPrivateOff refuses private while the instance has not turned it on (visibility.allowPrivate).
	// It is an ErrInvalidVisibility, so every surface answers it as one, with its own sentence.
	ErrPrivateOff error = privateOff{}
	// ErrUnknownType refuses a create whose type is missing or not one of store.Types.
	ErrUnknownType = fmt.Errorf("deploy: type must be one of: %s", strings.Join(store.Types, ", "))
	// ErrTypeMismatch refuses a redeploy that names a type other than the drop's (design 2026-10-02
	// section 4.2 rule 2).
	ErrTypeMismatch = errors.New("deploy: a drop's type cannot change")
	// ErrVersionGone refuses publishing a version whose objects the reaper has purged.
	ErrVersionGone = errors.New("deploy: that version's files have been purged and it cannot be published")
	// ErrAlreadyLive refuses publishing the version that is already live.
	ErrAlreadyLive = errors.New("deploy: that version is already live")
	// ErrNotAVersion refuses publishing a deploy that is neither ready nor superseded. In practice
	// that is a failed one: a pending deploy answers ErrPending first, whatever it was asked for, and
	// a live one answers ErrAlreadyLive unless the drop points somewhere else, which is a row nothing
	// is meant to leave behind.
	ErrNotAVersion = errors.New("deploy: only a ready or superseded version can be published")
	// ErrMoved is a publish whose conditional write did not fire: another writer moved the drop or
	// the version between the read and the write. The client's move is to look again and retry.
	ErrMoved = errors.New("deploy: the drop changed while publishing, look again and retry")
	// ErrUnknownBase is a write that names, as what it was built on, something that is not a
	// finished version of the same drop (design 2026-11-11 section 6.2).
	ErrUnknownBase = errors.New("deploy: the base is not a finished version of this drop")
)

// QuotaError is a storage quota refusal with the two numbers a member needs to act on it: the quota
// that applied and how many bytes of it were already in use, which is the owner's live bytes and the
// declared totals of their uploads in flight, less the drop being replaced. errors.Is matches it
// against ErrByteQuota.
type QuotaError struct {
	Limit int64
	Used  int64
}

func (e *QuotaError) Error() string {
	return fmt.Sprintf("%s: %d of %d bytes in use", ErrByteQuota, e.Used, e.Limit)
}

func (e *QuotaError) Is(target error) bool { return target == ErrByteQuota }

// defaultRunTimeout bounds one background deploy.
const defaultRunTimeout = 15 * time.Minute

// defaultLeaseTTL matches the config default. A zero TTL would make the heartbeat's ticker interval
// zero, which panics, so Init never leaves it unset.
const defaultLeaseTTL = 2 * time.Minute

// rowTimeout bounds the row writes of the failure path and cleanupTimeout the object deletion that
// follows. Both run on a context detached from the run's own deadline: a deploy that failed because
// RunTimeout passed still has to have its row marked and its objects removed, and a cancelled context
// would skip both. They are separate budgets because the usual reason a deploy fails is the blob
// store misbehaving, and a List that hangs must not spend the row's time as well as its own.
//
// rowTimeout is granted per write and not once for the whole path, which is the same reasoning one
// step smaller. The deploy row and the drop row are written for different reasons, and a store slow
// enough to time out the first write is precisely the store the second has to survive: on a shared
// budget the slug write would be handed a context that is already done, so database/sql would return
// the deadline before the statement was sent and the name would stay taken. That is the one shape
// nothing else frees the name on, which is what makes a budget each worth its two lines.
const (
	rowTimeout     = 5 * time.Second
	cleanupTimeout = 30 * time.Second
)

// renewDivisor sets the heartbeat's interval as a fraction of the lease TTL, and with it how many
// consecutive failed renewals span a whole lease.
const renewDivisor = 4

// slugAttempts is how many generated names Create tries before giving up. Each collision means the
// generator hit one of the few thousand live slugs, so five failures in a row is a signal, not noise.
const slugAttempts = 5

// Service orchestrates spec section 9.1. Fields are set once, then Init is called.
type Service struct {
	// AllowPrivate lets a drop be made private (visibility.allowPrivate). Private is read everywhere
	// from this release; writing it waits for the operator, so no replica of the release before, which
	// reads private as restricted, meets a private row during a rolling upgrade.
	AllowPrivate            bool
	Store                   store.Store
	Blob                    blob.Store
	Uploader                *Uploader
	Limits                  Limits
	MaxZipBytes             int64
	MaxConcurrent           int
	LeaseTTL                time.Duration
	RunTimeout              time.Duration
	Retention               retention.Rules
	Slugs                   *slug.Checker
	MaxDropsPerUser         int
	ArchiveMaxAge           time.Duration
	MaxArchivedBytesPerUser int64
	// MaxLiveBytesPerUser is the instance's storage quota per member, zero meaning unlimited.
	// Package limits answers what applies to one member, starting from it.
	MaxLiveBytesPerUser int64
	// PendingWait is how long a commit waits for its drop's pending slot; zero is ten seconds.
	PendingWait time.Duration
	SpoolDir    string
	Now         func() time.Time
	Log         *slog.Logger
	Metrics     *obs.Metrics
	OnChange    func(slug string)
	// OnServingChange, when set, is told after a version of a drop starts serving: a deploy going
	// live or a kept version published, so its queries are re-checked (grants addendum 5).
	OnServingChange func(dropID string)
	// Queries checks and records a version's _dropshelf/queries.yaml (connectors design 2026-10-26
	// section 8.3). Nil refuses the file: connectors are off on this instance.
	Queries QueryChecker

	// sem and wg are the run lifecycle. Both are only ever entered through admit, under mu, which is
	// what lets Shutdown close admission and then wait without racing a registration.
	sem chan struct{}
	wg  sync.WaitGroup

	mu        sync.Mutex
	cancels   map[string]context.CancelFunc // running deploys by id, so Shutdown can end them
	draining  bool                          // set by Shutdown before it waits; no further run is admitted
	cancelled bool                          // set by Shutdown once its budget is spent; a run that registers afterwards is cancelled at once
}

// Init allocates the concurrency semaphore and fills defaults.
func (s *Service) Init() {
	if s.MaxConcurrent <= 0 {
		s.MaxConcurrent = 1
	}
	s.sem = make(chan struct{}, s.MaxConcurrent)
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.RunTimeout == 0 {
		s.RunTimeout = defaultRunTimeout
	}
	if s.LeaseTTL <= 0 {
		s.LeaseTTL = defaultLeaseTTL
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
}

type Request struct {
	Principal  auth.Principal
	Slug       string
	Type       string // a drop type, required on Create; on Redeploy empty or the drop's own
	Retention  string
	Visibility string // empty means public
	// Name is the drop's name on Create: nil takes the page's title when the version goes live, a
	// pointer to "" is "none" and keeps the page's title out (design 2026-10-18 section 2). Redeploy
	// ignores it: a drop keeps its name across versions.
	Name          *string
	Draft         bool // publish=false on the wire: finish as ready, do not go live
	Body          io.Reader
	ContentLength int64
	Source        string
	// Note is one line on what the version changes; CheckNote's rules (design 2026-11-11 section 6.10).
	Note string
	// Base is the version this one was built on, by id; Redeploy only (design 2026-11-11 section 6.2).
	Base string
}

type Result struct {
	Drop   *store.Drop
	Deploy *store.Deploy
	// Queries is the version's queries and their approvals; empty without a queries file.
	Queries []connector.QueryState
	// For a committed plan: how many files its writer sent (inline or after the plan) and how many
	// are copied from kept versions, and whether the plan created the drop.
	Sent, Copied int
	New          bool
}

// QueryChecker is what a deploy asks about a version's queries. connector.Checker implements it.
type QueryChecker interface {
	// Check parses and checks a queries file for a deploy by p to a drop with this visibility; dropID
	// is "" for a new drop. A refusal is a *connector.CheckError, which the deploy answers as a
	// ValidationError.
	Check(ctx context.Context, p auth.Principal, dropID, visibility string, file []byte) ([]connector.CheckedQuery, error)
	// Record stores the version's queries and creates the approvals they lack, inside the deploy's
	// transaction; by is the deployer.
	Record(ctx context.Context, tx store.Store, dropID, deployID, by string, qs []connector.CheckedQuery, now time.Time) ([]connector.QueryState, error)
	// Carry gives a new version the queries of the version it is built on, unchanged, inside the
	// deploy's transaction, and answers their states. Nothing is checked again: the rows keep the
	// grants they were deployed under (design 2026-11-11 section 6.4).
	Carry(ctx context.Context, tx store.Store, dropID, deployID string, rows []store.DropQuery, now time.Time) ([]connector.QueryState, error)
	// PublishAllowed refuses publishing a version that runs a query under a restricted-only grant
	// while the drop is visible to everyone.
	PublishAllowed(ctx context.Context, drop *store.Drop, deployID string) error
}

// queriesFor decides what a version's queries file means. A version without one has no queries.
// One whose file is byte for byte the file of base, the version it is built on, carries base's
// queries as they are, checked nothing (carried is non-nil, possibly empty). Any other is checked in
// full as p (design 2026-11-11 section 6.4).
func (s *Service) queriesFor(ctx context.Context, t Tree, insp *Inspection, p auth.Principal, drop *store.Drop, base *store.Deploy, visibility string) (checked []connector.CheckedQuery, carried []store.DropQuery, err error) {
	if !insp.HasQueries {
		return nil, nil, nil
	}
	if s.Queries == nil {
		return nil, nil, invalid("%s declares queries, but connectors are off on this instance; remove the file or ask an admin", connector.QueriesPath)
	}
	file, err := readQueries(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	if drop != nil && base != nil {
		m, err := ReadManifest(ctx, s.Blob, drop.ID, base.ID)
		if err != nil && !errors.Is(err, blob.ErrNotFound) {
			return nil, nil, err
		}
		if err == nil {
			sum := sha256.Sum256(file)
			if fe, ok := m.Files[connector.QueriesPath]; ok && fe.SHA256 == hex.EncodeToString(sum[:]) {
				rows, err := s.Store.Connectors().DeployQueries(ctx, base.ID)
				if err != nil {
					return nil, nil, err
				}
				if rows == nil {
					rows = []store.DropQuery{}
				}
				return nil, rows, nil
			}
		}
	}
	dropID := ""
	if drop != nil {
		dropID = drop.ID
	}
	qs, err := s.Queries.Check(ctx, p, dropID, visibility, file)
	var ce *connector.CheckError
	if errors.As(err, &ce) {
		return nil, nil, &ValidationError{Msg: ce.Msg}
	}
	return qs, nil, err
}

// resolveBase is the version a write names as what it was built on: a finished version (ready, live
// or superseded) of this drop, whether or not its files are still kept.
func (s *Service) resolveBase(ctx context.Context, drop *store.Drop, id string) (*store.Deploy, error) {
	d, err := s.Store.Deploys().Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnknownBase
	}
	if err != nil {
		return nil, err
	}
	if d.DropID != drop.ID || (d.Status != store.DeployReady && d.Status != store.DeployLive && d.Status != store.DeploySuperseded) {
		return nil, ErrUnknownBase
	}
	return d, nil
}

// readQueries reads the version's queries file, refusing one over the size the connectors allow.
func readQueries(ctx context.Context, t Tree) ([]byte, error) {
	rc, err := t.Open(ctx, connector.QueriesPath)
	if err != nil {
		return nil, invalid("%s could not be read: %v", connector.QueriesPath, err)
	}
	defer func() { _ = rc.Close() }()
	file, err := io.ReadAll(io.LimitReader(rc, connector.MaxQueriesBytes+1))
	if err != nil {
		return nil, invalid("%s could not be read: %v", connector.QueriesPath, err)
	}
	if len(file) > connector.MaxQueriesBytes {
		return nil, invalid("%s is larger than 256 KiB", connector.QueriesPath)
	}
	return file, nil
}

// recordQueries stores a new version's queries inside its transaction: the checked ones through
// Record, or the carried ones through Carry.
func (s *Service) recordQueries(ctx context.Context, tx store.Store, dropID, deployID, by string, checked []connector.CheckedQuery, carried []store.DropQuery, now time.Time) ([]connector.QueryState, error) {
	switch {
	case len(checked) > 0:
		return s.Queries.Record(ctx, tx, dropID, deployID, by, checked, now)
	case carried != nil:
		return s.Queries.Carry(ctx, tx, dropID, deployID, carried, now)
	}
	return nil, nil
}

// Wait blocks until every admitted deploy is over: the background runs, and any request that has
// been admitted but has not launched its run yet.
func (s *Service) Wait() { s.wg.Wait() }

// track registers a run's cancel. A run admitted before the drain began can still reach this after
// Shutdown has swept the map, because admit registers the run and the goroutine that registers its
// cancel starts a moment later, so it is cancelled here rather than left to upload into a process
// that is leaving.
func (s *Service) track(id string, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelled {
		cancel()
		return
	}
	if s.cancels == nil {
		s.cancels = map[string]context.CancelFunc{}
	}
	s.cancels[id] = cancel
}

func (s *Service) untrack(id string) {
	s.mu.Lock()
	delete(s.cancels, id)
	s.mu.Unlock()
}

// Shutdown closes admission, waits for the background runs until ctx is done, then cancels the ones
// still running. A cancelled run's Upload returns a context error, which run records through fail:
// the row says the server was shutting down, the objects are removed and a first deploy frees its
// slug, so nothing is left for the janitor to guess about. It returns once every run has finished
// either way.
//
// What it waits on is admission, which a Create or Redeploy takes before it reads a body, so a
// request still spooling one holds it too. Cancelling that is not this method's to do: the request
// belongs to a handler, and only the listener that owns the handler can end it. The caller drains its
// listeners alongside this and joins the handlers before it joins this, which is what bounds the
// wait; ctx bounds only the runs.
func (s *Service) Shutdown(ctx context.Context) {
	// Admission closes first, under the mutex that also guards the WaitGroup's Add. sync.WaitGroup
	// forbids an Add that takes the counter off zero while a Wait is in progress, and this Wait runs
	// while the listeners are still draining, so an upload request can still reach Create. Refusing
	// it here is what makes that misuse unreachable by construction rather than unlikely by timing:
	// once draining is set no Add can follow, so the Wait below has nothing left to race.
	s.mu.Lock()
	s.draining = true
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		// Every admitted run has finished and no further one can be admitted, so there is nothing
		// left to cancel.
		return
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.cancelled = true
	for _, cancel := range s.cancels {
		cancel()
	}
	s.mu.Unlock()
	<-done
}

// admit reserves one of this replica's concurrent deploy slots and registers the run with the
// WaitGroup, both under the lifecycle mutex, so that a caller which reaches launch is already
// accounted for in what Shutdown waits on. A replica that has begun draining admits nothing: see
// Shutdown for why the refusal, rather than another wait, is what keeps the WaitGroup honest.
func (s *Service) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return ErrDraining
	}
	select {
	case s.sem <- struct{}{}:
	default:
		return ErrBusy
	}
	s.wg.Add(1)
	return nil
}

// release returns what admit reserved, either because the request never reached launch or because
// the run it started is over. The WaitGroup drops last, so a deploy that still holds a slot is
// always still counted in what Shutdown waits on.
func (s *Service) release() {
	<-s.sem
	s.wg.Done()
}

// spool copies the body to a temp file under MaxZipBytes, checks its central directory against the
// record ceiling MaxFiles implies, and only then opens it as a zip. The order is the point:
// zip.NewReader materialises a *zip.File for every directory record before any of Inspect's limits
// can apply, so without the pre-check the byte cap on the body would be the only thing standing
// between a crafted upload and hundreds of megabytes of heap. MaxFiles itself is still Inspect's to
// enforce, on the entries that survive its filtering.
func (s *Service) spool(req Request) (*os.File, *zip.Reader, error) {
	if req.ContentLength > s.MaxZipBytes {
		return nil, nil, ErrTooLarge
	}
	f, err := os.CreateTemp(s.SpoolDir, "zip-*")
	if err != nil {
		return nil, nil, err
	}
	n, err := io.Copy(f, io.LimitReader(req.Body, s.MaxZipBytes+1))
	if err != nil {
		discard(f)
		return nil, nil, fmt.Errorf("deploy: read body: %w", err)
	}
	if n > s.MaxZipBytes {
		discard(f)
		return nil, nil, ErrTooLarge
	}
	if err := checkDirectoryCount(f, n, s.Limits.MaxFiles); err != nil {
		discard(f)
		return nil, nil, err
	}
	zr, err := zip.NewReader(f, n)
	if err != nil {
		discard(f)
		return nil, nil, invalid("body is not a valid zip archive")
	}
	return f, zr, nil
}

// discard closes and removes a spool file whose deploy never started.
func discard(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

// prepare is the part of Create and Redeploy that turns a request body into an inspected archive.
func (s *Service) prepare(req Request) (*os.File, Tree, *Inspection, error) {
	f, zr, err := s.spool(req)
	if err != nil {
		return nil, nil, nil, err
	}
	t, err := ZipTree(zr, s.Limits)
	if err != nil {
		discard(f)
		return nil, nil, nil, err
	}
	insp, err := InspectTree(t, s.Limits)
	if err != nil {
		discard(f)
		return nil, nil, nil, err
	}
	return f, t, insp, nil
}

// Create validates, spools, inspects and records a new drop plus its pending deploy, then runs the
// upload in the background. Errors before the return leave no rows behind.
func (s *Service) Create(ctx context.Context, req Request) (*Result, error) {
	// A drop's first version is built on nothing (design 2026-11-11 section 6.2).
	req.Base = ""
	note, err := CheckNote(req.Note)
	if err != nil {
		return nil, err
	}
	req.Note = note
	if err := s.admit(); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.release()
		}
	}()
	policy, err := s.Retention.Parse(req.Retention)
	if err != nil {
		return nil, err
	}
	if !store.ValidType(req.Type) {
		return nil, ErrUnknownType
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = store.VisibilityPublic
	}
	if err := s.CheckVisibility(visibility); err != nil {
		return nil, err
	}
	name := req.Slug
	if name != "" {
		if err := s.Slugs.Check(name); err != nil {
			return nil, err
		}
		if _, err := s.Store.Drops().Reserved(ctx, name); err == nil {
			return nil, ErrSlugTaken
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	// Before the body is read the declared total is not known, so this pre-flight refuses only what
	// is already refused whatever the zip holds: the drop cap, and a quota with nothing left.
	if _, err := s.checkLimits(ctx, s.Store, req.Principal, charge{ownerID: req.Principal.UserID, countBytes: !req.Draft}, false); err != nil {
		return nil, err
	}
	f, t, insp, err := s.prepare(req)
	if err != nil {
		return nil, err
	}
	c := charge{ownerID: req.Principal.UserID, bytes: insp.TotalDeclared, countBytes: !req.Draft}
	if _, err := s.checkLimits(ctx, s.Store, req.Principal, c, false); err != nil {
		discard(f)
		return nil, err
	}
	queries, carried, err := s.queriesFor(ctx, t, insp, req.Principal, nil, nil, visibility)
	if err != nil {
		discard(f)
		return nil, err
	}

	now := s.Now()
	drop := &store.Drop{Type: req.Type, ID: ulid.Make().String(), OwnerID: req.Principal.UserID, Visibility: visibility, RetentionDays: policy.Days,
		ExpiresAt: policy.ExpiresAt(now), CreatedAt: now, UpdatedAt: now, Name: req.Name}
	dep := s.pendingDeploy(drop.ID, req, insp, now)

	var budget int64
	var states []connector.QueryState
	err = s.Store.Tx(ctx, func(tx store.Store) error {
		// The pre-flight checks above are a courtesy that rejects without writing anything. This one is
		// the rule, and what makes it one is the owner lock it takes rather than the transaction it
		// runs in: a plain COUNT or SUM under READ COMMITTED cannot see another request's uncommitted
		// insert, so counting and inserting in one transaction let two concurrent requests both see
		// room for the last drop, or the last bytes, and both commit. store.DropRepo.LockOwner says
		// the rest.
		var err error
		if budget, err = s.checkLimits(ctx, tx, req.Principal, c, true); err != nil {
			return err
		}
		if err := insertDrop(ctx, tx, drop, name); err != nil {
			return err
		}
		if err := tx.Deploys().Create(ctx, dep); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return ErrPending
			}
			return err
		}
		if states, err = s.recordQueries(ctx, tx, drop.ID, dep.ID, req.Principal.UserID, queries, carried, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		discard(f)
		return nil, err
	}
	ok = true
	s.launch(*drop, *dep, f, t, insp, true, req.Draft, budget)
	return &Result{Drop: drop, Deploy: dep, Queries: states}, nil
}

// insertDrop inserts drop under name, or under a generated name when name is empty, retrying a
// generated name that is taken. A taken name the caller chose is ErrSlugTaken.
func insertDrop(ctx context.Context, tx store.Store, drop *store.Drop, name string) error {
	created := false
	for attempt := 0; attempt < slugAttempts; attempt++ {
		drop.Slug = name
		if drop.Slug == "" {
			drop.Slug = slug.Generate(rand.Reader)
		}
		// The insert runs inside a savepoint, because on Postgres a failed statement aborts the
		// transaction around it: without a boundary to roll back to, every attempt after the
		// first fails with "current transaction is aborted" rather than taking the free name it
		// just generated, and the whole retry is dead code on that driver. That is a plain
		// functional bug rather than a race, and it was invisible because the only driver any
		// suite exercised was the one where a failed statement leaves the transaction usable.
		err := tx.Savepoint(ctx, func(sp store.Store) error { return sp.Drops().Create(ctx, drop) })
		if err == nil {
			created = true
			break
		}
		if !errors.Is(err, store.ErrConflict) {
			return err
		}
		if name != "" {
			return ErrSlugTaken
		}
	}
	if !created {
		return fmt.Errorf("deploy: no free generated slug after %d attempts", slugAttempts)
	}
	return nil
}

// pendingDeploy is the row Create and Redeploy insert. A publishing upload reserves its declared
// total against its owner's storage quota until its flip makes those bytes the current deploy's; a
// draft makes nothing live, so it reserves nothing (design 2026-09-25 section 6.3).
func (s *Service) pendingDeploy(dropID string, req Request, insp *Inspection, now time.Time) *store.Deploy {
	lease := now.Add(s.LeaseTTL)
	dep := &store.Deploy{ID: ulid.Make().String(), DropID: dropID, Status: store.DeployPending, Source: req.Source,
		CreatedBy: req.Principal.UserID, CreatedAt: now, LeaseUntil: &lease, Note: req.Note}
	if req.Base != "" {
		base := req.Base
		dep.BaseID = &base
	}
	if !req.Draft {
		dep.ReservedBytes = insp.TotalDeclared
	}
	return dep
}

// CheckVisibility is the one validation every surface runs on a visibility it was given: one of
// the three values, and private only while the instance allows it.
func (s *Service) CheckVisibility(v string) error {
	if err := CheckVisibility(v); err != nil {
		return err
	}
	if v == store.VisibilityPrivate && !s.AllowPrivate {
		return ErrPrivateOff
	}
	return nil
}

// CheckVisibility says whether v is one of the three values.
func CheckVisibility(v string) error {
	if !store.ValidVisibility(v) {
		return ErrInvalidVisibility
	}
	return nil
}

// Redeploy records a pending deploy for an existing drop and runs it in the background.
func (s *Service) Redeploy(ctx context.Context, drop *store.Drop, req Request) (*Result, error) {
	note, err := CheckNote(req.Note)
	if err != nil {
		return nil, err
	}
	req.Note = note
	can, err := access.CanEdit(ctx, s.Store.Grants(), req.Principal, drop)
	if err != nil {
		return nil, err
	}
	if !can {
		return nil, ErrForbidden
	}
	if req.Type != "" && !store.ValidType(req.Type) {
		return nil, ErrUnknownType
	}
	if req.Type != "" && req.Type != drop.Type {
		return nil, ErrTypeMismatch
	}
	if err := s.admit(); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.release()
		}
	}()
	// The caller's copy of the drop says nothing about a delete that landed after it read the row, and
	// callers do hold old copies: the drop host resolves through a five second slug cache. So the row
	// is re-read rather than trusted, before the body is, and a drop that is gone is refused here.
	if err := s.requireLive(ctx, drop.ID); err != nil {
		return nil, err
	}
	// The same two checks Create makes, against the drop's owner rather than the caller, which for
	// anyone but an admin is the same member. There is no drop count here, because the drop exists;
	// the drop's own current bytes are not counted against it, because the new version replaces them.
	c := charge{ownerID: drop.OwnerID, dropID: drop.ID, countBytes: !req.Draft}
	if _, err := s.checkLimits(ctx, s.Store, req.Principal, c, false); err != nil {
		return nil, err
	}
	// What the new version is built on is settled before its body is read. A write that names none
	// is recorded as built on the version live as it arrives, the one its writer saw (design
	// 2026-11-11 section 6.9); a drop with none then has no base, and a publish landing while the
	// body arrives holds this version rather than putting it over one its writer never saw.
	var base *store.Deploy
	if req.Base != "" {
		if base, err = s.resolveBase(ctx, drop, req.Base); err != nil {
			return nil, err
		}
	} else {
		fresh, err := s.Store.Drops().Get(ctx, drop.ID)
		if err != nil {
			return nil, err
		}
		if fresh.CurrentDeployID != nil {
			if base, err = s.Store.Deploys().Get(ctx, *fresh.CurrentDeployID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if base != nil {
				req.Base = base.ID
			}
		}
	}
	f, t, insp, err := s.prepare(req)
	if err != nil {
		return nil, err
	}
	c.bytes = insp.TotalDeclared
	if _, err := s.checkLimits(ctx, s.Store, req.Principal, c, false); err != nil {
		discard(f)
		return nil, err
	}
	queries, carried, err := s.queriesFor(ctx, t, insp, req.Principal, drop, base, drop.Visibility)
	if err != nil {
		discard(f)
		return nil, err
	}
	now := s.Now()
	dep := s.pendingDeploy(drop.ID, req, insp, now)
	// The insert runs in a transaction for the owner lock alone: the quota check has to exclude
	// another request's for as long as it takes this one to write the reservation it admitted.
	var budget int64
	var states []connector.QueryState
	err = s.Store.Tx(ctx, func(tx store.Store) error {
		var err error
		if budget, err = s.checkLimits(ctx, tx, req.Principal, c, true); err != nil {
			return err
		}
		if err := checkUploadGeneration(ctx, tx, drop); err != nil {
			return err
		}
		if err := tx.Deploys().Create(ctx, dep); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return ErrPending
			}
			return err
		}
		if states, err = s.recordQueries(ctx, tx, drop.ID, dep.ID, req.Principal.UserID, queries, carried, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		discard(f)
		return nil, err
	}
	ok = true
	s.launch(*drop, *dep, f, t, insp, false, req.Draft, budget)
	return &Result{Drop: drop, Deploy: dep, Queries: states}, nil
}

// requireLive reads the drop row and rejects a deploy for one that is gone. A soft-deleted row and a
// row the reaper has already removed are the same answer: the slug no longer names a drop, and objects
// written under its prefix from here on would be left with nothing to claim them by. The reaper covers
// the other side of the same race, refusing to purge a drop whose deploy is still in flight.
func (s *Service) requireLive(ctx context.Context, dropID string) error {
	cur, err := s.Store.Drops().Get(ctx, dropID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrDropDeleted
	}
	if err != nil {
		return err
	}
	if cur.DeletedAt != nil || cur.ArchivedAt != nil {
		return ErrDropDeleted
	}
	return nil
}

// charge is what one request would add to its owner's totals, and what checkLimits decides on.
type charge struct {
	// ownerID is whose caps apply: the drop's owner, which for a new drop is the caller.
	ownerID string
	// dropID is the existing drop the request writes to, empty for a new one. A new drop counts
	// against the drop cap. An existing one does not, and its own bytes, current or reserved, are
	// not counted against it, because the new version replaces them.
	dropID string
	// bytes is the declared total the request would make live, and countBytes says whether it
	// counts at all: a draft makes nothing live, so it is never charged to the storage quota. Its
	// publish is.
	bytes      int64
	countBytes bool
}

// effectiveLimits is the member's two caps, as package limits answers them from the instance's. A
// zero means unlimited.
func (s *Service) effectiveLimits(ctx context.Context, st store.Store, userID string) (maxDrops int, maxLive int64, err error) {
	m, err := limits.ForMember(ctx, st, userID, limits.Member{MaxDrops: s.MaxDropsPerUser, MaxLiveBytes: s.MaxLiveBytesPerUser})
	if err != nil {
		return 0, 0, err
	}
	return m.MaxDrops, m.MaxLiveBytes, nil
}

// checkLimits refuses a request that would take an owner past their drop cap or their storage
// quota, and returns the byte budget the upload may use, which bounds the running total during
// inflation (Limits.QuotaBytes), or 0 for no bound. Admins are exempt from both.
//
// The used figure is the owner's live bytes plus the reservations of their uploads in flight, read
// in one statement: store.DropRepo.SumUsedBytesByOwner says why one and not two.
//
// serialise says whether to lock the owner first, and it is the difference between the rule and a
// courtesy. Inside the transaction that also inserts the drop or the pending deploy it is set, so
// this owner's count-and-create and sum-and-reserve are exclusive against another request's for the
// rest of that transaction. The pre-flight calls outside a transaction pass false, both because a
// lock there would be released before the insert it is meant to cover and because the store refuses
// to take one outside a transaction at all.
//
// The lock comes before the limits are read, and it is taken whatever they turn out to be, unlimited
// included. A writer of a member's stored limits takes the same lock, and a limit read before the
// lock is the one committed before a change that may be holding it: under Postgres READ COMMITTED the
// check would wait for the change to commit and then decide on the figure it replaced, and a limit
// that read as unlimited would not wait at all. So a publish on an instance with no quota takes the
// owner lock too, which costs one member's concurrent publishes a short wait each.
func (s *Service) checkLimits(ctx context.Context, st store.Store, p auth.Principal, c charge, serialise bool) (budget int64, err error) {
	if p.Admin {
		return 0, nil
	}
	if serialise {
		if err := st.Drops().LockOwner(ctx, c.ownerID); err != nil {
			return 0, err
		}
	}
	maxDrops, maxLive, err := s.effectiveLimits(ctx, st, c.ownerID)
	if err != nil {
		return 0, err
	}
	countDrops := maxDrops > 0 && c.dropID == ""
	countBytes := maxLive > 0 && c.countBytes
	if !countDrops && !countBytes {
		return 0, nil
	}
	if countDrops {
		n, err := st.Drops().CountLiveByOwner(ctx, c.ownerID)
		if err != nil {
			return 0, err
		}
		if n >= maxDrops {
			return 0, ErrDropLimit
		}
	}
	if !countBytes {
		return 0, nil
	}
	used, err := st.Drops().SumUsedBytesByOwner(ctx, c.ownerID, c.dropID)
	if err != nil {
		return 0, err
	}
	// Written as a subtraction so that no sum can overflow: both figures are at most maxLive here.
	if used >= maxLive || c.bytes > maxLive-used {
		return 0, &QuotaError{Limit: maxLive, Used: used}
	}
	return maxLive - used, nil
}

// CanCreate is Create's pre-flight drop cap, for a caller that wants to refuse before any bytes are
// sent: an upload ticket for a new drop. It reads the limits unlocked, as Create's own pre-flight
// does, so it can only refuse early; Create still decides when the upload arrives. A draft counts no
// bytes, so the storage quota is not part of it.
func (s *Service) CanCreate(ctx context.Context, p auth.Principal) error {
	_, err := s.checkLimits(ctx, s.Store, p, charge{ownerID: p.UserID}, false)
	return err
}

// launch starts the background run. It is handed copies of the two rows rather than the pointers the
// caller gets back in the Result, so nothing the run writes can race a handler still rendering them.
// The run is already registered with the WaitGroup, by admit; there is no Add here, because an Add
// this late could not be told apart from one racing Shutdown's Wait.
func (s *Service) launch(drop store.Drop, dep store.Deploy, f *os.File, t Tree, insp *Inspection, isNew, draft bool, budget int64) {
	if s.Metrics != nil {
		s.Metrics.DeployStarted()
	}
	go func() {
		defer s.release()
		// The upload has finished reading the spooled zip by the time these run, and nothing is
		// waiting on this goroutine's outcome, so a failed removal or close has nowhere to be
		// reported. The spool directory is emptied at startup, which bounds the leak.
		defer func() { _ = os.Remove(f.Name()) }()
		defer func() { _ = f.Close() }()
		s.run(drop, dep, func(ctx context.Context, limits Limits) (*Manifest, error) {
			return s.Uploader.Upload(ctx, t, insp, drop.ID, dep.ID, limits)
		}, isNew, draft, budget)
	}()
}

// assembler writes a version's objects and manifest under its prefix: the upload of a zip, or the
// copies and inspection of a committed plan.
type assembler func(ctx context.Context, limits Limits) (*Manifest, error)

func (s *Service) run(drop store.Drop, dep store.Deploy, assemble assembler, isNew, draft bool, budget int64) {
	start := s.Now()
	ctx, cancel := context.WithTimeout(context.Background(), s.RunTimeout)
	defer cancel()
	s.track(dep.ID, cancel)
	defer s.untrack(dep.ID)
	log := s.Log.With("drop", drop.Slug, "deploy", dep.ID)

	stopHeartbeat := s.heartbeat(ctx, cancel, dep.ID)
	limits := s.Limits
	limits.QuotaBytes = budget
	m, err := assemble(ctx, limits)
	// The lease vouches for work in progress, so it stops before the flip decides the outcome and
	// long before this function can return: no renewal outlives the goroutine doing the uploading.
	if lostLease := stopHeartbeat(); lostLease {
		// Whatever the upload reported, the reason this run is over is the lease. Reaching the flip
		// with a lapsed lease is what would let a stale write turn a live deploy back into a failed
		// one, so the outcome is decided here instead.
		err = ErrLeaseLost
	} else if err == nil {
		err = s.flip(ctx, drop.ID, dep.ID, m, draft)
	}
	if err != nil && errors.Is(err, context.Canceled) {
		// Only Shutdown cancels a run's context, so a bare "context canceled" in the row would name
		// the mechanism rather than the reason. The run's own budget arrives as DeadlineExceeded and
		// is left as it is.
		err = ErrShuttingDown
	}
	status := store.DeployLive
	if draft {
		status = store.DeployReady
	}
	var need *NeedError
	if errors.As(err, &need) {
		// A copy's source went while the run copied: the plan is open again, asking for those
		// files (design 2026-11-11 section 6.5). Nothing failed.
		if rerr := s.reopen(context.WithoutCancel(ctx), dep.ID, need.Paths); rerr == nil {
			log.Info("plan reopened: copy sources were pruned", "need", need.Paths)
			if s.OnChange != nil {
				s.OnChange(drop.Slug)
			}
			return
		} else {
			err = fmt.Errorf("%w; and the plan could not be reopened: %v", err, rerr)
		}
	}
	if err != nil {
		status = store.DeployFailed
		s.fail(context.WithoutCancel(ctx), drop.ID, dep.ID, isNew, err)
		log.Warn("deploy failed", "error", err)
	} else {
		log.Info("deploy finished", "files", m.FileCount, "bytes", m.TotalBytes, "draft", draft)
	}
	if s.OnChange != nil {
		s.OnChange(drop.Slug)
	}
	// A draft serves too, on its preview address (grants addendum 3), so ready is told as live is.
	if (status == store.DeployLive || status == store.DeployReady) && s.OnServingChange != nil {
		s.OnServingChange(drop.ID)
	}
	if s.Metrics != nil {
		s.Metrics.DeployFinished(string(status), dep.Source, s.Now().Sub(start))
	}
}

// heartbeat renews the lease every LeaseTTL/renewDivisor until the returned func is called. That func
// waits for the goroutine to be gone before it returns, so a renewal can never land after the work is
// over, and reports whether the lease was lost.
//
// A lease that cannot be renewed is a lease this replica no longer holds. Once consecutive failures
// have spanned the whole TTL the janitor is free to claim the deploy, so abandon is called and the
// run stops rather than uploading on into a race for the drop pointer. Any success resets the count:
// what matters is an unbroken run of failures, not their total.
func (s *Service) heartbeat(ctx context.Context, abandon context.CancelFunc, deployID string) func() bool {
	hctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	interval := s.LeaseTTL / renewDivisor
	attempts := int(s.LeaseTTL / interval)
	lost := false
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		failures := 0
		for {
			select {
			case <-hctx.Done():
				return
			case <-t.C:
				err := s.Store.Deploys().RenewLease(hctx, deployID, s.Now().Add(s.LeaseTTL))
				if err == nil {
					failures = 0
					continue
				}
				if hctx.Err() != nil {
					return // the run is already over; a cancelled renewal says nothing about the lease
				}
				failures++
				s.Log.Warn("lease renewal failed", "deploy", deployID, "consecutive", failures, "error", err)
				if failures >= attempts {
					s.Log.Error("lease can no longer be renewed, abandoning the deploy", "deploy", deployID)
					lost = true
					abandon()
					return
				}
			}
		}
	}()
	// lost is written before done is closed and read after it, so the channel orders the two.
	return func() bool { cancel(); <-done; return lost }
}

// flip is spec 9.1 step 9, with one branch for a draft (design 2026-09-14 section 6.2): the deploy
// row is finished as ready and the drop row is not touched at all, no pointer, no retention reset.
// The publishing branch is swap, which Publish shares.
//
// The order every writer that touches both rows keeps is set here and it is why this takes no locked
// re-read of the drop at the top: the deploy row comes before the drop row. This does, the janitor's
// failAbandoned does, and the reaper's whole-drop purge does. Reversing it would put a flip and a
// janitor pass in a deadlock Postgres would have to break.
func (s *Service) flip(ctx context.Context, dropID, deployID string, m *Manifest, draft bool) error {
	now := s.Now()
	held := false
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		cur, err := tx.Drops().Get(ctx, dropID)
		if err != nil {
			return err
		}
		if cur.DeletedAt != nil || cur.ArchivedAt != nil {
			return errors.New("drop was deleted while the deploy was running")
		}
		// The row is re-read rather than trusted from memory: a lapsed lease lets the reaper mark this
		// deploy failed and start removing its objects, and flipping a drop onto that deploy would
		// point it at a prefix being emptied.
		dep, err := tx.Deploys().Get(ctx, deployID)
		if err != nil {
			return err
		}
		if dep.Status != store.DeployPending {
			return fmt.Errorf("deploy is no longer pending, its lease lapsed and it was marked %s", dep.Status)
		}
		dep.FileCount = m.FileCount
		dep.TotalBytes = m.TotalBytes
		dep.FinishedAt = &now
		dep.LeaseUntil = nil
		if draft {
			dep.Status = store.DeployReady
			// The status the re-read above returned is checked by the statement that writes, for the
			// reason the publishing branch checks it: this read takes no row lock on Postgres, so the
			// janitor can fail and purge this deploy after it, and an unconditional write would hand a
			// ready version back to a drop whose objects are being emptied.
			fired, err := tx.Deploys().Transition(ctx, dep, store.DeployPending)
			if err != nil {
				return err
			}
			if !fired {
				return errors.New("deploy is no longer pending, its lease lapsed and the janitor failed it while this upload was finishing")
			}
			return nil
		}
		// The visibility rule again, now: the drop may have been made public while this upload ran
		// (connectors design 2026-10-26 section 6.2).
		if s.Queries != nil {
			var ce *connector.CheckError
			if err := s.Queries.PublishAllowed(ctx, cur, dep.ID); errors.As(err, &ce) {
				return errors.New(ce.Msg)
			} else if err != nil {
				return err
			}
		}
		err = s.swap(ctx, tx, cur, dep, store.DeployPending, false, false, now)
		// A version asked to go live goes live only on the version it was started from; otherwise it
		// is kept, as a draft, saying what held it (design 2026-11-11 section 6.3). swap refused it
		// before writing anything.
		var moved *LiveMovedError
		if errors.As(err, &moved) {
			dep.Status = store.DeployReady
			dep.HeldBy = &moved.Live.ID
			fired, err := tx.Deploys().Transition(ctx, dep, store.DeployPending)
			if err != nil {
				return err
			}
			if !fired {
				return errors.New("deploy is no longer pending, its lease lapsed and the janitor failed it while this upload was finishing")
			}
			held = true
			return nil
		}
		if errors.Is(err, ErrMoved) {
			// Either this deploy is no longer pending, its lease having lapsed and the janitor having
			// failed it while this flip was committing, or the deploy this was superseding stopped
			// being live under it, which is a publish that got in first. Both end the flip the same
			// way, and both are a failure this run records rather than a second live deploy.
			return errors.New("the drop moved while this flip was committing: this deploy is no longer pending, or another writer published first")
		}
		return err
	})
	if err != nil || draft || held {
		return err
	}
	// The version is live: it names a drop nobody has named (design 2026-10-18 section 2). The fill
	// is its own write after the commit, as on Publish: a name is not worth failing a go-live over.
	s.fillName(ctx, dropID, deployID, m.Title, m.Description, now)
	return nil
}

// swap is the pointer swap a publishing flip and Publish share: the live deploy becomes superseded,
// target becomes live, the drop points at target, and the retention window is recomputed from a
// read made after the pointer write. Every status write is conditional, from being the status the
// caller read; a write that does not fire is ErrMoved. store.DropRepo.SetCurrentDeploy says why the
// retention read has to follow the pointer write.
//
// The long version of that last sentence, because it is the finding this shape came from. Every
// write here names its own columns, and none of them carries a value a caller read earlier. That is
// what internal/serve's pairing of a deploy read with a row read rests on. It used to be a whole-row
// write from a copy re-read inside this transaction, on the reasoning that the re-read was enough;
// it was not, because a re-read under Postgres READ COMMITTED takes no row lock, and a retention
// change committing in the gap was written back over. A user was told a retention change had
// succeeded and the drop expired on the schedule they had removed. So the pointer goes through
// SetCurrentDeploy, and the expiry window is recomputed from a read made after that write rather
// than before it: that statement takes the row's write lock, so a retention change either committed
// before it and is what the read below returns, or waits for this transaction and applies on top of
// it. Either way the last word is the user's.
//
// The pointer write also requires a live row, so a delete landing between the caller's check and
// this fails with store.ErrNotFound instead of resurrecting the drop. It never writes null: the drop
// goes from no pointer to a pointer once, and from then on only ever to another version's id.
//
// unleased says the target must carry no lease that is still live, which a publish of a kept version
// requires and a flip must not: a pending deploy holds the lease that says its upload is still its
// replica's, and its own flip writes through it. store.DeployRepo.TransitionUnleased says the rest.
func (s *Service) swap(ctx context.Context, tx store.Store, drop *store.Drop, target *store.Deploy, from store.DeployStatus, unleased, force bool, now time.Time) error {
	// Which deploy has to be superseded is read from the deploy rows rather than taken from the drop
	// row the caller read, and that is the difference between one live deploy per drop and two. The
	// caller's pointer is a copy: on Postgres the read that produced it took no row lock, so another
	// publish can move the drop between that read and this, and superseding what the copy names would
	// leave the other publish's deploy live beside this one. Both publishes then report success and
	// the drop has two live deploys, which internal/serve's pairing of a deploy read with a row read
	// has no answer for.
	//
	// The deploy rows are where that exclusion can be enforced, because live is a status at most one
	// of them holds and the write below is conditional on it. Two publishes inside each other's
	// window aim at the same live row: one write fires, the other does not and is ErrMoved, and the
	// caller looks again. It keeps the lock order every writer of both rows keeps, deploy row before
	// drop row, which a locked re-read of the drop here would have reversed.
	//
	// It excludes while a drop has a live deploy, which is from its first publication onwards and for
	// good, since the pointer never goes back to null. Before that there is no live row to exclude
	// on, and the pointer write below is what excludes there instead.
	deps, err := tx.Deploys().ListByDrop(ctx, drop.ID)
	if err != nil {
		return err
	}
	// The publish check runs on this list, the one the writes below act on, before any of them: a
	// check on an earlier read would let a publish that committed in between be superseded by a
	// version started before it (design 2026-11-11 section 6.6).
	if !force {
		if err := s.publishable(ctx, tx, drop, target, deps); err != nil {
			return err
		}
	}
	// expectPrev is what the pointer write below is conditional on, and it comes from this list
	// rather than from the drop row the caller read. The two can disagree, because the drop read is
	// the older of the two and took no row lock: a publish committing between them leaves the
	// caller's copy naming a deploy that is superseded now, while this list names the one that is
	// live. Expecting the copy would refuse the write on exactly the interleaving the loop below has
	// just recovered from, and for a flip that is not a retry but a failed upload, because a flip
	// that returns an error has its deploy marked failed and its objects deleted. Somebody else
	// publishing a moment earlier must not fail a user's upload. So the expectation is the live row
	// this list found, which is the row the pointer names, and nil when it found none.
	var expectPrev *string
	for i := range deps {
		prev := &deps[i]
		if prev.Status != store.DeployLive || prev.ID == target.ID {
			continue
		}
		if expectPrev == nil {
			// One live row is the invariant, so the first is the only one. A second would mean the
			// invariant had already been broken, and superseding it is still the right move.
			expectPrev = &prev.ID
		}
		prev.Status = store.DeploySuperseded
		prev.SupersededAt = &now
		fired, err := tx.Deploys().Transition(ctx, prev, store.DeployLive)
		if err != nil {
			return err
		}
		if !fired {
			return ErrMoved
		}
	}
	target.Status = store.DeployLive
	// A version that is live again is not dated as superseded: a later supersession dates from
	// that event, which is what the reaper's cutoff reads.
	target.SupersededAt = nil
	// Live, it is held by nothing.
	target.HeldBy = nil
	// The lease condition is the reaper's claim excluded by the statement rather than by the read
	// Publish made before it: the claim leases a row and leaves its status alone, so the status
	// condition cannot see it and a claim committing after that read would otherwise take this write
	// with it and point a drop at a prefix already being emptied.
	target.LeaseUntil = nil
	var fired bool
	if unleased {
		fired, err = tx.Deploys().TransitionUnleased(ctx, target, from, now)
	} else {
		fired, err = tx.Deploys().Transition(ctx, target, from)
	}
	if err != nil {
		return err
	}
	if !fired {
		return ErrMoved
	}
	// The pointer is the drop's half of the one live deploy rule, and the half the deploy rows cannot
	// supply: a drop that has never published has no live row for the loop above to exclude on, so
	// two swaps racing there, two publishes or a publish and the drop's own first flip, meet nothing
	// until this statement. The expectation is nil for both of them, and a nil matches only a row
	// that still points nowhere, so exactly one fires. store.DropRepo.SetCurrentDeploy says how it
	// is compared.
	fired, err = tx.Drops().SetCurrentDeploy(ctx, drop.ID, target.ID, expectPrev, now)
	if err != nil {
		return err
	}
	if !fired {
		return ErrMoved
	}
	published, err := tx.Drops().Get(ctx, drop.ID)
	if err != nil {
		return err
	}
	// A transfer during a demo link repair leaves the base version unchanged.
	// Check ownership under the pointer write lock before committing the flip.
	if from == store.DeployPending && target.Source == "demo" && published.OwnerID != target.CreatedBy {
		return ErrForbidden
	}
	return tx.Drops().SetRetention(ctx, drop.ID, published.RetentionDays,
		retention.FromDays(published.RetentionDays).ExpiresAt(now), now)
}

// Publish makes a kept version the live one (design 2026-09-14 section 6.3). A pending deploy
// refuses it, as it refuses a delete: the flip that is coming would supersede whatever this made
// live a moment later, and the conditional writes in swap are the backstop for the race this check
// cannot see. The drop row is re-read inside the transaction rather than trusted from the caller.
//
// Publishing a draft or rolling back to a kept version makes bytes live that were never charged, so
// it is checked against the owner's storage quota under the owner lock, in this transaction, the
// way an upload is: the version's bytes replace the drop's current ones. p is for that check's
// admin exemption alone. Publish authorises nothing; its caller has already decided the principal
// may manage the drop.
func (s *Service) Publish(ctx context.Context, p auth.Principal, drop *store.Drop, deployID string, force bool) error {
	now := s.Now()
	err := s.publish(ctx, p, drop, deployID, force, now)
	if err != nil {
		return err
	}
	// The version is live: it names a drop nobody has named, as a flip does (design 2026-10-18
	// section 2). The manifest is read after the commit and the fill is its own write: a name is not
	// worth failing a publish over, so a manifest that cannot be read is logged and nothing else.
	s.fillFromVersion(ctx, drop.ID, deployID, now)
	return nil
}

// fillFromVersion reads a live version's manifest and fills the drop's NULL name and description
// from the page's title and description it recorded.
func (s *Service) fillFromVersion(ctx context.Context, dropID, deployID string, now time.Time) {
	if s.Blob == nil {
		return
	}
	o, err := s.Blob.Get(ctx, ManifestKey(dropID, deployID), blob.GetOptions{})
	if err != nil {
		s.Log.Warn("manifest could not be read for the name fill", "drop", dropID, "deploy", deployID, "error", err)
		return
	}
	defer func() { _ = o.Body.Close() }()
	var m Manifest
	if err := json.NewDecoder(o.Body).Decode(&m); err != nil {
		s.Log.Warn("manifest could not be decoded for the name fill", "drop", dropID, "deploy", deployID, "error", err)
		return
	}
	s.fillName(ctx, dropID, deployID, m.Title, m.Description, now)
}

// fillName fills the drop's NULL name and description from a live version's page, and logs a
// failure rather than returning it.
func (s *Service) fillName(ctx context.Context, dropID, deployID, title, description string, now time.Time) {
	if title == "" && description == "" {
		return
	}
	if err := s.Store.Drops().FillNameDescription(ctx, dropID, title, description, now); err != nil && s.Log != nil {
		s.Log.Warn("the name fill failed", "drop", dropID, "deploy", deployID, "error", err)
	}
}

func (s *Service) publish(ctx context.Context, p auth.Principal, drop *store.Drop, deployID string, force bool, now time.Time) error {
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		cur, err := tx.Drops().Get(ctx, drop.ID)
		if err != nil {
			return err
		}
		if cur.DeletedAt != nil || cur.ArchivedAt != nil {
			return ErrDropDeleted
		}
		deps, err := tx.Deploys().ListByDrop(ctx, drop.ID)
		if err != nil {
			return err
		}
		var target *store.Deploy
		for i := range deps {
			if deps[i].Status == store.DeployPending {
				return ErrPending
			}
			if deps[i].ID == deployID {
				target = &deps[i]
			}
		}
		switch {
		case target == nil:
			return store.ErrNotFound
		case target.PurgedAt != nil, target.PurgingAt != nil:
			return ErrVersionGone
		// A lease on a version that is not pending is the reaper holding it for purging, and by the
		// time purged_at is written its objects are already gone. So the claim is what this refuses
		// on rather than the stamp that follows it, and the answer is the same one a purged version
		// gets: the files are going or gone, and nothing can publish them. The statement in swap
		// carries the same condition, because a claim can commit after this read. A lease is held
		// through its own instant and lapses strictly after it, which is the comparison both of the
		// store's claims make.
		case target.LeaseUntil != nil && !target.LeaseUntil.Before(now):
			return ErrVersionGone
		case cur.CurrentDeployID != nil && *cur.CurrentDeployID == target.ID:
			return ErrAlreadyLive
		case target.Status != store.DeployReady && target.Status != store.DeploySuperseded:
			return ErrNotAVersion
		}
		// A version that runs a query under a restricted-only grant cannot go live on a drop visible
		// to everyone, whenever it was deployed (grants addendum 10).
		if s.Queries != nil {
			var ce *connector.CheckError
			if err := s.Queries.PublishAllowed(ctx, cur, target.ID); errors.As(err, &ce) {
				return invalid("%s", ce.Msg)
			} else if err != nil {
				return err
			}
		}
		c := charge{ownerID: cur.OwnerID, dropID: cur.ID, bytes: target.TotalBytes, countBytes: true}
		if _, err := s.checkLimits(ctx, tx, p, c, true); err != nil {
			return err
		}
		ctx = store.WithDropGeneration(ctx, drop.ArchiveGeneration)
		// A draft goes live only on the version it was started from (design 2026-11-11 section 6.6),
		// unless the caller replaces what was published since on purpose; swap checks it.
		return s.swap(ctx, tx, cur, target, target.Status, true, force, now)
	})
	if err != nil {
		return err
	}
	if s.OnChange != nil {
		s.OnChange(drop.Slug)
	}
	if s.OnServingChange != nil {
		s.OnServingChange(drop.ID)
	}
	return nil
}

// Delete soft-deletes a drop: the slug is free at once and the objects go on the reaper's next purge
// pass. It refuses while a deploy is pending, as the API always has, because the upload would go on
// writing objects under a drop the caller has been told is gone. Both the API and the operator
// toolbox delete through here.
func (s *Service) Delete(ctx context.Context, drop *store.Drop) error {
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		cur, err := tx.Drops().LockDrop(ctx, drop.ID)
		if err != nil {
			return err
		}
		if cur.OwnerID != drop.OwnerID || cur.Slug != drop.Slug || cur.ArchiveGeneration != drop.ArchiveGeneration || (cur.ArchivedAt != nil) != (drop.ArchivedAt != nil) {
			return ErrArchiveConflict
		}
		deps, err := tx.Deploys().ListByDrop(ctx, drop.ID)
		if err != nil {
			return err
		}
		for _, d := range deps {
			if d.Status == store.DeployPending {
				return ErrPending
			}
		}
		return tx.Drops().SoftDelete(ctx, drop.ID, store.ReasonDeleted, s.Now())
	})
	if err != nil {
		return err
	}
	if s.OnChange != nil {
		s.OnChange(drop.Slug)
	}
	return nil
}

// fail is spec section 9.1 step 10. The row goes first, on its own budget: it carries the real cause,
// it is what the browser is polling, and the failure it records is most often the blob store
// misbehaving, so a cleanup sharing its deadline is exactly how the cause gets lost. Every write
// here has a budget of its own for that same reason, the slug write included; rowTimeout says why.
// The order orphans nothing: a failed row with purged_at null is what the janitor's purge pass
// claims, so an interrupted cleanup becomes its work rather than a leak.
func (s *Service) fail(parent context.Context, dropID, deployID string, isNew bool, cause error) {
	now := s.Now()
	ctx, cancel := context.WithTimeout(parent, rowTimeout)
	fresh, err := s.Store.Deploys().Get(ctx, deployID)
	if err != nil {
		cancel()
		// The row is the only thing that says this replica still owns the deploy, and the one shape
		// that puts a live deploy on this path is a commit whose acknowledgement was lost. Without the
		// row, deleting is a guess, and guessing wrong empties the prefix a drop is serving. Nothing
		// is touched instead: the row keeps its lease, the janitor claims it once that lapses, and its
		// purge pass removes the objects this did not.
		s.Log.Error("could not load deploy to record its failure, leaving it to the janitor", "deploy", deployID, "error", err)
		return
	}
	// published and uncertain are the two reasons this run may not clean up, and they are separate
	// because they are different facts. published is something the row established: somebody's content
	// is behind this prefix. uncertain is the absence of any fact at all, and the cleanup below has to
	// stop for it just as hard, because the branch it guards is the destructive one and an unknown
	// outcome must never take a destructive branch. That is the rule this whole cluster of findings is
	// about, and it holds per arm rather than per function. The arm it governs is the object delete at
	// the bottom. The slug arm below is not one it governs, and the comment there names the two
	// statements that decide that one instead.
	published := false
	uncertain := false
	switch fresh.Status {
	case store.DeployLive:
		// The flip committed and then reported an error, so this deploy is what the drop serves.
		// Neither its row nor the objects behind it are ours to remove.
		published = true
		s.Log.Warn("deploy reported a failure after it went live, leaving it alone", "deploy", deployID, "error", cause)
	case store.DeploySuperseded:
		// The same lost acknowledgement, one deploy later: this one's flip committed, and a redeploy
		// published on top of it before this handler read the row. Superseded is a publication and
		// not a failure, so the row is left alone for the same reason live is, and the drop is left
		// alone for a stronger one: a first deploy that reaches here having been superseded means
		// somebody's later deploy is what the drop serves, and the cleanup below would delete it.
		published = true
		s.Log.Warn("deploy reported a failure after it had been superseded by a later one, leaving it alone",
			"deploy", deployID, "error", cause)
	case store.DeployReady:
		// The same lost acknowledgement on a draft: the flip committed, finished the row as ready and
		// then reported an error. Ready is a success and not a failure, so the row is left alone for
		// the reason live is, and the objects for a stronger one: they are the whole of what a kept
		// version is, and a Publish of this id later is what serves them. Deleting them would leave a
		// ready row promising a version with no files behind it.
		//
		// published is set for the drop as well, and that is deliberate rather than an accident of
		// sharing a flag: a drop holding a draft is not one this run may free, which is the same rule
		// store.DropRepo.SoftDeleteUnpublished states in its own condition.
		published = true
		s.Log.Warn("deploy reported a failure after it had finished as a draft, leaving it alone",
			"deploy", deployID, "error", cause)
	case store.DeployFailed:
		// The janitor claimed the lapsed lease and failed the deploy first. Its row already carries a
		// cause, and once its purge pass has run a purged_at as well. Writing over them would replace
		// the explanation with this run's and hand a purged deploy back to the purge pass.
		//
		// The objects are still this run's to remove, and the row is what says so rather than this
		// handler guessing: failed is a status nothing turns back, and a deploy cannot have been live
		// before it, because every write of failed is conditional on pending now. So a row that says
		// failed has never been what a drop serves.
		s.Log.Warn("deploy was already marked failed, leaving the row as it stands", "deploy", deployID, "error", cause)
	default:
		fresh.Status = store.DeployFailed
		fresh.Error = cause.Error()
		fresh.FinishedAt = &now
		fresh.LeaseUntil = nil
		// The read above is outside any transaction, so the row can move between it and this write.
		// The status it returned is therefore checked by the statement that
		// writes, and a write that does not fire is the same lost acknowledgement one step later:
		// the row is read again and the decision below is made from what it says now.
		fired, err := s.Store.Deploys().Transition(ctx, fresh, store.DeployPending)
		switch {
		case err != nil:
			// An error is not a write that did not fire. A write that did not fire has an outcome, and
			// the re-read below is how it is read; an error has none, because the statement may have
			// committed and lost its response. And the trouble that broke it is the same trouble that
			// can have timed out this run's flip while the server committed it anyway, so the row this
			// handler read as pending may say live now and the drop may already point at it. Deleting
			// the objects on that would empty the prefix a drop is serving, which is the loss the rule
			// above exists for, so they are left alone and the janitor recovers them, which is what the
			// janitor is for and which is safe now that its own write is conditional on the status it
			// read.
			//
			// Three states reach this arm and the janitor does not recover them the same way, which is
			// why the objects are all it is left. Still pending, the write having truly not landed: its
			// lease lapses, ClaimLapsedPending claims it and failAbandoned fails it, and the purge pass
			// removes the objects. Live, this run's flip having committed with its response lost: there
			// is nothing to recover and nothing here may touch it. Failed with the response lost, which
			// is the state that makes an outcome unknown in the first place and the one this comment
			// used to omit: ClaimLapsedPending selects on status = 'pending', so it never claims this
			// row, failAbandoned and the one SoftDeleteUnpublished it holds are therefore never reached
			// for it, and the purge pass claims it instead as an unpurged failed deploy and removes the
			// objects without touching the drop.
			//
			// So on that third state the slug is this handler's to free or nobody's: expires_at is null
			// under a forever policy and ClaimExpired selects on it, which leaves the user deleting the
			// drop by hand. That is why the write below is not gated on this arm, and the two statements
			// quoted there are why gating it was never what kept the drop safe.
			uncertain = true
			s.Log.Error("could not record failed deploy, and an unknown outcome cleans up nothing: leaving the deploy to the janitor",
				"deploy", deployID, "error", err)
		case !fired:
			published = s.publishedSince(ctx, deployID, cause)
		}
	}
	cancel()
	if isNew && !published {
		// A drop whose first deploy never landed has nothing to serve, so it frees its slug at once
		// rather than waiting for its retention window.
		//
		// It runs on a budget of its own, and for the same reason the object delete below does rather
		// than as a formality. The deploy row's context above has just been spent by the transition,
		// and the case that spends all of it is a store that stopped answering, which is exactly the
		// lost-response shape the uncertain arm is for. Sharing that context would hand this write a
		// context that is already done, so it would report the deadline without reaching the database
		// and free nothing on its most likely trigger, which is how a recovery comes to read as
		// working forever.
		//
		// Whether it published is the statement's own condition and not this handler's to decide,
		// even with the switch above: the two are separate writes, so a redeploy can publish between
		// them, and the status this run read says nothing about a deploy that is not this one. A
		// false answer is a drop that has published, which is a drop nobody here may delete.
		//
		// An uncertain outcome reaches this too, and the two statements are what make that safe, so
		// read them rather than the order they run in. The flip's pointer write is SET
		// current_deploy_id WHERE id = ? AND deleted_at IS NULL; this one is SET deleted_at WHERE
		// id = ? AND deleted_at IS NULL AND current_deploy_id IS NULL. Each requires exactly what the
		// other has just written away, so they are mutually exclusive whichever lands first. This one
		// first: the flip's pointer write matches no row, which is store.ErrNotFound, and its whole
		// transaction rolls back, the deploy's live transition with it, so there is no publication to
		// have deleted under. The flip first: current_deploy_id is set, this matches no row and
		// reports false. Overlapping is those same two outcomes and not a third, because the flip
		// holds the drop row's write lock from its pointer write through its commit, so this statement
		// waits and then evaluates its condition against the row the flip left. There is no
		// interleaving that ends with a soft-deleted drop pointing at a live deploy.
		slugCtx, slugCancel := context.WithTimeout(parent, rowTimeout)
		freed, err := s.Store.Drops().SoftDeleteUnpublished(slugCtx, dropID, deployID, store.ReasonFailedFirstDeploy, now)
		slugCancel()
		if err != nil {
			s.Log.Error("could not soft-delete drop after failed first deploy", "drop", dropID, "error", err)
		} else if !freed {
			s.Log.Warn("drop was published or already gone by the time its first deploy failed, leaving it alone",
				"drop", dropID, "deploy", deployID)
		}
	}
	if published || uncertain {
		return
	}
	// Three paths reach here, and each of them has established that this deploy is not a publication
	// rather than assumed it: the switch read failed from the row, the conditional write fired from
	// pending, or the re-read after a write that did not fire returned failed. None of them can be
	// overtaken afterwards either. Failed is terminal, and both writes that can take this row out of
	// pending are conditional on status = 'pending' in the statement, so at most one of them fires
	// whatever the order. For this run's own flip the order is fixed as well, and it is the reverse of
	// what this comment used to claim: run calls fail only once flip has returned, so any statement
	// the flip made executed first, and on an upload error or a lost lease it made none. Either way a
	// write that fired here is one that fired after the flip's did not.
	// A flip that meets failed at its own conditional write and refuses is the janitor-claimed case,
	// which reaper.failAbandoned documents: the janitor writes failed while another replica is still
	// uploading, and that run's flip is the one that finds it.
	octx, ocancel := context.WithTimeout(parent, cleanupTimeout)
	defer ocancel()
	if err := DeleteDeployObjects(octx, s.Blob, dropID, deployID); err != nil {
		s.Log.Warn("cleanup after failed deploy incomplete, janitor will retry", "deploy", deployID, "error", err)
	}
}

// publishedSince reads a deploy row whose status moved while its failure was being recorded, and
// reports whether what it moved to is a finished deploy rather than a failure this run may clean up
// after. Ready counts with live and superseded: a draft's objects are the whole of what a kept
// version is, and a Publish of it later is what serves them.
//
// A read that cannot be made answers yes, which is the same rule the caller's uncertain arm follows
// and the conservative direction for the same reason: the row is the only thing that says whose the
// objects are, so without it the answer is unknown, and an unknown outcome does not take the
// destructive branch. Guessing wrong empties the prefix a drop is serving, while answering this way
// leaves the janitor a deploy it can claim once the lease lapses.
func (s *Service) publishedSince(ctx context.Context, deployID string, cause error) bool {
	again, err := s.Store.Deploys().Get(ctx, deployID)
	if err != nil {
		s.Log.Error("could not re-read a deploy whose status moved while its failure was recorded, leaving it to the janitor",
			"deploy", deployID, "error", err)
		return true
	}
	if again.Status == store.DeployLive || again.Status == store.DeploySuperseded || again.Status == store.DeployReady {
		s.Log.Warn("deploy finished while its failure was being recorded, leaving it alone",
			"deploy", deployID, "status", again.Status, "error", cause)
		return true
	}
	// Anything else is a status this run may act on: failed is the janitor having got there first,
	// which its own case above already leaves alone, and pending back again is not reachable.
	return false
}

// privateOff is ErrPrivateOff: one sentence a person reads in the 400, and an ErrInvalidVisibility
// for every errors.Is that asks.
type privateOff struct{}

func (privateOff) Error() string {
	return "Private is not turned on for this instance yet; an operator turns it on with visibility.allowPrivate."
}
func (privateOff) Unwrap() error { return ErrInvalidVisibility }
