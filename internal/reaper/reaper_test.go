package reaper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/store"
)

type flaky struct {
	blob.Store
	fail bool
	// onDelete fires before each delete, carrying the keys about to go. It is the hook half of the
	// interleaving TestAPurgePassThatOutrunsItsLeaseLeavesTheRestOfItsBatch drives: the finding there
	// is about a blob store slow enough for the pass's lease to lapse while the batch runs, and a
	// callback here is where that test puts the publish which races it. It fires on the pass's own
	// goroutine, so the ordering is a rendezvous rather than a duration.
	onDelete func(keys []string)
}

func (f *flaky) Delete(ctx context.Context, keys []string) error {
	if f.onDelete != nil {
		f.onDelete(keys)
	}
	if f.fail {
		return errors.New("bucket unavailable")
	}
	return f.Store.Delete(ctx, keys)
}

type env struct {
	r       *Reaper
	st      store.Store
	bl      *flaky
	now     time.Time
	changed []string
}

func newEnv(t *testing.T) *env {
	db := lifecycletest.Postgres(t)
	ctx := context.Background()
	inner, err := fs.New(t.TempDir())
	require.NoError(t, err)
	e := &env{st: db, bl: &flaky{Store: inner}, now: time.Date(2026, 9, 5, 10, 0, 0, 0, time.UTC)}
	require.NoError(t, db.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: e.now, LastLoginAt: e.now}))
	e.r = &Reaper{Store: db, Blob: e.bl, Interval: time.Minute, GracePeriod: time.Minute, LeaseTTL: 5 * time.Minute, Batch: 10,
		Now: func() time.Time { return e.now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnChange: func(s string) { e.changed = append(e.changed, s) }}
	return e
}

func (e *env) drop(t *testing.T, slug string, expires *time.Time) *store.Drop {
	days := 7
	s := &store.Drop{Type: store.TypeSite, ID: "S-" + slug, Slug: slug, OwnerID: "U", RetentionDays: &days, ExpiresAt: expires, CreatedAt: e.now, UpdatedAt: e.now}
	require.NoError(t, e.st.Drops().Create(context.Background(), s))
	return s
}

// serving points a drop at a deploy the way the flip in internal/deploy does, through the one store
// method that writes the column. A whole-row write from a row read earlier is what reverted a flip's
// pointer once and a retention change the next time, which is why there is a statement for this
// column alone.
func (e *env) serving(t *testing.T, s *store.Drop, d *store.Deploy) {
	t.Helper()
	fired, err := e.st.Drops().SetCurrentDeploy(context.Background(), s.ID, d.ID, s.CurrentDeployID, e.now)
	require.NoError(t, err)
	require.True(t, fired, "the fixture's pointer has to be the one the row holds")
	s.CurrentDeployID = &d.ID
	s.UpdatedAt = e.now
}

func (e *env) deployWithObjects(t *testing.T, drop *store.Drop, id string, status store.DeployStatus, lease *time.Time) *store.Deploy {
	ctx := context.Background()
	for _, p := range []string{"index.html", "a.txt"} {
		require.NoError(t, e.bl.Put(ctx, deploy.ObjectKey(drop.ID, id, p), strings.NewReader("x"), 1, blob.PutOptions{}))
	}
	d := &store.Deploy{ID: id, DropID: drop.ID, Status: status, Source: "api", CreatedBy: "U", CreatedAt: e.now, LeaseUntil: lease}
	require.NoError(t, e.st.Deploys().Create(ctx, d))
	return d
}

func (e *env) count(t *testing.T, prefix string) int {
	n := 0
	require.NoError(t, e.bl.List(context.Background(), prefix, func(blob.Info) error { n++; return nil }))
	return n
}

func TestExpireThenPurge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "old", &past)
	require.NoError(t, e.st.Grants().Add(ctx, &store.Grant{DropID: s.ID, Email: "v@example.com", AddedBy: "U", AddedAt: e.now}))
	require.NoError(t, e.st.Social().Like(ctx, s.ID, "U", e.now))
	require.NoError(t, e.st.Social().Bookmark(ctx, s.ID, "U", e.now))
	require.NoError(t, e.st.Social().AddComment(ctx, &store.Comment{ID: "C1", DropID: s.ID, UserID: "U", Body: "hello", CreatedAt: e.now}))
	_, err := e.st.Docs().Create(ctx, &store.Doc{DropID: s.ID, Collection: "votes", ID: "v1", Data: json.RawMessage(`{}`), CreatedBy: "U", UpdatedBy: "U", CreatedAt: e.now, UpdatedAt: e.now},
		store.Actor{UserID: "U"}, store.DocLimits{MaxCollectionsPerDrop: 5, MaxDocsPerDrop: 5, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16})
	require.NoError(t, err)
	d := e.deployWithObjects(t, s, "D1", store.DeployLive, nil)
	e.serving(t, s, d)
	future := e.now.Add(time.Hour)
	e.drop(t, "young", &future)

	// Purge happens in the same tick, after expire, so the only place the expired row is visible is
	// between the two steps: this reads it as the purge step's claim saw it.
	var atPurge *store.Drop
	e.r.Store = lifecycletest.Wrap(e.st, lifecycletest.Hooks{AfterDropClaimForPurge: lifecycletest.Once(func() {
		var err error
		atPurge, err = e.st.Drops().Get(ctx, s.ID)
		require.NoError(t, err)
	})})

	require.NoError(t, e.r.RunOnce(ctx))
	require.NotNil(t, atPurge)
	require.NotNil(t, atPurge.DeletedAt)
	require.Equal(t, store.ReasonExpired, atPurge.DeletedReason)
	require.Equal(t, []string{"old"}, e.changed)
	_, err = e.st.Drops().GetBySlug(ctx, "young")
	require.NoError(t, err, "unexpired drop untouched")

	require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
	_, err = e.st.Drops().Get(ctx, s.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "rows are gone")
	list, _ := e.st.Deploys().ListByDrop(ctx, s.ID)
	require.Empty(t, list)
	grants, err := e.st.Grants().ListByDrop(ctx, s.ID)
	require.NoError(t, err)
	require.Empty(t, grants, "the purge takes the grants with the drop")
	// The comment listing is the assertion that the reactions went, because it is the only one of the
	// three that does not read through the drops table: the drop row is gone by now, so a summary
	// would answer with zeroes whether the rows had been deleted or not.
	comments, err := e.st.Social().ListComments(ctx, s.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, comments.Items, "the purge takes the reactions with the drop")
	sum, err := e.st.Social().Summaries(ctx, []string{s.ID}, "U")
	require.NoError(t, err)
	require.Equal(t, store.SocialSummary{}, sum[s.ID])
	// And the drop's documents and its usage row (design section 12). The foreign keys cascade too,
	// but that is the safety net behind this step, not the mechanism.
	usage, err := e.st.Docs().Usage(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, store.DocUsage{}, usage)
	_, err = e.st.Docs().Get(ctx, s.ID, "votes", "v1")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// A drop that expired this tick is a 404 on this replica at once, but the other replicas still hold
// its row for their slug cache TTL. Purging inside that window turns their 404 into a 503, so the
// purge waits out the grace period.
func TestPurgeWaitsForTheGracePeriod(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.r.PurgeGrace = 10 * time.Second
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "graced", &past)
	d := e.deployWithObjects(t, s, "DG", store.DeployLive, nil)
	e.serving(t, s, d)

	require.NoError(t, e.r.RunOnce(ctx))
	got, err := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, err, "expired this tick, but not purged")
	require.NotNil(t, got.DeletedAt)
	require.Nil(t, got.LeaseUntil, "and the purge did not even claim it")
	require.Equal(t, 2, e.count(t, deploy.DropPrefix(s.ID)), "its objects are still there")

	e.now = e.now.Add(11 * time.Second)
	require.NoError(t, e.r.RunOnce(ctx))
	_, err = e.st.Drops().Get(ctx, s.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "purged once the grace period passed")
	require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
}

func TestJanitorFailsLapsedPending(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	fresh := e.drop(t, "fresh", &future)
	lapsed := e.now.Add(-time.Second)
	dNew := e.deployWithObjects(t, fresh, "DN", store.DeployPending, &lapsed)

	existing := e.drop(t, "existing", &future)
	live := e.deployWithObjects(t, existing, "DL", store.DeployLive, nil)
	e.serving(t, existing, live)
	dRe := e.deployWithObjects(t, existing, "DR", store.DeployPending, &lapsed)

	require.NoError(t, e.r.RunOnce(ctx))

	got, _ := e.st.Deploys().Get(ctx, dNew.ID)
	require.Equal(t, store.DeployFailed, got.Status)
	require.Contains(t, got.Error, "abandoned")
	require.NotNil(t, got.PurgedAt, "failed deploy objects are purged in the same tick")
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(fresh.ID, dNew.ID)))
	drop, _ := e.st.Drops().Get(ctx, fresh.ID)
	require.Equal(t, store.ReasonFailedFirstDeploy, drop.DeletedReason, "new drop with no live deploy is soft-deleted")

	got, _ = e.st.Deploys().Get(ctx, dRe.ID)
	require.Equal(t, store.DeployFailed, got.Status)
	drop, _ = e.st.Drops().Get(ctx, existing.ID)
	require.Nil(t, drop.DeletedAt, "drop with a live deploy stays")
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(existing.ID, live.ID)), "live objects untouched")
}

// The claim only moves lease_until, so the run that owns the deploy can still flip it live in the
// window between the claim and the janitor's write. A whole-row write from the claimed copy would
// turn that live deploy back into a failed one, and the purge step would then empty the prefix the
// drop's current_deploy_id points at.
//
// Which window this covers is worth naming, because it is not the one finding F1 was about and this
// test could never have seen that one. The hook fires after the claim and before failAbandoned opens
// its transaction, so what stops the write here is the status check on the re-read inside it: the
// row already says live when the janitor reads it. F1's window is the next one along, between that
// re-read and the write it feeds, and it is why the write is conditional as well as the read
// checked. TestJanitorLeavesADeployThatWentLiveAfterItsReRead below covers that one on this driver,
// and internal/reaper/interleaving_test.go drives it against a live Postgres with two real
// transactions.
func TestJanitorLeavesADeployThatWentLive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "race", &future)
	lapsed := e.now.Add(-time.Second)
	d := e.deployWithObjects(t, s, "DRACE", store.DeployPending, &lapsed)

	e.r.Store = lifecycletest.Wrap(e.st, lifecycletest.Hooks{AfterDeployClaimLapsedPending: lifecycletest.Once(func() {
		fresh, err := e.st.Deploys().Get(ctx, d.ID)
		require.NoError(t, err)
		fresh.Status = store.DeployLive
		finished := e.now
		fresh.FinishedAt = &finished
		fresh.LeaseUntil = nil
		require.NoError(t, e.st.Deploys().Update(ctx, fresh))
		e.serving(t, s, d)
	})})

	require.NoError(t, e.r.RunOnce(ctx))

	got, err := e.st.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, got.Status, "the janitor must not write over a deploy that went live")
	require.Empty(t, got.Error)
	require.Nil(t, got.PurgedAt)
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, d.ID)), "the live drop keeps its objects")
	drop, err := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, err)
	require.Nil(t, drop.DeletedAt, "and the drop is not soft-deleted behind the deploy that just landed")
	require.Empty(t, e.changed)
}

// TestJanitorLeavesADeployThatWentLiveAfterItsReRead is finding F1's own window, with a posed read.
// The janitor claims a lapsed pending deploy, the run that owns it commits its flip, and the
// janitor's re-read still answers pending: on Postgres because a READ COMMITTED re-read takes no
// row lock, here because that one read is posed. Either way the only thing left to stop failed
// landing on top of live is the write, which names the status it expects to find and therefore
// matches nothing.
//
// Everything but the read is real. The claim runs against a row that is genuinely pending at that
// moment, the flip is a real committed write made after it, and the statement the janitor writes
// with is production's own against the real row.
func TestJanitorLeavesADeployThatWentLiveAfterItsReRead(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "gap", &future)
	lapsed := e.now.Add(-time.Second)
	d := e.deployWithObjects(t, s, "DGAP", store.DeployPending, &lapsed)
	// The copy the claim returns, which is what the re-read goes on answering with once the flip has
	// moved the row on.
	claimed, err := e.st.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, claimed.Status)

	// The flip, committed after the claim and before the janitor's transaction opens, exactly as in
	// the test above. From there the row says live and the janitor's re-read says pending, which is
	// the pair F1 turned on.
	e.r.Store = lifecycletest.Wrap(lifecycletest.StaleDeploy(e.st, claimed),
		lifecycletest.Hooks{AfterDeployClaimLapsedPending: lifecycletest.Once(func() {
			live := *claimed
			live.Status, live.FinishedAt, live.LeaseUntil = store.DeployLive, &e.now, nil
			fired, ferr := e.st.Deploys().Transition(ctx, &live, store.DeployPending)
			require.NoError(t, ferr)
			require.True(t, fired, "the flip has to commit for this test to be about anything")
			e.serving(t, s, d)
		})})

	require.NoError(t, e.r.RunOnce(ctx))

	got, err := e.st.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, got.Status, "the janitor wrote failed over a deploy that had gone live")
	require.Empty(t, got.Error)
	require.Nil(t, got.PurgedAt, "and the purge pass in the same tick claimed it")
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, d.ID)), "so the live drop keeps its objects")
	drop, err := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, err)
	require.Nil(t, drop.DeletedAt, "and the drop is not soft-deleted behind the deploy that just landed")
	require.NotNil(t, drop.CurrentDeployID, "which is the invariant: no drop points at a deploy whose objects are gone")
	require.Equal(t, d.ID, *drop.CurrentDeployID)
	require.Empty(t, e.changed)
}

func TestSupersededCleanupRespectsGrace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "s", &future)
	live := e.deployWithObjects(t, s, "LIVE", store.DeployLive, nil)
	e.serving(t, s, live)
	old := e.deployWithObjects(t, s, "OLD", store.DeploySuperseded, nil)
	oldAt := e.now.Add(-2 * time.Minute)
	old.SupersededAt = &oldAt
	require.NoError(t, e.st.Deploys().Update(ctx, old))
	recent := e.deployWithObjects(t, s, "RECENT", store.DeploySuperseded, nil)
	recentAt := e.now.Add(-10 * time.Second)
	recent.SupersededAt = &recentAt
	require.NoError(t, e.st.Deploys().Update(ctx, recent))

	require.NoError(t, e.r.RunOnce(ctx))
	got, _ := e.st.Deploys().Get(ctx, old.ID)
	require.NotNil(t, got.PurgedAt)
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(s.ID, old.ID)))
	got, _ = e.st.Deploys().Get(ctx, recent.ID)
	require.Nil(t, got.PurgedAt)
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, recent.ID)))

	e.now = e.now.Add(2 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	got, _ = e.st.Deploys().Get(ctx, recent.ID)
	require.NotNil(t, got.PurgedAt, "purged once past the grace period")
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, live.ID)))
}

func TestPurgeRetriesAfterBlobFailure(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "retry", &past)
	e.deployWithObjects(t, s, "D", store.DeployLive, nil)

	e.bl.fail = true
	err := e.r.RunOnce(ctx)
	require.Error(t, err, "errors are reported")
	got, gerr := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, gerr, "row survives a failed purge")
	require.Equal(t, store.ReasonExpired, got.DeletedReason)

	e.bl.fail = false
	require.NoError(t, e.r.RunOnce(ctx))
	_, gerr = e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, gerr, "lease is still held by the failed attempt")

	e.now = e.now.Add(6 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	_, gerr = e.st.Drops().Get(ctx, s.ID)
	require.ErrorIs(t, gerr, store.ErrNotFound, "retried after the lease lapsed")
}

// A version purge that fails mid-delete leaves its row stamped purging and not purged: nothing can
// publish it any more, and the next tick past the lease claims it again and finishes the job.
func TestAnInterruptedVersionPurgeIsUnpublishableAndRetried(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "half", &future)
	live := e.deployWithObjects(t, s, "LIVE", store.DeployLive, nil)
	e.serving(t, s, live)
	old := e.deployWithObjects(t, s, "OLD", store.DeploySuperseded, nil)
	oldAt := e.now.Add(-2 * time.Minute)
	old.SupersededAt = &oldAt
	require.NoError(t, e.st.Deploys().Update(ctx, old))

	e.bl.fail = true
	require.Error(t, e.r.RunOnce(ctx))
	got, err := e.st.Deploys().Get(ctx, old.ID)
	require.NoError(t, err)
	require.NotNil(t, got.PurgingAt, "stamped before the first delete")
	require.Nil(t, got.PurgedAt, "and not purged, since the deletes did not finish")

	// The lease lapses. A publish now would be a write through a lapsed lease, which the stamp refuses.
	e.now = e.now.Add(6 * time.Minute)
	target := *got
	target.Status, target.SupersededAt, target.LeaseUntil = store.DeployLive, nil, nil
	fired, err := e.st.Deploys().TransitionUnleased(ctx, &target, store.DeploySuperseded, e.now)
	require.NoError(t, err)
	require.False(t, fired, "a version whose purge started never goes live again")

	e.r.KeepHistory = 1 // Increasing retention cannot recover partially deleted objects.
	e.bl.fail = false
	require.NoError(t, e.r.RunOnce(ctx))
	got, err = e.st.Deploys().Get(ctx, old.ID)
	require.NoError(t, err)
	require.NotNil(t, got.PurgedAt, "the next tick claims it again and finishes")
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(s.ID, old.ID)))
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, live.ID)), "the live version is untouched")
}

func TestInterruptedPurgeFinishesWhenANewDraftNamesTheVersionAsItsBase(t *testing.T) {
	p := newPruneEnv(t)
	ctx := context.Background()
	p.r.KeepDrafts = 1
	at := p.now.Add(-2 * time.Minute)
	old := p.mk(t, "OLD", store.DeploySuperseded, at, at, "U", nil)
	live := p.mk(t, "LIVE", store.DeployLive, at, at, "U", nil)
	p.serving(t, p.s, live)
	p.bl.fail = true
	require.Error(t, p.r.RunOnce(ctx))
	p.bl.fail = false

	// A full upload can name a base even when its files are already going.
	draft := p.mk(t, "DRAFT", store.DeployReady, p.now, p.now, "U", old)
	p.now = p.now.Add(p.r.LeaseTTL + time.Millisecond)
	require.NoError(t, p.r.RunOnce(ctx))
	require.True(t, p.purged(t, old))
	require.False(t, p.purged(t, draft))
	require.False(t, p.purged(t, live))
}

func TestInterruptedDraftPurgeFinishesAfterNewerDraftPublishes(t *testing.T) {
	p := newPruneEnv(t)
	ctx := context.Background()
	p.r.KeepDrafts = 1
	early, late := p.now.Add(-3*time.Minute), p.now.Add(-2*time.Minute)
	old := p.mk(t, "OLD", store.DeployReady, early, early, "U", nil)
	newer := p.mk(t, "NEW", store.DeployReady, late, late, "U", nil)
	p.bl.fail = true
	require.Error(t, p.r.RunOnce(ctx))
	p.bl.fail = false

	// Publishing the newer draft moves the interrupted one inside KeepDrafts.
	newer.Status = store.DeployLive
	require.NoError(t, p.st.Deploys().Update(ctx, newer))
	p.serving(t, p.s, newer)
	p.now = p.now.Add(p.r.LeaseTTL)
	require.NoError(t, p.r.RunOnce(ctx))
	require.False(t, p.purged(t, old), "the first worker still holds the lease")
	p.now = p.now.Add(time.Millisecond)
	require.NoError(t, p.r.RunOnce(ctx))
	require.True(t, p.purged(t, old))
	require.False(t, p.purged(t, newer))
	busy, err := p.st.Drops().ArchiveBusy(ctx, p.s.ID, p.now)
	require.NoError(t, err)
	require.False(t, busy, "a finished purge no longer blocks archiving")
}

// A purge racing a pending deploy would reach DeleteByDrop while the upload is still writing objects
// under drops/<dropId>/, leaving orphans behind and failing the deploy in a confusing way.
func TestPurgeSkipsDropWithADeployInFlight(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "inflight", &past)
	live := e.deployWithObjects(t, s, "DLIVE", store.DeployLive, nil)
	e.serving(t, s, live)
	held := e.now.Add(4 * time.Minute) // a lease the replica running the deploy is still renewing
	pending := e.deployWithObjects(t, s, "DPEND", store.DeployPending, &held)

	require.NoError(t, e.r.RunOnce(ctx))
	got, err := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, err, "the row survives")
	require.Equal(t, store.ReasonExpired, got.DeletedReason)
	require.Equal(t, 4, e.count(t, deploy.DropPrefix(s.ID)), "nothing under the drop prefix is touched")
	stillPending, err := e.st.Deploys().Get(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, stillPending.Status)

	// Once the deploy is over, the pass after the purge lease lapses takes the drop.
	stillPending.Status = store.DeployFailed
	finished := e.now
	stillPending.FinishedAt = &finished
	stillPending.LeaseUntil = nil
	require.NoError(t, e.st.Deploys().Update(ctx, stillPending))
	e.now = e.now.Add(6 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	_, err = e.st.Drops().Get(ctx, s.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
}

// The check for a deploy in flight is a moment old by the time the rows go, so a request that read
// the drop while it was still live can start a deploy in between. Deleting the rows under it would
// leave every object that upload writes from then on with nothing to claim it, and no later pass
// could ever find them. Keeping the rows costs one more sweep instead.
func TestPurgeKeepsTheRowsWhenADeployStartsMidPurge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "midpurge", &past)
	old := e.deployWithObjects(t, s, "DOLD", store.DeployLive, nil)
	e.serving(t, s, old)

	lease := e.now.Add(2 * time.Minute)
	e.r.Store = lifecycletest.Wrap(e.st, lifecycletest.Hooks{AfterDeployListByDrop: lifecycletest.Once(func() {
		e.deployWithObjects(t, s, "DNEW", store.DeployPending, &lease)
	})})

	require.NoError(t, e.r.RunOnce(ctx))
	_, err := e.st.Drops().Get(ctx, s.ID)
	require.NoError(t, err, "the rows stay, so a later pass still owns the prefix")
	got, err := e.st.Deploys().Get(ctx, "DNEW")
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, got.Status, "and the deploy row is not deleted underneath the upload")

	// The pass that expired the drop had already emptied the prefix, and the deploy that started
	// under it will fail against a drop it can see is deleted. Both are recovered by later passes.
	e.r.Store = e.st
	e.now = e.now.Add(6 * time.Minute) // the purge lease and the deploy lease have both lapsed
	require.NoError(t, e.r.RunOnce(ctx), "purge defers again, the janitor fails the abandoned deploy")
	got, err = e.st.Deploys().Get(ctx, "DNEW")
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, got.Status)

	e.now = e.now.Add(6 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	_, err = e.st.Drops().Get(ctx, s.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "and the drop is finally purged")
	require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
}

// A lapsed lease means another replica may have taken the same drop and finished it first, so rows
// that are already gone are the expected outcome of a race, not a failure.
func TestPurgeToleratesRowsAlreadyGone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "raced", &past)
	e.deployWithObjects(t, s, "DG", store.DeployLive, nil)

	e.r.Store = lifecycletest.Wrap(e.st, lifecycletest.Hooks{AfterDropClaimForPurge: lifecycletest.Once(func() {
		require.NoError(t, e.st.Deploys().DeleteByDrop(ctx, s.ID))
		require.NoError(t, e.st.Drops().HardDelete(ctx, s.ID))
	})})

	require.NoError(t, e.r.RunOnce(ctx), "rows another replica already removed are success, not an error")
	require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
}

// Every step runs even when an earlier one fails, and each failure is reported.
func TestRunOnceRunsEveryStepAndJoinsErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	future := e.now.Add(time.Hour)

	a := e.drop(t, "a", &past)
	e.deployWithObjects(t, a, "DA", store.DeployLive, nil)

	b := e.drop(t, "b", &future)
	bLive := e.deployWithObjects(t, b, "DB", store.DeployLive, nil)
	e.serving(t, b, bLive)
	sup := e.deployWithObjects(t, b, "DS", store.DeploySuperseded, nil)
	supAt := e.now.Add(-2 * time.Minute)
	sup.SupersededAt = &supAt
	require.NoError(t, e.st.Deploys().Update(ctx, sup))

	c := e.drop(t, "c", &future)
	cLive := e.deployWithObjects(t, c, "DC", store.DeployLive, nil)
	e.serving(t, c, cLive)
	lapsed := e.now.Add(-time.Second)
	e.deployWithObjects(t, c, "DP", store.DeployPending, &lapsed)

	e.bl.fail = true
	err := e.r.RunOnce(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "purge:")
	require.Contains(t, err.Error(), "janitor:")
	require.Contains(t, err.Error(), "superseded:")

	// The row writes that need no blob store still happened, so the next pass has less to do.
	got, gerr := e.st.Deploys().Get(ctx, "DP")
	require.NoError(t, gerr)
	require.Equal(t, store.DeployFailed, got.Status)
	require.Nil(t, got.PurgedAt, "purged_at is only set once the objects are actually gone")

	e.bl.fail = false
	e.now = e.now.Add(6 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	require.Equal(t, 0, e.count(t, deploy.DropPrefix(a.ID)))
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(b.ID, sup.ID)))
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(c.ID, "DP")))
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(b.ID, bLive.ID)), "live deploys keep their objects")
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(c.ID, cLive.ID)))
}

// Two replicas sweeping the same store at the same time: the leases must hand each row to exactly
// one of them, and neither may report a failure for work the other did.
func TestTwoReapersShareTheWork(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	var drops []*store.Drop
	for _, name := range []string{"one", "two", "three", "four", "five", "six"} {
		s := e.drop(t, name, &past)
		d := e.deployWithObjects(t, s, "D-"+name, store.DeployLive, nil)
		e.serving(t, s, d)
		drops = append(drops, s)
	}

	var mu sync.Mutex
	var seen []string
	e.r.OnChange = func(slug string) { mu.Lock(); seen = append(seen, slug); mu.Unlock() }
	// Every configured field of the first, but not its last-run state, which a Reaper does not copy.
	second := &Reaper{Store: e.r.Store, Blob: e.r.Blob, Interval: e.r.Interval, GracePeriod: e.r.GracePeriod,
		PurgeGrace: e.r.PurgeGrace, KeepHistory: e.r.KeepHistory, LeaseTTL: e.r.LeaseTTL, Batch: e.r.Batch,
		Now: e.r.Now, Log: e.r.Log, Metrics: e.r.Metrics, OnChange: e.r.OnChange}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, r := range []*Reaper{e.r, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = r.RunOnce(ctx)
		}()
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, len(drops), "each drop expires exactly once")
	for _, s := range drops {
		_, err := e.st.Drops().Get(ctx, s.ID)
		require.ErrorIs(t, err, store.ErrNotFound)
		require.Equal(t, 0, e.count(t, deploy.DropPrefix(s.ID)))
	}
}

func TestMetricsUseTheStepLabel(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.r.Metrics = obs.NewMetrics(nil)
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "m", &past)
	e.deployWithObjects(t, s, "DM", store.DeployLive, nil)
	future := e.now.Add(time.Hour)
	e.drop(t, "kept", &future)

	require.NoError(t, e.r.RunOnce(ctx))
	rec := httptest.NewRecorder()
	e.r.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	require.Contains(t, body, `dropshelf_reaper_processed_total{step="expire"} 1`)
	require.Contains(t, body, `dropshelf_reaper_processed_total{step="purge"} 1`)
	require.Contains(t, body, "dropshelf_reaper_errors_total 0")
	require.Contains(t, body, `dropshelf_drops_live{type="site"} 1`)
	require.Contains(t, body, "dropshelf_reaper_last_run_timestamp 1.")
}

func TestDefaultsFillTheZeroValues(t *testing.T) {
	e := newEnv(t)
	r := &Reaper{Store: e.st, Blob: e.bl}
	require.Equal(t, defaultBatch, r.batch(), "a zero batch must never reach LIMIT, where it would claim nothing")
	require.Equal(t, defaultLeaseTTL, r.leaseTTL())
	require.False(t, r.now().IsZero(), "a nil clock falls back to the wall clock")
	require.NoError(t, r.RunOnce(context.Background()), "a nil clock, logger and metrics are usable")
}

func TestRunStopsOnContext(t *testing.T) {
	e := newEnv(t)
	e.r.Interval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { e.r.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop")
	}
}

// TestMarkPurgedRefusesALiveDeploy pins the backstop behind internal/deploy's own refusal. purged_at
// on a live deploy says the objects behind the prefix a drop is serving are gone, which is the one
// state nothing downstream has an answer for, and the conditional write alone would not stop it: the
// status this pass read is the status it would write from, so the condition fires happily.
//
// Reaching it takes a deploy that went live after the claim, which is the interleaving Publish now
// refuses in the statement that writes. That is what makes this a backstop rather than a path, and
// it is asserted here so a later change to either side cannot quietly remove it.
func TestMarkPurgedRefusesALiveDeploy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.drop(t, "backstop", nil)
	lease := e.now.Add(5 * time.Minute)
	d := e.deployWithObjects(t, s, "01LIVEAGAIN", store.DeploySuperseded, &lease)
	e.serving(t, s, d)
	d.Status = store.DeployLive
	require.NoError(t, e.st.Deploys().Update(ctx, d))

	marked, err := e.r.markPurged(ctx, e.now, d.ID)
	require.NoError(t, err, "a refusal is not an error: the pass goes on to the rest of its batch")
	require.False(t, marked)
	got, err := e.st.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, got.PurgedAt, "a live deploy is never stamped as purged")
	require.Equal(t, store.DeployLive, got.Status)
	require.NotNil(t, got.LeaseUntil, "and the row is left exactly as it was found")
}

// TestKeepHistoryKeepsTheNewestVersions pins design 2026-09-14 section 6.5 end to end: with
// KeepHistory 2 a drop with three old versions loses the oldest and keeps the two newest, whatever
// their status, the live one is never a candidate, and a draft newer than the live one is kept.
func TestKeepHistoryKeepsTheNewestVersions(t *testing.T) {
	e := newEnv(t)
	// Drafts and versions that were live are counted apart (design 2026-11-11 section 6.11): one of
	// each is kept here.
	e.r.KeepHistory, e.r.KeepDrafts = 1, 1
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "kh", &future)
	old := e.now.Add(-2 * time.Minute)
	// The row is written here rather than through deployWithObjects because created_at is what the
	// ranking reads and the store's Update deliberately never rewrites it.
	mk := func(id string, status store.DeployStatus, createdAt time.Time) *store.Deploy {
		for _, p := range []string{"index.html", "a.txt"} {
			require.NoError(t, e.bl.Put(ctx, deploy.ObjectKey(s.ID, id, p), strings.NewReader("x"), 1, blob.PutOptions{}))
		}
		d := &store.Deploy{ID: id, DropID: s.ID, Status: status, Source: "api", CreatedBy: "U", CreatedAt: createdAt, FinishedAt: &old}
		if status == store.DeploySuperseded {
			d.SupersededAt = &old
		}
		require.NoError(t, e.st.Deploys().Create(ctx, d))
		return d
	}
	v1 := mk("V1", store.DeploySuperseded, e.now.Add(-50*time.Minute))
	v2 := mk("V2", store.DeploySuperseded, e.now.Add(-40*time.Minute))
	live := mk("LIVE", store.DeployLive, e.now.Add(-30*time.Minute))
	e.serving(t, s, live)
	draft := mk("DRAFT", store.DeployReady, e.now.Add(-20*time.Minute))

	require.NoError(t, e.r.RunOnce(ctx))
	got, _ := e.st.Deploys().Get(ctx, v1.ID)
	require.NotNil(t, got.PurgedAt, "the second-newest superseded version is beyond keepHistory 1")
	require.Equal(t, 0, e.count(t, deploy.DeployPrefix(s.ID, v1.ID)))
	for _, kept := range []*store.Deploy{v2, draft, live} {
		got, _ = e.st.Deploys().Get(ctx, kept.ID)
		require.Nil(t, got.PurgedAt, "%s is kept", kept.ID)
		require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, kept.ID)))
	}
	got, _ = e.st.Deploys().Get(ctx, v2.ID)
	require.Equal(t, store.DeploySuperseded, got.Status, "the row stays as history")

	// keepHistory 0 keeps none: every superseded or ready version past the grace goes, the draft
	// with them, which is the cost of that setting.
	e.r.KeepHistory, e.r.KeepDrafts = 0, 0
	require.NoError(t, e.r.RunOnce(ctx))
	for _, gone := range []*store.Deploy{v2, draft} {
		got, _ = e.st.Deploys().Get(ctx, gone.ID)
		require.NotNil(t, got.PurgedAt, "%s is purged under keepHistory 0", gone.ID)
		require.Equal(t, 0, e.count(t, deploy.DeployPrefix(s.ID, gone.ID)))
	}
	got, _ = e.st.Deploys().Get(ctx, live.ID)
	require.Nil(t, got.PurgedAt, "the live deploy is never a candidate")
	require.Equal(t, 2, e.count(t, deploy.DeployPrefix(s.ID, live.ID)))
}

// LastRun is what the admin Settings screen reads, with or without metrics: the zero time before the
// first tick, then the clock the last tick ran on.
func TestLastRunIsTheLastTick(t *testing.T) {
	e := newEnv(t)
	require.Nil(t, e.r.Metrics, "the fixture has no metrics, which is the case LastRun must not depend on")
	require.True(t, e.r.LastRun().IsZero())
	require.NoError(t, e.r.RunOnce(context.Background()))
	require.Equal(t, e.now, e.r.LastRun())
	e.now = e.now.Add(time.Minute)
	require.NoError(t, e.r.RunOnce(context.Background()))
	require.Equal(t, e.now, e.r.LastRun())
}

// Expiring and purging a drop are the two writes the reaper makes that a person may later ask
// about, so each is an event line with the system as its actor. The purge grace keeps them in
// separate ticks, which is how the test tells which tick emitted which.
func TestExpireAndPurgeEmitEvents(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var buf bytes.Buffer
	e.r.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	e.r.PurgeGrace = 10 * time.Second
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "old", &past)

	events := func() []map[string]any {
		var out []map[string]any
		for _, line := range strings.Split(buf.String(), "\n") {
			var rec map[string]any
			if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "event" {
				out = append(out, rec)
			}
		}
		buf.Reset()
		return out
	}
	check := func(rec map[string]any, name string) {
		t.Helper()
		require.Equal(t, name, rec["event"])
		require.Equal(t, obs.ActorSystem, rec["actor_kind"])
		require.Equal(t, obs.SourceReaper, rec["source"])
		require.Equal(t, "drop", rec["target_kind"])
		require.Equal(t, "old", rec["target"])
		require.NotContains(t, rec, "actor", "the system has no user id")
		details, ok := rec["details"].(map[string]any)
		require.True(t, ok, "details is an object: %v", rec["details"])
		require.Equal(t, s.ID, details["dropId"])
		require.Equal(t, "site", details["type"])
		require.NotContains(t, details, "drop", "details.drop is a name everywhere else")
	}

	require.NoError(t, e.r.RunOnce(ctx))
	first := events()
	require.Len(t, first, 1, "the first tick expires the drop and the grace holds the purge back")
	check(first[0], "drop.expire")
	require.Contains(t, first[0]["details"], "expiresAt")

	e.now = e.now.Add(e.r.PurgeGrace + time.Second)
	require.NoError(t, e.r.RunOnce(ctx))
	second := events()
	require.Len(t, second, 1, "the second tick purges it")
	check(second[0], "drop.purge")
	require.Equal(t, string(store.ReasonExpired), second[0]["details"].(map[string]any)["reason"])

	require.NoError(t, e.r.RunOnce(ctx))
	require.Empty(t, events(), "a drop already purged emits nothing more")
}

// The uploads step sweeps tickets once they expire, used or not, and leaves a spent ticket that has
// not expired: its upload may still be streaming, and a refused upload hands the ticket back.
func TestUploadTicketsAreSweptOnlyOnceExpired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ticket := func(id string, expires time.Time) {
		require.NoError(t, e.st.UploadTickets().Create(ctx, &store.UploadTicket{ID: id, UserID: "U", TokenHash: "hash-" + id,
			Slug: "s-" + id, Retention: "7d", Visibility: "restricted", Source: "mcp", ExpiresAt: expires, CreatedAt: e.now}))
	}
	ticket("expired", e.now.Add(-time.Second))
	ticket("inflight", e.now.Add(5*time.Minute))
	_, err := e.st.UploadTickets().Redeem(ctx, "hash-inflight", e.now)
	require.NoError(t, err)

	require.NoError(t, e.r.RunOnce(ctx))
	require.NoError(t, e.st.UploadTickets().Release(ctx, "inflight"), "the spent ticket survived the pass")
	require.ErrorIs(t, e.st.UploadTickets().Release(ctx, "expired"), store.ErrNotFound, "the expired one did not")

	e.now = e.now.Add(5 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	require.ErrorIs(t, e.st.UploadTickets().Release(ctx, "inflight"), store.ErrNotFound, "gone once it expired")
}

// The links step sweeps browser links once they expire, opened or not, and leaves the rest.
func TestBrowserLinksAreSweptOnceExpired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := e.drop(t, "linked", nil)
	link := func(id string, expires time.Time) {
		require.NoError(t, e.st.BrowserLinks().Create(ctx, &store.BrowserLink{ID: id, UserID: "U", CodeHash: "hash-" + id,
			DropID: d.ID, Path: "/", ExpiresAt: expires, CreatedAt: e.now}))
	}
	link("expired", e.now.Add(-time.Second))
	link("waiting", e.now.Add(5*time.Minute))

	require.NoError(t, e.r.RunOnce(ctx))
	_, err := e.st.BrowserLinks().Redeem(ctx, "hash-expired", e.now.Add(-time.Hour))
	require.ErrorIs(t, err, store.ErrNotFound, "the expired link was swept")
	_, err = e.st.BrowserLinks().Redeem(ctx, "hash-waiting", e.now)
	require.NoError(t, err, "the unexpired one survived the pass")

	e.now = e.now.Add(5 * time.Minute)
	require.NoError(t, e.r.RunOnce(ctx))
	n, err := e.st.BrowserLinks().DeleteExpired(ctx, e.now, 10)
	require.NoError(t, err)
	require.Zero(t, n, "the pass had already swept it once it expired")
}

// file reserves a file on the drop created at, puts its object, and marks it ready when ready is set.
func (e *env) file(t *testing.T, s *store.Drop, id string, size int64, at time.Time, ready bool) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, e.st.Assets().Reserve(ctx, &store.Asset{DropID: s.ID, ID: id, Name: id, ContentType: "application/octet-stream",
		Size: size, Status: store.AssetPending, CreatedBy: "U", CreatedAt: at}, 1<<20))
	require.NoError(t, e.bl.Put(ctx, deploy.AssetKey(s.ID, id), bytes.NewReader(make([]byte, size)), size, blob.PutOptions{}))
	if ready {
		require.NoError(t, e.st.Assets().MarkReady(ctx, s.ID, id, strings.Repeat("0", 64)))
	}
}

// TestStalePendingFilesAreSwept: a reservation whose upload never finished is released and its object
// deleted after an hour; a fresh reservation and an old ready file are left alone.
func TestStalePendingFilesAreSwept(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.r.Metrics = obs.NewMetrics(nil)
	future := e.now.Add(time.Hour)
	s := e.drop(t, "files", &future)
	e.file(t, s, "01OLDPENDING", 10, e.now.Add(-2*time.Hour), false)
	e.file(t, s, "01FRESHPENDING", 5, e.now.Add(-10*time.Minute), false)
	e.file(t, s, "01OLDREADY", 7, e.now.Add(-2*time.Hour), true)

	require.NoError(t, e.r.RunOnce(ctx))
	_, err := e.st.Assets().Get(ctx, s.ID, "01OLDPENDING")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = e.bl.Head(ctx, deploy.AssetKey(s.ID, "01OLDPENDING"))
	require.ErrorIs(t, err, blob.ErrNotFound)
	for _, id := range []string{"01FRESHPENDING", "01OLDREADY"} {
		_, err = e.st.Assets().Get(ctx, s.ID, id)
		require.NoError(t, err, id)
		_, err = e.bl.Head(ctx, deploy.AssetKey(s.ID, id))
		require.NoError(t, err, id)
	}
	used, err := e.st.Assets().Usage(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, int64(12), used)

	rec := httptest.NewRecorder()
	e.r.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	require.Contains(t, rec.Body.String(), `dropshelf_reaper_processed_total{step="assets_pending"} 1`)
}

// TestAStaleFileThatCannotBeReleasedKeepsItsObject: the row goes first and the object only after it,
// so an object whose row is still there is never deleted.
func TestAStaleFileThatCannotBeReleasedKeepsItsObject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "files", &future)
	e.file(t, s, "01OLDPENDING", 10, e.now.Add(-2*time.Hour), false)
	e.r.Store = releaseFails{e.st}
	require.Error(t, e.r.RunOnce(ctx))
	_, err := e.bl.Head(ctx, deploy.AssetKey(s.ID, "01OLDPENDING"))
	require.NoError(t, err, "the object stays while its row does")
}

type releaseFails struct{ store.Store }

func (s releaseFails) Assets() store.AssetRepo { return releaseFailsFiles{s.Store.Assets()} }

type releaseFailsFiles struct{ store.AssetRepo }

func (releaseFailsFiles) ReleasePending(context.Context, string, string) error {
	return errors.New("database down")
}

// TestPurgeTakesFilesUsageAndLimits: a purge removes the drop's files, its usage row and its own
// limits with it, and the objects under its files prefix.
func TestPurgeTakesFilesUsageAndLimits(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	s := e.drop(t, "gone", &past)
	e.file(t, s, "01READY", 10, e.now, true)
	cap := int64(1000)
	require.NoError(t, e.st.DropLimits().Set(ctx, &store.DropLimits{DropID: s.ID, MaxAssetBytes: &cap}))

	require.NoError(t, e.r.RunOnce(ctx))
	require.Zero(t, e.count(t, deploy.DropPrefix(s.ID)+"_assets/"))
	_, err := e.st.Assets().Get(ctx, s.ID, "01READY")
	require.ErrorIs(t, err, store.ErrNotFound)
	used, err := e.st.Assets().Usage(ctx, s.ID)
	require.NoError(t, err)
	require.Zero(t, used)
	l, err := e.st.DropLimits().Get(ctx, s.ID)
	require.NoError(t, err)
	require.Nil(t, l.MaxAssetBytes)
}

// TestAnUploadLongerThanAnHourIsNotSwept: the stale window follows the upload timeout, so a body
// still arriving keeps its reservation.
func TestAnUploadLongerThanAnHourIsNotSwept(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.r.UploadTimeout = 2 * time.Hour
	future := e.now.Add(time.Hour)
	s := e.drop(t, "files", &future)
	e.file(t, s, "01SLOW", 10, e.now.Add(-90*time.Minute), false)
	e.file(t, s, "01DEAD", 5, e.now.Add(-3*time.Hour), false)
	require.NoError(t, e.r.RunOnce(ctx))
	_, err := e.st.Assets().Get(ctx, s.ID, "01SLOW")
	require.NoError(t, err, "inside the upload timeout")
	_, err = e.st.Assets().Get(ctx, s.ID, "01DEAD")
	require.ErrorIs(t, err, store.ErrNotFound, "past it")
}

// readyAfterListing marks every row ready between the listing and the release, as an upload that
// finishes just as it is swept does.
type readyAfterListing struct{ store.Store }

func (s readyAfterListing) Assets() store.AssetRepo { return readyAfterListingAssets{s.Store.Assets()} }

type readyAfterListingAssets struct{ store.AssetRepo }

func (f readyAfterListingAssets) ListStalePending(ctx context.Context, cutoff time.Time, limit int) ([]store.Asset, error) {
	rows, err := f.AssetRepo.ListStalePending(ctx, cutoff, limit)
	for _, r := range rows {
		if err := f.MarkReady(ctx, r.DropID, r.ID, strings.Repeat("0", 64)); err != nil {
			return nil, err
		}
	}
	return rows, err
}

// TestAFileThatTurnsReadyAsItIsSweptKeepsItsBytes: the release refuses a row that is no longer
// pending, and the object is deleted only after a release, so the finished file keeps both.
func TestAFileThatTurnsReadyAsItIsSweptKeepsItsBytes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.r.Metrics = obs.NewMetrics(nil)
	future := e.now.Add(time.Hour)
	s := e.drop(t, "files", &future)
	e.file(t, s, "01LATE", 10, e.now.Add(-2*time.Hour), false)
	e.r.Store = readyAfterListing{e.st}
	require.NoError(t, e.r.RunOnce(ctx))
	f, err := e.st.Assets().Get(ctx, s.ID, "01LATE")
	require.NoError(t, err)
	require.Equal(t, store.AssetReady, f.Status)
	_, err = e.bl.Head(ctx, deploy.AssetKey(s.ID, "01LATE"))
	require.NoError(t, err, "the object stays")
	rec := httptest.NewRecorder()
	e.r.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	require.NotContains(t, rec.Body.String(), `dropshelf_reaper_processed_total{step="assets_pending"} 1`)
}

// TestReaperDeletesOldReadNotifications: a notification read more than 30 days ago is removed, one
// read more recently is kept, and an unread one is never touched (design 2026-10-24 section 4.3).
func TestReaperDeletesOldReadNotifications(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := e.drop(t, "noted", nil)
	require.NoError(t, e.st.Social().AddComment(ctx, &store.Comment{ID: "C1", DropID: d.ID, UserID: "U", Body: "hi", CreatedAt: e.now}))
	// Three kinds, so the three rows are not grouped into one.
	for id, kind := range map[string]string{"N-OLD": store.NotifyComment, "N-NEW": store.NotifyReply, "N-UNREAD": store.NotifyResolved} {
		require.NoError(t, e.st.Notifications().Notify(ctx, &store.Notification{ID: id, UserID: "U", Kind: kind, DropID: d.ID,
			CommentID: "C1", ActorID: "U", Excerpt: id, CreatedAt: e.now}, time.Minute))
	}
	require.NoError(t, e.st.Notifications().MarkRead(ctx, "U", []string{"N-OLD"}, e.now.Add(-31*24*time.Hour)))
	require.NoError(t, e.st.Notifications().MarkRead(ctx, "U", []string{"N-NEW"}, e.now.Add(-29*24*time.Hour)))
	require.NoError(t, e.r.RunOnce(ctx))
	page, err := e.st.Notifications().List(ctx, "U", store.ListOptions{Limit: 10})
	require.NoError(t, err)
	var left []string
	for _, n := range page.Items {
		left = append(left, n.ID)
	}
	require.ElementsMatch(t, []string{"N-NEW", "N-UNREAD"}, left)
}

// A source a version named can be deleted once the reaper has purged that version: the purge takes
// the version's queries with it (connectors design 2026-10-26 section 8.5).
func TestAPurgedVersionNoLongerHoldsItsSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "dash", &future)
	live := e.deployWithObjects(t, s, "LIVE", store.DeployLive, nil)
	e.serving(t, s, live)
	old := e.deployWithObjects(t, s, "OLD", store.DeploySuperseded, nil)
	oldAt := e.now.Add(-2 * time.Minute)
	old.SupersededAt = &oldAt
	require.NoError(t, e.st.Deploys().Update(ctx, old))
	src := &store.ConnectorSource{ID: "SRC", Name: "sales", Kind: "sql", Driver: "postgres", Config: []byte(`{}`), SecretRef: "${DROPSHELF_CONNECTOR_X}",
		CacheDefault: time.Minute, CacheMin: time.Minute, Timeout: time.Second,
		MaxRows: 1, MaxBytes: 1, MaxConcurrent: 1, CreatedBy: s.OwnerID, CreatedAt: e.now, UpdatedAt: e.now}
	require.NoError(t, e.st.Connectors().CreateSource(ctx, src))
	require.NoError(t, e.st.Connectors().PutDeployQueries(ctx, old.ID, []store.DropQuery{{Name: "q", SourceID: "SRC", SQL: "SELECT 1", SQLHash: "h"}}))
	require.ErrorIs(t, e.st.Connectors().DeleteSource(ctx, "SRC"), store.ErrSourceInUse)

	require.NoError(t, e.r.RunOnce(ctx))
	got, err := e.st.Deploys().Get(ctx, old.ID)
	require.NoError(t, err)
	require.NotNil(t, got.PurgedAt, "the old version was purged")
	qs, err := e.st.Connectors().DeployQueries(ctx, old.ID)
	require.NoError(t, err)
	require.Empty(t, qs, "and its queries went with it")
	require.NoError(t, e.st.Connectors().DeleteSource(ctx, "SRC"))
}

// A purged version is told, so the queries it served are re-checked under the version that serves
// them now (grants addendum 5).
func TestAPurgedVersionIsTold(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	future := e.now.Add(time.Hour)
	s := e.drop(t, "s", &future)
	live := e.deployWithObjects(t, s, "LIVE", store.DeployLive, nil)
	e.serving(t, s, live)
	old := e.deployWithObjects(t, s, "OLD", store.DeploySuperseded, nil)
	oldAt := e.now.Add(-2 * time.Minute)
	old.SupersededAt = &oldAt
	require.NoError(t, e.st.Deploys().Update(ctx, old))
	var told []string
	e.r.OnServingChange = func(dropID string) { told = append(told, dropID) }
	require.NoError(t, e.r.RunOnce(ctx))
	require.Equal(t, []string{s.ID}, told)
}

// pruneEnv makes versions of one drop with given statuses, times and authors for the history tests
// of design 2026-11-11 section 6.11.
type pruneEnv struct {
	*env
	s *store.Drop
}

func newPruneEnv(t *testing.T) pruneEnv {
	e := newEnv(t)
	future := e.now.Add(time.Hour)
	return pruneEnv{e, e.drop(t, "prune", &future)}
}

func (p pruneEnv) mk(t *testing.T, id string, status store.DeployStatus, created, ended time.Time, by string, base *store.Deploy) *store.Deploy {
	t.Helper()
	ctx := context.Background()
	if _, err := p.st.Users().Get(ctx, by); err != nil {
		require.NoError(t, p.st.Users().Create(ctx, &store.User{ID: by, Email: strings.ToLower(by) + "@example.com", CreatedAt: p.now, LastLoginAt: p.now}))
	}
	require.NoError(t, p.bl.Put(ctx, deploy.ObjectKey(p.s.ID, id, "index.html"), strings.NewReader("x"), 1, blob.PutOptions{}))
	d := &store.Deploy{ID: id, DropID: p.s.ID, Status: status, Source: "api", CreatedBy: by, CreatedAt: created, FinishedAt: &ended}
	if status == store.DeploySuperseded {
		d.SupersededAt = &ended
	}
	if base != nil {
		d.BaseID = &base.ID
	}
	require.NoError(t, p.st.Deploys().Create(ctx, d))
	return d
}

func (p pruneEnv) purged(t *testing.T, d *store.Deploy) bool {
	t.Helper()
	got, err := p.st.Deploys().Get(context.Background(), d.ID)
	require.NoError(t, err)
	return got.PurgedAt != nil
}

func TestHistoryIsRankedByWhenAVersionStoppedBeingLive(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 5, 5
	at := func(m int) time.Time { return p.now.Add(time.Duration(m-100) * time.Minute) }
	// v1..v7 published in turn, then v2 published again (a rollback), then v8: v2 is the version
	// that stopped being live most recently, though it was made second.
	v := map[int]*store.Deploy{}
	for i := 1; i <= 7; i++ {
		ended := at(10*i + 9)
		if i == 2 {
			ended = at(85)
		}
		v[i] = p.mk(t, fmt.Sprintf("V%d", i), store.DeploySuperseded, at(10*i), ended, "U", nil)
	}
	live := p.mk(t, "V8", store.DeployLive, at(86), at(86), "U", nil)
	p.serving(t, p.s, live)
	require.NoError(t, p.r.RunOnce(context.Background()))
	require.False(t, p.purged(t, v[2]), "the version live a minute ago is a rollback target")
	for _, i := range []int{4, 5, 6, 7} {
		require.False(t, p.purged(t, v[i]), "v%d is among the five newest to stop being live", i)
	}
	require.True(t, p.purged(t, v[1]))
	require.True(t, p.purged(t, v[3]))
}

func TestSixDraftsLeaveEveryKeptPublishedVersion(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 5, 5
	at := func(m int) time.Time { return p.now.Add(time.Duration(m-100) * time.Minute) }
	var sup []*store.Deploy
	for i := 1; i <= 5; i++ {
		sup = append(sup, p.mk(t, fmt.Sprintf("S%d", i), store.DeploySuperseded, at(i), at(i), "U", nil))
	}
	live := p.mk(t, "LIVE", store.DeployLive, at(6), at(6), "U", nil)
	p.serving(t, p.s, live)
	var drafts []*store.Deploy
	for i := 1; i <= 6; i++ {
		drafts = append(drafts, p.mk(t, fmt.Sprintf("D%d", i), store.DeployReady, at(10+i), at(10+i), fmt.Sprintf("W%d", i), nil))
	}
	require.NoError(t, p.r.RunOnce(context.Background()))
	for _, d := range sup {
		require.False(t, p.purged(t, d), "%s is a kept published version", d.ID)
	}
	require.True(t, p.purged(t, drafts[0]), "the sixth-newest draft goes")
	for _, d := range drafts[1:] {
		require.False(t, p.purged(t, d), "%s is among the five newest drafts", d.ID)
	}
}

func TestADraftBuiltOnTheSameMembersDraftReplacesIt(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 5, 5
	at := func(m int) time.Time { return p.now.Add(time.Duration(m-100) * time.Minute) }
	live := p.mk(t, "LIVE", store.DeployLive, at(1), at(1), "U", nil)
	p.serving(t, p.s, live)
	d1 := p.mk(t, "D1", store.DeployReady, at(2), at(2), "U", live)
	d2 := p.mk(t, "D2", store.DeployReady, at(3), at(3), "U", d1)
	d3 := p.mk(t, "D3", store.DeployReady, at(4), at(4), "OTHER", d2)
	only := p.mk(t, "ONLY", store.DeployReady, at(5), at(5), "SOLO", live)
	require.NoError(t, p.r.RunOnce(context.Background()))
	require.True(t, p.purged(t, d1), "a draft built on its author's own draft replaces it")
	require.False(t, p.purged(t, d2), "a draft another member built on replaces nothing")
	require.False(t, p.purged(t, d3))
	require.False(t, p.purged(t, only), "another writer's only draft is kept through a run of pushes")
}

func TestAVersionAKeptDraftIsRootedOnIsNotPruned(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 0, 5
	at := func(m int) time.Time { return p.now.Add(time.Duration(m-100) * time.Minute) }
	root := p.mk(t, "ROOT", store.DeploySuperseded, at(1), at(2), "U", nil)
	other := p.mk(t, "OTHER", store.DeploySuperseded, at(2), at(3), "U", nil)
	live := p.mk(t, "LIVE", store.DeployLive, at(3), at(3), "U", nil)
	p.serving(t, p.s, live)
	d1 := p.mk(t, "D1", store.DeployReady, at(4), at(4), "U", root)
	p.mk(t, "D2", store.DeployReady, at(5), at(5), "V", d1)
	require.NoError(t, p.r.RunOnce(context.Background()))
	require.False(t, p.purged(t, root), "a version a kept draft is rooted on stays, so the draft can be compared")
	require.True(t, p.purged(t, other), "keepHistory 0 takes every other")
}

func TestKeepDraftsZero(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 5, 0
	at := func(m int) time.Time { return p.now.Add(time.Duration(m-100) * time.Minute) }
	live := p.mk(t, "LIVE", store.DeployLive, at(1), at(1), "U", nil)
	p.serving(t, p.s, live)
	d := p.mk(t, "D", store.DeployReady, at(2), at(2), "U", live)
	require.NoError(t, p.r.RunOnce(context.Background()))
	require.True(t, p.purged(t, d))
	require.False(t, p.purged(t, live))
}

// TestARunOfPushesInsideTheGraceKeepsAnotherWritersOnlyDraft: replaced drafts do not count towards
// keepDrafts while they wait out the grace, so one member's burst of pushes cannot push another
// member's only draft out (design 2026-11-11 section 6.11).
func TestARunOfPushesInsideTheGraceKeepsAnotherWritersOnlyDraft(t *testing.T) {
	p := newPruneEnv(t)
	p.r.KeepHistory, p.r.KeepDrafts = 5, 5
	live := p.mk(t, "LIVE", store.DeployLive, p.now.Add(-time.Hour), p.now.Add(-time.Hour), "U", nil)
	p.serving(t, p.s, live)
	only := p.mk(t, "ONLY", store.DeployReady, p.now.Add(-30*time.Minute), p.now.Add(-30*time.Minute), "SOLO", live)
	prev := live
	for i := 1; i <= 6; i++ {
		at := p.now.Add(time.Duration(i-10) * time.Second) // all inside the one-minute grace
		prev = p.mk(t, fmt.Sprintf("R%d", i), store.DeployReady, at, at, "U", prev)
	}
	require.NoError(t, p.r.RunOnce(context.Background()))
	require.False(t, p.purged(t, only), "another writer's only draft outlives a burst of pushes")
}

// planned makes an open plan on s, created at, with one inline object stored.
func (e *env) planned(t *testing.T, s *store.Drop, id string, at time.Time, isNew bool) *store.Deploy {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, e.bl.Put(ctx, deploy.ObjectKey(s.ID, id, "index.html"), strings.NewReader("x"), 1, blob.PutOptions{}))
	plan := `{"files":{},"expiresAt":"` + at.Add(deploy.PlanTTL).Format(time.RFC3339Nano) + `"`
	if isNew {
		plan += `,"new":true`
	}
	d := &store.Deploy{ID: id, DropID: s.ID, Status: store.DeployPlanned, Source: "cli", CreatedBy: "U", CreatedAt: at, Plan: []byte(plan + "}")}
	require.NoError(t, e.st.Deploys().Create(ctx, d))
	return d
}

func (e *env) object(t *testing.T, key string) bool {
	t.Helper()
	_, err := e.bl.Head(context.Background(), key)
	return err == nil
}

func TestAnExpiredPlanIsFailedAndItsObjectsRemoved(t *testing.T) {
	e := newEnv(t)
	future := e.now.Add(time.Hour)
	s := e.drop(t, "plans", &future)
	live := &store.Deploy{ID: "LIVE", DropID: s.ID, Status: store.DeployLive, Source: "api", CreatedBy: "U", CreatedAt: e.now.Add(-time.Hour)}
	require.NoError(t, e.st.Deploys().Create(context.Background(), live))
	e.serving(t, s, live)
	old := e.planned(t, s, "OLD", e.now.Add(-deploy.PlanTTL-time.Second), false)
	open := e.planned(t, s, "OPEN", e.now.Add(-time.Minute), false)

	require.NoError(t, e.r.RunOnce(context.Background()))
	d, err := e.st.Deploys().Get(context.Background(), old.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, d.Status)
	require.Equal(t, "The plan expired before it was committed.", d.Error)
	require.False(t, e.object(t, deploy.ObjectKey(s.ID, old.ID, "index.html")), "its objects are removed")
	d, err = e.st.Deploys().Get(context.Background(), open.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPlanned, d.Status, "a plan inside its ten minutes stays open")
	require.True(t, e.object(t, deploy.ObjectKey(s.ID, open.ID, "index.html")))
	got, err := e.st.Drops().Get(context.Background(), s.ID)
	require.NoError(t, err)
	require.Nil(t, got.DeletedAt, "a drop with a live version is not touched")
}

func TestAnExpiredPlanOnANewDropDeletesTheDrop(t *testing.T) {
	e := newEnv(t)
	future := e.now.Add(time.Hour)
	s := e.drop(t, "newplan", &future)
	e.planned(t, s, "FIRST", e.now.Add(-deploy.PlanTTL-time.Second), true)
	require.NoError(t, e.r.RunOnce(context.Background()))
	_, err := e.st.Drops().GetBySlug(context.Background(), "newplan")
	require.ErrorIs(t, err, store.ErrNotFound, "the name is free again")
}
