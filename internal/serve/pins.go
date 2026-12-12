package serve

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/dropshelf/dropshelf/internal/blob"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/diskcache"
)

// The pin script (design 2026-10-24 section 6.1) lets the viewer place comments on a drop's page. It
// is served by the drop host itself, with or without the platform APIs, and added only to HTML a
// browser says it is framing (Sec-Fetch-Dest: iframe). frame-ancestors already limits that to the
// drop and the dashboard, and the script stays silent until the dashboard speaks to it.

// PinsPath is the pin script's address on every drop host.
const PinsPath = PlatformPrefix + "pins.js"

//go:embed pins_assets/pins.js
var pinsScript []byte

// pinsVersion names the script's build. It is the script's ETag, and the suffix of an injected page's
// ETag, so a new script reaches pages a browser has cached.
var pinsVersion = func() string {
	sum := sha256.Sum256(pinsScript)
	return hex.EncodeToString(sum[:])[:12]
}()

// pinsMaxHTMLBytes is the largest page the script is added to. Adding it means reading the page
// whole, and a page above this is served as it is, without pins. A variable so a test can lower it.
var pinsMaxHTMLBytes int64 = 5 << 20

// pinsHeadWindow is how far into a page the <head> tag is looked for.
const pinsHeadWindow = 64 << 10

var (
	headTag = regexp.MustCompile(`(?i)<head(?:\s[^>]*)?>`)
	// Text where a <head> is not a tag: comments, and the bodies of scripts and styles.
	notMarkup  = regexp.MustCompile(`(?is)<!--.*?-->|<script\b.*?</script\s*>|<style\b.*?</style\s*>`)
	doctypeTag = regexp.MustCompile(`(?i)^\s*<!doctype[^>]*>`)
	bom        = []byte("\xef\xbb\xbf")
)

func (h *Handler) servePinsScript(w http.ResponseWriter, r *http.Request) {
	etag := `"` + pinsVersion + `"`
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(pinsScript)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(pinsScript)
}

// isHTML reports whether a manifest content type is a page the script could be added to.
func isHTML(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/html")
}

// wantsPins reports whether this request gets the script: a GET or HEAD the browser says it is
// framing, on the drop's own address (a version's preview never shows pins), with a dashboard to talk to.
func wantsPins(r *http.Request, previewing bool, dashboard string) bool {
	return r.Header.Get("Sec-Fetch-Dest") == "iframe" && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		!previewing && dashboard != ""
}

// dashboardOrigin is the origin the script will talk to, the scheme and host of the dashboard's
// address, written the way a browser writes an origin: without a port that is the scheme's default.
func dashboardOrigin(dashboard string) string {
	u, err := url.Parse(dashboard)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	host := u.Host
	if p := u.Port(); (u.Scheme == "https" && p == "443") || (u.Scheme == "http" && p == "80") {
		host = u.Hostname()
	}
	return u.Scheme + "://" + host
}

// utf16 reports a page that starts with a UTF-16 byte-order mark, where an ASCII tag would be junk.
func utf16(page []byte) bool {
	return bytes.HasPrefix(page, []byte{0xff, 0xfe}) || bytes.HasPrefix(page, []byte{0xfe, 0xff})
}

// injectPins adds the script tag right after the first <head> tag within the first 64 KiB, not counting
// one named in a comment, a script or a style. Without one it goes after a leading byte-order mark and
// doctype, or at the start. Every other byte is left as it was.
func injectPins(page []byte, dashboard string) []byte {
	// Fetch the matching picker even if the previous script is still fresh in the browser.
	tag := `<script src="` + PinsPath + `?v=` + pinsVersion + `" data-dashboard="` + html.EscapeString(dashboard) + `" defer></script>`
	at := 0
	// The window is searched with comments, scripts and styles blanked out, byte for byte, so an index
	// found in it is an index in the page.
	window := bytes.Clone(page[:min(len(page), pinsHeadWindow)])
	for _, loc := range notMarkup.FindAllIndex(window, -1) {
		for i := loc[0]; i < loc[1]; i++ {
			window[i] = ' '
		}
	}
	if loc := headTag.FindIndex(window); loc != nil {
		at = loc[1]
	} else {
		rest := page
		if bytes.HasPrefix(rest, bom) {
			at = len(bom)
			rest = rest[at:]
		}
		if loc := doctypeTag.FindIndex(rest); loc != nil {
			at += loc[1]
		}
	}
	out := make([]byte, 0, len(page)+len(tag))
	out = append(out, page[:at]...)
	out = append(out, tag...)
	return append(out, page[at:]...)
}

// servePinned answers a framed HTML request with the script added, and reports whether it answered.
// The page has an ETag of its own, so a conditional request never brings back the other copy, and it
// is always sent whole: a byte range of a page that has grown would cut it in the wrong place. Headers
// set by the caller (type, cache, preview, Vary) stay.
func (h *Handler) servePinned(w http.ResponseWriter, r *http.Request, key string, e deploy.FileEntry, etag string) bool {
	origin := dashboardOrigin(h.cfg.DashboardURL)
	if e.Size > pinsMaxHTMLBytes || origin == "" {
		return false
	}
	pinned := strings.TrimSuffix(etag, `"`) + "-p" + pinsVersion + `"`
	if etagMatches(r.Header.Get("If-None-Match"), pinned) {
		w.Header().Set("ETag", pinned)
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	body, err := h.readWhole(r, key, e)
	if err != nil {
		h.objectError(w, key, err)
		return true
	}
	// A UTF-16 page goes out as it is, under its own ETag, as if it had not been framed.
	if utf16(body) {
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	} else {
		w.Header().Set("ETag", pinned)
		body = injectPins(body, origin)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}

// readWhole reads an object through the cache when it may be cached, and from the bucket otherwise or
// when the cache fails, as the served-object path does.
func (h *Handler) readWhole(r *http.Request, key string, e deploy.FileEntry) ([]byte, error) {
	if e.Size <= h.cfg.MaxObjectBytes {
		f, err := h.cachedFile(r.Context(), key, e)
		if err == nil {
			defer func() { _ = f.Close() }()
			return io.ReadAll(f)
		}
		if !errors.Is(err, diskcache.ErrCache) {
			return nil, err
		}
	}
	rd := blob.NewRangeReader(r.Context(), h.blob, key, e.Size)
	defer func() { _ = rd.Close() }()
	return io.ReadAll(rd)
}
