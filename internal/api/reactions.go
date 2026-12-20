package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// Emoji reactions on comments and replies (design 2026-11-09). A reaction is one of a fixed set of
// eight, sent and stored by name; the app draws the emoji. Anyone who may see the drop may react,
// the rule commenting has, and reacting is not activity: it moves no thread in the activity order,
// changes no count and writes no notification.

// reactionNames is the set and its order: the order the picker shows and every comment's reactions
// are answered in, so a reaction never changes place as counts change.
var reactionNames = []string{"thumbsup", "heart", "laugh", "tada", "surprised", "eyes", "pray", "rocket"}

// reactionByLimit is how many of the people who gave an emoji a comment's answer names.
const reactionByLimit = 10

func (h *handlers) addReaction(w http.ResponseWriter, r *http.Request) {
	h.commentReaction(w, r, func(tx store.Store, commentID, userID, emoji string, at time.Time) error {
		return tx.Social().React(r.Context(), commentID, userID, emoji, at)
	})
}

func (h *handlers) removeReaction(w http.ResponseWriter, r *http.Request) {
	h.commentReaction(w, r, func(tx store.Store, commentID, userID, emoji string, _ time.Time) error {
		return tx.Social().Unreact(r.Context(), commentID, userID, emoji)
	})
}

// commentReaction resolves the drop under the visibility rule and the comment on that drop (a
// comment of another drop is 404, as for resolving), checks the name, writes idempotently and
// answers 204, so a retried request sees what the first one did.
func (h *handlers) commentReaction(w http.ResponseWriter, r *http.Request, write func(tx store.Store, commentID, userID, emoji string, at time.Time) error) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	c, ok := h.commentOf(w, r, drop)
	if !ok {
		return
	}
	emoji := r.PathValue("emoji")
	if !slices.Contains(reactionNames, emoji) {
		WriteProblem(w, r, http.StatusBadRequest, "Unknown reaction", "A reaction is one of "+strings.Join(reactionNames, ", ")+".")
		return
	}
	if err := h.activeWrite(r, drop, func(tx store.Store) error { return write(tx, c.ID, principal(r).UserID, emoji, h.Now()) }); err != nil {
		writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// threadIDs is every comment and reply id in these threads, for loadReactions.
func threadIDs(threads []store.CommentThread) []string {
	ids := make([]string, 0, len(threads))
	for _, t := range threads {
		ids = append(ids, t.ID)
		for _, rp := range t.Replies {
			ids = append(ids, rp.ID)
		}
	}
	return ids
}

// threadPeople is everyone the comment answers for these threads will name: authors, the people
// mentioned, who resolved a thread and, from what loadReactions read, who reacted.
func (b *reprBuilder) threadPeople(threads []store.CommentThread) []string {
	var ids []string
	add := func(c *store.Comment) {
		ids = append(ids, c.UserID)
		ids = append(ids, c.Mentions...)
		if c.ResolvedBy != nil {
			ids = append(ids, *c.ResolvedBy)
		}
		for _, x := range b.reactions[c.ID] {
			ids = append(ids, x.UserID)
		}
	}
	for i := range threads {
		add(&threads[i].Comment)
		for j := range threads[i].Replies {
			add(&threads[i].Replies[j])
		}
	}
	return ids
}

// loadThreads reads what a page of threads needs before it is rendered: its reactions in one query,
// then everyone it names in one more.
func (b *reprBuilder) loadThreads(ctx context.Context, threads []store.CommentThread) {
	b.loadReactions(ctx, threadIDs(threads))
	b.loadUsers(ctx, b.threadPeople(threads))
}

// loadReactions reads the reactions of these comments in one call. A failure is logged and the
// comments are answered with none, as loadSocial degrades: the comments are still the answer.
func (b *reprBuilder) loadReactions(ctx context.Context, commentIDs []string) {
	rows, err := b.st.Social().ListReactions(ctx, commentIDs)
	if err != nil {
		b.log.Error("comment reactions could not be read", "comments", len(commentIDs), "error", err)
		return
	}
	for _, x := range rows {
		b.reactions[x.CommentID] = append(b.reactions[x.CommentID], x)
	}
}

// reactionsOf is one comment's reactions from what loadReactions read, in reactionNames order, each
// with the first ten people oldest first.
func (b *reprBuilder) reactionsOf(ctx context.Context, commentID string) []ReactionRepr {
	out := []ReactionRepr{}
	rows := b.reactions[commentID]
	for _, name := range reactionNames {
		var given []store.Reaction
		for _, x := range rows {
			if x.Emoji == name {
				given = append(given, x)
			}
		}
		if len(given) == 0 {
			continue
		}
		slices.SortStableFunc(given, func(a, c store.Reaction) int { return a.At.Compare(c.At) })
		rep := ReactionRepr{Emoji: name, Count: len(given), By: []OwnerRepr{}}
		for i, x := range given {
			if x.UserID == b.viewerID {
				rep.Mine = true
			}
			if i < reactionByLimit {
				rep.By = append(rep.By, b.owner(ctx, x.UserID))
			}
		}
		out = append(out, rep)
	}
	return out
}
