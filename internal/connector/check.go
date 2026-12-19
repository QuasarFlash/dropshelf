package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/store"
)

// CheckedQuery is a query of a deploy that passed every check, ready to record. Query carries its
// relations, the relations its text names and what it runs under; Source carries the grants
// version the check read, which Record holds the deploy to.
type CheckedQuery struct {
	Query  store.DropQuery
	Source *store.ConnectorSource
}

// CheckError is a queries file refused, in words an agent can act on. It always names the query
// when there is one.
type CheckError struct {
	Query, Msg string
}

func (e *CheckError) Error() string { return e.Msg }

// QueryState is one query of a recorded version and its approval, for the deploy's answer.
type QueryState struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	State  string `json:"state"`
	// BoundTo is what the query runs under (grants addendum 3).
	BoundTo []store.GrantRef `json:"boundTo"`
}

// Checker is what the deploy service asks about a version's queries (design section 8.3).
type Checker struct {
	Store   store.Store
	Runtime *Runtime
	// Groups are a member's groups from their last sign-in.
	Groups func(ctx context.Context, userID string) ([]string, error)
}

func refuse(query, format string, args ...any) error {
	return &CheckError{Query: query, Msg: fmt.Sprintf(format, args...)}
}

// Check parses and checks a queries file for a version deployed by p to the drop dropID ("" for a
// new drop) with this visibility. Every query must name a source p may use and the drop may use
// (section 6.2); a query whose source, SQL and parameters the drop already has an approval for was
// checked before and is not planned again; every other one is planned, kept to its source's scope
// and described.
func (c *Checker) Check(ctx context.Context, p auth.Principal, dropID, visibility string, file []byte) ([]CheckedQuery, error) {
	defs, err := ParseQueryFile(file)
	if err != nil {
		return nil, refuse("", "%v", err)
	}
	var groups []string
	if c.Groups != nil && p.UserID != "" {
		if groups, err = c.Groups(ctx, p.UserID); err != nil {
			return nil, err
		}
	}
	sources := map[string]*store.ConnectorSource{}
	out := make([]CheckedQuery, 0, len(defs))
	for _, def := range defs {
		src, ok := sources[def.Source]
		if !ok {
			src, err = c.Store.Connectors().GetSourceByName(ctx, def.Source)
			if errors.Is(err, store.ErrNotFound) && def.Docs != nil {
				return nil, refuse(def.Name, "query %s reads collection %s, and this server has no built-in source for a drop's documents; it is made when the server starts with platform.db.enabled on", def.Name, def.Docs.Collection)
			}
			if errors.Is(err, store.ErrNotFound) {
				return nil, refuse(def.Name, "query %s names source %s, which does not exist; list the sources you may use with list_sources", def.Name, def.Source)
			}
			if err != nil {
				return nil, err
			}
			sources[def.Source] = src
		}
		if def.Docs != nil && !BuiltIn(src) {
			return nil, refuse(def.Name, "query %s reads collection %s, and this server has a source named %s of its own, so a query cannot read a drop's documents; an admin can rename that source and restart the server to turn this on",
				def.Name, def.Docs.Collection, DocsSource)
		}
		k, err := KindOf(src)
		if err != nil {
			return nil, refuse(def.Name, "query %s uses source %s, whose kind %s this server does not have", def.Name, src.Name, src.Kind)
		}
		if err := k.ValidateDef(def); err != nil {
			return nil, refuse(def.Name, "%v", err)
		}
		q, err := k.Check(ctx, c, CheckInput{Principal: p, Who: WhoOf(p, groups), DropID: dropID, Visibility: visibility, Def: def, Source: src})
		if err != nil {
			return nil, err
		}
		// The listing is the file's word about the query, the same for every kind, and no part of
		// what the kind checked or hashed.
		q.Listed, q.Description, q.Note = def.Listed, def.Description, def.Note
		out = append(out, CheckedQuery{Query: q, Source: src})
	}
	return out, nil
}

func nonNil(ps []Param) []Param {
	if ps == nil {
		return []Param{}
	}
	return ps
}

// planned is what checking a query learns: its columns, the relations its plan reads and its text
// names, and the catalog they were judged against.
type planned struct {
	cols        json.RawMessage
	rels, named Relations
	cat         Catalog
}

func nonNilRels(r Relations) Relations {
	if r == nil {
		return Relations{}
	}
	return r
}

// notCovered words a binding refusal for the query and source it is about.
func notCovered(name string, src *store.ConnectorSource, err error) error {
	var nc *NotCoveredError
	if errors.As(err, &nc) {
		if len(nc.Outside) > 0 {
			return refuse(name, "query %s reads %s, which none of your grants on source %s covers; your scope: %s", name, joinRels(nc.Outside), src.Name, nc.Scope.Words())
		}
		return refuse(name, "query %s names %s, which your grants on source %s admit only through a view; read it through the view", name, joinRels(nc.Through), src.Name)
	}
	return refuse(name, "query %s: %v", name, err)
}

// unchanged fills pl from what the drop recorded for a query it already has an approval for, which
// is not planned again (section 8.3); the catalog comes from the runtime's cache.
func (c *Checker) unchanged(ctx context.Context, dropID string, src *store.ConnectorSource, hash string, pl *planned) (bool, error) {
	if dropID == "" {
		return false, nil
	}
	if _, err := c.Store.Connectors().GetApproval(ctx, dropID, src.ID, hash); errors.Is(err, store.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	cols, rels, named, err := c.Store.Connectors().PlannedQuery(ctx, dropID, src.ID, hash)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pl.cols = cols
	if err := json.Unmarshal(rels, &pl.rels); err != nil {
		return false, err
	}
	if err := json.Unmarshal(named, &pl.named); err != nil {
		return false, err
	}
	if len(pl.rels) == 0 {
		// Recorded before relations were: plan it again.
		return false, nil
	}
	if pl.cat, err = c.Runtime.Catalog(ctx, src); err != nil {
		return false, refuse("", "source %s did not list its tables: %s", src.Name, sourceMsg(err))
	}
	return true, nil
}

// plan is section 8.3 steps 3 and 4: the database plans the query, the plan's relations must be
// outside its driver's denied relations, and the result is described. Whether the deployer's grants
// cover it is Bind's, after.
func (c *Checker) plan(ctx context.Context, name string, src *store.ConnectorSource, d Driver, p Prepared, text string) (planned, error) {
	if UnicodeEscaped(text) {
		return planned{}, refuse(name, "query %s spells a name with Unicode escapes (U&\"...\"), which dropshelf does not accept; write the name plainly", name)
	}
	var out planned
	var refusal error
	err := c.Runtime.With(ctx, src, func(s Source) error {
		rels, err := s.Check(ctx, p)
		var denied *DeniedFunctionError
		switch {
		case errors.As(err, &denied):
			refusal = refuse(name, "query %s calls %s, which reads data outside what dropshelf can check and is not allowed", name, denied.Name)
			return nil
		case errors.Is(err, ErrNotReadOnly):
			refusal = refuse(name, "query %s is not read-only: only a single SELECT (or WITH ... SELECT) is accepted", name)
			return nil
		case err != nil:
			refusal = refuse(name, "query %s was refused by source %s: %s", name, src.Name, sourceMsg(err))
			return nil
		}
		if denied := DeniedRelations(rels, d.DeniedRelations()); len(denied) > 0 {
			refusal = refuse(name, "query %s reads %s, which no query may read", name, joinRels(denied))
			return nil
		}
		cat, err := s.Catalog(ctx)
		if err != nil {
			refusal = refuse(name, "query %s could not be checked: source %s did not list its tables: %s", name, src.Name, sourceMsg(err))
			return nil
		}
		cols, err := s.Describe(ctx, p)
		if err != nil {
			refusal = refuse(name, "query %s was refused by source %s: %s", name, src.Name, sourceMsg(err))
			return nil
		}
		out = planned{rels: rels, named: NamedRelations(text, cat), cat: cat}
		out.cols, err = json.Marshal(cols)
		return err
	})
	if err != nil {
		return planned{}, refuse(name, "query %s could not be checked: source %s did not answer: %s", name, src.Name, sourceMsg(err))
	}
	return out, refusal
}

func sourceMsg(err error) string {
	var se *SourceError
	if errors.As(err, &se) {
		return se.Msg
	}
	return err.Error()
}

func joinRels(rels Relations) string {
	names := make([]string, len(rels))
	for i, r := range rels {
		names[i] = r.String()
	}
	return strings.Join(names, ", ")
}

// Record stores a version's queries and gives each (drop, source, hash) an approval it does not
// have yet: approved unless the policy of a grant it runs under holds it, pending then, with that
// policy's OnHold run for it (grants addendum 10). It runs inside the deploy's transaction; by is the
// deployer.
func (c *Checker) Record(ctx context.Context, tx store.Store, dropID, deployID, by string, qs []CheckedQuery, now time.Time) ([]QueryState, error) {
	if len(qs) == 0 {
		return nil, nil
	}
	// The grants a query was bound under must be the grants now: one changed while this deploy ran
	// would leave a binding no re-check saw (grants addendum 5).
	checked := map[string]bool{}
	for _, q := range qs {
		if checked[q.Source.ID] {
			continue
		}
		checked[q.Source.ID] = true
		v, err := tx.Connectors().GrantsVersion(ctx, q.Source.ID)
		if err != nil {
			return nil, err
		}
		if v != q.Source.GrantsVersion {
			return nil, refuse(q.Query.Name, "source %s's grants changed while this deploy ran; deploy again", q.Source.Name)
		}
	}
	rows := make([]store.DropQuery, len(qs))
	for i, q := range qs {
		rows[i] = q.Query
		rows[i].DeployID = deployID
	}
	if err := tx.Connectors().PutDeployQueries(ctx, deployID, rows); err != nil {
		return nil, err
	}
	states := make([]QueryState, 0, len(qs))
	for _, q := range qs {
		k, err := KindOf(q.Source)
		if err != nil {
			return nil, err
		}
		state := store.QueryApproved
		if k.Holds(q.Query, q.Source) {
			state = store.QueryPending
		}
		a := &store.QueryApproval{DropID: dropID, SourceID: q.Source.ID, SQLHash: q.Query.SQLHash, State: state, DecidedAt: now, FirstName: q.Query.Name}
		created, err := tx.Connectors().EnsureApproval(ctx, a)
		if err != nil {
			return nil, err
		}
		// An unchanged query is bound again by this deploy: one that waited, now under grants whose
		// policies do not hold, is approved. An approval stands under a grant that holds: the drop
		// already serves this SQL on this data (Revision 2 review, ruling).
		if !created && a.State == store.QueryPending && state == store.QueryApproved {
			next := &store.QueryApproval{DropID: dropID, SourceID: q.Source.ID, SQLHash: q.Query.SQLHash, State: store.QueryApproved, DecidedAt: now}
			wrote, err := tx.Connectors().SetApprovalIf(ctx, next, store.QueryPending)
			if err != nil {
				return nil, err
			}
			if wrote {
				a.State = store.QueryApproved
			}
		}
		states = append(states, QueryState{Name: q.Query.Name, Source: q.Source.Name, State: a.State, BoundTo: nonNilRefs(q.Query.BoundTo)})
		if !created || a.State != store.QueryPending {
			continue
		}
		h := Held{DropID: dropID, DeployerID: by, Source: *q.Source, Query: q.Query, Now: now}
		if err := onHold(ctx, tx, h, q.Query.BoundTo, q.Source.Grants); err != nil {
			return nil, err
		}
	}
	return states, nil
}

// Carry gives deployID the queries rows of the version it is built on, as they are, and answers
// each one's approval in this drop. Nothing is checked: a version whose queries file is unchanged
// keeps the grants and the member it was deployed under (design 2026-11-11 section 6.4). It runs
// inside the deploy's transaction.
func (c *Checker) Carry(ctx context.Context, tx store.Store, dropID, deployID string, rows []store.DropQuery, now time.Time) ([]QueryState, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	next := make([]store.DropQuery, len(rows))
	for i, q := range rows {
		next[i] = q
		next[i].DeployID = deployID
	}
	if err := tx.Connectors().PutDeployQueries(ctx, deployID, next); err != nil {
		return nil, err
	}
	names := map[string]string{}
	states := make([]QueryState, 0, len(next))
	for _, q := range next {
		name, ok := names[q.SourceID]
		if !ok {
			src, err := tx.Connectors().GetSource(ctx, q.SourceID)
			if err != nil {
				return nil, err
			}
			name, names[q.SourceID] = src.Name, src.Name
		}
		// An approval is the drop's and outlives versions; one that is gone is asked for again,
		// pending, the conservative state, rather than leaving a query no admin can decide.
		a := &store.QueryApproval{DropID: dropID, SourceID: q.SourceID, SQLHash: q.SQLHash, State: store.QueryPending, DecidedAt: now, FirstName: q.Name}
		if _, err := tx.Connectors().EnsureApproval(ctx, a); err != nil {
			return nil, err
		}
		state := a.State
		states = append(states, QueryState{Name: q.Name, Source: name, State: state, BoundTo: nonNilRefs(q.BoundTo)})
	}
	return states, nil
}

// PublishAllowed refuses publishing a version to a drop everyone may see while a query of it runs
// under a grant for restricted and private drops only (grants addendum 10): the rule a deploy and a
// visibility change already keep.
func (c *Checker) PublishAllowed(ctx context.Context, drop *store.Drop, deployID string) error {
	if drop.Visibility != store.VisibilityPublic {
		return nil
	}
	qs, err := c.Store.Connectors().DeployQueries(ctx, deployID)
	if err != nil {
		return err
	}
	sources := map[string]*store.ConnectorSource{}
	seen := map[string]bool{}
	var names []string
	for _, q := range qs {
		src, ok := sources[q.SourceID]
		if !ok {
			if src, err = c.Store.Connectors().GetSource(ctx, q.SourceID); err != nil {
				return err
			}
			sources[q.SourceID] = src
		}
		k, err := KindOf(src)
		if err != nil {
			return err
		}
		if k.RestrictedOnly(q, src) && !seen[src.Name] {
			seen[src.Name] = true
			names = append(names, src.Name)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return refuse("", "this version reads source %s under a grant for restricted or private drops only; restrict the drop first", strings.Join(names, ", "))
	}
	return nil
}

// CheckAdHoc checks one statement for run_query (design section 14.3): every placeholder is a
// string parameter, viewer parameters aside, and the checks are a deploy's (denied functions, the
// plan's relations against w's scope, the view rule). The caller has made sure w may use src.
func (c *Checker) CheckAdHoc(ctx context.Context, src *store.ConnectorSource, w Who, sql string) (store.DropQuery, error) {
	d, ok := LookupDriver(src.Driver)
	if !ok {
		return store.DropQuery{}, refuse("", "source %s uses driver %s, which this server does not have", src.Name, src.Driver)
	}
	var params []Param
	seen := map[string]bool{}
	for _, n := range scanSQL(sql).names {
		if !isViewerParam(n) && !seen[n] {
			seen[n] = true
			params = append(params, Param{Name: n, Type: ParamString})
		}
	}
	def := QueryDef{Name: "run_query", SQL: sql, Params: params}
	prepared, _, err := Prepare(def, d.Bind(), d.DeniedFunctions())
	if err == nil {
		err = viewerParamsServed(def.Name, prepared)
	}
	if err != nil {
		return store.DropQuery{}, refuse("", "%v", err)
	}
	q := store.DropQuery{Name: def.Name, SourceID: src.ID, SQL: sql, SQLHash: Hash(src.ID, prepared), ViewerParams: prepared.ViewerParams}
	if q.Params, err = json.Marshal(nonNil(prepared.Params)); err != nil {
		return store.DropQuery{}, err
	}
	pl, err := c.plan(ctx, def.Name, src, d, prepared, sql)
	if err != nil {
		return store.DropQuery{}, err
	}
	scope, _ := ScopeFor(w, src.Grants)
	if outside, through := AdmitFor(scope, pl.cat).Allowed(pl.rels, pl.named); len(outside) > 0 || len(through) > 0 {
		err := notCovered(def.Name, src, &NotCoveredError{Outside: outside, Through: through, Scope: scope})
		return store.DropQuery{}, &CheckError{Msg: strings.Replace(err.Error(), "query run_query ", "the query ", 1)}
	}
	q.Columns = pl.cols
	return q, nil
}

func nonNilRefs(r []store.GrantRef) []store.GrantRef {
	if r == nil {
		return []store.GrantRef{}
	}
	return r
}
