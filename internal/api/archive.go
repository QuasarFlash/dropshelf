package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The revision identifies what the confirmation showed. It never grants access.
// Changes to the time limit only affect new archives.
func archiveRevision(d *store.Drop, age time.Duration) string {
	if d.ArchivedAt != nil {
		age = 0
	}
	data, _ := json.Marshal([]any{d.ID, d.Slug, d.OwnerID, d.ArchiveGeneration, d.CurrentDeployID, d.RetentionDays, d.Visibility, age})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (h *handlers) confirmedDrop(w http.ResponseWriter, r *http.Request, revision string) (*store.Drop, bool) {
	p := principal(r)
	if (p.Kind != auth.KindSession && p.Kind != auth.KindNone) || p.DropID != "" {
		WriteProblem(w, r, http.StatusForbidden, "Session required", "Manage archived drops from the dashboard.")
		return nil, false
	}
	d, err := h.Store.Drops().Reserved(r.Context(), r.PathValue("slug"))
	if err != nil {
		writeErr(w, r, err)
		return nil, false
	}
	if !access.CanAdminister(p, d) {
		if d.ArchivedAt != nil {
			writeErr(w, r, store.ErrNotFound)
		} else if h.viewable(w, r, d) {
			writeErr(w, r, errNotAdministrator)
		}
		return nil, false
	}
	if archiveRevision(d, h.Deploys.ArchiveMaxAge) != revision {
		writeErr(w, r, deploy.ErrArchiveConflict)
		return nil, false
	}
	return d, true
}

func (h *handlers) archiveDrop(w http.ResponseWriter, r *http.Request) { h.changeArchive(w, r, true) }
func (h *handlers) restoreDrop(w http.ResponseWriter, r *http.Request) { h.changeArchive(w, r, false) }

func (h *handlers) changeArchive(w http.ResponseWriter, r *http.Request, archive bool) {
	var body struct {
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Revision == "" {
		WriteProblem(w, r, http.StatusBadRequest, "Missing revision", "Pass the archiveRevision shown for this drop as revision.")
		return
	}
	d, ok := h.confirmedDrop(w, r, body.Revision)
	if !ok {
		return
	}
	changed, err := h.Deploys.ChangeArchive(r.Context(), principal(r), d, archive)
	if err != nil {
		var capacity *deploy.CapacityError
		switch {
		case errors.As(err, &capacity):
			space := "live storage"
			if errors.Is(err, deploy.ErrArchiveQuota) {
				space = "archive storage"
			}
			WriteProblem(w, r, http.StatusForbidden, "Storage limit reached", fmt.Sprintf("Free %d more bytes of %s to continue.", capacity.Missing, space))
		case errors.Is(err, deploy.ErrDropLimit):
			WriteProblem(w, r, http.StatusForbidden, "Drop limit reached", "Free one active drop slot by archiving or deleting another drop.")
		case errors.Is(err, deploy.ErrPending):
			WriteProblem(w, r, http.StatusConflict, "Drop busy", "Wait for the current upload or cleanup to finish and try again.")
		default:
			writeErr(w, r, err)
		}
		return
	}
	event := "drop.restore"
	if archive {
		event = "drop.archive"
	}
	h.dropEvent(r, event, changed, changed.Slug, nil)
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), changed))
}
