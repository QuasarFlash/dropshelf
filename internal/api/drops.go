package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// maxLimit is the largest page a client may ask for, matching the store's own clamp.
const maxLimit = 200

// suggestionTimeout is the budget the suggestion lookup gets, and it is deliberately its own rather
// than the request's. The dashboard calls the availability route while a person types a name, so
// this is the one place in the API where latency is watched directly, and by the time the suggester
// runs the answer the caller came for is already known. Without a deadline of its own a slow
// ExistingSlugs would hold that answer back for as long as the request context allows, which is the
// whole upload timeout.
//
// 250 ms is the value because it sits between the two numbers that matter. ExistingSlugs is one
// indexed lookup over a dozen names, so a healthy store answers it in single-digit milliseconds and
// never comes near the budget; a person typing notices a quarter of a second barely, and a whole
// second plainly. So a store answering normally always produces suggestions, and a store in trouble
// costs a keystroke a quarter of a second and then degrades to an answer without them.
const suggestionTimeout = 250 * time.Millisecond

// pageOptions reads the cursor and limit every listing route takes. It writes the answer and returns
// false when the limit is out of range; a cursor this store did not issue is the store's to refuse,
// which MapError turns into the same 400.
func pageOptions(w http.ResponseWriter, r *http.Request) (store.ListOptions, bool) {
	q := r.URL.Query()
	opts := store.ListOptions{Cursor: q.Get("cursor")}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid limit", "limit must be between 1 and "+strconv.Itoa(maxLimit))
			return opts, false
		}
		opts.Limit = n
	}
	return opts, true
}

// slugAvailability answers the dashboard's name check. It is a 200 either way: an unavailable name
// is an answer, not an error. A taken name carries suggestions when the store could produce them in
// time; a failure or a timeout there is logged and the answer goes out without, because the
// availability is the point of the route and the suggestions are a courtesy.
func (h *handlers) slugAvailability(w http.ResponseWriter, r *http.Request) {
	s := r.PathValue("slug")
	if reason := h.Slugs.Reason(s); reason != "" {
		writeJSON(w, http.StatusOK, SlugAvailabilityRepr{Available: false, Reason: reason})
		return
	}
	_, err := h.Store.Drops().Reserved(r.Context(), s)
	switch {
	case err == nil:
		repr := SlugAvailabilityRepr{Available: false, Reason: "taken"}
		// A timeout arrives as an error from Suggest, so it degrades down the same branch a store
		// failure already does and needs no case of its own.
		suggCtx, cancel := context.WithTimeout(r.Context(), suggestionTimeout)
		defer cancel()
		sugg, suggErr := slug.Suggest(suggCtx, s, h.Slugs, h.Store.Drops().ExistingSlugs, rand.Reader)
		if suggErr != nil {
			h.logger().Warn("slug suggestions failed", "slug", s, "error", suggErr)
		} else {
			repr.Suggestions = sugg
		}
		writeJSON(w, http.StatusOK, repr)
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusOK, SlugAvailabilityRepr{Available: true})
	default:
		writeErr(w, r, err)
	}
}

func (h *handlers) listDrops(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	q := r.URL.Query()
	opts, ok := pageOptions(w, r)
	now := h.Now()
	opts.ActiveAt = &now
	if !ok {
		return
	}
	if state := q.Get("state"); state != "" {
		if state != store.StateArchived || q.Get("all") == "true" || q.Get("shared") == "true" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid state", "Use state=archived on your own drops.")
			return
		}
		opts.State = state
	}
	opts.Query = q.Get("q")
	opts.Types = typesQuery(q)
	// The first page says how many the listing matches in all (Home's count, which a paged listing
	// cannot know otherwise); later pages do not repeat the count, so walking to the end runs one.
	opts.WithTotal = opts.Cursor == ""
	var page store.Page[store.Drop]
	var err error
	if q.Get("shared") == "true" {
		// The drops the caller holds a grant on and does not own: the dashboard's "Shared with you".
		// SharedWith already implies the caller may see them, so no VisibleTo is needed. all is
		// ignored here: shared is a list of the caller's own grants, which an admin has too.
		opts.SharedWith = p.UserID
		page, err = h.Store.Drops().ListAll(r.Context(), opts)
	} else if q.Get("all") == "true" {
		// Every drop the caller may see: the dashboard's Home. A member gets their own, the public
		// ones and the restricted ones they were invited to; an admin, who may see anything, gets
		// every drop.
		if !p.Admin {
			opts.VisibleTo = p.UserID
		}
		page, err = h.Store.Drops().ListAll(r.Context(), opts)
	} else {
		page, err = h.Store.Drops().ListByOwner(r.Context(), p.UserID, opts)
	}
	if err != nil {
		// A cursor the store did not issue arrives as store.ErrInvalidCursor, which MapError turns
		// into a 400. Everything else here is a genuine store failure and stays a 500.
		writeErr(w, r, err)
		return
	}
	// The whole page's social blocks come from one query, not one per drop.
	writeJSON(w, http.StatusOK, PageRepr[DropRepr]{Items: h.repr(r).drops(r.Context(), page.Items), NextCursor: page.NextCursor, Total: page.Total})
}

// dropFor resolves the request's slug and applies the visibility rule (design 2026-09-14 section
// 5.4). A drop the caller may not see is answered as an unknown name, so an unauthorised member
// learns nothing about a drop they may not see (D22). Not that no name exists: slugAvailability
// answers on the slug namespace and still says taken, deliberately. It writes the answer when it
// returns false.
//
// A CanView that returns an error is a server failure, not a denial. access.CanView already answers
// (false, nil) for every case it can decide, so an error means the grants table could not be read at
// all and the decision was never made. Turning that into the 404 a denial gets would tell a grantee
// their drop had been deleted every time the store hiccupped, and would hide the outage from
// whoever has to fix it; 500 is the honest answer and the one that shows up in the logs.
func (h *handlers) dropFor(w http.ResponseWriter, r *http.Request) (*store.Drop, bool) {
	drop, err := h.Store.Drops().GetBySlug(r.Context(), r.PathValue("slug"))
	if err != nil {
		writeErr(w, r, err)
		return nil, false
	}
	*r = *r.WithContext(store.WithDropGeneration(r.Context(), drop.ArchiveGeneration))
	return drop, h.viewable(w, r, drop)
}

// viewable applies the visibility rule to a drop that has already been read, and writes the answer
// when it returns false. dropFor is the slug half of it; getDeploy resolves its drop by id and comes
// here directly.
func (h *handlers) viewable(w http.ResponseWriter, r *http.Request, drop *store.Drop) bool {
	if drop.ArchivedAt != nil {
		writeErr(w, r, store.ErrNotFound)
		return false
	}
	ok, err := access.CanView(r.Context(), h.Store.Grants(), principal(r), drop)
	if err != nil {
		h.logger().Error("visibility could not be decided", "slug", drop.Slug, "error", err)
		writeErr(w, r, err)
		return false
	}
	if !ok {
		writeErr(w, r, store.ErrNotFound)
		return false
	}
	return true
}

// errNotAdministrator is the administer-level 403 (design 2026-10-04 section 7.1): the caller can see
// and perhaps edit the drop, but changing who can see it, its people or its existence is the owner's.
var errNotAdministrator = errors.New("api: only the owner or an admin can do this")

// errRetentionShortened refuses an editor a retention that ends sooner than the drop's current one,
// which would schedule its deletion: only the owner and admins may delete a drop.
var errRetentionShortened = errors.New("api: an editor may not shorten a drop's retention")

// editedDrop is dropFor followed by the edit rule: owner, editor or admin. A drop the caller can see
// but not edit is a 403; one they cannot see is dropFor's 404. A grants table that cannot answer is a
// server failure, as it is in dropFor.
func (h *handlers) editedDrop(w http.ResponseWriter, r *http.Request) (*store.Drop, bool) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return nil, false
	}
	can, err := access.CanEdit(r.Context(), h.Store.Grants(), principal(r), drop)
	if err != nil {
		h.logger().Error("edit access could not be decided", "slug", drop.Slug, "error", err)
		writeErr(w, r, err)
		return nil, false
	}
	if !can {
		writeErr(w, r, deploy.ErrForbidden)
		return nil, false
	}
	return drop, true
}

// administeredDrop is dropFor followed by the administer rule: owner or admin.
func (h *handlers) administeredDrop(w http.ResponseWriter, r *http.Request) (*store.Drop, bool) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return nil, false
	}
	if !access.CanAdminister(principal(r), drop) {
		writeErr(w, r, errNotAdministrator)
		return nil, false
	}
	return drop, true
}

// getDrop reads one drop's metadata. Any member may read a public drop, which is the organisation
// trust model of spec section 10; a private or restricted one is dropFor's to decide.
func (h *handlers) getDrop(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), drop))
}

// requireZip is the upload gate. The CSRF middleware has already narrowed the media type to json or
// zip, so this is what makes an upload route zip-only. The Content-Length check is deliberately here,
// before anything reads the body: a declared size over the limit is refused without spooling a byte.
// A request that declares nothing, or lies, is still bounded by the MaxBytesReader below and by the
// deploy service's own copy limit.
func (h *handlers) requireZip(w http.ResponseWriter, r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/zip" {
		WriteProblem(w, r, http.StatusUnsupportedMediaType, "Unsupported media type", "Upload the drop as application/zip.")
		return false
	}
	if r.ContentLength > h.MaxZipBytes {
		WriteProblem(w, r, http.StatusRequestEntityTooLarge, "Zip too large", fmt.Sprintf("The limit is %d bytes.", h.MaxZipBytes))
		return false
	}
	return true
}

// uploadRequest hands the body to the deploy service unread, wrapped so it cannot exceed the limit.
// The deadlines come from time.Now, never from h.Now: they are socket deadlines the runtime compares
// against the real clock, so an injected clock that is behind or ahead of the wall clock would set
// them in the past and kill every upload mid-body.
func (h *handlers) uploadRequest(w http.ResponseWriter, r *http.Request) deploy.Request {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(h.UploadTimeout))
	_ = rc.SetWriteDeadline(time.Now().Add(h.UploadTimeout))
	p := principal(r)
	source := clientSource(r, p)
	// publish=false, and only that spelling, uploads a draft: the deploy finishes as ready and the
	// drop row is not touched. Anything else, the parameter's absence included, publishes as before,
	// so a client that has never heard of drafts cannot produce one by accident.
	return deploy.Request{Principal: p, Body: http.MaxBytesReader(w, r.Body, h.MaxZipBytes), ContentLength: r.ContentLength,
		Source: source, Draft: r.URL.Query().Get("publish") == "false", Note: r.URL.Query().Get("note")}
}

// writeDeployError renders a failed deploy attempt. The MaxBytesReader case is separate because it is
// the one error that arrives with the connection mid-body: the rest of the upload is never read, so
// the connection is closed rather than left desynchronised for the next request on it.
func (h *handlers) writeDeployError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		w.Header().Set("Connection", "close")
		WriteProblem(w, r, http.StatusRequestEntityTooLarge, "Zip too large", fmt.Sprintf("The limit is %d bytes.", h.MaxZipBytes))
		return
	}
	// A full replica and a draining one are both "not here, not now", so both carry the header that
	// tells a client when to come back.
	if errors.Is(err, deploy.ErrBusy) || errors.Is(err, deploy.ErrDraining) {
		w.Header().Set("Retry-After", "5")
	}
	writeErr(w, r, err)
}

// createDrop takes a zip and answers 202: the rows exist and the upload runs in the background, so the
// client polls GET /deploys/{id} for the outcome rather than being told the drop is already live.
func (h *handlers) createDrop(w http.ResponseWriter, r *http.Request) {
	// A JSON body is a plan of the files, not a zip of them (design 2026-11-11 section 6.3).
	if isJSON(r) {
		h.planDrop(w, r, nil)
		return
	}
	if !h.requireZip(w, r) {
		return
	}
	req := h.uploadRequest(w, r)
	req.Slug = r.URL.Query().Get("slug")
	req.Retention = r.URL.Query().Get("retention")
	req.Visibility = r.URL.Query().Get("visibility")
	typ, ok := uploadType(w, r)
	if !ok {
		return
	}
	req.Type = typ
	// name absent takes the page's title; present and blank is "none" (design 2026-10-18 section 2).
	if r.URL.Query().Has("name") {
		name, detail := checkText("name", r.URL.Query().Get("name"), nameLimit)
		if detail != "" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid name", detail)
			return
		}
		req.Name = &name
	}
	res, err := h.Deploys.Create(r.Context(), req)
	if err != nil {
		h.writeDeployError(w, r, err)
		return
	}
	h.changed(res.Drop.Slug)
	h.dropEvent(r, eventForUpload(req.Draft, true), res.Drop, res.Drop.Slug, withNote(map[string]any{"deploy": res.Deploy.ID, "version": res.Deploy.Version, "via": "zip"}, res.Deploy.Note))
	b := h.repr(r)
	writeJSON(w, http.StatusAccepted, map[string]any{"deploy": deployRepr(res.Deploy), "drop": b.drop(r.Context(), res.Drop), "queries": queryStates(res.Queries)})
}

// redeploy replaces the contents of an existing drop. Ownership is checked before the media type so a
// stranger learns nothing about the drop from the shape of the rejection.
func (h *handlers) redeploy(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.editedDrop(w, r)
	if !ok {
		return
	}
	if isJSON(r) {
		h.planDrop(w, r, drop)
		return
	}
	h.redeployDrop(w, r, drop)
}

// redeployDrop uploads a new version to a drop the caller has already found and may manage. An upload
// ticket comes in here with the drop it read by id, so a rename in between cannot point it at another
// drop that took the name.
func (h *handlers) redeployDrop(w http.ResponseWriter, r *http.Request, drop *store.Drop) {
	if !h.requireZip(w, r) {
		return
	}
	req := h.uploadRequest(w, r)
	typ, ok := uploadType(w, r)
	if !ok {
		return
	}
	req.Type = typ
	// A new version names the version it was built on (design 2026-11-11 section 6.9), and one that
	// asks to go live on a version no longer live is refused before its body is read.
	req.Base = r.URL.Query().Get("base")
	if req.Base == "" && drop.CurrentDeployID != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Missing base",
			"Name the version this upload was built on: base="+*drop.CurrentDeployID+" is the live one.")
		return
	}
	if req.Base != "" && !req.Draft {
		if err := h.Deploys.Preflight(r.Context(), drop, req.Base); err != nil {
			writeErr(w, r, err)
			return
		}
	}
	res, err := h.Deploys.Redeploy(r.Context(), drop, req)
	if err != nil {
		h.writeDeployError(w, r, err)
		return
	}
	h.dropEvent(r, eventForUpload(req.Draft, false), drop, drop.Slug, withNote(map[string]any{"deploy": res.Deploy.ID, "version": res.Deploy.Version, "via": "zip"}, res.Deploy.Note))
	b := h.repr(r)
	writeJSON(w, http.StatusAccepted, map[string]any{"deploy": deployRepr(res.Deploy), "drop": b.drop(r.Context(), drop), "queries": queryStates(res.Queries)})
}

// withNote adds a version's note to an event's detail when it has one.
func withNote(detail map[string]any, note string) map[string]any {
	if note != "" {
		detail["note"] = note
	}
	return detail
}

// eventForUpload names an upload's event: a draft is drop.draft whether the drop is new or not, a
// published upload is drop.create for a new drop and drop.deploy for a redeploy.
func eventForUpload(draft, isNew bool) string {
	switch {
	case draft:
		return "drop.draft"
	case isNew:
		return "drop.create"
	default:
		return "drop.deploy"
	}
}

// patchDrop changes retention, name and visibility, in any combination. A retention value goes
// through the instance rules, so a client cannot keep a drop forever on an instance that forbids it
// or ask for more days than maxCustom allows.
//
// Each field is written by its own field-scoped statement, which is a guarantee and not an
// implementation note: SetRetention names retention_days, expires_at and updated_at by drop id,
// SetSlug names slug and SetVisibility names visibility, so no other column of the row it read above
// can be carried into any of them. That matters because the row is read
// before a request body arrives off the network and written after, and a deploy of the same drop can
// flip inside that window. This handler used to write the row back whole, which reverted the flip's
// deploy pointer: a first deploy going live had its pointer written back to null, leaving a published
// drop telling every visitor that nothing was published, and a redeploy going live had the drop put
// back on the deploy it had just superseded, whose objects the reaper purges once its grace elapses.
// store.DropRepo is where that ownership is written down; TestARetentionChangeNeverWritesTheDeployPointer
// is the demonstration.
//
// The row is re-read for the answer, so the client is told the drop as it now stands, deploy pointer
// included, rather than the copy this request read before the flip.
func (h *handlers) patchDrop(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.editedDrop(w, r)
	if !ok {
		return
	}
	var body struct {
		Retention   *string `json:"retention"`
		Slug        *string `json:"slug"`
		Visibility  *string `json:"visibility"`
		Type        *string `json:"type"`
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&body)
	// A type is fixed when its drop is created (design 2026-10-02 section 4.2), so a body naming one
	// is refused whole, before any of its other fields is applied.
	if err == nil && body.Type != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Type cannot change", "A drop's type is fixed when it is created. Create a new drop for a different type.")
		return
	}
	if err != nil || (body.Retention == nil && body.Slug == nil && body.Visibility == nil && body.Name == nil && body.Description == nil) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected one or more of {"retention": "30d" | "forever", "slug": "new-name", "visibility": "public" | "restricted" | "private", "name": "Lunch vote", "description": "Where we eat"}.`)
		return
	}
	// The name and description are trimmed and bounded; "" is "none" (design 2026-10-18 section 2).
	if body.Name != nil {
		v, detail := checkText("name", *body.Name, nameLimit)
		if detail != "" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid name", detail)
			return
		}
		body.Name = &v
	}
	if body.Description != nil {
		v, detail := checkText("description", *body.Description, descriptionLimit)
		if detail != "" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid description", detail)
			return
		}
		body.Description = &v
	}
	// Visibility is the one field an editor may not change (design 2026-10-04 section 7.1): widening a
	// restricted drop is a change of who can see it. Refused before anything else is validated or
	// written, so an editor's body that also names a retention changes nothing.
	if body.Visibility != nil && !access.CanAdminister(principal(r), drop) {
		writeErr(w, r, errNotAdministrator)
		return
	}
	// Every field is validated before anything is written, so a request that is half right changes
	// nothing.
	var policy *retention.Policy
	if body.Retention != nil {
		p, err := h.Retention.Parse(*body.Retention)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		// An editor may keep a drop longer, never end it sooner: forever is never earlier, and any end
		// is earlier than forever.
		if !access.CanAdminister(principal(r), drop) {
			if end := p.ExpiresAt(h.Now()); end != nil && (drop.ExpiresAt == nil || end.Before(*drop.ExpiresAt)) {
				writeErr(w, r, errRetentionShortened)
				return
			}
		}
		policy = &p
	}
	if body.Slug != nil {
		if err := h.Slugs.Check(*body.Slug); err != nil {
			writeErr(w, r, err)
			return
		}
	}
	if body.Visibility != nil {
		if err := h.Deploys.CheckVisibility(*body.Visibility); err != nil {
			writeErr(w, r, err)
			return
		}
		// A drop whose live version runs a query under a restricted-only grant stays restricted or
		// private (grants addendum 10).
		if h.Admin != nil && h.Admin.Connectors != nil {
			var rs *admin.RestrictedGrantError
			if err := h.Admin.VisibilityAllowed(r.Context(), drop, *body.Visibility); errors.As(err, &rs) {
				WriteProblem(w, r, http.StatusConflict, "Grant needs a restricted drop",
					"This drop's live version reads "+strings.Join(rs.Sources, ", ")+" under a grant only restricted or private drops may use.")
				return
			} else if err != nil {
				writeErr(w, r, err)
				return
			}
		}
	}
	now := h.Now()
	// The event names the drop by the name it has once this request is done, so a rename's later
	// events and the rename's own agree on what to search for.
	name := drop.Slug
	// Each field goes through its own field-scoped write, so none of them can carry a stale copy
	// of another column, the deploy pointer above all (store.DropRepo says why). Each write is
	// followed directly by its event. The from value is this request's read of the row, so it is
	// what the caller saw rather than a guarantee about the row the write replaced.
	if body.Slug != nil && *body.Slug != drop.Slug {
		if err := h.activeWrite(r, drop, func(tx store.Store) error { return tx.Drops().SetSlug(r.Context(), drop.ID, *body.Slug, now) }); err != nil {
			if errors.Is(err, store.ErrConflict) {
				err = deploy.ErrSlugTaken
			}
			writeErr(w, r, err)
			return
		}
		// Both names leave the slug cache: the old one so it stops resolving, the new one in case a
		// deleted row's entry for it is still cached.
		h.changed(*body.Slug)
		name = *body.Slug
		h.dropEvent(r, "drop.rename", drop, name, map[string]any{"from": drop.Slug, "to": name})
	}
	if body.Visibility != nil {
		if err := h.activeWrite(r, drop, func(tx store.Store) error {
			return tx.Drops().SetVisibility(r.Context(), drop.ID, *body.Visibility, now)
		}); err != nil {
			writeErr(w, r, err)
			return
		}
		// An empty stored visibility reads as public, as it does in the representation.
		from := drop.Visibility
		if from == "" {
			from = store.VisibilityPublic
		}
		h.dropEvent(r, "drop.visibility", drop, name, map[string]any{"from": from, "to": *body.Visibility})
	}
	if body.Name != nil || body.Description != nil {
		if err := h.activeWrite(r, drop, func(tx store.Store) error {
			return tx.Drops().SetNameDescription(r.Context(), drop.ID, body.Name, body.Description, now)
		}); err != nil {
			writeErr(w, r, err)
			return
		}
		h.dropEvent(r, "drop.describe", drop, name, map[string]any{"name": body.Name != nil, "description": body.Description != nil})
	}
	if policy != nil {
		if err := h.activeWrite(r, drop, func(tx store.Store) error {
			return tx.Drops().SetRetention(r.Context(), drop.ID, policy.Days, policy.ExpiresAt(now), now)
		}); err != nil {
			writeErr(w, r, err)
			return
		}
		h.dropEvent(r, "drop.retention", drop, name, map[string]any{"from": retention.FromDays(drop.RetentionDays).String(), "to": policy.String()})
	}
	h.changed(drop.Slug)
	// By id, not by slug: the answer has to describe the drop this request changed, and a slug is
	// only that drop's name for as long as the row lives. The retention change itself has already
	// committed by here, so this read reports rather than decides; a row purged out from under it is
	// the one case that fails, and ErrNotFound is then the truth about the drop.
	fresh, err := h.Store.Drops().Get(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), fresh))
}

// deleteDrop is a soft delete: the row is marked and the reaper purges the objects and rows later.
// A deploy still in flight refuses the delete rather than racing it (deploy.Service.Delete says why).
// An admin deleting a drop someone else owns goes through the admin service, so that write is
// admin.force_delete from this route and from the operator toolbox alike. Either way the deploy
// service tells the slug cache.
func (h *handlers) deleteDrop(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.administeredDrop(w, r)
	if ok {
		h.deleteConfirmed(w, r, drop)
	}
}

// An older server must never interpret archive deletion as an ordinary
// deletion if another tab has restored the drop or reused its address.
func (h *handlers) deleteArchivedDrop(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.confirmedDrop(w, r, r.URL.Query().Get("revision"))
	if !ok {
		return
	}
	if drop.ArchivedAt == nil {
		writeErr(w, r, deploy.ErrArchiveConflict)
		return
	}
	h.deleteConfirmed(w, r, drop)
}

func (h *handlers) deleteConfirmed(w http.ResponseWriter, r *http.Request, drop *store.Drop) {
	if p := principal(r); p.Admin && drop.OwnerID != p.UserID {
		if err := h.Admin.DeleteConfirmed(r.Context(), h.actorOf(r), drop); err != nil {
			writeErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := h.Deploys.Delete(r.Context(), drop); err != nil {
		writeErr(w, r, err)
		return
	}
	h.dropEvent(r, "drop.delete", drop, drop.Slug, nil)
	w.WriteHeader(http.StatusNoContent)
}

// changed tells the slug cache the drop host reads that this name's answer is stale.
func (h *handlers) changed(slug string) {
	if h.OnChange != nil {
		h.OnChange(slug)
	}
}

// typesQuery is a listing's ?type= filter: every value given, minus blank ones, so ?type= with
// nothing after it filters nothing rather than matching no drop (design 2026-10-02 section 4.4).
func typesQuery(q url.Values) []string {
	return slices.DeleteFunc(slices.Clone(q["type"]), func(t string) bool { return t == "" })
}

// uploadType is the one ?type= an upload names. A second value is refused rather than ignored, so
// a query with two types cannot be read differently depending on their order. It writes the answer
// when it returns false.
func uploadType(w http.ResponseWriter, r *http.Request) (string, bool) {
	if v := r.URL.Query()["type"]; len(v) > 1 {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid type", "Give one type.")
		return "", false
	}
	return r.URL.Query().Get("type"), true
}

// The limits on a drop's name and description, in runes (design 2026-10-18 section 2).
const (
	nameLimit        = 120
	descriptionLimit = 1000
)

// checkText trims a name or description and refuses one that is too long or carries a control
// character other than a newline. The answer is the trimmed text and, on a refusal, the sentence a
// person reads in the 400, which names the field.
func checkText(field, s string, max int) (text, detail string) {
	s = strings.TrimSpace(s)
	for _, r := range s {
		if r != '\n' && (r < 0x20 || r == 0x7f) {
			return "", fmt.Sprintf("The %s may not contain control characters.", field)
		}
	}
	if n := utf8.RuneCountInString(s); n > max {
		return "", fmt.Sprintf("The %s is longer than %d characters.", field, max)
	}
	return s, ""
}

// queryStates is a deploy's queries and their approvals, an empty list without a queries file
// (connectors design 2026-10-26 section 8.3).
func queryStates(qs []connector.QueryState) []connector.QueryState {
	if qs == nil {
		return []connector.QueryState{}
	}
	for i := range qs {
		if qs[i].BoundTo == nil {
			qs[i].BoundTo = []store.GrantRef{}
		}
	}
	return qs
}

// activeWrite serialises mutations with archive and transfer. The request may
// have spent time reading its body since admission, even across a restore.
func (h *handlers) activeWrite(r *http.Request, expected *store.Drop, fn func(store.Store) error) error {
	ctx := r.Context()
	return h.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.Drops().LockDrop(ctx, expected.ID)
		if err != nil {
			return err
		}
		if d.ArchivedAt != nil || d.ArchiveGeneration != expected.ArchiveGeneration || d.OwnerID != expected.OwnerID {
			return store.ErrNotFound
		}
		ok, err := access.CanView(ctx, tx.Grants(), principal(r), d)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrNotFound
		}
		return fn(tx)
	})
}
