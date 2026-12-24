package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// leaseStore wraps a store to watch the heartbeat: it counts renewals and can fail every one of them.
// A fixed clock writes the same lease_until every time, so counting the calls is the only way to see
// that the heartbeat is alive.
type leaseStore struct {
	store.Store
	renews atomic.Int32
	fail   error // set before the run starts, never while it is going
}

func (l *leaseStore) Deploys() store.DeployRepo {
	return &leaseDeploys{DeployRepo: l.Store.Deploys(), owner: l}
}

type leaseDeploys struct {
	store.DeployRepo
	owner *leaseStore
}

func (d *leaseDeploys) RenewLease(ctx context.Context, id string, until time.Time) error {
	d.owner.renews.Add(1)
	if d.owner.fail != nil {
		return d.owner.fail
	}
	return d.DeployRepo.RenewLease(ctx, id, until)
}

// unreadableDeploys wraps a store whose deploy reads fail from the moment on is set, the shape of a
// store that has gone away by the time the failure path needs it. Only Get is affected; a read inside
// a transaction goes to the store underneath, which is where the promoted Tx sends it.
type unreadableDeploys struct {
	store.Store
	on  atomic.Bool
	err error
}

func (u *unreadableDeploys) Deploys() store.DeployRepo {
	return &unreadableDeployRepo{DeployRepo: u.Store.Deploys(), owner: u}
}

type unreadableDeployRepo struct {
	store.DeployRepo
	owner *unreadableDeploys
}

func (d *unreadableDeployRepo) Get(ctx context.Context, id string) (*store.Deploy, error) {
	if d.owner.on.Load() {
		return nil, d.owner.err
	}
	return d.DeployRepo.Get(ctx, id)
}

// janitorFirst wraps a store whose deploy reads answer with a row the janitor has already failed and
// purged, and counts every write aimed at it.
type janitorFirst struct {
	store.Store
	row     *store.Deploy
	updates atomic.Int32
}

func (j *janitorFirst) Deploys() store.DeployRepo {
	return &janitorFirstRepo{DeployRepo: j.Store.Deploys(), owner: j}
}

type janitorFirstRepo struct {
	store.DeployRepo
	owner *janitorFirst
}

func (d *janitorFirstRepo) Get(ctx context.Context, id string) (*store.Deploy, error) {
	row := *d.owner.row
	return &row, nil
}

func (d *janitorFirstRepo) Update(ctx context.Context, dep *store.Deploy) error {
	d.owner.updates.Add(1)
	return nil
}

// unknownOutcome wraps a store whose conditional deploy write reports one of the two outcomes the
// failure path cannot decide anything from, and whose deploy reads can be made to fail from that
// write onwards.
//
// err set is a write that reported an error, which says nothing about whether it landed: the
// statement may have committed and lost its response. err nil is a write that reported that it did
// not fire, which is decided by re-reading the row, and blindAfter is what takes that read away.
// Either way nobody knows what the row says.
//
// spendBudget is that first shape arriving the slow way, so it is a flavour of it and not a third
// shape: the write waits out the context it was given and then reports its deadline, which is what a
// row write does against a store that has stopped answering rather than refused, and the outcome is
// the same error that says nothing about whether the write landed. What differs is not what the
// handler knows afterwards but what it has left, a spent budget as well as an error, and a write
// that has to run after it either has one of its own or has nothing.
//
// Only the deploy read and the conditional write are posed, so it composes with a posed read, and
// it counts the writes the failure path attempted afterwards: an unknown outcome is meant to stop
// the handler, not to be worked around.
type unknownOutcome struct {
	store.Store
	err         error
	blindAfter  error
	spendBudget bool
	deadline    atomic.Bool // set when the write really did end on a deadline rather than some other way
	transitions atomic.Int32
	dropWrites  atomic.Int32
}

func (u *unknownOutcome) Deploys() store.DeployRepo {
	return &unknownOutcomeDeploys{DeployRepo: u.Store.Deploys(), owner: u}
}

func (u *unknownOutcome) Drops() store.DropRepo {
	return &unknownOutcomeDrops{DropRepo: u.Store.Drops(), owner: u}
}

type unknownOutcomeDeploys struct {
	store.DeployRepo
	owner *unknownOutcome
}

func (d *unknownOutcomeDeploys) Get(ctx context.Context, id string) (*store.Deploy, error) {
	if d.owner.blindAfter != nil && d.owner.transitions.Load() > 0 {
		return nil, d.owner.blindAfter
	}
	return d.DeployRepo.Get(ctx, id)
}

func (d *unknownOutcomeDeploys) Transition(ctx context.Context, dep *store.Deploy, from store.DeployStatus) (bool, error) {
	d.owner.transitions.Add(1)
	if d.owner.spendBudget {
		// Waiting the context out is the point rather than a delay: what the write leaves behind is a
		// budget with nothing in it, and the deadline it reports is the error database/sql returns
		// once the deadline has passed. The wait ends because the handler's own timeout fires, so a
		// handler that opened no timeout would hang here and say so as a test that never finishes.
		<-ctx.Done()
		d.owner.deadline.Store(errors.Is(ctx.Err(), context.DeadlineExceeded))
		return false, ctx.Err()
	}
	return false, d.owner.err
}

type unknownOutcomeDrops struct {
	store.DropRepo
	owner *unknownOutcome
}

func (s *unknownOutcomeDrops) SoftDeleteUnpublished(ctx context.Context, id, failing, reason string, at time.Time) (bool, error) {
	s.owner.dropWrites.Add(1)
	return s.DropRepo.SoftDeleteUnpublished(ctx, id, failing, reason, at)
}

type env struct {
	svc   *Service
	st    store.Store
	blob  *lifecycletest.HeldBlob
	admin auth.Principal
	user  auth.Principal
	now   time.Time
}

func newEnv(t *testing.T, maxConcurrent int) *env {
	return newEnvOn(t, lifecycletest.Postgres(t), maxConcurrent)
}

// newEnvOn is newEnv over a store the caller chose. The interleaving tests in interleaving_test.go
// hand it a store of their own, and they are the reason this takes the store rather than opening
// one.
func newEnvOn(t *testing.T, db store.Store, maxConcurrent int) *env {
	ctx := context.Background()
	inner, err := fs.New(t.TempDir())
	require.NoError(t, err)
	g := lifecycletest.NewHeldBlob(inner)
	now := time.Date(2026, 9, 5, 10, 0, 0, 0, time.UTC)

	none, err := auth.NewNone(ctx, db, now)
	require.NoError(t, err)
	admin, _ := none.Authenticate(nil)
	// The owner id is unique per environment rather than a fixed literal, because DropRepo.LockOwner
	// is a Postgres advisory lock and those are keyed per database, not per schema. Two packages'
	// tests run in parallel against one backend, each on a schema of its own, so a shared owner id
	// would have one package's drop-limit transaction serialise another package's Create for as long
	// as it held the lock. Nothing would be wrong, and every timing in the run would say something
	// other than what it means.
	u := &store.User{ID: ulid.Make().String(), Email: "u@example.com", Name: "U", CreatedAt: now, LastLoginAt: now}
	require.NoError(t, db.Users().Create(ctx, u))

	svc := newService(t, db, g, maxConcurrent, func() time.Time { return now })
	return &env{svc: svc, st: db, blob: g, admin: *admin, user: auth.Principal{UserID: u.ID, Email: u.Email, Kind: auth.KindSession}, now: now}
}

// newService builds one replica's deploy service over a store and an object store the caller owns.
// Two of these over one store is two replicas, which is what the interleaving tests need: one of
// them carries the hooks and the other is the operation whose commit lands in the gap.
func newService(t *testing.T, db store.Store, objects blob.Store, maxConcurrent int, now func() time.Time) *Service {
	svc := &Service{
		AllowPrivate: true,
		Store:        db, Blob: objects, Uploader: &Uploader{Blob: objects, Concurrency: 2, SpoolDir: t.TempDir()},
		Limits: lim, MaxZipBytes: 1 << 20, MaxConcurrent: maxConcurrent, LeaseTTL: 2 * time.Minute,
		Retention: retention.Rules{Default: 7, MaxCustom: 365, AllowForever: true},
		Slugs:     slug.NewChecker([]string{"admin"}), MaxDropsPerUser: 2, SpoolDir: t.TempDir(),
		Now: now, Log: slog.Default(),
	}
	svc.Init()
	return svc
}

func zipBody(t *testing.T, files ...zfile) (io.Reader, int64) {
	var buf bytes.Buffer
	zw := zipWriterInto(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		require.NoError(t, err)
		_, _ = w.Write([]byte(f.body))
	}
	require.NoError(t, zw.Close())
	return bytes.NewReader(buf.Bytes()), int64(buf.Len())
}

func (e *env) create(t *testing.T, p auth.Principal, slugName, ret string, files ...zfile) (*Result, error) {
	body, n := zipBody(t, files...)
	return e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: p, Slug: slugName, Retention: ret, Body: body, ContentLength: n, Source: "api"})
}

func TestCreateHappyPath(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.user, "hello", "", zfile{name: "index.html", body: "<h1>"})
	require.NoError(t, err)
	require.Equal(t, "hello", res.Drop.Slug)
	require.Equal(t, store.DeployPending, res.Deploy.Status)
	require.NotNil(t, res.Deploy.LeaseUntil)
	e.svc.Wait()

	ctx := context.Background()
	drop, err := e.st.Drops().GetBySlug(ctx, "hello")
	require.NoError(t, err)
	require.Equal(t, res.Deploy.ID, *drop.CurrentDeployID)
	require.Equal(t, 7, *drop.RetentionDays)
	require.True(t, drop.ExpiresAt.Equal(e.now.Add(7*24*time.Hour)))

	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status)
	require.Equal(t, 1, d.FileCount)
	require.NotNil(t, d.FinishedAt)
	require.Nil(t, d.LeaseUntil)

	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, d.ID))
	require.NoError(t, err)
}

func TestCreateGeneratesSlugAndParsesRetention(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.user, "", "forever", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	require.NoError(t, slug.Validate(res.Drop.Slug))
	require.Nil(t, res.Drop.RetentionDays)
	require.Nil(t, res.Drop.ExpiresAt)
	e.svc.Wait()

	_, err = e.create(t, e.user, "", "9999d", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, retention.ErrInvalid)
	_, err = e.create(t, e.user, "Bad Slug", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, slug.ErrInvalid)
	_, err = e.create(t, e.user, "admin", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, slug.ErrReserved)
}

func TestDemoLinkRepairCannotPublishAcrossAnOwnershipTransfer(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "demo-quiz", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().Get(ctx, first.Drop.ID)
	require.NoError(t, err)
	release := e.blob.Hold("")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Principal: e.user, Source: "demo", Base: first.Deploy.ID, Body: body, ContentLength: n})
	require.NoError(t, err)
	require.NoError(t, e.st.Drops().SetOwner(ctx, drop.ID, e.admin.UserID, e.now))
	release()
	e.svc.Wait()
	got, err := e.st.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.Equal(t, first.Deploy.ID, *got.CurrentDeployID)
	dep, err := e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, dep.Status)
}

func TestRedeployFlipsPointerAndSupersedes(t *testing.T) {
	e := newEnv(t, 4)
	first, err := e.create(t, e.user, "re", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	drop, _ := e.st.Drops().GetBySlug(ctx, "re")

	later := e.now.Add(48 * time.Hour)
	e.svc.Now = func() time.Time { return later }
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	drop, _ = e.st.Drops().GetBySlug(ctx, "re")
	require.Equal(t, second.Deploy.ID, *drop.CurrentDeployID)
	require.True(t, drop.ExpiresAt.Equal(later.Add(30*24*time.Hour)), "clock resets under the same policy")
	old, _ := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.Equal(t, store.DeploySuperseded, old.Status)
	require.NotNil(t, old.SupersededAt)
	require.Nil(t, old.PurgedAt, "objects stay until the reaper's grace period")

	other := auth.Principal{UserID: "someone-else", Kind: auth.KindSession}
	body, n = zipBody(t, zfile{name: "index.html", body: "v3"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: other, Body: body, ContentLength: n})
	require.ErrorIs(t, err, ErrForbidden)
	body, n = zipBody(t, zfile{name: "index.html", body: "v3"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.admin, Body: body, ContentLength: n})
	require.NoError(t, err, "admins may redeploy anything")
	e.svc.Wait()
}

// TestRedeployRefusesADeletedDrop pins the pre-flight that closes the other half of the purge race.
// The caller hands in a drop row it read a moment ago, and the drop host resolves through a five
// second slug cache, so a drop deleted inside that window would otherwise be accepted: the redeploy
// would answer 202, write objects under a prefix the reaper is already clearing, and leave them with
// no row to claim them by. The row is re-read here rather than trusted.
func TestRedeployRefusesADeletedDrop(t *testing.T) {
	e := newEnv(t, 4)
	first, err := e.create(t, e.user, "doomed", "", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	// stale is the copy a caller holds; it says nothing about the delete that lands next.
	stale, err := e.st.Drops().GetBySlug(ctx, "doomed")
	require.NoError(t, err)
	require.Nil(t, stale.DeletedAt)
	require.NoError(t, e.st.Drops().SoftDelete(ctx, stale.ID, store.ReasonDeleted, e.now))

	keys := func() []string {
		var out []string
		require.NoError(t, e.blob.List(ctx, DropPrefix(stale.ID), func(i blob.Info) error {
			out = append(out, i.Key)
			return nil
		}))
		sort.Strings(out)
		return out
	}
	before := keys()
	require.NotEmpty(t, before, "the live deploy's objects are still there")

	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, stale, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.ErrorIs(t, err, ErrDropDeleted)
	require.ErrorIs(t, err, store.ErrNotFound, "the slug resolves to nothing now, so the API answers 404")
	e.svc.Wait()

	deps, err := e.st.Deploys().ListByDrop(ctx, stale.ID)
	require.NoError(t, err)
	require.Len(t, deps, 1, "the rejected redeploy left no row behind")
	require.Equal(t, first.Deploy.ID, deps[0].ID)
	require.Equal(t, before, keys(), "and wrote no object")

	// A row the reaper has already hard-deleted is the same answer, not a 500.
	require.NoError(t, e.st.Deploys().DeleteByDrop(ctx, stale.ID))
	require.NoError(t, e.st.Drops().HardDelete(ctx, stale.ID))
	body, n = zipBody(t, zfile{name: "index.html", body: "v3"})
	_, err = e.svc.Redeploy(ctx, stale, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.ErrorIs(t, err, ErrDropDeleted)
}

func TestConflictsAndLimits(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.create(t, e.user, "taken", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()
	_, err = e.create(t, e.user, "taken", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, ErrSlugTaken)

	_, err = e.create(t, e.user, "second", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()
	_, err = e.create(t, e.user, "third", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, ErrDropLimit, "MaxDropsPerUser is 2")
	_, err = e.create(t, e.admin, "admin-third", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err, "admins are exempt")
	e.svc.Wait()

	big := bytes.NewReader(make([]byte, 2<<20))
	_, err = e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.admin, Slug: "big", Body: big, ContentLength: 2 << 20})
	require.ErrorIs(t, err, ErrTooLarge)
	_, err = e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.admin, Slug: "big2", Body: bytes.NewReader(make([]byte, 2<<20)), ContentLength: -1})
	require.ErrorIs(t, err, ErrTooLarge, "unknown length is caught while spooling")

	_, err = e.create(t, e.admin, "bad", "", zfile{name: "../x", body: "x"})
	var ve *ValidationError
	require.ErrorAs(t, err, &ve)
	_, err = e.st.Drops().GetBySlug(context.Background(), "bad")
	require.ErrorIs(t, err, store.ErrNotFound, "no row left behind by a 422")
}

func TestPendingAndBusy(t *testing.T) {
	e := newEnv(t, 1)
	release := e.blob.Hold("")
	res, err := e.create(t, e.admin, "slow", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)

	_, err = e.create(t, e.admin, "other", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, ErrBusy, "MaxConcurrent is 1")

	e.svc.MaxConcurrent = 2 // not re-Init'ed on purpose; the semaphore keeps size 1, so widen it by hand:
	e.svc.sem = make(chan struct{}, 2)
	e.svc.sem <- struct{}{}
	drop, _ := e.st.Drops().Get(context.Background(), res.Drop.ID)
	body, n := zipBody(t, zfile{name: "index.html", body: "y"})
	_, err = e.svc.Redeploy(context.Background(), drop, Request{Type: store.TypeSite, Principal: e.admin, Body: body, ContentLength: n})
	require.ErrorIs(t, err, ErrPending)

	release()
	e.svc.Wait()
	d, _ := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.Equal(t, store.DeployLive, d.Status)
}

func TestRedeployDuringFlipReturnsPending(t *testing.T) {
	e := newEnv(t, 2)
	ctx := context.Background()
	gap := lifecycletest.NewGap(5 * time.Second)
	defer gap.Stop()
	// The flip has changed pending to live but still needs the drop lock.
	// A second upload holding that lock must not wait on the pending index.
	e.svc.Store = lifecycletest.Wrap(e.st, lifecycletest.Hooks{InTx: true,
		BeforeDropSetCurrentDeploy: func(string, string) { gap.Reach() },
	})
	first, err := e.create(t, e.user, "overlap", "", site...)
	require.NoError(t, err)
	require.NoError(t, gap.Await())
	body, n := zipBody(t, zfile{name: "index.html", body: "next"})
	_, err = e.svc.Redeploy(ctx, first.Drop, Request{Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	gap.Done()
	e.svc.Wait()
	require.ErrorIs(t, err, ErrPending)
	got, err := e.st.Drops().Get(ctx, first.Drop.ID)
	require.NoError(t, err)
	require.Equal(t, &first.Deploy.ID, got.CurrentDeployID)
}

// The directory pre-check runs on the spooled file, so an archive past the record ceiling is refused
// before zip.NewReader is given it and no row is written.
func TestCreateRejectsAnOversizedDirectoryBeforeReadingTheZip(t *testing.T) {
	e := newEnv(t, 1)
	_, err := e.create(t, e.admin, "big", "", manyFiles(directoryRecordBudget(lim.MaxFiles)+50)...)
	var ve *ValidationError
	require.ErrorAs(t, err, &ve, "expected a ValidationError so the API answers 422")
	require.Contains(t, ve.Msg, "declares 450 records")
	_, err = e.st.Drops().GetBySlug(context.Background(), "big")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestUploadFailureCleansUp(t *testing.T) {
	e := newEnv(t, 4)
	e.blob.Fail(errors.New("bucket on fire"), "")
	res, err := e.create(t, e.admin, "boom", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	d, _ := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "bucket on fire")
	require.NotNil(t, d.FinishedAt)
	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.Equal(t, store.ReasonFailedFirstDeploy, drop.DeletedReason)
	_, err = e.st.Drops().GetBySlug(ctx, "boom")
	require.ErrorIs(t, err, store.ErrNotFound, "slug is free again")
}

func TestDeleteDuringDeployFailsTheDeploy(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("")
	res, err := e.create(t, e.admin, "race", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	require.NoError(t, e.st.Drops().SoftDelete(context.Background(), res.Drop.ID, store.ReasonDeleted, e.now))
	release()
	e.svc.Wait()
	d, _ := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "deleted")
}

// A pending deploy whose lease lapses is the reaper's to fail. If this process wakes up afterwards it
// must not repoint the drop at a deploy whose objects are already being removed.
func TestFlipSkippedWhenTheDeployLostItsLease(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("")
	res, err := e.create(t, e.admin, "lapsed", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)

	ctx := context.Background()
	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	finished := e.now
	d.Status = store.DeployFailed
	d.Error = "lease lapsed"
	d.FinishedAt = &finished
	d.LeaseUntil = nil
	require.NoError(t, e.st.Deploys().Update(ctx, d))

	release()
	e.svc.Wait()

	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.Nil(t, drop.CurrentDeployID, "a deploy that lost its lease never becomes visible")
	d, err = e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
}

// TestFlipSkippedWhenTheDeployLostItsLeaseAfterTheReRead is the other half of the test above, and
// the half the reviewers of finding F1 asked for by name: both of a deploy's status transitions have
// to be conditional, and a fix that guarded only the janitor's would pass every test that finding
// came with. This is the flip's own guard.
//
// The janitor fails and purges the deploy after the flip has re-read it, so the flip holds a copy
// that says pending while the row says failed. On Postgres that is what a READ COMMITTED re-read
// gets by itself; here the read is posed, so the test holds the write to its condition without
// staging the interleaving. lifecycletest.StaleDeploy says what that does and does not establish.
// The write is production's own statement against the real row, and it is the only thing left that
// can stop a drop being pointed at a prefix the purge pass has emptied.
func TestFlipSkippedWhenTheDeployLostItsLeaseAfterTheReRead(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("")
	res, err := e.create(t, e.admin, "overtaken", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)

	ctx := context.Background()
	// The copy the flip's re-read goes on answering with.
	pending, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, pending.Status)
	e.svc.Store = lifecycletest.StaleDeploy(e.st, pending)

	// The janitor, arriving first: the row is failed and its objects are on the purge pass's list.
	failed := *pending
	finished := e.now
	failed.Status, failed.Error, failed.FinishedAt, failed.LeaseUntil = store.DeployFailed, "lease lapsed", &finished, nil
	fired, err := e.st.Deploys().Transition(ctx, &failed, store.DeployPending)
	require.NoError(t, err)
	require.True(t, fired, "the janitor has to have failed the deploy for this test to be about anything")

	release()
	e.svc.Wait()

	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.Nil(t, drop.CurrentDeployID,
		"the flip wrote live over a deploy the janitor had failed, and pointed the drop at a prefix being emptied")
	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status, "and the cause the janitor recorded stands")
	require.Equal(t, "lease lapsed", d.Error)
}

// Cleanup after a failed redeploy stays inside that deploy's own prefix: the live deploy keeps both
// its objects and the drop pointer.
func TestFailedRedeployLeavesTheLiveDeployAlone(t *testing.T) {
	e := newEnv(t, 4)
	first, err := e.create(t, e.admin, "keep", "", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	drop, err := e.st.Drops().GetBySlug(ctx, "keep")
	require.NoError(t, err)

	e.blob.Fail(errors.New("bucket on fire"), "")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.admin, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	drop, err = e.st.Drops().GetBySlug(ctx, "keep")
	require.NoError(t, err, "a failed redeploy never deletes the drop")
	require.Equal(t, first.Deploy.ID, *drop.CurrentDeployID)
	_, err = e.blob.Head(ctx, ObjectKey(drop.ID, first.Deploy.ID, "index.html"))
	require.NoError(t, err, "cleanup stays inside the failed deploy's prefix")
	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, first.Deploy.ID))
	require.NoError(t, err)

	live, err := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, live.Status)
	failed, err := e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, failed.Status)
	require.Nil(t, failed.LeaseUntil)
}

// A flip that commits and then reports an error leaves a live deploy behind a failing run. The
// cleanup path re-reads the row before it touches anything, so the drop keeps both its pointer and
// the objects that pointer names.
func TestFailureLeavesADeployThatWentLiveAlone(t *testing.T) {
	e := newEnv(t, 4)
	first, err := e.create(t, e.admin, "acked", "", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	drop, err := e.st.Drops().GetBySlug(ctx, "acked")
	require.NoError(t, err)

	// Armed once the pending row is written, so the flip's commit is the one whose acknowledgement is
	// lost rather than the redeploy's own insert, which goes through a transaction too.
	ack := &flipAck{Store: e.st, err: errors.New("commit ack lost")}
	e.svc.Store = ack
	release := e.blob.Hold("")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.admin, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	ack.armed.Store(true)
	release()
	e.svc.Wait()

	d, err := e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status, "the flip did commit, so the row is not the run's to overwrite")
	drop, err = e.st.Drops().GetBySlug(ctx, "acked")
	require.NoError(t, err)
	require.Equal(t, second.Deploy.ID, *drop.CurrentDeployID)
	_, err = e.blob.Head(ctx, ObjectKey(drop.ID, second.Deploy.ID, "index.html"))
	require.NoError(t, err, "the objects the drop points at are never cleaned up")
	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, second.Deploy.ID))
	require.NoError(t, err)

	superseded, err := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeploySuperseded, superseded.Status)
}

// A run whose renewals keep failing has lost its lease, and a lapsed lease is the janitor's to claim.
// The run must stop and fail rather than upload on and flip the drop onto a deploy it no longer owns.
func TestRunAbandonsWhenItCannotRenewItsLease(t *testing.T) {
	e := newEnv(t, 4)
	ls := &leaseStore{Store: e.st, fail: errors.New("db unreachable")}
	e.svc.Store = ls
	e.svc.LeaseTTL = 40 * time.Millisecond // four renewal intervals of 10ms
	release := e.blob.Hold("")

	res, err := e.create(t, e.admin, "abandoned", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return ls.renews.Load() >= 4 }, 5*time.Second, 2*time.Millisecond,
		"the heartbeat keeps trying until the failures span a whole lease")
	release()
	e.svc.Wait()

	ctx := context.Background()
	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "lease expired", "the recorded cause is the lease, not what the upload happened to report")
	require.Nil(t, d.LeaseUntil)

	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.Nil(t, drop.CurrentDeployID, "a run that lost its lease never flips the drop")
	require.Equal(t, store.ReasonFailedFirstDeploy, drop.DeletedReason)
}

// The lease is what tells the janitor this deploy is still somebody's work, so an upload that outlives
// a renewal interval has to renew it. The clock here is fixed, so every renewal writes the same
// lease_until: counting the calls is the only way to tell a live heartbeat from a dead one.
func TestHeartbeatRenewsTheLeaseWhileTheUploadRuns(t *testing.T) {
	e := newEnv(t, 4)
	ls := &leaseStore{Store: e.st}
	e.svc.Store = ls
	e.svc.LeaseTTL = 40 * time.Millisecond // renewals every 10ms
	release := e.blob.Hold("")

	res, err := e.create(t, e.admin, "long", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return ls.renews.Load() >= 1 }, 5*time.Second, 2*time.Millisecond,
		"a deploy still uploading past a renewal interval must renew its lease")
	release()
	e.svc.Wait()

	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status)
	require.Nil(t, d.LeaseUntil, "the lease is dropped once the deploy has landed")
}

// A deploy that fails after some of its entries are already in the store leaves objects nothing will
// ever serve. The failure path removes them, so the prefix is empty when the run is over.
func TestFailedDeployRemovesTheObjectsItAlreadyUploaded(t *testing.T) {
	e := newEnv(t, 4)
	// Only the manifest write fails, so every entry lands first: this is the failure that leaves the
	// most behind, and the one a cleanup has to actually do something about.
	e.blob.Fail(errors.New("bucket on fire"), "manifest.json")

	res, err := e.create(t, e.admin, "halfway", "", zfile{name: "index.html", body: "x"}, zfile{name: "a.txt", body: "y"})
	require.NoError(t, err)
	e.svc.Wait()

	ctx := context.Background()
	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "write manifest", "the entries themselves were uploaded")

	_, err = e.blob.Head(ctx, ObjectKey(res.Drop.ID, res.Deploy.ID, "index.html"))
	require.ErrorIs(t, err, blob.ErrNotFound, "an object no manifest describes is not left behind")
	var n int
	require.NoError(t, e.blob.List(ctx, DeployPrefix(res.Drop.ID, res.Deploy.ID), func(blob.Info) error { n++; return nil }))
	require.Equal(t, 0, n, "the failed deploy's prefix is empty")
}

// A cleanup only ever runs on a deploy this replica still owns, and the row is what says so. When the
// row cannot be read the ownership is a guess, and the one shape that puts a live deploy on this path
// is a commit whose acknowledgement was lost, so guessing wrong empties the prefix a drop is serving.
// Nothing is touched: the row keeps its lease, the janitor claims it once that lapses, and its purge
// pass removes the objects.
func TestFailureTouchesNothingWhenTheDeployRowCannotBeRead(t *testing.T) {
	e := newEnv(t, 4)
	// Only the manifest write fails, so every entry is in the store when the failure path starts.
	e.blob.Fail(errors.New("bucket on fire"), "manifest.json")
	unreadable := &unreadableDeploys{Store: e.st, err: errors.New("store unreachable")}
	e.svc.Store = unreadable
	// Reads fail from before Create: the deploy runs on in the background once Create returns, and
	// switching them off only then raced its failure path, which on a busy runner read the row first
	// and cleaned up. Create itself reads no deploy row, so it is not affected.
	unreadable.on.Store(true)

	res, err := e.create(t, e.admin, "unreadable", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()

	ctx := context.Background()
	_, err = e.blob.Head(ctx, ObjectKey(res.Drop.ID, res.Deploy.ID, "index.html"))
	require.NoError(t, err, "objects are not deleted on a guess about who owns them")

	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, d.Status, "the row is left exactly as the janitor expects to find it")
	require.NotNil(t, d.LeaseUntil, "the lease is what the janitor waits out")

	drop, err := e.st.Drops().GetBySlug(ctx, "unreadable")
	require.NoError(t, err, "the drop is not soft-deleted either; failAbandoned does that when it claims the deploy")
	require.Nil(t, drop.DeletedAt)
}

// aLiveDeployReadAsPending is the arrangement both of the unknown-outcome tests below need. The
// deploy is really live, the drop really points at it and its objects are really in the store, which
// is the state a flip whose commit landed late leaves behind; the handler's read of that row answers
// pending, which is what it saw before that commit. That read is posed rather than staged, and
// lifecycletest.StaleDeploy says what that does and does not establish. Everything
// else is real, the write the handler makes included.
func aLiveDeployReadAsPending(t *testing.T, e *env, slugName string) (*Result, store.Store) {
	t.Helper()
	res, err := e.create(t, e.user, slugName, "", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()

	ctx := context.Background()
	live, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, live.Status, "the flip committed, which is what makes these objects a drop's content")
	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.NotNil(t, drop.CurrentDeployID)
	require.Equal(t, res.Deploy.ID, *drop.CurrentDeployID, "and the drop is serving them")

	lease := e.now.Add(2 * time.Minute)
	stale := &store.Deploy{ID: res.Deploy.ID, DropID: res.Drop.ID, Status: store.DeployPending, LeaseUntil: &lease}
	return res, lifecycletest.StaleDeploy(e.st, stale)
}

// requireNothingWasCleanedUp is the invariant of both: the objects the drop is serving are all still
// there, the slug was not freed, and the rows say what they said.
//
// It does not count the slug write, because the two tests do not reach that arm the same way and the
// counter says which reason stopped them. Each asserts its own count.
func requireNothingWasCleanedUp(t *testing.T, e *env, res *Result) {
	t.Helper()
	ctx := context.Background()
	_, err := e.blob.Head(ctx, ObjectKey(res.Drop.ID, res.Deploy.ID, "index.html"))
	require.NoError(t, err, "an outcome nobody knows does not empty the prefix a drop is serving")
	_, err = e.blob.Head(ctx, ManifestKey(res.Drop.ID, res.Deploy.ID))
	require.NoError(t, err)
	var n int
	require.NoError(t, e.blob.List(ctx, DeployPrefix(res.Drop.ID, res.Deploy.ID), func(blob.Info) error { n++; return nil }))
	require.Equal(t, 2, n, "the deploy's objects are all still there")

	after, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.Nil(t, after.DeletedAt)
	require.NotNil(t, after.CurrentDeployID)
	require.Equal(t, res.Deploy.ID, *after.CurrentDeployID, "the drop still serves what it served")
	again, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, again.Status, "and the live row is left for what it is")
}

// A conditional write that reports an error has an unknown outcome and not a failed one: the
// statement may have committed with its response lost. The handler used to log that and carry on
// into the cleanup, which is the destructive branch, and the store trouble that broke the write is
// the same trouble that can time out this run's flip while the server commits it anyway. So the row
// this handler read as pending can be live with the drop pointing at it by the time the cleanup
// runs, and the prefix it would empty is the one that drop is serving. Nothing is touched instead,
// and recovery is the janitor's, whose own write is conditional on the status it read.
func TestFailureDeletesNothingWhenTheTransitionOutcomeIsUnknown(t *testing.T) {
	e := newEnv(t, 4)
	res, posed := aLiveDeployReadAsPending(t, e, "unknown")
	unknown := &unknownOutcome{Store: posed, err: errors.New("store unreachable")}
	e.svc.Store = unknown

	e.svc.fail(context.Background(), res.Drop.ID, res.Deploy.ID, true, errors.New("upload: bucket on fire"))

	require.Equal(t, int32(1), unknown.transitions.Load(),
		"the handler has to have reached the conditional write; if a fix replaced that write, move this double to the one it makes instead")
	require.Equal(t, int32(1), unknown.dropWrites.Load(),
		"an unknown outcome does not gate the slug write, because the two statements cannot both apply: what refuses it here is the condition in the statement, and a first deploy that really did fail gets its slug back")
	requireNothingWasCleanedUp(t, e, res)
}

// The other way an outcome is unknown, and the branch the reviewer asked to have checked as well. A
// write that does not fire has an outcome, and re-reading the row is how the handler learns it, so a
// re-read that cannot be made leaves it knowing nothing again. It answers the same way: published,
// which stops the cleanup, because the row is the only thing that says whose these objects are.
func TestFailureDeletesNothingWhenAWriteThatDidNotFireCannotBeReRead(t *testing.T) {
	e := newEnv(t, 4)
	res, posed := aLiveDeployReadAsPending(t, e, "blind")
	unknown := &unknownOutcome{Store: posed, blindAfter: errors.New("store unreachable")}
	e.svc.Store = unknown

	e.svc.fail(context.Background(), res.Drop.ID, res.Deploy.ID, true, errors.New("upload: bucket on fire"))

	require.Equal(t, int32(1), unknown.transitions.Load(), "the handler has to have reached the conditional write")
	require.Equal(t, int32(0), unknown.dropWrites.Load(),
		"and this one stops an arm earlier than the test above: a re-read that cannot be made answers published, which is the guard on the slug write as much as on the objects")
	requireNothingWasCleanedUp(t, e, res)
}

// aForeverFirstDeployWhoseFailureCannotBeRecorded is the other side of aLiveDeployReadAsPending, and
// the two together are the whole of the uncertain arm: there the deploy really had published and
// nothing may be touched, here it really had not and the name is the handler's to free.
//
// Everything is real. The drop is a first deploy under a forever policy, which is the case where
// nothing else would ever free the name: expires_at is null, ClaimExpired selects on it, and the
// deploy row's own recovery removes objects rather than names. Only the manifest write fails, so the
// entry is genuinely in the store when the failure path starts and there is something a cleanup
// could wrongly have removed. The store double sits over the real store from before the run, so the
// deploy row, the drop row and the slug write are all the production statements.
func aForeverFirstDeployWhoseFailureCannotBeRecorded(t *testing.T, e *env, unknown *unknownOutcome, slugName string) *Result {
	t.Helper()
	e.blob.Fail(errors.New("bucket on fire"), "manifest.json")
	e.svc.Store = unknown

	res, err := e.create(t, e.user, slugName, "forever", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	require.Nil(t, res.Drop.CurrentDeployID, "nothing has published this name")
	require.Nil(t, res.Drop.ExpiresAt, "and forever retention is what leaves the failure path as its only recovery")
	e.svc.Wait()

	require.Equal(t, int32(1), unknown.transitions.Load(),
		"the handler has to have reached the conditional write; if a fix replaced that write, move this double to the one it makes instead")
	require.Equal(t, int32(1), unknown.dropWrites.Load(), "and then the slug write, which an unknown outcome does not gate")
	return res
}

// requireTheNameWasFreed is the invariant of both tests below: the drop is soft-deleted with the
// first-deploy reason and its slug resolves to nothing, while the deploy row and the objects are
// left exactly as the janitor expects to find them. Freeing the name and cleaning up are separate
// decisions made from separate facts, and this asserts both halves so that a change which conflated
// them again fails here rather than in a support ticket.
func requireTheNameWasFreed(t *testing.T, e *env, res *Result, slugName string) {
	t.Helper()
	ctx := context.Background()
	_, err := e.st.Drops().GetBySlug(ctx, slugName)
	require.ErrorIs(t, err, store.ErrNotFound, "the name a first deploy never published is free again")
	drop, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.NotNil(t, drop.DeletedAt, "and the row says who freed it")
	require.Equal(t, store.ReasonFailedFirstDeploy, drop.DeletedReason)
	require.Nil(t, drop.CurrentDeployID)

	d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, d.Status, "the deploy row is left exactly as the janitor expects to find it")
	require.NotNil(t, d.LeaseUntil, "the lease is what the janitor waits out")
	var n int
	require.NoError(t, e.blob.List(ctx, DeployPrefix(res.Drop.ID, res.Deploy.ID), func(blob.Info) error { n++; return nil }))
	require.Equal(t, 1, n, "an unknown outcome removes no objects: the janitor's purge pass does that")
}

// The recovery itself, driven end to end on a deploy that really did fail. The two tests above prove
// what the uncertain arm does not touch, and one more proves the write is reached, but the thing the
// whole finding was about is this: a first deploy on a drop kept forever whose failure could not be
// recorded still gives its name back, because the drop row's condition is what decides that and not
// the deploy's status. Nothing else would give it back. The name would sit there until its owner
// deleted the drop by hand, over a deploy that never published a byte.
func TestFailureFreesTheForeverNameWhenTheTransitionOutcomeIsUnknown(t *testing.T) {
	e := newEnv(t, 4)
	unknown := &unknownOutcome{Store: e.st, err: errors.New("store unreachable")}
	res := aForeverFirstDeployWhoseFailureCannotBeRecorded(t, e, unknown, "orphan")
	requireTheNameWasFreed(t, e, res, "orphan")

	// Free in the sense that matters: somebody can take it. GetBySlug answering ErrNotFound is the
	// same contract Create's availability check reads, and this is that check making the answer count.
	e.svc.Store = e.st
	e.blob.Fail(nil, "")
	again, err := e.create(t, e.user, "orphan", "forever", zfile{name: "index.html", body: "v2"})
	require.NoError(t, err, "the name the failed deploy held is available again")
	e.svc.Wait()
	live, err := e.st.Drops().GetBySlug(context.Background(), "orphan")
	require.NoError(t, err)
	require.Equal(t, again.Drop.ID, live.ID, "and it is the new drop that holds it")
	require.NotNil(t, live.CurrentDeployID, "which published in the ordinary way")
}

// The same recovery on the shape most likely to have caused it, which is the shape it used to skip.
// A store that has stopped answering does not fail a write promptly, it fails it by spending the
// whole budget, and that is the same trouble that makes the outcome uncertain in the first place. The
// slug write used to run on the deploy row's context, which the transition had just spent, so
// database/sql returned the deadline before the statement was sent: the name stayed taken on
// precisely the timeout the recovery exists for, and the log line said the store was unreachable
// rather than that a recovery had been skipped. The write has a budget of its own now.
//
// It costs the real five seconds, because the budget under test is the production one and shrinking
// it would mean a seam in production that nothing but this test would ever set. The wait is bounded
// by that budget rather than by a sleep, and a handler that opened no budget for the transition at
// all would hang here instead of passing.
func TestFailureFreesTheForeverNameWhenTheTransitionSpendsTheWholeRowBudget(t *testing.T) {
	e := newEnv(t, 4)
	unknown := &unknownOutcome{Store: e.st, spendBudget: true}
	res := aForeverFirstDeployWhoseFailureCannotBeRecorded(t, e, unknown, "timedout")

	require.True(t, unknown.deadline.Load(),
		"the transition ended on its deadline, which is what makes this the timed-out shape rather than a prompt error")
	requireTheNameWasFreed(t, e, res, "timedout")
}

// The janitor gets to a deploy whose lease lapsed first, and its row then carries the cause and, once
// the purge pass has run, a purged_at. Rewriting them would replace the explanation with this run's
// and queue the objects for a second purge, so a row that is already failed is left alone.
func TestFailureLeavesAnAlreadyFailedDeployRowAlone(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.admin, "claimed", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()

	ctx := context.Background()
	purged := e.now.Add(-time.Minute)
	first := &store.Deploy{ID: res.Deploy.ID, DropID: res.Drop.ID, Status: store.DeployFailed,
		Error: "deploy: lease expired while the deploy was running", FinishedAt: &purged, PurgedAt: &purged}
	claimed := &janitorFirst{Store: e.st, row: first}
	e.svc.Store = claimed

	e.svc.fail(ctx, res.Drop.ID, res.Deploy.ID, false, errors.New("upload: bucket on fire"))
	require.Equal(t, int32(0), claimed.updates.Load(), "the janitor's row is not rewritten")

	// The object cleanup still runs: a purge that never got to this prefix is the case that needs it.
	var n int
	require.NoError(t, e.blob.List(ctx, DeployPrefix(res.Drop.ID, res.Deploy.ID), func(blob.Info) error { n++; return nil }))
	require.Equal(t, 0, n)
}

// A deploy still uploading at shutdown is cancelled and recorded as failed, its drop soft-deleted when
// it was the first deploy, and its objects removed. Nothing is left for the janitor to discover later.
//
// The hold is on the manifest rather than on every Put, so both entries reach the store before the
// run stalls: a deploy that never wrote an object would satisfy the empty-prefix assertion below
// without cleaning anything up.
func TestShutdownCancelsRunningDeploys(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("manifest.json")
	res, err := e.create(t, e.user, "slow", "", zfile{name: "index.html", body: "x"}, zfile{name: "a.txt", body: "y"})
	require.NoError(t, err)
	uploaded := func() int {
		n := 0
		require.NoError(t, e.blob.List(context.Background(), DeployPrefix(res.Drop.ID, res.Deploy.ID), func(blob.Info) error { n++; return nil }))
		return n
	}
	require.Eventually(t, func() bool { return uploaded() == 2 }, 5*time.Second, 2*time.Millisecond,
		"the entries land before the manifest, which is what the hold stops")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	e.svc.Shutdown(ctx)
	require.Less(t, time.Since(start), 5*time.Second, "Shutdown returns once the runs are cancelled")

	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "shutting down")
	_, err = e.st.Drops().GetBySlug(context.Background(), "slow")
	require.ErrorIs(t, err, store.ErrNotFound, "a failed first deploy frees its slug")
	require.Zero(t, uploaded(), "the objects a cancelled deploy had already uploaded are removed")
	release()
}

func TestShutdownWaitsForDeploysThatFinishInTime(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.user, "quick", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e.svc.Shutdown(ctx)
	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status)
}

// drainingNow reads the service's admission state under the mutex that guards it. The test file can
// reach the field, but not without the lock the race detector expects.
func drainingNow(s *Service) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

// A deploy that arrives while a drain is completing is refused rather than admitted. This is the
// concurrency rule the drain rests on: Shutdown waits on the WaitGroup while the listeners are still
// draining, so an upload request can still reach Create, and sync.WaitGroup panics when an Add takes
// the counter off zero as a Wait is releasing its waiters. Admission and registration happen together
// under the mutex Shutdown closes admission with, so the Add cannot happen at all once the drain has
// begun. Nothing here depends on hitting that window: the refusal is a state, not a race.
func TestCreateIsRefusedWhileTheDrainIsCompleting(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("")
	res, err := e.create(t, e.user, "admitted", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)

	// A drain with a budget it will not need: it closes admission, then waits for the run above.
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		e.svc.Shutdown(ctx)
	}()
	require.Eventually(t, func() bool { return drainingNow(e.svc) }, 5*time.Second, time.Millisecond,
		"Shutdown must close admission before it waits, or the wait it does can be raced by a registration")

	_, err = e.create(t, e.user, "refused", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, ErrDraining, "a deploy registering while the drain completes must be refused")
	_, err = e.st.Drops().GetBySlug(context.Background(), "refused")
	require.ErrorIs(t, err, store.ErrNotFound, "and it leaves no row behind")

	release()
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not return once the run it was waiting for had finished")
	}
	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status, "the deploy admitted before the drain still finished")
}

// Once the drain is over the refusal stands for the rest of the process's life, on both entry points.
// A replica that has drained must not start work its own Wait has already returned from.
func TestCreateAndRedeployAreRefusedOnceTheDrainIsOver(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.create(t, e.user, "existing", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	drop, err := e.st.Drops().GetBySlug(ctx, "existing")
	require.NoError(t, err)

	e.svc.Shutdown(ctx) // nothing is in flight, so this returns as soon as it has closed admission

	_, err = e.create(t, e.user, "late", "", zfile{name: "index.html", body: "x"})
	require.ErrorIs(t, err, ErrDraining)
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.ErrorIs(t, err, ErrDraining)
	deps, err := e.st.Deploys().ListByDrop(ctx, drop.ID)
	require.NoError(t, err)
	require.Len(t, deps, 1, "a refused deploy writes no row")
}

// A run admitted before the drain began can still reach track after the sweep has cancelled the runs
// it found, because admit registers the run and the goroutine that registers its cancel starts a
// moment later. track cancels it there, so it gives up on its first blocking call instead of
// uploading into a process that is leaving.
//
// One run is held in flight for the whole of Shutdown. With nothing in flight the WaitGroup is
// already at zero when Shutdown reaches its select, both of its cases are then ready, and Go picks
// between them uniformly: the clean path returns without setting the cancelled flag and this test
// fails for no reason. The hold keeps the WaitGroup off zero, so the expired budget is the only case
// that can be ready and the sweep is reached by construction rather than by timing.
func TestTrackCancelsARunThatRegistersAfterTheSweep(t *testing.T) {
	e := newEnv(t, 4)
	release := e.blob.Hold("")
	defer release()
	held, err := e.create(t, e.user, "held", "", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)

	expired, cancel := context.WithCancel(context.Background())
	cancel()
	e.svc.Shutdown(expired)

	// The held run was cancelled and recorded as failed, which is what proves the sweep ran rather
	// than the clean path: only the sweep cancels a run, and only a cancelled run fails this way.
	d, err := e.st.Deploys().Get(context.Background(), held.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Contains(t, d.Error, "shutting down")

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	e.svc.track("01LATE", runCancel)
	require.ErrorIs(t, runCtx.Err(), context.Canceled, "a run registering after the sweep must be cancelled as it registers")
	e.svc.untrack("01LATE")
}

// --- Task 9: drafts and Publish ---------------------------------------------------------------

// stalePublishList wraps a store whose ListByDrop answers with one deploy's status set to something
// the stored row no longer holds. That is the row another writer moved between Publish's read of
// the version list and the conditional write swap makes from it. Posing the read is what lets a
// test hold that write to its condition without staging the interleaving. lifecycletest.StaleDeploy
// poses a Get for the same reason and says the rest; Publish reads its candidates through
// ListByDrop, which is why this is here rather than there.
//
// The pose reaches inside transactions, because that is where Publish reads.
type stalePublishList struct {
	store.Store
	id     string
	status store.DeployStatus
}

func (s *stalePublishList) Deploys() store.DeployRepo {
	return &stalePublishDeploys{DeployRepo: s.Store.Deploys(), owner: s}
}

func (s *stalePublishList) Tx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Tx(ctx, func(tx store.Store) error {
		return fn(&stalePublishList{Store: tx, id: s.id, status: s.status})
	})
}

func (s *stalePublishList) Savepoint(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Savepoint(ctx, func(tx store.Store) error {
		return fn(&stalePublishList{Store: tx, id: s.id, status: s.status})
	})
}

type stalePublishDeploys struct {
	store.DeployRepo
	owner *stalePublishList
}

func (d *stalePublishDeploys) ListByDrop(ctx context.Context, dropID string) ([]store.Deploy, error) {
	rows, err := d.DeployRepo.ListByDrop(ctx, dropID)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].ID == d.owner.id {
			rows[i].Status = d.owner.status
		}
	}
	return rows, nil
}

// dropState is the whole of what a publish may move: the pointer and the expiry window. A refusal
// has to leave both exactly as it found them, and comparing the pair is how each refusal below says
// so rather than each one spelling out two assertions of its own.
type dropState struct {
	current   string
	expiresAt *time.Time
	deleted   bool
}

func snapshotDrop(t *testing.T, e *env, id string) dropState {
	t.Helper()
	s, err := e.st.Drops().Get(context.Background(), id)
	require.NoError(t, err)
	st := dropState{expiresAt: s.ExpiresAt, deleted: s.DeletedAt != nil}
	if s.CurrentDeployID != nil {
		st.current = *s.CurrentDeployID
	}
	return st
}

// deployStates is every deploy of a drop by id, so a refusal can be shown to have written no status
// and no superseded_at either, not merely to have left the pointer alone.
func deployStates(t *testing.T, e *env, dropID string) map[string]store.Deploy {
	t.Helper()
	rows, err := e.st.Deploys().ListByDrop(context.Background(), dropID)
	require.NoError(t, err)
	out := map[string]store.Deploy{}
	for _, d := range rows {
		out[d.ID] = d
	}
	return out
}

func TestDraftUploadLeavesTheDropUnpublished(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	body, n := zipBody(t, zfile{name: "index.html", body: "draft"})
	res, err := e.svc.Create(ctx, Request{Type: store.TypeSite, Principal: e.user, Slug: "drafty", Retention: "30d", Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()

	dep, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployReady, dep.Status)
	require.NotNil(t, dep.FinishedAt)
	require.Equal(t, 1, dep.FileCount, "the row carries what was uploaded")
	require.Nil(t, dep.LeaseUntil)
	drop, err := e.st.Drops().GetBySlug(ctx, "drafty")
	require.NoError(t, err)
	require.Nil(t, drop.CurrentDeployID, "nothing is live")
	require.True(t, drop.ExpiresAt.Equal(e.now.Add(30*24*time.Hour)), "the expiry set at creation stands; a draft does not reset it")
	require.Nil(t, drop.DeletedAt, "a draft is a success, not a failed first deploy")

	// The objects are there to be published later, which is what makes the row's file count mean
	// something: a draft uploads exactly as a publishing deploy does and only the flip differs.
	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, dep.ID))
	require.NoError(t, err)
}

// TestDraftRedeployLeavesTheLiveVersionAlone is the other half of the first deploy case: here the
// pointer is not null, so a draft that touched the drop row would be visible as a moved pointer, a
// superseded live version or a reset clock rather than as a pointer that went from null to null.
func TestDraftRedeployLeavesTheLiveVersionAlone(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "sideline", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "sideline")
	before := snapshotDrop(t, e, drop.ID)

	later := e.now.Add(48 * time.Hour)
	e.svc.Now = func() time.Time { return later }
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	draft, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()

	require.Equal(t, before, snapshotDrop(t, e, drop.ID), "a draft touches no column of the drop row")
	live, _ := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.Equal(t, store.DeployLive, live.Status, "the live version stays live")
	require.Nil(t, live.SupersededAt)
	kept, _ := e.st.Deploys().Get(ctx, draft.Deploy.ID)
	require.Equal(t, store.DeployReady, kept.Status)
	require.Nil(t, kept.LeaseUntil)
}

func TestPublishSwapsToAKeptVersion(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "swap", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "swap")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	later := e.now.Add(48 * time.Hour)
	e.svc.Now = func() time.Time { return later }
	var changed []string
	e.svc.OnChange = func(s string) { changed = append(changed, s) }
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false))

	drop, _ = e.st.Drops().GetBySlug(ctx, "swap")
	require.Equal(t, first.Deploy.ID, *drop.CurrentDeployID, "the pointer moved back to v1")
	require.True(t, drop.ExpiresAt.Equal(later.Add(30*24*time.Hour)), "publishing resets the clock like any deploy")
	v1, _ := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.Equal(t, store.DeployLive, v1.Status)
	require.Nil(t, v1.SupersededAt, "a version that is live again is not dated as superseded")
	v2, _ := e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.Equal(t, store.DeploySuperseded, v2.Status)
	require.NotNil(t, v2.SupersededAt)
	require.True(t, v2.SupersededAt.Equal(later))
	require.Equal(t, []string{"swap"}, changed, "the slug cache is told")

	// And forward again: a superseded version newer than the live one publishes the same way.
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, second.Deploy.ID, false))
	drop, _ = e.st.Drops().GetBySlug(ctx, "swap")
	require.Equal(t, second.Deploy.ID, *drop.CurrentDeployID)
	v1, _ = e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.Equal(t, store.DeploySuperseded, v1.Status, "the version it moved off is superseded in turn")
	v2, _ = e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.Equal(t, store.DeployLive, v2.Status)
	require.Nil(t, v2.SupersededAt, "the date came off with the status")
}

func TestPublishADraftOnANeverPublishedDrop(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	body, n := zipBody(t, zfile{name: "index.html", body: "draft"})
	res, err := e.svc.Create(ctx, Request{Type: store.TypeSite, Principal: e.user, Slug: "first-draft", Retention: "7d", Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "first-draft")
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, res.Deploy.ID, false))
	drop, _ = e.st.Drops().GetBySlug(ctx, "first-draft")
	require.Equal(t, res.Deploy.ID, *drop.CurrentDeployID, "the pointer goes from null to an id, once")
	dep, _ := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.Equal(t, store.DeployLive, dep.Status)
}

func TestPublishRefusals(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "refuse", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "refuse")

	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrAlreadyLive)
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, "01J000000000000000000000NO", false), store.ErrNotFound)

	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()
	// A purged version cannot come back.
	v1, _ := e.st.Deploys().Get(ctx, first.Deploy.ID)
	purged := e.now
	v1.PurgedAt = &purged
	require.NoError(t, e.st.Deploys().Update(ctx, v1))
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrVersionGone)

	// A failed deploy is not a version.
	failed := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeployFailed, Source: "api", CreatedBy: e.user.UserID, CreatedAt: e.now}
	require.NoError(t, e.st.Deploys().Create(ctx, failed))
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, failed.ID, false), ErrNotAVersion)

	// Another drop's deploy is not this drop's.
	_, err = e.create(t, e.user, "elsewhere", "30d", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	e.svc.Wait()
	other, _ := e.st.Drops().GetBySlug(ctx, "elsewhere")
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, other, second.Deploy.ID, false), store.ErrNotFound)

	// A pending deploy blocks publishing, as it blocks delete.
	lease := e.now.Add(time.Minute)
	pending := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeployPending, Source: "api", CreatedBy: e.user.UserID, CreatedAt: e.now, LeaseUntil: &lease}
	require.NoError(t, e.st.Deploys().Create(ctx, pending))
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, second.Deploy.ID, false), ErrPending)
}

// TestEachPublishRefusalIsItsOwnErrorAndWritesNothing is the assertion TestPublishRefusals does not
// make. That test proves each refusal is reachable and names the sentinel; this one proves the
// sentinels are five different facts rather than one error five names point at, and that a refusal
// leaves the drop row and every deploy row exactly as it found them. A refusal that swapped first
// and then reported would pass the test above and fail this one.
func TestEachPublishRefusalIsItsOwnErrorAndWritesNothing(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	live, err := e.create(t, e.user, "nowrite", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "nowrite")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	draft, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()

	// A purged draft, which is a different history from a version that was live and then superseded
	// and then purged: this one was never live, so nothing but the purge stands between it and a
	// publish. Both have to be refused.
	purgedDraft := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeployReady, Source: "api",
		CreatedBy: e.user.UserID, CreatedAt: e.now}
	require.NoError(t, e.st.Deploys().Create(ctx, purgedDraft))
	purgedDraft.PurgedAt = &e.now
	require.NoError(t, e.st.Deploys().Update(ctx, purgedDraft))
	failed := &store.Deploy{ID: ulid.Make().String(), DropID: drop.ID, Status: store.DeployFailed, Source: "api",
		CreatedBy: e.user.UserID, CreatedAt: e.now}
	require.NoError(t, e.st.Deploys().Create(ctx, failed))

	// The moved case has to be posed: see stalePublishList. The draft is listed as superseded, which
	// the stored row is not, so swap's conditional write on the target cannot fire.
	moved := e.svc.Store
	e.svc.Store = &stalePublishList{Store: e.st, id: draft.Deploy.ID, status: store.DeploySuperseded}

	cases := []struct {
		name   string
		target string
		want   error
		others []error
	}{
		{"already live", live.Deploy.ID, ErrAlreadyLive, []error{ErrVersionGone, ErrNotAVersion, ErrMoved, store.ErrNotFound}},
		{"purged draft", purgedDraft.ID, ErrVersionGone, []error{ErrAlreadyLive, ErrNotAVersion, ErrMoved, store.ErrNotFound}},
		{"failed is not a version", failed.ID, ErrNotAVersion, []error{ErrAlreadyLive, ErrVersionGone, ErrMoved, store.ErrNotFound}},
		{"unknown id", "01J000000000000000000000NO", store.ErrNotFound, []error{ErrAlreadyLive, ErrVersionGone, ErrNotAVersion, ErrMoved}},
		{"moved under the read", draft.Deploy.ID, ErrMoved, []error{ErrAlreadyLive, ErrVersionGone, ErrNotAVersion, store.ErrNotFound}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeDrop := snapshotDrop(t, e, drop.ID)
			beforeDeploys := deployStates(t, e, drop.ID)
			err := e.svc.Publish(ctx, e.user, drop, tc.target, false)
			require.ErrorIs(t, err, tc.want)
			for _, other := range tc.others {
				require.NotErrorIs(t, err, other, "the refusals are separate facts, not one error under five names")
			}
			require.Equal(t, beforeDrop, snapshotDrop(t, e, drop.ID), "a refused publish moves no pointer and resets no clock")
			require.Equal(t, beforeDeploys, deployStates(t, e, drop.ID), "a refused publish writes no deploy row")
		})
	}
	e.svc.Store = moved
}

// TestConcurrentPublishesLeaveExactlyOneLiveVersion is the race the transaction has to make
// harmless. Two publishes go at one drop at the same moment, each naming a different kept version,
// and whatever order they land in the drop must end on exactly one live deploy with the pointer on
// it. Two live rows, or a pointer back to null, is the failure this is here for.
//
// It asserts the outcome rather than the winner, because either one winning is correct and which one
// does is the scheduler's business. The errors are checked too: a loser may report ErrMoved or
// ErrAlreadyLive, and anything else means a publish failed for a reason this arrangement did not
// arrange.
func TestConcurrentPublishesLeaveExactlyOneLiveVersion(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "racy", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "racy")
	for _, v := range []string{"v2", "v3"} {
		body, n := zipBody(t, zfile{name: "index.html", body: v})
		_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
		require.NoError(t, err)
		e.svc.Wait()
	}
	rows, err := e.st.Deploys().ListByDrop(ctx, drop.ID)
	require.NoError(t, err)
	require.Len(t, rows, 3)

	// Two targets that are both publishable right now: the oldest, and the middle one.
	targets := []string{first.Deploy.ID, rows[1].ID}
	errs := make([]error, len(targets))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range targets {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			<-start
			errs[i] = e.svc.Publish(ctx, e.user, drop, id, false)
		}(i, id)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err == nil {
			continue
		}
		require.True(t, errors.Is(err, ErrMoved) || errors.Is(err, ErrAlreadyLive),
			"publish %d failed for an unarranged reason: %v", i, err)
	}
	after, err := e.st.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.NotNil(t, after.CurrentDeployID, "the pointer never goes back to null")
	rows, err = e.st.Deploys().ListByDrop(ctx, drop.ID)
	require.NoError(t, err)
	var liveIDs []string
	for _, d := range rows {
		if d.Status == store.DeployLive {
			liveIDs = append(liveIDs, d.ID)
		}
	}
	require.Len(t, liveIDs, 1, "exactly one deploy per drop may be live")
	require.Equal(t, liveIDs[0], *after.CurrentDeployID, "the pointer names the live one")
}

// TestPublishRefusesADeletedDrop pins the re-read inside the transaction. The caller's copy of the
// row says nothing about a delete that landed after it read one, exactly as Redeploy's does.
func TestPublishRefusesADeletedDrop(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	res, err := e.create(t, e.user, "gone", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "gone")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()
	require.NoError(t, e.st.Drops().SoftDelete(ctx, drop.ID, "user", e.now))

	err = e.svc.Publish(ctx, e.user, drop, res.Deploy.ID, false)
	require.ErrorIs(t, err, ErrDropDeleted)
	require.ErrorIs(t, err, store.ErrNotFound, "a deleted drop answers as an unknown one")
}

// TestADraftThatFinishedIsNotCleanedUpAsAFailure is the ready status arriving on the failure path.
// The one shape that puts a finished deploy there is a flip that committed and then lost its
// acknowledgement, which the run cannot tell from a flip that never happened; flipAck is that store.
//
// Before ready existed, every status the failure handler could meet was either a publication it had
// to leave alone or a pending row it owned. A draft adds a third: a row that is finished, never
// live, and whose objects are the whole point of keeping it. Treating it as a failure would delete
// them and leave a ready row promising a version that no longer has any files, which is exactly the
// state Publish's ErrVersionGone exists to keep off the wire, arrived at silently.
func TestADraftThatFinishedIsNotCleanedUpAsAFailure(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	ack := &flipAck{Store: e.st, err: errors.New("commit ack lost")}
	e.svc.Store = ack

	release := e.blob.Hold("")
	body, n := zipBody(t, zfile{name: "index.html", body: "draft"})
	res, err := e.svc.Create(ctx, Request{Type: store.TypeSite, Principal: e.user, Slug: "lostack", Retention: "30d", Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	// Armed once the pending row is written, so the flip's commit is the one whose acknowledgement
	// is lost rather than Create's own insert.
	ack.armed.Store(true)
	release()
	e.svc.Wait()

	dep, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployReady, dep.Status, "the flip committed; the row is not written back to failed")
	require.Empty(t, dep.Error)
	drop, err := e.st.Drops().GetBySlug(ctx, "lostack")
	require.NoError(t, err)
	require.Nil(t, drop.DeletedAt, "a drop holding a draft is not an unpublished one to free")
	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, res.Deploy.ID))
	require.NoError(t, err, "the draft's objects are what a later Publish serves; nothing here may remove them")

	// And the version really is publishable afterwards, which is the whole of what was at risk. The
	// posed store goes first: every transaction on it reports an error whatever it committed, which
	// would say nothing about this publish.
	e.svc.Store = e.st
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, res.Deploy.ID, false))
	drop, _ = e.st.Drops().GetBySlug(ctx, "lostack")
	require.Equal(t, res.Deploy.ID, *drop.CurrentDeployID)
}

// TestDraftAndPublishingDeploysAreCountedApart pins the outcome the run reports to metrics. A draft
// that finished is not a deploy that went live, and an operator reading one counter for both would
// have no way to see how much of the traffic never reached a visitor.
func TestDraftAndPublishingDeploysAreCountedApart(t *testing.T) {
	e := newEnv(t, 4)
	reg := prometheus.NewRegistry()
	e.svc.Metrics = obs.NewMetrics(reg)
	ctx := context.Background()

	_, err := e.create(t, e.user, "counted", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(ctx, "counted")
	require.NoError(t, err)
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()

	families, err := reg.Gather()
	require.NoError(t, err)
	counts := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "dropshelf_deploys_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "status" {
					counts[l.GetValue()] += m.GetCounter().GetValue()
				}
			}
		}
	}
	require.Equal(t, map[string]float64{string(store.DeployLive): 1, string(store.DeployReady): 1}, counts)
}

// TestPublishRefusesAVersionTheReaperHasClaimed is the window between the reaper's claim and the
// purge stamp it writes at the end. ClaimUnpurged leases the row and leaves its status alone, so a
// version claimed for purging still reads as superseded or ready, and purged_at, which is the only
// thing ErrVersionGone had to go on, is written after the objects are already deleted. Publishing in
// that window pointed a drop at an empty prefix and reported success.
//
// The lease is claimed here the way the reaper claims it, through the store, because internal/reaper
// imports this package and cannot be imported back.
func TestPublishRefusesAVersionTheReaperHasClaimed(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "claimed", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "claimed")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	later := e.now.Add(48 * time.Hour)
	e.svc.Now = func() time.Time { return later }
	claimed, err := e.st.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded},
		later, later, later.Add(5*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "the reaper has to have claimed v1 for this to be about anything")
	require.Equal(t, first.Deploy.ID, claimed[0].ID)
	// A claim with no purge started yet is refused on the lease alone.
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrVersionGone)

	// And the pass gets as far as emptying the prefix before it stamps purged_at, having stamped
	// purging_at first, as internal/reaper's purgeDeploys does.
	marked, err := e.st.Deploys().MarkPurging(ctx, first.Deploy.ID, later)
	require.NoError(t, err)
	require.True(t, marked)
	require.NoError(t, DeleteDeployObjects(ctx, e.blob, drop.ID, first.Deploy.ID))
	held, err := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeploySuperseded, held.Status, "the claim moves the lease and not the status")
	require.Nil(t, held.PurgedAt, "and the stamp comes after the objects, which is the whole window")
	require.NotNil(t, held.PurgingAt)

	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrVersionGone)
	after, err := e.st.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.Equal(t, second.Deploy.ID, *after.CurrentDeployID, "the pointer did not move")
	v1, _ := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.Equal(t, store.DeploySuperseded, v1.Status, "and the claimed row was not written at all")
	require.NotNil(t, v1.LeaseUntil, "the reaper's lease included")

	// The pass dies there. Its lease lapses, and the version, half or wholly emptied, still refuses:
	// purging_at outlives the lease, in Publish's read and in the statement that writes.
	lapsed := later.Add(10 * time.Minute)
	e.svc.Now = func() time.Time { return lapsed }
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrVersionGone)
	e.svc.Store = &staleLease{Store: e.st, id: first.Deploy.ID}
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrMoved,
		"a read that missed the stamp is refused by the write")
	e.svc.Store = e.st
	after, _ = e.st.Drops().Get(ctx, drop.ID)
	require.Equal(t, second.Deploy.ID, *after.CurrentDeployID, "the pointer never moved")
}

// TestALapsedClaimWithNoPurgeStartedIsPublishable is the other side: a claim whose pass never got as
// far as stamping purging_at deleted nothing, so once its lease lapses the version is a kept version
// like any other.
func TestALapsedClaimWithNoPurgeStartedIsPublishable(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "lapsed", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "lapsed")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	later := e.now.Add(48 * time.Hour)
	claimed, err := e.st.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded},
		later, later, later.Add(5*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)

	e.svc.Now = func() time.Time { return later.Add(10 * time.Minute) }
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false))
	after, _ := e.st.Drops().Get(ctx, drop.ID)
	require.Equal(t, first.Deploy.ID, *after.CurrentDeployID)
}

// TestPublishRefusalOfAClaimedVersionCannotBeRaced is the same refusal at the other end. The read
// above cannot see a claim that commits after it, so the statement that writes carries the condition
// too. The claim is posed rather than committed mid-transaction; the staged half, where the claim
// really does land in the gap, is TestAPublishRacingTheReapersClaim in interleaving_test.go.
func TestPublishRefusalOfAClaimedVersionCannotBeRaced(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "raceclaim", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "raceclaim")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	later := e.now.Add(48 * time.Hour)
	e.svc.Now = func() time.Time { return later }
	claimed, err := e.st.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded},
		later, later, later.Add(5*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)

	// The list Publish decides from, posed to answer as it did before the claim: unleased, and the
	// status the row still holds. Only the statement can refuse this one.
	e.svc.Store = &staleLease{Store: e.st, id: first.Deploy.ID}
	require.ErrorIs(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false), ErrMoved)
	after, err := e.st.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.Equal(t, second.Deploy.ID, *after.CurrentDeployID, "the pointer did not move")
	rows, err := e.st.Deploys().ListByDrop(ctx, drop.ID)
	require.NoError(t, err)
	for _, d := range rows {
		if d.ID == first.Deploy.ID {
			require.Equal(t, store.DeploySuperseded, d.Status)
			require.NotNil(t, d.LeaseUntil, "the reaper's claim survived the refused publish")
		}
		if d.ID == second.Deploy.ID {
			require.Equal(t, store.DeployLive, d.Status, "and the transaction rolled back whole")
			require.Nil(t, d.SupersededAt)
		}
	}
}

// staleLease wraps a store whose deploy list answers with one row's lease cleared, which is what the
// list returned before the reaper's claim committed. It is the posed half of the same gap
// stalePublishList poses for a status, and lifecycletest.StaleDeploy says what posing a read does
// and does not establish.
type staleLease struct {
	store.Store
	id string
}

func (s *staleLease) Deploys() store.DeployRepo {
	return &staleLeaseDeploys{DeployRepo: s.Store.Deploys(), owner: s}
}

func (s *staleLease) Tx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Tx(ctx, func(tx store.Store) error {
		return fn(&staleLease{Store: tx, id: s.id})
	})
}

func (s *staleLease) Savepoint(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Savepoint(ctx, func(tx store.Store) error {
		return fn(&staleLease{Store: tx, id: s.id})
	})
}

type staleLeaseDeploys struct {
	store.DeployRepo
	owner *staleLease
}

func (d *staleLeaseDeploys) ListByDrop(ctx context.Context, dropID string) ([]store.Deploy, error) {
	rows, err := d.DeployRepo.ListByDrop(ctx, dropID)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].ID == d.owner.id {
			rows[i].LeaseUntil = nil
			rows[i].PurgingAt = nil
		}
	}
	return rows, nil
}

// staleDropPointer wraps a store whose first drop read inside a transaction answers with a pointer
// the row no longer holds. That is a flip's own drop read once a publish has committed between it
// and the deploy list that follows, and only the first read is posed, so the one swap makes after
// its pointer write still reads the real row.
//
// Posing it is what makes the case deterministic, and the interleaving it stands in for is driven
// for real in TestAFlipRecoversFromAPublishThatCommittedInsideIt, with a READ COMMITTED re-read
// that takes no row lock. So this test states the expectation and that one establishes it is
// reachable, which is the division lifecycletest.StaleDeploy describes for a posed deploy read.
// Keeping both is worth it here because this one is deterministic and the driven one rests on a
// Gap's timing, and the rule they share is the one that decides whether a user's upload survives
// somebody else publishing first.
type staleDropPointer struct {
	store.Store
	pointer *string
	posed   *atomic.Int32
	inTx    bool
}

// Drops poses only inside a transaction, because that is where the flip's read is. Redeploy's
// pre-flight reads the row outside one, and posing that would refuse the deploy for a different
// reason and prove nothing.
func (s *staleDropPointer) Drops() store.DropRepo {
	if !s.inTx {
		return s.Store.Drops()
	}
	return &staleDropPointerDrops{DropRepo: s.Store.Drops(), owner: s}
}

func (s *staleDropPointer) Tx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Tx(ctx, func(tx store.Store) error {
		return fn(&staleDropPointer{Store: tx, pointer: s.pointer, posed: s.posed, inTx: true})
	})
}

func (s *staleDropPointer) Savepoint(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Savepoint(ctx, func(tx store.Store) error {
		return fn(&staleDropPointer{Store: tx, pointer: s.pointer, posed: s.posed, inTx: true})
	})
}

type staleDropPointerDrops struct {
	store.DropRepo
	owner *staleDropPointer
}

func (r *staleDropPointerDrops) Get(ctx context.Context, id string) (*store.Drop, error) {
	got, err := r.DropRepo.Get(ctx, id)
	// Only the first in-transaction read is posed: swap makes another after its pointer write, to
	// recompute the retention window, and that one has to see the real row.
	if err != nil || r.owner.posed.Add(1) != 1 {
		return got, err
	}
	out := *got
	out.CurrentDeployID = r.owner.pointer
	return &out, nil
}

// TestAFlipWithAStalePointerStillPublishes is the regression the pointer condition must not cause,
// stated with a posed read. swap takes what it expects the pointer to be from its own deploy list
// and not from the drop row its caller read, because those two reads are not the same moment: a
// flip reads the drop row, then the deploy rows, and a publish committing in between leaves it
// holding a pointer that names a deploy which is superseded now. That publish is driven for real in
// TestAFlipRecoversFromAPublishThatCommittedInsideIt.
//
// For a publish, being refused there is a retry. For a flip it is a failed upload, because run
// treats any error from flip as the deploy failing: the row is marked failed and DeleteDeployObjects
// empties the prefix the upload has just written. Somebody else publishing a moment earlier must not
// destroy a user's upload, so the flip recovers instead, superseding whatever its fresh list says is
// live and expecting that.
func TestAFlipWithAStalePointerStillPublishes(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	first, err := e.create(t, e.user, "stalepointer", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "stalepointer")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	second, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()

	// The flip's drop read says the drop still points at v1, which is what it would have said had it
	// been made before the publication that moved the pointer to v2.
	var posed atomic.Int32
	e.svc.Store = &staleDropPointer{Store: e.st, pointer: &first.Deploy.ID, posed: &posed}
	body, n = zipBody(t, zfile{name: "index.html", body: "v3"})
	third, err := e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()
	require.GreaterOrEqual(t, posed.Load(), int32(1), "the flip's drop read has to have been posed for this to be about anything")

	done, err := e.st.Deploys().Get(ctx, third.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, done.Status, "an upload does not fail because somebody else published first")
	require.Empty(t, done.Error)
	_, err = e.blob.Head(ctx, ManifestKey(drop.ID, third.Deploy.ID))
	require.NoError(t, err, "and nothing deleted the objects it had just written")

	after, err := e.st.Drops().Get(ctx, drop.ID)
	require.NoError(t, err)
	require.Equal(t, third.Deploy.ID, *after.CurrentDeployID)
	v2, err := e.st.Deploys().Get(ctx, second.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeploySuperseded, v2.Status, "the deploy that was really live is the one it superseded")
	require.NotNil(t, v2.SupersededAt)
	v1, err := e.st.Deploys().Get(ctx, first.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeploySuperseded, v1.Status)
}

// storeDrivers is the one driver every test in this file runs on. It stays a table so a second
// driver, if there is ever one, is one more row rather than a rewrite of every test.
var storeDrivers = []struct {
	name string
	open func(*testing.T) store.Store
}{
	{"postgres", lifecycletest.Postgres},
}

// member creates a second member in e's store, with an id unique to the environment for the reason
// newEnvOn gives its own.
func member(t *testing.T, e *env, email string) auth.Principal {
	t.Helper()
	u := &store.User{ID: ulid.Make().String(), Email: email, Name: email, CreatedAt: e.now, LastLoginAt: e.now}
	require.NoError(t, e.st.Users().Create(context.Background(), u))
	return auth.Principal{UserID: u.ID, Email: u.Email, Kind: auth.KindSession}
}

func (e *env) redeploy(t *testing.T, p auth.Principal, drop *store.Drop, draft bool, files ...zfile) (*Result, error) {
	body, n := zipBody(t, files...)
	return e.svc.Redeploy(context.Background(), drop, Request{Type: store.TypeSite, Principal: p, Body: body, ContentLength: n, Source: "api", Draft: draft})
}

func (e *env) draft(t *testing.T, p auth.Principal, slugName string, files ...zfile) (*Result, error) {
	body, n := zipBody(t, files...)
	return e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: p, Slug: slugName, Retention: "7d", Body: body, ContentLength: n, Source: "api", Draft: true})
}

// requireQuotaRefusal asserts err is the storage quota's refusal and carries the two numbers the 403
// names.
func requireQuotaRefusal(t *testing.T, err error, limit, used int64) {
	t.Helper()
	require.ErrorIs(t, err, ErrByteQuota)
	var qe *QuotaError
	require.ErrorAs(t, err, &qe)
	require.Equal(t, &QuotaError{Limit: limit, Used: used}, qe)
}

func TestByteQuotaRefusesADeclaredTotalOverTheBudget(t *testing.T) {
	for _, drv := range storeDrivers {
		t.Run(drv.name, func(t *testing.T) {
			e := newEnvOn(t, drv.open(t), 4)
			ctx := context.Background()
			e.svc.MaxLiveBytesPerUser = 300
			e.svc.MaxDropsPerUser = 0
			// 200 bytes live, then a second drop declaring 150 more: 350 > 300.
			_, err := e.create(t, e.user, "first", "7d", zfile{name: "index.html", body: strings.Repeat("a", 200)})
			require.NoError(t, err)
			e.svc.Wait()
			_, err = e.create(t, e.user, "second", "7d", zfile{name: "index.html", body: strings.Repeat("b", 150)})
			requireQuotaRefusal(t, err, 300, 200)
			_, err = e.st.Drops().GetBySlug(ctx, "second")
			require.ErrorIs(t, err, store.ErrNotFound, "a refused upload leaves no row behind")

			// Exactly the rest of the quota fits.
			_, err = e.create(t, e.user, "second", "7d", zfile{name: "index.html", body: strings.Repeat("b", 100)})
			require.NoError(t, err)
			e.svc.Wait()

			// A redeploy of the first drop to 200 bytes is within budget, because its own 200 no
			// longer count; to 201 it is not.
			drop, err := e.st.Drops().GetBySlug(ctx, "first")
			require.NoError(t, err)
			_, err = e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: strings.Repeat("c", 201)})
			requireQuotaRefusal(t, err, 300, 100)
			res, err := e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: strings.Repeat("c", 200)})
			require.NoError(t, err)
			e.svc.Wait()
			d, err := e.st.Deploys().Get(ctx, res.Deploy.ID)
			require.NoError(t, err)
			require.Equal(t, store.DeployLive, d.Status)

			// A full quota refuses before the body is read, and an admin is exempt.
			_, err = e.create(t, e.user, "third", "7d", zfile{name: "index.html", body: "x"})
			requireQuotaRefusal(t, err, 300, 300)
			_, err = e.create(t, e.admin, "admins", "7d", zfile{name: "index.html", body: strings.Repeat("d", 500)})
			require.NoError(t, err, "admins are exempt")
			e.svc.Wait()
		})
	}
}

func TestByteQuotaReservesAnUploadInFlight(t *testing.T) {
	for _, drv := range storeDrivers {
		t.Run(drv.name, func(t *testing.T) {
			e := newEnvOn(t, drv.open(t), 4)
			ctx := context.Background()
			e.svc.MaxLiveBytesPerUser = 300
			release := e.blob.Hold("")
			held, err := e.create(t, e.user, "held", "7d", zfile{name: "index.html", body: strings.Repeat("a", 200)})
			require.NoError(t, err)
			require.NoError(t, e.blob.Arrived(ctx))
			dep, err := e.st.Deploys().Get(ctx, held.Deploy.ID)
			require.NoError(t, err)
			require.Equal(t, int64(200), dep.ReservedBytes, "a publishing upload reserves its declared total")

			// The upload is not live yet, and its 200 bytes are held against the quota all the same.
			_, err = e.create(t, e.user, "second", "7d", zfile{name: "index.html", body: strings.Repeat("b", 150)})
			requireQuotaRefusal(t, err, 300, 200)

			release()
			e.svc.Wait()
			// Once it is live the same bytes count once, as the current deploy's.
			_, err = e.create(t, e.user, "second", "7d", zfile{name: "index.html", body: strings.Repeat("b", 101)})
			requireQuotaRefusal(t, err, 300, 200)
			_, err = e.create(t, e.user, "second", "7d", zfile{name: "index.html", body: strings.Repeat("b", 100)})
			require.NoError(t, err)
			e.svc.Wait()
		})
	}
}

// Drafts make nothing live, so an upload of one is never charged and reserves nothing; publishing
// one, or rolling back to a kept version, is what makes bytes live, and that is checked instead.
func TestByteQuotaChargesAPublishAndNotADraft(t *testing.T) {
	for _, drv := range storeDrivers {
		t.Run(drv.name, func(t *testing.T) {
			e := newEnvOn(t, drv.open(t), 4)
			ctx := context.Background()
			e.svc.MaxLiveBytesPerUser = 300
			e.svc.MaxDropsPerUser = 0
			// "roll" has a kept version of 250 behind a live one of 50; "other" holds 200 live.
			big, err := e.create(t, e.user, "roll", "7d", zfile{name: "index.html", body: strings.Repeat("a", 250)})
			require.NoError(t, err)
			e.svc.Wait()
			drop, err := e.st.Drops().GetBySlug(ctx, "roll")
			require.NoError(t, err)
			_, err = e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: strings.Repeat("b", 50)})
			require.NoError(t, err)
			e.svc.Wait()
			_, err = e.create(t, e.user, "other", "7d", zfile{name: "index.html", body: strings.Repeat("c", 200)})
			require.NoError(t, err)
			e.svc.Wait()

			// Rolling back makes 250 live beside the other drop's 200: 450 > 300. The live 50 it
			// replaces does not count.
			requireQuotaRefusal(t, e.svc.Publish(ctx, e.user, drop, big.Deploy.ID, false), 300, 200)
			require.NoError(t, e.svc.Publish(ctx, e.admin, drop, big.Deploy.ID, false), "admins are exempt")

			// A draft of 280 bytes is admitted with 250 + 200 already live, and holds nothing.
			draft, err := e.redeploy(t, e.user, drop, true, zfile{name: "index.html", body: strings.Repeat("d", 280)})
			require.NoError(t, err)
			e.svc.Wait()
			dep, err := e.st.Deploys().Get(ctx, draft.Deploy.ID)
			require.NoError(t, err)
			require.Equal(t, store.DeployReady, dep.Status)
			require.Zero(t, dep.ReservedBytes, "a draft reserves nothing")
			requireQuotaRefusal(t, e.svc.Publish(ctx, e.user, drop, draft.Deploy.ID, false), 300, 200)

			// A new drop's first draft is admitted by the same rule, with the quota already past, and
			// its publish is refused.
			nd, err := e.draft(t, e.user, "fresh", zfile{name: "index.html", body: strings.Repeat("e", 100)})
			require.NoError(t, err)
			e.svc.Wait()
			fresh, err := e.st.Drops().GetBySlug(ctx, "fresh")
			require.NoError(t, err)
			requireQuotaRefusal(t, e.svc.Publish(ctx, e.user, fresh, nd.Deploy.ID, false), 300, 450)
			fresh, err = e.st.Drops().Get(ctx, fresh.ID)
			require.NoError(t, err)
			require.Nil(t, fresh.CurrentDeployID, "a refused publish moves nothing")
		})
	}
}

func TestAMembersOwnLimitsWin(t *testing.T) {
	for _, drv := range storeDrivers {
		t.Run(drv.name, func(t *testing.T) {
			e := newEnvOn(t, drv.open(t), 4)
			ctx := context.Background()
			e.svc.MaxLiveBytesPerUser = 100
			e.svc.MaxDropsPerUser = 1
			big, three := int64(10_000), 3
			require.NoError(t, e.st.Quotas().Set(ctx, &store.Quota{UserID: e.user.UserID, MaxDrops: &three, MaxLiveBytes: &big}))
			_, err := e.create(t, e.user, "roomy", "7d", zfile{name: "index.html", body: strings.Repeat("a", 500)})
			require.NoError(t, err, "the member's own 10000 bytes outrank the instance's 100")
			e.svc.Wait()
			_, err = e.create(t, e.user, "two", "7d", zfile{name: "index.html", body: "x"})
			require.NoError(t, err, "the member's own 3 drops outrank the instance's 1")
			e.svc.Wait()

			// A member with no limits of their own gets the instance's quota, and an own limit of zero is unlimited.
			bob := member(t, e, "bob@example.com")
			_, err = e.create(t, bob, "bobs", "7d", zfile{name: "index.html", body: strings.Repeat("b", 500)})
			requireQuotaRefusal(t, err, 100, 0)
			zero := int64(0)
			require.NoError(t, e.st.Quotas().Set(ctx, &store.Quota{UserID: bob.UserID, MaxLiveBytes: &zero}))
			_, err = e.create(t, bob, "bobs", "7d", zfile{name: "index.html", body: strings.Repeat("b", 500)})
			require.NoError(t, err)
			e.svc.Wait()
		})
	}
}

func TestDeleteRefusesAPendingDeployAndFreesTheSlug(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	release := e.blob.Hold("")
	res, err := e.create(t, e.user, "gone", "7d", zfile{name: "index.html", body: "x"})
	require.NoError(t, err)
	require.NoError(t, e.blob.Arrived(ctx))
	var changed []string
	e.svc.OnChange = func(s string) { changed = append(changed, s) }
	require.ErrorIs(t, e.svc.Delete(ctx, res.Drop), ErrPending, "the first deploy is still running")
	require.Empty(t, changed, "a refused delete changes nothing")
	release()
	e.svc.Wait()

	changed = nil
	require.ErrorIs(t, e.svc.Delete(ctx, res.Drop), ErrArchiveConflict, "the first version has since gone live")
	require.Empty(t, changed)
	published, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.NoError(t, e.svc.Delete(ctx, published))
	require.Equal(t, []string{"gone"}, changed)
	_, err = e.st.Drops().GetBySlug(ctx, "gone")
	require.ErrorIs(t, err, store.ErrNotFound)
	row, err := e.st.Drops().Get(ctx, res.Drop.ID)
	require.NoError(t, err)
	require.NotNil(t, row.DeletedAt, "a soft delete: the row stays for the reaper to purge")
	require.Equal(t, store.ReasonDeleted, row.DeletedReason)

	// The slug is free at once.
	_, err = e.create(t, e.user, "gone", "7d", zfile{name: "index.html", body: "y"})
	require.NoError(t, err)
	e.svc.Wait()
	require.ErrorIs(t, e.svc.Delete(ctx, res.Drop), store.ErrNotFound, "a drop already deleted is not deleted twice")
}

// createTyped is a create whose type the test chooses, empty included.
func (e *env) createTyped(t *testing.T, typ, slugName string) (*Result, error) {
	body, n := zipBody(t, zfile{name: "index.html", body: "<h1>"})
	return e.svc.Create(context.Background(), Request{Principal: e.user, Type: typ, Slug: slugName, Body: body, ContentLength: n, Source: "api"})
}

// redeployTyped is a redeploy that names a type, as a client copying its create call would.
func (e *env) redeployTyped(t *testing.T, d *store.Drop, typ string) (*Result, error) {
	body, n := zipBody(t, zfile{name: "index.html", body: "<h2>"})
	return e.svc.Redeploy(context.Background(), d, Request{Principal: e.user, Type: typ, Body: body, ContentLength: n, Source: "api"})
}

func TestCreateRequiresAKnownType(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.createTyped(t, "", "untyped")
	require.ErrorIs(t, err, ErrUnknownType)
	_, err = e.createTyped(t, "bogus", "unknown")
	require.ErrorIs(t, err, ErrUnknownType)
	_, err = e.st.Drops().GetBySlug(context.Background(), "untyped")
	require.ErrorIs(t, err, store.ErrNotFound, "a refused type writes nothing")
}

func TestCreateStoresTheType(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.createTyped(t, store.TypeSite, "typed")
	require.NoError(t, err)
	e.svc.Wait()
	require.Equal(t, store.TypeSite, res.Drop.Type)
	got, err := e.st.Drops().GetBySlug(context.Background(), "typed")
	require.NoError(t, err)
	require.Equal(t, store.TypeSite, got.Type)
}

func TestRedeployRefusesADifferentType(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.createTyped(t, store.TypeSite, "fixed")
	require.NoError(t, err)
	e.svc.Wait()

	_, err = e.redeployTyped(t, res.Drop, "bogus")
	require.ErrorIs(t, err, ErrUnknownType, "a type the instance does not know is unknown, not a change")

	// With a type registered for this test, naming it is a change of type, refused before anything
	// is written.
	saved := store.Types
	store.Types = []string{store.TypeSite, "testonly"}
	t.Cleanup(func() { store.Types = saved })
	_, err = e.redeployTyped(t, res.Drop, "testonly")
	require.ErrorIs(t, err, ErrTypeMismatch)
	store.Types = saved

	_, err = e.redeployTyped(t, res.Drop, store.TypeSite)
	require.NoError(t, err, "the drop's own type is accepted and changes nothing")
	e.svc.Wait()

	_, err = e.redeployTyped(t, res.Drop, "")
	require.NoError(t, err, "a redeploy needs no type")
	e.svc.Wait()
}

// TestAnEditorsDeployIsChargedToTheOwner: an editor deploys into the owner's drop, so the owner's
// storage quota decides, never the editor's own (design 2026-10-04 section 8).
func TestAnEditorsDeployIsChargedToTheOwner(t *testing.T) {
	for _, drv := range storeDrivers {
		t.Run(drv.name, func(t *testing.T) {
			e := newEnvOn(t, drv.open(t), 4)
			ctx := context.Background()
			e.svc.MaxLiveBytesPerUser = 0
			ownerCap := int64(300)
			require.NoError(t, e.st.Quotas().Set(ctx, &store.Quota{UserID: e.user.UserID, MaxLiveBytes: &ownerCap}))
			_, err := e.create(t, e.user, "shared", "7d", zfile{name: "index.html", body: strings.Repeat("a", 200)})
			require.NoError(t, err)
			e.svc.Wait()

			ed := member(t, e, "editor@example.com")
			drop, err := e.st.Drops().GetBySlug(ctx, "shared")
			require.NoError(t, err)
			require.NoError(t, e.st.Grants().Add(ctx, &store.Grant{DropID: drop.ID, Email: ed.Email, Role: store.RoleEditor, AddedBy: e.user.UserID, AddedAt: e.now}))
			// The editor's own quota is tiny: if it were the one consulted, every upload below would fail.
			tiny := int64(10)
			require.NoError(t, e.st.Quotas().Set(ctx, &store.Quota{UserID: ed.UserID, MaxLiveBytes: &tiny}))

			_, err = e.redeploy(t, ed, drop, false, zfile{name: "index.html", body: strings.Repeat("b", 301)})
			requireQuotaRefusal(t, err, 300, 0)
			_, err = e.redeploy(t, ed, drop, false, zfile{name: "index.html", body: strings.Repeat("b", 300)})
			require.NoError(t, err, "within the owner's quota, whatever the editor's own is")
			e.svc.Wait()

			// A publish by the editor is checked against the owner's quota too: a 301-byte draft is kept,
			// and making it live is refused; a 300-byte one goes live.
			big, err := e.redeploy(t, ed, drop, true, zfile{name: "index.html", body: strings.Repeat("c", 301)})
			require.NoError(t, err, "a draft is never charged")
			e.svc.Wait()
			requireQuotaRefusal(t, e.svc.Publish(ctx, ed, drop, big.Deploy.ID, false), 300, 0)
			fits, err := e.redeploy(t, ed, drop, true, zfile{name: "index.html", body: strings.Repeat("d", 300)})
			require.NoError(t, err)
			e.svc.Wait()
			require.NoError(t, e.svc.Publish(ctx, ed, drop, fits.Deploy.ID, false), "the owner's quota, not the editor's")

			viewer := member(t, e, "viewer@example.com")
			require.NoError(t, e.st.Grants().Add(ctx, &store.Grant{DropID: drop.ID, Email: viewer.Email, AddedBy: e.user.UserID, AddedAt: e.now}))
			_, err = e.redeploy(t, viewer, drop, false, zfile{name: "index.html", body: "x"})
			require.ErrorIs(t, err, ErrForbidden, "a viewer does not deploy")
		})
	}
}

// TestPrivateIsAVisibility: private is the third value (design 2026-10-18 section 4), and a word
// that is none of the three is refused with the sentence naming all three.
func TestPrivateIsAVisibility(t *testing.T) {
	e := newEnv(t, 4)
	body, n := zipBody(t, zfile{name: "index.html", body: "x"})
	res, err := e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.user, Slug: "own-eyes", Visibility: "private", Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	require.Equal(t, store.VisibilityPrivate, res.Drop.Visibility)
	e.svc.Wait()
	require.NoError(t, CheckVisibility(store.VisibilityRestricted))
	require.NoError(t, CheckVisibility(store.VisibilityPublic))
	require.NoError(t, CheckVisibility(store.VisibilityPrivate))
	require.ErrorIs(t, CheckVisibility("friends"), ErrInvalidVisibility)
	require.Contains(t, CheckVisibility("friends").Error(), "public, restricted or private")
}

const pageWithMeta = `<!doctype html><html><head><title>Lunch vote</title><meta name="description" content="Where we eat on Friday"></head><body></body></html>`

func (e *env) createNamed(t *testing.T, slugName string, name *string, files ...zfile) (*Result, error) {
	body, n := zipBody(t, files...)
	return e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.user, Slug: slugName, Name: name, Body: body, ContentLength: n, Source: "api"})
}

// The page's title and description name a drop that nobody has named (design 2026-10-18 section 2).
func TestCreateFillsNameAndDescriptionFromThePage(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.user, "meta", "", zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "meta")
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *drop.Name)
	require.Equal(t, "Where we eat on Friday", *drop.Description)
	m := e.manifest(t, drop.ID, res.Deploy.ID)
	require.Equal(t, "Lunch vote", m.Title)
	require.Equal(t, "Where we eat on Friday", m.Description)
}

func TestCreateWithNameKeepsItOverThePage(t *testing.T) {
	e := newEnv(t, 4)
	name := "Team lunch"
	_, err := e.createNamed(t, "named", &name, zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "named")
	require.NoError(t, err)
	require.Equal(t, "Team lunch", *drop.Name)
	require.Equal(t, "Where we eat on Friday", *drop.Description, "the description still comes from the page")
}

func TestCreateWithEmptyNameMeansNone(t *testing.T) {
	e := newEnv(t, 4)
	none := ""
	_, err := e.createNamed(t, "none", &none, zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "none")
	require.NoError(t, err)
	require.Equal(t, "", *drop.Name)
	_, err = e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err = e.st.Drops().GetBySlug(context.Background(), "none")
	require.NoError(t, err)
	require.Equal(t, "", *drop.Name, "none stays none across versions")
}

func TestRedeployFillsOnlyWhatIsEmpty(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.create(t, e.user, "later", "", zfile{name: "index.html", body: "<h1>no title</h1>"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "later")
	require.NoError(t, err)
	require.Nil(t, drop.Name)
	_, err = e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err = e.st.Drops().GetBySlug(context.Background(), "later")
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *drop.Name)
	_, err = e.redeploy(t, e.user, drop, false, zfile{name: "index.html", body: "<title>Changed</title>"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err = e.st.Drops().GetBySlug(context.Background(), "later")
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *drop.Name, "a later version never overwrites")
}

func TestADraftDoesNotFillTheName(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.draft(t, e.user, "draft-name", zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "draft-name")
	require.NoError(t, err)
	require.Nil(t, drop.Name, "a version that is not live names nothing")
}

func TestAPageWithoutAnIndexLeavesTheNameNull(t *testing.T) {
	e := newEnv(t, 4)
	_, err := e.create(t, e.user, "noindex", "", zfile{name: "about.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	drop, err := e.st.Drops().GetBySlug(context.Background(), "noindex")
	require.NoError(t, err)
	require.Nil(t, drop.Name)
	require.Nil(t, drop.Description)
}

// manifest reads a deploy's manifest back from blob storage.
func (e *env) manifest(t *testing.T, dropID, deployID string) *Manifest {
	t.Helper()
	o, err := e.blob.Get(context.Background(), ManifestKey(dropID, deployID), blob.GetOptions{})
	require.NoError(t, err)
	defer func() { _ = o.Body.Close() }()
	var m Manifest
	require.NoError(t, json.NewDecoder(o.Body).Decode(&m))
	return &m
}

// A version made live by Publish names the drop as a flip would: the dashboard uploads every new
// version as a draft, so this is the path a drop that exists today gets its name on.
func TestPublishFillsTheNameFromTheVersionPage(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.draft(t, e.user, "draft-named", zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	ctx := context.Background()
	drop, err := e.st.Drops().GetBySlug(ctx, "draft-named")
	require.NoError(t, err)
	require.Nil(t, drop.Name, "a draft names nothing")
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, res.Deploy.ID, false))
	drop, err = e.st.Drops().GetBySlug(ctx, "draft-named")
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *drop.Name)
	require.Equal(t, "Where we eat on Friday", *drop.Description)
}

// failingFill is a store whose name fill always fails, inside transactions too.
type failingFill struct{ store.Store }

func (s *failingFill) Drops() store.DropRepo { return &failingFillDrops{DropRepo: s.Store.Drops()} }
func (s *failingFill) Tx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Tx(ctx, func(tx store.Store) error { return fn(&failingFill{Store: tx}) })
}
func (s *failingFill) Savepoint(ctx context.Context, fn func(tx store.Store) error) error {
	return s.Store.Savepoint(ctx, func(tx store.Store) error { return fn(&failingFill{Store: tx}) })
}

type failingFillDrops struct{ store.DropRepo }

func (d *failingFillDrops) FillNameDescription(context.Context, string, string, string, time.Time) error {
	return errors.New("posed: the fill failed")
}

// A name is not worth a go-live: a fill that fails leaves the version live and the name unset,
// on a flip as on a Publish (design 2026-10-18 section 2).
func TestAFailedNameFillDoesNotFailTheGoLive(t *testing.T) {
	e := newEnv(t, 4)
	e.svc.Store = &failingFill{Store: e.st}
	res, err := e.create(t, e.user, "fill-fails", "", zfile{name: "index.html", body: pageWithMeta})
	require.NoError(t, err)
	e.svc.Wait()
	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, d.Status, "the version went live")
	drop, err := e.st.Drops().GetBySlug(context.Background(), "fill-fails")
	require.NoError(t, err)
	require.Nil(t, drop.Name)
}

// Private is read everywhere from this release but written only once an operator turns it on, so
// a replica still on the release before, which reads private as restricted, never meets a private
// row during a rolling upgrade (https://dropshelf.ai/docs/self-host/operate/upgrade, the N-1 rule).
func TestPrivateIsRefusedUntilItIsTurnedOn(t *testing.T) {
	e := newEnv(t, 4)
	e.svc.AllowPrivate = false
	body, n := zipBody(t, zfile{name: "index.html", body: "x"})
	_, err := e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.user, Slug: "not-yet", Visibility: "private", Body: body, ContentLength: n, Source: "api"})
	require.ErrorIs(t, err, ErrInvalidVisibility)
	require.ErrorIs(t, err, ErrPrivateOff)
	require.Contains(t, err.Error(), "visibility.allowPrivate")
	require.NoError(t, e.svc.CheckVisibility(store.VisibilityRestricted))
	e.svc.AllowPrivate = true
	require.NoError(t, e.svc.CheckVisibility(store.VisibilityPrivate))
}

// A version that starts serving is told, so its queries are re-checked (grants addendum 5): a
// deploy going live or ready, and a publish.
func TestAServingChangeIsTold(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	var told []string
	e.svc.OnServingChange = func(dropID string) { told = append(told, dropID) }
	first, err := e.create(t, e.user, "told", "30d", zfile{name: "index.html", body: "v1"})
	require.NoError(t, err)
	e.svc.Wait()
	drop, _ := e.st.Drops().GetBySlug(ctx, "told")
	require.Equal(t, []string{drop.ID}, told, "a deploy going live")
	body, n := zipBody(t, zfile{name: "index.html", body: "v2"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Draft: true})
	require.NoError(t, err)
	e.svc.Wait()
	require.Len(t, told, 2, "a draft serves its queries on preview too (review of G3-G4)")
	body, n = zipBody(t, zfile{name: "index.html", body: "v3"})
	_, err = e.svc.Redeploy(ctx, drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api"})
	require.NoError(t, err)
	e.svc.Wait()
	require.NoError(t, e.svc.Publish(ctx, e.user, drop, first.Deploy.ID, false))
	require.Equal(t, []string{drop.ID, drop.ID, drop.ID, drop.ID}, told, "and a publish")
}

// TestRedeployRecordsItsBase: a version made by a redeploy that names what it was built on records
// it, and a first version records none (design 2026-11-11 section 6.2).
func TestRedeployRecordsItsBase(t *testing.T) {
	e := newEnv(t, 4)
	res, err := e.create(t, e.user, "based", "", zfile{name: "index.html", body: "a"})
	require.NoError(t, err)
	e.svc.Wait()
	first, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Nil(t, first.BaseID, "a first version has no base")

	body, n := zipBody(t, zfile{name: "index.html", body: "b"})
	res2, err := e.svc.Redeploy(context.Background(), res.Drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Draft: true, Base: first.ID})
	require.NoError(t, err)
	e.svc.Wait()
	second, err := e.st.Deploys().Get(context.Background(), res2.Deploy.ID)
	require.NoError(t, err)
	require.Equal(t, first.ID, *second.BaseID)
	root, err := e.st.Deploys().Root(context.Background(), second.ID)
	require.NoError(t, err)
	require.Equal(t, first.ID, root.ID)
}

// TestRedeployRefusesABaseThatIsNotAFinishedVersionOfTheDrop: a base names a version of this drop
// that finished; another drop's version, an unknown id or a failed version is refused.
func TestRedeployRefusesABaseThatIsNotAFinishedVersionOfTheDrop(t *testing.T) {
	e := newEnv(t, 4)
	a, err := e.create(t, e.user, "base-a", "", zfile{name: "index.html", body: "a"})
	require.NoError(t, err)
	b, err := e.create(t, e.user, "base-b", "", zfile{name: "index.html", body: "b"})
	require.NoError(t, err)
	e.svc.Wait()
	failed := &store.Deploy{ID: ulid.Make().String(), DropID: a.Drop.ID, Status: store.DeployFailed, Source: "api", CreatedBy: e.user.UserID, CreatedAt: e.now}
	require.NoError(t, e.st.Deploys().Create(context.Background(), failed))
	for _, base := range []string{b.Deploy.ID, "01NOSUCHDEPLOYNOSUCHDEPLOY", failed.ID} {
		body, n := zipBody(t, zfile{name: "index.html", body: "c"})
		_, err = e.svc.Redeploy(context.Background(), a.Drop, Request{Type: store.TypeSite, Principal: e.user, Body: body, ContentLength: n, Source: "api", Base: base})
		require.ErrorIs(t, err, ErrUnknownBase, "base %s", base)
	}
}

// TestCreateRecordsNoBase: a drop's first version is built on nothing, whatever the request says.
func TestCreateRecordsNoBase(t *testing.T) {
	e := newEnv(t, 4)
	other, err := e.create(t, e.user, "other-drop", "", zfile{name: "index.html", body: "o"})
	require.NoError(t, err)
	e.svc.Wait()
	body, n := zipBody(t, zfile{name: "index.html", body: "a"})
	res, err := e.svc.Create(context.Background(), Request{Type: store.TypeSite, Principal: e.user, Slug: "nobase", Body: body, ContentLength: n, Source: "api", Base: other.Deploy.ID})
	require.NoError(t, err)
	e.svc.Wait()
	d, err := e.st.Deploys().Get(context.Background(), res.Deploy.ID)
	require.NoError(t, err)
	require.Nil(t, d.BaseID)
}
