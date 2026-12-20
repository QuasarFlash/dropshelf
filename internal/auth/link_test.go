package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/store"
)

type linkFixture struct {
	login *Login
	mux   *http.ServeMux
	codec *Codec
	st    store.Store
	now   time.Time
	drop  *store.Drop
	logs  *bytes.Buffer
	n     int
}

const linkSentence = "This link has been used or has expired. Ask for a new one."

func newLinkFixture(t *testing.T) *linkFixture {
	t.Helper()
	codec, err := NewCodec(secrets, true, "drop.example.com")
	require.NoError(t, err)
	st := openStore(t)
	ctx := context.Background()
	require.NoError(t, st.Users().Create(ctx, &store.User{ID: "U", Email: "u@example.com", Name: "U", CreatedAt: T0, LastLoginAt: T0}))
	days := 30
	d := &store.Drop{Type: store.TypeSite, ID: "D1", Slug: "lunch", OwnerID: "U", RetentionDays: &days, CreatedAt: T0, UpdatedAt: T0}
	require.NoError(t, st.Drops().Create(ctx, d))
	f := &linkFixture{codec: codec, st: st, now: T0, drop: d, logs: &bytes.Buffer{}}
	f.login = &Login{Codec: codec, Store: st, PublicBaseURL: "https://drop.example.com", BaseDomain: "drop.example.com",
		SessionTTL: 24 * time.Hour, LinkSessionTTL: time.Hour,
		DropURL: func(slug string) string { return "https://" + slug + ".drop.example.com" },
		PreviewURL: func(slug string, v int) string {
			return "https://v" + strconv.Itoa(v) + "--" + slug + ".drop.example.com"
		},
		Now: func() time.Time { return f.now }, Log: slog.New(slog.NewJSONHandler(f.logs, nil))}
	f.mux = http.NewServeMux()
	f.login.Routes(f.mux)
	return f
}

// mint stores a link the way the API does and answers its code.
func (f *linkFixture) mint(t *testing.T, edit func(l *store.BrowserLink)) string {
	t.Helper()
	f.n++
	code := "odl_code" + strconv.Itoa(f.n)
	l := &store.BrowserLink{ID: "L" + strconv.Itoa(f.n), UserID: "U", CodeHash: HashToken(code), DropID: f.drop.ID, Path: "/",
		ExpiresAt: f.now.Add(time.Hour), CreatedAt: f.now}
	if edit != nil {
		edit(l)
	}
	require.NoError(t, f.st.BrowserLinks().Create(context.Background(), l))
	return code
}

func (f *linkFixture) open(t *testing.T, code string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	target := "https://drop.example.com/auth/link"
	if code != "" {
		target += "?code=" + code
	}
	req := httptest.NewRequest("GET", target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	f.mux.ServeHTTP(rr, req)
	return rr
}

func cookieNamed(rr *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rr.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func requireLinkHeaders(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	require.Equal(t, "no-referrer", rr.Header().Get("Referrer-Policy"))
}

func TestOpeningALinkSetsItsCookieAndLandsOnTheDrop(t *testing.T) {
	f := newLinkFixture(t)
	rr := f.open(t, f.mint(t, nil))
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	require.Equal(t, "https://lunch.drop.example.com/", rr.Header().Get("Location"))
	requireLinkHeaders(t, rr)

	c := cookieNamed(rr, "__Secure-dropshelf_link")
	require.NotNil(t, c, "the link cookie is set")
	require.Equal(t, "drop.example.com", c.Domain, "it reaches the drop's own host and its version hosts")
	require.Equal(t, 3600, c.MaxAge)
	require.True(t, c.HttpOnly)
	require.True(t, c.Secure)
	var claims LinkClaims
	require.NoError(t, f.codec.Open(CookieLink, c.Value, &claims))
	require.Equal(t, LinkClaims{UserID: "U", DropID: "D1", IssuedAt: T0.Unix(), ExpiresAt: T0.Add(time.Hour).Unix()}, claims)
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_visitor"), "the visitor cookie is never touched")
}

func TestALinkToAVersionLandsOnItsPreviewAtThePathAsked(t *testing.T) {
	f := newLinkFixture(t)
	rr := f.open(t, f.mint(t, func(l *store.BrowserLink) {
		v := 4
		l.Version, l.Path = &v, "/a?x=1#h"
	}))
	require.Equal(t, http.StatusSeeOther, rr.Code)
	require.Equal(t, "https://v4--lunch.drop.example.com/a?x=1#h", rr.Header().Get("Location"), "a query and a fragment arrive as they were stored")
}

func TestALinkFollowsItsDropThroughARename(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	require.NoError(t, f.st.Drops().SetSlug(context.Background(), f.drop.ID, "dinner", f.now))
	rr := f.open(t, code)
	require.Equal(t, "https://dinner.drop.example.com/", rr.Header().Get("Location"))
}

func TestALinkWorksOnce(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	require.Equal(t, http.StatusSeeOther, f.open(t, code).Code)
	rr := f.open(t, code)
	require.Equal(t, http.StatusGone, rr.Code)
	require.Contains(t, rr.Body.String(), linkSentence)
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
	requireLinkHeaders(t, rr)
}

func TestALinkThatCannotOpenShowsOnePageAndSetsNoCookie(t *testing.T) {
	for name, tc := range map[string]struct {
		code func(t *testing.T, f *linkFixture) string
	}{
		"expired": {code: func(t *testing.T, f *linkFixture) string {
			c := f.mint(t, nil)
			f.now = f.now.Add(time.Hour)
			return c
		}},
		"unknown": {code: func(*testing.T, *linkFixture) string { return "odl_nothing" }},
		"absent":  {code: func(*testing.T, *linkFixture) string { return "" }},
		"member disabled": {code: func(t *testing.T, f *linkFixture) string {
			c := f.mint(t, nil)
			at := f.now
			require.NoError(t, f.st.Users().SetDisabled(context.Background(), "U", &at))
			return c
		}},
		"member signed out everywhere since": {code: func(t *testing.T, f *linkFixture) string {
			c := f.mint(t, nil)
			require.NoError(t, f.st.Users().SetSessionsValidAfter(context.Background(), "U", f.now.Add(time.Second)))
			f.now = f.now.Add(2 * time.Second)
			return c
		}},
		"drop deleted": {code: func(t *testing.T, f *linkFixture) string {
			c := f.mint(t, nil)
			require.NoError(t, f.st.Drops().SoftDelete(context.Background(), f.drop.ID, store.ReasonDeleted, f.now))
			return c
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLinkFixture(t)
			rr := f.open(t, tc.code(t, f))
			require.Equal(t, http.StatusGone, rr.Code, rr.Body.String())
			require.Contains(t, rr.Body.String(), linkSentence)
			require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
			requireLinkHeaders(t, rr)
		})
	}
}

func TestALinkIsSpentEvenWhenItsMemberTurnsOutDisabled(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	at := f.now
	require.NoError(t, f.st.Users().SetDisabled(context.Background(), "U", &at))
	require.Equal(t, http.StatusGone, f.open(t, code).Code)
	require.NoError(t, f.st.Users().SetDisabled(context.Background(), "U", nil))
	require.Equal(t, http.StatusGone, f.open(t, code).Code, "re-enabling the member does not bring a spent link back")
}

func TestOpeningALinkLeavesARealSignInAlone(t *testing.T) {
	f := newLinkFixture(t)
	sealed, err := f.codec.Seal(CookieVisitor, SessionClaims{UserID: "U", IssuedAt: T0.Unix(), ExpiresAt: T0.Add(time.Hour).Unix()})
	require.NoError(t, err)
	rr := f.open(t, f.mint(t, nil), &http.Cookie{Name: "__Secure-dropshelf_visitor", Value: sealed})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	require.NotNil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_visitor"), "the real sign-in is neither replaced nor cleared")
}

func TestOpeningALinkWritesOneEventWithoutItsCode(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	f.logs.Reset()
	f.open(t, code)
	var ev map[string]any
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "event" {
			require.Nil(t, ev, "one event")
			ev = rec
		}
	}
	require.NotNil(t, ev)
	require.Equal(t, "drop.link.open", ev["event"])
	require.Equal(t, "lunch", ev["target"])
	require.Equal(t, "U", ev["actor"])
	require.NotContains(t, f.logs.String(), code)
}

// With links switched off, an old link still gets its page rather than the dashboard, and is not
// spent: there is nothing to spend it on.
func TestALinkOpenedWhileLinksAreOffShowsItsPage(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	f.login.LinkSessionTTL = 0
	mux := http.NewServeMux()
	f.login.Routes(mux)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest("GET", "https://drop.example.com/auth/link?code="+code, nil))
	require.Equal(t, http.StatusGone, rr.Code)
	require.Contains(t, rr.Body.String(), linkSentence)
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
	requireLinkHeaders(t, rr)
}

// A link made in the same second as a sign-out everywhere, but after it, opens: the sign-out rule
// compares whole seconds, so the link and its cookie are dated as a sign-in is.
func TestALinkMadeJustAfterASignOutInTheSameSecondOpens(t *testing.T) {
	f := newLinkFixture(t)
	require.NoError(t, f.st.Users().SetSessionsValidAfter(context.Background(), "U", T0.Add(100*time.Millisecond)))
	f.now = T0.Add(300 * time.Millisecond)
	code := f.mint(t, nil)
	f.now = T0.Add(500 * time.Millisecond)
	rr := f.open(t, code)
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	var claims LinkClaims
	require.NoError(t, f.codec.Open(CookieLink, cookieNamed(rr, "__Secure-dropshelf_link").Value, &claims))
	require.False(t, SignedOut(claims.IssuedAt, ptrTime(T0.Add(100*time.Millisecond))), "the drop host accepts the cookie the link set")
}

func ptrTime(t time.Time) *time.Time { return &t }

// A version whose address cannot be built when the link opens gets the page, not a redirect to a path
// on the instance's own address.
func TestALinkToAVersionWithNoAddressShowsItsPage(t *testing.T) {
	f := newLinkFixture(t)
	f.login.PreviewURL = func(string, int) string { return "" }
	rr := f.open(t, f.mint(t, func(l *store.BrowserLink) { v := 4; l.Version = &v }))
	require.Equal(t, http.StatusGone, rr.Code)
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
}

func TestTheLinkCookieAndTheVisitorCookieNeverOpenAsEachOther(t *testing.T) {
	codec, err := NewCodec(secrets, true, "drop.example.com")
	require.NoError(t, err)
	link, err := codec.Seal(CookieLink, LinkClaims{UserID: "U", DropID: "D1", IssuedAt: 1, ExpiresAt: 2})
	require.NoError(t, err)
	var asVisitor SessionClaims
	require.ErrorIs(t, codec.Open(CookieVisitor, link, &asVisitor), ErrBadCookie, "a build that does not know links reads nothing from one")
	visitor, err := codec.Seal(CookieVisitor, SessionClaims{UserID: "U", IssuedAt: 1, ExpiresAt: 2})
	require.NoError(t, err)
	var asLink LinkClaims
	require.ErrorIs(t, codec.Open(CookieLink, visitor, &asLink), ErrBadCookie)
	require.Equal(t, "__Secure-dropshelf_link", CookieName(CookieLink, true))
	require.Equal(t, "dropshelf_link", CookieName(CookieLink, false))
}

func TestSignOutAndSignInClearTheLinkCookie(t *testing.T) {
	f := newLoginFixture(t, config.AdminsConfig{})
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "https://drop.example.com/auth/logout", nil)
	req.Header.Set("Origin", "https://drop.example.com")
	f.mux.ServeHTTP(rr, req)
	c := cookieNamed(rr, "__Secure-dropshelf_link")
	require.NotNil(t, c, "sign-out clears the link cookie")
	require.Equal(t, -1, c.MaxAge)

	rr = f.completeBrowserLogin(t, "")
	require.Equal(t, http.StatusSeeOther, rr.Code, rr.Body.String())
	c = cookieNamed(rr, "__Secure-dropshelf_link")
	require.NotNil(t, c, "a finished sign-in clears the link cookie")
	require.Equal(t, -1, c.MaxAge)
}

// A HEAD request is what a link checker or curl -I sends. It must not spend the link the agent is
// about to open.
func TestAHeadRequestDoesNotSpendALink(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	rr := httptest.NewRecorder()
	f.mux.ServeHTTP(rr, httptest.NewRequest("HEAD", "https://drop.example.com/auth/link?code="+code, nil))
	require.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	require.Equal(t, "GET", rr.Header().Get("Allow"))
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
	require.Equal(t, http.StatusSeeOther, f.open(t, code).Code, "the link still opens")
}

// linkUsersDown is a store whose user reads fail, standing in for a database that stops answering
// between spending a link and reading its member.
type linkUsersDown struct{ store.UserRepo }

func (linkUsersDown) Get(context.Context, string) (*store.User, error) {
	return nil, errors.New("link_test: store down")
}

type usersDown struct{ store.Store }

func (s usersDown) Users() store.UserRepo { return linkUsersDown{s.Store.Users()} }

// Once the code is spent a retry can only fail, so the answer to an outage after that point says to
// ask for a new link rather than to try again.
func TestAnOutageAfterTheSpendSaysToAskForANewLink(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	f.login.Store = usersDown{f.st}
	rr := f.open(t, code)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
	require.Contains(t, rr.Body.String(), "Ask for a new one.")
	require.NotContains(t, rr.Body.String(), "Try again")
	requireLinkHeaders(t, rr)
}

func TestArchiveVisitorUnusedLink(t *testing.T) {
	f := newLinkFixture(t)
	code := f.mint(t, nil)
	ctx := context.Background()
	for _, at := range []*time.Time{&f.now, nil} {
		require.NoError(t, f.st.Tx(ctx, func(tx store.Store) error { return tx.Drops().SetArchive(ctx, f.drop.ID, at, nil, nil, 0, f.now) }))
	}
	rr := f.open(t, code)
	require.Nil(t, cookieNamed(rr, "__Secure-dropshelf_link"))
	require.Contains(t, rr.Body.String(), linkSentence)
}
