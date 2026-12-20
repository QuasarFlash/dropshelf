package auth

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func TestNewTokenShape(t *testing.T) {
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(plain, "odp_"))
	require.Len(t, plain, 4+43, "odp_ plus 32 random bytes in base64url")
	require.Equal(t, HashToken(plain), hash)
	require.Len(t, hash, 64)
	require.Equal(t, plain[4:12], prefix)
	other, _, _, err := NewToken()
	require.NoError(t, err)
	require.NotEqual(t, plain, other)
}

func TestTokenAuth(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	u := &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}
	require.NoError(t, st.Users().Create(ctx, u))
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T1", UserID: "U", Name: "ci", TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))
	now := T0
	a := &TokenAuth{Store: st, Now: func() time.Time { return now }}

	req := func(authz string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		if authz != "" {
			r.Header.Set("Authorization", authz)
		}
		rr := httptest.NewRecorder()
		p, err := a.Authenticate(r)
		if err != nil {
			rr.WriteHeader(401)
			return rr
		}
		rr.Header().Set("X-User", p.UserID)
		rr.Header().Set("X-Kind", string(p.Kind))
		rr.WriteHeader(200)
		return rr
	}
	rr := req("Bearer " + plain)
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "U", rr.Header().Get("X-User"))
	require.Equal(t, string(KindToken), rr.Header().Get("X-Kind"))
	require.Equal(t, 200, req("bearer "+plain).Code, "scheme is case-insensitive")
	require.Equal(t, 401, req("").Code)
	require.Equal(t, 401, req("Bearer odp_wrong").Code)
	require.Equal(t, 401, req("Bearer notatoken").Code)

	// The odp_ prefix is the contract and is checked before the store is touched, so a row whose hash
	// matches a credential without the prefix still does not authenticate.
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T2", UserID: "U", Name: "unprefixed", TokenHash: HashToken("notatoken"), Prefix: "notatoke", ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))
	require.Equal(t, 401, req("Bearer notatoken").Code, "not an odp_ credential")

	// last_used_at is written once, then not again within a minute.
	tok, err := st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, tok.LastUsedAt)
	first := *tok.LastUsedAt
	now = now.Add(30 * time.Second)
	require.Equal(t, 200, req("Bearer "+plain).Code)
	tok, err = st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, tok.LastUsedAt.Equal(first), "not touched within a minute")
	now = now.Add(31 * time.Second)
	require.Equal(t, 200, req("Bearer "+plain).Code)
	tok, err = st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.True(t, tok.LastUsedAt.After(first), "touched after a minute")

	// Expired and disabled both fail closed.
	now = T0.Add(2 * time.Hour)
	require.Equal(t, 401, req("Bearer "+plain).Code, "expired")
	now = T0
	require.Equal(t, 200, req("Bearer "+plain).Code, "and it is the clock, not the token, that expired it")
	dis := T0
	require.NoError(t, st.Users().SetDisabled(ctx, u.ID, &dis))
	disabled, err := st.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, disabled.DisabledAt, "the row really says disabled")
	require.Equal(t, 401, req("Bearer "+plain).Code, "disabled user")
}

func TestTokenAuthReadsTheCurrentOwnerOnEveryRequest(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	user := &store.User{ID: "owner", Email: "old@example.com", Name: "Old", IsAdmin: true, CreatedAt: T0, LastLoginAt: T0}
	require.NoError(t, st.Users().Create(ctx, user))
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{
		ID: "personal", UserID: user.ID, TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0,
	}))
	a := &TokenAuth{Store: st, Now: func() time.Time { return T0 }}
	request := func() (*Principal, error) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		return a.Authenticate(r)
	}
	want := Principal{UserID: "owner", Email: "old@example.com", Name: "Old", Admin: true, Kind: KindToken, TokenID: "personal"}
	p, err := request()
	require.NoError(t, err)
	require.Equal(t, want, *p)
	user.Email, user.Name, user.IsAdmin = "new@example.com", "New", false
	require.NoError(t, st.Users().UpdateProfile(ctx, user))
	want.Email, want.Name, want.Admin = "new@example.com", "New", false
	p, err = request()
	require.NoError(t, err)
	require.Equal(t, want, *p)
	require.NoError(t, st.Tokens().Revoke(ctx, "personal"))
	p, err = request()
	require.ErrorIs(t, err, ErrUnauthenticated)
	require.Nil(t, p)
}

// swapTokens is st with its token repository replaced.
type swapTokens struct {
	store.Store
	tokens store.TokenRepo
}

func (s swapTokens) Tokens() store.TokenRepo { return s.tokens }

// flakyTokens fails TouchUsed while err is set and counts every attempt, so a test can tell a write
// that landed from one that was merely tried.
type flakyTokens struct {
	store.TokenRepo
	mu       sync.Mutex
	err      error
	attempts int
}

func (f *flakyTokens) TouchUsed(ctx context.Context, id string, at time.Time) error {
	f.mu.Lock()
	f.attempts++
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.TokenRepo.TouchUsed(ctx, id, at)
}

func (f *flakyTokens) fail(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *flakyTokens) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

// TestTokenUsageWriteFailuresAreSurfacedAndRetried pins the throttle to writes that succeeded. An
// attempt that failed must not spend the minute: it loses the usage data and then suppresses the
// retry that would have recovered it.
func TestTokenUsageWriteFailuresAreSurfacedAndRetried(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}))
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T1", UserID: "U", Name: "ci", TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))

	tokens := &flakyTokens{TokenRepo: st.Tokens(), err: errStoreDown}
	var logged strings.Builder
	now := T0
	a := &TokenAuth{Store: swapTokens{Store: st, tokens: tokens}, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&logged, nil))}
	authenticate := func() (*Principal, error) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		return a.Authenticate(r)
	}

	// The token is valid, so the request authenticates whatever the bookkeeping does. The failure is
	// reported rather than dropped, and nothing was recorded.
	p, err := authenticate()
	require.NoError(t, err, "bookkeeping is not an authorization decision")
	require.Equal(t, "U", p.UserID)
	require.Equal(t, 1, tokens.count())
	require.Contains(t, logged.String(), "token last_used_at write failed")
	require.Contains(t, logged.String(), "store down")
	tok, err := st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.Nil(t, tok.LastUsedAt)

	// The throttle did not move, so the next request tries again inside the same minute.
	_, err = authenticate()
	require.NoError(t, err)
	require.Equal(t, 2, tokens.count(), "a failed write does not spend the minute")

	// Once the store recovers the write lands, and only then does the throttle hold.
	tokens.fail(nil)
	_, err = authenticate()
	require.NoError(t, err)
	require.Equal(t, 3, tokens.count())
	tok, err = st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, tok.LastUsedAt)
	require.True(t, tok.LastUsedAt.Equal(T0))

	now = T0.Add(30 * time.Second)
	_, err = authenticate()
	require.NoError(t, err)
	require.Equal(t, 3, tokens.count(), "a write that landed throttles the next minute")
	now = T0.Add(61 * time.Second)
	_, err = authenticate()
	require.NoError(t, err)
	require.Equal(t, 4, tokens.count(), "and the minute expires as before")

	// A cancelled request reaches this same path. Keeping the throttle where it was is right either
	// way, but the level is not: the store did not fail, the client went away, and an error line per
	// disconnect buries the failures an operator has to act on.
	logged.Reset()
	a.Log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tokens.fail(context.Canceled)
	now = T0.Add(3 * time.Minute)
	_, err = authenticate()
	require.NoError(t, err)
	require.Equal(t, 5, tokens.count())
	require.Contains(t, logged.String(), "token last_used_at write failed")
	require.Contains(t, logged.String(), "level=DEBUG", "a client disconnect is not an error")
	require.NotContains(t, logged.String(), "level=ERROR")
}

// panickyTokens panics inside TouchUsed while panics is set, and counts every attempt.
type panickyTokens struct {
	store.TokenRepo
	mu       sync.Mutex
	panics   bool
	attempts int
}

func (p *panickyTokens) TouchUsed(ctx context.Context, id string, at time.Time) error {
	p.mu.Lock()
	p.attempts++
	boom := p.panics
	p.mu.Unlock()
	if boom {
		panic("token_test: TouchUsed exploded")
	}
	return p.TokenRepo.TouchUsed(ctx, id, at)
}

func (p *panickyTokens) stopPanicking() {
	p.mu.Lock()
	p.panics = false
	p.mu.Unlock()
}

func (p *panickyTokens) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts
}

// TestAPanickingUsageWriteDoesNotThrottleTheTokenForever pins the in-flight marker to a defer.
// obs.Recover recovers a panic per request, so the process outlives one raised inside TouchUsed. A
// marker deleted after the write rather than on the way out would be left behind by that panic, and
// this token's last_used_at writes would then be throttled for the life of the process instead of
// for a minute.
func TestAPanickingUsageWriteDoesNotThrottleTheTokenForever(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}))
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T1", UserID: "U", Name: "ci", TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))

	tokens := &panickyTokens{TokenRepo: st.Tokens(), panics: true}
	a := &TokenAuth{Store: swapTokens{Store: st, tokens: tokens}, Now: func() time.Time { return T0 },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	authenticate := func() (*Principal, error) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		return a.Authenticate(r)
	}

	// The panic reaches the caller, which is where obs.Recover answers the request in the server.
	func() {
		defer func() { require.NotNil(t, recover(), "the panic is not swallowed here") }()
		_, _ = authenticate()
	}()
	require.Equal(t, 1, tokens.count())

	// The next request for the same token, inside the same minute, must still try: the panicking
	// write landed nothing, so there is no usage data to protect with a minute of silence.
	tokens.stopPanicking()
	p, err := authenticate()
	require.NoError(t, err)
	require.Equal(t, "U", p.UserID)
	require.Equal(t, 2, tokens.count(), "the in-flight marker was cleared on the way out of the panic")
	tok, err := st.Tokens().GetByHash(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, tok.LastUsedAt, "and the retry landed")
	require.True(t, tok.LastUsedAt.Equal(T0))
}

type failingTokenIdentity struct {
	store.TokenRepo
	err error
}

func (f failingTokenIdentity) IdentityByHash(context.Context, string) (*store.TokenIdentity, error) {
	return nil, f.err
}

// TestTokenAuthDistinguishesAnOutageFromARejection matches the token path to the session path: a store
// that does not answer is reported as itself, not as a bad token.
func TestTokenAuthDistinguishesAnOutageFromARejection(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}))
	plain, hash, prefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T1", UserID: "U", Name: "ci", TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+plain)

	a := &TokenAuth{Store: swapTokens{Store: st, tokens: failingTokenIdentity{TokenRepo: st.Tokens(), err: errStoreDown}},
		Now: func() time.Time { return T0 }}
	_, err = a.Authenticate(r)
	require.ErrorIs(t, err, errStoreDown)
	require.NotErrorIs(t, err, ErrUnauthenticated, "an outage is not a rejected token")

	a.Store = swapTokens{Store: st, tokens: failingTokenIdentity{TokenRepo: st.Tokens(), err: store.ErrNotFound}}
	_, err = a.Authenticate(r)
	require.ErrorIs(t, err, ErrUnauthenticated, "a missing user is a credential failure")
}

// TestTheUsageThrottleForgetsTokensItNoLongerThrottles is the map behind touch staying bounded. An
// OAuth access token is replaced every hour (design 2026-10-03), so a map that only grew would gain
// an entry per signed-in client per hour for the life of the process.
func TestTheUsageThrottleForgetsTokensItNoLongerThrottles(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}))
	now := T0
	a := &TokenAuth{Store: st, Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	use := func(id string) {
		plain, hash, prefix, err := NewToken()
		require.NoError(t, err)
		require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: id, UserID: "U", Name: id, TokenHash: hash, Prefix: prefix, ExpiresAt: T0.Add(48 * time.Hour), CreatedAt: T0}))
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		_, err = a.Authenticate(r)
		require.NoError(t, err)
	}
	for i := range 5 {
		use(fmt.Sprintf("early-%d", i))
	}
	require.Len(t, a.touched, 5)

	now = now.Add(touchInterval)
	use("later")
	require.Len(t, a.touched, 1, "entries a minute old throttle nothing and are dropped when a new token arrives")
	require.Contains(t, a.touched, "later")
}

// TestAnOAuthTokenCarriesItsGrant pins the principal's GrantID: an OAuth access token names the
// sign-in it belongs to, so a comment written through it can say which agent client wrote it
// (design 2026-10-24 section 5.5), and a personal token names none.
func TestAnOAuthTokenCarriesItsGrant(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", CreatedAt: T0, LastLoginAt: T0}))
	oplain, ohash, oprefix, err := NewToken()
	require.NoError(t, err)
	g := &store.OAuthGrant{ID: "G1", UserID: "U", ClientID: "https://client.example/meta", ClientName: "Claude Code",
		RefreshHash: "r1", RefreshSealed: "s1", IdleExpiresAt: T0.Add(24 * time.Hour), ExpiresAt: T0.Add(48 * time.Hour), CreatedAt: T0}
	require.NoError(t, st.OAuthGrants().Create(ctx, g, &store.Token{ID: "T1", UserID: "U", Name: "Claude Code", TokenHash: ohash, Prefix: oprefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))
	pplain, phash, pprefix, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, st.Tokens().Create(ctx, &store.Token{ID: "T2", UserID: "U", Name: "ci", TokenHash: phash, Prefix: pprefix, ExpiresAt: T0.Add(time.Hour), CreatedAt: T0}))

	a := &TokenAuth{Store: st, Now: func() time.Time { return T0 }}
	auth := func(plain string) *Principal {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		p, err := a.Authenticate(r)
		require.NoError(t, err)
		return p
	}
	require.Equal(t, "G1", auth(oplain).GrantID)
	require.Equal(t, "", auth(pplain).GrantID)
	// A personal token names itself, so what it asks for can go when it is revoked. An OAuth token
	// does not: every refresh replaces it, and its sign-in is what names it.
	require.Equal(t, "T2", auth(pplain).TokenID)
	require.Equal(t, "", auth(oplain).TokenID)
}
