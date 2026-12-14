package servercheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/doctor"
)

// probePrefix is where the probe object goes: outside drops/, so that nothing which walks drops
// ever counts it.
const probePrefix = "dropshelf-doctor/"

// probeDeleteTimeout is the most of a probe's time kept back for its delete.
const probeDeleteTimeout = 5 * time.Second

func registerStorage() {
	Register(doctor.Check[*Env]{ID: bucket, Group: "Storage", Gives: "the bucket", Needs: needsConfig, Run: checkBucket})
	Register(doctor.Check[*Env]{ID: "storage.probe", Group: "Storage", Needs: needsBucket, Run: checkProbe})
	Register(doctor.Check[*Env]{ID: "storage.spool", Group: "Storage", Needs: needsConfig, Run: checkSpool})
	Register(doctor.Check[*Env]{ID: "storage.cache", Group: "Storage", Needs: needsConfig, Run: checkCache})
}

func checkBucket(ctx context.Context, e *Env) doctor.Result {
	var missing *fsRootMissing
	if errors.As(e.BlobErr, &missing) {
		return fail("storage.fs.root does not exist", "create it, or mount its volume there", e.BlobErr)
	}
	const fix = "check the storage settings and that this host reaches the bucket; --full shows the error"
	if e.Blob == nil {
		return fail("the bucket does not answer", fix, e.BlobErr)
	}
	if err := e.Blob.Health(ctx); err != nil {
		return fail("the bucket does not answer", fix, err)
	}
	return ok("bucket answers")
}

func checkProbe(ctx context.Context, e *Env) doctor.Result {
	if !e.Probe {
		if e.NoProbe != "" {
			return skip(e.NoProbe)
		}
		return skip("skipped on a failed start: run dropshelf-server doctor")
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	key := probePrefix + "probe-" + hex.EncodeToString(id[:])
	body := []byte("dropshelf doctor probe " + key)

	// The write and the read get the check's time less a reserve, which the delete gets: a check
	// whose time runs out is no longer waited for, so the delete has to finish inside it.
	opsCtx, delCtx, cancel := splitTime(ctx)
	defer cancel()
	r := ok("wrote, read and deleted a probe object")
	if err := e.Blob.Put(opsCtx, key, bytes.NewReader(body), int64(len(body)), blob.PutOptions{ContentType: "text/plain"}); err != nil {
		// A write that timed out may still have landed, so the delete is tried all the same.
		r := fail("could not write a probe object", "check the bucket's write permission for these credentials; --full shows the error", err)
		if derr := e.Blob.Delete(delCtx, []string{key}); derr != nil {
			r.Detail += "\nthe write may have landed, and its object may have been left behind: " + key + ": " + derr.Error()
		}
		return r
	}
	readFix := ""
	if got, err := readAll(opsCtx, e.Blob, key); err != nil {
		readFix = "check the bucket's read permission for these credentials"
		r = fail("could not read back a probe object", readFix+"; --full shows the error", err)
	} else if !bytes.Equal(got, body) {
		r = fail("read back something else than the probe object it wrote", "", nil)
	}
	if err := e.Blob.Delete(delCtx, []string{key}); err != nil {
		left := "delete it by hand: its key starts with " + probePrefix
		if r.Status != doctor.Fail {
			return doctor.Result{Status: doctor.Fail, Summary: "could not delete: one object was left behind",
				Fix: left, Detail: key + ": " + err.Error()}
		}
		// The read failed too. Its finding stays first, and the object left behind is added to it.
		r.Fix = "delete the probe object left behind by hand: its key starts with " + probePrefix + "; --full shows the error"
		if readFix != "" {
			r.Fix = readFix + ", and " + r.Fix
		}
		r.Detail += "\nthe probe object could not be deleted and was left behind: " + key + ": " + err.Error()
		r.Detail = strings.TrimPrefix(r.Detail, "\n")
	}
	return r
}

// splitTime divides ctx's remaining time: the first context ends a third early (at most
// probeDeleteTimeout early), and the second, which outlives the first's cancellation, has the rest.
func splitTime(ctx context.Context) (ops, del context.Context, cancel func()) {
	deadline, has := ctx.Deadline()
	if !has {
		deadline = time.Now().Add(3 * probeDeleteTimeout)
	}
	reserve := min(time.Until(deadline)/3, probeDeleteTimeout)
	ops, cancelOps := context.WithDeadline(ctx, deadline.Add(-reserve))
	del, cancelDel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	return ops, del, func() { cancelOps(); cancelDel() }
}

func readAll(ctx context.Context, b blob.Store, key string) ([]byte, error) {
	o, err := b.Get(ctx, key, blob.GetOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = o.Body.Close() }()
	return io.ReadAll(io.LimitReader(o.Body, 1<<16))
}

func checkSpool(_ context.Context, e *Env) doctor.Result {
	dir := e.Cfg.Server.SpoolDir
	if r, done := checkDir(dir, "spool"); done {
		return r
	}
	free, known := freeBytes(dir)
	if !known {
		return ok("spool directory writable")
	}
	if limit := 2 * int64(e.Cfg.Deploy.MaxZipBytes); free < limit {
		return doctor.Result{Status: doctor.Warn,
			Summary: fmt.Sprintf("spool directory has %s free, under twice the largest upload", size(free)),
			Fix:     "give server.spoolDir more room, or lower deploy.maxZipBytes"}
	}
	return ok(fmt.Sprintf("spool directory writable, %s free", size(free)))
}

func checkCache(_ context.Context, e *Env) doctor.Result {
	if r, done := checkDir(e.Cfg.Cache.Dir, "cache"); done {
		return r
	}
	return ok("cache directory writable")
}

// checkDir answers a result when dir is missing or cannot be written to, and done false when it
// can: it creates a file there and removes it again.
func checkDir(dir, name string) (doctor.Result, bool) {
	st, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if werr := writable(nearestDir(dir)); werr != nil {
			return fail(name+" directory does not exist, and cannot be made", "create it, or make its parent writable", werr), true
		}
		return note(name + " directory does not exist yet: the server makes it at start"), true
	}
	if err == nil && !st.IsDir() {
		return fail(name+" directory is not a directory", "", nil), true
	}
	if err == nil {
		err = writable(dir)
	}
	if err != nil {
		return fail(name+" directory is not writable", "give the server's user write access to it", err), true
	}
	return doctor.Result{}, false
}

// nearestDir is dir's closest ancestor that exists, which is where making dir would start.
func nearestDir(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
		if parent := filepath.Dir(d); parent == d {
			return d
		}
	}
}

func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		return err
	}
	name := f.Name()
	err = f.Close()
	if rmErr := os.Remove(name); rmErr != nil && err == nil {
		err = rmErr
	}
	return err
}

// size is bytes as people read them: "18 GiB", "2.5 GiB", "640 MiB".
func size(n int64) string {
	const mib, gib = 1 << 20, 1 << 30
	unit, div := "MiB", float64(mib)
	if n >= gib {
		unit, div = "GiB", float64(gib)
	}
	v := float64(n) / div
	if v >= 10 {
		return fmt.Sprintf("%.0f %s", v, unit)
	}
	return fmt.Sprintf("%.1f %s", v, unit)
}
