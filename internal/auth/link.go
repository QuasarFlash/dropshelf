package auth

import (
	"bytes"
	"errors"
	"net/http"

	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// linkPath is where a browser link is opened. internal/api builds links to it as BrowserLinkPath.
const linkPath = "/auth/link"

// linkGone is the one sentence a link that cannot open shows. It does not say why: a stranger holding
// someone else's spent link learns nothing from it.
const linkGone = "This link has been used or has expired. Ask for a new one."

// linkSpent answers a failure after the link was spent: trying it again can only fail, so it says what
// will work.
const linkSpent = "The link could not be opened, and it cannot be used again. Ask for a new one."

// openLink spends a browser link and signs this browser in to the link's one drop (design 2026-11-29).
// The code is spent before anything else is checked, so a link that fails for any reason is gone. The
// visitor cookie is never read, replaced or cleared here: a browser already signed in stays signed in
// as it was.
func (l *Login) openLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// A GET pattern also matches HEAD, which is what a link checker or curl -I sends. Answering it
	// would spend the link the agent is about to open.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Open this link in a browser.", http.StatusMethodNotAllowed)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" || l.LinkSessionTTL <= 0 || l.Codec == nil {
		l.linkGone(w)
		return
	}
	ctx := r.Context()
	now := l.Now()
	link, err := l.Store.BrowserLinks().Redeem(ctx, HashToken(code), now)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			l.Log.Error("browser link: redeem", "error", err)
			http.Error(w, "The link could not be opened. Try again in a moment.", http.StatusServiceUnavailable)
			return
		}
		l.linkGone(w)
		return
	}
	// The member is read from the store, not a cache: a link opens once, and a member disabled or
	// signed out everywhere since the link was made does not get a session from it.
	u, err := l.Store.Users().Get(ctx, link.UserID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		l.Log.Error("browser link: read user", "user_id", link.UserID, "error", err)
		http.Error(w, linkSpent, http.StatusServiceUnavailable)
		return
	}
	// Whole timestamps, not SignedOut's seconds: a link made just after a sign-out in the same second
	// is the member's new act and opens.
	if err != nil || u.DisabledAt != nil || (u.SessionsValidAfter != nil && !link.CreatedAt.After(*u.SessionsValidAfter)) {
		l.linkGone(w)
		return
	}
	drop, err := l.Store.Drops().Get(ctx, link.DropID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		l.Log.Error("browser link: read drop", "drop_id", link.DropID, "error", err)
		http.Error(w, linkSpent, http.StatusServiceUnavailable)
		return
	}
	if err != nil || drop.DeletedAt != nil || drop.ArchivedAt != nil || drop.ArchiveGeneration != link.ArchiveGeneration {
		l.linkGone(w)
		return
	}
	target := l.DropURL(drop.Slug)
	if link.Version != nil {
		if target = slug.PreviewURL(l.PreviewURL(drop.Slug, *link.Version), *link.Version, drop.ArchiveGeneration); target == "" {
			l.linkGone(w)
			return
		}
	}
	// Dated as a sign-in is, so a session opened in a sign-out's own second is not taken for one the
	// sign-out ended.
	claims := LinkClaims{UserID: u.ID, DropID: drop.ID, ArchiveGeneration: drop.ArchiveGeneration, IssuedAt: issueSecond(now, u), ExpiresAt: now.Add(l.LinkSessionTTL).Unix()}
	sealed, err := l.Codec.Seal(CookieLink, claims)
	if err != nil {
		l.Log.Error("browser link: seal cookie", "error", err)
		http.Error(w, linkSpent, http.StatusServiceUnavailable)
		return
	}
	l.Codec.Set(w, CookieLink, sealed, l.LinkSessionTTL)
	details := map[string]any{"link": link.ID, "type": drop.Type}
	if link.Version != nil {
		details["version"] = *link.Version
	}
	obs.LogEvent(l.Log, obs.Event{Name: "drop.link.open", ActorKind: obs.ActorUser, ActorID: u.ID, Source: obs.SourceWeb,
		TargetKind: "drop", Target: drop.Slug, RequestID: obs.RequestIDFrom(ctx), UserAgent: r.UserAgent(), Details: details})
	http.Redirect(w, r, target+link.Path, http.StatusSeeOther)
}

// linkGone answers a link that cannot open with its page, 410 because the link is never coming back.
func (l *Login) linkGone(w http.ResponseWriter) {
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, "link.html", deniedDataFor(linkGone, l.PublicBaseURL)); err != nil {
		l.Log.Error("browser link: render page", "error", err)
		deniedHeaders(w, "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(linkGone + "\n"))
		return
	}
	deniedHeaders(w, "text/html; charset=utf-8")
	w.WriteHeader(http.StatusGone)
	if _, err := w.Write(buf.Bytes()); err != nil {
		l.Log.Warn("browser link: write page", "error", err)
	}
}
