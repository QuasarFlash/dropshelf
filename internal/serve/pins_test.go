package serve

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The pin script (design 2026-10-24 section 6.1): served without a credential, and added only to
// HTML a browser says it is framing, with caching rules that keep the two copies apart.

var framed = map[string]string{"Sec-Fetch-Dest": "iframe"}

var pinsTag = `<script src="/_dropshelf/pins.js?v=` + pinsVersion + `" data-dashboard="https://drop.example.com" defer></script>`

const page = "<!doctype html><html><head><title>t</title></head><body><p id=\"march\">March</p></body></html>"

func TestPinsScriptIsServedWithoutPlatform(t *testing.T) {
	f := newFixture(t, denyVisitor{}, 5<<20)
	rr := f.get("GET", "drop", PinsPath, nil)
	require.Equal(t, 200, rr.Code, "no credential is asked for")
	require.Equal(t, "text/javascript; charset=utf-8", rr.Header().Get("Content-Type"))
	require.Equal(t, "public, max-age=300", rr.Header().Get("Cache-Control"))
	require.Equal(t, `"`+pinsVersion+`"`, rr.Header().Get("ETag"))
	require.Equal(t, "nosniff", rr.Header().Get("X-Content-Type-Options"))
	require.Equal(t, string(pinsScript), rr.Body.String())
	require.Len(t, pinsVersion, 12)

	rr = f.get("GET", "drop", PinsPath, map[string]string{"If-None-Match": `"` + pinsVersion + `"`})
	require.Equal(t, 304, rr.Code)
}

func TestFramedHTMLGetsTheScript(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page})
	rr := f.get("GET", "drop", "/", framed)
	require.Equal(t, 200, rr.Code)
	require.Equal(t, strings.Replace(page, "<head>", "<head>"+pinsTag, 1), rr.Body.String())
	require.Equal(t, "Sec-Fetch-Dest", rr.Header().Get("Vary"))
	require.True(t, strings.HasSuffix(rr.Header().Get("ETag"), `-p`+pinsVersion+`"`), rr.Header().Get("ETag"))
	require.Equal(t, strconv.Itoa(rr.Body.Len()), rr.Header().Get("Content-Length"))
	require.Empty(t, rr.Header().Get("Accept-Ranges"))

	head := f.get("HEAD", "drop", "/", framed)
	require.Equal(t, 200, head.Code)
	require.Equal(t, rr.Header().Get("Content-Length"), head.Header().Get("Content-Length"))
	require.Zero(t, head.Body.Len())
}

func TestATopLevelVisitGetsNoScript(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page, "app.js": "let x = 1"})
	for name, hdr := range map[string]map[string]string{"document": {"Sec-Fetch-Dest": "document"}, "no header": nil} {
		rr := f.get("GET", "drop", "/", hdr)
		require.Equal(t, page, rr.Body.String(), name)
		require.Equal(t, "Sec-Fetch-Dest", rr.Header().Get("Vary"), name)
		require.NotContains(t, rr.Header().Get("ETag"), "-p", name)
	}
	js := f.get("GET", "drop", "/app.js", framed)
	require.Equal(t, "let x = 1", js.Body.String(), "nothing but HTML is touched")
	require.Empty(t, js.Header().Get("Vary"))
}

func TestConditionalRequestsDoNotCrossCopies(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page})
	plain := f.get("GET", "drop", "/", nil).Header().Get("ETag")
	pinned := f.get("GET", "drop", "/", framed).Header().Get("ETag")
	require.NotEqual(t, plain, pinned)

	rr := f.get("GET", "drop", "/", map[string]string{"Sec-Fetch-Dest": "iframe", "If-None-Match": plain})
	require.Equal(t, 200, rr.Code, "the plain copy's ETag brings back the pinned page")
	require.Contains(t, rr.Body.String(), pinsTag)
	rr = f.get("GET", "drop", "/", map[string]string{"Sec-Fetch-Dest": "iframe", "If-None-Match": pinned})
	require.Equal(t, 304, rr.Code)
	rr = f.get("GET", "drop", "/", map[string]string{"Sec-Fetch-Dest": "document", "If-None-Match": pinned})
	require.Equal(t, 200, rr.Code, "the pinned copy's ETag brings back the plain page")
	require.Equal(t, page, rr.Body.String())
}

func TestARangeOnAnInjectedPageGetsTheWholePage(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page})
	rr := f.get("GET", "drop", "/", map[string]string{"Sec-Fetch-Dest": "iframe", "Range": "bytes=0-9"})
	require.Equal(t, 200, rr.Code)
	require.Contains(t, rr.Body.String(), pinsTag)
	require.Contains(t, rr.Body.String(), "</html>")
	require.Empty(t, rr.Header().Get("Accept-Ranges"))
}

func TestInjectionPlaces(t *testing.T) {
	const dash = "https://drop.example.com"
	tag := pinsTag
	far := "<!doctype html>" + strings.Repeat("<!-- pad -->", 64<<10/12+1) + "<head>"
	for name, tc := range map[string]struct{ in, want string }{
		"after head":                   {"<html><head><title>x", "<html><head>" + tag + "<title>x"},
		"case and attributes":          {"<HTML><HEAD lang=x><title>", "<HTML><HEAD lang=x>" + tag + "<title>"},
		"not the header element":       {"<!doctype html><header>h</header>", "<!doctype html>" + tag + "<header>h</header>"},
		"no head, after doctype":       {"<!doctype html><p>hi", "<!doctype html>" + tag + "<p>hi"},
		"no head and no doctype":       {"<p>hi", tag + "<p>hi"},
		"a byte-order mark first":      {"\xef\xbb\xbf<html><head>", "\xef\xbb\xbf<html><head>" + tag},
		"a mark, then no head":         {"\xef\xbb\xbf<p>hi", "\xef\xbb\xbf" + tag + "<p>hi"},
		"bytes that are not UTF-8":     {"\x80\x81<head>\xff\x00\xc3", "\x80\x81<head>" + tag + "\xff\x00\xc3"},
		"a head beyond 64 KiB":         {far, "<!doctype html>" + tag + far[len("<!doctype html>"):]},
		"only the first head":          {"<head></head><head>", "<head>" + tag + "</head><head>"},
		"whitespace before doctype":    {"\n  <!DOCTYPE html>\n<body>", "\n  <!DOCTYPE html>" + tag + "\n<body>"},
		"a head named in a comment":    {"<!doctype html><!-- uses <head> below --><html><head><title>", "<!doctype html><!-- uses <head> below --><html><head>" + tag + "<title>"},
		"a head in a script string":    {"<script>var t = '<head>'</script><head>", "<script>var t = '<head>'</script><head>" + tag},
		"a comment with no head after": {"<!doctype html><!-- <head> --><p>hi", "<!doctype html>" + tag + "<!-- <head> --><p>hi"},
	} {
		require.Equal(t, tc.want, string(injectPins([]byte(tc.in), dash)), name)
	}
	require.Contains(t, string(injectPins([]byte("<head>"), `https://a.example"><script>`)), `data-dashboard="https://a.example&#34;&gt;&lt;script&gt;"`,
		"the dashboard value is escaped")
}

func TestLargeHTMLIsServedUntouched(t *testing.T) {
	defer func(n int64) { pinsMaxHTMLBytes = n }(pinsMaxHTMLBytes)
	pinsMaxHTMLBytes = 64
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page})
	require.Greater(t, len(page), 64)
	rr := f.get("GET", "drop", "/", framed)
	require.Equal(t, page, rr.Body.String())
	require.NotContains(t, rr.Header().Get("ETag"), "-p")
}

func TestNoInjectionOnPreviewsOr404s(t *testing.T) {
	f := newFixture(t, asUser{"U"}, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page, "404.html": "<html><head></head>gone</html>"})
	preview := f.onVersion("GET", "drop", f.live.Version, "/", framed)
	require.Equal(t, 200, preview.Code)
	require.NotContains(t, preview.Body.String(), "pins.js", "a version's preview")
	custom := f.get("GET", "drop", "/missing", framed)
	require.Equal(t, 404, custom.Code)
	require.NotContains(t, custom.Body.String(), "pins.js", "the drop's own 404 page")
	unknown := f.get("GET", "nope", "/", framed)
	require.NotContains(t, unknown.Body.String(), "pins.js", "the not-found page")
}

func TestNoInjectionWithoutADashboard(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	f.publish(t, "drop", map[string]string{"index.html": page})
	cache, _ := newCache(t, f.log)
	f.h = New(Config{MaxObjectBytes: 5 << 20}, f.drops, NewManifestCache(f.blob, 1<<20, nil), f.rows, f.access, cache, f.blob, f.visitor, f.nowFn, nil, f.log, nil)
	require.Equal(t, page, f.get("GET", "drop", "/", framed).Body.String())
}

// A page in UTF-16 would read an ASCII tag as junk in its head, so it is served as it is.
func TestAUTF16PageIsServedUntouched(t *testing.T) {
	f := newFixture(t, nil, 5<<20)
	utf16 := "\xff\xfe<\x00h\x00e\x00a\x00d\x00>\x00"
	f.publish(t, "drop", map[string]string{"index.html": utf16})
	rr := f.get("GET", "drop", "/", framed)
	require.Equal(t, utf16, rr.Body.String())
	require.NotContains(t, rr.Header().Get("ETag"), "-p")
	require.Equal(t, "Sec-Fetch-Dest", rr.Header().Get("Vary"))
}

func TestDashboardOriginDropsADefaultPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://app.example.com:443/x":  "https://app.example.com",
		"http://drop.localhost:80":       "http://drop.localhost",
		"http://drop.localhost:8080/a/b": "http://drop.localhost:8080",
		"https://drop.example.com":       "https://drop.example.com",
		"not a url":                      "",
	} {
		require.Equal(t, want, dashboardOrigin(in), in)
	}
}
