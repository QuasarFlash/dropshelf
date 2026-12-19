package dockind

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/docfilter"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Options is what the kind runs with.
type Options struct {
	// Docs is where the documents are read.
	Docs store.DocRepo
	// Users gives the members a document's createdBy and updatedBy name. Nil answers no name.
	Users Users
}

// Users reads members by id. An id with no row is left out.
type Users interface {
	GetMany(ctx context.Context, ids []string) (map[string]*store.User, error)
}

// Ready reports whether this server can read documents now. The built-in source's row outlives a
// server whose document database was switched off, so the row alone does not say.
func Ready() bool {
	o := options.Load()
	return o != nil && o.Docs != nil
}

var options atomic.Pointer[Options]

// Setup gives the kind its store. A run before it, or on a server without the document database,
// is an error.
func Setup(o Options) { options.Store(&o) }

func init() { connector.RegisterKind(kind{}) }

// kind is the kind of the built-in source: a query names a collection of its own drop, and reads
// chosen fields of its documents or counts and sums them.
type kind struct{}

func (kind) Name() string { return Kind }

func (kind) Owns(driver string) bool { return driver == Kind }

// ValidateSource refuses every source: the one of this kind is made by the instance.
func (kind) ValidateSource(string, json.RawMessage, json.RawMessage) error {
	return errors.New("the documents source is built in and cannot be added or changed")
}

func (kind) ValidateSecret(string, []byte) error { return nil }

func (kind) SecretRequired() bool { return false }

func (kind) ValidateDef(def connector.QueryDef) error {
	switch {
	case def.Docs == nil:
		return fmt.Errorf("query %s uses source %s, which reads the drop's own documents; give it a collection in place of a source", def.Name, def.Source)
	case def.As != "":
		return fmt.Errorf("query %s has as, which is for a statement; a collection is read as the drop", def.Name)
	}
	return nil
}

func refuse(query, format string, args ...any) error {
	return &connector.CheckError{Query: query, Msg: fmt.Sprintf(format, args...)}
}

// Check writes the query's row. It does not look at the collection: one nobody has written to yet
// is fine, and answers nothing until someone does.
func (kind) Check(_ context.Context, _ *connector.Checker, in connector.CheckInput) (store.DropQuery, error) {
	def, src := in.Def, in.Source
	var none store.DropQuery
	if !Ready() {
		return none, refuse(def.Name, "query %s reads collection %s of this drop's documents, and this server reads none: its document database is off (platform.db.enabled)", def.Name, def.Docs.Collection)
	}
	types := map[string]connector.ParamType{}
	for _, p := range def.Params {
		types[p.Name] = p.Type
	}
	for _, c := range def.Docs.Where {
		if p, ok := c.Param(); ok {
			// The value comes with the ask. What no value of the parameter's type could meet is
			// known now: an order on a field that takes none, a number where text is kept.
			if _, err := docfilter.Cond(c.Field, c.Op, sample(types[p], c.Field)); err != nil {
				return none, refuse(def.Name, "query %s: where %v, whatever {{%s}} is given: it is declared %s", def.Name, err, p, types[p])
			}
			continue
		}
		if _, err := docfilter.Cond(c.Field, c.Op, json.RawMessage(c.Value)); err != nil {
			return none, refuse(def.Name, "query %s: where %v", def.Name, err)
		}
	}
	docs, err := json.Marshal(def.Docs)
	if err != nil {
		return none, err
	}
	q := store.DropQuery{Name: def.Name, SourceID: src.ID, Docs: docs, SQLHash: Hash(src.ID, docs, def.Params), ViewerParams: []string{}}
	params := def.Params
	if params == nil {
		params = []connector.Param{}
	}
	if q.Params, err = json.Marshal(params); err != nil {
		return none, err
	}
	if q.Columns, err = json.Marshal(Columns(*def.Docs)); err != nil {
		return none, err
	}
	return q, nil
}

// Hash is a collection query's identity: its source, what it reads and its declared parameters.
// Its listing is no part of it.
func Hash(sourceID string, docs json.RawMessage, params []connector.Param) string {
	sorted := append([]connector.Param(nil), params...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	ps, _ := json.Marshal(sorted)
	h := sha256.New()
	for _, part := range [][]byte{[]byte(Kind), []byte(sourceID), docs, ps} {
		h.Write([]byte(strconv.Itoa(len(part)) + ":"))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Columns are an answer's columns: the chosen fields in order, or the group, the count and each
// aggregate. A field's value is whatever JSON the document holds, so its column is json until an
// answer shows what it holds; when a document was created or changed is always a time.
func Columns(def connector.DocsDef) []connector.Column {
	cols := []connector.Column{}
	if !def.Count && len(def.Aggs) == 0 {
		for _, f := range def.Fields {
			t := connector.TypeJSON
			if f == "createdAt" || f == "updatedAt" {
				t = connector.TypeTimestamp
			}
			cols = append(cols, connector.Column{Name: f, Type: t})
		}
		return cols
	}
	if def.GroupBy != "" {
		cols = append(cols, connector.Column{Name: def.GroupBy, Type: connector.TypeJSON})
	}
	if def.Count {
		cols = append(cols, connector.Column{Name: connector.CountColumn, Type: connector.TypeInt})
	}
	for _, a := range def.Aggs {
		t := connector.TypeNumber
		if a.Fn == connector.DistinctFn {
			t = connector.TypeInt
		}
		cols = append(cols, connector.Column{Name: a.Column(), Type: t})
	}
	return cols
}

// Holds is false: nobody approves a read of the drop's own documents.
func (kind) Holds(store.DropQuery, *store.ConnectorSource) bool { return false }

// RestrictedOnly is false: who may read the documents is who may open the drop.
func (kind) RestrictedOnly(store.DropQuery, *store.ConnectorSource) bool { return false }

// Args turns the request's values into the conditions of the read: each written value as it was
// written, each parameter's as its declared type says. The one argument is those conditions.
func (kind) Args(q *store.DropQuery, _ *store.ConnectorSource, values url.Values, _ connector.Viewer, now time.Time) ([]any, error) {
	var params []connector.Param
	if len(q.Params) > 0 {
		if err := json.Unmarshal(q.Params, &params); err != nil {
			return nil, err
		}
	}
	vals, err := connector.ParseValues(params, values, now)
	if err != nil {
		return nil, err
	}
	var def connector.DocsDef
	if err := json.Unmarshal(q.Docs, &def); err != nil {
		return nil, fmt.Errorf("documents: query %s has no collection read: %w", q.Name, err)
	}
	conds := make([]store.DocCond, 0, len(def.Where))
	for _, c := range def.Where {
		value, name := json.RawMessage(c.Value), ""
		if p, ok := c.Param(); ok {
			name = p
			if value, err = valueJSON(vals[p]); err != nil {
				return nil, err
			}
		}
		cond, err := docfilter.Cond(c.Field, c.Op, value)
		if err != nil {
			if name != "" {
				return nil, &connector.ParamError{Name: name, Msg: "cannot be compared with " + c.Field + ": " + err.Error()}
			}
			return nil, err
		}
		conds = append(conds, cond)
	}
	b, err := json.Marshal(conds)
	if err != nil {
		return nil, err
	}
	return []any{json.RawMessage(b)}, nil
}

// sample is a value a parameter of this type can have, as Args would write it for field: the most
// agreeable one, so a publish refuses only what every value would be refused for.
func sample(typ connector.ParamType, field string) json.RawMessage {
	switch typ {
	case connector.ParamInt, connector.ParamNumber:
		return json.RawMessage("1")
	case connector.ParamBool:
		return json.RawMessage("true")
	case connector.ParamDate:
		return json.RawMessage(`"2026-01-01"`)
	case connector.ParamString:
		if field != "createdAt" && field != "updatedAt" {
			return json.RawMessage(`"x"`)
		}
	}
	return json.RawMessage(`"2026-01-01T00:00:00Z"`)
}

// valueJSON is a parameter's parsed value as the JSON a document would hold: a number for an int or
// a number, true or false for a bool, text for the rest. A time is written as RFC 3339 in UTC.
func valueJSON(v any) (json.RawMessage, error) {
	if t, ok := v.(time.Time); ok {
		v = t.UTC().Format(time.RFC3339Nano)
	}
	return json.Marshal(v)
}
