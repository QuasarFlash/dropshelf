// Package auth holds the request principal, the authenticator contract, the none driver and CSRF middleware.
package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
)

// logOr is the logger to report an operational failure through. An authenticator with no logger of its
// own still reports one rather than dropping it, because a swallowed store failure at this boundary is
// indistinguishable from a rejected credential.
func logOr(l *slog.Logger) *slog.Logger {
	if l == nil {
		return slog.Default()
	}
	return l
}

// LogLevelFor is the level an operational failure at an authentication boundary is reported at. A
// context.Canceled reaches these paths through the same branch as a store that is genuinely down,
// and the handling is the same either way (refuse the request, keep the credential), but the cause
// is usually a client that went away mid-request. Reporting each of those at error level buries the
// failures an operator has to act on, so cancellation is debug and everything else is an error.
//
// It is exported because the drop host's visitor authenticator, in internal/serve, makes the same
// call on the same kind of failure and the two must not drift.
func LogLevelFor(err error) slog.Level {
	if errors.Is(err, context.Canceled) {
		return slog.LevelDebug
	}
	return slog.LevelError
}

type Kind string

const (
	KindSession Kind = "session"
	KindToken   Kind = "token"
	KindNone    Kind = "none"
)

// Principal is the authenticated caller for one request.
type Principal struct {
	UserID string
	Email  string
	Name   string
	Admin  bool
	Kind   Kind
	// GrantID is the OAuth sign-in an access token belongs to, and empty for a personal token or a
	// session. A comment written through it names that sign-in's client (design 2026-10-24 5.5).
	GrantID string
	// TokenID is the personal token a request came with, and empty for an OAuth token or a session.
	// What the token asks for that should end with it, such as a browser link, records it.
	TokenID string
	// DropID is the one drop a browser link's session is good for (design 2026-11-29), and empty for
	// every other principal.
	DropID            string
	ArchiveGeneration int64 // The scoped session belongs to this generation of the drop.
}

type ctxKey struct{}

// WithPrincipal returns a context carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the principal stored by WithPrincipal, if any.
func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(*Principal)
	return p, ok && p != nil
}

// ErrUnauthenticated means no valid credential was presented.
var ErrUnauthenticated = errors.New("auth: unauthenticated")

// Authenticator resolves a request to a principal.
type Authenticator interface {
	Authenticate(r *http.Request) (*Principal, error)
}

// HasBearer reports whether the request carries an Authorization: Bearer header.
// The scheme is matched case-insensitively, as RFC 9110 requires.
func HasBearer(r *http.Request) bool {
	return strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ")
}
