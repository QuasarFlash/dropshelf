package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/store"
)

// GrantRepr is one person a drop is shared with, as a viewer or an editor (design 2026-10-04 section
// 9). User is nil until the address has logged in.
type GrantRepr struct {
	Email   string     `json:"email"`
	Role    string     `json:"role"`
	User    *OwnerRepr `json:"user"`
	AddedAt time.Time  `json:"addedAt"`
}

func (b *reprBuilder) grant(ctx context.Context, g *store.Grant) GrantRepr {
	r := GrantRepr{Email: g.Email, Role: g.Role, AddedAt: g.AddedAt}
	if g.UserID != nil {
		u := b.owner(ctx, *g.UserID)
		r.User = &u
	}
	return r
}

func (h *handlers) listPeople(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.administeredDrop(w, r)
	if !ok {
		return
	}
	grants, err := h.Store.Grants().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	b := h.repr(r)
	out := PageRepr[GrantRepr]{Items: make([]GrantRepr, 0, len(grants))}
	for i := range grants {
		out.Items = append(out.Items, b.grant(r.Context(), &grants[i]))
	}
	writeJSON(w, http.StatusOK, out)
}

// findGrant is the drop's grant for a canonical address, or nil.
func findGrant(grants []store.Grant, canonical string) *store.Grant {
	for i := range grants {
		if grants[i].Email == canonical {
			return &grants[i]
		}
	}
	return nil
}

// addPerson shares the drop with an address, or changes the role of one already added: one
// idempotent call, so there is no PATCH (design 2026-10-04 section 9). The address does not have to
// belong to anyone yet: the grant resolves at that person's first login (design 2026-09-14 section
// 5.2). The shape check is mail.ParseAddress, so a typo without an @ is refused here rather than
// stored as an invitation nobody can ever redeem.
//
// A role left out keeps an existing person's role and makes a new one a viewer, so re-adding an
// editor without naming a role never demotes them. A new address is 201, an existing one 200, and
// only a change of role is an event.
func (h *handlers) addPerson(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.administeredDrop(w, r)
	if !ok {
		return
	}
	var body struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"email": "colleague@example.com", "role": "viewer" | "editor"}.`)
		return
	}
	if body.Role != "" && !store.ValidRole(body.Role) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid role", "role must be viewer or editor.")
		return
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(body.Email))
	if err != nil || addr.Name != "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid email", "email must be a bare address such as colleague@example.com.")
		return
	}
	canonical := store.CanonicalEmail(addr.Address)
	existing, err := h.Store.Grants().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	prev := findGrant(existing, canonical)
	// The cap counts people, so changing the role of someone already added is never refused by it. A
	// count read before the write lets two concurrent adds both pass at 199; the cap is a guard against
	// a script, not an entitlement, so one over is acceptable.
	if prev == nil && len(existing) >= store.MaxGrantsPerDrop {
		WriteProblem(w, r, http.StatusConflict, "Too many people", fmt.Sprintf("A drop can be shared with at most %d people. Remove someone first.", store.MaxGrantsPerDrop))
		return
	}
	g := &store.Grant{DropID: drop.ID, Email: addr.Address, Role: body.Role, AddedBy: principal(r).UserID, AddedAt: h.Now()}
	if err := h.activeWrite(r, drop, func(tx store.Store) error { return tx.Grants().Add(r.Context(), g) }); err != nil {
		writeErr(w, r, err)
		return
	}
	// Re-read for the answer: Add resolved the user id and the role in the store and left g alone.
	grants, err := h.Store.Grants().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	row := findGrant(grants, canonical)
	if row == nil {
		writeErr(w, r, store.ErrNotFound)
		return
	}
	status := http.StatusOK
	switch {
	case prev == nil:
		status = http.StatusCreated
		h.event(r, "grant.add", "grant", canonical, map[string]any{"drop": drop.Slug, "role": row.Role})
		h.tellAdded(r, drop, row)
	case prev.Role != row.Role:
		h.event(r, "grant.update", "grant", canonical, map[string]any{"drop": drop.Slug, "from": prev.Role, "to": row.Role})
	}
	writeJSON(w, status, h.repr(r).grant(r.Context(), row))
}

// tellAdded puts a line in the bell of the person just added, and marks their asks for the drop
// answered (design 2026-12-06). An address that belongs to nobody yet tells nobody. The person is
// added whether or not the line could be written: it is a courtesy, so a failure is logged and the
// answer stands.
func (h *handlers) tellAdded(r *http.Request, drop *store.Drop, row *store.Grant) {
	if row.UserID == nil {
		return
	}
	if err := access.NotifyAdded(r.Context(), h.Store.Notifications(), drop, *row.UserID, principal(r).UserID, h.Now()); err != nil {
		h.logger().Error("the added person could not be told", "drop", drop.Slug, "user", *row.UserID, "error", err)
	}
}

// removePerson withdraws one address, and one only: Remove is keyed by drop and email, so a caller
// cannot empty a drop's list through this route.
func (h *handlers) removePerson(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.administeredDrop(w, r)
	if !ok {
		return
	}
	canonical := store.CanonicalEmail(r.PathValue("email"))
	existing, err := h.Store.Grants().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	role := ""
	if g := findGrant(existing, canonical); g != nil {
		role = g.Role
	}
	if err := h.activeWrite(r, drop, func(tx store.Store) error { return tx.Grants().Remove(r.Context(), drop.ID, r.PathValue("email")) }); err != nil {
		writeErr(w, r, err)
		return
	}
	// Canonical, as Remove matched it, so the add and the remove of one address name the same target.
	h.event(r, "grant.remove", "grant", canonical, map[string]any{"drop": drop.Slug, "role": role})
	w.WriteHeader(http.StatusNoContent)
}
