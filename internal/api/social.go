package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The reactions of spec section 8. Likes and comments are visible to everyone who can see the drop;
// a bookmark is private to the member who made it and appears nowhere in anyone else's answer.
//
// Every route here resolves the drop through dropFor first, and that is load-bearing twice over. It
// is what makes a drop the caller may not see answer 404, the same as a drop that never existed, and
// it is also what keeps a write against a drop id that does not exist out of the store, where the
// foreign key would surface as a driver error rather than as an answer. A soft-deleted drop is
// refused by the same call, because GetBySlug does not return deleted rows: reacting to a drop that
// has been deleted is reacting to something no visitor can open, and the reaper takes the rows with
// the drop anyway.

// reaction is the one shape the four like and bookmark routes share: resolve the drop under the
// visibility rule, write idempotently, answer 204. A repeated write is not an error, so a client
// that retries after a dropped answer sees the same 204 as the first attempt.
func (h *handlers) reaction(w http.ResponseWriter, r *http.Request, write func(tx store.Store, dropID, userID string, at time.Time) error) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	if err := h.activeWrite(r, drop, func(tx store.Store) error { return write(tx, drop.ID, principal(r).UserID, h.Now()) }); err != nil {
		writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) like(w http.ResponseWriter, r *http.Request) {
	h.reaction(w, r, func(tx store.Store, dropID, userID string, at time.Time) error {
		return tx.Social().Like(r.Context(), dropID, userID, at)
	})
}

func (h *handlers) unlike(w http.ResponseWriter, r *http.Request) {
	h.reaction(w, r, func(tx store.Store, dropID, userID string, _ time.Time) error {
		return tx.Social().Unlike(r.Context(), dropID, userID)
	})
}

func (h *handlers) bookmark(w http.ResponseWriter, r *http.Request) {
	h.reaction(w, r, func(tx store.Store, dropID, userID string, at time.Time) error {
		return tx.Social().Bookmark(r.Context(), dropID, userID, at)
	})
}

func (h *handlers) unbookmark(w http.ResponseWriter, r *http.Request) {
	h.reaction(w, r, func(tx store.Store, dropID, userID string, _ time.Time) error {
		return tx.Social().Unbookmark(r.Context(), dropID, userID)
	})
}

func (b *reprBuilder) comment(ctx context.Context, c *store.Comment) CommentRepr {
	out := CommentRepr{ID: c.ID, Author: b.owner(ctx, c.UserID), Body: c.Body, CreatedAt: c.CreatedAt, ParentID: c.ParentID, Replies: []CommentRepr{}, Version: c.Version,
		Anchor: c.Anchor, Number: c.Number, ChangeRequest: c.ChangeRequest, Mentions: []OwnerRepr{}, Reactions: b.reactionsOf(ctx, c.ID), EditedAt: c.EditedAt}
	for _, id := range c.Mentions {
		out.Mentions = append(out.Mentions, b.owner(ctx, id))
	}
	if c.Via != "" {
		via := c.Via
		out.Via = &via
	}
	if c.ResolvedAt != nil && c.ResolvedBy != nil {
		out.Resolved = &ResolvedRepr{By: b.owner(ctx, *c.ResolvedBy), At: *c.ResolvedAt, Version: c.ResolvedVersion}
	}
	return out
}

// thread is a top-level comment with its replies, oldest first.
func (b *reprBuilder) thread(ctx context.Context, t *store.CommentThread) CommentRepr {
	out := b.comment(ctx, &t.Comment)
	for i := range t.Replies {
		out.Replies = append(out.Replies, b.comment(ctx, &t.Replies[i]))
	}
	return out
}

// listComments is a page of a drop's comments, oldest first, for anyone who may see the drop.
func (h *handlers) listComments(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	opts, ok := pageOptions(w, r)
	if !ok {
		return
	}
	switch r.URL.Query().Get("openChangeRequests") {
	case "", "false":
	case "true":
		opts.OpenChangeRequests = true
	default:
		WriteProblem(w, r, http.StatusBadRequest, "Invalid openChangeRequests", "openChangeRequests is true or false.")
		return
	}
	switch r.URL.Query().Get("order") {
	case "", "oldest":
	case "activity":
		opts.ByActivity = true
	default:
		WriteProblem(w, r, http.StatusBadRequest, "Invalid order", "order is oldest or activity.")
		return
	}
	page, err := h.Store.Social().ListComments(r.Context(), drop.ID, opts)
	// The member's agent has now read comments, so the viewer's hint stops pointing at it (design
	// 2026-10-24 section 5.4). One cheap UPDATE per MCP listing, which writes only the first time; a
	// failure is logged rather than failing the read.
	if p := principal(r); err == nil && clientSource(r, p) == obs.SourceMCP {
		if merr := h.Store.Users().MarkAgentReadComments(r.Context(), p.UserID, h.Now()); merr != nil {
			h.logger().Error("the agent read marker could not be written", "user", p.UserID, "error", merr)
		}
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	b := h.repr(r)
	b.loadThreads(r.Context(), page.Items)
	out := PageRepr[CommentRepr]{Items: make([]CommentRepr, 0, len(page.Items)), NextCursor: page.NextCursor}
	for i := range page.Items {
		out.Items = append(out.Items, b.thread(r.Context(), &page.Items[i]))
	}
	writeJSON(w, http.StatusOK, out)
}

// wireBytesPerTextByte bounds how much longer the JSON form of a piece of text can be than the text
// itself, and it is what a request reader carrying one is sized by. Every such cap counts decoded
// bytes, so the reader has to admit the longest encoding of a body that is exactly at the cap, and
// the longest is a six-character \uXXXX escape standing for a single decoded byte. That is not a
// contrived shape: a client that escapes everything outside ASCII, which Python's json.dumps does by
// default, sends six wire bytes for each of the two bytes a Norwegian character decodes to and for
// each of the three a CJK character does. A reader bounded by the cap itself would cut such a body
// off mid-string, and the client would be told its JSON was malformed when the only thing wrong was
// the reader.
const wireBytesPerTextByte = 6

// textEnvelopeBytes is the slack above the text itself: the object around it, the field name and
// whatever whitespace a client pretty-prints with.
const textEnvelopeBytes = 1024

// jsonTextLimit is how many wire bytes a reader may take for a body whose one text field is capped at
// maxBytes decoded bytes. It exists so that the length check inside the handler is the only thing
// enforcing the cap: a reader sized at the cap itself would truncate a body the cap would have
// accepted, and the request would be refused for the wrong reason.
func jsonTextLimit(maxBytes int) int64 {
	return int64(maxBytes)*wireBytesPerTextByte + textEnvelopeBytes
}

// allowedControl reports whether r is one of the control characters a comment may carry. A comment is
// multi-line text, so a newline and a tab belong in it, and a carriage return does too rather than
// refusing a client whose line endings are CRLF. Everything else below U+0020, and U+007F, is
// refused: those characters do nothing a reader can see, and one of them, NUL, is refused outright by
// a Postgres text column, so a body carrying one would leave this handler as a 500 rather than as the
// 400 every other bad body gets.
func allowedControl(r rune) bool { return r == '\n' || r == '\r' || r == '\t' }

func hasDisallowedControl(s string) bool {
	for _, r := range s {
		if !allowedControl(r) && (r < 0x20 || r == 0x7f) {
			return true
		}
	}
	return false
}

// addComment stores text and nothing else. The body is trimmed and capped in bytes, because the cap
// is a storage bound and not a typography rule; the dashboard shows the same number, which
// GET /api/v1/instance carries as social.maxCommentBytes. The length check is the only thing that
// enforces the cap: the reader above it is sized so that it can never truncate a body the cap would
// have accepted.
//
// The id is a ULID because the comment cursor carries it: the store's decoder refuses an id that is
// not 26 characters, so an id of any other shape would page once and then reject its own cursor.
func (h *handlers) addComment(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Body     string          `json:"body"`
		ParentID string          `json:"parentId"`
		Anchor   json.RawMessage `json:"anchor"`
		// ChangeRequest marks a comment that asks for a fix (design 2026-10-24 section 15).
		ChangeRequest bool `json:"changeRequest"`
		// Mentions are the ids of the members the comment tags (design 2026-10-24 section 17).
		Mentions []string `json:"mentions"`
	}
	// The reader is sized for the comment, an anchor and the mentions at their limits, escaped on the wire.
	if err := json.NewDecoder(io.LimitReader(r.Body, jsonTextLimit(h.MaxCommentBytes+anchorMaxBytes+mentionsMaxBytes))).Decode(&body); err != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"body": "text", "parentId": "optional, the comment this answers", "anchor": "optional, the spots on the page", "changeRequest": "optional, true for a change request", "mentions": "optional, the ids of the people tagged"}.`)
		return
	}
	if len(body.Mentions) > maxMentions {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A comment mentions at most "+strconv.Itoa(maxMentions)+" people.")
		return
	}
	text, ok := h.commentText(w, r, body.Body)
	if !ok {
		return
	}
	if body.ChangeRequest && body.ParentID != "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A reply is never a change request.")
		return
	}
	// A pin belongs to a top-level comment only (design 2026-10-24 section 5.3).
	var anchor json.RawMessage
	if len(body.Anchor) > 0 && string(body.Anchor) != "null" {
		if body.ParentID != "" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid anchor", "A reply cannot be pinned.")
			return
		}
		a, err := validateAnchor(body.Anchor)
		if err != nil {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid anchor",
				"Give each spot a path, selector, tag and text. Supply box and width together or omit both. Use additional for up to seven more spots on the same path, each with a different selector.")
			return
		}
		anchor = a
	}
	version, err := h.liveVersion(r.Context(), drop)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	mentions, err := h.mentionsFor(r.Context(), drop, body.Mentions)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	p := principal(r)
	c := &store.Comment{ID: ulid.Make().String(), DropID: drop.ID, UserID: p.UserID, Body: text, CreatedAt: h.Now(),
		Version: version, Via: h.viaOf(r, p), Anchor: anchor, ChangeRequest: body.ChangeRequest, Mentions: mentions}
	// A reply answers one top-level comment of this drop, one level deep (design 2026-10-18 section
	// 3). A parent that is missing, another drop's, or itself a reply is one 400, so the id in the
	// body cannot reach another drop's thread through a drop the caller can see.
	if body.ParentID != "" {
		parent, err := h.commentByRef(r.Context(), drop, body.ParentID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeErr(w, r, err)
			return
		}
		if err != nil || parent.DropID != drop.ID || parent.ParentID != nil {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid reply", "parentId must name a top-level comment on this drop.")
			return
		}
		c.ParentID = &parent.ID
	}
	// The comment and the notifications it causes are one write (design 2026-10-24 section 11).
	kind := store.NotifyComment
	if c.ParentID != nil {
		kind = store.NotifyReply
	} else if c.ChangeRequest {
		kind = store.NotifyChangeRequest
	}
	err = h.activeWrite(r, drop, func(tx store.Store) error {
		if err := tx.Social().AddComment(r.Context(), c); err != nil {
			return err
		}
		if err := h.notify(r.Context(), tx, kind, drop, c, p.UserID, c.CreatedAt); err != nil {
			return err
		}
		if len(c.Mentions) == 0 {
			return nil
		}
		return h.notify(r.Context(), tx, store.NotifyMention, drop, c, p.UserID, c.CreatedAt)
	})
	if err != nil {
		if errors.Is(err, store.ErrNoParent) {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid reply", "parentId must name a top-level comment on this drop.")
			return
		}
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, h.repr(r).comment(r.Context(), c))
}

// commentText is a comment's body trimmed, or false after answering the 400 for one that is empty,
// over the byte cap or carrying a control character. Writing and editing share it.
func (h *handlers) commentText(w http.ResponseWriter, r *http.Request, raw string) (string, bool) {
	text := strings.TrimSpace(raw)
	if text == "" || len(text) > h.MaxCommentBytes {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment",
			"body is required and is at most "+strconv.Itoa(h.MaxCommentBytes)+" bytes.")
		return "", false
	}
	if hasDisallowedControl(text) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment",
			"body must not contain control characters; a newline, a carriage return and a tab are the exceptions.")
		return "", false
	}
	return text, true
}

// editComment is the author's alone: not the drop's owner, an editor or an admin, since an edit puts
// words in the author's name. A field left out keeps its value. Only the people the edit newly tags
// are notified, of a mention; nobody else hears of an edit, and no earlier text is kept. A change
// request made conversation loses its resolution, since only a change request is resolved.
func (h *handlers) editComment(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Body          *string   `json:"body"`
		ChangeRequest *bool     `json:"changeRequest"`
		Mentions      *[]string `json:"mentions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, jsonTextLimit(h.MaxCommentBytes+mentionsMaxBytes))).Decode(&body); err != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"body": "optional, the new text", "changeRequest": "optional, true for a change request", "mentions": "optional, the ids of the people tagged"}.`)
		return
	}
	c, ok := h.commentOf(w, r, drop)
	if !ok {
		return
	}
	p := principal(r)
	if c.UserID != p.UserID {
		WriteProblem(w, r, http.StatusForbidden, "Forbidden", "Only the comment's author can edit it.")
		return
	}
	e := store.CommentEdit{Body: c.Body, Mentions: c.Mentions, ChangeRequest: c.ChangeRequest}
	if body.Body != nil {
		if e.Body, ok = h.commentText(w, r, *body.Body); !ok {
			return
		}
	}
	if body.ChangeRequest != nil {
		if *body.ChangeRequest && c.ParentID != nil {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A reply is never a change request.")
			return
		}
		e.ChangeRequest = *body.ChangeRequest
	}
	if body.Mentions != nil {
		if len(*body.Mentions) > maxMentions {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A comment mentions at most "+strconv.Itoa(maxMentions)+" people.")
			return
		}
		mentions, err := h.mentionsFor(r.Context(), drop, *body.Mentions)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		e.Mentions = mentions
	}
	// The people tagged now who were not before; a mention kept or taken back notifies nobody.
	before := map[string]bool{}
	for _, id := range c.Mentions {
		before[id] = true
	}
	var added []string
	for _, id := range e.Mentions {
		if !before[id] {
			added = append(added, id)
		}
	}
	now := h.Now()
	err := h.activeWrite(r, drop, func(tx store.Store) error {
		if err := tx.Social().EditComment(r.Context(), c.ID, e, now); err != nil {
			return err
		}
		if len(added) == 0 {
			return nil
		}
		edited := *c
		edited.Body, edited.Mentions = e.Body, added
		return h.notify(r.Context(), tx, store.NotifyMention, drop, &edited, p.UserID, now)
	})
	if err != nil {
		if errors.Is(err, store.ErrIsReply) {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A reply is never a change request.")
			return
		}
		writeErr(w, r, err)
		return
	}
	if c.ParentID == nil {
		h.writeThread(w, r, c.ID)
		return
	}
	h.writeReply(w, r, c.ID)
}

// writeReply answers one reply with its reactions, as the listing renders it inside its thread.
func (h *handlers) writeReply(w http.ResponseWriter, r *http.Request, id string) {
	c, err := h.Store.Social().GetComment(r.Context(), id)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	b := h.repr(r)
	b.loadThreads(r.Context(), []store.CommentThread{{Comment: *c}})
	writeJSON(w, http.StatusOK, b.comment(r.Context(), c))
}

// deleteComment is the author's or an admin's, and the deletion is a hard one: the row goes. A
// comment that is not this drop's is a 404, so the id in the path cannot reach another drop's thread
// through a drop the caller can see.
func (h *handlers) deleteComment(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	c, ok := h.commentOf(w, r, drop)
	if !ok {
		return
	}
	p := principal(r)
	// Only the author and admins delete a comment. The drop's owner and its editors moderate by
	// resolving, never by removing someone else's words.
	if c.UserID != p.UserID && !p.Admin {
		WriteProblem(w, r, http.StatusForbidden, "Forbidden", "Only the comment's author or an admin can delete it.")
		return
	}
	if err := h.activeWrite(r, drop, func(tx store.Store) error { return tx.Social().DeleteComment(r.Context(), c.ID) }); err != nil {
		writeErr(w, r, err)
		return
	}
	// An author removing their own words is theirs to do and nobody's question later; an admin
	// removing someone else's is the one a person may ask about.
	if c.UserID != p.UserID {
		h.event(r, "comment.delete", "comment", c.ID, map[string]any{"author": c.UserID, "drop": drop.Slug})
	}
	w.WriteHeader(http.StatusNoContent)
}

// liveVersion is the drop's current deploy's number, or nil when nothing is live.
func (h *handlers) liveVersion(ctx context.Context, d *store.Drop) (*int, error) {
	if d.CurrentDeployID == nil {
		return nil, nil
	}
	dep, err := h.Store.Deploys().Get(ctx, *d.CurrentDeployID)
	if err != nil {
		return nil, err
	}
	v := dep.Version
	return &v, nil
}

// viaOf names the agent client a write came through (design 2026-10-24 section 5.5): the OAuth
// sign-in's client for an MCP request on an access token, "MCP" for any other MCP request, and ""
// for everything else. A sign-in that cannot be read falls back to "MCP": the label is a courtesy,
// and a comment is not refused over it.
func (h *handlers) viaOf(r *http.Request, p auth.Principal) string {
	if clientSource(r, p) != obs.SourceMCP {
		return ""
	}
	if p.GrantID != "" {
		if g, err := h.Store.OAuthGrants().Get(r.Context(), p.GrantID); err == nil && g.ClientName != "" {
			return g.ClientName
		}
	}
	return "MCP"
}

// resolveComment and reopenComment are the author's, or anyone's who may edit the drop (owner,
// editor, admin), as deleting is (design 2026-10-24 section 4.2). Both are idempotent and answer the
// comment with its replies. Only a change is an event, so a repeat writes no second line.
func (h *handlers) resolveComment(w http.ResponseWriter, r *http.Request) {
	h.setResolved(w, r, true)
}

func (h *handlers) reopenComment(w http.ResponseWriter, r *http.Request) {
	h.setResolved(w, r, false)
}

func (h *handlers) setResolved(w http.ResponseWriter, r *http.Request, resolve bool) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	c, ok := h.commentOf(w, r, drop)
	if !ok {
		return
	}
	if c.ParentID != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "A reply is not resolved: resolve the comment it answers.")
		return
	}
	if !c.ChangeRequest {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid comment", "Only a change request is resolved; this comment is conversation.")
		return
	}
	p := principal(r)
	if !h.mayModerate(w, r, p, drop, c) {
		return
	}
	var version *int
	var err error
	if resolve {
		if version, err = h.liveVersion(r.Context(), drop); err != nil {
			writeErr(w, r, err)
			return
		}
	}
	// The change and the author's notification are one write; only a change notifies.
	var changed bool
	now := h.Now()
	err = h.activeWrite(r, drop, func(tx store.Store) error {
		kind := store.NotifyReopened
		var werr error
		if resolve {
			kind = store.NotifyResolved
			changed, werr = tx.Social().Resolve(r.Context(), c.ID, p.UserID, version, now)
		} else {
			changed, werr = tx.Social().Reopen(r.Context(), c.ID)
		}
		if werr != nil || !changed {
			return werr
		}
		return h.notify(r.Context(), tx, kind, drop, c, p.UserID, now)
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if changed {
		name := "comment.reopen"
		if resolve {
			name = "comment.resolve"
		}
		h.event(r, name, "comment", c.ID, map[string]any{"author": c.UserID, "drop": drop.Slug})
	}
	h.writeThread(w, r, c.ID)
}

// commentByRef is a comment by its id, or, when ref is all digits, by its number on drop (design
// 2026-11-14 section 1.1). A ULID is never all digits, so the two cannot be confused.
func (h *handlers) commentByRef(ctx context.Context, drop *store.Drop, ref string) (*store.Comment, error) {
	if n, ok := commentNumber(ref); ok {
		return h.Store.Social().GetCommentByNumber(ctx, drop.ID, n)
	}
	return h.Store.Social().GetComment(ctx, ref)
}

// commentNumber is ref as a comment number: 1 to 9 digits, no sign, no leading zero.
func commentNumber(ref string) (int, bool) {
	if ref == "" || len(ref) > 9 || ref[0] == '0' {
		return 0, false
	}
	n := 0
	for _, r := range ref {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// commentOf reads the path's comment, a 404 when it is missing or another drop's, so the id cannot
// reach another drop's thread through a drop the caller can see.
func (h *handlers) commentOf(w http.ResponseWriter, r *http.Request, drop *store.Drop) (*store.Comment, bool) {
	c, err := h.commentByRef(r.Context(), drop, r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return nil, false
	}
	if c.DropID != drop.ID {
		writeErr(w, r, store.ErrNotFound)
		return nil, false
	}
	return c, true
}

// mayModerate is the author, or anyone who may edit the drop: who may resolve or reopen a change
// request. It answers the refusal itself. Deleting is narrower, the author or an admin.
func (h *handlers) mayModerate(w http.ResponseWriter, r *http.Request, p auth.Principal, drop *store.Drop, c *store.Comment) bool {
	if c.UserID == p.UserID {
		return true
	}
	can, err := access.CanEdit(r.Context(), h.Store.Grants(), p, drop)
	if err != nil {
		h.logger().Error("edit access could not be decided", "slug", drop.Slug, "error", err)
		writeErr(w, r, err)
		return false
	}
	if !can {
		writeErr(w, r, deploy.ErrForbidden)
		return false
	}
	return true
}

// writeThread answers a top-level comment with its replies, as the listing renders it.
func (h *handlers) writeThread(w http.ResponseWriter, r *http.Request, id string) {
	c, err := h.Store.Social().GetComment(r.Context(), id)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	replies, err := h.Store.Social().ListReplies(r.Context(), id)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	t := store.CommentThread{Comment: *c, Replies: replies}
	b := h.repr(r)
	b.loadThreads(r.Context(), []store.CommentThread{t})
	writeJSON(w, http.StatusOK, b.thread(r.Context(), &t))
}

// myBookmarks lists the caller's own bookmarked drops, newest bookmark first. It is the caller's
// alone: the user id the store filters on is the principal's, never a parameter, so there is no
// spelling of this request that reads someone else's bookmarks. The listing is filtered to what the
// caller may still see, so a bookmark on a drop later made private drops out of it rather than
// naming a drop they can no longer open.
func (h *handlers) myBookmarks(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	opts, ok := pageOptions(w, r)
	if !ok {
		return
	}
	// An admin sees every drop, so filtering their listing would only cost a clause.
	if !p.Admin {
		opts.VisibleTo = p.UserID
	}
	page, err := h.Store.Social().ListBookmarked(r.Context(), p.UserID, opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, PageRepr[DropRepr]{Items: h.repr(r).drops(r.Context(), page.Items), NextCursor: page.NextCursor})
}
