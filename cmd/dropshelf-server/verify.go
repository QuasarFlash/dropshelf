package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/dropshelf/dropshelf/internal/storagecheck"
)

// verifyStorage holds the bucket to what the database records. It reads and never writes. A report
// with anything missing or damaged exits 1, and the report itself is what says why.
func (t *tool) verifyStorage(ctx context.Context, deep bool, slug string) error {
	o := storagecheck.Options{Deep: deep, DropSlug: slug}
	progress := isTerminal(t.stderr)
	if progress {
		o.Progress = func(done, total int) { _, _ = fmt.Fprintf(t.stderr, "\rchecked %d of %d", done, total) }
	}
	r, err := storagecheck.Verify(ctx, t.st, t.objects, o)
	if progress {
		_, _ = fmt.Fprint(t.stderr, "\r\x1b[K")
	}
	if err != nil {
		if slug != "" {
			return notFound(err, "drop", slug)
		}
		return err
	}
	if t.json {
		err = json.NewEncoder(t.stdout).Encode(r)
	} else {
		err = r.WriteText(t.stdout)
	}
	if err != nil {
		return err
	}
	if r.Damaged() {
		return errReported
	}
	return nil
}
