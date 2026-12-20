package serve

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Asks is how the no-access page asks a drop's owner for access on a member's behalf, and learns
// whether that member's ask already stands (design 2026-12-06). Who may ask is the drop host's to
// decide; this only reads and writes the owner's bell.
type Asks interface {
	Asked(ctx context.Context, drop *store.Drop, userID string) (bool, error)
	Ask(ctx context.Context, drop *store.Drop, userID string) error
}

// StoreAsks is Asks over the store, on the rule in internal/access.
type StoreAsks struct {
	st  store.Store
	now func() time.Time
}

func NewStoreAsks(st store.Store, now func() time.Time) *StoreAsks {
	return &StoreAsks{st: st, now: now}
}

func (a *StoreAsks) Asked(ctx context.Context, drop *store.Drop, userID string) (bool, error) {
	return access.Asked(ctx, a.st.Notifications(), drop, userID, a.now())
}

// Ask reads the drop again first: the slug cache on this replica may still hold a row another
// replica has changed, and the line has to go to the owner the drop has now. A drop that is no longer
// restricted and live gets no line, and the visitor is sent back to its page as usual.
func (a *StoreAsks) Ask(ctx context.Context, drop *store.Drop, userID string) error {
	now := a.now()
	fresh, err := a.st.Drops().Get(ctx, drop.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if fresh.Visibility != store.VisibilityRestricted || fresh.DeletedAt != nil || fresh.ArchivedAt != nil || (fresh.ExpiresAt != nil && !fresh.ExpiresAt.After(now)) {
		return nil
	}
	_, err = access.Ask(ctx, a.st.Notifications(), fresh, userID, now)
	return err
}

// SetAsks turns the ask on. With none set, the no-access page has no button and AccessRequestPath
// answers what any other platform path answers.
func (h *Handler) SetAsks(a Asks) { h.asks = a }

// mayAsk is who the button is for: a person signed in to the browser (not an agent's token, not a
// browser link's session), on a restricted drop that is still live. A private drop is answered as
// unknown before this is asked, and an owner or an admin never reaches the no-access page.
func (h *Handler) mayAsk(p *auth.Principal, drop *store.Drop, now time.Time) bool {
	return h.asks != nil && isPerson(p) && drop.Visibility == store.VisibilityRestricted && drop.DeletedAt == nil && drop.ArchivedAt == nil &&
		(drop.ExpiresAt == nil || drop.ExpiresAt.After(now))
}

// isPerson reports whether the visitor is a member signed in to the browser, not an agent's token
// and not a browser link's session for one drop.
func isPerson(p *auth.Principal) bool {
	return p != nil && p.UserID != "" && p.Kind == auth.KindSession && p.DropID == ""
}

// fromOwnPage reports whether a post came from a page on the drop's own origin. At least one of the
// two signals a browser sends must be there, and every one that is there must say so. This is
// stricter than the platform routes' check, which lets a request with neither through and leans on
// a JSON content type that a form does not have; and SameSite does not help, because the visitor
// cookie is scoped to the base domain, so every other drop on the instance is the same site.
func (h *Handler) fromOwnPage(r *http.Request) bool {
	origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	if origin == "" && site == "" {
		return false
	}
	if origin != "" && !strings.EqualFold(origin, h.scheme+"://"+r.Host) {
		return false
	}
	return site == "" || site == "same-origin"
}

// answerAsk handles AccessRequestPath, and reports whether it wrote the answer. It runs once the
// visitor and the drop are known and the view has been decided, before any refusal is written:
//
//   - a person who may view the drop is sent to it, since an owner who was quick has nothing left
//     to answer;
//   - a visitor who may ask is sent back to the page on GET, which is where a sign-in that expired
//     mid-click returns to, and on POST from the drop's own page the ask is made first;
//   - everyone else, and every other method, gets what the path answered before this route existed.
func (h *Handler) answerAsk(w http.ResponseWriter, r *http.Request, p *auth.Principal, drop *store.Drop, visible bool, now time.Time) bool {
	if h.asks == nil || (r.Method != http.MethodGet && r.Method != http.MethodPost) {
		return false
	}
	switch {
	case visible && isPerson(p):
	case visible, !h.mayAsk(p, drop, now):
		return false
	case r.Method == http.MethodPost:
		if !h.fromOwnPage(r) {
			WriteProblem(w, r, http.StatusForbidden, "Cross-origin request rejected", "Ask from the drop's own page.")
			return true
		}
		if err := h.asks.Ask(r.Context(), drop, p.UserID); err != nil {
			h.log.Error("an ask for access could not be written", "slug", drop.Slug, "user", p.UserID, "error", err)
			h.unavailable(w)
			return true
		}
	}
	w.Header().Set("Referrer-Policy", referrerPolicy)
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return true
}
