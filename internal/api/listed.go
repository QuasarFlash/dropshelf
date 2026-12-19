package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// What one answer of findListedQueries holds at most, and how far it reads to fill it.
const (
	maxListedMatches = 10
	maxListedPerDrop = 3
	// maxListedAll is a page of everything the caller may ask.
	maxListedAll = 50
	listedPage   = 50
	// maxQuestionChars is how much of a question is read.
	maxQuestionChars = 500
)

// searchable is whether a question holds a word to search by: two letters or digits in a row. One
// letter, or punctuation alone, matches by accident or not at all.
func searchable(question string) bool {
	run := 0
	for _, r := range question {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			run = 0
			continue
		}
		if run++; run == 2 {
			return true
		}
	}
	return false
}

// askable is whether anybody could ask a match: false for a call its source no longer lets a
// member make on their own connection. Such a match takes no place in an answer.
func askable(m *store.ListedQuery) bool {
	if connector.BuiltIn(&m.Source) {
		// The source's row outlives a server whose document database was switched off.
		return dockind.Ready()
	}
	return m.Source.Kind == sqlKind || connector.OwnAccessAllowed(&m.Query, &m.Source)
}

// ListedDropRepr is the drop a listed query belongs to, as much as tells one drop from another.
type ListedDropRepr struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Owner string `json:"owner"`
}

// ListedQueryRepr is one listed query as a member's agent finds it: what it answers and what it
// takes. Never the statement, the call's arguments or the note.
type ListedQueryRepr struct {
	Drop        ListedDropRepr    `json:"drop"`
	Query       string            `json:"query"`
	Source      string            `json:"source"`
	Kind        string            `json:"kind"`
	Description string            `json:"description"`
	Inputs      []connector.Param `json:"inputs"`
	// Collection is the collection a query on the drop's own documents reads. Whoever may open the
	// drop may read it through the drop, so its name is no more than they could find.
	Collection string `json:"collection,omitempty"`
	// Availability is ready, connect_required or reconnect_required, read from the caller's stored
	// connection alone: the source is not asked. ConnectURL is where to connect, when not ready.
	Availability string `json:"availability"`
	ConnectURL   string `json:"connectUrl,omitempty"`
}

// ListedQueryMatchesRepr answers findListedQueries. Hint is set only with no matches, and
// NextCursor only when a list of everything has more.
type ListedQueryMatchesRepr struct {
	Matches    []ListedQueryRepr `json:"matches"`
	Hint       string            `json:"hint,omitempty"`
	NextCursor string            `json:"nextCursor,omitempty"`
}

// listedOn answers 404 when listed queries are off on this instance, so their routes do not exist.
func (h *handlers) listedOn(w http.ResponseWriter, r *http.Request) bool {
	if !h.connectorsOn(w, r) {
		return false
	}
	if !h.Admin.ListedQueries {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "Listed queries are off on this instance.")
		return false
	}
	return true
}

// findListedQueries is GET /api/v1/listed-queries: the listed queries of the drops the caller may
// open that match a question, best first, every listed query of one drop, or with neither every
// listed query the caller may ask, in pages.
func (h *handlers) findListedQueries(w http.ResponseWriter, r *http.Request) {
	if !h.listedOn(w, r) {
		return
	}
	ctx := r.Context()
	p := principal(r)
	now := h.Now()
	question := strings.TrimSpace(r.URL.Query().Get("question"))
	if utf8.RuneCountInString(question) > maxQuestionChars {
		question = string([]rune(question)[:maxQuestionChars])
	}
	slug := strings.TrimSpace(r.URL.Query().Get("drop"))
	// With no question and no drop the answer is everything, in pages. A question that was passed
	// and says nothing is not that: it is answered with what to pass.
	everything := !r.URL.Query().Has("question") && slug == ""
	afterSlug, afterName := "", ""
	if c := r.URL.Query().Get("cursor"); c != "" {
		var ok bool
		if afterSlug, afterName, ok = listedCursorOf(c); !ok || !everything {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid cursor", "Pass the nextCursor of the previous page, with no question and no drop: only the list of everything has pages.")
			return
		}
	}
	vague := question != "" && !searchable(question)
	if vague {
		question = ""
	}
	repo := h.Store.Connectors()

	// Whether the caller may open a drop is decided on the drop as it was read with the match, and
	// remembered only for that state of it: a drop that went private, or changed its version, between
	// two reads is decided again, so nothing of a version the caller may not open is listed.
	type dropState struct {
		id, visibility, deploy string
		updated                time.Time
	}
	opens := map[dropState]bool{}
	// A row is of its drop's live version, or it is not listed: the drop is read after its
	// queries, and may have another version live by then.
	live := func(m *store.ListedQuery) bool {
		return m.Drop.CurrentDeployID != nil && m.Query.DeployID == *m.Drop.CurrentDeployID
	}
	mayOpen := func(d *store.Drop) (bool, error) {
		k := dropState{id: d.ID, visibility: d.Visibility, updated: d.UpdatedAt}
		if d.CurrentDeployID != nil {
			k.deploy = *d.CurrentDeployID
		}
		if ok, seen := opens[k]; seen {
			return ok, nil
		}
		ok, err := access.CanView(ctx, h.Store.Grants(), p, d)
		if err != nil {
			return false, err
		}
		opens[k] = ok
		return ok, nil
	}
	// offered is whether a row goes into the answer: of its drop's live version, askable by
	// somebody, and of a drop the caller may open. The drop is asked last, since it may need a read.
	offered := func(m *store.ListedQuery) (bool, error) {
		if !live(m) || !askable(m) {
			return false, nil
		}
		return mayOpen(&m.Drop)
	}

	var kept []store.ListedQuery
	nextCursor := ""
	switch {
	case everything:
		// Read on past what the caller may not open, until a page is full and one more is seen.
	all:
		for {
			rows, err := repo.ListedAll(ctx, now, listedPage, afterSlug, afterName)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			for i := range rows {
				ok, err := offered(&rows[i])
				if err != nil {
					writeErr(w, r, err)
					return
				}
				if !ok {
					continue
				}
				if len(kept) == maxListedAll {
					// Where the page ended, as the last row the caller got: nothing they may not
					// open is counted into it.
					last := &kept[len(kept)-1]
					nextCursor = listedCursor(last.Drop.Slug, last.Query.Name)
					break all
				}
				kept = append(kept, rows[i])
			}
			if len(rows) < listedPage {
				break
			}
			afterSlug, afterName = rows[len(rows)-1].Drop.Slug, rows[len(rows)-1].Query.Name
		}
	case vague:
		// Too little to search by lists nothing, with or without a drop: the hint says what to pass.
	case slug != "" && question == "":
		// A drop the caller may not open, or that is not there, lists nothing: the two read alike.
		d, err := h.Store.Drops().GetBySlug(ctx, slug)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeErr(w, r, err)
			return
		}
		if err == nil {
			ok, err := mayOpen(d)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			if ok {
				rows, err := repo.ListedByDrop(ctx, d.ID, now)
				if err != nil {
					writeErr(w, r, err)
					return
				}
				for i := range rows {
					// The drop beside each row is the one its query was read with, which may no
					// longer be the drop that was opened above.
					ok, err := offered(&rows[i])
					if err != nil {
						writeErr(w, r, err)
						return
					}
					if ok {
						kept = append(kept, rows[i])
					}
				}
			}
		}
	case question != "":
		// With a drop, the search is of that drop alone. One that is not there matches nothing.
		within := ""
		if slug != "" {
			d, err := h.Store.Drops().GetBySlug(ctx, slug)
			if errors.Is(err, store.ErrNotFound) {
				break
			}
			if err != nil {
				writeErr(w, r, err)
				return
			}
			within = d.ID
		}
		search := func(limit, offset int) ([]store.ListedQuery, error) {
			if within != "" {
				return repo.SearchListedIn(ctx, within, question, now, limit, offset)
			}
			return repo.SearchListed(ctx, question, now, limit, offset)
		}
		perDrop := map[string]int{}
		// The search is read on until the answer is full or its matches run out, so what the caller
		// may not open never hides what they may.
	pages:
		for page := 0; ; page++ {
			rows, err := search(listedPage, page*listedPage)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			for _, row := range rows {
				if slug != "" && row.Drop.Slug != slug {
					continue
				}
				if perDrop[row.Drop.ID] >= maxListedPerDrop {
					continue
				}
				ok, err := offered(&row)
				if err != nil {
					writeErr(w, r, err)
					return
				}
				if !ok {
					continue
				}
				perDrop[row.Drop.ID]++
				kept = append(kept, row)
				if len(kept) == maxListedMatches || (within != "" && len(kept) == maxListedPerDrop) {
					break pages
				}
			}
			if len(rows) < listedPage {
				break
			}
		}
	}

	out := ListedQueryMatchesRepr{Matches: []ListedQueryRepr{}, NextCursor: nextCursor}
	owners, err := h.listedOwners(r, kept)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	for i := range kept {
		m, err := h.listedRepr(r, &kept[i], owners)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		out.Matches = append(out.Matches, m)
	}
	if len(out.Matches) == 0 {
		switch {
		case everything:
			out.Hint = "No drop you can open lists a query."
		case vague || (question == "" && slug == ""):
			out.Hint = "Pass a question in a few plain words, a drop's slug to see every query it lists, or neither to see every query you can ask."
		case question == "":
			out.Hint = "No drop you can open by that slug lists a query. Pass a question to search every drop you can open."
		default:
			out.Hint = "No listed query matches a word of that question. The search reads a query's name, its description and its drop's title, so try other words, or ask with no question to see every query you can ask."
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// listedOwners reads the owners of the matches' drops in one round trip.
func (h *handlers) listedOwners(r *http.Request, rows []store.ListedQuery) (map[string]*store.User, error) {
	var ids []string
	for i := range rows {
		if !slices.Contains(ids, rows[i].Drop.OwnerID) {
			ids = append(ids, rows[i].Drop.OwnerID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return h.Store.Users().GetMany(r.Context(), ids)
}

// listedCursor is where a page of everything ended: the drop's slug and the query's name of its
// last row. listedCursorOf reads one back, and is false for anything else.
func listedCursor(slug, name string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(slug + "\n" + name))
}

func listedCursorOf(c string) (slug, name string, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", "", false
	}
	slug, name, ok = strings.Cut(string(b), "\n")
	return slug, name, ok && slug != "" && name != "" && !strings.ContainsAny(slug+name, "\n\x00")
}

// listedRepr is one match as the caller sees it.
func (h *handlers) listedRepr(r *http.Request, m *store.ListedQuery, owners map[string]*store.User) (ListedQueryRepr, error) {
	src, q := &m.Source, &m.Query
	out := ListedQueryRepr{Drop: ListedDropRepr{Slug: m.Drop.Slug}, Query: q.Name, Source: src.Name, Kind: sqlKind,
		Description: q.Description, Inputs: []connector.Param{}, Availability: mcpkind.Ready}
	if m.Drop.Name != nil {
		out.Drop.Title = *m.Drop.Name
	}
	if u := owners[m.Drop.OwnerID]; u != nil {
		out.Drop.Owner = u.Name
	}
	var params []connector.Param
	if len(q.Params) > 0 {
		if err := json.Unmarshal(q.Params, &params); err != nil {
			return out, err
		}
	}
	// A viewer parameter is the caller's own, filled by the server: it is nothing to pass.
	for _, p := range params {
		if !slices.Contains(q.ViewerParams, p.Name) {
			out.Inputs = append(out.Inputs, p)
		}
	}
	if src.Kind == sqlKind {
		return out, nil
	}
	if connector.BuiltIn(src) {
		// The drop's own documents: whoever may open the drop may ask.
		out.Kind = connector.DocsKind
		var def connector.DocsDef
		if err := json.Unmarshal(q.Docs, &def); err != nil {
			return out, err
		}
		out.Collection = def.Collection
		return out, nil
	}
	out.Kind = "mcp"
	ra, err := connector.ResolveAccess(r.Context(), h.Store, connector.Call{DropID: m.Drop.ID, Source: src, Query: q, VisitorID: principal(r).UserID})
	if err != nil {
		return out, err
	}
	if ra.Access == "none" {
		return out, nil
	}
	out.Availability = mcpkind.ConnectRequired
	if h.Admin.MCP != nil {
		if out.Availability, err = h.Admin.MCP.Availability(r.Context(), src, ra.Member); err != nil {
			return out, err
		}
	}
	if out.Availability != mcpkind.Ready {
		out.ConnectURL = h.PublicOrigin + "/connections"
	}
	return out, nil
}

// setListingDenial is PUT and DELETE /api/v1/admin/drops/{slug}/queries/{name}/listing-denial: an
// admin stops a listed query being offered to members' agents, or offers it again. The drop's
// page is not touched.
func (h *handlers) setListingDenial(deny bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.adminConnectors(w, r) {
			return
		}
		slug, name := r.PathValue("slug"), r.PathValue("name")
		var err error
		if deny {
			var body struct {
				Reason string `json:"reason"`
			}
			// One object and nothing after it: a body cut short, or one with more behind it, must not
			// deny a listing and wipe the reason it had.
			// The size is that of the body as it was sent, so a long tail is refused and not cut off.
			raw, rerr := io.ReadAll(io.LimitReader(r.Body, 4096+1))
			tooLong := len(raw) > 4096
			raw = bytes.TrimSpace(raw)
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			ended := func() bool { _, err := dec.Token(); return errors.Is(err, io.EOF) }
			if rerr != nil || tooLong || len(raw) == 0 || raw[0] != '{' || dec.Decode(&body) != nil || !ended() {
				WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"reason": "..."} or {}.`)
				return
			}
			err = h.Admin.DenyListing(r.Context(), h.actorOf(r), slug, name, body.Reason)
		} else {
			err = h.Admin.AllowListing(r.Context(), h.actorOf(r), slug, name)
		}
		var ie *admin.InputError
		switch {
		case errors.As(err, &ie):
			WriteProblem(w, r, http.StatusBadRequest, "Invalid reason", ie.Msg)
			return
		case err != nil:
			writeErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
