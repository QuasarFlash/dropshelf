package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Upload tickets (design 2026-10-03, uploads). An MCP tool call can only carry what the model writes
// into it, so a site written through write_drop_files is every byte of it generated twice: once into a
// file and once into the call. A ticket lets an agent with a shell send the zip with curl instead:
// it asks for a ticket once the site is built, uploads with it, and publishes the draft through MCP.
//
// A ticket is a bearer capability, so it is as narrow as it can be made: one drop, one upload, ten
// minutes, a draft only (nothing goes live until the member's own token publishes it), carried in a
// header rather than the URL so it stays out of access logs, and stored as a hash. A ticket for an
// existing drop is bound to that drop's id, not its name.
//
// "One upload" means one accepted upload: an upload the deploy service refuses (a deploy already
// running, a full replica, a zip it rejects) created nothing, so the ticket is handed back and the
// agent can correct the zip and retry until the ticket expires.
//
// A known gap: a ticket outlives revoking the token or OAuth sign-in that asked for it, by at most its
// ten minutes. It is still refused when its member is disabled, and it can only make a draft, which
// the revoked credential can no longer publish.
const (
	// UploadTicketHeader carries the ticket on POST /api/v1/uploads.
	UploadTicketHeader = "X-Dropshelf-Upload"
	// UploadPath is the route a ticket is presented to.
	UploadPath = "/api/v1/uploads"
	// UploadTicketTTL is how long a ticket lives. Agents are told to ask for one only once the site is
	// built, so this covers zipping and one upload, not the building.
	UploadTicketTTL = 10 * time.Minute

	uploadTicketPrefix = "odu_"
)

// UploadTicketRepr is the answer to createUploadTicket: everything needed to upload, and nothing
// that has to be worked out.
type UploadTicketRepr struct {
	Ticket     string    `json:"ticket"`
	Header     string    `json:"header"`
	UploadURL  string    `json:"uploadUrl"`
	Slug       string    `json:"slug"`
	NewDrop    bool      `json:"newDrop"`
	ExpiresAt  time.Time `json:"expiresAt"`
	NotApplied []string  `json:"notApplied,omitempty"`
}

// createUploadTicket checks now everything the upload would refuse that does not depend on the zip,
// so a ticket the upload is going to waste is never issued: the name for a new drop, ownership and
// type for an existing one, and the retention and visibility a new drop is made with.
func (h *handlers) createUploadTicket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug       string `json:"slug"`
		Retention  string `json:"retention"`
		Visibility string `json:"visibility"`
		Type       string `json:"type"`
		Base       string `json:"base"`
		Note       string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"slug": "lunch-vote", "retention": "30d", "visibility": "public"}.`)
		return
	}
	name := strings.TrimSpace(body.Slug)
	if name == "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", "slug is required: the drop to create or to upload a new version of.")
		return
	}
	p := principal(r)
	ctx := r.Context()
	note, err := deploy.CheckNote(body.Note)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	typ := body.Type
	if typ == "" {
		typ = store.TypeSite
	}
	t := &store.UploadTicket{ID: ulid.Make().String(), UserID: p.UserID, Slug: name, Source: clientSource(r, p), Type: typ, Note: note}
	var notApplied []string
	drop, err := h.Store.Drops().Reserved(ctx, name)
	switch {
	case err == nil:
		// Another member's drop is a taken name, as it is to createDrop, which says no more than that.
		can, err := access.CanEdit(ctx, h.Store.Grants(), p, drop)
		if err != nil {
			h.logger().Error("edit access could not be decided", "slug", drop.Slug, "error", err)
			writeErr(w, r, err)
			return
		}
		if !can {
			writeErr(w, r, deploy.ErrSlugTaken)
			return
		}
		if drop.Type != store.TypeSite {
			writeErr(w, r, deploy.ErrTypeMismatch)
			return
		}
		t.DropID = &drop.ID
		t.ArchiveGeneration = drop.ArchiveGeneration
		// An existing drop's upload names the version it is built on (design 2026-11-11 section 6.9).
		if body.Base == "" && drop.CurrentDeployID != nil {
			WriteProblem(w, r, http.StatusBadRequest, "Missing base",
				"Name the version this upload will be built on: base="+*drop.CurrentDeployID+" is the live one.")
			return
		}
		if body.Base != "" {
			if err := h.Deploys.Preflight(ctx, drop, body.Base); err != nil && !errors.Is(err, deploy.ErrLiveMoved) {
				writeErr(w, r, err)
				return
			}
			base := body.Base
			t.BaseID = &base
		}
		// An upload never changes an existing drop's retention or visibility, as with write_drop_files.
		if body.Retention != "" {
			notApplied = append(notApplied, "retention")
		}
		if body.Visibility != "" {
			notApplied = append(notApplied, "visibility")
		}
	case errors.Is(err, store.ErrNotFound):
		if err := h.Slugs.Check(name); err != nil {
			writeErr(w, r, err)
			return
		}
		if _, err := h.Retention.Parse(body.Retention); err != nil {
			writeErr(w, r, err)
			return
		}
		if body.Visibility != "" {
			if err := h.Deploys.CheckVisibility(body.Visibility); err != nil {
				writeErr(w, r, err)
				return
			}
		}
		if err := h.Deploys.CanCreate(ctx, p); err != nil {
			writeErr(w, r, err)
			return
		}
		t.Retention, t.Visibility = body.Retention, body.Visibility
	default:
		writeErr(w, r, err)
		return
	}
	secret, err := newUploadTicket()
	if err != nil {
		writeErr(w, r, err)
		return
	}
	now := h.Now()
	t.TokenHash, t.ExpiresAt, t.CreatedAt = auth.HashToken(secret), now.Add(UploadTicketTTL), now
	if err := h.Store.UploadTickets().Create(ctx, t); err != nil {
		writeErr(w, r, err)
		return
	}
	h.event(r, "upload.ticket.create", "drop", name, map[string]any{"ticket": t.ID, "newDrop": drop == nil, "expiresAt": t.ExpiresAt})
	writeJSON(w, http.StatusCreated, UploadTicketRepr{Ticket: secret, Header: UploadTicketHeader, UploadURL: h.PublicOrigin + UploadPath,
		Slug: name, NewDrop: drop == nil, ExpiresAt: t.ExpiresAt, NotApplied: notApplied})
}

func newUploadTicket() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return uploadTicketPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ticketUpload is what an upload with a ticket carries in its request context: the ticket, for the
// draft's event, and where it was asked for, for the deploy's source.
type ticketUpload struct{ ticketID, source string }

type ticketUploadKey struct{}

func ticketUploadFrom(r *http.Request) (ticketUpload, bool) {
	u, ok := r.Context().Value(ticketUploadKey{}).(ticketUpload)
	return u, ok
}

// uploadWithTicket is POST /api/v1/uploads. It is mounted outside the API's authentication and CSRF
// middleware: the ticket is the credential, and a browser cannot send the custom header it travels in
// across origins without a preflight this API never grants.
//
// What is refused without touching the ticket: no ticket, an empty body, the wrong media type, a
// declared size over the limit. What spends it for good: a member who can no longer upload, and a
// target that changed (the bound drop deleted, renamed or no longer theirs; a new drop's name taken
// since). Anything the upload itself refuses gives it back (see the comment at the top).
//
// The upload itself is createDrop or redeploy, run as the member who asked for the ticket with
// publish=false forced and the client's query replaced, so it has every rule those routes have and
// can only ever make a draft.
func (h *handlers) uploadWithTicket(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimSpace(r.Header.Get(UploadTicketHeader))
	if !strings.HasPrefix(secret, uploadTicketPrefix) {
		WriteProblem(w, r, http.StatusUnauthorized, "Unauthorized", "Present an upload ticket in the "+UploadTicketHeader+" header; create_upload issues one.")
		return
	}
	// A zip is never empty, and an empty body is what the issued pipeline sends when zip itself is
	// missing or fails, so it is answered before it can cost a ticket.
	if r.ContentLength == 0 {
		WriteProblem(w, r, http.StatusBadRequest, "Empty upload", "The body is empty. Check that zip ran and produced the archive, then send it again with the same ticket.")
		return
	}
	if !h.requireZip(w, r) {
		return
	}
	ctx := r.Context()
	t, err := h.Store.UploadTickets().Redeem(ctx, auth.HashToken(secret), h.Now())
	if errors.Is(err, store.ErrNotFound) {
		h.logger().Info("upload ticket refused", "reason", "unknown, used or expired", "ip", clientIP(r, h.TrustedProxies))
		WriteProblem(w, r, http.StatusUnauthorized, "Unauthorized", "This upload ticket is unknown, already used or expired. Ask for a new one with create_upload once the site is ready.")
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	u, err := h.Store.Users().Get(ctx, t.UserID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && u.DisabledAt != nil) {
		h.refusedTicket(r, t, "member gone or disabled")
		WriteProblem(w, r, http.StatusUnauthorized, "Unauthorized", "The member this ticket was issued to can no longer upload.")
		return
	}
	if err != nil {
		h.release(r, t)
		writeErr(w, r, err)
		return
	}
	p := &auth.Principal{UserID: u.ID, Email: u.Email, Name: u.Name, Admin: u.IsAdmin, Kind: auth.KindToken}
	r = r.WithContext(context.WithValue(auth.WithPrincipal(ctx, p), ticketUploadKey{}, ticketUpload{ticketID: t.ID, source: t.Source}))
	q := url.Values{"publish": {"false"}, "type": {ticketTypeOf(t)}}
	if t.BaseID != nil {
		q.Set("base", *t.BaseID)
	}
	if t.Note != "" {
		q.Set("note", t.Note)
	}
	var run func(http.ResponseWriter, *http.Request)
	if t.DropID != nil {
		// Bound to a drop: it must still be that drop, live, under the ticket's name, and the member's
		// to manage. Otherwise the name now means something the ticket was not issued for.
		drop, err := h.Store.Drops().Get(ctx, *t.DropID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			h.release(r, t)
			writeErr(w, r, err)
			return
		}
		can := false
		if err == nil && drop.DeletedAt == nil && drop.ArchivedAt == nil && drop.ArchiveGeneration == t.ArchiveGeneration && drop.Slug == t.Slug {
			if can, err = access.CanEdit(ctx, h.Store.Grants(), *p, drop); err != nil {
				h.logger().Error("edit access could not be decided", "slug", drop.Slug, "error", err)
				h.release(r, t)
				writeErr(w, r, err)
				return
			}
		}
		if !can {
			h.refusedTicket(r, t, "drop changed")
			WriteProblem(w, r, http.StatusConflict, "Drop changed", "The drop this ticket was issued for was deleted, renamed or is no longer yours to edit. Ask for a new ticket.")
			return
		}
		// The upload goes to the drop read here, by id, not to whatever holds the name by then.
		run = func(w http.ResponseWriter, r *http.Request) { h.redeployDrop(w, r, drop) }
	} else {
		if _, err := h.Store.Drops().Reserved(ctx, t.Slug); err == nil {
			h.refusedTicket(r, t, "slug taken")
			WriteProblem(w, r, http.StatusConflict, "Slug taken", "Another drop took this name after the ticket was issued. Ask for a ticket for another name.")
			return
		} else if !errors.Is(err, store.ErrNotFound) {
			h.release(r, t)
			writeErr(w, r, err)
			return
		}
		q.Set("slug", t.Slug)
		if t.Retention != "" {
			q.Set("retention", t.Retention)
		}
		if t.Visibility != "" {
			q.Set("visibility", t.Visibility)
		}
		run = h.createDrop
	}
	r.URL.RawQuery = q.Encode()
	rec := &statusRecorder{ResponseWriter: w}
	run(rec, r)
	if rec.status == http.StatusAccepted {
		return
	}
	// A new drop's name taken by a racing upload after the check above is refused by createDrop with
	// the same 409, and spends the ticket the same way: no retry with it could succeed.
	if t.DropID == nil && rec.status == http.StatusConflict {
		if _, err := h.Store.Drops().Reserved(context.WithoutCancel(ctx), t.Slug); err == nil {
			h.refusedTicket(r, t, "slug taken")
			return
		}
	}
	h.release(r, t)
}

// refusedTicket logs a refusal that spends the ticket, for the audit trail: nothing else records it,
// since no drop event follows.
func (h *handlers) refusedTicket(r *http.Request, t *store.UploadTicket, reason string) {
	h.logger().Info("upload ticket refused", "reason", reason, "ticket", t.ID, "user", t.UserID, "slug", t.Slug,
		"ip", clientIP(r, h.TrustedProxies))
}

// release hands a ticket back after a refusal that created nothing. A failure is logged and
// otherwise ignored: the refusal the agent gets is still the right one, and the ticket expires.
func (h *handlers) release(r *http.Request, t *store.UploadTicket) {
	if err := h.Store.UploadTickets().Release(context.WithoutCancel(r.Context()), t.ID); err != nil {
		h.logger().Warn("upload ticket not released", "ticket", t.ID, "error", err)
	}
}

// statusRecorder remembers the status the inner handler answered with, so uploadWithTicket knows
// whether the upload was accepted. Unwrap keeps http.ResponseController working for the upload's
// read and write deadlines.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ticketTypeOf is the drop type a ticket's upload is made with.
func ticketTypeOf(t *store.UploadTicket) string {
	if t.Type == "" {
		return store.TypeSite
	}
	return t.Type
}
