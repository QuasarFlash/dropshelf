// Package storagecheck compares what the database records with what the bucket holds: every kept
// version's files and every ready asset must be there at the recorded size, and with Deep, with the
// recorded hash. It reads and never writes.
package storagecheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/store"
)

// deepReads is how many objects Deep reads at a time.
const deepReads = 4

// maxLeftoverKeys is how many leftover keys a report names; the count and size cover the rest.
const maxLeftoverKeys = 1000

// Kinds of finding.
const (
	MissingManifest    = "missing_manifest"
	UnreadableManifest = "unreadable_manifest"
	MissingFile        = "missing_file"
	WrongSize          = "wrong_size"
	WrongHash          = "wrong_hash"
	MissingAsset       = "missing_asset"
)

type Options struct {
	Deep     bool                  // also read every object and compare its SHA-256
	DropSlug string                // one drop; "" is every drop
	Progress func(done, total int) // called after each version and asset; may be nil
}

// Finding is one thing missing or damaged. Version is 0 for an asset.
type Finding struct {
	Drop    string `json:"drop"`
	Version int    `json:"version"`
	Asset   string `json:"asset,omitempty"`
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	Want    int64  `json:"want,omitempty"`
	Got     int64  `json:"got,omitempty"`
}

type Report struct {
	Drops           int       `json:"drops"`
	Versions        int       `json:"versions"`
	Assets          int       `json:"assets"`
	DamagedVersions int       `json:"damagedVersions"`
	DamagedAssets   int       `json:"damagedAssets"`
	Findings        []Finding `json:"findings"`
	LeftoverObjects int       `json:"leftoverObjects"`
	LeftoverBytes   int64     `json:"leftoverBytes"`
	LeftoverKeys    []string  `json:"leftoverKeys"`
	LeftoverKeysCut bool      `json:"leftoverKeysCut"`
}

// Damaged says whether anything recorded is missing or damaged. Leftovers are not damage.
func (r *Report) Damaged() bool { return len(r.Findings) > 0 }

// kept is a version the instance still serves or can publish: finished, and its objects not being
// deleted.
func kept(d *store.Deploy) bool {
	switch d.Status {
	case store.DeployLive, store.DeployReady, store.DeploySuperseded:
		return d.PurgedAt == nil && d.PurgingAt == nil
	}
	return false
}

// inFlight is a version still being written, whose objects are not leftovers yet.
func inFlight(d *store.Deploy) bool {
	return d.Status == store.DeployPending || d.Status == store.DeployPlanned
}

type version struct {
	slug, dropID string
	d            store.Deploy
}

type asset struct {
	slug string
	a    store.Asset
}

// checker is one run's state. What it holds besides the findings is the database's view of the
// instance, which is the size of the database and not of the bucket.
type checker struct {
	st   store.Store
	bl   blob.Store
	o    Options
	r    *Report
	done int
	all  int

	deploys  map[string]map[string]*store.Deploy // drop id, deploy id
	assetIDs map[string]map[string]bool          // drop id, ready asset id

	// The last drop and the last version found in the bucket and not in the database at the start,
	// with what was decided about each. A listing comes in key order, so a prefix's keys come
	// together and one decision covers them; remembering only the last keeps memory the same
	// however many prefixes the bucket holds.
	lastDrop, lastDeploy          string
	lastDropLive, lastDeployOwned bool
}

// Verify checks one drop or every drop that is not deleted.
func Verify(ctx context.Context, st store.Store, bl blob.Store, o Options) (*Report, error) {
	c := &checker{st: st, bl: bl, o: o, r: &Report{Findings: []Finding{}, LeftoverKeys: []string{}},
		deploys: map[string]map[string]*store.Deploy{}, assetIDs: map[string]map[string]bool{}}
	drops, err := c.drops(ctx)
	if err != nil {
		return nil, err
	}
	var versions []version
	var assets []asset
	for _, dr := range drops {
		deps, err := st.Deploys().ListByDrop(ctx, dr.ID)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]*store.Deploy, len(deps))
		for i := range deps {
			byID[deps[i].ID] = &deps[i]
		}
		c.deploys[dr.ID] = byID
		// Oldest first, which is how an operator reads a drop's versions.
		for i := len(deps) - 1; i >= 0; i-- {
			if kept(&deps[i]) {
				versions = append(versions, version{slug: dr.Slug, dropID: dr.ID, d: deps[i]})
			}
		}
		ids := map[string]bool{}
		for after := ""; ; {
			page, err := st.Assets().List(ctx, dr.ID, store.AssetQuery{Limit: 500, After: after})
			if err != nil {
				return nil, err
			}
			for _, a := range page.Items {
				assets = append(assets, asset{slug: dr.Slug, a: a})
				ids[a.ID] = true
			}
			if page.Next == "" {
				break
			}
			after = page.Next
		}
		c.assetIDs[dr.ID] = ids
	}
	c.r.Drops, c.r.Versions, c.r.Assets = len(drops), len(versions), len(assets)
	c.all = len(versions) + len(assets)

	for _, v := range versions {
		if err := c.version(ctx, v); err != nil {
			return nil, err
		}
		c.step()
	}
	for _, a := range assets {
		if err := c.asset(ctx, a); err != nil {
			return nil, err
		}
		c.step()
	}
	prefix := "drops/"
	if o.DropSlug != "" {
		prefix = deploy.DropPrefix(drops[0].ID)
	}
	if err := c.leftovers(ctx, prefix); err != nil {
		return nil, err
	}
	return c.r, nil
}

func (c *checker) step() {
	c.done++
	if c.o.Progress != nil {
		c.o.Progress(c.done, c.all)
	}
}

// maxDropPasses is how many times at most the drops are listed. On an instance where drops are
// made faster than a pass takes, every pass finds a new one.
const maxDropPasses = 3

func (c *checker) drops(ctx context.Context) ([]store.Drop, error) {
	if c.o.DropSlug != "" {
		d, err := c.st.Drops().Reserved(ctx, c.o.DropSlug)
		if err != nil {
			return nil, err
		}
		return []store.Drop{*d}, nil
	}
	// The listing pages by when a drop last changed, so a drop edited while it runs can move past
	// a page boundary and be missed. The listing is repeated until a whole pass finds no drop the
	// earlier passes missed, maxDropPasses times at most.
	var out []store.Drop
	seen := map[string]bool{}
	for pass := 1; ; pass++ {
		found := false
		for cursor := ""; ; {
			page, err := c.st.Drops().ListAll(ctx, store.ListOptions{Limit: 200, Cursor: cursor, State: store.StateAll})
			if err != nil {
				return nil, err
			}
			for _, d := range page.Items {
				if !seen[d.ID] {
					seen[d.ID], found = true, true
					out = append(out, d)
				}
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		if !found || pass == maxDropPasses {
			return out, nil
		}
	}
}

// version checks one version: its manifest, then one listing of its prefix against the manifest.
func (c *checker) version(ctx context.Context, v version) error {
	find := func(kind, path string, want, got int64) Finding {
		return Finding{Drop: v.slug, Version: v.d.Version, Kind: kind, Path: path, Want: want, Got: got}
	}
	m, err := c.manifest(ctx, v)
	var findings []Finding
	switch {
	case errors.Is(err, blob.ErrNotFound):
		findings = []Finding{find(MissingManifest, "", 0, 0)}
	case errors.Is(err, errUnreadable):
		findings = []Finding{find(UnreadableManifest, "", 0, 0)}
	case err != nil:
		return err
	}
	if m != nil {
		findings, err = c.files(ctx, v, m, find)
		if err != nil {
			return err
		}
	}
	if len(findings) == 0 {
		return nil
	}
	// The reaper may have started on this version, or on its whole drop, while it was read: what it
	// deleted is not damage.
	now, err := c.st.Deploys().Get(ctx, v.d.ID)
	if err == nil && kept(now) {
		err = c.dropLive(ctx, v.dropID)
	}
	if errors.Is(err, store.ErrNotFound) || (err == nil && !kept(now)) {
		c.r.Versions--
		return nil
	}
	if err != nil {
		return err
	}
	c.r.DamagedVersions++
	c.r.Findings = append(c.r.Findings, findings...)
	return nil
}

// errUnreadable is a manifest that is there and cannot be trusted.
var errUnreadable = errors.New("unreadable manifest")

// maxManifestBytes is the most of a manifest the check reads. It is above the server's default
// cache.manifestMaxBytes, so a manifest the server can serve is read whole, and one past it is
// reported unreadable instead of being read into memory however large it is.
var maxManifestBytes int64 = 64 << 20

// manifest reads the version's manifest whole, so that an error reading it, which stops the run,
// is told apart from a manifest that does not hold this version's files, which is a finding.
func (c *checker) manifest(ctx context.Context, v version) (*deploy.Manifest, error) {
	o, err := c.bl.Get(ctx, deploy.ManifestKey(v.dropID, v.d.ID), blob.GetOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = o.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(o.Body, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxManifestBytes {
		return nil, errUnreadable
	}
	var m deploy.Manifest
	if json.Unmarshal(b, &m) != nil || m.DeployID != v.d.ID || m.Files == nil || len(m.Files) != m.FileCount ||
		(v.d.FileCount != 0 && v.d.FileCount != len(m.Files)) {
		return nil, errUnreadable
	}
	return &m, nil
}

// dropLive answers nil when the drop is there and not deleted, and store.ErrNotFound when it is not.
func (c *checker) dropLive(ctx context.Context, dropID string) error {
	d, err := c.st.Drops().Get(ctx, dropID)
	if err == nil && d.DeletedAt != nil {
		return store.ErrNotFound
	}
	return err
}

// files lists the version's prefix once and holds the manifest's files to it. Objects under the
// prefix that the manifest does not name are leftovers.
func (c *checker) files(ctx context.Context, v version, m *deploy.Manifest, find func(string, string, int64, int64) Finding) ([]Finding, error) {
	prefix := deploy.DeployPrefix(v.dropID, v.d.ID)
	manifestKey := deploy.ManifestKey(v.dropID, v.d.ID)
	sizes := make(map[string]int64, len(m.Files))
	err := c.bl.List(ctx, prefix, func(i blob.Info) error {
		p := strings.TrimPrefix(i.Key, prefix)
		if _, ok := m.Files[p]; ok {
			sizes[p] = i.Size
		} else if i.Key != manifestKey {
			c.leftover(i)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(m.Files))
	for p := range m.Files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var out []Finding
	var hashed []string
	for _, p := range paths {
		want := m.Files[p].Size
		got, ok := sizes[p]
		switch {
		case !ok:
			out = append(out, find(MissingFile, p, want, 0))
		case got != want:
			out = append(out, find(WrongSize, p, want, got))
		case c.o.Deep:
			hashed = append(hashed, p)
		}
	}
	if len(hashed) == 0 {
		return out, nil
	}
	bad, gone, err := c.hashes(ctx, len(hashed), func(i int) (string, string) {
		return deploy.ObjectKey(v.dropID, v.d.ID, hashed[i]), m.Files[hashed[i]].SHA256
	})
	if err != nil {
		return nil, err
	}
	for _, i := range gone {
		out = append(out, find(MissingFile, hashed[i], m.Files[hashed[i]].Size, 0))
	}
	for _, i := range bad {
		out = append(out, find(WrongHash, hashed[i], 0, 0))
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// hashes reads n objects, deepReads at a time, and answers the indexes whose SHA-256 is not the one
// recorded and those of objects gone since they were listed, each in order.
func (c *checker) hashes(ctx context.Context, n int, at func(int) (key, sum string)) (bad, gone []int, err error) {
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(deepReads)
	for i := range n {
		g.Go(func() error {
			key, want := at(i)
			got, err := sum(gctx, c.bl, key)
			if errors.Is(err, blob.ErrNotFound) {
				mu.Lock()
				gone = append(gone, i)
				mu.Unlock()
				return nil
			}
			if err != nil {
				return err
			}
			if !strings.EqualFold(got, want) {
				mu.Lock()
				bad = append(bad, i)
				mu.Unlock()
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	slices.Sort(bad)
	slices.Sort(gone)
	return bad, gone, nil
}

func sum(ctx context.Context, bl blob.Store, key string) (string, error) {
	o, err := bl.Get(ctx, key, blob.GetOptions{})
	if err != nil {
		return "", err
	}
	defer func() { _ = o.Body.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, o.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// asset checks one ready asset's object.
func (c *checker) asset(ctx context.Context, a asset) error {
	find := func(kind string, want, got int64) Finding {
		return Finding{Drop: a.slug, Asset: a.a.ID, Kind: kind, Path: a.a.Name, Want: want, Got: got}
	}
	var f *Finding
	info, err := c.bl.Head(ctx, deploy.AssetKey(a.a.DropID, a.a.ID))
	switch {
	case errors.Is(err, blob.ErrNotFound):
		f = ptr(find(MissingAsset, a.a.Size, 0))
	case err != nil:
		return err
	case info.Size != a.a.Size:
		f = ptr(find(WrongSize, a.a.Size, info.Size))
	case c.o.Deep:
		bad, gone, err := c.hashes(ctx, 1, func(int) (string, string) { return deploy.AssetKey(a.a.DropID, a.a.ID), a.a.SHA256 })
		if err != nil {
			return err
		}
		if len(gone) > 0 {
			f = ptr(find(MissingAsset, a.a.Size, 0))
		} else if len(bad) > 0 {
			f = ptr(find(WrongHash, 0, 0))
		}
	}
	if f == nil {
		return nil
	}
	// A visitor or the reaper may have removed it, or its whole drop, while it was read.
	now, err := c.st.Assets().Get(ctx, a.a.DropID, a.a.ID)
	if err == nil && now.Status == store.AssetReady {
		err = c.dropLive(ctx, a.a.DropID)
	}
	if errors.Is(err, store.ErrNotFound) || (err == nil && now.Status != store.AssetReady) {
		c.r.Assets--
		return nil
	}
	if err != nil {
		return err
	}
	c.r.DamagedAssets++
	c.r.Findings = append(c.r.Findings, *f)
	return nil
}

func ptr[T any](v T) *T { return &v }

// leftovers counts the objects under prefix that belong to nothing: not a kept version's (those
// were seen when the version was checked), not a version in flight's, not an asset's. Anything the
// database did not know at the start is looked up again before it is counted, so a version or an
// asset that arrived during the run is not a leftover.
func (c *checker) leftovers(ctx context.Context, prefix string) error {
	return c.bl.List(ctx, prefix, func(i blob.Info) error {
		owned, err := c.owned(ctx, i.Key)
		if err != nil {
			return err
		}
		if !owned {
			c.leftover(i)
		}
		return nil
	})
}

func (c *checker) owned(ctx context.Context, key string) (bool, error) {
	dropID, rest, _ := strings.Cut(strings.TrimPrefix(key, "drops/"), "/")
	second, tail, _ := strings.Cut(rest, "/")
	if second == "" || tail == "" {
		return false, nil
	}
	if second == "_assets" {
		if c.assetIDs[dropID][tail] {
			return true, nil
		}
		// A pending asset is an upload in flight; a ready one arrived during the run.
		_, err := c.st.Assets().Get(ctx, dropID, tail)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	}
	if d, ok := c.deploys[dropID][second]; ok && (kept(d) || inFlight(d)) {
		// A kept version's objects were all accounted for when it was checked.
		return true, nil
	}
	if _, known := c.deploys[dropID][second]; known {
		return false, nil
	}
	return c.unknownDeploy(ctx, dropID, second)
}

// unknownDeploy decides on a deploy the start of the run did not see: one that began meanwhile, or
// one of a drop that is deleted or gone.
func (c *checker) unknownDeploy(ctx context.Context, dropID, id string) (bool, error) {
	key := dropID + "/" + id
	if key == c.lastDeploy {
		return c.lastDeployOwned, nil
	}
	if dropID != c.lastDrop {
		live := true
		if _, listed := c.deploys[dropID]; !listed {
			err := c.dropLive(ctx, dropID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, err
			}
			live = err == nil
		}
		c.lastDrop, c.lastDropLive = dropID, live
	}
	owned := false
	if c.lastDropLive {
		d, err := c.st.Deploys().Get(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		owned = err == nil && d.DropID == dropID && (kept(d) || inFlight(d))
	}
	c.lastDeploy, c.lastDeployOwned = key, owned
	return owned, nil
}

func (c *checker) leftover(i blob.Info) {
	c.r.LeftoverObjects++
	c.r.LeftoverBytes += i.Size
	if len(c.r.LeftoverKeys) < maxLeftoverKeys {
		c.r.LeftoverKeys = append(c.r.LeftoverKeys, i.Key)
	} else {
		c.r.LeftoverKeysCut = true
	}
}

// WriteText writes the report for the operator's terminal. Leftover keys are never printed here:
// cleanup may be deleting them at that moment, and --json has them.
func (r *Report) WriteText(w io.Writer) error {
	var b strings.Builder
	type key struct {
		drop    string
		version int
	}
	var order []key
	byVersion := map[key][]Finding{}
	for _, f := range r.Findings {
		if f.Version == 0 {
			continue
		}
		k := key{f.Drop, f.Version}
		if _, ok := byVersion[k]; !ok {
			order = append(order, k)
		}
		byVersion[k] = append(byVersion[k], f)
	}
	for _, k := range order {
		head := fmt.Sprintf("  FAIL  %s v%d: ", oneLine(k.drop), k.version)
		var missing []string
		for _, f := range byVersion[k] {
			switch f.Kind {
			case MissingManifest:
				b.WriteString(head + "manifest missing\n")
			case UnreadableManifest:
				b.WriteString(head + "manifest cannot be read\n")
			case MissingFile:
				missing = append(missing, f.Path)
			}
		}
		if len(missing) > 0 {
			b.WriteString(head + count(len(missing), "file") + " missing\n")
			for _, p := range missing {
				b.WriteString("          " + oneLine(p) + "\n")
			}
		}
		for _, f := range byVersion[k] {
			switch f.Kind {
			case WrongSize:
				fmt.Fprintf(&b, "%s%s is %s bytes, recorded %s\n", head, oneLine(f.Path), thousands(f.Got), thousands(f.Want))
			case WrongHash:
				b.WriteString(head + oneLine(f.Path) + " does not match its recorded hash\n")
			}
		}
	}
	for _, f := range r.Findings {
		if f.Version != 0 {
			continue
		}
		head := fmt.Sprintf("  FAIL  %s asset %s (%s): ", oneLine(f.Drop), oneLine(f.Path), oneLine(f.Asset))
		switch f.Kind {
		case MissingAsset:
			b.WriteString(head + "missing\n")
		case WrongSize:
			fmt.Fprintf(&b, "%sis %s bytes, recorded %s\n", head, thousands(f.Got), thousands(f.Want))
		case WrongHash:
			b.WriteString(head + "does not match its recorded hash\n")
		}
	}
	if r.LeftoverObjects > 0 {
		verb := "belong"
		if r.LeftoverObjects == 1 {
			verb = "belongs"
		}
		fmt.Fprintf(&b, "  note  %s (%s) %s to no version or asset\n", count(r.LeftoverObjects, "object"), size(r.LeftoverBytes), verb)
	}
	complete := []counted{{r.Versions - r.DamagedVersions, "version"}}
	if r.Assets > 0 {
		complete = append(complete, counted{r.Assets - r.DamagedAssets, "asset"})
	}
	head := fmt.Sprintf("Checking %s of %s, and %s\n", count(r.Versions, "version"), count(r.Drops, "drop"), count(r.Assets, "asset"))
	if b.Len() > 0 {
		head += "\n"
	}
	body := b.String()
	b.Reset()
	b.WriteString(head + body + "\n" + sentence(complete, "complete"))
	var damaged []counted
	if r.DamagedVersions > 0 {
		damaged = append(damaged, counted{r.DamagedVersions, "version"})
	}
	if r.DamagedAssets > 0 {
		damaged = append(damaged, counted{r.DamagedAssets, "asset"})
	}
	if len(damaged) > 0 {
		b.WriteString(" " + sentence(damaged, "damaged"))
	}
	b.WriteString("\n")
	_, err := io.WriteString(w, b.String())
	return err
}

type counted struct {
	n    int
	noun string
}

// sentence is "1,282 versions and 96 assets are complete.", or "1 asset is damaged."
func sentence(parts []counted, state string) string {
	words := make([]string, len(parts))
	for i, p := range parts {
		words[i] = count(p.n, p.noun)
	}
	verb := "are"
	if len(parts) == 1 && parts[0].n == 1 {
		verb = "is"
	}
	return strings.Join(words, " and ") + " " + verb + " " + state + "."
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return thousands(int64(n)) + " " + noun + "s"
}

// thousands writes n with a comma between each group of three digits.
func thousands(n int64) string {
	s := fmt.Sprint(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// size is bytes as people read them: "10 B", "3.1 MiB".
func size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v, units := float64(n)/1024, []string{"KiB", "MiB", "GiB", "TiB"}
	u := 0
	for v >= 1024 && u < len(units)-1 {
		v /= 1024
		u++
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + units[u]
}

// oneLine escapes control characters, so a file name cannot break the report's lines.
func oneLine(s string) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isControl(r) {
			q := fmt.Sprintf("%q", string(r))
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) }
