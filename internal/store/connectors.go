package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Connectors (design 2026-10-26): sources an admin connects, the queries a drop's version declares,
// their approvals per drop, and run counters per day.

// A grant's rules: its policy, and which drops may run queries under it (grants addendum 10). The
// open policy serves a query at once; package connector names the policies there are.
const (
	PolicyOpen = "open"

	GrantVisibilityAny        = "any"
	GrantVisibilityRestricted = "restricted"
)

// Query approval states (design section 8.6). Blocked is set and lifted only by a scope change.
const (
	QueryApproved = "approved"
	QueryPending  = "pending"
	QueryDenied   = "denied"
	QueryBlocked  = "blocked"
)

// ScopeEntry is a schema, or one table or view in it. Database is set on Snowflake and empty on
// Postgres (design section 6.6).
type ScopeEntry struct {
	Database string `json:"database,omitempty"`
	Schema   string `json:"schema"`
	Table    string `json:"table,omitempty"`
}

// Grant kinds (grants addendum, section 2): a person by email, or every member; package connector
// names the kinds there are. GrantRole names a binding to the source's whole role, which only an
// admin's deploy makes; no grant row has it.
const (
	GrantEmail    = "email"
	GrantEveryone = "everyone"
	GrantRole     = "role"
	// GrantMember is what a query bound to one member's connection runs under: the value is the
	// member's id. It is a binding only; no grant on a source has this kind.
	GrantMember = "member"
)

// SourceGrant is who may use a source and what they may read: everything the role reads (All), or
// the schemas and tables in Scope. A grant is named by its kind and value.
type SourceGrant struct {
	// ID is the grant's own: a save keeps it, so changing who the grant is for keeps its queries.
	// Empty on a grant not saved yet; the store gives it one.
	ID    string       `json:"id,omitempty"`
	Kind  string       `json:"kind"`
	Value string       `json:"value"`
	All   bool         `json:"all"`
	Scope []ScopeEntry `json:"scope,omitempty"`
	// Policy is open (a query under the grant is approved at deploy) or another policy package
	// connector names; Visibility is any or restricted (only restricted and private drops may use it). The
	// store writes an empty one as open and any (grants addendum 10).
	Policy     string `json:"policy"`
	Visibility string `json:"visibility"`
	// Note is the admin's own words on why the grant is there; nobody else sees it.
	Note string `json:"note,omitempty"`
}

// GrantRef names a grant a query is bound to, or the role (Kind GrantRole, Value empty). A binding
// carries the grant's ID, which is what it is matched by, so a grant given to someone else keeps its
// queries; Kind and Value say who it was for when the query was bound, and a reader shows the
// grant's present grantee in their place while the grant exists.
type GrantRef struct {
	ID    string `json:"id,omitempty"`
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
}

// Names reports whether r is g, by the grant's id; the role names no grant.
func (r GrantRef) Names(g SourceGrant) bool { return r.ID != "" && r.ID == g.ID }

// RefOf is a binding to g.
func RefOf(g SourceGrant) GrantRef { return GrantRef{ID: g.ID, Kind: g.Kind, Value: g.Value} }

// The states of a member's connection to a source that signs each member in.
const (
	ConnConnected   = "connected"
	ConnNeedsReauth = "needs_reauth"
)

// Connection is one member's sign-in to one source. SecretSealed is the token set, sealed like a
// source's credential; nothing returns it.
type Connection struct {
	SourceID, UserID        string
	SecretSealed            []byte
	State, LastError        string
	ExpiresAt               *time.Time
	ConnectedAt, LastUsedAt time.Time
}

// ConsentKey names one query of a drop, by its source and hash, that a member confirmed.
type ConsentKey struct{ SourceID, SQLHash string }

// Consent is one member's confirmation of one query of a drop.
type Consent struct {
	DropID, SourceID, SQLHash, UserID string
	ConfirmedAt                       time.Time
}

// ConnectorSource is one connected source. A database has exactly one of SecretSealed and SecretRef;
// a source whose members each sign in may have neither.
type ConnectorSource struct {
	ID, Name, Kind, Driver string
	// Config is the driver's non-secret fields.
	Config        json.RawMessage
	SecretSealed  []byte
	SecretRef     string
	CacheDefault  time.Duration
	CacheMin      time.Duration
	Timeout       time.Duration
	MaxRows       int
	MaxConcurrent int
	MaxBytes      int64
	// Grants are filled by every read; CreateSource stores them, and SetGrants replaces them and
	// moves GrantsVersion.
	Grants        []SourceGrant
	GrantsVersion int64
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// DropQuery is one named query of one version, as its queries file declared it. SQL is the
// author's text; SQLHash keys its approval (design section 8.5).
type DropQuery struct {
	DeployID, Name, SourceID, SQL, SQLHash string
	// Tool and Args are a tool call: the row of a source whose kind calls tools has these and no
	// SQL. SQLHash is the row's hash whichever it is.
	Tool string
	Args json.RawMessage
	// Docs is a read of one of the drop's own collections, as the JSON its kind wrote: the row of
	// the built-in documents source has this and neither SQL nor Tool.
	Docs         json.RawMessage
	Params       json.RawMessage
	ViewerParams []string
	// Cache is the query's own cache time; nil means the source's default.
	Cache   *time.Duration
	Columns json.RawMessage
	// Relations are what the planner reported the query reads, and Named the relations its text
	// names, each [{database?, schema, name}]; BoundTo is the grant or grants it runs under.
	Relations, Named json.RawMessage
	BoundTo          []GrantRef
	// Listed offers the query to be found and asked by a member who may open the drop, under
	// Description; Note is how to read its answer. None of the three is in SQLHash.
	Listed            bool
	Description, Note string
}

// ListedQuery is a listed query of a drop's live version, with its drop and its source. Rank is
// how well it fits the question it was found by, larger for better, and zero when none was asked.
type ListedQuery struct {
	Drop   Drop
	Query  DropQuery
	Source ConnectorSource
	Rank   float64
}

// QueryApproval is a query's state in one drop, keyed by drop, source and hash, so it carries across
// versions until the SQL or its parameters change (design section 8.6).
type QueryApproval struct {
	DropID, SourceID, SQLHash, State, Reason, PriorState, DecidedBy, FirstName string
	// Note is the admins' own words on the query, kept across decisions; only admins see it.
	Note      string
	DecidedAt time.Time
}

// QueryStat is one day of one query's runs. DropID is "-" for run_query.
type QueryStat struct {
	DropID, SourceID, SQLHash string
	Day                       time.Time
	Runs, CacheHits, Errors   int64
	// Asks counts the asks of a listed query and AsksStopped those that found no connection to
	// run on. An ask is counted apart from the run it may start.
	Asks, AsksStopped int64
	TotalMS, MaxMS    int64
	LastRunAt         *time.Time
	LastError         string
}

// SourceQuery is one distinct query of a source in one drop, with its SQL and approval, for a scope
// re-check.
type SourceQuery struct {
	DropID, DropSlug, SQLHash, SQL, State, PriorState string
	Params                                            json.RawMessage
	// BoundTo is what the query runs under in the same version as SQL: the serving one, else the
	// newest, an upload still in flight included.
	BoundTo []GrantRef
}

// ServedQuery is one query a drop serves on a source, as a re-check needs it: its approval, and the
// row of its serving version (the live version when it has the query, else the newest kept one).
type ServedQuery struct {
	DropID, DropSlug, SourceID, SQLHash, Name, State, PriorState string
	Reason, DeployedBy                                           string
	// Tool is the tool a call names, empty for a statement.
	Tool             string
	Relations, Named json.RawMessage
	BoundTo          []GrantRef
}

// SourceUsage is a source's footprint on the admin's list: the drops out of the trash with a kept
// version (live, ready or superseded, not purged) that reads it, their queries waiting for an
// admin, and the errors of its runs on one day.
type SourceUsage struct {
	Drops, Waiting int
	// Blocked is its queries that are blocked, of drops out of the trash.
	Blocked   int
	ErrorsDay int64
}

// Listing is what a drop's live version says of offering a query to members' agents, and whether
// an admin stopped it. A denial belongs to the drop and the query's name, so it can be set while
// Listed is false and stays when the query is listed again.
type Listing struct {
	Listed            bool
	Description, Note string
	Denied            bool
	DeniedReason      string
}

// ApprovalRow is one line of the admin's Queries list.
type ApprovalRow struct {
	QueryApproval
	DropSlug, SourceName, SQL, DeployedBy string
	// Name is the query's name in the version SQL is from, and Listing what the live version says.
	Name    string
	Listing Listing
	// Tool is the tool a call names, empty for a statement.
	Tool string
	// Docs is the read of a collection, from the same version as SQL; nil for a statement or a call.
	Docs json.RawMessage
	// BoundTo is what the query runs under, from the same version as SQL.
	BoundTo []GrantRef
	// Stats7d sums the seven days up to ApprovalListOptions.Now.
	Stats7d QueryStat
}

// ApprovalListOptions filters the Queries list. Now anchors the seven days of stats; zero is the
// clock.
type ApprovalListOptions struct {
	SourceID, DropID, State string
	// DropSlugHas, when set, keeps the queries of the drops out of the trash whose slug has this
	// text in it, so a list can be narrowed while the slug is still being typed.
	DropSlugHas string
	// Under, when set, keeps the queries bound to the role, or to any of its grants.
	Under  *BoundUnder
	Limit  int
	Cursor string
	Now    time.Time
}

// BoundUnder is what the Queries list is filtered to: the role, or grants by id.
type BoundUnder struct {
	Role bool
	IDs  []string
}

// ErrSourceInUse is a delete of a source a kept version still names.
var ErrSourceInUse = errors.New("store: source is used by a kept version")

// InUseError names the drops whose kept versions use the source.
type InUseError struct{ Slugs []string }

func (e *InUseError) Error() string {
	return "store: source is used by a kept version of " + strings.Join(e.Slugs, ", ")
}
func (e *InUseError) Is(target error) bool { return target == ErrSourceInUse }

type ConnectorRepo interface {
	// CreateSource stores the source and its grants. ErrConflict on a taken name.
	CreateSource(ctx context.Context, s *ConnectorSource) error
	// UpdateSource writes every field but its grants, CreatedBy and CreatedAt. ErrNotFound when missing.
	UpdateSource(ctx context.Context, s *ConnectorSource) error
	GetSource(ctx context.Context, id string) (*ConnectorSource, error)
	// LockSource is GetSource holding the row until the transaction ends, so that a change to the
	// source and a write that depends on what it says cannot pass each other.
	LockSource(ctx context.Context, id string) (*ConnectorSource, error)
	GetSourceByName(ctx context.Context, name string) (*ConnectorSource, error)
	ListSources(ctx context.Context) ([]ConnectorSource, error)
	// DeleteSource refuses with an *InUseError while a version that is not purged names the source,
	// and removes the purged versions' rows with it. ErrNotFound when missing.
	DeleteSource(ctx context.Context, id string) error
	// SetGrants replaces a source's grants while its grants version is still want, and answers the
	// new version; ErrConflict when it moved, and then nothing changes.
	SetGrants(ctx context.Context, sourceID string, g []SourceGrant, want int64) (int64, error)
	// GrantsVersion is the source's grants version now, for a deploy's check inside its transaction.
	GrantsVersion(ctx context.Context, sourceID string) (int64, error)

	PutDeployQueries(ctx context.Context, deployID string, qs []DropQuery) error
	DeployQueries(ctx context.Context, deployID string) ([]DropQuery, error)
	// DeployQuery is ErrNotFound when the version declares no such query.
	DeployQuery(ctx context.Context, deployID, name string) (*DropQuery, error)
	// DeleteDeployQueries is what purging a version does to its queries.
	DeleteDeployQueries(ctx context.Context, deployID string) error

	// EnsureApproval inserts a when no row holds its key, and either way leaves the stored row in a.
	EnsureApproval(ctx context.Context, a *QueryApproval) (created bool, err error)
	GetApproval(ctx context.Context, dropID, sourceID, hash string) (*QueryApproval, error)
	// SetApproval writes state, reason, prior_state, decided_by and decided_at. ErrNotFound when missing.
	SetApproval(ctx context.Context, a *QueryApproval) error
	// SetApprovalNote sets an approval's note, and nothing else. ErrNotFound when missing.
	SetApprovalNote(ctx context.Context, dropID, sourceID, hash, note string) error
	// SetApprovalIf is SetApproval only while the row's state is still want; it reports whether it wrote.
	SetApprovalIf(ctx context.Context, a *QueryApproval, want string) (bool, error)
	// ListApprovals is newest decision first.
	ListApprovals(ctx context.Context, opts ApprovalListOptions) (Page[ApprovalRow], error)
	QueriesForSource(ctx context.Context, sourceID string) ([]SourceQuery, error)
	// ResealSecret writes a source's sealed credential alone, and only while it is still from, so a
	// reseal never reverts an admin's change made since it read the source. It reports whether it wrote.
	ResealSecret(ctx context.Context, sourceID string, from, to []byte) (bool, error)
	// SourceUsage is every source's usage, keyed by source id, with the errors of day (UTC).
	SourceUsage(ctx context.Context, day time.Time) (map[string]SourceUsage, error)
	// PlannedQuery is what the newest version holding a drop's query recorded: its columns, its
	// relations and the relations its text names. ErrNotFound when no version holds it.
	PlannedQuery(ctx context.Context, dropID, sourceID, hash string) (columns, relations, named json.RawMessage, err error)
	// ServedQueries is every approval on the source that is not denied and that some version serves,
	// with that version's row.
	ServedQueries(ctx context.Context, sourceID string) ([]ServedQuery, error)
	// ServedByDrop is ServedQueries for one drop, across its sources.
	ServedByDrop(ctx context.Context, dropID string) ([]ServedQuery, error)

	// SearchListed finds the listed queries a question fits, best first, then by the drop's slug
	// and the query's name: those of the live version of a drop that is not deleted and not
	// expired at now, whose approval is approved and whose listing no admin denied. It does not
	// ask who may open the drop: the caller does. It fits by any of its words, each read as its stem,
	// and one that more of the words fit comes first. A question with no words in it finds nothing.
	SearchListed(ctx context.Context, question string, now time.Time, limit, offset int) ([]ListedQuery, error)
	// SearchListedIn is SearchListed among one drop's listed queries.
	SearchListedIn(ctx context.Context, dropID, question string, now time.Time, limit, offset int) ([]ListedQuery, error)
	// ListedByDrop is every listed query of one drop under the same rules, by name.
	ListedByDrop(ctx context.Context, dropID string, now time.Time) ([]ListedQuery, error)
	// ListedAll is every listed query under the same rules, by the drop's slug and then by name,
	// from the one after afterSlug and afterName: both empty starts at the first.
	ListedAll(ctx context.Context, now time.Time, limit int, afterSlug, afterName string) ([]ListedQuery, error)
	// DenyListing records an admin's no to one listing, replacing an earlier one; the query still
	// runs for the page. AllowListing lifts it, and is no error when there is none.
	DenyListing(ctx context.Context, dropID, name, by, reason string, at time.Time) error
	AllowListing(ctx context.Context, dropID, name string) error
	ListingDenied(ctx context.Context, dropID, name string) (bool, error)
	// ListingDenials is the drop's denied listings: each query's name with the reason given.
	ListingDenials(ctx context.Context, dropID string) (map[string]string, error)

	// AddStats adds counters into the day's rows, keeping the larger MaxMS and the later run.
	AddStats(ctx context.Context, rows []QueryStat) error
	DeleteStatsBefore(ctx context.Context, day time.Time) (int, error)
	// DeleteByDrop removes a drop's approvals and stats, for the drop purge.
	DeleteByDrop(ctx context.Context, dropID string) error
	// PutConnection stores a member's connection to a source, replacing the one they had.
	PutConnection(ctx context.Context, c *Connection) error
	GetConnection(ctx context.Context, sourceID, userID string) (*Connection, error)
	// LockConnection reads a connection and holds its row until the transaction ends, so one
	// refresh of a rotating token runs at a time.
	LockConnection(ctx context.Context, sourceID, userID string) (*Connection, error)
	ConnectionsByUser(ctx context.Context, userID string) ([]Connection, error)
	// ConnectionsBySource lists every member's connection to one source, oldest first.
	ConnectionsBySource(ctx context.Context, sourceID string) ([]Connection, error)
	CountConnections(ctx context.Context, sourceID string) (int, error)
	SetConnectionState(ctx context.Context, sourceID, userID, state, lastError string) error
	TouchConnection(ctx context.Context, sourceID, userID string, at time.Time) error
	DeleteConnection(ctx context.Context, sourceID, userID string) error
	// DeleteConnections forgets every member's connection to a source, and returns how many.
	DeleteConnections(ctx context.Context, sourceID string) (int, error)
	// DeleteSourceConsents forgets every member's confirmation of a source's queries.
	DeleteSourceConsents(ctx context.Context, sourceID string) error
	// ResealConnection swaps a connection's sealed token set, if it is still from.
	ResealConnection(ctx context.Context, sourceID, userID string, from, to []byte) (bool, error)
	// AllConnections lists every connection, for resealing.
	AllConnections(ctx context.Context) ([]Connection, error)

	// PutConsents records that a member confirmed these queries of a drop.
	PutConsents(ctx context.Context, dropID, userID string, keys []ConsentKey, at time.Time) error
	// MissingConsents returns the keys the member has not confirmed for the drop, in the order given.
	MissingConsents(ctx context.Context, dropID, userID string, keys []ConsentKey) ([]ConsentKey, error)
	// QueryConsents lists every member's confirmations of a drop's queries, newest first.
	QueryConsents(ctx context.Context, dropID string) ([]Consent, error)
	// DeleteDropConsents forgets a member's confirmations of a drop's queries; userID "" forgets
	// every member's.
	DeleteDropConsents(ctx context.Context, dropID, userID string) error
	// AccessChoice is a member's stored choice for a drop, "" when they made none.
	AccessChoice(ctx context.Context, dropID, userID string) (string, error)
	// SetAccessChoice stores the choice; "" removes it.
	SetAccessChoice(ctx context.Context, dropID, userID, access string) error

	// NotifyInvalidation announces payload to every replica's runtime; inside a transaction it is
	// sent when the transaction commits.
	NotifyInvalidation(ctx context.Context, payload string) error
}
