package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The JSON shapes are spec section 10. Timestamps marshal as RFC 3339 in UTC, which is what the
// store hands back.

type UserRepr struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Picture string `json:"picture,omitempty"`
	Admin   bool   `json:"admin"`
	Bio     string `json:"bio"`
	// AvatarURL is where the uploaded picture is served, or null when there is none. It is a pointer
	// rather than an omitted empty string because the dashboard chooses between it and Picture, and
	// "absent" and "none uploaded" have to be the same answer for that choice to be made once.
	AvatarURL *string `json:"avatarUrl"`
}

// ProfileRepr is a member as anyone may see them. Picture is the identity provider's URL and
// AvatarURL the uploaded one; the dashboard prefers the second. Admin says whether they run the
// instance, so a reader knows whom to ask. DropCount counts what the caller may see, so it agrees with
// the list under it.
type ProfileRepr struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Picture   string    `json:"picture,omitempty"`
	Admin     bool      `json:"admin"`
	AvatarURL *string   `json:"avatarUrl"`
	Bio       string    `json:"bio"`
	DropCount int       `json:"dropCount"`
	CreatedAt time.Time `json:"createdAt"`
}

// avatarURL is where a member's uploaded picture is served, with the hash as the cache key, or nil.
// The hash in the query is what makes the year-long private cache safe: a replaced picture is a new
// address, so nothing has to expire for the new one to be seen.
func avatarURL(u *store.User) *string {
	if u.AvatarHash == nil {
		return nil
	}
	s := "/api/v1/users/" + u.ID + "/avatar?v=" + *u.AvatarHash
	return &s
}

// userRepr renders the caller. admin comes from the principal rather than the row, because that is
// what every authorisation decision this request could still make is based on.
func userRepr(u *store.User, admin bool) UserRepr {
	return UserRepr{ID: u.ID, Email: u.Email, Name: u.Name, Picture: u.Picture, Admin: admin,
		Bio: u.Bio, AvatarURL: avatarURL(u)}
}

// MeRepr is the caller's own representation: the user, and the limits that apply to them (design
// 2026-10-18 section 5) as package limits answers them, null for no limit, which is a zero or an
// admin.
type MeRepr struct {
	UserRepr
	Limits MeLimitsRepr `json:"limits"`
	Agent  MeAgentRepr  `json:"agent"`
}

// MeAgentRepr is what the viewer's hint needs about the member's agent (design 2026-10-24 section
// 5.4): whether a sign-in is live, the newest live one's client, and whether their agent has read
// comments yet. A member who uses MCP with a personal token alone counts as not connected.
type MeAgentRepr struct {
	Connected       bool    `json:"connected"`
	ClientName      *string `json:"clientName"`
	HasReadComments bool    `json:"hasReadComments"`
}

// NotificationRepr is one line of the bell's list. CommentID is the thread's top-level comment,
// which is what the dashboard opens; Excerpt is the start of the comment that caused it.
type NotificationRepr struct {
	ID        string               `json:"id"`
	Kind      string               `json:"kind"`
	Drop      NotificationDropRepr `json:"drop"`
	CommentID string               `json:"commentId"`
	Actor     OwnerRepr            `json:"actor"`
	Count     int                  `json:"count"`
	Excerpt   string               `json:"excerpt"`
	// ThreadIsMine says the reader wrote the thread's top-level comment, so a reply line can say
	// "your comment" only when it is.
	ThreadIsMine bool      `json:"threadIsMine"`
	CreatedAt    time.Time `json:"createdAt"`
	Read         bool      `json:"read"`
	// Query is set on a query kind, which names a query and no comment.
	Query *NotificationQueryRepr `json:"query,omitempty"`
}

// NotificationQueryRepr is the query a query line is about.
type NotificationQueryRepr struct {
	Source string `json:"source"`
	Name   string `json:"name"`
}

type NotificationDropRepr struct {
	Slug string  `json:"slug"`
	Name *string `json:"name"`
}

// NotificationPageRepr is a page of notifications with the caller's whole unread count beside it,
// and the change requests among those, which turn the bell's dot amber.
type NotificationPageRepr struct {
	Items                []NotificationRepr `json:"items"`
	NextCursor           string             `json:"nextCursor,omitempty"`
	Unread               int                `json:"unread"`
	UnreadChangeRequests int                `json:"unreadChangeRequests"`
}

type MeLimitsRepr struct {
	MaxDrops     *int   `json:"maxDrops"`
	MaxLiveBytes *int64 `json:"maxLiveBytes"`
}

// OwnerRepr is the owner as it appears on a drop. It is deliberately narrower than UserRepr: any
// authenticated user may read a drop, and none of them needs another user's admin flag.
type OwnerRepr struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type DeployRepr struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	FileCount  int        `json:"fileCount"`
	TotalBytes int64      `json:"totalBytes"`
	Source     string     `json:"source"`
	Version    int        `json:"version"`
	Error      string     `json:"error,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Note is one line on what the version changes (design 2026-11-11 section 6.10).
	Note string `json:"note,omitempty"`
	// Held says, for a version asked to go live and kept as a draft, what was published since it was
	// started; absent once it could be published again (design 2026-11-11 section 6.3).
	Held *LiveMovedRepr `json:"held,omitempty"`
	Drop *DropRepr      `json:"drop,omitempty"`
}

// SocialRepr is what a drop says about reactions: the counts everyone who can see the drop sees, and
// two facts about the member who asked. A page of drops fills it from one query (D29).
//
// Its fields are store.SocialSummary's, in the same order and of the same types, so one converts to
// the other. Keep them aligned.
type SocialRepr struct {
	Likes          int  `json:"likes"`
	Comments       int  `json:"comments"`
	LikedByMe      bool `json:"likedByMe"`
	BookmarkedByMe bool `json:"bookmarkedByMe"`
	// OpenChangeRequests counts the open change requests, the only comments that are resolved (design
	// 2026-10-24 sections 5.3 and 15). Everyone who may read the comments may read their count.
	OpenChangeRequests int `json:"openChangeRequests"`
}

// CommentRepr is one remark on a drop. Body is text and nothing interprets it.
type CommentRepr struct {
	ID        string    `json:"id"`
	Author    OwnerRepr `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	// ParentID is the top-level comment a reply answers, null on a top-level comment; Replies are a
	// top-level comment's answers, oldest first, and always empty on a reply (design 2026-10-18
	// section 3).
	ParentID *string       `json:"parentId"`
	Replies  []CommentRepr `json:"replies"`
	// Version is the drop's live version when the comment was written, null when nothing was live.
	// Resolved is who resolved a top-level comment, when, and on which live version (null when
	// nothing was live), and null while it is open. Via names the agent client a comment was written
	// through, "MCP" when the client is not known, and is null for anything else (design 2026-10-24
	// sections 4.1 and 5.5).
	Version  *int          `json:"version"`
	Resolved *ResolvedRepr `json:"resolved"`
	Via      *string       `json:"via"`
	// Anchor is the pin a top-level comment was placed with, as the pin script wrote it; null on a
	// comment without a pin (design 2026-10-24 section 5.2). Number is every top-level comment's
	// number on the drop, which a pin shows; null on a reply (design 2026-11-14 section 1.1).
	Anchor json.RawMessage `json:"anchor"`
	Number *int            `json:"number"`
	// ChangeRequest marks a comment that asks for a fix; only change requests are resolved and counted
	// as unresolved (design 2026-10-24 section 15).
	ChangeRequest bool `json:"changeRequest"`
	// Mentions are the members the comment tags, in the order written (design 2026-10-24 section 17).
	Mentions []OwnerRepr `json:"mentions"`
	// Reactions are the emoji people gave the comment, in the fixed order of reactionNames, each
	// with its count, whether the viewer gave it and the first ten who did (design 2026-11-09).
	// Always an array, empty when there are none.
	Reactions []ReactionRepr `json:"reactions"`
	// EditedAt is when the author last edited the comment, null when they never have.
	EditedAt *time.Time `json:"editedAt"`
}

// ReactionRepr is one emoji on a comment: Count is everyone who gave it, By the first ten of them,
// oldest first, and Mine whether the viewer is one of them.
type ReactionRepr struct {
	Emoji string      `json:"emoji"`
	Count int         `json:"count"`
	Mine  bool        `json:"mine"`
	By    []OwnerRepr `json:"by"`
}

type ResolvedRepr struct {
	By      OwnerRepr `json:"by"`
	At      time.Time `json:"at"`
	Version *int      `json:"version"`
}

type DropRepr struct {
	State             string      `json:"state"`
	ArchivedAt        *time.Time  `json:"archivedAt,omitempty"`
	ArchiveExpiresAt  *time.Time  `json:"archiveExpiresAt,omitempty"`
	ArchivedBytes     int64       `json:"archivedBytes,omitempty"`
	ArchivedDeploy    *DeployRepr `json:"archivedDeploy,omitempty"`
	ArchiveRevision   string      `json:"archiveRevision,omitempty"`
	ArchiveMaxAgeDays int         `json:"archiveMaxAgeDays,omitempty"`
	Slug              string      `json:"slug"`
	Type              string      `json:"type"`
	URL               string      `json:"url"`
	Owner             OwnerRepr   `json:"owner"`
	Visibility        string      `json:"visibility"`
	// Role is the caller's on this drop: owner, editor, viewer, or null for a member who sees a
	// public drop with no grant. An admin's is what their ownership or grant gives them; the admin
	// flag on the session says the rest (design 2026-10-04 section 9).
	Role *string `json:"role"`
	// Name and Description are null when unset, and null for a person's "none" as well: the row's
	// empty string is the store's way of keeping the page's title out, not a value to show.
	Name          *string     `json:"name"`
	Description   *string     `json:"description"`
	Social        SocialRepr  `json:"social"`
	Retention     string      `json:"retention"`
	ExpiresAt     *time.Time  `json:"expiresAt"`
	CurrentDeploy *DeployRepr `json:"currentDeploy"`
	// WaitingVersion is the version waiting to be made live (store.DeployRepo.Waiting), null when
	// none waits. Anyone who may see the drop may list its versions, so it tells them nothing new.
	WaitingVersion *WaitingVersionRepr `json:"waitingVersion"`
	CreatedAt      time.Time           `json:"createdAt"`
	UpdatedAt      time.Time           `json:"updatedAt"`
}

// WaitingVersionRepr names a waiting version by its id, which publishes it, and its number, which
// the reader sees ("v5 waiting").
type WaitingVersionRepr struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

type PageRepr[T any] struct {
	StateCounts map[string]int `json:"stateCounts,omitempty"`
	Items       []T            `json:"items"`
	NextCursor  string         `json:"nextCursor,omitempty"`
	// Total is how many items the listing matches across all its pages, where the listing counts
	// them (the drop listing does, on its first page); absent elsewhere.
	Total *int `json:"total,omitempty"`
}

// SlugAvailabilityRepr is the answer to the name check. Suggestions is present only when the reason
// is taken, and it may be empty when nothing free was found.
type SlugAvailabilityRepr struct {
	Available   bool     `json:"available"`
	Reason      string   `json:"reason,omitempty"`
	Suggestions []string `json:"suggestions,omitempty"`
}

func deployRepr(d *store.Deploy) *DeployRepr {
	if d == nil {
		return nil
	}
	return &DeployRepr{ID: d.ID, Status: string(d.Status), FileCount: d.FileCount, TotalBytes: d.TotalBytes, Source: d.Source,
		Version: d.Version, Error: d.Error, CreatedAt: d.CreatedAt, FinishedAt: d.FinishedAt, Note: d.Note}
}

// reprBuilder resolves owners, current deploys and social summaries with per-request memoisation, so
// a page of drops owned by one user reads that user once.
//
// viewerID is the member the representation is being built for, and it is a field rather than an
// argument because every drop representation carries a social block and two of that block's four
// fields are about whoever asked. Holding it here means no caller can render a drop for nobody by
// forgetting to pass it: newReprBuilder takes it, so a handler that renders a drop has to say who is
// looking.
type reprBuilder struct {
	admin bool
	st    store.Store
	// deploys answers what a version could do now (Publishable); nil where no service is wired.
	deploys        *deploy.Service
	dropURL        func(string) string
	previewURL     func(slug string, version int) string
	viewerID       string
	log            *slog.Logger
	users          map[string]*store.User
	currentDeploys map[string]*store.Deploy
	social         map[string]store.SocialSummary
	roles          map[string]string // drop id to the viewer's grant role, "" for none, filled by loadRoles
	// waiting is drop id to its waiting version, filled by loadWaiting; a drop it has read with
	// none waiting is in waited and not here.
	waiting map[string]store.WaitingVersion
	waited  map[string]bool
	// reactions is comment id to its reactions, filled by loadReactions.
	reactions map[string][]store.Reaction
}

func newReprBuilder(st store.Store, dropURL func(string) string, previewURL func(string, int) string, viewerID string, log *slog.Logger) *reprBuilder {
	if log == nil {
		log = slog.Default()
	}
	return &reprBuilder{st: st, dropURL: dropURL, previewURL: previewURL, viewerID: viewerID, log: log,
		users: map[string]*store.User{}, currentDeploys: map[string]*store.Deploy{}, social: map[string]store.SocialSummary{}, roles: map[string]string{},
		waiting: map[string]store.WaitingVersion{}, waited: map[string]bool{}, reactions: map[string][]store.Reaction{}}
}

// repr is the builder for this request: the store, the drop URL function, the caller, who is the
// viewer every social block is answered for, and the logger a degraded rendering reports through.
func (h *handlers) repr(r *http.Request) *reprBuilder {
	b := newReprBuilder(h.Store, h.DropURL, h.PreviewURL, principal(r).UserID, h.logger())
	b.deploys = h.Deploys
	b.admin = principal(r).Admin
	return b
}

// loadUsers reads the users these ids name that the builder has not read yet, in one query, so an
// answer that names many people (a page of comments: authors, mentions, resolvers, reactors) costs one
// read rather than one per person. owner() then finds them. A failure is logged and leaves them to
// owner(), which reads them one by one and renders an unreadable row as its id.
func (b *reprBuilder) loadUsers(ctx context.Context, ids []string) {
	missing := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := b.users[id]; !ok && id != "" && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	got, err := b.st.Users().GetMany(ctx, missing)
	if err != nil {
		b.log.Error("users could not be read in one query", "users", len(missing), "error", err)
		return
	}
	for _, id := range missing {
		if u, ok := got[id]; ok {
			b.users[id] = u
		} else {
			b.users[id] = &store.User{ID: id} // no row: the id alone, as owner() renders it
		}
	}
}

// owner renders a drop's owner. A user row that cannot be read yields the id alone rather than
// failing the whole listing: the drop is still the answer to the question that was asked.
func (b *reprBuilder) owner(ctx context.Context, id string) OwnerRepr {
	u, ok := b.users[id]
	if !ok {
		var err error
		u, err = b.st.Users().Get(ctx, id)
		if err != nil {
			u = &store.User{ID: id}
		}
		b.users[id] = u
	}
	return OwnerRepr{ID: u.ID, Email: u.Email, Name: u.Name}
}

// loadDeploys reads current deploys in one query so a page does not read one row per drop. A nil
// entry records a missing row. A failed query leaves every id unresolved so drop() can still render
// the rows that point reads can reach.
func (b *reprBuilder) loadDeploys(ctx context.Context, ids []string) {
	missing := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := b.currentDeploys[id]; !ok && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	got, err := b.st.Deploys().GetMany(ctx, missing)
	if err != nil {
		b.log.Error("current deploys could not be read in one query", "deploys", len(missing), "error", err)
		return
	}
	for _, id := range missing {
		b.currentDeploys[id] = got[id]
	}
}

// loadSocial reads the summaries of the ids it has not seen yet, in one call. A summary that cannot
// be read is memoised as zeroes rather than failing the answer, for the reason owner() renders an
// unreadable user row as its id alone: the drops are still the answer to the question that was
// asked. Memoising the failure matters as much as memoising the success, because it is what keeps
// one failed query for a page from becoming one failed query per drop in it.
func (b *reprBuilder) loadSocial(ctx context.Context, ids []string) {
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := b.social[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	sums, err := b.st.Social().Summaries(ctx, missing, b.viewerID)
	if err != nil {
		// Logged rather than swallowed, because this degradation is invisible in the answer: a drop
		// whose summary could not be read is rendered exactly like a drop nobody has reacted to, so
		// without this line an outage of those tables reads as a quiet afternoon. It is an error and
		// not a warning for the reason the visibility decision is: the store did not answer.
		b.log.Error("social summaries could not be read", "drops", len(missing), "error", err)
	}
	for _, id := range missing {
		b.social[id] = sums[id] // the zero value when the query failed or the row has gone
	}
}

// loadRoles reads the viewer's grant roles for these drops in one query, so a page of drops costs one
// lookup and not one per row. The viewer's own drops need none. A store that cannot answer leaves the
// roles empty and is logged, as loadSocial does: the drop is still the answer to the question asked.
func (b *reprBuilder) loadRoles(ctx context.Context, items []store.Drop) {
	if b.viewerID == "" {
		return
	}
	missing := make([]string, 0, len(items))
	for i := range items {
		if _, ok := b.roles[items[i].ID]; !ok && items[i].OwnerID != b.viewerID {
			missing = append(missing, items[i].ID)
		}
	}
	if len(missing) == 0 {
		return
	}
	got, err := b.st.Grants().RolesFor(ctx, b.viewerID, missing)
	if err != nil {
		b.log.Error("grant roles could not be read; rendering without them", "drops", len(missing), "error", err)
	}
	// Memoised either way: a failed read is not retried for every row the page then renders.
	for _, id := range missing {
		b.roles[id] = got[id] // "" when the query failed or there is no grant
	}
}

// loadWaiting reads the waiting versions of the drops it has not read yet, in one query. A store
// that cannot answer is logged and memoised as nothing waiting, as loadSocial does.
func (b *reprBuilder) loadWaiting(ctx context.Context, ids []string) {
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		if !b.waited[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	got, err := b.st.Deploys().Waiting(ctx, missing, b.viewerID)
	if err != nil {
		b.log.Error("waiting versions could not be read; rendering without them", "drops", len(missing), "error", err)
	}
	for _, id := range missing {
		b.waited[id] = true
		if w, ok := got[id]; ok {
			b.waiting[id] = w
		}
	}
}

// drops renders a page of drops, reading every social block and every role in one query each. drop()
// renders one drop and reads that drop's alone, so a caller holding a page uses this instead.
func (b *reprBuilder) drops(ctx context.Context, items []store.Drop) []DropRepr {
	ids := make([]string, 0, len(items))
	ownerIDs := make([]string, 0, len(items))
	deployIDs := make([]string, 0, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
		ownerIDs = append(ownerIDs, items[i].OwnerID)
		if items[i].CurrentDeployID != nil {
			deployIDs = append(deployIDs, *items[i].CurrentDeployID)
		}
	}
	b.loadUsers(ctx, ownerIDs)
	b.loadDeploys(ctx, deployIDs)
	b.loadSocial(ctx, ids)
	b.loadRoles(ctx, items)
	b.loadWaiting(ctx, ids)
	out := make([]DropRepr, 0, len(items))
	for i := range items {
		out = append(out, b.drop(ctx, &items[i]))
	}
	return out
}

func (b *reprBuilder) drop(ctx context.Context, s *store.Drop) DropRepr {
	// A stored empty visibility cannot occur once the column has a default, but a Drop literal built
	// in a test or restored from an older row can carry one, and access.CanView reads that empty as
	// public. Rendering it as public keeps the two readings of the same row in agreement.
	visibility := s.Visibility
	if visibility == "" {
		visibility = store.VisibilityPublic
	}
	// The social block is filled here rather than by the handlers, so that every drop representation
	// carries it and no answer can silently drop it. A page has already loaded its summaries in one
	// query by the time this runs.
	b.loadSocial(ctx, []string{s.ID})
	r := DropRepr{Slug: s.Slug, Type: s.Type, URL: b.dropURL(s.Slug), Owner: b.owner(ctx, s.OwnerID), Visibility: visibility,
		Name: textOrNull(s.Name), Description: textOrNull(s.Description),
		Social:    SocialRepr(b.social[s.ID]),
		Retention: retention.FromDays(s.RetentionDays).String(), ExpiresAt: s.ExpiresAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
	if s.CurrentDeployID != nil {
		if d, ok := b.currentDeploys[*s.CurrentDeployID]; ok {
			r.CurrentDeploy = deployRepr(d)
		} else if d, err := b.st.Deploys().Get(ctx, *s.CurrentDeployID); err == nil {
			r.CurrentDeploy = deployRepr(d)
		}
	}
	r.State = s.State()
	if b.deploys != nil && (b.admin || b.viewerID == s.OwnerID) && (s.CurrentDeployID == nil || r.CurrentDeploy != nil) {
		r.ArchiveRevision = deploy.ArchiveRevision(s, b.deploys.ArchiveMaxAge)
		r.ArchiveMaxAgeDays = int(b.deploys.ArchiveMaxAge.Hours() / 24)
	}
	if s.ArchivedAt != nil {
		r.ArchivedAt, r.ArchiveExpiresAt, r.ArchivedBytes = s.ArchivedAt, s.ArchiveExpiresAt, s.ArchivedBytes
		r.ArchivedDeploy, r.CurrentDeploy = r.CurrentDeploy, nil
	}
	b.loadWaiting(ctx, []string{s.ID})
	if w, ok := b.waiting[s.ID]; ok {
		r.WaitingVersion = &WaitingVersionRepr{ID: w.ID, Version: w.Version}
	}
	b.loadRoles(ctx, []store.Drop{*s})
	switch {
	case b.viewerID != "" && s.OwnerID == b.viewerID:
		owner := "owner"
		r.Role = &owner
	case b.roles[s.ID] != "":
		role := b.roles[s.ID]
		r.Role = &role
	}
	return r
}

// textOrNull answers a stored text, or nil for NULL and for the empty string alike.
func textOrNull(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	return p
}
