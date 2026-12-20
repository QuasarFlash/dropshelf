package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/serve"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		host    string
		cls     Class
		slug    string
		version int
	}{
		{"drop.example.com", ClassControl, "", 0},
		{"drop.example.com:8080", ClassControl, "", 0},
		{"DROP.example.com", ClassControl, "", 0},
		{"foo.drop.example.com", ClassDrop, "foo", 0},
		{"foo.drop.example.com:443", ClassDrop, "foo", 0},
		{"a.b.drop.example.com", ClassNone, "", 0},
		{"example.com", ClassNone, "", 0},
		{"10.0.0.7:8080", ClassNone, "", 0},
		{"", ClassNone, "", 0},
		{"drop.example.com.", ClassControl, "", 0},
		{"Foo.Drop.Example.Com.:8080", ClassDrop, "foo", 0},
		{"notdrop.example.com", ClassNone, "", 0},
		{".drop.example.com", ClassNone, "", 0},
		{"[::1]:8080", ClassNone, "", 0},

		// A version's own address: one label, so it sits inside the same single-label wildcard a
		// drop does, however the host was typed.
		{"v7--foo.drop.example.com", ClassDrop, "foo", 7},
		{"v7--foo.drop.example.com:8080", ClassDrop, "foo", 7},
		{"V7--FOO.drop.example.com", ClassDrop, "foo", 7},
		{"v9999999--foo.drop.example.com", ClassDrop, "foo", 9999999},
		{"v1--lunch-votes.drop.example.com", ClassDrop, "lunch-votes", 1},
		// Versions count from one and carry no leading zero, so there is exactly one spelling of
		// each. Two spellings would be two addresses for one version.
		{"v0--foo.drop.example.com", ClassNone, "", 0},
		{"v007--foo.drop.example.com", ClassNone, "", 0},
		{"v--foo.drop.example.com", ClassNone, "", 0},
		{"v12345678--foo.drop.example.com", ClassNone, "", 0},
		{"7--foo.drop.example.com", ClassNone, "", 0},
		{"vx--foo.drop.example.com", ClassNone, "", 0},
		{"v7--foo-.drop.example.com", ClassNone, "", 0},
		{"v7--a--b.drop.example.com", ClassNone, "", 0},
		// A label carrying "--" can never be a slug, so a malformed one is no host at all rather
		// than a drop: it must not become a slug lookup that says which names exist.
		{"nope--foo.drop.example.com", ClassNone, "", 0},
		{"v7--.drop.example.com", ClassNone, "", 0},
		{"--foo.drop.example.com", ClassNone, "", 0},
		{"v7---foo.drop.example.com", ClassNone, "", 0},
		{"v7--FOO_bar.drop.example.com", ClassNone, "", 0},
		// A hyphen inside a slug is ordinary and says nothing on its own, so the cut still has to
		// fall on the pair and the whole label is the slug when it does not.
		{"lunch-votes.drop.example.com", ClassDrop, "lunch-votes", 0},
		// A slug may legitimately begin with "v" and a digit, so the two namespaces touch here and
		// only the "--" keeps them apart. A drop actually named v7 must stay reachable, and a
		// version of it must still resolve.
		{"v7.drop.example.com", ClassDrop, "v7", 0},
		{"v2--v7.drop.example.com", ClassDrop, "v7", 2},
	}
	for _, c := range cases {
		cls, slug, version := Classify(c.host, "drop.example.com")
		require.Equal(t, c.cls, cls, c.host)
		require.Equal(t, c.slug, slug, c.host)
		require.Equal(t, c.version, version, c.host)
	}
}

func TestClassifyEmptyBaseDomainMatchesNothing(t *testing.T) {
	cls, slug, version := Classify("drop.example.com", "")
	require.Equal(t, ClassNone, cls)
	require.Equal(t, "", slug)
	require.Equal(t, 0, version)
}

func tag(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// What the router put on the context, so the seam between Classify and the drop handler is
		// asserted rather than assumed. serve's own tests set the value directly, so without this
		// a router that parsed a preview host and then forgot to attach the version would pass both.
		w.Header().Set("X-Version", strconv.Itoa(serve.PreviewVersionFromContext(r.Context())))
		w.Header().Set("X-Handled-By", name)
		w.Header().Set("X-Slug", serve.SlugFromContext(r.Context()))
		w.WriteHeader(200)
	})
}

func TestRouterOrder(t *testing.T) {
	r := NewRouter("drop.example.com", tag("ops"), tag("control"), tag("drop"))
	get := func(host, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+path, nil)
		req.Host = host
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}
	rr := get("10.0.0.7:8080", "/healthz")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "ops", rr.Header().Get("X-Handled-By"), "probes answer on any host")
	rr = get("foo.drop.example.com", "/readyz")
	require.Equal(t, "ops", rr.Header().Get("X-Handled-By"))

	rr = get("drop.example.com", "/api/v1/me")
	require.Equal(t, "control", rr.Header().Get("X-Handled-By"))
	rr = get("foo.drop.example.com:8080", "/index.html")
	require.Equal(t, "drop", rr.Header().Get("X-Handled-By"))
	require.Equal(t, "foo", rr.Header().Get("X-Slug"))
	require.Equal(t, "0", rr.Header().Get("X-Version"), "a drop's own address names no version, which is what makes it always serve the live one")

	// A version's own address reaches the same handler, for the same drop, carrying the version.
	// This is the seam: Classify parsing the label is tested above and the drop handler reading the
	// context is tested in internal/serve, and only this asserts the router joins the two.
	rr = get("v7--foo.drop.example.com:8080", "/index.html")
	require.Equal(t, "drop", rr.Header().Get("X-Handled-By"))
	require.Equal(t, "foo", rr.Header().Get("X-Slug"))
	require.Equal(t, "7", rr.Header().Get("X-Version"), "the number the label names")

	// A label carrying "--" that is not an address of ours never reaches the drop handler at all.
	rr = get("nope--foo.drop.example.com", "/")
	require.Equal(t, 404, rr.Code)
	require.Empty(t, rr.Header().Get("X-Handled-By"))

	rr = get("other.example.com", "/")
	require.Equal(t, 404, rr.Code)
	require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))
	rr = get("drop.example.com", "/metrics")
	require.Equal(t, "control", rr.Header().Get("X-Handled-By"), "metrics is not an ops path on the main listener")
}

func TestNewHTTPServerTimeouts(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewHTTPServer(base, ":8080", tag("control"), 5*time.Second, 60*time.Second)
	require.Equal(t, ":8080", s.Addr)
	require.Equal(t, 5*time.Second, s.ReadHeaderTimeout)
	require.Equal(t, 60*time.Second, s.IdleTimeout)
	require.Zero(t, s.ReadTimeout, "handlers set read deadlines per request")
	require.Zero(t, s.WriteTimeout, "handlers set write deadlines per request")

	// Every request context descends from base, so cancelling it is what a forced drain uses to tell
	// the handlers still running to stop.
	require.NotNil(t, s.BaseContext, "without a BaseContext a forced drain has nothing to cancel")
	reqCtx := s.BaseContext(nil)
	require.NoError(t, reqCtx.Err())
	cancel()
	require.ErrorIs(t, reqCtx.Err(), context.Canceled)
}

func TestArchivePreviewAddress(t *testing.T) {
	prefix := "r" + strconv.FormatInt(19_999_999, 36)
	class, name, v := Classify(prefix+"--demo.drop.example.com", "drop.example.com")
	require.Equal(t, ClassDrop, class)
	require.Equal(t, "demo", name)
	require.Equal(t, 9_999_999, v)
	for _, id := range []string{"r0", "r01", "r?5", "r" + strconv.FormatInt(10_000_000, 36)} {
		class, _, _ = Classify(id+"--demo.drop.example.com", "drop.example.com")
		require.Equal(t, ClassNone, class)
	}
}
