package deploy

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Sending, committing and abandoning a plan (design 2026-11-11 sections 6.3 and 6.5).

var (
	// ErrNotPlanned refuses a send, commit or abandon of a deploy that is not an open plan: committed
	// already, abandoned, expired, or not a plan at all.
	ErrNotPlanned = errors.New("deploy: that is not an open plan")
	// ErrNotNeeded refuses bytes for a path the plan did not ask for.
	ErrNotNeeded = errors.New("deploy: the plan does not need that path")
	// ErrHashMismatch is bytes that do not match the sha256 and size the plan declared. It is never
	// returned bare; a refusal is a *HashMismatchError naming the path.
	ErrHashMismatch = errors.New("deploy: the bytes do not match the declared sha256 and size")
)

// defaultPendingWait is how long a commit waits for its drop's pending slot (section 6.3).
const defaultPendingWait = 10 * time.Second

// HashMismatchError names the path whose bytes did not match.
type HashMismatchError struct{ Path string }

func (e *HashMismatchError) Error() string {
	return fmt.Sprintf("%q does not match the sha256 and size the plan declared for it", e.Path)
}
func (e *HashMismatchError) Is(target error) bool { return target == ErrHashMismatch }

// NeedError is a commit that cannot assemble the version yet: these paths must be sent first, either
// because they never were or because the version they were to be copied from was pruned.
type NeedError struct{ Paths []string }

func (e *NeedError) Error() string {
	return "deploy: send these files and commit again: " + strings.Join(e.Paths, ", ")
}

// ObjectTree is a version whose files are already under its own prefix, as a committed plan's are
// once copied.
func ObjectTree(b blob.Store, dropID, deployID string, files map[string]FileEntry) Tree {
	t := &objectTree{b: b, dropID: dropID, deployID: deployID}
	for p, f := range files {
		t.entries = append(t.entries, Entry{Path: p, DeclaredSize: f.Size})
	}
	sort.Slice(t.entries, func(i, j int) bool { return t.entries[i].Path < t.entries[j].Path })
	return t
}

type objectTree struct {
	b                blob.Store
	dropID, deployID string
	entries          []Entry
}

func (o *objectTree) Entries() []Entry { return o.entries }
func (o *objectTree) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	obj, err := o.b.Get(ctx, ObjectKey(o.dropID, o.deployID, p), blob.GetOptions{})
	if err != nil {
		return nil, err
	}
	return obj.Body, nil
}

// openPlan reads an open plan. author says only its author may act on it.
func (s *Service) openPlan(ctx context.Context, p auth.Principal, deployID string, author bool) (*store.Deploy, *storedPlan, error) {
	d, err := s.Store.Deploys().Get(ctx, deployID)
	if err != nil {
		return nil, nil, err
	}
	// A deploy of a drop the caller may not see is as unknown as an id that does not exist, whatever
	// its status, as getDeploy answers it.
	drop, err := s.Store.Drops().Get(ctx, d.DropID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (drop.DeletedAt != nil || drop.ArchivedAt != nil)) {
		return nil, nil, ErrDropDeleted
	}
	if err != nil {
		return nil, nil, err
	}
	if seen, err := access.CanView(ctx, s.Store.Grants(), p, drop); err != nil {
		return nil, nil, err
	} else if !seen {
		return nil, nil, store.ErrNotFound
	}
	if author {
		// The author, and still an editor: a grant removed since the plan ends the author's hold on it.
		if d.CreatedBy != p.UserID {
			return nil, nil, ErrForbidden
		}
		can, err := access.CanEdit(ctx, s.Store.Grants(), p, drop)
		if err != nil {
			return nil, nil, err
		}
		if !can {
			return nil, nil, ErrForbidden
		}
	}
	if d.Status != store.DeployPlanned {
		return nil, nil, ErrNotPlanned
	}
	var sp storedPlan
	if err := json.Unmarshal(d.Plan, &sp); err != nil {
		return nil, nil, fmt.Errorf("deploy: plan of %s: %w", d.ID, err)
	}
	if s.Now().After(sp.ExpiresAt) {
		return nil, nil, ErrNotPlanned
	}
	return d, &sp, nil
}

// Receive stores one needed file, checked against its declared hash and size first.
func (s *Service) Receive(ctx context.Context, p auth.Principal, deployID, path string, body io.Reader, size int64) error {
	d, sp, err := s.openPlan(ctx, p, deployID, true)
	if err != nil {
		return err
	}
	if !needs(sp, path) {
		return ErrNotNeeded
	}
	if err := s.keepOpen(ctx, d.ID); err != nil {
		return err
	}
	if err := s.receive(ctx, d, sp.Files[path], path, body, size); err != nil {
		return err
	}
	return s.keepOpen(ctx, d.ID)
}

// keepOpen moves an open plan's expiry to PlanTTL from now once less than half of it is left, so
// a push whose sends take longer than one PlanTTL is still committed: the plan expires PlanTTL
// after the last thing it heard, not after it was made. It runs when a send starts and when it
// ends, so one slow send has at least half a PlanTTL to arrive whatever was left when it began.
// At most one write per half PlanTTL.
func (s *Service) keepOpen(ctx context.Context, id string) error {
	now := s.Now()
	return s.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.Deploys().Get(ctx, id)
		if err != nil || d.Status != store.DeployPlanned {
			return err
		}
		var sp storedPlan
		if err := json.Unmarshal(d.Plan, &sp); err != nil {
			return err
		}
		if sp.ExpiresAt.Sub(now) > PlanTTL/2 {
			return nil
		}
		sp.ExpiresAt = now.Add(PlanTTL)
		if d.Plan, err = json.Marshal(sp); err != nil {
			return err
		}
		_, err = tx.Deploys().Transition(ctx, d, store.DeployPlanned)
		return err
	})
}

func needs(sp *storedPlan, path string) bool {
	for _, n := range sp.Need {
		if n == path {
			return true
		}
	}
	return false
}

// receive spools one file, hashing it, and stores it only if it is what the plan declared.
func (s *Service) receive(ctx context.Context, d *store.Deploy, want FileEntry, path string, body io.Reader, size int64) error {
	if size >= 0 && size != want.Size {
		return &HashMismatchError{Path: path}
	}
	f, err := os.CreateTemp(s.SpoolDir, "send-*")
	if err != nil {
		return err
	}
	defer discard(f)
	n, sum, sniff, err := inflate(body, want.Size, want.Size, f)
	var ve *ValidationError
	if errors.As(err, &ve) {
		return &HashMismatchError{Path: path}
	}
	if err != nil {
		return fmt.Errorf("deploy: read %s: %w", path, err)
	}
	if sum != want.SHA256 {
		return &HashMismatchError{Path: path}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	key := ObjectKey(d.DropID, d.ID, path)
	if err := s.Blob.Put(ctx, key, f, n, blob.PutOptions{ContentType: ContentTypeFor(path, sniff)}); err != nil {
		return err
	}
	// The plan may have closed while the bytes arrived, and its objects been removed already. What
	// landed after that belongs to nothing, so it goes, and the send is refused.
	status, err := s.Store.Deploys().StatusOf(ctx, d.ID)
	if err == nil && (status == store.DeployPlanned || status == store.DeployPending) {
		return nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil && status != store.DeployFailed {
		// The version was made without this send (a retry got there first). Its file under this key
		// holds the same bytes, which the plan's hash fixed; it stays.
		return ErrNotPlanned
	}
	if derr := s.Blob.Delete(context.WithoutCancel(ctx), []string{key}); derr != nil {
		s.Log.Warn("a send that arrived after its plan closed was left behind", "deploy", d.ID, "path", path, "error", derr)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return ErrNotPlanned
}

// ReceiveZip stores the needed files sent as one zip of just those paths, named as the plan names
// them. Any other path refuses the whole zip before anything is stored.
func (s *Service) ReceiveZip(ctx context.Context, p auth.Principal, deployID string, body io.Reader, size int64) error {
	d, sp, err := s.openPlan(ctx, p, deployID, true)
	if err != nil {
		return err
	}
	if err := s.keepOpen(ctx, d.ID); err != nil {
		return err
	}
	f, zr, err := s.spool(Request{Body: body, ContentLength: size})
	if err != nil {
		return err
	}
	defer discard(f)
	var files []*zip.File
	seen := map[string]bool{}
	for _, zf := range zr.File {
		if strings.HasSuffix(zf.Name, "/") || zf.FileInfo().IsDir() || ignored(zf.Name) {
			continue
		}
		if seen[zf.Name] {
			return invalid("path %q appears twice in the zip", zf.Name)
		}
		seen[zf.Name] = true
		if !needs(sp, zf.Name) {
			return fmt.Errorf("%w: %s", ErrNotNeeded, zf.Name)
		}
		files = append(files, zf)
	}
	for _, zf := range files {
		rc, err := zf.Open()
		if err != nil {
			return invalid("entry %q could not be read: %v", zf.Name, err)
		}
		err = s.receive(ctx, d, sp.Files[zf.Name], zf.Name, rc, -1)
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return s.keepOpen(ctx, d.ID)
}

// Commit turns an open plan into a pending version: every needed file must have arrived, and every
// file to be copied must still have a source. It takes the drop's pending slot, waiting for it, and
// assembles the version in the background as the zip path's run does.
func (s *Service) Commit(ctx context.Context, p auth.Principal, deployID string) (*Result, error) {
	d, sp, err := s.openPlan(ctx, p, deployID, true)
	if err != nil {
		return nil, err
	}
	drop, err := s.Store.Drops().Get(ctx, d.DropID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (drop.DeletedAt != nil || drop.ArchivedAt != nil)) {
		return nil, ErrDropDeleted
	}
	if err != nil {
		return nil, err
	}
	missing, err := s.missing(ctx, d, sp)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		if err := s.reopen(ctx, d.ID, missing); err != nil {
			return nil, err
		}
		return nil, &NeedError{Paths: missing}
	}

	if err := s.admit(); err != nil {
		return nil, err
	}
	launched := false
	defer func() {
		if !launched {
			s.release()
		}
	}()
	var total int64
	for _, f := range sp.Files {
		total += f.Size
	}
	// The drop exists, a new one included: it was counted against the drop cap when it was planned.
	c := charge{ownerID: drop.OwnerID, dropID: drop.ID, bytes: total, countBytes: d.PublishWanted}
	budget, err := s.takeSlot(ctx, p, d, c)
	if err != nil {
		return nil, err
	}
	launched = true
	if s.Metrics != nil {
		s.Metrics.DeployStarted()
	}
	dep := *d
	go func() {
		defer s.release()
		s.run(*drop, dep, func(ctx context.Context, limits Limits) (*Manifest, error) {
			return s.assemble(ctx, p, drop, &dep, sp, limits)
		}, drop.CurrentDeployID == nil, !dep.PublishWanted, budget)
	}()
	return &Result{Drop: drop, Deploy: d, Sent: len(sp.Files) - len(sp.From), Copied: len(sp.From), New: sp.New}, nil
}

// missing is the paths a commit cannot assemble yet: needed files that have not arrived, and files
// to be copied from a version that is pruned or being pruned.
func (s *Service) missing(ctx context.Context, d *store.Deploy, sp *storedPlan) ([]string, error) {
	var out []string
	for _, p := range sp.Need {
		info, err := s.Blob.Head(ctx, ObjectKey(d.DropID, d.ID, p))
		if errors.Is(err, blob.ErrNotFound) || (err == nil && info.Size != sp.Files[p].Size) {
			out = append(out, p)
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	gone := map[string]bool{}
	for _, src := range sp.From {
		if _, seen := gone[src.Deploy]; seen {
			continue
		}
		v, err := s.Store.Deploys().Get(ctx, src.Deploy)
		switch {
		case errors.Is(err, store.ErrNotFound):
			gone[src.Deploy] = true
		case err != nil:
			return nil, err
		default:
			gone[src.Deploy] = v.PurgedAt != nil || v.PurgingAt != nil
		}
	}
	for p, src := range sp.From {
		if gone[src.Deploy] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// reopen puts a plan back as open, asking for paths: they join need and are no longer copied. A
// pending deploy (a run whose copy found its source gone) goes back to planned, its lease and
// reservation dropped; its number stays.
func (s *Service) reopen(ctx context.Context, id string, paths []string) error {
	return s.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.Deploys().Get(ctx, id)
		if err != nil {
			return err
		}
		from := d.Status
		if from != store.DeployPlanned && from != store.DeployPending {
			return ErrNotPlanned
		}
		var sp storedPlan
		if err := json.Unmarshal(d.Plan, &sp); err != nil {
			return err
		}
		for _, p := range paths {
			delete(sp.From, p)
			if !needs(&sp, p) {
				sp.Need = append(sp.Need, p)
			}
		}
		sort.Strings(sp.Need)
		if from == store.DeployPending {
			sp.ExpiresAt = s.Now().Add(PlanTTL)
		}
		if d.Plan, err = json.Marshal(sp); err != nil {
			return err
		}
		if from == store.DeployPending && d.ReservedBytes != 0 {
			if err := tx.Deploys().Reserve(ctx, d.ID, 0); err != nil {
				return err
			}
		}
		d.Status, d.LeaseUntil, d.ReservedBytes = store.DeployPlanned, nil, 0
		fired, err := tx.Deploys().Transition(ctx, d, from)
		if err != nil {
			return err
		}
		if !fired {
			return ErrNotPlanned
		}
		return nil
	})
}

// takeSlot moves a plan to pending under the drop's one pending slot, waiting up to PendingWait
// while another deploy holds it, and numbers it. It answers the byte budget the run may use.
func (s *Service) takeSlot(ctx context.Context, p auth.Principal, d *store.Deploy, c charge) (int64, error) {
	wait := s.PendingWait
	if wait <= 0 {
		wait = defaultPendingWait
	}
	deadline := time.Now().Add(wait)
	for {
		var budget int64
		var next store.Deploy
		err := s.Store.Tx(ctx, func(tx store.Store) error {
			var err error
			if budget, err = s.checkLimits(ctx, tx, p, c, true); err != nil {
				return err
			}
			now := s.Now()
			lease := now.Add(s.LeaseTTL)
			next = *d
			next.Status, next.LeaseUntil = store.DeployPending, &lease
			fired, err := tx.Deploys().Transition(ctx, &next, store.DeployPlanned)
			if err != nil {
				return err
			}
			if !fired {
				return ErrNotPlanned
			}
			// A version that will publish holds its bytes against the owner's quota while it runs,
			// as a zip upload's pending row does.
			if c.countBytes {
				if err := tx.Deploys().Reserve(ctx, d.ID, c.bytes); err != nil {
					return err
				}
				next.ReservedBytes = c.bytes
			}
			next.Version, err = tx.Deploys().AssignVersion(ctx, d.ID)
			return err
		})
		if err == nil {
			*d = next
			return budget, nil
		}
		if !errors.Is(err, store.ErrConflict) {
			return budget, err
		}
		if time.Now().After(deadline) {
			return 0, ErrPending
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// assemble is a committed plan's run: copy every file not sent, inspect the result as a zip is
// inspected, settle its queries, and write the manifest.
func (s *Service) assemble(ctx context.Context, p auth.Principal, drop *store.Drop, d *store.Deploy, sp *storedPlan, limits Limits) (*Manifest, error) {
	files := make(map[string]FileEntry, len(sp.Files))
	for path, f := range sp.Files {
		files[path] = f
	}
	var mu sync.Mutex
	var gone []string
	g, gctx := errgroup.WithContext(ctx)
	// Copies run as many at once as the uploader's puts: a large drop's commit is mostly copies, and
	// it holds an admission slot while they run.
	limit := defaultConcurrency
	if s.Uploader != nil && s.Uploader.Concurrency > 0 {
		limit = s.Uploader.Concurrency
	}
	g.SetLimit(limit)
	for path, f := range sp.Files {
		g.Go(func() error {
			var ct string
			var err error
			if src, ok := sp.From[path]; ok {
				ct, err = s.copyFile(gctx, d.DropID, src, d.ID, path, f.Size)
				if errors.Is(err, blob.ErrNotFound) {
					mu.Lock()
					gone = append(gone, path)
					mu.Unlock()
					return nil
				}
			} else if f.ContentType == "" {
				var info *blob.Info
				if info, err = s.Blob.Head(gctx, ObjectKey(d.DropID, d.ID, path)); err == nil {
					ct = info.ContentType
				}
			} else {
				ct = f.ContentType
			}
			if err != nil {
				return fmt.Errorf("deploy: %s: %w", path, err)
			}
			mu.Lock()
			f.ContentType = ct
			f.Reserved = path == connector.QueriesPath
			files[path] = f
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if len(gone) > 0 {
		sort.Strings(gone)
		return nil, &NeedError{Paths: gone}
	}

	tree := ObjectTree(s.Blob, d.DropID, d.ID, files)
	insp, err := InspectTree(tree, limits)
	if err != nil {
		return nil, err
	}
	if limits.QuotaBytes > 0 && insp.TotalDeclared > limits.QuotaBytes {
		return nil, invalid("the version's %d bytes exceed your storage quota with %d bytes left", insp.TotalDeclared, limits.QuotaBytes)
	}
	var base *store.Deploy
	if d.BaseID != nil {
		if base, err = s.Store.Deploys().Get(ctx, *d.BaseID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	var queryDrop *store.Drop
	if !sp.New {
		queryDrop = drop
	}
	checked, carried, err := s.queriesFor(ctx, tree, insp, p, queryDrop, base, drop.Visibility)
	if err != nil {
		return nil, err
	}
	if len(checked) > 0 || carried != nil {
		if err := s.Store.Tx(ctx, func(tx store.Store) error {
			_, err := s.recordQueries(ctx, tx, drop.ID, d.ID, p.UserID, checked, carried, s.Now())
			return err
		}); err != nil {
			return nil, err
		}
	}

	m := &Manifest{Version: 1, DeployID: d.ID, Files: files, FileCount: len(files)}
	for _, f := range files {
		m.TotalBytes += f.Size
	}
	if _, ok := files["index.html"]; !ok {
		m.Warnings = append(m.Warnings, "No index.html at the site root")
	} else {
		m.Title, m.Description = pageMetaOf(ctx, tree, insp)
	}
	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := s.Blob.Put(ctx, ManifestKey(d.DropID, d.ID), strings.NewReader(string(body)), int64(len(body)), blob.PutOptions{ContentType: "application/json"}); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	return m, nil
}

// copyFile copies one file from a kept version into this one and answers its content type, worked
// out from the new path as the zip path does, sniffing the source only when the extension does not
// decide it.
func (s *Service) copyFile(ctx context.Context, dropID string, src copySource, deployID, path string, size int64) (string, error) {
	from := ObjectKey(dropID, src.Deploy, src.Path)
	ct := ContentTypeFor(path, nil)
	// An empty file has nothing to sniff, as the zip path finds, and a range read of it is refused.
	if ct == "application/octet-stream" && size > 0 {
		obj, err := s.Blob.Get(ctx, from, blob.GetOptions{Range: &blob.ByteRange{Start: 0, End: sniffBytes - 1}})
		if err != nil {
			return "", err
		}
		head, err := io.ReadAll(io.LimitReader(obj.Body, sniffBytes))
		_ = obj.Body.Close()
		if err != nil {
			return "", err
		}
		ct = ContentTypeFor(path, head)
	}
	start := time.Now()
	err := s.Blob.Copy(ctx, from, ObjectKey(dropID, deployID, path), blob.PutOptions{ContentType: ct})
	// Counted as the uploader counts its puts, so a bucket refusing copies shows in the blob metrics.
	if s.Uploader != nil && s.Uploader.Metrics != nil {
		s.Uploader.Metrics.ObserveBlob("copy", time.Since(start), err)
	}
	return ct, err
}

// Abandon closes an open plan at once and removes what it stored. Its author, an editor or an admin
// may. A plan that created its drop takes the drop with it, freeing the name.
func (s *Service) Abandon(ctx context.Context, p auth.Principal, deployID string) error {
	d, _, err := s.openPlan(ctx, p, deployID, false)
	if err != nil {
		return err
	}
	if d.CreatedBy != p.UserID {
		drop, err := s.Store.Drops().Get(ctx, d.DropID)
		if err != nil {
			return err
		}
		can, err := access.CanEdit(ctx, s.Store.Grants(), p, drop)
		if err != nil {
			return err
		}
		if !can {
			return ErrForbidden
		}
	}
	if err := ClosePlan(ctx, s.Store, d, true, "The plan was abandoned.", s.Now()); err != nil {
		return err
	}
	if err := DeleteDeployObjects(ctx, s.Blob, d.DropID, d.ID); err != nil {
		s.Log.Warn("abandoned plan's objects left for the janitor", "deploy", d.ID, "error", err)
	}
	if s.OnChange != nil {
		if drop, err := s.Store.Drops().Get(ctx, d.DropID); err == nil {
			s.OnChange(drop.Slug)
		}
	}
	return nil
}

// ClosePlan fails an open plan, Abandon's and the reaper's: the planned row becomes failed, and, when
// freeDrop is set, the drop is soft-deleted if nothing of it was ever published and no other version
// of it is on its way. The janitor's purge
// pass removes any object left behind.
func ClosePlan(ctx context.Context, st store.Store, d *store.Deploy, freeDrop bool, why string, now time.Time) error {
	return st.Tx(ctx, func(tx store.Store) error {
		next := *d
		next.Status, next.Error, next.FinishedAt, next.LeaseUntil = store.DeployFailed, why, &now, nil
		fired, err := tx.Deploys().Transition(ctx, &next, store.DeployPlanned)
		if err != nil {
			return err
		}
		if !fired {
			return ErrNotPlanned
		}
		// Whether the drop goes is decided by its rows, not by which plan created it: another
		// writer's plan, pending version or draft keeps it (store.DropRepo.SoftDeleteUnpublished).
		if freeDrop {
			if _, err := tx.Drops().SoftDeleteUnpublished(ctx, d.DropID, d.ID, store.ReasonFailedFirstDeploy, now); err != nil {
				return err
			}
		}
		return nil
	})
}
