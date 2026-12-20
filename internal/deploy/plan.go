package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// A version made from changes (design 2026-11-11 section 6.3): a plan says what differs from the
// version it is built on; the server answers which bytes it still needs, they are sent, and a commit
// assembles the version by copying everything else inside the drop.

// PlanTTL is how long a plan stays open, the upload ticket's lifetime.
const PlanTTL = 10 * time.Minute

// MaxInlineBytes is how much content one plan may carry inline, after decoding.
const MaxInlineBytes = 5 << 20

var (
	// ErrBaseGone refuses a write built on a version whose files are no longer kept.
	ErrBaseGone = errors.New("deploy: the files of the version this write is built on are no longer kept")
	// ErrBaseRequired refuses a write that names no base on a drop that has been live.
	ErrBaseRequired = errors.New("deploy: a write to a drop that has been live names the version it is built on")
	// ErrInlineTooLarge refuses a plan whose inline content is over MaxInlineBytes.
	ErrInlineTooLarge = errors.New("deploy: inline content is over 5 MB; send the larger files by hash")
)

// PlanChange is one path's change: removed, or its new bytes given inline (Content) or by SHA256
// and Size, to be sent or copied.
type PlanChange struct {
	Remove  bool
	SHA256  string // hex; required unless Remove or Content
	Size    int64
	Content []byte // nil when the bytes are sent later
}

// PlanRequest is a write described by its changes. Drop nil creates a drop, with Slug, Type,
// Retention, Visibility and Name as Create takes them.
type PlanRequest struct {
	Principal                         auth.Principal
	Drop                              *store.Drop
	Slug, Type, Retention, Visibility string
	Name                              *string
	Base, Note, Source                string
	// Publish nil is true when the write creates the drop, else false (section 6.3).
	Publish *bool
	Changes map[string]PlanChange
}

// PlanResult is an open plan: the drop, the planned deploy, the paths whose bytes must be sent, and
// when the plan expires. Unchanged says the changes leave the base as it is; no deploy was made.
type PlanResult struct {
	Drop      *store.Drop
	Deploy    *store.Deploy
	Need      []string
	ExpiresAt time.Time
	Unchanged bool
}

// copySource is where a file the plan did not carry is copied from at commit: a kept version of the
// same drop and the path it holds the bytes under.
type copySource struct {
	Deploy string `json:"deploy"`
	Path   string `json:"path"`
	// Size is the held file's, from its version's manifest; a plan's declared size must equal it.
	Size int64 `json:"-"`
}

// storedPlan is a planned deploy's Plan column. Files is the version to be: every path with its
// hash and size (and the content type of a file already in this deploy's prefix). Sent is the paths
// whose bytes came inline with the plan; Need every path whose bytes its writer sends, whether or not
// they have arrived (a commit checks what has); From where each other path is copied from.
type storedPlan struct {
	Files     map[string]FileEntry  `json:"files"`
	Sent      map[string]bool       `json:"sent,omitempty"`
	Need      []string              `json:"need,omitempty"`
	From      map[string]copySource `json:"from,omitempty"`
	ExpiresAt time.Time             `json:"expiresAt"`
	// New says the plan created its drop, so its failure frees the name.
	New bool `json:"new,omitempty"`
}

// listTree is a version known by its file list alone, which is all InspectTree reads.
type listTree []Entry

func (l listTree) Entries() []Entry { return l }
func (l listTree) Open(_ context.Context, p string) (io.ReadCloser, error) {
	return nil, errNoSuchPath(p)
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// checkChange validates one change and returns its entry, hashing inline content.
func checkChange(p string, c PlanChange) (FileEntry, error) {
	if err := checkPath(p); err != nil {
		return FileEntry{}, err
	}
	if usesReservedName(p) && p != connector.QueriesPath {
		return FileEntry{}, invalid("entry %q: the %s prefix is reserved", p, ReservedPrefix)
	}
	if c.Remove {
		return FileEntry{}, nil
	}
	if c.Content != nil {
		h := sha256.Sum256(c.Content)
		got := hex.EncodeToString(h[:])
		if c.SHA256 != "" && c.SHA256 != got {
			return FileEntry{}, invalid("the content of %q does not match its sha256", p)
		}
		if c.Size != 0 && c.Size != int64(len(c.Content)) {
			return FileEntry{}, invalid("the content of %q is %d bytes, not the %d declared", p, len(c.Content), c.Size)
		}
		return FileEntry{SHA256: got, Size: int64(len(c.Content)), Reserved: p == connector.QueriesPath}, nil
	}
	if !isHexSHA256(c.SHA256) {
		return FileEntry{}, invalid("%q needs its content, or its sha256 as 64 lowercase hex characters and its size", p)
	}
	if c.Size < 0 {
		return FileEntry{}, invalid("%q has a negative size", p)
	}
	return FileEntry{SHA256: c.SHA256, Size: c.Size, Reserved: p == connector.QueriesPath}, nil
}

// Plan records a planned version: the base's files plus the changes, checked against the deploy
// limits, with inline content stored at once and the bytes it still needs listed (section 6.3).
func (s *Service) Plan(ctx context.Context, req PlanRequest) (*PlanResult, error) {
	note, err := CheckNote(req.Note)
	if err != nil {
		return nil, err
	}
	publish := req.Drop == nil
	if req.Publish != nil {
		publish = *req.Publish
	}

	// What the write is built on, and what is already kept in the drop to copy from.
	var base *store.Deploy
	var baseFiles map[string]FileEntry
	var kept []store.Deploy
	if req.Drop != nil {
		if base, baseFiles, kept, err = s.planBase(ctx, req); err != nil {
			return nil, err
		}
	} else if err := s.checkNewDrop(ctx, req); err != nil {
		return nil, err
	}

	// The version to be.
	target := make(map[string]FileEntry, len(baseFiles)+len(req.Changes))
	for p, f := range baseFiles {
		target[p] = f
	}
	var inlineBytes int64
	changed := map[string]FileEntry{}
	for p, c := range req.Changes {
		fe, err := checkChange(p, c)
		if err != nil {
			return nil, err
		}
		if c.Remove {
			delete(target, p)
			continue
		}
		inlineBytes += int64(len(c.Content))
		if inlineBytes > MaxInlineBytes {
			return nil, ErrInlineTooLarge
		}
		if old, ok := baseFiles[p]; ok && old.SHA256 == fe.SHA256 && c.Content == nil {
			continue // the same bytes under the same path: nothing to do
		}
		target[p] = fe
		changed[p] = fe
	}
	if base != nil && sameFiles(target, baseFiles) {
		return &PlanResult{Drop: req.Drop, Unchanged: true}, nil
	}
	entries := make(listTree, 0, len(target))
	for p, f := range target {
		entries = append(entries, Entry{Path: p, DeclaredSize: f.Size})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	insp, err := InspectTree(entries, s.Limits)
	if err != nil {
		return nil, err
	}

	// Where each file comes from: this deploy's prefix (inline), the base (unchanged), another kept
	// version of this drop holding the same bytes, or the writer (need).
	now := s.Now()
	sp := storedPlan{Files: target, Sent: map[string]bool{}, From: map[string]copySource{}, ExpiresAt: now.Add(PlanTTL), New: req.Drop == nil}
	// The kept versions' manifests are read only once a file arrives without its bytes: an edit sent
	// inline, or a removal, needs none of them.
	var held map[string]copySource
	for p := range target {
		if _, ok := changed[p]; !ok {
			sp.From[p] = copySource{Deploy: base.ID, Path: p}
		}
	}
	for p, fe := range changed {
		if req.Changes[p].Content != nil {
			sp.Sent[p] = true
			continue
		}
		if held == nil {
			held = s.heldHashes(ctx, req.Drop, kept)
		}
		switch {
		case held[fe.SHA256] != copySource{}:
			src := held[fe.SHA256]
			if src.Size != fe.Size {
				return nil, &HashMismatchError{Path: p}
			}
			sp.From[p] = src
		default:
			sp.Need = append(sp.Need, p)
		}
	}
	sort.Strings(sp.Need)

	dep := &store.Deploy{ID: ulid.Make().String(), Status: store.DeployPlanned, Source: req.Source, CreatedBy: req.Principal.UserID,
		CreatedAt: now, Note: note, PublishWanted: publish}
	if base != nil {
		id := base.ID
		dep.BaseID = &id
	}
	drop := req.Drop
	if drop == nil {
		if drop, err = s.newDropRow(req, now); err != nil {
			return nil, err
		}
	}
	dep.DropID = drop.ID

	// The inline bytes go in before the row that names them, so a plan is never open with its
	// content missing; a row that is never written leaves objects the cleanup below removes.
	for p := range sp.Sent {
		fe := target[p]
		content := req.Changes[p].Content
		fe.ContentType = ContentTypeFor(p, content[:min(len(content), sniffBytes)])
		target[p] = fe
		if err := s.Blob.Put(ctx, ObjectKey(drop.ID, dep.ID, p), bytes.NewReader(content), int64(len(content)), blob.PutOptions{ContentType: fe.ContentType}); err != nil {
			s.dropPlanObjects(drop.ID, dep.ID)
			return nil, fmt.Errorf("deploy: store %s: %w", p, err)
		}
	}
	if dep.Plan, err = json.Marshal(sp); err != nil {
		return nil, err
	}

	c := charge{ownerID: drop.OwnerID, dropID: drop.ID, bytes: insp.TotalDeclared, countBytes: publish}
	if req.Drop == nil {
		c.dropID = ""
	}
	err = s.Store.Tx(ctx, func(tx store.Store) error {
		if req.Drop == nil {
			if _, err := s.checkLimits(ctx, tx, req.Principal, c, true); err != nil {
				return err
			}
			if err := insertDrop(ctx, tx, drop, req.Slug); err != nil {
				return err
			}
		} else if err := checkUploadGeneration(ctx, tx, drop); err != nil {
			return err
		}
		return tx.Deploys().Create(ctx, dep)
	})
	if err != nil {
		s.dropPlanObjects(drop.ID, dep.ID)
		return nil, err
	}
	return &PlanResult{Drop: drop, Deploy: dep, Need: sp.Need, ExpiresAt: sp.ExpiresAt}, nil
}

// planBase settles what a write to an existing drop is built on and what the drop keeps: the base
// and its files, and every kept version.
func (s *Service) planBase(ctx context.Context, req PlanRequest) (*store.Deploy, map[string]FileEntry, []store.Deploy, error) {
	drop := req.Drop
	can, err := access.CanEdit(ctx, s.Store.Grants(), req.Principal, drop)
	if err != nil {
		return nil, nil, nil, err
	}
	if !can {
		return nil, nil, nil, ErrForbidden
	}
	if req.Type != "" && req.Type != drop.Type {
		return nil, nil, nil, ErrTypeMismatch
	}
	if err := s.requireLive(ctx, drop.ID); err != nil {
		return nil, nil, nil, err
	}
	deps, err := s.Store.Deploys().ListByDrop(ctx, drop.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	var kept []store.Deploy
	beenLive := false
	for _, d := range deps {
		switch d.Status {
		case store.DeployLive, store.DeploySuperseded:
			beenLive = true
		case store.DeployReady:
		default:
			continue
		}
		if d.PurgedAt == nil && d.PurgingAt == nil {
			kept = append(kept, d)
		}
	}
	if req.Base == "" {
		if beenLive {
			return nil, nil, nil, ErrBaseRequired
		}
		return nil, nil, kept, nil
	}
	base, err := s.resolveBase(ctx, drop, req.Base)
	if err != nil {
		return nil, nil, nil, err
	}
	if base.PurgedAt != nil || base.PurgingAt != nil {
		return nil, nil, nil, ErrBaseGone
	}
	m, err := ReadManifest(ctx, s.Blob, drop.ID, base.ID)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, nil, nil, ErrBaseGone
	}
	if err != nil {
		return nil, nil, nil, err
	}
	files := make(map[string]FileEntry, len(m.Files))
	for p, f := range m.Files {
		files[p] = f
	}
	return base, files, kept, nil
}

// heldHashes is, by hash, a kept version of the drop that holds those bytes and under which path.
// A manifest that cannot be read contributes nothing: its bytes are asked for instead.
func (s *Service) heldHashes(ctx context.Context, drop *store.Drop, kept []store.Deploy) map[string]copySource {
	held := map[string]copySource{}
	if drop == nil {
		return held
	}
	for _, d := range kept {
		m, err := ReadManifest(ctx, s.Blob, drop.ID, d.ID)
		if err != nil {
			continue
		}
		paths := make([]string, 0, len(m.Files))
		for p := range m.Files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		for _, p := range paths {
			if _, ok := held[m.Files[p].SHA256]; !ok {
				held[m.Files[p].SHA256] = copySource{Deploy: d.ID, Path: p, Size: m.Files[p].Size}
			}
		}
	}
	return held
}

// checkNewDrop is Create's validation of a new drop, before anything is written.
func (s *Service) checkNewDrop(ctx context.Context, req PlanRequest) error {
	if _, err := s.Retention.Parse(req.Retention); err != nil {
		return err
	}
	if !store.ValidType(req.Type) {
		return ErrUnknownType
	}
	if req.Visibility != "" {
		if err := s.CheckVisibility(req.Visibility); err != nil {
			return err
		}
	}
	if req.Slug != "" {
		if err := s.Slugs.Check(req.Slug); err != nil {
			return err
		}
		if _, err := s.Store.Drops().Reserved(ctx, req.Slug); err == nil {
			return ErrSlugTaken
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	_, err := s.checkLimits(ctx, s.Store, req.Principal, charge{ownerID: req.Principal.UserID}, false)
	return err
}

// newDropRow is the drop a plan creates, not yet inserted.
func (s *Service) newDropRow(req PlanRequest, now time.Time) (*store.Drop, error) {
	policy, err := s.Retention.Parse(req.Retention)
	if err != nil {
		return nil, err
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = store.VisibilityPublic
	}
	return &store.Drop{Type: req.Type, ID: ulid.Make().String(), OwnerID: req.Principal.UserID, Visibility: visibility,
		RetentionDays: policy.Days, ExpiresAt: policy.ExpiresAt(now), CreatedAt: now, UpdatedAt: now, Name: req.Name}, nil
}

// dropPlanObjects removes what a plan stored before its row was refused. It runs on a context of its
// own: the request may be what ended.
func (s *Service) dropPlanObjects(dropID, deployID string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := DeleteDeployObjects(ctx, s.Blob, dropID, deployID); err != nil {
		s.Log.Warn("plan objects left behind", "drop", dropID, "deploy", deployID, "error", err)
	}
}

// sameFiles says two file lists hold the same paths with the same bytes.
func sameFiles(a, b map[string]FileEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for p, f := range a {
		if g, ok := b[p]; !ok || g.SHA256 != f.SHA256 {
			return false
		}
	}
	return true
}
