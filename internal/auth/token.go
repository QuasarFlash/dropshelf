package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// TokenPrefix marks every personal access token so secret scanners can recognise one.
const TokenPrefix = "odp_"

// touchInterval bounds how often a token's last_used_at is written.
const touchInterval = time.Minute

// NewToken mints a plaintext token with 32 random bytes, the hex SHA-256 the store keeps, and the
// eight-character prefix the dashboard shows.
func NewToken() (plaintext, hash, prefix string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", err
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	plaintext = TokenPrefix + body
	return plaintext, HashToken(plaintext), body[:8], nil
}

// HashToken is the storage form. SHA-256 is enough because the input is 256 random bits, not a password.
func HashToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// TokenAuth authenticates a bearer token against api_tokens (spec 9.3). The lookup is by hash, expired
// tokens and disabled users are refused, and last_used_at is written at most once a minute per token.
type TokenAuth struct {
	Store store.Store
	Now   func() time.Time
	Log   *slog.Logger

	mu sync.Mutex
	// touched records writes that succeeded, and inflight the one attempt allowed to be running per
	// token. Keeping them apart is what lets a failed write be retried by the next request instead of
	// being throttled out for a minute on the strength of an attempt that lost the data. See touch.
	touched  map[string]time.Time
	inflight map[string]struct{}
}

// bearer returns the credential after the Bearer scheme. It defers to HasBearer for the scheme itself,
// so what routes a request to this authenticator and what this authenticator then reads cannot drift.
func bearer(r *http.Request) (string, bool) {
	if !HasBearer(r) {
		return "", false
	}
	// HasBearer matched a 7-character prefix, so the slice below is in range.
	return strings.TrimSpace(r.Header.Get("Authorization")[7:]), true
}

func (t *TokenAuth) Authenticate(r *http.Request) (*Principal, error) {
	plain, ok := bearer(r)
	if !ok || !strings.HasPrefix(plain, TokenPrefix) {
		return nil, ErrUnauthenticated
	}
	tok, err := t.Store.Tokens().IdentityByHash(r.Context(), HashToken(plain))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		return nil, ErrUnauthenticated
	}
	now := t.Now()
	if !now.Before(tok.ExpiresAt) {
		return nil, ErrUnauthenticated
	}
	t.touch(r, tok.TokenID, now)
	p := &Principal{UserID: tok.UserID, Email: tok.Email, Name: tok.Name, Admin: tok.IsAdmin, Kind: KindToken}
	if tok.GrantID != nil {
		p.GrantID = *tok.GrantID
	} else {
		p.TokenID = tok.TokenID
	}
	return p, nil
}

// touch writes last_used_at when a minute has passed since this process last wrote it successfully.
// The write is bookkeeping and never an authorization decision: the token was valid, so the request
// goes through whatever happens here. A failure is logged and leaves the throttle where it was, so the
// next request retries rather than dropping a minute of usage data on the strength of a write that
// never landed. The in-flight marker still keeps concurrent requests for one token to a single write.
func (t *TokenAuth) touch(r *http.Request, id string, now time.Time) {
	t.mu.Lock()
	if t.touched == nil {
		t.touched = map[string]time.Time{}
	}
	if t.inflight == nil {
		t.inflight = map[string]struct{}{}
	}
	// An OAuth access token is replaced every hour, so a map that only ever grew would gain an entry
	// per signed-in client per hour for the life of the process. An entry older than the interval
	// throttles nothing any more, so it is dropped whenever a new one is about to be added.
	if _, seen := t.touched[id]; !seen {
		for other, at := range t.touched {
			if now.Sub(at) >= touchInterval {
				delete(t.touched, other)
			}
		}
	}
	last, seen := t.touched[id]
	_, busy := t.inflight[id]
	if busy || (seen && now.Sub(last) < touchInterval) {
		t.mu.Unlock()
		return
	}
	t.inflight[id] = struct{}{}
	t.mu.Unlock()
	// The in-flight marker is cleared in a defer, not after the write. obs.Recover recovers a panic
	// per request, so the process survives one from inside TouchUsed, and a marker left behind would
	// throttle this token's last_used_at writes for the life of the process rather than for a minute.
	// Moving the throttle stays below, where a panic cannot reach it: a write that never returned has
	// landed nothing, so the next request has to retry rather than find the throttle already moved.
	defer func() {
		t.mu.Lock()
		delete(t.inflight, id)
		t.mu.Unlock()
	}()

	err := t.Store.Tokens().TouchUsed(r.Context(), id, now)
	if err != nil {
		logOr(t.Log).Log(r.Context(), LogLevelFor(err), "token last_used_at write failed", "token_id", id, "error", err)
		return
	}
	t.mu.Lock()
	t.touched[id] = now
	t.mu.Unlock()
}
