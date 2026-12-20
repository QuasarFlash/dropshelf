package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"
)

// CookieVisitor is spec 9.2 step 1. The visitor cookie is checked against the user row on every
// request, through the 30-second cache StoreAccess keeps, so a sign-out or a disable cuts drops off
// within that window (site database design, section 3.2); past half the cookie's TTL the row is read
// fresh and the cookie re-issued. A bearer token is accepted too, for scripts and agents.
//
// It has no logger. An operational failure here is reported by returning it: Handler.ServeHTTP, the
// one caller, logs it at auth.LogLevelFor's level before answering 503, and a line here as well
// would make an outage two entries per request at two different levels. The wrapped error below
// carries the user id the boundary cannot know on its own.
type CookieVisitor struct {
	Codec         *auth.Codec
	Bearer        auth.Authenticator
	Users         UserGate
	TTL           time.Duration
	PublicBaseURL string
	Now           func() time.Time
	// Links is whether the instance serves browser links (auth.browserLinks). Off, a link's cookie is
	// no credential, so switching the feature off ends the sessions already open.
	Links bool
}

func (v *CookieVisitor) Authenticate(w http.ResponseWriter, r *http.Request) (*auth.Principal, error) {
	if auth.HasBearer(r) {
		return v.Bearer.Authenticate(r)
	}
	p, err := v.visitorCookie(w, r)
	if !errors.Is(err, auth.ErrUnauthenticated) {
		return p, err
	}
	// A browser with no good sign-in may still hold a browser link's session (design 2026-11-29). It
	// is tried only now, so a real sign-in always wins and a link never narrows one.
	return v.linkCookie(w, r)
}

// visitorCookie authenticates the visitor cookie a sign-in set, renewing it past half its life.
func (v *CookieVisitor) visitorCookie(w http.ResponseWriter, r *http.Request) (*auth.Principal, error) {
	var c auth.SessionClaims
	if err := v.Codec.Read(r, auth.CookieVisitor, &c); err != nil {
		return nil, auth.ErrUnauthenticated
	}
	now := v.Now()
	if now.Unix() >= c.ExpiresAt {
		return nil, auth.ErrUnauthenticated
	}
	// A cookie due for renewal is checked against the row as it is now rather than as cached: the
	// renewal stamps a fresh IssuedAt, and one minted off a row that has not yet seen a sign-out would
	// fall after it and outlive it. That is one uncached read per member per half TTL.
	renew := c.NeedsRenewal(now, v.TTL)
	read := v.Users.UserState
	if renew {
		read = v.Users.FreshUserState
	}
	st, err := read(r.Context(), c.UserID)
	if err != nil {
		// The store did not answer, which says nothing about this visitor. Clearing the cookie here
		// would sign every visitor out over a database blip or a cancelled request, so the credential
		// is left alone and the next request tries again. The request in hand is still refused, and
		// the failure is reported as itself rather than as a revoked visitor: the caller distinguishes
		// the two, logs this one and answers 503.
		return nil, fmt.Errorf("serve: read visitor user %s: %w", c.UserID, err)
	}
	if st.Missing || st.Disabled || auth.SignedOut(c.IssuedAt, st.SessionsValidAfter) {
		// Genuinely gone, disabled or signed out: the definitive answer, so the cookie goes too.
		v.Codec.Clear(w, auth.CookieVisitor)
		return nil, auth.ErrUnauthenticated
	}
	if renew {
		fresh := auth.SessionClaims{UserID: c.UserID, IssuedAt: now.Unix(), ExpiresAt: now.Add(v.TTL).Unix()}
		// A seal that fails leaves the old cookie in place and the request authenticated: the row was
		// read and the user is good. The next request is still past half the TTL and tries again.
		if sealed, err := v.Codec.Seal(auth.CookieVisitor, fresh); err == nil {
			v.Codec.Set(w, auth.CookieVisitor, sealed, v.TTL)
		}
	}
	return &auth.Principal{UserID: c.UserID, Kind: auth.KindSession}, nil
}

// linkCookie authenticates a browser link's session: the member, on the one drop the cookie names,
// which the handler holds it to once the drop is resolved. It is never renewed. A store that does not
// answer is reported as itself, as for the visitor cookie, and the cookie is left alone.
func (v *CookieVisitor) linkCookie(w http.ResponseWriter, r *http.Request) (*auth.Principal, error) {
	var c auth.LinkClaims
	if !v.Links || v.Codec.Read(r, auth.CookieLink, &c) != nil || c.DropID == "" {
		return nil, auth.ErrUnauthenticated
	}
	if v.Now().Unix() >= c.ExpiresAt {
		return nil, auth.ErrUnauthenticated
	}
	st, err := v.Users.UserState(r.Context(), c.UserID)
	if err != nil {
		return nil, fmt.Errorf("serve: read link user %s: %w", c.UserID, err)
	}
	if st.Missing || st.Disabled || auth.SignedOut(c.IssuedAt, st.SessionsValidAfter) {
		v.Codec.Clear(w, auth.CookieLink)
		return nil, auth.ErrUnauthenticated
	}
	return &auth.Principal{UserID: c.UserID, Kind: auth.KindSession, DropID: c.DropID, ArchiveGeneration: c.ArchiveGeneration}, nil
}

// isNavigation follows the rule in spec 9.2: fetch metadata when the browser sends it, else an Accept
// header that names an HTML document. Everything else is a subresource, for which a redirect to a
// login page is useless.
func isNavigation(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Challenge sends a navigation to the login page with the full URL to come back to, and answers a
// subresource with 401 and a short JSON body naming the login URL. The body is not problem+json: this
// is a drop host, and a script that meets it wants a login URL it can act on.
func (v *CookieVisitor) Challenge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Both branches write a body of their own from a drop host's origin, so both carry the same ban on
	// sniffing as every other body handler.go serves.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	login := v.PublicBaseURL + "/auth/login"
	if isNavigation(r) {
		scheme := "https"
		if u, err := url.Parse(v.PublicBaseURL); err == nil && u.Scheme != "" {
			scheme = u.Scheme
		}
		returnTo := scheme + "://" + r.Host + r.URL.RequestURI()
		http.Redirect(w, r, login+"?return_to="+url.QueryEscape(returnTo), http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized", "login": login})
}

// StreamCheck re-decides an open stream's credential on a heartbeat (design section 8.6, step 1),
// from the request that opened it: a token through its repository, a cookie against its expiry, the
// user row and the sign-out rule, the same auth.SignedOut Authenticate applies. A cookie past half
// its TTL is StreamRenew: the stream cannot set a cookie, so it closes without a reset and the
// reconnect renews. The row is the cached one, which is the thirty-second bound the design states.
//
// A stream opened on a browser link's session is held to that link, and one opened on a sign-in to the
// visitor cookie: a browser can carry both, and another member's link for another drop must never
// carry on a stream whose own member has been signed out.
func (v *CookieVisitor) StreamCheck(ctx context.Context, r *http.Request, opened *auth.Principal, now time.Time) StreamVerdict {
	if auth.HasBearer(r) {
		_, err := v.Bearer.Authenticate(r.WithContext(ctx))
		switch {
		case err == nil:
			return StreamKeep
		case errors.Is(err, auth.ErrUnauthenticated):
			return StreamRefuse
		default:
			return StreamUnavailable
		}
	}
	if opened != nil && opened.DropID != "" {
		return v.streamLink(ctx, r, opened, now)
	}
	return v.streamVisitor(ctx, r, now)
}

func (v *CookieVisitor) streamVisitor(ctx context.Context, r *http.Request, now time.Time) StreamVerdict {
	var c auth.SessionClaims
	if v.Codec.Read(r, auth.CookieVisitor, &c) != nil || now.Unix() >= c.ExpiresAt {
		return StreamRefuse
	}
	st, err := v.Users.UserState(ctx, c.UserID)
	if err != nil {
		return StreamUnavailable
	}
	if st.Missing || st.Disabled || auth.SignedOut(c.IssuedAt, st.SessionsValidAfter) {
		return StreamRefuse
	}
	if c.NeedsRenewal(now, v.TTL) {
		return StreamRenew
	}
	return StreamKeep
}

// streamLink is a stream opened on a browser link's session: kept until the cookie ends, never
// renewed, since a link's session has nothing to renew to.
func (v *CookieVisitor) streamLink(ctx context.Context, r *http.Request, opened *auth.Principal, now time.Time) StreamVerdict {
	var c auth.LinkClaims
	if !v.Links || v.Codec.Read(r, auth.CookieLink, &c) != nil || c.DropID != opened.DropID || c.ArchiveGeneration != opened.ArchiveGeneration || c.UserID != opened.UserID || now.Unix() >= c.ExpiresAt {
		return StreamRefuse
	}
	st, err := v.Users.UserState(ctx, c.UserID)
	if err != nil {
		return StreamUnavailable
	}
	if st.Missing || st.Disabled || auth.SignedOut(c.IssuedAt, st.SessionsValidAfter) {
		return StreamRefuse
	}
	return StreamKeep
}
