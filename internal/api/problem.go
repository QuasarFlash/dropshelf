// Package api is the REST API under /api/v1 (spec section 10).
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Two other places write a problem+json body by hand: obs.Recover's 500 and the router's unknown-host
// 404. Both sit below this package in the import graph, internal/api imports internal/obs and the
// router mounts this handler, so neither can call WriteProblem without a cycle. The duplication is
// deliberate: three small copies of a five-field struct are cheaper than a package that exists only
// to hold it.

// Problem is an RFC 9457 body.
type Problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
	// Drops is the addresses a refusal names, as a list beside the sentence that names them, so a
	// client can link each one without reading the words.
	Drops []string `json:"drops,omitempty"`
}

// WriteProblem writes a problem+json response. Callers pass a detail that is safe to show a client:
// no host path, no SQL, no driver name.
func WriteProblem(w http.ResponseWriter, r *http.Request, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The status is already on the wire, so a write that fails here cannot be answered, only
	// reported, and this signature has nowhere to report it: every caller is a handler that has
	// finished. The encoding itself cannot fail, because Problem is four strings and an int.
	_ = json.NewEncoder(w).Encode(Problem{Type: "about:blank", Title: title, Status: status, Detail: detail, Instance: r.URL.Path})
}

// WriteDropsProblem is WriteProblem for a refusal that names drops, with their addresses as a list.
func WriteDropsProblem(w http.ResponseWriter, r *http.Request, status int, title, detail string, drops []string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{Type: "about:blank", Title: title, Status: status, Detail: detail, Instance: r.URL.Path, Drops: drops})
}

// WriteProblemWith is WriteProblem with members of its own beside the standard ones (RFC 9457
// section 3.2), for a refusal a client acts on rather than only shows.
func WriteProblemWith(w http.ResponseWriter, r *http.Request, status int, title, detail string, extra map[string]any) {
	body := map[string]any{"type": "about:blank", "title": title, "status": status, "instance": r.URL.Path}
	if detail != "" {
		body["detail"] = detail
	}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// MapError converts domain errors to HTTP status, title and detail. Every detail here is either a
// constant, the text of a validation sentinel or the numbers a quota refusal carries, so nothing
// internal reaches the client. Anything
// unrecognised is a server fault and says only that.
func MapError(err error) (int, string, string) {
	var ve *deploy.ValidationError
	var qe *deploy.QuotaError
	switch {
	// A rejected archive is the client's mistake, so it is matched first and its own message, which
	// names the offending entry, is what the client gets.
	case errors.As(err, &ve):
		return http.StatusUnprocessableEntity, "Zip rejected", ve.Msg
	case errors.Is(err, deploy.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "Zip too large", err.Error()
	case errors.Is(err, deploy.ErrBusy):
		return http.StatusServiceUnavailable, "Too many deploys in flight", "Retry shortly."
	// A replica that is draining is also a 503 with a Retry-After, and for the same reason: the
	// client's move is to retry, which behind more than one replica lands on one that is staying.
	case errors.Is(err, deploy.ErrDraining):
		return http.StatusServiceUnavailable, "Server is shutting down", "This replica is draining. Retry."
	case errors.Is(err, deploy.ErrSlugTaken):
		return http.StatusConflict, "Slug taken", "Another live drop uses this name."
	case errors.Is(err, deploy.ErrArchiveConflict):
		return http.StatusConflict, "Drop changed", "The drop or its archive limit changed. Refresh and try again."
	case errors.Is(err, deploy.ErrPending):
		return http.StatusConflict, "Deploy in progress", "Wait for the current deploy to finish."
	case errors.Is(err, deploy.ErrDropLimit):
		return http.StatusForbidden, "Drop limit reached", "Delete a drop before creating another."
	// The quota refusal names the quota and the number, so the member knows how much to free
	// (design 2026-09-25 section 6.3). "In use" rather than "live" because the figure includes the
	// declared totals of uploads still running, which the quota holds against the owner too.
	case errors.As(err, &qe):
		return http.StatusForbidden, "Storage quota reached", fmt.Sprintf(
			"Your storage quota is %d bytes and %d are in use. Delete a drop or shrink this one before uploading more.", qe.Limit, qe.Used)
	case errors.Is(err, deploy.ErrByteQuota):
		return http.StatusForbidden, "Storage quota reached", "Delete a drop or shrink this one before uploading more."
	case errors.Is(err, errNotAdministrator):
		return http.StatusForbidden, "Forbidden", "Only the owner or an admin can do this."
	case errors.Is(err, errRetentionShortened):
		return http.StatusForbidden, "Forbidden", "An editor may extend a drop's retention but not shorten it. Ask the owner or an admin."
	// Handlers check these before they write, so these are the answer for a caller that did not.
	case errors.Is(err, store.ErrIsReply):
		return http.StatusBadRequest, "Invalid comment", "A reply is not resolved and is never a change request."
	case errors.Is(err, store.ErrNotChangeRequest):
		return http.StatusBadRequest, "Invalid comment", "Only a change request is resolved; this comment is conversation."
	case errors.Is(err, deploy.ErrForbidden):
		return http.StatusForbidden, "Forbidden", "Only the owner, an editor or an admin can do this."
	case errors.Is(err, slug.ErrReserved):
		return http.StatusConflict, "Slug reserved", slug.ErrReserved.Error()
	case errors.Is(err, slug.ErrInvalid):
		return http.StatusBadRequest, "Invalid slug", slug.ErrInvalid.Error()
	case errors.Is(err, retention.ErrInvalid):
		return http.StatusBadRequest, "Invalid retention", err.Error()
	// A cursor this store did not issue is caller error. Without this case a client's mangled
	// cursor= would fall through to the 500 below.
	case errors.Is(err, store.ErrInvalidCursor):
		return http.StatusBadRequest, "Invalid cursor", "The cursor is not one this API issued."
	case errors.Is(err, deploy.ErrInvalidVisibility):
		return http.StatusBadRequest, "Invalid visibility", err.Error()
	case errors.Is(err, deploy.ErrUnknownType):
		return http.StatusBadRequest, "Invalid type", err.Error()
	case errors.Is(err, deploy.ErrTypeMismatch):
		return http.StatusBadRequest, "Type cannot change", "A drop's type is fixed when it is created. Create a new drop for a different type."
	// The four refusals a publish can meet. Three of them are 409s and each keeps its own title,
	// because "wait for the deploy to finish" and "that version is already live" are different moves
	// and a client told the wrong one waits for nothing.
	case errors.Is(err, deploy.ErrVersionGone):
		return http.StatusGone, "Version purged", err.Error()
	case errors.Is(err, deploy.ErrAlreadyLive):
		return http.StatusConflict, "Already live", err.Error()
	case errors.Is(err, deploy.ErrNotAVersion):
		return http.StatusConflict, "Not a version", err.Error()
	case errors.Is(err, deploy.ErrBaseRequired):
		return http.StatusBadRequest, "Missing base", "Name the version this write was built on."
	case errors.Is(err, deploy.ErrBaseGone):
		return http.StatusConflict, "Base gone", "The files of the version this write was built on are no longer kept. Build on the live version."
	case errors.Is(err, deploy.ErrInlineTooLarge):
		return http.StatusRequestEntityTooLarge, "Plan too large", "Send at most 5 MB of content inline; give larger files by sha256 and size and send them after the plan."
	case errors.Is(err, deploy.ErrHashMismatch):
		return http.StatusUnprocessableEntity, "Hash mismatch", hashMismatchDetail(err)
	case errors.Is(err, deploy.ErrNotNeeded):
		return http.StatusBadRequest, "Not needed", "Send only the paths the plan's need lists."
	case errors.Is(err, deploy.ErrNotPlanned):
		return http.StatusConflict, "Not an open plan", "That deploy is not an open plan: it was committed, abandoned or has expired."
	case errors.Is(err, deploy.ErrUnknownBase):
		return http.StatusBadRequest, "Unknown base", "base names no finished version of this drop."
	case errors.Is(err, deploy.ErrMoved):
		return http.StatusConflict, "Drop changed", err.Error()
	// The admin service's refusals. A self-disable keeps the status and words it has always had,
	// which say what to do instead; the last admin is a conflict with the state of the instance; a
	// transfer of every drop to the member who owns them is a usage error.
	case errors.Is(err, admin.ErrSelfDisable):
		return http.StatusBadRequest, "Cannot disable yourself", "Ask another admin to disable your account."
	case errors.Is(err, admin.ErrLastAdmin):
		return http.StatusConflict, "Last admin", "Another admin must be enabled before this one is disabled."
	case errors.Is(err, admin.ErrSameOwner):
		return http.StatusBadRequest, "Same owner", "The drops already belong to that member."
	// deploy.ErrDropDeleted wraps store.ErrNotFound and lands here, which is the right answer: the
	// slug no longer names a drop.
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound, "Not found", ""
	case errors.Is(err, store.ErrConflict):
		return http.StatusConflict, "Conflict", ""
	default:
		return http.StatusInternalServerError, "Internal error", ""
	}
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var moved *deploy.LiveMovedError
	if errors.As(err, &moved) {
		WriteProblemWith(w, r, http.StatusConflict, "Live version moved on", moved.Error(), liveMovedExtra(moved))
		return
	}
	status, title, detail := MapError(err)
	if status == http.StatusInternalServerError {
		detail = ""
	}
	WriteProblem(w, r, status, title, detail)
}

// writeJSON writes v as the body of a success response. The status is committed before v is
// encoded, so as in WriteProblem a failed write has nowhere to be reported. Every v that reaches
// here is a repr type built from plain fields, so the encoding cannot fail either; a future one
// holding a channel, a func or a NaN would need this to buffer first and answer 500 instead.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteMCPChallenge is /mcp's 401 (design 2026-10-03 section 5.10). A request that carried a bearer
// token which was refused says error="invalid_token" (RFC 6750 section 3.1), which is what tells an
// MCP client to refresh rather than start over; the spike saw both Claude Code and Codex do exactly
// that. With the OAuth server on, the challenge also points at the protected-resource metadata, the
// first step of the MCP authorization specification's discovery.
func WriteMCPChallenge(w http.ResponseWriter, r *http.Request, oauth bool, metadataURL string) {
	var params []string
	presented := auth.HasBearer(r)
	if presented {
		params = append(params, `error="invalid_token"`)
	}
	if oauth {
		params = append(params, `resource_metadata="`+metadataURL+`"`)
	}
	challenge := "Bearer"
	if len(params) > 0 {
		challenge += " " + strings.Join(params, ", ")
	}
	w.Header().Set("WWW-Authenticate", challenge)
	detail := "Present a personal access token as a bearer credential."
	if oauth {
		detail = "Sign in from your MCP client, or present a personal access token as a bearer credential."
	}
	if presented {
		detail = "The bearer token is invalid, expired or revoked. " + detail
	}
	WriteProblem(w, r, http.StatusUnauthorized, "Unauthorized", detail)
}

// LiveMovedRepr is what a refused publish says (design 2026-11-11 section 6.6): the live version, who
// made it, when and its note; the published version the refused one was started from; the paths
// changed since, and the paths the refused version changed itself. It is the problem's own members
// on a 409, and DeployRepr.held on a version kept as a draft.
type LiveMovedRepr struct {
	Live     LiveVersionRepr `json:"live"`
	Root     string          `json:"root,omitempty"`
	Changed  []ChangeRepr    `json:"changed"`
	Yours    []string        `json:"yours"`
	RootGone bool            `json:"rootGone,omitempty"`
}

type LiveVersionRepr struct {
	Deploy  string    `json:"deploy"`
	Version int       `json:"version"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	Note    string    `json:"note,omitempty"`
}

type ChangeRepr struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}

func liveMovedRepr(e *deploy.LiveMovedError) LiveMovedRepr {
	at := e.Live.CreatedAt
	if e.Live.FinishedAt != nil {
		at = *e.Live.FinishedAt
	}
	out := LiveMovedRepr{Live: LiveVersionRepr{Deploy: e.Live.ID, Version: e.Live.Version, By: e.Live.CreatedBy, At: at, Note: e.Live.Note},
		Root: e.RootID, Changed: make([]ChangeRepr, 0, len(e.Changed)), Yours: append([]string{}, e.Yours...), RootGone: e.RootGone}
	for _, c := range e.Changed {
		out.Changed = append(out.Changed, ChangeRepr{Path: c.Path, Change: c.Change})
	}
	return out
}

func liveMovedExtra(e *deploy.LiveMovedError) map[string]any {
	r := liveMovedRepr(e)
	extra := map[string]any{"live": r.Live, "changed": r.Changed, "yours": r.Yours}
	if r.Root != "" {
		extra["root"] = r.Root
	}
	if r.RootGone {
		extra["rootGone"] = true
	}
	return extra
}

// hashMismatchDetail names the path whose bytes did not match, which the client sent.
func hashMismatchDetail(err error) string {
	var hm *deploy.HashMismatchError
	if errors.As(err, &hm) {
		return fmt.Sprintf("%q does not match the sha256 and size the plan declared for it.", hm.Path)
	}
	return "The bytes do not match the sha256 and size the plan declared."
}
