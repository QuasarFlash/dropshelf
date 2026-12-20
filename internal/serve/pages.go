package serve

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strings"
)

//go:embed templates/*.html
var templateFS embed.FS

var pages = template.Must(template.ParseFS(templateFS, "templates/*.html"))

// NotFoundData feeds the branded 404 page. Every field is HTML-escaped by html/template.
//
// It carries nothing about a drop's owner, by decision (2026-12-06): the restricted page offers to
// ask the owner without saying who that is, since who owns a drop is a fact about it that a visitor
// without access has not been given.
type NotFoundData struct {
	DraftOnly    bool
	Slug         string
	Reason       string // unknown, restricted, expired, deleted, failed, unpublished, path
	When         string
	DashboardURL string
	// CanAsk offers a restricted page's visitor the button that asks the owner for access, and Asked
	// shows that their ask stands instead (design 2026-12-06). Asked wins over CanAsk.
	CanAsk bool
	Asked  bool
	// Picture and HostRest are the restricted page's card (design 2026-12-06, no-access card): the
	// drop's picture, drawn from its address alone, and the host after the name, so the card shows
	// the address the visitor already has and nothing else about the drop.
	Picture  template.HTML
	HostRest string
}

// hostRest is the host the visitor asked for after the drop's name, lower case and with its port:
// ".drop.example.com:8443" for "ASK.drop.example.com:8443". A version's own host ("v3--ask.…") gives
// the same, so the card shows the drop's address and a version host's refusal stays the drop host's
// page byte for byte. It is empty when the first label is neither, and the card shows the name alone.
func hostRest(slug, host string) string {
	label, rest, ok := strings.Cut(strings.ToLower(host), ".")
	if !ok || (label != slug && !strings.HasSuffix(label, "--"+slug)) {
		return ""
	}
	return "." + rest
}

// AskPath is where the button posts, from the one constant the route is matched on.
func (NotFoundData) AskPath() string { return AccessRequestPath }

// NameIsFree reports whether the address the visitor asked for is one they could take themselves,
// which is what decides whether the page offers to deploy something there. Three of the reasons are
// about a drop that exists and holds the name: the drop is there and the path is not, the drop is
// there and unpublished, and the drop is there and not shared with this visitor. Offering to deploy
// on any of those invites a create that can only answer that the name is taken. The other reasons
// all leave the name free: nothing was ever deployed, or the row was expired or deleted, which both
// clear deleted_at's live uniqueness, or a first deploy failed and released the name.
//
// The template calls this rather than testing the reasons itself, so the rule is one expression in
// Go with a test of its own instead of a condition that has to be read out of the markup.
func (d NotFoundData) NameIsFree() bool {
	switch d.Reason {
	case "path", "unpublished", "restricted", "archived":
		return false
	default:
		return true
	}
}

func RenderNotFound(w http.ResponseWriter, status int, d NotFoundData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if d.Reason == "archived" {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = pages.ExecuteTemplate(w, "notfound.html", d)
}

// ErrorData feeds the branded error page for the answers a drop host gives that are neither a file
// nor a 404: the 405, every 503, and the 401 an authenticator with nowhere to send the visitor
// gives. Every field is escaped by html/template.
type ErrorData struct {
	Status       int
	Title        string
	Detail       string
	DashboardURL string
}

// RenderError writes the page with Cache-Control: no-store. The caller sets any status-specific
// header (Allow on a 405, Retry-After on a 503) before calling.
//
// The page is built in a buffer before the status is committed, the order auth.RenderDenied
// established: a template failure then still has a whole response to answer with, rather than
// leaving a truncated page behind a status nobody can take back.
func RenderError(w http.ResponseWriter, d ErrorData) {
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, "error.html", d); err != nil {
		// Unreachable with the embedded template, whose every field is a string or an int. Nothing has
		// been committed yet, so the answer can still be the status it was owed, with a sentence
		// instead of the page.
		title := d.Title
		if title == "" {
			title = http.StatusText(d.Status)
		}
		errorHeaders(w, "text/plain; charset=utf-8")
		w.WriteHeader(d.Status)
		_, _ = w.Write([]byte(title + "\n"))
		return
	}
	errorHeaders(w, "text/html; charset=utf-8")
	w.WriteHeader(d.Status)
	// The status is on the wire, so a write that fails here cannot be answered. Unlike
	// auth.RenderDenied it is not returned either: the one caller is a drop host that has already
	// logged why it is answering, and a second line per request saying the visitor hung up while
	// reading the explanation is the duplication Plan 2 took out of this boundary.
	_, _ = w.Write(buf.Bytes())
}

func errorHeaders(w http.ResponseWriter, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

// PublishingState is what the drop host managed to establish about a drop whose slug resolves to a
// row with no deploy serving. It decides both sentences of the holding page and whether the page
// refreshes itself, so a caller that cannot tell must say so rather than pick the hopeful one.
type PublishingState string

const (
	// Deploying is a drop whose newest deploy is pending or live while the drop's row, read at the
	// same moment, points at no deploy: either a deploy is running, or one has succeeded and nothing
	// is serving it yet. Both are a deploy that is not serving, so this is the page that waits.
	Deploying PublishingState = "deploying"
	// UnknownDeploy is a drop with no deploy this server could read a status from. It is the answer
	// for a row with no deploy at all, which the deploy path cannot produce because a drop and its
	// first deploy are one transaction, and for a status that means nothing here. It never refreshes.
	UnknownDeploy PublishingState = "unknown"
)

// PublishingData feeds the holding page. Every field is HTML-escaped by html/template.
type PublishingData struct {
	Slug  string
	State PublishingState
}

// Waiting reports whether this page has a deploy to wait for, which is what decides the wording, the
// meta refresh and the Retry-After. The template asks this rather than comparing the state to a
// string of its own, so the three of them cannot drift apart.
func (d PublishingData) Waiting() bool { return d.State == Deploying }

// RenderPublishing writes the holding page for a drop with nothing serving yet, always as a 503:
// the slug names a drop and no representation of it exists.
//
// Retry-After is set for Deploying alone, and its two seconds are the meta refresh's. On the other
// state there is nothing to promise: a client that retries at an interval this server named would
// be following a hint it had no grounds for.
func RenderPublishing(w http.ResponseWriter, d PublishingData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	if d.Waiting() {
		w.Header().Set("Retry-After", "2")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = pages.ExecuteTemplate(w, "publishing.html", d)
}
