package dockind

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/docfilter"
	"github.com/dropshelf/dropshelf/internal/store"
)

// pageRows is how many documents one read of the store returns.
const pageRows = 200

// Run reads the collection once, in the request's drop, within the source's concurrency, timeout
// and size limits. The answer is never kept.
func (kind) Run(ctx context.Context, rt *connector.Runtime, req connector.RunRequest) ([]byte, error) {
	start := rt.Clock()
	fail := func(err error) ([]byte, error) {
		rt.Observe(req, start, err)
		return nil, err
	}
	o := options.Load()
	if o == nil || o.Docs == nil {
		return fail(errors.New("documents: this server has no document database to read"))
	}
	var def connector.DocsDef
	if err := json.Unmarshal(req.Query.Docs, &def); err != nil {
		return fail(errors.New("documents: the query has no collection read"))
	}
	var conds []store.DocCond
	raw, ok := json.RawMessage(nil), len(req.Args) == 1
	if ok {
		raw, ok = req.Args[0].(json.RawMessage)
	}
	if !ok || json.Unmarshal(raw, &conds) != nil {
		return fail(errors.New("documents: a read runs with its conditions"))
	}
	release, err := rt.Slot(ctx, req.Source)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = connector.ErrTimeout
		}
		if errors.Is(err, connector.ErrBusy) || errors.Is(err, connector.ErrTimeout) {
			rt.Observe(req, start, err)
		}
		return nil, err
	}
	defer release()
	cctx, cancel := context.WithTimeout(ctx, req.Source.Timeout)
	defer cancel()
	body, err := read(cctx, o, req, def, conds)
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		// The statement was stopped by the source's timeout, or by the request's own deadline.
		err = connector.ErrTimeout
	}
	if errors.Is(err, store.ErrAggregateTooLarge) || (err == nil && req.Source.MaxBytes > 0 && int64(len(body)) > req.Source.MaxBytes) {
		// A grouped read stops in the store once its groups are over the size. What it returned
		// is measured again with its columns.
		err = connector.ErrTooLarge
	}
	rt.Observe(req, start, err)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// read is the answer: the columns, the rows, and how many documents an aggregate skipped when it
// skipped any.
func read(ctx context.Context, o *Options, req connector.RunRequest, def connector.DocsDef, conds []store.DocCond) ([]byte, error) {
	docs := o.Docs
	cols := Columns(def)
	seen := make(kinds, len(cols))
	var b bytes.Buffer
	skipped := int64(0)
	maxRows := max(req.Source.MaxRows, 1)
	if !def.Count && len(def.Aggs) == 0 {
		if err := readFields(ctx, o, req.DropID, def, conds, maxRows, req.Source.MaxBytes, &b, seen); err != nil {
			return nil, err
		}
	} else {
		// One group more than the source allows, to tell an answer that fits from one that does not.
		q := store.DocAggregate{Where: conds, GroupBy: def.GroupBy, Count: def.Count, OrderBy: aggOrder(def), Desc: def.Desc, Limit: maxRows + 1,
			MaxBytes: req.Source.MaxBytes}
		for _, a := range def.Aggs {
			q.Aggs = append(q.Aggs, store.DocAgg{Fn: a.Fn, Field: a.Field})
		}
		groups, skip, err := docs.Aggregate(ctx, req.DropID, def.Collection, q)
		if err != nil {
			return nil, err
		}
		if len(groups) > maxRows {
			return nil, connector.ErrTooManyRows
		}
		skipped = skip
		for i, g := range groups {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteByte('[')
			n := 0
			cell := func(v []byte) {
				if n > 0 {
					b.WriteByte(',')
				}
				if len(v) == 0 {
					v = []byte("null")
				}
				b.Write(v)
				n++
			}
			if def.GroupBy != "" {
				seen.see(0, g.Group)
				cell(g.Group)
			}
			if def.Count {
				cell(strconv.AppendInt(nil, g.Count, 10))
			}
			for _, v := range g.Values {
				cell(v)
			}
			b.WriteByte(']')
		}
	}
	head, err := json.Marshal(seen.narrow(cols))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Grow(len(head) + b.Len() + 48)
	out.WriteString(`{"columns":`)
	out.Write(head)
	out.WriteString(`,"rows":[`)
	out.Write(b.Bytes())
	out.WriteByte(']')
	if skipped > 0 {
		out.WriteString(`,"skipped":`)
		out.WriteString(strconv.FormatInt(skipped, 10))
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// kinds is what each column of an answer held: nothing yet, one type throughout, or json once two
// values differ or one is a list or an object.
type kinds []connector.ColumnType

// see notes the value of column i in one row. A null says nothing about the column.
func (k kinds) see(i int, v []byte) {
	v = bytes.TrimLeft(v, " \t\r\n")
	if i >= len(k) || len(v) == 0 {
		return
	}
	var t connector.ColumnType
	switch c := v[0]; {
	case c == 'n':
		return
	case c == '"':
		t = connector.TypeString
	case c == 't' || c == 'f':
		t = connector.TypeBool
	case c == '-' || (c >= '0' && c <= '9'):
		t = connector.TypeNumber
	default:
		t = connector.TypeJSON
	}
	if k[i] != "" && k[i] != t {
		t = connector.TypeJSON
	}
	k[i] = t
}

// narrow types each column a document's field fills by what the answer holds in it, so text reads
// as text and not as any JSON. A column with no value in this answer stays json.
func (k kinds) narrow(cols []connector.Column) []connector.Column {
	for i := range cols {
		if cols[i].Type == connector.TypeJSON && k[i] != "" {
			cols[i].Type = k[i]
		}
	}
	return cols
}

// aggOrder is the order of a grouped read as the store names it: the group's value, the count, or
// one aggregate as fn:field.
func aggOrder(def connector.DocsDef) string {
	for _, a := range def.Aggs {
		if def.OrderBy == a.Column() {
			return a.Fn + ":" + a.Field
		}
	}
	return def.OrderBy
}

// readFields writes the chosen fields of the documents, page after page. A field a document does
// not have is null. More than maxRows documents is ErrTooManyRows, and it reads no further page
// once the answer is over maxBytes, when that is set.
func readFields(ctx context.Context, o *Options, dropID string, def connector.DocsDef, conds []store.DocCond, maxRows int, maxBytes int64, b *bytes.Buffer, seen kinds) error {
	named := false
	for _, f := range def.Fields {
		named = named || f == "createdBy" || f == "updatedBy"
	}
	rows, after := 0, ""
	for {
		// One document more than the source allows, to tell an answer that fits from one that does not.
		page, err := o.Docs.List(ctx, dropID, def.Collection, store.DocQuery{Where: conds, OrderBy: def.OrderBy, Desc: def.Desc,
			Limit: min(pageRows, maxRows+1-rows), After: after})
		if err != nil {
			return err
		}
		var names map[string]*store.User
		if named {
			if names, err = writers(ctx, o.Users, page.Items); err != nil {
				return err
			}
		}
		for i := range page.Items {
			if rows == maxRows {
				return connector.ErrTooManyRows
			}
			if rows > 0 {
				b.WriteByte(',')
			}
			if err := writeRow(b, &page.Items[i], def.Fields, names, seen); err != nil {
				return err
			}
			rows++
		}
		if maxBytes > 0 && int64(b.Len()) > maxBytes {
			return connector.ErrTooLarge
		}
		if page.Next == "" || len(page.Items) == 0 {
			return nil
		}
		after = page.Next
	}
}

// writers reads the members who created or last changed these documents.
func writers(ctx context.Context, users Users, docs []store.Doc) (map[string]*store.User, error) {
	if users == nil || len(docs) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var ids []string
	for i := range docs {
		for _, id := range []string{docs[i].CreatedBy, docs[i].UpdatedBy} {
			if id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return users.GetMany(ctx, ids)
}

// writeRow writes one document's chosen fields. Who created or changed it is the member's name,
// null for a member who is gone or has none: the id the store keeps is not for an answer.
func writeRow(b *bytes.Buffer, d *store.Doc, fields []string, names map[string]*store.User, seen kinds) error {
	data := map[string]json.RawMessage{}
	if len(d.Data) > 0 {
		if err := json.Unmarshal(d.Data, &data); err != nil {
			return err
		}
	}
	name := func(id string) any {
		if u := names[id]; u != nil && u.Name != "" {
			return u.Name
		}
		return nil
	}
	var repr map[string]any
	b.WriteByte('[')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		v := data[f]
		if docfilter.IsColumn(f) {
			if repr == nil {
				repr = d.Repr()
			}
			val := repr[f]
			switch f {
			case "createdBy":
				val = name(d.CreatedBy)
			case "updatedBy":
				val = name(d.UpdatedBy)
			}
			var err error
			if v, err = json.Marshal(val); err != nil {
				return err
			}
		}
		if len(v) == 0 {
			v = json.RawMessage("null")
		}
		seen.see(i, v)
		// As the page would write it: the store's own spacing is not the document's.
		if err := json.Compact(b, v); err != nil {
			return err
		}
	}
	b.WriteByte(']')
	return nil
}
