package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// BrowserLinkPath is where a browser link is opened, on the instance's own address. The link is
// PublicOrigin + BrowserLinkPath + "?code=" + its code.
const BrowserLinkPath = "/auth/link"

const (
	browserLinkPrefix = "odl_"
	// maxDropPath bounds the path a link lands on, so a stored row cannot carry an address no browser
	// would follow.
	maxDropPath = 2048
)

// browserLinksOn is whether the handler last built serves browser links, for the instance answer's
// feature list. One process builds one API handler.
var browserLinksOn atomic.Bool

func init() {
	RegisterFeature(Feature{Name: "browserLinks", Active: browserLinksOn.Load})
}

// BrowserLinkRepr is the answer to createBrowserLink.
// ExpiresInSeconds is the link's life said without a clock, for a caller that tells a person how long
// they have: the caller's own clock may not agree with the server's.
type BrowserLinkRepr struct {
	URL              string    `json:"url"`
	ExpiresAt        time.Time `json:"expiresAt"`
	ExpiresInSeconds int       `json:"expiresInSeconds"`
	SessionSeconds   int       `json:"sessionSeconds"`
}

// createBrowserLink makes a one-time link that signs a browser in to one drop (design 2026-11-29),
// for an agent that has a browser of its own and a credential its browser lacks. Everything the
// opening would refuse that can be known now is refused now, so the agent is not handed a link that
// lands on a refusal.
func (h *handlers) createBrowserLink(w http.ResponseWriter, r *http.Request) {
	if h.BrowserLinkTTL <= 0 {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "Browser links are switched off on this instance.")
		return
	}
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Version int    `json:"version"`
		Path    string `json:"path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"version": 2, "path": "/about"}, both optional.`)
		return
	}
	if body.Version < 0 {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid version", "version is a version number, 1 or more.")
		return
	}
	path := body.Path
	if path == "" {
		path = "/"
	}
	if !ValidDropPath(path) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid path", fmt.Sprintf("%q is not a path on the drop's own address: give one that starts with /, such as /about.", body.Path))
		return
	}
	p := principal(r)
	l := &store.BrowserLink{ID: ulid.Make().String(), UserID: p.UserID, DropID: drop.ID, ArchiveGeneration: drop.ArchiveGeneration, Path: path}
	if body.Version != 0 {
		editor, err := access.CanEdit(r.Context(), h.Store.Grants(), p, drop)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if !editor {
			WriteProblem(w, r, http.StatusForbidden, "Forbidden", "Only the drop's owner, an editor or an admin can open a version.")
			return
		}
		ok, err := h.hasPreview(r, drop, body.Version)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if !ok {
			WriteProblem(w, r, http.StatusConflict, "No preview", fmt.Sprintf("v%d has no preview address.", body.Version))
			return
		}
		v := body.Version
		l.Version = &v
	} else if drop.CurrentDeployID == nil {
		WriteProblem(w, r, http.StatusConflict, "Nothing published", fmt.Sprintf("Nothing is published on %s yet. Ask for a version.", drop.Slug))
		return
	}
	if p.TokenID != "" {
		l.TokenID = &p.TokenID
	}
	if p.GrantID != "" {
		l.GrantID = &p.GrantID
	}
	code, err := newBrowserLinkCode()
	if err != nil {
		writeErr(w, r, err)
		return
	}
	now := h.Now()
	l.CodeHash, l.ExpiresAt, l.CreatedAt = auth.HashToken(code), now.Add(h.BrowserLinkTTL), now
	if err := h.Store.BrowserLinks().Create(r.Context(), l); err != nil {
		writeErr(w, r, err)
		return
	}
	details := map[string]any{"link": l.ID, "expiresAt": l.ExpiresAt}
	if l.Version != nil {
		details["version"] = *l.Version
	}
	if l.GrantID != nil {
		details["grant"] = *l.GrantID
	}
	h.dropEvent(r, "drop.link.create", drop, drop.Slug, details)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, BrowserLinkRepr{URL: h.PublicOrigin + BrowserLinkPath + "?code=" + code,
		ExpiresAt: l.ExpiresAt, ExpiresInSeconds: int(h.BrowserLinkTTL / time.Second), SessionSeconds: int(h.BrowserLinkSessionTTL / time.Second)})
}

// hasPreview says whether version has an address of its own an editor can open: the rule the
// Versions list uses to show its Preview link.
func (h *handlers) hasPreview(r *http.Request, drop *store.Drop, version int) (bool, error) {
	deps, err := h.Store.Deploys().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		return false, err
	}
	for i := range deps {
		if deps[i].Version == version {
			return previewable(&deps[i]) && slug.PreviewURL(h.PreviewURL(drop.Slug, version), version, drop.ArchiveGeneration) != "", nil
		}
	}
	return false, nil
}

// ValidDropPath is the one rule for a path on a drop's own address that something else will send a
// browser or a request to: it starts with a single slash, holds no backslash or control character,
// and parses with no scheme and no host, so nothing it says can lead off the drop. A browser link
// and fetch_from_drop both hold to it.
func ValidDropPath(p string) bool {
	if len(p) > maxDropPath || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
		return false
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return false
	}
	u, err := url.Parse(p)
	return err == nil && !u.IsAbs() && u.Host == "" && u.User == nil
}

func newBrowserLinkCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return browserLinkPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}
