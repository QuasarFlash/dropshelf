package connector

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// ServedInput names one query of one version of a drop, and who asks for it. VisitorID is "" for
// a visitor who is not signed in.
type ServedInput struct {
	Drop      *store.Drop
	DeployID  string
	Name      string
	VisitorID string
	// SourceName, when set, is the source the query was asked for on: a query of another source is
	// not found. ListedOnly is for a member's agent: a query that is not listed, or whose listing
	// was denied, is not found.
	SourceName string
	ListedOnly bool
}

// ServedQuery is a stored query as it stands now, for whoever is about to run it: a drop's page,
// or a member's agent asking a listed query. Both run what this answers, so neither can run what
// the other would refuse.
type ServedQuery struct {
	Query  *store.DropQuery
	Source *store.ConnectorSource
	// State is the approval read now, never the one the version was deployed under: pending for a
	// query nobody decided on, and blocked for one its source no longer allows, whatever was
	// decided, unless it is denied. Reason is the approval's, and empty for that override.
	State, Reason string
	// RunAs is whose connection serves the call on a source that signs members in, as the access
	// resolver answers; zero for a database. Own is whether that is the visitor's own, which is
	// also so for a visitor who is not signed in and so has none.
	RunAs RunAs
	Own   bool
}

// Served reads the query in.Name of the version in.DeployID with its source, its approval and
// whose connection serves it. It is store.ErrNotFound when the version has no such query, when
// there is no version, when the query's source is gone, and for what in.SourceName and
// in.ListedOnly leave out. Those are settled first, before the approval is read or the resolver
// asked, so that nothing else that fails can make a query that may not be served read as anything
// but not found. It runs nothing.
func Served(ctx context.Context, st store.Store, in ServedInput) (*ServedQuery, error) {
	if in.DeployID == "" {
		return nil, store.ErrNotFound
	}
	q, err := st.Connectors().DeployQuery(ctx, in.DeployID, in.Name)
	if err != nil {
		return nil, err
	}
	if in.ListedOnly {
		if !q.Listed {
			return nil, store.ErrNotFound
		}
		denied, err := st.Connectors().ListingDenied(ctx, in.Drop.ID, in.Name)
		if err != nil {
			return nil, err
		}
		if denied {
			return nil, store.ErrNotFound
		}
	}
	src, err := st.Connectors().GetSource(ctx, q.SourceID)
	if err != nil {
		return nil, err
	}
	if in.SourceName != "" && src.Name != in.SourceName {
		return nil, store.ErrNotFound
	}
	out := &ServedQuery{Query: q, Source: src, State: store.QueryPending}
	a, err := st.Connectors().GetApproval(ctx, in.Drop.ID, src.ID, q.SQLHash)
	switch {
	case err == nil:
		out.State, out.Reason = a.State, a.Reason
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	if !SignsMembersIn(src) {
		return out, nil
	}
	// What the source itself no longer allows runs for nobody, whatever the query's state says:
	// the re-check that writes the state comes after the source's change, and may fail.
	if !OwnAccessAllowed(q, src) && out.State != store.QueryDenied {
		out.State, out.Reason = store.QueryBlocked, ""
	}
	if out.RunAs, err = ResolveAccess(ctx, st, Call{DropID: in.Drop.ID, Source: src, Query: q, VisitorID: in.VisitorID}); err != nil {
		return nil, err
	}
	out.Own = out.RunAs.Access != "" && out.RunAs.Access != "none" && out.RunAs.Member == in.VisitorID
	return out, nil
}

// SignsMembersIn reports whether src's kind signs each member in, so that its queries run on a
// member's connection and not on a credential of the source's.
func SignsMembersIn(src *store.ConnectorSource) bool {
	k, err := KindOf(src)
	if err != nil {
		return false
	}
	_, ok := k.(OwnAccessKind)
	return ok
}

// ViewerOf is who a served query's viewer parameters are filled from: the member's own row, read
// only when the query has such parameters and somebody is signed in. A cookie or a token names the
// member and nothing else of them. users is where members are read by id.
func ViewerOf(ctx context.Context, users interface {
	Get(ctx context.Context, id string) (*store.User, error)
}, q *store.DropQuery, userID, email string) (Viewer, error) {
	viewer := Viewer{UserID: userID, Email: email}
	if len(q.ViewerParams) == 0 || userID == "" {
		return viewer, nil
	}
	u, err := users.Get(ctx, userID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return viewer, err
	}
	if u != nil {
		viewer.Email, viewer.User = u.Email, u
	}
	return viewer, nil
}

// Args is the arguments a run of the query takes, from the request's values and the viewer. A
// *ParamError is the caller's mistake; any other error is the query's or its source's.
func (sq *ServedQuery) Args(values url.Values, viewer Viewer, now time.Time) ([]any, error) {
	kind, err := KindOf(sq.Source)
	if err != nil {
		return nil, err
	}
	return kind.Args(sq.Query, sq.Source, values, viewer, now)
}

// CacheFor is how long an answer of the query is kept: the query's own time, else its source's
// default, and never less than the source's least.
func (sq *ServedQuery) CacheFor() time.Duration {
	cacheFor := sq.Source.CacheDefault
	if sq.Query.Cache != nil {
		cacheFor = *sq.Query.Cache
	}
	return max(cacheFor, sq.Source.CacheMin)
}

// Failure is why a run did not answer, as far as whoever asked is told. Each caller words it for
// its own reader; which failure an error is, is decided here once.
type Failure int

const (
	// FailedOther is anything not named below: the caller logs it and says only that it failed.
	FailedOther Failure = iota
	FailedRateLimited
	FailedBusy
	FailedTimeout
	FailedTooManyRows
	FailedTooLarge
	// FailedSource is the source's own refusal, a *SourceError.
	FailedSource
	FailedToolNotAllowed
	FailedTool
	FailedNotConnected
	FailedNeedsReauth
)

// FailureOf reads a run's error. An error that is several of these is the first of them.
func FailureOf(err error) Failure {
	var limited *RateLimitError
	var se *SourceError
	switch {
	case errors.As(err, &limited):
		return FailedRateLimited
	case errors.Is(err, ErrBusy):
		return FailedBusy
	case errors.Is(err, ErrTimeout):
		return FailedTimeout
	case errors.Is(err, ErrTooManyRows):
		return FailedTooManyRows
	case errors.Is(err, ErrTooLarge):
		return FailedTooLarge
	case errors.As(err, &se):
		return FailedSource
	case errors.Is(err, ErrToolNotAllowed):
		return FailedToolNotAllowed
	case errors.Is(err, ErrToolFailed):
		return FailedTool
	case errors.Is(err, ErrNotConnected):
		return FailedNotConnected
	case errors.Is(err, ErrNeedsReauth):
		return FailedNeedsReauth
	}
	return FailedOther
}
