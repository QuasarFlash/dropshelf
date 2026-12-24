package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The /admin routes are thin adapters over admin.Service (design 2026-09-25 section 6.1): they parse,
// ask the service and answer. The rules and the event lines are the service's, so the operator
// toolbox, which calls the same methods, cannot skip either.

// OwnerStatsRepr is what a member holds now: all drops, with separate live and archived bytes.
type OwnerStatsRepr struct {
	ArchivedDrops int   `json:"archivedDrops,omitempty"`
	ArchivedBytes int64 `json:"archivedBytes,omitempty"`
	Drops         int   `json:"drops"`
	LiveBytes     int64 `json:"liveBytes"`
}

type AdminUserRepr struct {
	ID          string         `json:"id"`
	Email       string         `json:"email"`
	Name        string         `json:"name"`
	Admin       bool           `json:"admin"`
	DisabledAt  *time.Time     `json:"disabledAt"`
	CreatedAt   time.Time      `json:"createdAt"`
	LastLoginAt time.Time      `json:"lastLoginAt"`
	Stats       OwnerStatsRepr `json:"stats"`
}

// SettingsRepr is what the admin Settings screen shows: the effective configuration with secrets
// redacted, the build, and the reaper's last run on the replica that answered. Nothing here needs a
// store table.
type SettingsRepr struct {
	Config        string     `json:"config"`
	Version       string     `json:"version"`
	ReaperLastRun *time.Time `json:"reaperLastRun"`
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !principal(r).Admin {
		WriteProblem(w, r, http.StatusForbidden, "Forbidden", "Only admins may do this.")
		return false
	}
	return true
}

func adminUserRepr(u *store.User, st store.OwnerStats) AdminUserRepr {
	return AdminUserRepr{ID: u.ID, Email: u.Email, Name: u.Name, Admin: u.IsAdmin, DisabledAt: u.DisabledAt,
		CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt,
		Stats: OwnerStatsRepr{Drops: st.Drops, LiveBytes: st.LiveBytes, ArchivedDrops: st.ArchivedDrops, ArchivedBytes: st.ArchivedBytes}}
}

// listUsers is every member with what they hold. Complete, not a page: an
// instance has as many members as an organisation, and the panel sorts and filters them itself.
func (h *handlers) listUsers(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	users, err := h.Store.Users().List(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	ids := make([]string, len(users))
	for i := range users {
		ids[i] = users[i].ID
	}
	stats, err := h.Store.Drops().OwnerStats(r.Context(), ids)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := PageRepr[AdminUserRepr]{Items: make([]AdminUserRepr, 0, len(users))}
	for i := range users {
		out.Items = append(out.Items, adminUserRepr(&users[i], stats[users[i].ID]))
	}
	writeJSON(w, http.StatusOK, out)
}

// patchUser disables or re-enables a user. Disabling is what makes a departed person's sessions and
// tokens stop working: the session authenticator re-reads the row, and the service's OnUserChange
// drops this replica's cached copy.
func (h *handlers) patchUser(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		Disabled *bool `json:"disabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Disabled == nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"disabled": true | false}.`)
		return
	}
	id := r.PathValue("id")
	a := h.actorOf(r)
	var u *store.User
	var err error
	if *body.Disabled {
		u, err = h.Admin.DisableUser(r.Context(), a, id)
	} else {
		u, err = h.Admin.EnableUser(r.Context(), a, id)
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	stats, err := h.Store.Drops().OwnerStats(r.Context(), []string{id})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, adminUserRepr(u, stats[id]))
}

// transferAll moves every live drop one member owns to another. Offboarding is the use.
func (h *handlers) transferAll(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.To == "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"to": "<user id>"}.`)
		return
	}
	moved, err := h.Admin.TransferAll(r.Context(), h.actorOf(r), r.PathValue("id"), body.To)
	if err != nil {
		// A transfer that stops halfway has still moved the drops before it, and each of those has
		// its event line; the answer is the error, and rerunning finishes the job.
		writeErr(w, r, err)
		return
	}
	if moved == nil {
		moved = []string{}
	}
	writeJSON(w, http.StatusOK, TransferResultRepr{Moved: moved})
}

// TransferResultRepr is the slugs a transferAllDrops moved, in the order it moved them.
type TransferResultRepr struct {
	Moved []string `json:"moved"`
}

// Separate paths keep older replicas from treating a confirmed dashboard action
// as a request to modify whichever drop now occupies the address.
func (h *handlers) adminDeleteDrop(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if d, ok := h.confirmedDrop(w, r, r.URL.Query().Get("revision")); ok {
		h.deleteConfirmed(w, r, d)
	}
}

func (h *handlers) setDropOwner(w http.ResponseWriter, r *http.Request) {
	h.transferTo(w, r, true)
}

func (h *handlers) setDropRetention(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		Retention string `json:"retention"`
		Revision  string `json:"revision"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Retention == "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", "Pass retention and the drop's revision.")
		return
	}
	d, ok := h.confirmedDrop(w, r, body.Revision)
	if !ok {
		return
	}
	policy, err := h.Retention.Parse(body.Retention)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	updated, err := h.Admin.SetRetentionConfirmed(r.Context(), h.actorOf(r), d, policy)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), updated))
}

func (h *handlers) transferDrop(w http.ResponseWriter, r *http.Request) {
	h.transferTo(w, r, false)
}

func (h *handlers) transferTo(w http.ResponseWriter, r *http.Request, confirmed bool) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		Email    string `json:"email"`
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Email == "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"email": "colleague@example.com"}.`)
		return
	}
	to, err := h.Store.Users().GetByEmail(r.Context(), body.Email)
	if errors.Is(err, store.ErrNotFound) {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "No member has that address.")
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	// The service tells the drop host's cache itself, so there is no h.changed here.
	var drop *store.Drop
	if confirmed {
		expected, ok := h.confirmedDrop(w, r, body.Revision)
		if !ok {
			return
		}
		drop, err = h.Admin.TransferConfirmed(r.Context(), h.actorOf(r), expected, to.ID)
	} else {
		drop, err = h.Admin.TransferDrop(r.Context(), h.actorOf(r), r.PathValue("slug"), to.ID)
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), drop))
}

// revokeMemberToken revokes any member's token, which deleteToken cannot: that one is scoped to the
// caller. It is the route under the toolbox's tokens revoke, through the same service method, so a
// leaked token can be stopped from either surface and both write the same event line.
func (h *handlers) revokeMemberToken(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := h.Admin.RevokeToken(r.Context(), h.actorOf(r), r.PathValue("id")); err != nil {
		writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listAdminDrops is every undeleted drop with the panel's filters. Values use the configuration's
// vocabulary: expiring=7d, larger=100MB.
func (h *handlers) listAdminDrops(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	opts, ok := pageOptions(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	opts.Query = q.Get("q")
	opts.Types = typesQuery(q)
	now := h.Now()
	opts.ActiveAt = &now
	opts.State = q.Get("state")
	switch opts.State {
	case "":
		opts.State = store.StateAll
	case store.StateAll, store.StateArchived, store.StateOnline, store.StateUnpublished:
	default:
		WriteProblem(w, r, http.StatusBadRequest, "Invalid state", "Use all, online, unpublished or archived.")
		return
	}
	opts.WithStateCounts = true
	opts.OwnerID = q.Get("owner")
	if v := q.Get("expiring"); v != "" {
		var d config.Duration
		if err := d.UnmarshalText([]byte(v)); err != nil || d.D() <= 0 {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid expiring", "expiring is a duration such as 7d.")
			return
		}
		cut := h.Now().Add(d.D())
		opts.ExpiringBefore = &cut
	}
	if v := q.Get("larger"); v != "" {
		var b config.Bytes
		if err := b.UnmarshalText([]byte(v)); err != nil || b <= 0 {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid larger", "larger is a size such as 100MB.")
			return
		}
		opts.MinLiveBytes = int64(b)
	}
	page, err := h.Store.Drops().ListAll(r.Context(), opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, PageRepr[DropRepr]{Items: h.repr(r).drops(r.Context(), page.Items), NextCursor: page.NextCursor, StateCounts: page.StateCounts})
}

// settings answers what the wiring says this replica runs with. A Deps without the callback, which
// only a test builds, answers the empty settings rather than failing.
func (h *handlers) settings(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Settings == nil {
		writeJSON(w, http.StatusOK, SettingsRepr{})
		return
	}
	writeJSON(w, http.StatusOK, h.Settings())
}
