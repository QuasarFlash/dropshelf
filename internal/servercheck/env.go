package servercheck

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/server"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Env is what the server's checks look at: the configuration and whatever of the instance could be
// opened with it. A check may outlive its time (doctor.Check.Run says why), so what Env holds is
// safe to use from more than one goroutine.
type Env struct {
	ConfigPath string
	Cfg        *config.Config // nil when it did not load
	ConfigErr  error
	Store      store.Store // nil when it did not open
	StoreErr   error
	Blob       blob.Store // nil when it did not open
	BlobErr    error
	LookupEnv  func(string) (string, bool)
	Environ    func() []string
	Now        func() time.Time
	HTTP       *http.Client // for the identity provider's discovery document
	// Probe lets the storage check write, read and delete one object. A start that failed leaves it
	// off, so that a server restarting in a loop does not write to the bucket each time.
	Probe bool

	dbInfo atomic.Pointer[store.ServerInfo] // what database.reachable read, for the group's label
	opened time.Time                        // when opening began: the run's 30s count from here

	// NoProbe is the probe check's line when Probe is false; empty is the failed start's.
	NoProbe string
}

// Open loads the configuration at path and opens what it can with it. It never fails: what did not
// load or open is recorded on the Env, for the checks to report. It never migrates.
func Open(ctx context.Context, path string, lookup func(string) (string, bool)) *Env {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	opened := time.Now()
	cfg, err := config.Load(path, lookup)
	if err != nil {
		e := newEnv(path, lookup)
		e.ConfigErr = err
		e.opened = opened
		return e
	}
	e := FromConfig(ctx, cfg, path, lookup)
	e.opened = opened
	return e
}

// FromConfig is Open for a configuration that is already loaded.
func FromConfig(ctx context.Context, cfg *config.Config, path string, lookup func(string) (string, bool)) *Env {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	e := newEnv(path, lookup)
	e.Cfg = cfg
	e.Store, e.StoreErr = server.OpenStore(cfg)
	if e.StoreErr != nil {
		e.Store = nil
	}
	// The fs driver makes its root when it opens, as a starting server should. The doctor must not:
	// a volume that is not mounted would look like an empty, healthy bucket.
	if cfg.Storage.Driver == "fs" {
		if _, err := os.Stat(cfg.Storage.FS.Root); errors.Is(err, fs.ErrNotExist) {
			e.BlobErr = &fsRootMissing{root: cfg.Storage.FS.Root}
			return e
		}
	}
	bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	e.Blob, e.BlobErr = server.OpenBlob(bctx, cfg)
	if e.BlobErr != nil {
		e.Blob = nil
	}
	return e
}

// fsRootMissing is the fs driver's root not being there.
type fsRootMissing struct{ root string }

func (f *fsRootMissing) Error() string { return "storage.fs.root " + f.root + " does not exist" }

func newEnv(path string, lookup func(string) (string, bool)) *Env {
	return &Env{ConfigPath: path, LookupEnv: lookup, Environ: os.Environ, Now: time.Now, HTTP: http.DefaultClient, opened: time.Now()}
}

// Close closes what Open opened.
func (e *Env) Close() error {
	if e.Store != nil {
		return e.Store.Close()
	}
	return nil
}

func (e *Env) lookup(name string) (string, bool) {
	if e.LookupEnv == nil {
		return "", false
	}
	return e.LookupEnv(name)
}

func (e *Env) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

func (e *Env) httpClient() *http.Client {
	if e.HTTP == nil {
		return http.DefaultClient
	}
	return e.HTTP
}
