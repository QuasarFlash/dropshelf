package storagecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	blobfs "github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/blob/s3"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/store"
	"github.com/dropshelf/dropshelf/internal/store/postgres"
)

// instance is a database and a bucket with one member, and helpers that store drops, versions and
// assets the way the server does: rows in the database, objects in the bucket.
type instance struct {
	t   *testing.T
	st  store.Store
	bl  blob.Store
	now time.Time
}

func newInstance(t *testing.T, bl blob.Store) *instance {
	t.Helper()
	db, err := postgres.Open(lifecycletest.PostgresURL(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	if bl == nil {
		bl, err = blobfs.New(t.TempDir())
		require.NoError(t, err)
	}
	now := time.Now().UTC()
	require.NoError(t, db.Users().Create(context.Background(), &store.User{ID: "OWNER", Email: "owner@example.com", CreatedAt: now, LastLoginAt: now}))
	return &instance{t: t, st: db, bl: bl, now: now}
}

func (in *instance) drop(slug string) string {
	in.t.Helper()
	id := ulid.Make().String()
	require.NoError(in.t, in.st.Drops().Create(context.Background(), &store.Drop{Type: store.TypeSite, ID: id, Slug: slug, OwnerID: "OWNER",
		Visibility: store.VisibilityPublic, CreatedAt: in.now, UpdatedAt: in.now}))
	return id
}

func (in *instance) put(key string, body []byte) {
	in.t.Helper()
	require.NoError(in.t, in.bl.Put(context.Background(), key, bytes.NewReader(body), int64(len(body)), blob.PutOptions{ContentType: "text/plain"}))
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// version stores a finished version of the drop with these files and answers its row.
func (in *instance) version(dropID string, status store.DeployStatus, files map[string]string) *store.Deploy {
	in.t.Helper()
	ctx := context.Background()
	d := &store.Deploy{ID: ulid.Make().String(), DropID: dropID, Status: status, FileCount: len(files), Source: "api", CreatedBy: "OWNER", CreatedAt: in.now}
	if status == store.DeployPending {
		lease := in.now.Add(time.Hour)
		d.LeaseUntil = &lease
	} else {
		d.FinishedAt = &in.now
	}
	require.NoError(in.t, in.st.Deploys().Create(ctx, d))
	m := deploy.Manifest{DeployID: d.ID, FileCount: len(files), Files: map[string]deploy.FileEntry{}}
	for p, body := range files {
		in.put(deploy.ObjectKey(dropID, d.ID, p), []byte(body))
		m.Files[p] = deploy.FileEntry{Size: int64(len(body)), SHA256: hash([]byte(body)), ContentType: "text/plain"}
		m.TotalBytes += int64(len(body))
	}
	b, err := json.Marshal(m)
	require.NoError(in.t, err)
	in.put(deploy.ManifestKey(dropID, d.ID), b)
	return d
}

// asset stores an uploaded asset, ready unless pending is set.
func (in *instance) asset(dropID, name, body string, pending bool) string {
	in.t.Helper()
	ctx := context.Background()
	a := &store.Asset{DropID: dropID, ID: ulid.Make().String(), Name: name, ContentType: "text/plain", Size: int64(len(body)), Status: store.AssetPending, CreatedBy: "OWNER", CreatedAt: in.now}
	require.NoError(in.t, in.st.Assets().Reserve(ctx, a, 1<<30))
	in.put(deploy.AssetKey(dropID, a.ID), []byte(body))
	if !pending {
		require.NoError(in.t, in.st.Assets().MarkReady(ctx, dropID, a.ID, hash([]byte(body))))
	}
	return a.ID
}

// purging marks the version as the reaper does when it starts deleting its objects.
func purging(t *testing.T, st store.Store, id string) {
	t.Helper()
	ctx, now := context.Background(), time.Now()
	require.NoError(t, st.Deploys().RenewLease(ctx, id, now.Add(time.Hour)))
	fired, err := st.Deploys().MarkPurging(ctx, id, now)
	require.NoError(t, err)
	require.True(t, fired)
}

func (in *instance) remove(key string) {
	in.t.Helper()
	require.NoError(in.t, in.bl.Delete(context.Background(), []string{key}))
}

func (in *instance) verify(o Options) *Report {
	in.t.Helper()
	r, err := Verify(context.Background(), in.st, in.bl, o)
	require.NoError(in.t, err)
	return r
}

func TestCleanStore(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	in.version(a, store.DeployLive, map[string]string{"index.html": "<h1>hi</h1>", "app.js": "go()"})
	in.version(a, store.DeployReady, map[string]string{"index.html": "draft"})
	in.version(in.drop("report"), store.DeploySuperseded, map[string]string{"index.html": "q3"})
	in.asset(a, "photo.png", "png bytes", false)

	r := in.verify(Options{Deep: true})
	require.Empty(t, r.Findings)
	require.False(t, r.Damaged())
	require.Equal(t, 2, r.Drops)
	require.Equal(t, 3, r.Versions)
	require.Equal(t, 1, r.Assets)
	require.Zero(t, r.LeftoverObjects)
}

func TestArchiveRetainedFilesAndAssets(t *testing.T) {
	in := newInstance(t, nil)
	id := in.drop("report")
	d := in.version(id, store.DeployReady, map[string]string{"index.html": "hi"})
	a := in.asset(id, "logo.png", "logo", false)
	ctx := context.Background()
	require.NoError(t, in.st.Tx(ctx, func(tx store.Store) error {
		return tx.Drops().SetArchive(ctx, id, &in.now, nil, nil, 6, in.now)
	}))
	in.remove(deploy.ObjectKey(id, d.ID, "index.html"))
	in.remove(deploy.AssetKey(id, a))
	for _, slug := range []string{"", "report"} {
		t.Run("scope="+slug, func(t *testing.T) {
			check := *in
			check.t = t
			r := check.verify(Options{DropSlug: slug, Deep: true})
			require.ElementsMatch(t, []Finding{
				{Drop: "report", Version: d.Version, Kind: "missing_file", Path: "index.html", Want: 2},
				{Drop: "report", Asset: a, Kind: "missing_asset", Path: "logo.png", Want: 4},
			}, r.Findings)
		})
	}
}

func TestMissingFile(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "hi", "img/logo.png": "png"})
	in.remove(deploy.ObjectKey(a, d.ID, "img/logo.png"))

	r := in.verify(Options{})
	require.True(t, r.Damaged())
	require.Equal(t, []Finding{{Drop: "lunch", Version: d.Version, Kind: "missing_file", Path: "img/logo.png", Want: 3}}, r.Findings)
	require.Equal(t, 1, r.DamagedVersions)
}

func TestWrongSize(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("report")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "the whole report"})
	in.put(deploy.ObjectKey(a, d.ID, "index.html"), []byte("cut"))

	r := in.verify(Options{})
	require.Equal(t, []Finding{{Drop: "report", Version: d.Version, Kind: "wrong_size", Path: "index.html", Want: 16, Got: 3}}, r.Findings)
}

func TestWrongHashNeedsDeep(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("report")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "aaaa"})
	in.put(deploy.ObjectKey(a, d.ID, "index.html"), []byte("bbbb"))

	require.Empty(t, in.verify(Options{}).Findings)
	r := in.verify(Options{Deep: true})
	require.Equal(t, []Finding{{Drop: "report", Version: d.Version, Kind: "wrong_hash", Path: "index.html"}}, r.Findings)
}

func TestMissingManifestIsOneFinding(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	d := in.version(a, store.DeployReady, map[string]string{"a.html": "a", "b.html": "b", "c.html": "c"})
	in.remove(deploy.ManifestKey(a, d.ID))

	r := in.verify(Options{Deep: true})
	require.Equal(t, []Finding{{Drop: "lunch", Version: d.Version, Kind: "missing_manifest"}}, r.Findings)
	require.Zero(t, r.LeftoverObjects, "a damaged version's files are still its own")
}

func TestAssets(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	gone := in.asset(a, "gone.png", "gone", false)
	in.remove(deploy.AssetKey(a, gone))
	pending := in.asset(a, "pending.png", "half", true)
	in.remove(deploy.AssetKey(a, pending))
	changed := in.asset(a, "changed.png", "aaaa", false)
	in.put(deploy.AssetKey(a, changed), []byte("bbbb"))

	r := in.verify(Options{})
	require.Equal(t, []Finding{{Drop: "lunch", Asset: gone, Kind: "missing_asset", Path: "gone.png", Want: 4}}, r.Findings)
	require.Equal(t, 2, r.Assets, "a pending asset is not checked")
	require.Equal(t, 1, r.DamagedAssets)

	r = in.verify(Options{Deep: true})
	require.ElementsMatch(t, []Finding{
		{Drop: "lunch", Asset: gone, Kind: "missing_asset", Path: "gone.png", Want: 4},
		{Drop: "lunch", Asset: changed, Kind: "wrong_hash", Path: "changed.png"},
	}, r.Findings)
}

func TestLeftovers(t *testing.T) {
	in := newInstance(t, nil)
	ctx := context.Background()
	a := in.drop("lunch")
	in.version(a, store.DeployLive, map[string]string{"index.html": "kept"})
	purged := in.version(a, store.DeploySuperseded, map[string]string{"index.html": "old!!"})
	purging(t, in.st, purged.ID)
	in.version(a, store.DeployPending, map[string]string{"index.html": "uploading"})
	in.put(deploy.AssetKey(a, ulid.Make().String()), []byte("no row"))
	in.put("drops/"+ulid.Make().String()+"/x/index.html", []byte("0123456789"))

	r := in.verify(Options{})
	require.Empty(t, r.Findings)
	require.False(t, r.Damaged(), "leftovers are never damage")
	manifest, err := in.bl.Head(ctx, deploy.ManifestKey(a, purged.ID))
	require.NoError(t, err)
	require.Equal(t, 4, r.LeftoverObjects)
	require.Equal(t, int64(5+len("no row")+10)+manifest.Size, r.LeftoverBytes)
	require.Len(t, r.LeftoverKeys, 4)
	require.False(t, r.LeftoverKeysCut)
	require.Equal(t, 1, r.Versions, "a purged version and a pending one are not kept")
}

func TestOneDrop(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	in.version(a, store.DeployReady, map[string]string{"index.html": "a"})
	b := in.drop("report")
	d := in.version(b, store.DeployReady, map[string]string{"index.html": "b"})
	in.remove(deploy.ObjectKey(b, d.ID, "index.html"))

	r := in.verify(Options{DropSlug: "lunch"})
	require.Empty(t, r.Findings)
	require.Equal(t, 1, r.Drops)
	require.Equal(t, 1, r.Versions)
	require.Len(t, in.verify(Options{DropSlug: "report"}).Findings, 1)

	_, err := Verify(context.Background(), in.st, in.bl, Options{DropSlug: "nope"})
	require.ErrorIs(t, err, store.ErrNotFound)
}

// purgingBlob is a bucket whose listing of one version's prefix stands for the reaper starting on
// that version at that moment: the deploy is marked purging and its objects are gone.
type purgingBlob struct {
	blob.Store
	t      *testing.T
	st     store.Store
	dropID string
	d      *store.Deploy
}

func (p *purgingBlob) List(ctx context.Context, prefix string, fn func(blob.Info) error) error {
	if prefix == deploy.DeployPrefix(p.dropID, p.d.ID) {
		purging(p.t, p.st, p.d.ID)
		return nil
	}
	return p.Store.List(ctx, prefix, fn)
}

func TestAVersionPurgedMeanwhileIsNotDamage(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	in.version(a, store.DeployLive, map[string]string{"index.html": "kept"})
	d := in.version(a, store.DeploySuperseded, map[string]string{"index.html": "old", "app.js": "x"})
	in.bl = &purgingBlob{Store: in.bl, t: t, st: in.st, dropID: a, d: d}

	r := in.verify(Options{})
	require.Empty(t, r.Findings)
	require.False(t, r.Damaged())
}

func TestOddFileNames(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	names := []string{"a b.png", "ünïcode.js", "line\nbreak.txt"}
	files := map[string]string{"index.html": "hi"}
	for _, n := range names {
		files[n] = "x"
	}
	d := in.version(a, store.DeployReady, files)
	for _, n := range names {
		in.remove(deploy.ObjectKey(a, d.ID, n))
	}

	r := in.verify(Options{})
	require.Len(t, r.Findings, 3)
	var b bytes.Buffer
	require.NoError(t, r.WriteText(&b))
	out := b.String()
	require.Contains(t, out, "\n          a b.png\n")
	require.Contains(t, out, "\n          ünïcode.js\n")
	require.Contains(t, out, "\n          line\\nbreak.txt\n")
	require.NotContains(t, out, "line\nbreak")
}

func TestTwoThousandFiles(t *testing.T) {
	in := newInstance(t, nil)
	files := make(map[string]string, 2000)
	for i := range 2000 {
		files[fmt.Sprintf("f/%04d.txt", i)] = fmt.Sprint(i)
	}
	in.version(in.drop("big"), store.DeployReady, files)
	r := in.verify(Options{Deep: true})
	require.Empty(t, r.Findings)
	require.Equal(t, 1, r.Versions)
}

func TestProgress(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	in.version(a, store.DeployReady, map[string]string{"index.html": "a"})
	in.version(a, store.DeployReady, map[string]string{"index.html": "b"})
	in.asset(a, "x.png", "x", false)
	var calls [][2]int
	in.verify(Options{Progress: func(done, total int) { calls = append(calls, [2]int{done, total}) }})
	require.Equal(t, [2]int{3, 3}, calls[len(calls)-1])
}

func TestOnS3(t *testing.T) {
	endpoint := os.Getenv("DROPSHELF_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("DROPSHELF_TEST_S3_ENDPOINT is not set")
	}
	bucket := os.Getenv("DROPSHELF_TEST_S3_BUCKET")
	require.NotEmpty(t, bucket, "DROPSHELF_TEST_S3_BUCKET is required with the endpoint")
	region := os.Getenv("DROPSHELF_TEST_S3_REGION")
	if region == "" {
		region = "us-east-1"
	}
	bl, err := s3.New(context.Background(), s3.Config{Bucket: bucket, Region: region, Endpoint: endpoint,
		Prefix: "test-" + strings.ToLower(ulid.Make().String()), ForcePathStyle: true, Checksums: "auto"})
	require.NoError(t, err)
	t.Cleanup(func() {
		var keys []string
		_ = bl.List(context.Background(), "", func(i blob.Info) error { keys = append(keys, i.Key); return nil })
		_ = bl.Delete(context.Background(), keys)
	})
	in := newInstance(t, bl)
	a := in.drop("lunch")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "hi", "app.js": "go()"})
	require.Empty(t, in.verify(Options{Deep: true}).Findings)

	in.remove(deploy.ObjectKey(a, d.ID, "app.js"))
	in.put("drops/"+ulid.Make().String()+"/x/y", []byte("left"))
	r := in.verify(Options{})
	require.Equal(t, []Finding{{Drop: "lunch", Version: d.Version, Kind: "missing_file", Path: "app.js", Want: 4}}, r.Findings)
	require.Equal(t, 1, r.LeftoverObjects)
}

// TestWriteText is the sample of the design: the counts as the totals, the findings of two drops,
// and the leftovers.
func TestWriteText(t *testing.T) {
	r := &Report{
		Drops: 312, Versions: 1284, Assets: 96, DamagedVersions: 2,
		Findings: []Finding{
			{Drop: "lunch-votes", Version: 7, Kind: "missing_file", Path: "assets/chart.js", Want: 10},
			{Drop: "lunch-votes", Version: 7, Kind: "missing_file", Path: "img/logo.png", Want: 10},
			{Drop: "q3-report", Version: 2, Kind: "wrong_size", Path: "index.html", Want: 18220, Got: 4102},
		},
		LeftoverObjects: 14, LeftoverBytes: 3250586, LeftoverKeys: []string{"drops/secret-key"},
	}
	var b bytes.Buffer
	require.NoError(t, r.WriteText(&b))
	require.Equal(t, `Checking 1,284 versions of 312 drops, and 96 assets

  FAIL  lunch-votes v7: 2 files missing
          assets/chart.js
          img/logo.png
  FAIL  q3-report v2: index.html is 4,102 bytes, recorded 18,220
  note  14 objects (3.1 MiB) belong to no version or asset

1,282 versions and 96 assets are complete. 2 versions are damaged.
`, b.String())
}

func TestWriteTextOtherFindings(t *testing.T) {
	r := &Report{
		Drops: 1, Versions: 1, Assets: 2, DamagedVersions: 1, DamagedAssets: 1,
		Findings: []Finding{
			{Drop: "lunch", Version: 3, Kind: "missing_manifest"},
			{Drop: "lunch", Asset: "01ABC", Kind: "missing_asset", Path: "photo.png"},
			{Drop: "lunch", Version: 3, Kind: "wrong_hash", Path: "app.js"},
		},
		LeftoverObjects: 1, LeftoverBytes: 10,
	}
	var b bytes.Buffer
	require.NoError(t, r.WriteText(&b))
	require.Equal(t, `Checking 1 version of 1 drop, and 2 assets

  FAIL  lunch v3: manifest missing
  FAIL  lunch v3: app.js does not match its recorded hash
  FAIL  lunch asset photo.png (01ABC): missing
  note  1 object (10 B) belongs to no version or asset

0 versions and 1 asset are complete. 1 version and 1 asset are damaged.
`, b.String())
}

func TestBrokenManifests(t *testing.T) {
	for name, body := range map[string]string{
		"empty":     "",
		"null":      "null",
		"no fields": "{}",
		"not json":  "<html>",
		"cut short": `{"deployId":`,
		"other one": `{"deployId":"01OTHER","fileCount":1,"files":{"index.html":{"size":1}}}`,
		"few files": "",
		"no files":  "",
	} {
		t.Run(name, func(t *testing.T) {
			in := newInstance(t, nil)
			a := in.drop("lunch")
			d := in.version(a, store.DeployReady, map[string]string{"index.html": "a", "app.js": "b"})
			switch name {
			case "few files":
				body = fmt.Sprintf(`{"deployId":%q,"fileCount":1,"files":{"index.html":{"size":1}}}`, d.ID)
			case "no files":
				body = fmt.Sprintf(`{"deployId":%q,"fileCount":2}`, d.ID)
			}
			in.put(deploy.ManifestKey(a, d.ID), []byte(body))
			next := in.version(a, store.DeployReady, map[string]string{"index.html": "c"})
			in.remove(deploy.ObjectKey(a, next.ID, "index.html"))

			r := in.verify(Options{})
			require.Equal(t, []Finding{
				{Drop: "lunch", Version: d.Version, Kind: UnreadableManifest},
				{Drop: "lunch", Version: next.Version, Kind: MissingFile, Path: "index.html", Want: 1},
			}, r.Findings, "the run goes on past a broken manifest")
		})
	}
}

// deletingBlob is a bucket whose listing of a version stands for the drop being deleted and
// cleaned up at that moment: the drop row is deleted and the version's objects are gone.
type deletingBlob struct {
	blob.Store
	t      *testing.T
	st     store.Store
	dropID string
}

func (b *deletingBlob) List(ctx context.Context, prefix string, fn func(blob.Info) error) error {
	if strings.HasPrefix(prefix, deploy.DropPrefix(b.dropID)) {
		d, err := b.st.Drops().Get(ctx, b.dropID)
		require.NoError(b.t, err)
		if d.DeletedAt == nil {
			require.NoError(b.t, b.st.Drops().SoftDelete(ctx, b.dropID, store.ReasonDeleted, time.Now()))
		}
		return nil
	}
	return b.Store.List(ctx, prefix, fn)
}

func (b *deletingBlob) Head(ctx context.Context, key string) (*blob.Info, error) {
	if strings.HasPrefix(key, deploy.DropPrefix(b.dropID)) {
		_ = b.st.Drops().SoftDelete(ctx, b.dropID, store.ReasonDeleted, time.Now())
		return nil, blob.ErrNotFound
	}
	return b.Store.Head(ctx, key)
}

func TestADropDeletedMeanwhileIsNotDamage(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	in.version(a, store.DeployReady, map[string]string{"index.html": "a"})
	in.asset(a, "photo.png", "png", false)
	in.bl = &deletingBlob{Store: in.bl, t: t, st: in.st, dropID: a}

	r := in.verify(Options{})
	require.Empty(t, r.Findings)
}

// vanishingBlob is a bucket from which every object is gone by the time it is read, after it was listed.
type vanishingBlob struct{ blob.Store }

func (vanishingBlob) Get(context.Context, string, blob.GetOptions) (*blob.Object, error) {
	return nil, blob.ErrNotFound
}

func TestAnObjectGoneBeforeItIsReadIsMissing(t *testing.T) {
	in := newInstance(t, nil)
	a := in.drop("lunch")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "a"})
	in.verify(Options{}) // the manifest is read before the files: keep it readable
	b := in.bl
	in.bl = &manifestOnly{Store: vanishingBlob{b}, real: b}
	r := in.verify(Options{Deep: true})
	require.Equal(t, []Finding{{Drop: "lunch", Version: d.Version, Kind: MissingFile, Path: "index.html", Want: 1}}, r.Findings)
}

// manifestOnly reads manifests from the real bucket and everything else from the wrapped one.
type manifestOnly struct {
	blob.Store
	real blob.Store
}

func (m *manifestOnly) Get(ctx context.Context, key string, o blob.GetOptions) (*blob.Object, error) {
	if strings.HasSuffix(key, "/"+deploy.ReservedPrefix+"manifest.json") {
		return m.real.Get(ctx, key, o)
	}
	return m.Store.Get(ctx, key, o)
}

func TestLeftoverKeysAreCut(t *testing.T) {
	in := newInstance(t, nil)
	orphan := "drops/" + ulid.Make().String() + "/" + ulid.Make().String() + "/"
	for i := range maxLeftoverKeys + 1 {
		in.put(fmt.Sprintf("%s%04d", orphan, i), []byte("x"))
	}
	r := in.verify(Options{})
	require.Equal(t, maxLeftoverKeys+1, r.LeftoverObjects)
	require.Equal(t, int64(maxLeftoverKeys+1), r.LeftoverBytes)
	require.Len(t, r.LeftoverKeys, maxLeftoverKeys)
	require.True(t, r.LeftoverKeysCut)
}

func TestAnAssetFindingNamesVersionZero(t *testing.T) {
	b, err := json.Marshal(Finding{Drop: "lunch", Asset: "01A", Kind: MissingAsset})
	require.NoError(t, err)
	require.Contains(t, string(b), `"version":0`)
}

// skippingStore is a database whose first listing of drops misses one, as a page boundary does
// when that drop is edited, and so moved, while the listing runs.
type skippingStore struct {
	store.Store
	skip  string
	calls *int
}

func (s skippingStore) Drops() store.DropRepo {
	return skippingDrops{DropRepo: s.Store.Drops(), skip: s.skip, calls: s.calls}
}

type skippingDrops struct {
	store.DropRepo
	skip  string
	calls *int
}

func (d skippingDrops) ListAll(ctx context.Context, o store.ListOptions) (store.Page[store.Drop], error) {
	page, err := d.DropRepo.ListAll(ctx, o)
	if o.Cursor == "" {
		*d.calls++
	}
	if err != nil || *d.calls > 1 {
		return page, err
	}
	kept := page.Items[:0]
	for _, dr := range page.Items {
		if dr.ID != d.skip {
			kept = append(kept, dr)
		}
	}
	page.Items = kept
	return page, nil
}

func TestADropTheListingMissesIsStillChecked(t *testing.T) {
	in := newInstance(t, nil)
	in.version(in.drop("first"), store.DeployReady, map[string]string{"index.html": "a"})
	moved := in.drop("moved")
	d := in.version(moved, store.DeployReady, map[string]string{"index.html": "b"})
	in.remove(deploy.ObjectKey(moved, d.ID, "index.html"))
	calls := 0
	r, err := Verify(context.Background(), skippingStore{Store: in.st, skip: moved, calls: &calls}, in.bl, Options{})
	require.NoError(t, err)
	require.Equal(t, 2, r.Drops)
	require.Equal(t, []Finding{{Drop: "moved", Version: d.Version, Kind: "missing_file", Path: "index.html", Want: 1}}, r.Findings)
}

// growingStore is a database where a new drop appears during every listing of drops, as on an
// instance where drops are made faster than one listing pass takes.
type growingStore struct {
	store.Store
	calls *int
}

func (s growingStore) Drops() store.DropRepo {
	return growingDrops{DropRepo: s.Store.Drops(), calls: s.calls}
}

type growingDrops struct {
	store.DropRepo
	calls *int
}

func (d growingDrops) ListAll(ctx context.Context, o store.ListOptions) (store.Page[store.Drop], error) {
	page, err := d.DropRepo.ListAll(ctx, o)
	if err != nil || o.Cursor != "" {
		return page, err
	}
	*d.calls++
	if *d.calls > 20 {
		return page, errors.New("the listing never stops")
	}
	page.Items = append(page.Items, store.Drop{ID: fmt.Sprintf("born-%d", *d.calls), Slug: fmt.Sprintf("born-%d", *d.calls)})
	return page, nil
}

func TestTheDropListingStopsWhileDropsKeepComing(t *testing.T) {
	in := newInstance(t, nil)
	in.version(in.drop("first"), store.DeployReady, map[string]string{"index.html": "a"})
	calls := 0
	r, err := Verify(context.Background(), growingStore{Store: in.st, calls: &calls}, in.bl, Options{})
	require.NoError(t, err)
	require.Equal(t, maxDropPasses, calls, "the listing is repeated a few times at most")
	require.Equal(t, 1+maxDropPasses, r.Drops)
}

func TestAnOversizedManifestIsUnreadable(t *testing.T) {
	defer func(n int64) { maxManifestBytes = n }(maxManifestBytes)
	maxManifestBytes = 64
	in := newInstance(t, nil)
	a := in.drop("big")
	d := in.version(a, store.DeployReady, map[string]string{"index.html": "x", "a-rather-long-file-name.html": "y"})
	r := in.verify(Options{})
	require.Equal(t, []Finding{{Drop: "big", Version: d.Version, Kind: "unreadable_manifest"}}, r.Findings)
}
