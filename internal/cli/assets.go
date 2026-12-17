package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf assets (design 2026-11-11 section 7.8): what a drop's visitors uploaded.

func init() {
	commands["assets"] = command{(*app).assets, "a drop's uploaded assets: assets [get <id> [-o PATH] | pull -o DIR | rm <id>... --yes | upload <file>...]"}
}

func (a *app) assets(args []string) error {
	switch sub, rest := a.subcommand(args); sub {
	case "":
	case "get":
		return a.assetsGet(rest)
	case "pull":
		return a.assetsPull(rest)
	case "rm":
		return a.assetsRm(rest)
	case "upload":
		return a.assetsUpload(rest)
	default:
		return usage("unknown assets command %q: assets, assets get <id>, assets pull, assets rm <id>... --yes, assets upload <file>...", sub)
	}
	fs := a.flags("assets")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	list, usage, err := c.Assets(a.ctx, slug)
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, x := range list {
		rows = append(rows, []string{x.ID, x.Name, x.Type, fmt.Sprint(x.Size), x.CreatedBy, ago(a.env.Now(), x.CreatedAt)})
	}
	if list == nil {
		list = []client.DropAsset{}
	}
	text := table([]string{"ID", "NAME", "TYPE", "SIZE", "BY", "AGE"}, rows)
	if len(list) == 0 {
		// A header over nothing reads as a listing that failed.
		text = "No assets on " + slug + ".\n"
	}
	if usage != nil {
		text += fmt.Sprintf("Using %d of %d bytes; one asset may be at most %d bytes.\n", usage.UsedBytes, usage.MaxBytes, usage.MaxFileBytes)
	}
	return a.out(map[string]any{"items": list, "usage": usage}, text)
}

// assetSource is the client, the drop's address and its assets.
func (a *app) assetSource() (*client.Client, string, []client.DropAsset, error) {
	c, slug, err := a.dbClient()
	if err != nil {
		return nil, "", nil, err
	}
	d, err := c.Drop(a.ctx, slug)
	if err != nil {
		return nil, "", nil, err
	}
	list, _, err := c.Assets(a.ctx, slug)
	return c, d.URL, list, err
}

// saveAsset writes one asset's bytes, from the drop's own host, to path: into a temporary file beside
// it first, so a failed download leaves nothing behind. With replace false, an existing path is kept
// and the save fails.
func (a *app) saveAsset(c *client.Client, dropURL string, x client.DropAsset, path string, replace bool) error {
	if !replace {
		if _, err := os.Lstat(path); err == nil {
			return failure("%s already exists; name another path with -o", path)
		}
	}
	rc, err := c.AssetBytes(a.ctx, dropURL, x.URL)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	f, err := os.CreateTemp(filepath.Dir(path), ".dropshelf-download-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := io.Copy(f, rc); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if replace {
		return os.Rename(tmp, path)
	}
	// A link fails when the path appeared meanwhile, where a rename would replace it.
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return failure("%s already exists; name another path with -o", path)
		}
		return err
	}
	return nil
}

func (a *app) abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(a.env.Dir, p)
}

func (a *app) assetsGet(args []string) error {
	fs := a.flags("assets get")
	out := fs.String("o", "", "where to write it; <id>-<name> in this folder when omitted, - for stdout")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("assets get takes an asset id")
	}
	c, dropURL, list, err := a.assetSource()
	if err != nil {
		return err
	}
	for _, x := range list {
		if x.ID != pos[0] {
			continue
		}
		if *out == "-" {
			rc, err := c.AssetBytes(a.ctx, dropURL, x.URL)
			if err != nil {
				return err
			}
			defer func() { _ = rc.Close() }()
			_, err = io.Copy(a.env.Stdout, rc)
			return err
		}
		path := *out
		if path == "" {
			path = x.ID + "-" + filepath.Base(x.Name)
		}
		if err := a.saveAsset(c, dropURL, x, a.abs(path), false); err != nil {
			return err
		}
		return a.out(map[string]any{"id": x.ID, "path": a.abs(path)}, "Wrote "+path+".")
	}
	return failure("no asset %s on this drop", pos[0])
}

func (a *app) assetsPull(args []string) error {
	fs := a.flags("assets pull")
	out := fs.String("o", "", "the folder to write into, outside the site's folder so a push does not publish it")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return usage("assets pull needs -o DIR, a folder outside the site's folder, so the next push does not publish the assets")
	}
	c, dropURL, list, err := a.assetSource()
	if err != nil {
		return err
	}
	dir := a.abs(*out)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, x := range list {
		// The id first, so two assets with one name do not overwrite each other.
		name := x.ID + "-" + filepath.Base(x.Name)
		if err := a.saveAsset(c, dropURL, x, filepath.Join(dir, name), true); err != nil {
			return fmt.Errorf("%s: %w", x.ID, err)
		}
	}
	return a.out(map[string]any{"dir": dir, "count": len(list)}, fmt.Sprintf("Wrote %d assets to %s.", len(list), dir))
}

func (a *app) assetsRm(args []string) error {
	fs := a.flags("assets rm")
	yes := fs.Bool("yes", false, "really delete them")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usage("assets rm takes asset ids")
	}
	if !*yes {
		return usage("assets rm deletes %d uploaded assets for good; run it again with --yes", len(pos))
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	var deleted []string
	for _, id := range pos {
		if err := c.DeleteAsset(a.ctx, slug, id); err != nil {
			if len(deleted) > 0 {
				a.note("Deleted %s before this stop.", strings.Join(deleted, ", "))
			}
			return fmt.Errorf("%s: %w", id, err)
		}
		deleted = append(deleted, id)
	}
	return a.out(map[string]any{"deleted": pos}, fmt.Sprintf("Deleted %d assets.", len(pos)))
}

func (a *app) assetsUpload(args []string) error {
	fs := a.flags("assets upload")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usage("assets upload takes one or more files")
	}
	for _, p := range pos {
		if err := aFile(a.abs(p)); err != nil {
			return err
		}
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	d, err := c.Drop(a.ctx, slug)
	if err != nil {
		return err
	}
	host, err := a.dropHost(c, d, "")
	if err != nil {
		return err
	}
	items := []client.DropAsset{}
	for _, p := range pos {
		x, err := a.uploadAssetFile(c, host, a.abs(p), filepath.Base(p), "")
		if err != nil {
			return detailed(fmt.Errorf("%s: %w", oneLine(p), err), map[string]any{"items": items})
		}
		items = append(items, *x)
		if !a.json {
			if err := a.out(nil, x.ID+"  "+x.Name); err != nil {
				return err
			}
		}
	}
	if a.json {
		return a.out(map[string]any{"items": items}, "")
	}
	return nil
}

func aFile(path string) error {
	i, err := os.Stat(path)
	switch {
	case err != nil:
		return failure("%s", oneLine(err.Error()))
	case i.IsDir():
		return failure("%s is a folder: assets upload takes files", oneLine(path))
	case !i.Mode().IsRegular():
		return failure("%s is not a regular file", oneLine(path))
	}
	return nil
}

const (
	uploadTries   = 5 // after the first
	uploadMaxWait = time.Minute
)

// uploadAssetFile uploads the file at path as name, through the drop's address host, and waits when
// the instance says to. contentType is the file's own when it is known; otherwise the name says, and
// then the first bytes.
func (a *app) uploadAssetFile(c *client.Client, host, path, name, contentType string) (*client.DropAsset, error) {
	for try := 0; ; try++ {
		x, wait, err := sendAsset(a.ctx, c, host, path, name, contentType)
		if err == nil || wait == 0 || try == uploadTries {
			return x, err
		}
		wait = min(wait, uploadMaxWait)
		a.note("waiting %s: the instance limits uploads", wait)
		select {
		case <-a.ctx.Done():
			return nil, a.ctx.Err()
		case <-a.env.After(wait):
		}
	}
}

func sendAsset(ctx context.Context, c *client.Client, host, path, name, contentType string) (*client.DropAsset, time.Duration, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	i, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if contentType == "" {
		contentType = mime.TypeByExtension(filepath.Ext(name))
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	// The instance keeps an image whose bytes are another kind as a download, which no page shows.
	image := func(t string) bool { return strings.HasPrefix(t, "image/") }
	if found := http.DetectContentType(head[:n]); contentType == "" || image(contentType) && image(found) {
		contentType = found
	}
	x, wait, err := c.UploadAsset(ctx, host, name, contentType, f, i.Size())
	if err != nil && wait == 0 {
		if now, serr := os.Stat(path); serr == nil && now.Size() != i.Size() {
			return nil, 0, failure("it changed while it was sent: run it again")
		}
	}
	return x, wait, err
}
