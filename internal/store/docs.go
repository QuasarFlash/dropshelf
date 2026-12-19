package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

// Doc is one document of a drop's database (site database design, section 4). Data is the drop's
// own object with the reserved keys excluded; the store sets Rev, the two actors and the two
// timestamps, never the caller's body.
type Doc struct {
	DropID, Collection, ID string
	Rev                    int64
	Data                   json.RawMessage // the drop's own object, reserved keys excluded
	CreatedBy, UpdatedBy   string
	CreatedAt, UpdatedAt   time.Time
}

// Actor is who is writing: the principal's user id, and whether they may edit the drop (owner, editor
// or admin), which the handler decides from access.CanEdit and the statement carries. Editor is what
// lets them update or delete another member's document. In a shared collection (SetShared) every
// actor may, except under another user's own id.
type Actor struct {
	UserID string
	Editor bool
}

// DocLimits is the quota a write is checked against under the drop's usage lock.
type DocLimits struct {
	MaxCollectionsPerDrop, MaxDocsPerDrop, MaxDocsPerMember int // MaxDocsPerMember 0 is no share
	MaxBytesPerDrop, MaxDocBytes                            int64
}

// DocCond is one filter condition. Op is eq, ne, gt, gte, lt, lte or in; Value is a JSON scalar,
// or for in a JSON array of scalars.
type DocCond struct {
	Field, Op string
	Value     json.RawMessage
}

// DocQuery is one page of a listing. OrderBy is a data field, rev, createdAt or updatedAt; After is
// a cursor a previous page returned for the same Where, OrderBy and Desc.
type DocQuery struct {
	Where   []DocCond
	OrderBy string
	Desc    bool
	Limit   int
	After   string
}

// DocAggregate is a grouped read of one collection: a count and aggregates of numeric fields, per
// value of GroupBy, or over the whole collection when GroupBy is empty. Fields are top-level keys
// of data.
type DocAggregate struct {
	Where   []DocCond
	GroupBy string
	// Count is whether the caller wants the count. A group's Count is filled either way.
	Count bool
	Aggs  []DocAgg
	// OrderBy is "" or GroupBy for the store's order of the group's value, "count", or one of Aggs
	// as fn:field, such as sum:amount. Groups that tie keep the order of their value.
	OrderBy string
	Desc    bool
	// Limit is the most groups to return; zero or less is 1000.
	Limit int
	// MaxBytes is the most bytes of groups and values to read. A read over it stops there with
	// ErrAggregateTooLarge, so the caller never holds more. Zero or less is no limit.
	MaxBytes int64
}

// DocAgg is one aggregate. Fn is sum, min, max or avg of a numeric field, or count_distinct: how
// many different values a field holds, of any type, where Field may also be createdBy or updatedBy.
// A missing field and null are no value. Its value is an integer, never null, and it skips nothing.
type DocAgg struct{ Fn, Field string }

// DocGroup is one row of an aggregate. Group is the group's value as JSON: null for documents
// without the field or with null there, and for a read with no GroupBy. Values holds one JSON
// value per Aggs: a number, null when no document of the group has a number in the field, or for a
// distinct count an integer.
type DocGroup struct {
	Group  json.RawMessage
	Count  int64
	Values []json.RawMessage
}

// DocPage is a page of documents and the cursor of the next, "" on the last.
type DocPage struct {
	Items []Doc
	Next  string
}

type CollectionStat struct {
	Name  string
	Docs  int
	Bytes int64
	// Shared is whether anyone who can open the drop may change and delete the collection's
	// documents, not only their creator.
	Shared bool
}

type DocUsage struct {
	Docs        int
	Bytes       int64
	Collections int
}

// ImportDoc is one line of an import (data migration design section 5.1), parsed and checked by
// the caller: ID is set, and Data is an object without the reserved keys. Rev is the rev the
// document was read with, 0 when the line carried none. CreatedBy and CreatedAt are the line's and
// are used only under ImportOptions.KeepAuthors; a zero CreatedAt means now.
type ImportDoc struct {
	Line      int
	ID        string
	Rev       int64
	Data      json.RawMessage
	CreatedBy string
	CreatedAt time.Time
}

// ImportOptions shape one import. KeepAuthors is the owner's and admins' (design section 6): new
// documents keep the line's createdBy and createdAt. Without it every new document is the
// importer's.
type ImportOptions struct {
	Force, DryRun, KeepAuthors bool
}

// DocConflict is a document that changed since it was read: Read is the rev the caller had, Stored
// the rev it has now.
type DocConflict struct {
	ID           string
	Read, Stored int64
}

// LineError is a line the import refused, numbered as in the caller's file.
type LineError struct {
	Line   int
	Reason string
}

// ImportResult is what an import did or, refused or dry, would have done. Applied is true only for
// an import that committed.
type ImportResult struct {
	Applied                                                bool
	Created, Recreated, Replaced, Unchanged, AuthoredByYou int
	Conflicts                                              []DocConflict
	Errors                                                 []LineError
	After                                                  DocUsage
}

// DocTarget is one document a delete names (data migration design section 7). Rev 0 deletes
// whatever is stored; any other Rev must match it.
type DocTarget struct {
	ID  string `json:"id"`
	Rev int64  `json:"rev"`
}

// DeleteResult is what a delete by ids did, or why it did nothing.
type DeleteResult struct {
	Deleted   int
	Missing   []string
	Conflicts []DocConflict
}

var (
	// ErrForbidden is a write on a document its actor may not change: not the creator, not an editor.
	ErrForbidden = errors.New("store: forbidden")
	// ErrDocTooLarge is a document whose stored form is over DocLimits.MaxDocBytes.
	ErrDocTooLarge = errors.New("store: document too large")
	// ErrAggregateTooLarge is an aggregate whose groups are over the bytes its caller reads.
	ErrAggregateTooLarge = errors.New("store: the aggregate's groups are larger than its reader takes")
	// ErrReservedID is a create under an id that is another user's id: a user's id is that user's
	// (design section 5.3), so nobody, an editor included, occupies a member's slot first.
	ErrReservedID = errors.New("store: the id belongs to another member")
)

// QuotaExceeded is a write the drop's or the member's quota refuses. Quota names which: docs,
// memberDocs, bytes or collections.
type QuotaExceeded struct{ Quota string }

func (e *QuotaExceeded) Error() string { return "store: quota exceeded: " + e.Quota }

// DocRepo stores a drop's documents. Every write runs in a transaction that locks the drop's
// db_usage row first, decides ownership in the statement, takes its rev from docs_events_seq under
// that lock, and announces itself with pg_notify inside the same transaction, so a rolled-back write
// is never announced. A caller already inside Tx gets the write in its own transaction.
type DocRepo interface {
	// Create inserts d as its actor. ErrConflict when the id exists, ErrReservedID when it is another
	// user's id, *QuotaExceeded or ErrDocTooLarge when the drop or the member has no room.
	Create(ctx context.Context, d *Doc, by Actor, lim DocLimits) (*Doc, error)
	// Get is ErrNotFound for a document that does not exist.
	Get(ctx context.Context, dropID, collection, id string) (*Doc, error)
	List(ctx context.Context, dropID, collection string, q DocQuery) (DocPage, error)
	// Aggregate counts and sums a collection's documents in one statement. An aggregate reads a
	// field only where it is a number; skipped is how many of the documents read have, in a field
	// some aggregate reads, a value that is neither a number nor null. A read with no GroupBy
	// answers one row, of an empty collection too.
	Aggregate(ctx context.Context, dropID, collection string, q DocAggregate) (groups []DocGroup, skipped int64, err error)
	// Patch merges shallowly; a key whose merge value is JSON null is removed. ErrNotFound,
	// ErrForbidden, *QuotaExceeded or ErrDocTooLarge.
	Patch(ctx context.Context, dropID, collection, id string, merge json.RawMessage, by Actor, now time.Time, lim DocLimits) (*Doc, error)
	// Put replaces data whole, or creates the document when it does not exist, and reports which. The
	// create is refused with ErrReservedID under another user's id; a replace is not.
	Put(ctx context.Context, dropID, collection, id string, data json.RawMessage, by Actor, now time.Time, lim DocLimits) (*Doc, bool, error)
	// Delete is ErrNotFound or ErrForbidden.
	Delete(ctx context.Context, dropID, collection, id string, by Actor) error
	Collections(ctx context.Context, dropID string) ([]CollectionStat, error)
	Usage(ctx context.Context, dropID string) (DocUsage, error)
	// SetShared makes a collection shared, or takes that back, and reports whether it changed. In a
	// shared collection anyone who can open the drop may update and delete a document, where
	// otherwise only its creator and an editor may; a document under a user's own id stays that
	// user's. The collection need not hold a document yet, and a wipe keeps the rule.
	SetShared(ctx context.Context, dropID, collection string, shared bool, by string, now time.Time) (bool, error)
	DeleteCollection(ctx context.Context, dropID, collection string) (int, error)
	DeleteByDrop(ctx context.Context, dropID string) error
	// Export calls fn for every document of the collection in ascending created_at, id.
	Export(ctx context.Context, dropID, collection string, fn func(*Doc) error) error
	// Import merges docs into the collection in one transaction under the drop's usage lock (data
	// migration design section 5.2). Equal data is unchanged whatever its rev; a stored rev that
	// differs from the line's is a conflict unless Force. Any conflict or refused line writes
	// nothing and is reported in the result with a nil error; a final state over a drop limit that
	// grew writes nothing and is *QuotaExceeded, with the result filled in. A dry run does
	// everything and rolls back. It opens its own transaction and is refused inside Tx.
	Import(ctx context.Context, dropID, collection string, docs []ImportDoc, by Actor, now time.Time, lim DocLimits, opt ImportOptions) (ImportResult, error)
	// DeleteDocs deletes the named documents in one transaction under the usage lock. A missing id is
	// reported in Missing, never refused, so a rerun is harmless. A target whose Rev differs from
	// the stored one is a conflict unless force, and any conflict deletes nothing. An id named twice
	// is deleted and counted once. It opens its own transaction and is refused inside Tx.
	DeleteDocs(ctx context.Context, dropID, collection string, targets []DocTarget, force bool) (DeleteResult, error)
}

// Repr is the flat representation every surface answers (design section 4): the six reserved keys
// beside the drop's own. Numbers keep their text, so 1.0 stays 1.0.
func (d *Doc) Repr() map[string]any {
	m := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(d.Data))
	dec.UseNumber()
	_ = dec.Decode(&m)
	m["id"], m["rev"], m["createdBy"], m["updatedBy"] = d.ID, d.Rev, d.CreatedBy, d.UpdatedBy
	m["createdAt"], m["updatedAt"] = d.CreatedAt.UTC().Format(ReprTimeLayout), d.UpdatedAt.UTC().Format(ReprTimeLayout)
	return m
}

// ReprTimeLayout is RFC 3339 in UTC at the millisecond precision the store keeps.
const ReprTimeLayout = "2006-01-02T15:04:05.000Z07:00"

var docIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// ValidDocID is the id rule every surface applies (site database design section 4).
func ValidDocID(id string) bool { return docIDPattern.MatchString(id) }

// ReservedDocKey reports whether k is one of the six keys the store sets, never a document's body.
func ReservedDocKey(k string) bool {
	switch k {
	case "id", "rev", "createdBy", "updatedBy", "createdAt", "updatedAt":
		return true
	}
	return false
}
