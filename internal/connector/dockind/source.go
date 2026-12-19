// Package dockind is the kind of the one built-in source, documents: a query on it reads a
// collection of its own drop's documents, the ones the drop's page writes with dropshelf.js. The
// source has no server behind it and nothing to configure, so the instance creates it.
package dockind

import (
	"context"
	"errors"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Kind is the kind's name, and the driver name of its one source.
const Kind = connector.DocsKind

// The built-in source's limits. An answer is never kept: the documents change as people use the
// page.
const (
	sourceTimeout       = 10 * time.Second
	sourceMaxRows       = 1000
	sourceMaxBytes      = 1 << 20
	sourceMaxConcurrent = 8
)

// ErrNameTaken is Ensure finding the reserved name on a source of another kind.
var ErrNameTaken = errors.New("dockind: a source named documents exists and is not the built-in one")

// Ensure creates the built-in source when none of that name exists. It returns ErrNameTaken, and
// changes nothing, when a source of another kind has the name.
func Ensure(ctx context.Context, st store.Store, now time.Time) error {
	have := func() (bool, error) {
		src, err := st.Connectors().GetSourceByName(ctx, connector.DocsSource)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return false, nil
		case err != nil:
			return false, err
		case !connector.BuiltIn(src):
			return false, ErrNameTaken
		}
		return true, nil
	}
	if ok, err := have(); ok || err != nil {
		return err
	}
	err := st.Connectors().CreateSource(ctx, &store.ConnectorSource{ID: ulid.Make().String(), Name: connector.DocsSource, Kind: Kind, Driver: Kind,
		Config: []byte(`{}`), Timeout: sourceTimeout, MaxRows: sourceMaxRows, MaxBytes: sourceMaxBytes, MaxConcurrent: sourceMaxConcurrent,
		CreatedAt: now, UpdatedAt: now})
	if errors.Is(err, store.ErrConflict) {
		// Another server made it in the same moment, or an admin took the name.
		if ok, herr := have(); ok || herr != nil {
			return herr
		}
	}
	return err
}
