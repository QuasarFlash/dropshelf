// Package store defines the metadata repository interface (spec section 8).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

var (
	// ErrNotFound is returned when a row does not exist or is soft-deleted where that matters.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict is returned on unique-constraint violations: live slug taken, pending deploy exists, duplicate email.
	ErrConflict = errors.New("store: conflict")
	// ErrNoParent refuses a reply whose parent is not, at that moment, a top-level comment on the
	// same drop: missing, deleted, another drop's, or itself a reply.
	ErrNoParent = errors.New("store: no such parent comment")
	// ErrIsReply refuses to resolve or reopen a reply: only a top-level comment is resolved, and
	// resolving it resolves its thread (design 2026-10-24 section 4.1).
	ErrIsReply = errors.New("store: the comment is a reply")
	// ErrNotChangeRequest refuses to resolve or reopen a comment that is not a change request: only
	// change requests are work to resolve (design 2026-10-24 section 15).
	ErrNotChangeRequest = errors.New("store: the comment is not a change request")
	// ErrInvalidCursor is returned when ListOptions.Cursor is not a cursor this store issued.
	// It is caller error, not a server fault: the API layer maps it to 400, so a client sending
	// a garbage cursor= never produces a 500.
	ErrInvalidCursor = errors.New("store: invalid cursor")
	// ErrOutsideTx is returned by an operation that means nothing outside a transaction:
	// DropRepo.LockOwner, whose exclusion lasts exactly as long as the transaction that took it, and
	// Store.Savepoint, which is a rollback boundary inside one. It is a programming error rather than a
	// state a request can reach: a caller that asked for exclusion or for a boundary and
	// would otherwise have silently received neither.
	ErrOutsideTx = errors.New("store: operation requires a transaction")
)

type User struct {
	ID      string
	Email   string
	Name    string
	Picture string
	// Bio, AvatarHash and AvatarType are the member's own profile, written through SetProfile and
	// SetAvatar and never by a login. AvatarHash is the hex SHA-256 of the object at
	// users/<id>/avatar and doubles as its cache key; nil means no upload, and Picture stands in.
	Bio        string
	AvatarHash *string
	AvatarType string
	IsAdmin    bool
	DisabledAt *time.Time
	// SessionsValidAfter is the sign-out instant: a cookie issued before it is refused. Written by
	// SetSessionsValidAfter alone, from logout and from an admin disable; nil is never signed out.
	SessionsValidAfter *time.Time
	// AgentReadCommentsAt is when the member's agent first read comments over MCP, written by
	// MarkAgentReadComments alone; nil is never (design 2026-10-24 section 5.4).
	AgentReadCommentsAt *time.Time
	// Groups are the identity provider's groups from the last sign-in, written by Create and
	// UpdateProfile; never nil when read back (connectors design 2026-10-26 section 7).
	Groups      []string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

type Identity struct {
	Subject     string // issuer|sub, or "none|local"
	UserID      string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

const (
	ReasonDeleted           = "deleted"
	ReasonExpired           = "expired"
	ReasonFailedFirstDeploy = "failed_first_deploy"
)

// Visibility values (design 2026-10-04 section 4, private added 2026-10-18 section 4). Public is
// open to every member; restricted to the owner, admins and the people added to the drop; private
// to the owner and admins alone, the people added keeping their rows and no access meanwhile.
const (
	VisibilityPublic     = "public"
	VisibilityRestricted = "restricted"
	VisibilityPrivate    = "private"
)

// ValidVisibility reports whether v is one of the three values a drop row may hold.
func ValidVisibility(v string) bool {
	return v == VisibilityPublic || v == VisibilityRestricted || v == VisibilityPrivate
}

// TypeSite is the drop type of a zip of static files served as files (design 2026-10-02
// section 4.1). A type is fixed when its drop is created.
const TypeSite = "site"

// Types are the drop types this build accepts.
var Types = []string{TypeSite}

// ValidType reports whether t is one of Types.
func ValidType(t string) bool { return slices.Contains(Types, t) }

type Drop struct {
	ArchivedAt, ArchiveExpiresAt     *time.Time
	ArchiveGeneration, ArchivedBytes int64
	ID                               string
	Slug                             string
	Type                             string // one of Types, fixed at creation
	OwnerID                          string
	Visibility                       string
	// Name and Description are nil until something sets them: the page's title and description at
	// the next version going live (FillNameDescription), or a person (SetNameDescription). A pointer
	// to "" is a person's "none", which a fill leaves alone (design 2026-10-18 section 2).
	Name            *string
	Description     *string
	CurrentDeployID *string
	RetentionDays   *int // nil means forever
	ExpiresAt       *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	DeletedAt       *time.Time
	DeletedReason   string
	LeaseUntil      *time.Time
}

const (
	StateOnline      = "online"
	StateUnpublished = "unpublished"
	StateArchived    = "archived"
	StateAll         = "all"
)

// State describes an undeleted drop. An archive can still have a published version.
func (d Drop) State() string {
	if d.ArchivedAt != nil {
		return StateArchived
	}
	if d.CurrentDeployID == nil {
		return StateUnpublished
	}
	return StateOnline
}

type DeployStatus string

const (
	DeployPending DeployStatus = "pending"
	// DeployPlanned is a version described by its changes and not yet committed (design 2026-11-11
	// section 6.3). It has no number (Version 0), holds no pending slot, and is not listed as a
	// version; committing it moves it to pending and gives it its number.
	DeployPlanned    DeployStatus = "planned"
	DeployLive       DeployStatus = "live"
	DeployReady      DeployStatus = "ready" // finished and never live: a draft, publishable like a superseded one
	DeploySuperseded DeployStatus = "superseded"
	DeployFailed     DeployStatus = "failed"
)

type Deploy struct {
	ID           string
	DropID       string
	Status       DeployStatus
	FileCount    int
	TotalBytes   int64
	Source       string // web, api; v1 adds mcp
	CreatedBy    string
	Error        string
	CreatedAt    time.Time
	FinishedAt   *time.Time
	SupersededAt *time.Time
	PurgedAt     *time.Time
	LeaseUntil   *time.Time
	// PurgingAt is when the reaper began deleting this deploy's objects. Set once by MarkPurging and
	// never cleared; a deploy carrying it is never published again, finished purge or not.
	PurgingAt *time.Time
	// Version is this deploy's number within its drop, counting from 1. Assigned by the driver when
	// the row is inserted, never reused, and never renumbered: a failed deploy keeps its number, so
	// the sequence has gaps where deploys failed. It is what a preview address names.
	Version int
	// ReservedBytes is what a pending upload holds against its owner's storage quota while it runs:
	// the zip's declared uncompressed total for an upload that will publish, and zero for a draft,
	// which is never charged. Create writes it and nothing else does. It counts only while the row
	// is pending, because from the flip on the upload's bytes are its drop's current deploy's and
	// DropRepo.SumLiveBytesByOwner is what counts them (design 2026-09-25 section 6.3).
	// DropRepo.SumUsedBytesByOwner counts both.
	ReservedBytes int64
	// Note is one line on what the version changes, set when it is made (design 2026-11-11 section 6.10).
	Note string
	// BaseID is the version this one was built on, nil for a drop's first version or a zip that named
	// none (design 2026-11-11 section 6.2).
	BaseID *string
	// HeldBy is the live version that kept this one a draft when it was asked to go live (section 6.3).
	HeldBy *string
	// Plan is a planned version's description as JSON (package deploy's storedPlan), nil otherwise.
	Plan []byte
	// PublishWanted says a planned version asked to go live when it is committed.
	PublishWanted bool
}

// ListOptions paginate and filter list calls. Cursor is opaque; an empty cursor starts at the newest row.
type ListOptions struct {
	ActiveAt        *time.Time // Exclude live and archive lifetimes that have ended, even before the next sweep.
	State           string     // Empty lists only active drops.
	WithStateCounts bool
	Limit           int
	Cursor          string
	Query           string // case-insensitive substring match on slug
	// Types, when not empty, keeps the drops whose type is one of these. A type with no drops is a
	// valid filter and answers an empty page.
	Types []string
	// VisibleTo, when set, restricts the rows to those that user may see: public, their own, or any
	// drop with a resolved grant for them (design 2026-10-04 section 6). Admin callers leave it
	// empty. It is applied in SQL so a page is a page of visible rows and not a page with holes.
	VisibleTo string
	// SharedWith, when set, keeps the drops that user holds a resolved grant on and does not own:
	// the dashboard's "Shared with me". Honoured by the DropRepo listings; ListBookmarked ignores it.
	SharedWith string
	// OpenChangeRequests, read by ListComments alone, keeps the open change requests: top-level comments marked
	// as change requests that are not resolved (design 2026-10-24 section 15).
	OpenChangeRequests bool
	// ByActivity, read by ListComments alone, orders the threads by their latest activity, newest
	// first: a comment's own time or its newest reply's, whichever is later, so a new reply brings its
	// thread back to the top. The replies inside a thread stay oldest first.
	ByActivity bool
	// Admin listing filters (design 2026-09-25 section 6). Zero values are no filter.
	OwnerID        string
	ExpiringBefore *time.Time // expires_at at or before this; a drop kept forever never matches
	MinLiveBytes   int64      // the current deploy's total_bytes at or above this
	// WithTotal asks the drop listings for Page.Total as well: one more query, a count of the rows
	// the same filters match, cursor aside, so every page of one listing says the same number.
	WithTotal bool
}

// Page is one page of results. NextCursor is empty on the last page. Total is the number of rows
// the listing matches across all its pages, set only when ListOptions.WithTotal asked for it.
type Page[T any] struct {
	StateCounts map[string]int
	Items       []T
	NextCursor  string
	Total       *int
}

// WaitingVersion is a drop's version that finished and waits for someone to make it live.
type WaitingVersion struct {
	ID      string
	Version int
}

// UserRepo stores one row per person. An email address identifies a user, and it does so
// case-insensitively: every write puts the address through CanonicalEmail and every lookup does the
// same to its argument, so two addresses differing only in case or in surrounding space cannot both
// exist and GetByEmail finds a row through any variant. A row therefore holds the canonical form
// rather than the form the caller passed, and a read returns that: the caller does not choose the
// stored form, and it cannot create a second account for an address that is already taken.
//
// The canonicalisation is in Go, not in SQL, because SQL lower() depends on the cluster's locale
// for a non-ASCII local part; CanonicalEmail says why. The unique index on lower(email) is now the
// belt to that braces: it no longer carries the guarantee on its own, and it still stops a
// duplicate that something outside these methods inserts.
//
// There is deliberately no whole-row write. Four writers touch a user row concurrently: a login owns
// the provider's profile columns, an admin owns disabled_at, and the member owns bio through
// SetProfile and the two avatar columns through SetAvatar. Each reads the row before it writes, and
// under Postgres READ COMMITTED that read takes no row lock, so a whole-row write would carry
// another writer's stale value back to the database and silently revert its commit. The four methods
// below hold four disjoint column sets, which is what makes the interleaving harmless: a sign-in
// cannot erase a bio or an avatar, and an edit cannot revert a rename from the provider.
type UserRepo interface {
	// Create stores CanonicalEmail(u.Email) rather than u.Email, and leaves u alone. ErrConflict when
	// the canonical address is taken or the id exists.
	Create(ctx context.Context, u *User) error
	Get(ctx context.Context, id string) (*User, error)
	// GetMany reads the users with these ids in one round trip, by id. An id with no row is left out
	// rather than an error, so an answer naming many people can name the rest. Never nil.
	GetMany(ctx context.Context, ids []string) (map[string]*User, error)
	// GetByEmail canonicalises its argument, so it matches through any case or spacing variant.
	// ErrNotFound when no row holds the address.
	GetByEmail(ctx context.Context, email string) (*User, error)
	// UpdateProfile writes email, name, picture, is_admin, groups and last_login_at by id, and nothing else.
	// It stores CanonicalEmail(u.Email), as Create does, and leaves u alone.
	// It leaves disabled_at to SetDisabled, so a login holding a user read before a concurrent
	// disable cannot re-enable the account. ErrConflict when email is taken, ErrNotFound when the
	// row is missing.
	UpdateProfile(ctx context.Context, u *User) error
	// SetDisabled writes disabled_at by id, and nothing else; a nil at re-enables the account. It
	// leaves the profile columns to UpdateProfile, so an admin holding a user read before a
	// concurrent login cannot overwrite that login's recomputed admin flag or its new email.
	// ErrNotFound when the row is missing.
	SetDisabled(ctx context.Context, id string, at *time.Time) error
	// SetSessionsValidAfter writes sessions_valid_after by id, and nothing else. It is the sign-out:
	// every session and visitor cookie issued before at is refused from then on. ErrNotFound when
	// the row is missing.
	SetSessionsValidAfter(ctx context.Context, id string, at time.Time) error
	// SetProfile writes bio by id, and nothing else. The caller trims and caps it.
	// ErrNotFound when the row is missing.
	SetProfile(ctx context.Context, id, bio string) error
	// SetAvatar writes avatar_hash and avatar_type by id, and nothing else. A nil hash clears both,
	// which is what removing the picture is: the content type passed alongside a nil hash is ignored
	// rather than stored, so a careless caller cannot leave a type describing an object that is not
	// there. ErrNotFound when the row is missing.
	SetAvatar(ctx context.Context, id string, hash *string, contentType string) error
	// List is every user, ordered by email. It is complete rather than paged, like a user's tokens:
	// the admin panel and the operator toolbox show the whole membership of one instance.
	List(ctx context.Context) ([]User, error)
	// MarkAgentReadComments writes agent_read_comments_at by id while it is unset, and nothing else,
	// so the first time is kept. ErrNotFound when the row is missing.
	MarkAgentReadComments(ctx context.Context, id string, at time.Time) error
	// KnownGroups is every group any member's last sign-in stored, distinct and sorted.
	KnownGroups(ctx context.Context) ([]string, error)
}

type IdentityRepo interface {
	Get(ctx context.Context, subject string) (*Identity, error)
	Create(ctx context.Context, id *Identity) error
	Touch(ctx context.Context, subject string, at time.Time) error
}

// DropRepo stores one row per drop. Two writers touch a live row concurrently, and what keeps their
// interleaving harmless is that they hold disjoint columns:
//
//   - The swap in internal/deploy owns current_deploy_id, and writes it through SetCurrentDeploy.
//     Two paths reach that swap, the flip at the end of an upload and the publish of a kept version,
//     and the id each writes is the version it has just made live. So the column goes from null to a
//     deploy id once and from then on to another version's id, an older one included: publishing a
//     kept version points the drop back at a version that was live before. What it never does is go
//     back to null, and a drop has at most one pending deploy at a time, which is what serialises
//     one flip against the next.
//   - The retention change in internal/api owns retention_days and expires_at, and writes them
//     through SetRetention. The deploy pointer is not on that path at all.
//
// internal/serve rests on the first of those. It reads a drop's newest deploy and then the drop's
// row, so a row that says nothing is serving is known to have said so when the deploy was read, and
// the two observations describe one moment. What holds that up is this interface rather than the
// deploy path's own care, which is why every writer of a live row below is field-scoped and why the
// whole-row Update refuses to run outside a transaction.
//
// The lifecycle columns (deleted_at, deleted_reason, lease_until) belong to SoftDelete,
// SoftDeleteUnpublished, ClaimExpired and ClaimForPurge; nothing else writes them.
type DropRepo interface {
	// Reserved includes archives. Use it for name availability and explicit management only.
	Reserved(ctx context.Context, slug string) (*Drop, error)
	// LockDrop locks a drop until the transaction ends. Take the owner lock first when checking capacity.
	LockDrop(ctx context.Context, id string) (*Drop, error)
	ArchiveBusy(ctx context.Context, id string, now time.Time) (bool, error)
	SetArchive(ctx context.Context, id string, at, deadline, expiry *time.Time, bytes int64, now time.Time) error
	RetainedBytes(ctx context.Context, id string) (int64, error)
	Create(ctx context.Context, s *Drop) error // ErrConflict when the slug has a live row
	Get(ctx context.Context, id string) (*Drop, error)
	GetBySlug(ctx context.Context, slug string) (*Drop, error) // live rows only
	// GetBySlugIncludingDeleted returns the live row for a slug when there is one, and otherwise the
	// most recently soft-deleted row that holds it. ErrNotFound when no row of either kind does.
	//
	// It exists for the drop host, which has to be able to tell a visitor that a drop was deleted
	// rather than that it never existed (spec 5.2). GetBySlug cannot serve that page, because its
	// live-rows-only contract makes a deleted row indistinguishable from an unknown name, and that
	// contract is what the control plane depends on: an invisible deleted row is what frees the slug
	// for a new drop, which the delete dialog promises. So this is a second lookup rather than a
	// change to that one, and the two are read by different callers.
	//
	// The live row wins, so a slug someone has since reused shows the new drop and never the deletion
	// it replaced; a slug can hold only one live row, which each driver's partial unique index
	// enforces, so that rule always names a single answer. Among deleted rows the newest deletion
	// wins, because that is the one a visitor followed a link to.
	//
	// The deleted row is not permanent: the reaper purges it once the grace period has passed, and
	// from then on this lookup answers ErrNotFound and the drop host serves the generic "no drop at
	// this address" page. That is correct rather than a regression, and worth knowing when reading
	// the drop host's tests: the named page is what a recent deletion gets, not a forever one.
	GetBySlugIncludingDeleted(ctx context.Context, slug string) (*Drop, error)
	ListByOwner(ctx context.Context, ownerID string, opts ListOptions) (Page[Drop], error)
	ListAll(ctx context.Context, opts ListOptions) (Page[Drop], error)
	CountLiveByOwner(ctx context.Context, ownerID string) (int, error)
	// CountLiveByType is the number of live drops of each type in Types, with a zero for a type that
	// has none, so the metric fed from it always has a series per type.
	CountLiveByType(ctx context.Context) (map[string]int, error)
	// SumLiveBytesByOwner is the total_bytes of the current deploy of every live drop the owner
	// holds, except excludeDropID when it is not empty: on a redeploy or a publish the new version
	// replaces that drop's bytes, so they are not counted against it. Kept versions and drafts are
	// not current, so history is never charged to anyone.
	SumLiveBytesByOwner(ctx context.Context, ownerID, excludeDropID string) (int64, error)
	// SumUsedBytesByOwner is the storage quota's used figure: SumLiveBytesByOwner plus the
	// Deploy.ReservedBytes of every pending deploy on a live drop the owner holds, both except
	// excludeDropID's. An upload in flight is not current yet, so without its reservation two
	// concurrent uploads would both pass on the same free space. Like CountLiveByOwner it is
	// authoritative only after LockOwner in the transaction that inserts the next pending deploy.
	//
	// It is one statement rather than the two sums added up, and on Postgres that is the difference
	// between a figure and a guess. A flip moves an upload from reserved to live and takes no owner
	// lock, so under READ COMMITTED it can commit between two statements of the same check: summed
	// live before it and reserved after it, the upload is in neither. One statement reads one
	// snapshot, which sees the upload as pending or as live and counts it once either way.
	SumUsedBytesByOwner(ctx context.Context, ownerID, excludeDropID string) (int64, error)
	// OwnerStats answers one entry per owner id that has at least one live drop, in one query.
	OwnerStats(ctx context.Context, ownerIDs []string) (map[string]OwnerStats, error)
	// SetOwner writes owner_id and updated_at of a live row by id, and nothing else: a transfer.
	// ErrNotFound for a deleted or unknown drop.
	SetOwner(ctx context.Context, id, ownerID string, at time.Time) error
	// LockOwner serialises one owner's count-and-create against another request's for the rest of the
	// transaction it is called in, and it is what makes CountLiveByOwner authoritative. A plain
	// COUNT under Postgres READ COMMITTED excludes nothing: one transaction's count cannot see
	// another's uncommitted insert and cannot be made to, so two concurrent requests both see room
	// for the last drop and both commit. Counting and inserting in one transaction is not on its own
	// the rule the deploy service's comment used to claim it was.
	//
	// Outside a transaction it is ErrOutsideTx rather than a lock nobody holds.
	LockOwner(ctx context.Context, ownerID string) error
	// SetCurrentDeploy points a live row at the deploy that has just gone live and writes
	// updated_at, by id, and nothing else. It takes the two ids rather than a Drop so that no column
	// a caller read earlier can ride along: a retention change, a slug or an owner that committed in
	// between is not on this path. ErrNotFound when the row is missing or already soft-deleted,
	// which is what fails a flip whose drop was deleted while its deploy was running rather than
	// resurrecting the drop.
	//
	// It is the only method that writes current_deploy_id, which is what lets internal/serve pair a
	// deploy read with a row read and treat the two as one moment.
	//
	// expectPrev is the pointer the caller read, and the statement compares the stored column against
	// it null-safely with IS NOT DISTINCT FROM, so a nil expects a row that points nowhere yet. The
	// write fires only while the stored pointer is still that, and false is not an error: it is the
	// fact that another writer moved the drop between the caller's read and this, which every caller
	// has an answer for.
	//
	// That condition is the drop's half of "exactly one deploy per drop may be live", and it is the
	// half nothing else can supply. The deploy rows carry the other half, because live is a status at
	// most one of them holds and every write of it is conditional; a drop that has never published
	// has no live row to exclude on, so two publications racing there meet nothing until this
	// statement. Under READ COMMITTED the loser's UPDATE re-evaluates its condition against the
	// winner's committed row and matches nothing.
	//
	// Inside a transaction it does one more thing, and the flip depends on it: a statement that fires
	// takes the row's write lock, so a SetRetention that has not committed yet waits for that
	// transaction and one that has is visible to a read made after this call. That is what lets a
	// publication recompute the expiry window from the retention the row actually holds rather than
	// from a copy read before the change.
	SetCurrentDeploy(ctx context.Context, id, deployID string, expectPrev *string, at time.Time) (bool, error)
	// SetRetention writes retention_days, expires_at and updated_at of a live row by id, and nothing
	// else. A nil days is forever retention, and a nil expiresAt goes with it. ErrNotFound when the row
	// is missing or already soft-deleted.
	//
	// It takes the two fields rather than a Drop so that there is no column a caller could carry into
	// it by accident: a stale copy of the row cannot revert the deploy pointer, the slug, the owner or
	// the lifecycle columns, because none of them is on this path. It needs no transaction for the
	// same reason, which is what lets the retention change read, decide and write without holding one.
	SetRetention(ctx context.Context, id string, days *int, expiresAt *time.Time, at time.Time) error
	// SetSlug writes slug and updated_at of a live row by id, and nothing else. ErrConflict when
	// another live row holds the name, which the partial unique index decides; ErrNotFound when the
	// row is missing or already soft-deleted. Objects are keyed by drop id, so a rename touches
	// nothing in the bucket, and a pending deploy's flip writes the pointer by id, so it is not
	// refused during one.
	SetSlug(ctx context.Context, id, slug string, at time.Time) error
	// SetVisibility writes visibility and updated_at of a live row by id, and nothing else. The
	// caller validates the value with ValidVisibility. ErrNotFound when the row is missing or
	// already soft-deleted.
	SetVisibility(ctx context.Context, id, visibility string, at time.Time) error
	// SetNameDescription writes the fields that are non-nil, and updated_at, of a live row by id. A
	// pointer to "" writes "": a person's "none". ErrNotFound when the row is missing or deleted.
	SetNameDescription(ctx context.Context, id string, name, description *string, at time.Time) error
	// FillNameDescription writes each of name and description only where the column is still NULL,
	// and only when the value is not empty; it never touches updated_at, since a fill from the page
	// is not a person's change. A missing or deleted row is not an error: the fill has nothing to do.
	FillNameDescription(ctx context.Context, id string, name, description string, at time.Time) error
	// ExistingSlugs reports which of the given names have a live row, in one query. A name absent
	// from the map is free. It exists for the suggester, which checks a dozen candidates at once.
	ExistingSlugs(ctx context.Context, slugs []string) (map[string]bool, error)
	// SoftDelete sets deleted_at and the reason. ErrNotFound when the row is missing or already deleted.
	SoftDelete(ctx context.Context, id, reason string, at time.Time) error
	// SoftDeleteUnpublished sets deleted_at and the reason on a live row that has never published,
	// which is to say one whose current_deploy_id is null, and reports whether it fired.
	//
	// The condition is in the statement rather than in the caller because both callers are failure
	// paths that read the row first, and that read establishes nothing: it takes no row lock on
	// Postgres, and one of the two makes it outside a transaction altogether. A flip committing in
	// the gap would otherwise have a first deploy's cleanup soft-delete a drop somebody has just
	// published, and the reaper's whole-drop purge then empties it, which is a lost drop rather than
	// a lost field.
	//
	// A drop holding a ready deploy is not unpublished in the sense this frees: the condition also
	// requires that no deploy of the drop is ready, evaluated in the same statement, so a later
	// upload that lapses cannot take a draft with it (design 6.2). Nor is one with another deploy
	// pending or planned: a version of it is on its way (design 2026-11-11 section 6.3). failing is
	// the deploy whose failure asks, which may still read as pending when its own write's outcome is
	// unknown, so it does not count.
	//
	// False means there was nothing for a failure path to free: the drop had published, or it was
	// already deleted, or the row is gone. Both callers pass ReasonFailedFirstDeploy.
	SoftDeleteUnpublished(ctx context.Context, id, failing, reason string, at time.Time) (bool, error)
	// ClaimExpired atomically marks up to limit expired live drops as deleted with ReasonExpired and returns them.
	ClaimExpired(ctx context.Context, now time.Time, limit int) ([]Drop, error)
	// ClaimForPurge atomically leases up to limit soft-deleted drops whose deleted_at is at or before
	// deletedBefore and whose lease is absent or lapsed. The cutoff is the grace period between expiry
	// and purge: other replicas hold a deleted drop in their slug cache for its TTL, and purging inside
	// that window makes them answer 503 for a drop that should be a 404.
	ClaimForPurge(ctx context.Context, deletedBefore, now, leaseUntil time.Time, limit int) ([]Drop, error)
	HardDelete(ctx context.Context, id string) error
}

// DeployRepo stores one row per deploy. A deploy's status is the lifecycle's whole state machine and
// three writers move it: the run that owns the deploy, through the flip and through its failure
// path, and the janitor when a lease lapses. Each of them reads the row before it writes, so each of
// them needs the write to be conditional on what it read, which is what Transition is for and why
// nothing here moves a status without it.
// PruneQuery is what ClaimPrunable keeps and claims.
type PruneQuery struct {
	KeepHistory, KeepDrafts int
	Cutoff, Now, LeaseUntil time.Time
	Limit                   int
}

type DeployRepo interface {
	// Create inserts the deploy and assigns d.Version, the next number within the drop, writing it
	// back into d. ErrConflict when the drop already has a pending deploy.
	Create(ctx context.Context, d *Deploy) error
	Get(ctx context.Context, id string) (*Deploy, error)
	// GetMany reads the deploys with these ids in one round trip, by id. An id with no row is left
	// out rather than an error, so a page can render the rest. Never nil.
	GetMany(ctx context.Context, ids []string) (map[string]*Deploy, error)
	// StatusOf reads only the status, so checking an upload does not load its plan.
	// It returns ErrNotFound when there is no such row.
	StatusOf(ctx context.Context, id string) (DeployStatus, error)
	// DeployByVersion reads one deploy by its drop and version. ErrNotFound when that drop has no
	// such version, which is also the answer for a version of some other drop: the lookup is scoped
	// rather than filtered afterwards.
	DeployByVersion(ctx context.Context, dropID string, version int) (*Deploy, error)
	// Reserve sets what a pending or planned deploy holds against its owner's storage quota, the one
	// column the whole-row writes leave alone. ErrNotFound when there is no such row in either status.
	Reserve(ctx context.Context, id string, bytes int64) error
	// AssignVersion gives a planned deploy its number, the next within its drop, and answers it; a
	// deploy that already has one keeps it. ErrNotFound when there is no such row.
	AssignVersion(ctx context.Context, id string) (int, error)
	// Waiting answers, for each of these drops that has one, the version waiting to be made live:
	// its newest ready version newer than the live one, or its newest ready version when nothing is
	// live, leaving out any purged or being purged. A drop with none is absent from the map. One
	// query for the whole list, so a page of drops costs one read.
	Waiting(ctx context.Context, dropIDs []string, viewerID string) (map[string]WaitingVersion, error)
	// Update writes the mutable columns of d by id, whatever the row holds now, and returns
	// ErrNotFound when there is no such row.
	//
	// It is not the way a status moves: Transition is, and it says why. It is for tests only, on
	// purpose: the conformance suite and the tests in five packages that arrange a deploy row
	// directly. Production code moves a deploy through Transition, TransitionUnleased and the lease
	// methods, and a new production caller wants one of those rather than this.
	Update(ctx context.Context, d *Deploy) error
	// Transition writes the same columns Update does, by id, but only while the stored row still
	// holds the status from, and reports whether the write fired. The condition is evaluated by the
	// statement that writes rather than by the caller, so a row that moved after the caller read it
	// is not written back from a copy that has gone stale.
	//
	// Which is not a hypothetical. Under Postgres READ COMMITTED a re-read inside a transaction
	// takes no row lock, so the janitor could read a pending deploy, have the run that owns it commit
	// its flip, and then write failed over live; the purge pass in the same tick claims a failed
	// deploy with purged_at null and empties the prefix the live drop is serving from. The mirror
	// image is just as real: a flip whose re-read saw pending could write live over a deploy the
	// janitor had already failed and purged, which points a drop at objects that are gone. Both
	// directions have to be conditional, and closing one of them would leave the other open.
	//
	// False is not an error, it is the fact that the row moved, and every caller has an answer for
	// it. It also covers a row that is gone, because a deploy nobody can find is not one this caller
	// may act on either. A caller whose write carries no status change passes the status its own read
	// returned, and what the condition buys there is the same thing: a row something else has moved
	// is not written back from this copy.
	Transition(ctx context.Context, d *Deploy, from DeployStatus) (bool, error)
	// TransitionUnleased is Transition with one more condition in the same statement: the stored row
	// must hold no lease that is still live at now. It reports false when it does, exactly as
	// Transition reports false for a row whose status moved.
	//
	// A lease is held through its own instant and lapses strictly after it, which is the comparison
	// ClaimUnpurged and ClaimLapsedPending make when they decide a lease is free to take. The two
	// predicates are the same fact read from opposite sides, so they agree to the millisecond: at
	// exactly lease_until nothing may claim the row and nothing may write through it either.
	//
	// A lease on a finished row is the reaper holding it for purging, and it is the only thing that
	// says so: ClaimUnpurged leases the rows it claims and leaves their status alone, so a publish
	// that read a version as ready or superseded a moment earlier would find that status unchanged
	// and write live over a deploy whose objects are already being deleted. The status condition
	// cannot see that and the caller's own read cannot either, because the claim can commit after it.
	//
	// It is a method of its own rather than a condition on Transition because a pending deploy holds
	// a lease of its own, the one that says the upload is still its replica's, and its flip has to be
	// able to write through it. So the two conditions belong to different callers: pending goes
	// through Transition, and a publish of a kept version goes through this.
	TransitionUnleased(ctx context.Context, d *Deploy, from DeployStatus, now time.Time) (bool, error)
	RenewLease(ctx context.Context, id string, until time.Time) error
	// MarkPurging stamps purging_at on a deploy the caller is about to delete the objects of, and
	// reports whether it fired. It fires only while the caller's lease is live at now, the row is
	// neither live nor pending, and purged_at is still null; an earlier stamp is kept. The stamp is
	// what TransitionUnleased refuses on after the lease has lapsed, so a purge that died between its
	// deletes and purged_at cannot leave a version that publishes onto a prefix that is half gone.
	MarkPurging(ctx context.Context, id string, now time.Time) (bool, error)
	// RenewLeaseHeld extends a lease the caller still holds and reports whether it fired. The
	// condition is in the statement: the stored row must carry a lease that is live at now, which is
	// the exact complement of what the two claims below take. A row they could claim is a row this
	// refuses, to the millisecond.
	//
	// That condition is the whole difference from RenewLease, and it is what a pass working through
	// a batch of claimed rows has to renew with. A lease that has lapsed is a row anything may take:
	// a publish of a kept version writes live through it, and another replica's claim takes it. So
	// extending it unconditionally would hand the row back to a pass that no longer owns it, and
	// that pass goes on to empty the version's object prefix. A false here says the row is not this
	// caller's any more, and the answer is to leave it where it is.
	//
	// RenewLease stays unconditional, for the deploy path's heartbeat: a pending deploy's lease is
	// renewed by the run that owns the row rather than by a pass that claimed it.
	RenewLeaseHeld(ctx context.Context, id string, now, until time.Time) (bool, error)
	ListByDrop(ctx context.Context, dropID string) ([]Deploy, error) // newest first
	// ClaimExpiredPlans leases planned deploys whose plan's own expiresAt is at or before now and
	// that hold no live lease, oldest first, up to limit, so one reaper closes each (design
	// 2026-11-11 section 6.3). The plan's deadline, not its creation, decides: a plan reopened by its
	// commit has a new one.
	ClaimExpiredPlans(ctx context.Context, now, leaseUntil time.Time, limit int) ([]Deploy, error)
	// ClaimLapsedPending leases pending deploys whose lease_until is before now.
	ClaimLapsedPending(ctx context.Context, now, leaseUntil time.Time, limit int) ([]Deploy, error)
	// ClaimUnpurged leases deploys whose status is one of statuses, whose purged_at is null, whose
	// end (superseded_at, else finished_at, else created_at) is at or before cutoff, and whose lease
	// is absent or lapsed. keep is how many of each drop's candidates, ranked by created_at
	// descending across all of statuses, are never claimable: the reaper passes the kept-versions
	// count for ready and superseded deploys, and zero for failed ones (design 2026-09-14 section
	// 6.5). Ranking by creation keeps a draft newer than the live deploy safe until keep newer
	// versions exist.
	ClaimUnpurged(ctx context.Context, statuses []DeployStatus, cutoff, now, leaseUntil time.Time, keep, limit int) ([]Deploy, error)
	DeleteByDrop(ctx context.Context, dropID string) error
	// Root answers the published version under id: id itself when it is or was live, otherwise the
	// first version reached through base_id that is or was live; nil when there is none (design
	// 2026-11-11 section 6.2). Rows outlive their objects, so the walk never ends early on a purge.
	Root(ctx context.Context, id string) (*Deploy, error)
	// ClaimPrunable leases and answers the finished versions the reaper may purge now (design
	// 2026-11-11 section 6.11): per drop, superseded versions beyond the newest KeepHistory by when
	// they stopped being live, except one a kept draft is rooted on; drafts beyond the newest
	// KeepDrafts by creation; and any draft a finished version by the same member was built on. Only
	// rows whose end is at or before Cutoff, unpurged and unleased, at most Limit.
	ClaimPrunable(ctx context.Context, q PruneQuery) ([]Deploy, error)
}

// Token is a personal access token. The plaintext is never stored; TokenHash is its hex SHA-256.
//
// A token with a GrantID is an OAuth access token, minted by the token endpoint for one sign-in from
// an MCP client (design 2026-10-03). It authenticates exactly as a token made in the dashboard does.
type Token struct {
	ID         string
	UserID     string
	Name       string
	TokenHash  string
	Prefix     string // first 8 characters after "odp_", for display
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
	GrantID    *string
	// Grant is set by ListByUser and ListAll on an OAuth token, and nil everywhere else.
	Grant *TokenGrant
}

// TokenGrant is what a token listing says about the sign-in behind an OAuth token: when the member
// approved it and when it stops renewing whatever the client does.
type TokenGrant struct {
	CreatedAt time.Time
	ExpiresAt time.Time
}

// TokenIdentity is the token and owner information needed to authenticate one request.
type TokenIdentity struct {
	TokenID, UserID string
	Email, Name     string
	IsAdmin         bool
	ExpiresAt       time.Time
	GrantID         *string
}

type TokenRepo interface {
	Create(ctx context.Context, t *Token) error // ErrConflict on a duplicate hash or id
	GetByHash(ctx context.Context, hash string) (*Token, error)
	// IdentityByHash returns ErrNotFound for a missing token or an absent or disabled owner.
	// The caller checks expiry against its clock after the read.
	IdentityByHash(ctx context.Context, hash string) (*TokenIdentity, error)
	// ListByUser answers the member's dashboard tokens and, for each OAuth sign-in, its newest access
	// token, so one sign-in is one entry however often its client has refreshed. Newest first, an
	// OAuth entry dated by its sign-in.
	ListByUser(ctx context.Context, userID string) ([]Token, error)
	// Delete removes the token only when it belongs to userID, and answers ErrNotFound otherwise, so a
	// user cannot learn whether another user's token id exists. Deleting an OAuth token deletes its
	// sign-in, so the client cannot refresh its way back.
	Delete(ctx context.Context, id, userID string) error
	TouchUsed(ctx context.Context, id string, at time.Time) error
	ListAll(ctx context.Context) ([]Token, error) // ListByUser across every user, for the operator toolbox
	Revoke(ctx context.Context, id string) error  // Delete for any user's token; ErrNotFound when gone
}

// OAuthGrant is one OAuth sign-in by one member in one MCP client. Its id is the authorization
// code's jti, which is what makes a code single-use. Refresh tokens are looked up by hex SHA-256, as
// tokens are; the current one is also kept sealed with the session secrets, for answering a client
// that refreshes from several processes at once.
type OAuthGrant struct {
	ID              string
	UserID          string
	ClientID        string
	ClientName      string
	RefreshHash     string
	RefreshSealed   string
	PrevRefreshHash *string
	RotatedAt       *time.Time
	IdleExpiresAt   time.Time
	ExpiresAt       time.Time
	CreatedAt       time.Time
	// Kind is GrantKindMCP for an agent's sign-in or GrantKindCLI for the CLI's; empty is MCP.
	Kind string
}

// The kinds of OAuth grant (design 2026-11-11 section 7.2).
const (
	GrantKindMCP = "mcp"
	GrantKindCLI = "cli"
)

// OAuthRotation is one refresh: the refresh token moves on, the grant's live access tokens are cut
// short at SupersedeAt, and Next is added.
type OAuthRotation struct {
	ID            string
	Expect        string // the refresh hash the caller presented; the swap happens only if it is still current
	NewHash       string
	NewSealed     string
	IdleExpiresAt time.Time
	Now           time.Time
	SupersedeAt   time.Time // when the access tokens issued before this rotation stop working
	Next          *Token
}

// OAuthGrantRepo stores OAuth sign-ins. The names Grant and Grants() belong to drop viewer grants.
type OAuthGrantRepo interface {
	// Create inserts the grant and its first access token in one transaction. ErrConflict when the
	// id exists, which the token endpoint reads as a replayed authorization code.
	Create(ctx context.Context, g *OAuthGrant, first *Token) error
	// GetByRefreshHash finds the grant whose current or previous refresh hash is hash, and reports
	// which one matched. ErrNotFound otherwise.
	GetByRefreshHash(ctx context.Context, hash string) (g *OAuthGrant, previous bool, err error)
	// Rotate swaps the refresh token only if the grant's hash is still r.Expect, so of two concurrent
	// refreshes one wins and the other gets ErrConflict; ErrNotFound when the grant is gone. In the
	// same transaction it cuts the grant's live access tokens short at r.SupersedeAt, deletes those
	// already expired, and inserts r.Next.
	Rotate(ctx context.Context, r OAuthRotation) error
	// AddToken inserts another access token for the grant without rotating, and moves its idle expiry:
	// the answer to a refresh that lost a race. Expired access tokens of the grant go in the same
	// transaction. ErrNotFound when the grant is gone.
	AddToken(ctx context.Context, id string, idleExpiresAt, now time.Time, next *Token) error
	Delete(ctx context.Context, id string) error             // ErrNotFound when gone; its access tokens go with it
	Get(ctx context.Context, id string) (*OAuthGrant, error) // ErrNotFound when gone
	// NewestLive is the member's most recently created agent (MCP) sign-in that has passed neither
	// its idle nor its absolute expiry at now; the CLI's sign-ins are not agents. ErrNotFound when
	// there is none.
	NewestLive(ctx context.Context, userID string, now time.Time) (*OAuthGrant, error)
	// ConsumeCode records that the authorization code with this jti has been exchanged, until
	// expiresAt, the code's own expiry. ErrConflict when it already was: a replay. The record is kept
	// apart from the grant the code made, so it outlives that grant being revoked.
	ConsumeCode(ctx context.Context, jti string, expiresAt time.Time) error
	// DeleteExpired removes up to limit grants past their idle or absolute expiry, with their tokens,
	// and up to limit consumed-code records past their code's expiry. It counts the grants.
	DeleteExpired(ctx context.Context, now time.Time, limit int) (int, error)
}

// UploadTicket is a short-lived, single-use capability to upload one zip to one drop as a draft, for
// the member who asked for it. The secret is never stored; TokenHash is its hex SHA-256. Retention
// and Visibility apply when the upload creates the drop, and are empty for an existing one.
type UploadTicket struct {
	ArchiveGeneration int64
	ID                string
	UserID            string
	TokenHash         string
	Slug              string
	DropID            *string // the existing drop the ticket is bound to; nil when the upload creates it
	Retention         string
	Visibility        string
	Source            string // where the ticket was asked for: mcp, api or web, recorded on the deploy
	ExpiresAt         time.Time
	UsedAt            *time.Time
	CreatedAt         time.Time
	// Type, BaseID and Note are what the admitted upload is made with (design 2026-11-11 section
	// 6.9): the type of a new drop, the version an existing drop's upload is built on, its note.
	Type   string
	BaseID *string
	Note   string
}

// BrowserLink is a short-lived, single-use code that signs one browser in to one drop (design
// 2026-11-29). Only the code's hash is kept.
type BrowserLink struct {
	ArchiveGeneration int64
	ID                string
	UserID            string
	CodeHash          string
	DropID            string
	Version           *int   // the version whose preview the link opens; nil is the drop's own address
	Path              string // a path on the drop's address, "/" when none was asked for
	// TokenID is the personal token that asked for the link and GrantID the OAuth sign-in, at most
	// one of them set. Revoking either deletes the link while it is unopened.
	TokenID   *string
	GrantID   *string
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
}

type BrowserLinkRepo interface {
	Create(ctx context.Context, l *BrowserLink) error // ErrConflict on a duplicate hash or id
	// Redeem spends the link whose hash is hash, if it is unused and unexpired at now and the token or
	// sign-in that asked for it has not expired, and answers it. It is one statement, so of two
	// requests presenting the same link exactly one gets it. Anything else is ErrNotFound.
	Redeem(ctx context.Context, hash string, now time.Time) (*BrowserLink, error)
	// DeleteExpired removes up to limit links whose expiry is at or before cutoff, spent or not.
	DeleteExpired(ctx context.Context, cutoff time.Time, limit int) (int, error)
}

type UploadTicketRepo interface {
	Create(ctx context.Context, t *UploadTicket) error // ErrConflict on a duplicate hash or id
	// Redeem spends the ticket whose hash is hash, if it is unused and unexpired at now, and answers it.
	// It is one statement, so of two requests presenting the same ticket exactly one gets it. Anything
	// else, unknown, spent or expired, is ErrNotFound: the caller learns nothing about which.
	Redeem(ctx context.Context, hash string, now time.Time) (*UploadTicket, error)
	// Release unspends a redeemed ticket, for an upload that was refused and created nothing, so the
	// agent can correct it and retry within the ticket's lifetime. ErrNotFound when the ticket is gone.
	Release(ctx context.Context, id string) error
	// DeleteExpired removes up to limit tickets that expired by cutoff, spent or not. A spent ticket that
	// has not expired stays, so an upload still in flight can Release it.
	DeleteExpired(ctx context.Context, cutoff time.Time, limit int) (int, error)
}

// Quota is one member's own values of the instance limits. A nil field means the instance default
// applies; a zero value in a set field means unlimited, as the configuration keys read.
type Quota struct {
	UserID       string
	MaxDrops     *int
	MaxLiveBytes *int64
}

// QuotaRepo stores them, one row per member at most. Get answers the zero Quota for a member with
// no row, so a caller never has to tell "no limits of their own" from "not found".
type QuotaRepo interface {
	Get(ctx context.Context, userID string) (*Quota, error)
	// List answers every stored row, keyed by member, so a caller showing many members reads them in
	// one query rather than one Get each. A member with no row is absent, which Get answers as the
	// zero Quota.
	List(ctx context.Context) (map[string]*Quota, error)
	// Set upserts both fields from q, so a nil field returns it to the instance default. ErrNotFound when the user
	// does not exist.
	Set(ctx context.Context, q *Quota) error
}

// OwnerStats includes all transferable drops. Only active drops use a live slot.
type OwnerStats struct {
	ArchivedBytes int64
	ArchivedDrops int
	Drops         int
	LiveBytes     int64
}

// Grant roles (design 2026-10-04 section 4). A viewer may open a restricted drop; an editor may also
// deploy to it, publish, rename it, change its retention and manage its data. Only the owner and
// admins change who can see a drop, and that is not a role.
const (
	RoleViewer = "viewer"
	RoleEditor = "editor"
)

// ValidRole reports whether r is one of the two roles a grant may hold.
func ValidRole(r string) bool { return r == RoleViewer || r == RoleEditor }

// MaxGrantsPerDrop is the cap on people added to one drop, so a script cannot turn a drop's grants
// into a directory.
const MaxGrantsPerDrop = 200

// Grant is one person added to a drop with a role. Email is canonical and is the invitation key;
// UserID is nil until the address has a user row, and access is decided by UserID alone.
type Grant struct {
	DropID  string
	Email   string
	UserID  *string
	Role    string
	AddedBy string
	AddedAt time.Time
}

// GrantRepo stores the people added to a drop. Grants are never cached anywhere, so a removal or a
// role change takes effect on the next request on every replica.
type GrantRepo interface {
	// Add stores CanonicalEmail(g.Email) and, when a user row holds that address, fills user_id at
	// once; g is left alone. It is an upsert on (drop, address): a new address stores g.Role, or
	// RoleViewer when it is empty; an existing one keeps its role when g.Role is empty and takes
	// g.Role otherwise. added_by and added_at are kept from the first add.
	Add(ctx context.Context, g *Grant) error
	// Remove deletes the grant for the canonical form of email. ErrNotFound when there is none.
	Remove(ctx context.Context, dropID, email string) error
	ListByDrop(ctx context.Context, dropID string) ([]Grant, error) // oldest first
	// CountByDrop counts the drop's grants, resolved or not.
	CountByDrop(ctx context.Context, dropID string) (int, error)
	// Role answers the role userID holds on the drop through a resolved grant, or "" for none. When
	// the user holds two (under an old and a new address), editor wins.
	Role(ctx context.Context, dropID, userID string) (string, error)
	// RolesFor answers Role for many drops at once: drop id to role, resolved grants only, absent
	// where there is none. An empty dropIDs is an empty map without a query.
	RolesFor(ctx context.Context, userID string, dropIDs []string) (map[string]string, error)
	// ResolveForUser fills user_id on every unresolved grant for the canonical form of email. The
	// login path calls it, so a share made before the invitee's first login opens on that login.
	ResolveForUser(ctx context.Context, userID, email string) error
	DeleteByDrop(ctx context.Context, dropID string) error
}

// Comment is one member's remark on a drop. Body is text; nothing interprets it.
type Comment struct {
	ID        string
	DropID    string
	UserID    string
	Body      string
	CreatedAt time.Time
	// ParentID names the top-level comment this one answers, or is nil for a top-level comment
	// (design 2026-10-18 section 3). The caller keeps replies one level deep.
	ParentID *string
	// Version is the drop's live version when the comment was written, nil when nothing was live.
	// Via names the agent client a comment was written through ("Claude Code", or "MCP" when the
	// client is not known), and is empty for anything else (design 2026-10-24 section 5.5). Both are
	// the caller's to set and are stored as given.
	Version *int
	Via     string
	// ResolvedAt, ResolvedBy and ResolvedVersion are written by Resolve and cleared by Reopen alone.
	// ResolvedVersion may be nil on a resolved comment: a drop with nothing live has no version.
	ResolvedAt      *time.Time
	ResolvedBy      *string
	ResolvedVersion *int
	// Anchor is the pin a top-level comment was placed with (design 2026-10-24 section 5.2), stored
	// as given; nil means no pin. A reply with an anchor is refused with ErrIsReply.
	Anchor json.RawMessage
	// Number is set by AddComment on every top-level comment, from the drop's counter, so numbers are
	// unique per drop and never reused; a pin shows it (design 2026-11-14 section 1.1). Nil on a reply.
	Number *int
	// ChangeRequest marks a comment that asks for a fix rather than conversation (design 2026-10-24
	// section 15). It is the caller's to set when the comment is written, and EditComment may switch
	// it; a reply that sets it is refused with ErrIsReply.
	ChangeRequest bool
	// Mentions are the ids of the members a comment tags, in the order given, at most ten (design
	// 2026-10-24 section 17). The caller decides who may be tagged; the store keeps them as given.
	Mentions []string
	// EditedAt is when EditComment last changed the comment, nil when it never has.
	EditedAt *time.Time
}

// CommentEdit is what an edit sets on a comment: every field replaces the stored one.
type CommentEdit struct {
	Body          string
	Mentions      []string
	ChangeRequest bool
}

// Reaction is one person's emoji on a comment or reply (design 2026-11-09). Emoji is a name from the
// API's fixed list, such as "thumbsup"; the store keeps whatever it is given.
type Reaction struct {
	CommentID string
	UserID    string
	Emoji     string
	At        time.Time
}

// CommentThread is a top-level comment with its replies, oldest first: what ListComments pages.
type CommentThread struct {
	Comment
	Replies []Comment
}

// SocialSummary is what a drop representation says about reactions: the counts everyone sees and
// the two facts about the viewer. It is computed for a page of drops in one query (D29).
type SocialSummary struct {
	Likes          int
	Comments       int
	LikedByMe      bool
	BookmarkedByMe bool
	// OpenChangeRequests counts the drop's open change requests, the only comments that are resolved.
	OpenChangeRequests int
}

// SocialRepo stores likes, bookmarks and comments. Every reaction write is idempotent, so a repeated
// PUT or DELETE cannot leave the tables in a state one request did not intend.
type SocialRepo interface {
	Like(ctx context.Context, dropID, userID string, at time.Time) error
	Unlike(ctx context.Context, dropID, userID string) error
	Bookmark(ctx context.Context, dropID, userID string, at time.Time) error
	Unbookmark(ctx context.Context, dropID, userID string) error
	AddComment(ctx context.Context, c *Comment) error // ErrConflict on a duplicate id
	GetComment(ctx context.Context, id string) (*Comment, error)
	// GetCommentByNumber is a drop's top-level comment by its number; ErrNotFound when there is none.
	GetCommentByNumber(ctx context.Context, dropID string, number int) (*Comment, error)
	DeleteComment(ctx context.Context, id string) error // ErrNotFound when gone
	// EditComment replaces a comment's body, mentions and change request mark with e's, and sets
	// EditedAt to at when any of them differs, so saving the same text marks nothing. A change request
	// made conversation loses its resolution, since only a change request is resolved. ErrNotFound for
	// no such comment, ErrIsReply for a reply made a change request.
	EditComment(ctx context.Context, id string, e CommentEdit, at time.Time) error
	// ListComments pages a drop's top-level comments oldest first, on (created_at, id), each with
	// every reply it has, oldest first, so a thread is never split across pages. The cursor is opaque
	// and ErrInvalidCursor for anything this store did not issue.
	ListComments(ctx context.Context, dropID string, opts ListOptions) (Page[CommentThread], error)
	// ListReplies is one thread's replies, oldest first, and empty for a comment with none.
	ListReplies(ctx context.Context, parentID string) ([]Comment, error)
	// Resolve marks a top-level comment resolved by by, at at, on version (nil when nothing is live).
	// It writes only while the comment is unresolved, so a second Resolve keeps the first resolver
	// and reports changed false. ErrNotFound for no such comment, ErrIsReply for a reply.
	Resolve(ctx context.Context, id, by string, version *int, at time.Time) (changed bool, err error)
	// Reopen clears what Resolve wrote; changed is false when the comment was not resolved. The same
	// errors as Resolve.
	Reopen(ctx context.Context, id string) (changed bool, err error)
	// React records userID's emoji on a comment or reply at at; a second identical reaction keeps the
	// first and is not an error, and a comment that is gone is ErrNotFound. Unreact takes it back and is not an error when there is none.
	React(ctx context.Context, commentID, userID, emoji string, at time.Time) error
	Unreact(ctx context.Context, commentID, userID, emoji string) error
	// ListReactions answers every reaction on the comments given, in one round trip, ordered by
	// comment, emoji, time and user. It is an empty slice, never nil, when there are none.
	ListReactions(ctx context.Context, commentIDs []string) ([]Reaction, error)
	// ListBookmarked pages the live drops userID has bookmarked, newest bookmark first, with
	// ListOptions.VisibleTo applied like any other list, so a bookmark on a drop later restricted
	// drops out rather than naming it. It reads Limit, Cursor and VisibleTo only: Query, Types and
	// the admin filters are ignored.
	ListBookmarked(ctx context.Context, userID string, opts ListOptions) (Page[Drop], error)
	// Summaries answers for every drop id given, in one round trip. A drop with no reactions is in
	// the map with zeroes, so a caller can index without checking.
	Summaries(ctx context.Context, dropIDs []string, viewerID string) (map[string]SocialSummary, error)
	DeleteByDrop(ctx context.Context, dropID string) error
}

// Notification kinds (design 2026-10-24 section 4.3).
const (
	NotifyComment = "comment"
	// NotifyChangeRequest is a new top-level comment that is a change request. It is its own kind, so
	// it never groups with conversation from the same person and the bell can tell it apart.
	NotifyChangeRequest = "change_request"
	NotifyReply         = "reply"
	NotifyResolved      = "resolved"
	NotifyReopened      = "reopened"
	NotifyMention       = "mention"
	// An admin decided a query, and a grant change blocked one (connectors design 2026-10-26 section
	// 8.6). A query kind starts with query_; its rows carry the query fields and no comment.
	NotifyQueryDecided = "query_decided"
	NotifyQueryBlocked = "query_blocked"
	// A member asked a drop's owner for access, and someone added a member to a drop (design
	// 2026-12-06). An access kind starts with access_; its rows carry no comment and no query.
	NotifyAccessRequest = "access_request"
	NotifyAccessAdded   = "access_added"
)

// Notification tells one member that something happened: to a comment (a new comment on a drop they
// own or edit, a reply in a thread they wrote in, or their comment resolved or reopened), to a query,
// or to access to a drop. Count is how many events the row stands for, since repeats from one actor
// are grouped into one unread row.
type Notification struct {
	ID        string
	UserID    string
	Kind      string
	DropID    string
	CommentID string
	// SourceID is the comment that caused the line: the reply itself for a reply, and the comment
	// for everything else. The row goes with it, so the bell never quotes words that are gone.
	SourceID string
	ActorID  string
	Count    int
	Excerpt  string
	// QuerySourceID, QueryHash and QueryName name the query of a query kind, and are empty on comment
	// and access kinds; CommentID and SourceID are empty on query and access kinds.
	QuerySourceID string
	QueryHash     string
	QueryName     string
	CreatedAt     time.Time
	ReadAt        *time.Time
}

// Unread is a member's unread notification count, All of them and the ChangeRequests among them.
type Unread struct {
	All            int
	ChangeRequests int
}

// NotificationRepo stores notifications. Rows go with their drop and their comment.
type NotificationRepo interface {
	// Notify joins n into the newest unread row for the same user, kind, drop and actor (and, for a
	// reply, the same thread) created within groupWithin before n.CreatedAt, taking created_at,
	// comment_id, source_id and excerpt from n, and inserts n with count 1 when there is none. The
	// count goes up by one, except for resolved and reopened lines whose row already names the same
	// comment, so a comment resolved again is not counted twice.
	//
	// It answers ErrConflict for a second unread access_request from the same actor to the same user
	// on the same drop, which the table holds to one.
	Notify(ctx context.Context, n *Notification, groupWithin time.Duration) error
	// List pages userID's notifications newest first, on live drops only, with opts.VisibleTo applied
	// the way the drop listings apply it. It reads Limit, Cursor and VisibleTo only.
	List(ctx context.Context, userID string, opts ListOptions) (Page[Notification], error)
	// CountUnread counts what List would show unread, and how many of those are change requests; an
	// empty visibleTo is no visibility filter.
	CountUnread(ctx context.Context, userID, visibleTo string) (Unread, error)
	// MarkRead marks userID's rows among ids read at at; nil ids means all of userID's unread rows.
	// Ids of other users' rows are ignored.
	MarkRead(ctx context.Context, userID string, ids []string, at time.Time) error
	// DeleteReadBefore removes up to limit rows read before before, and counts them.
	DeleteReadBefore(ctx context.Context, before time.Time, limit int) (int, error)
	DeleteByDrop(ctx context.Context, dropID string) error
	// LatestFrom answers userID's newest row of kind on dropID from actorID, read or not, or
	// ErrNotFound. It is how a repeat is told apart from a new event when grouping is not wanted.
	LatestFrom(ctx context.Context, userID, kind, dropID, actorID string) (*Notification, error)
	// MarkReadFrom marks every unread row of kind on dropID from actorID read at at, whoever it was
	// written to, for an event that answers them all.
	MarkReadFrom(ctx context.Context, kind, dropID, actorID string, at time.Time) error
}

// ServerInfo is the database server's version and clock.
type ServerInfo struct {
	Version string    // the server's version number, "16.4"
	Now     time.Time // the database's clock
}

// Diagnostics is what Store.Diagnostics counts.
type Diagnostics struct {
	DatabaseBytes     int64
	TableRows         map[string]int64 // per table, from the database's statistics: estimates
	Members           int
	MembersDisabled   int
	DropsByType       map[string]int // drops that are not deleted
	DropsByVisibility map[string]int
	Versions          int // kept versions: live, ready or superseded, not purged or being purged, of a drop that is not deleted
	Assets            int // ready, of a drop that is not deleted
	FailedDeploys7d   int // versions that failed in the 7 days before now
}

// Store is the root. Tx runs fn against a transaction-scoped Store; returning an error rolls back.
type Store interface {
	Users() UserRepo
	Identities() IdentityRepo
	Drops() DropRepo
	Deploys() DeployRepo
	Tokens() TokenRepo
	Grants() GrantRepo
	OAuthGrants() OAuthGrantRepo
	UploadTickets() UploadTicketRepo
	BrowserLinks() BrowserLinkRepo
	Social() SocialRepo
	Notifications() NotificationRepo
	Quotas() QuotaRepo
	Docs() DocRepo
	Assets() AssetRepo
	DropLimits() DropLimitsRepo
	Connectors() ConnectorRepo
	Tx(ctx context.Context, fn func(tx Store) error) error
	// Savepoint runs fn against a nested scope of the transaction it is called in, so that a
	// statement fn makes which fails does not take the transaction around it with it. Returning an
	// error from fn rolls that scope back and returns the error unwrapped, and the transaction is
	// usable afterwards. Outside a transaction it is ErrOutsideTx rather than a boundary that is not
	// there.
	//
	// It exists for one shape: an insert whose unique violation is a retry rather than a fault,
	// which is what a generated slug's collision is. On Postgres a failed statement aborts the whole
	// transaction, so without a boundary the second attempt fails with "current transaction is
	// aborted" instead of taking the free name that is sitting there, and every attempt after it
	// fails the same way.
	Savepoint(ctx context.Context, fn func(tx Store) error) error
	Migrate(ctx context.Context) error
	// SchemaVersion reports the highest migration recorded in the database, zero when there is no
	// migrations table or nothing in it, and the highest migration this binary embeds. It only reads:
	// it takes no migration lock and creates nothing, so a process that must not migrate can ask
	// whether the schema is the one it was built for.
	SchemaVersion(ctx context.Context) (applied, known int, err error)
	// ServerInfo reads the database server's version and its clock. It only reads.
	ServerInfo(ctx context.Context) (ServerInfo, error)
	// Diagnostics counts what the instance holds, for a report an operator can share: counts only,
	// never a name, an address or anything a member wrote. now is what "the last 7 days" ends at.
	Diagnostics(ctx context.Context, now time.Time) (*Diagnostics, error)
	Ping(ctx context.Context) error
	Close() error
}

type generationKey struct{}

// WithDropGeneration binds delayed document and asset writes to the drop
// generation that granted access before the request body was read.
func WithDropGeneration(ctx context.Context, generation int64) context.Context {
	return context.WithValue(ctx, generationKey{}, generation)
}

func DropGeneration(ctx context.Context) (int64, bool) {
	g, ok := ctx.Value(generationKey{}).(int64)
	return g, ok
}
