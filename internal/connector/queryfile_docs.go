package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/docfilter"
	"github.com/dropshelf/dropshelf/internal/store"
)

// DocsSource is the name of the built-in source a collection query runs on, and DocsKind its kind.
const (
	DocsSource = "documents"
	DocsKind   = "documents"
)

// BuiltIn reports whether src is the built-in source: the instance makes it, and nobody changes,
// tests or deletes it.
func BuiltIn(src *store.ConnectorSource) bool { return src != nil && src.Kind == DocsKind }

// The most a collection query may name.
const MaxDocsFields = 20

// DocsDef is a read of one collection of the query's own drop: documents with chosen fields, or a
// count and sums, in total or per value of one field.
type DocsDef struct {
	Collection string     `json:"collection"`
	Where      []DocsCond `json:"where,omitempty"`
	// OrderBy is a field or rev, createdAt or updatedAt for a read of documents. For a count or a
	// sum it is the group's field, count, or an aggregate's column such as sum_amount.
	OrderBy string   `json:"orderBy,omitempty"`
	Desc    bool     `json:"desc,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	GroupBy string   `json:"groupBy,omitempty"`
	Count   bool     `json:"count,omitempty"`
	// Aggs are in the order sum, min, max, avg, count_distinct, whatever order the file wrote them in.
	Aggs []DocsAgg `json:"aggs,omitempty"`
}

// DocsCond is one condition. Value is a JSON scalar, for in a JSON list of scalars, or {{name}}
// for a parameter's value.
type DocsCond struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// DocsAgg is one aggregate: Fn is sum, min, max or avg of a numeric field, or count_distinct, how
// many different values a field holds.
type DocsAgg struct {
	Fn    string `json:"fn"`
	Field string `json:"field"`
}

// Column is the name an aggregate has in an answer: sum_amount.
func (a DocsAgg) Column() string { return a.Fn + "_" + a.Field }

// DistinctFn is the aggregate that counts a field's different values.
const DistinctFn = "count_distinct"

// CountColumn is the name a count has in an answer.
const CountColumn = "count"

var (
	collectionName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	wholeParam     = regexp.MustCompile(`^\{\{([a-z_][a-z0-9_]{0,63})\}\}$`)
)

// DocsParam is the parameter a condition's value names, when it names one.
func (c DocsCond) Param() (string, bool) {
	m := wholeParam.FindStringSubmatch(c.Value)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// present reports whether the file wrote the key at all, even with nothing under it.
func present(n *yaml.Node) bool { return n.Kind != 0 }

// docsKeys are the keys only a collection query takes, as the file wrote them.
func (q queryYAML) docsKeys() []string {
	var keys []string
	add := func(on bool, name string) {
		if on {
			keys = append(keys, name)
		}
	}
	add(present(&q.Where), "where")
	add(q.OrderBy != nil, "order_by")
	add(q.Order != nil, "order")
	add(present(&q.Fields), "fields")
	add(q.GroupBy != nil, "group_by")
	add(q.Count != nil, "count")
	add(present(&q.Sum), "sum")
	add(present(&q.Min), "min")
	add(present(&q.Max), "max")
	add(present(&q.Avg), "avg")
	add(present(&q.CountDistinct), "count_distinct")
	return keys
}

// docs reads a collection query's own keys. params are the query's declared parameters.
func (q queryYAML) docs(params []Param) (*DocsDef, error) {
	d := &DocsDef{Collection: q.Collection}
	if !collectionName.MatchString(q.Collection) {
		return nil, fmt.Errorf("collection %q is not a collection's name: lower-case letters, digits, _ and -, at most 64 characters", q.Collection)
	}
	field := func(key, name string, column bool) error {
		switch {
		case !docfilter.IsField(name):
			return fmt.Errorf("%s %q is not a top-level field of a document: a letter or _ followed by letters, digits or _", key, name)
		case !column && docfilter.IsColumn(name):
			return fmt.Errorf("%s reads a field of the document, not %s, which dropshelf keeps", key, name)
		}
		return nil
	}
	// The aggregates, in one order whatever the file's.
	for _, a := range []struct {
		fn   string
		node *yaml.Node
	}{{"sum", &q.Sum}, {"min", &q.Min}, {"max", &q.Max}, {"avg", &q.Avg}} {
		if !present(a.node) {
			continue
		}
		if a.node.Kind != yaml.ScalarNode || nullNode(a.node) || strings.TrimSpace(a.node.Value) == "" {
			return nil, fmt.Errorf("%s names no field; write the one numeric field it reads, as in %s: amount", a.fn, a.fn)
		}
		if err := field(a.fn, a.node.Value, false); err != nil {
			return nil, err
		}
		d.Aggs = append(d.Aggs, DocsAgg{Fn: a.fn, Field: a.node.Value})
	}
	// A distinct count takes a value of any type, and who created or last changed a document. The
	// columns every document differs in, or that are times, it does not take.
	if n := &q.CountDistinct; present(n) {
		if n.Kind != yaml.ScalarNode || nullNode(n) || strings.TrimSpace(n.Value) == "" {
			return nil, errors.New("count_distinct names no field; write the one field whose different values it counts, as in count_distinct: customer")
		}
		switch name := n.Value; {
		case name == "id" || name == "rev":
			return nil, fmt.Errorf("count_distinct %s: every document has its own %s, so count answers the same", name, name)
		case name == "createdBy" || name == "updatedBy":
		case docfilter.IsColumn(name):
			return nil, fmt.Errorf("count_distinct reads a field of the document, createdBy or updatedBy, not %s", name)
		default:
			if err := field("count_distinct", name, false); err != nil {
				return nil, err
			}
		}
		d.Aggs = append(d.Aggs, DocsAgg{Fn: DistinctFn, Field: n.Value})
	}
	d.Count = q.Count != nil && *q.Count
	aggregate := d.Count || len(d.Aggs) > 0

	if present(&q.Fields) {
		var fields []string
		if q.Fields.Kind != yaml.SequenceNode || q.Fields.Decode(&fields) != nil {
			return nil, errors.New("fields is a list of field names")
		}
		if len(fields) > MaxDocsFields {
			return nil, fmt.Errorf("names %d fields; a query answers at most %d fields", len(fields), MaxDocsFields)
		}
		seen := map[string]bool{}
		for _, f := range fields {
			if err := field("fields:", f, true); err != nil {
				return nil, err
			}
			if seen[f] {
				return nil, fmt.Errorf("field %s is given twice", f)
			}
			seen[f] = true
		}
		d.Fields = fields
	}
	if q.GroupBy != nil {
		if err := field("group_by", *q.GroupBy, false); err != nil {
			return nil, err
		}
		d.GroupBy = *q.GroupBy
	}
	switch {
	case aggregate && len(d.Fields) > 0:
		return nil, errors.New("has fields beside a count or a sum; a query answers documents with fields, or counts and sums, not both")
	case d.GroupBy != "" && !aggregate:
		return nil, errors.New("group_by needs count, sum, min, max, avg or count_distinct: something to answer for each group")
	case !aggregate && len(d.Fields) == 0:
		return nil, errors.New("needs fields, or count, sum, min, max, avg or count_distinct: name the fields an answer carries, or what to count")
	}
	// An answer's columns have one name each.
	if d.GroupBy != "" {
		taken := map[string]bool{}
		if d.Count {
			taken[CountColumn] = true
		}
		for _, a := range d.Aggs {
			taken[a.Column()] = true
		}
		if taken[d.GroupBy] {
			return nil, fmt.Errorf("group_by %s has the name of another column of the answer", d.GroupBy)
		}
	}

	conds, err := q.docsWhere(params)
	if err != nil {
		return nil, err
	}
	d.Where = conds

	order := ""
	if q.Order != nil {
		order = *q.Order
	}
	if order != "" && order != "asc" && order != "desc" {
		return nil, errors.New("order must be asc or desc")
	}
	d.Desc = order == "desc"
	if q.OrderBy != nil && *q.OrderBy != "" {
		by := *q.OrderBy
		if aggregate {
			ok := (d.GroupBy != "" && by == d.GroupBy) || (d.Count && by == CountColumn)
			for _, a := range d.Aggs {
				ok = ok || by == a.Column()
			}
			if !ok {
				return nil, fmt.Errorf("order_by %s is not the group, count or one of the query's sums, such as sum_amount", by)
			}
		} else if _, _, err := docfilter.ParseOrder(by, order); err != nil {
			return nil, docsErr(err)
		}
		d.OrderBy = by
	}
	return d, nil
}

// docsErr is a filter's refusal in the file's words.
func docsErr(err error) error {
	var fe *docfilter.Error
	if errors.As(err, &fe) {
		return errors.New(fe.Msg)
	}
	return err
}

// docsWhere reads where: a list of [field, op, value]. A value is written as itself, so 2026 is a
// number and "2026" is text, or is {{name}}, a parameter's value.
func (q queryYAML) docsWhere(params []Param) ([]DocsCond, error) {
	if !present(&q.Where) || nullNode(&q.Where) {
		return nil, nil
	}
	if q.Where.Kind != yaml.SequenceNode {
		return nil, errors.New("where is a list of [field, op, value]")
	}
	if len(q.Where.Content) > docfilter.MaxConds {
		return nil, fmt.Errorf("at most %d where conditions", docfilter.MaxConds)
	}
	declared := map[string]bool{}
	for _, p := range params {
		declared[p.Name] = true
	}
	out := make([]DocsCond, 0, len(q.Where.Content))
	for i, n := range q.Where.Content {
		if n.Kind != yaml.SequenceNode || len(n.Content) != 3 || n.Content[0].Kind != yaml.ScalarNode || n.Content[1].Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("where entry %d is [field, op, value], as in [status, eq, open]", i+1)
		}
		name, op, val := n.Content[0].Value, n.Content[1].Value, n.Content[2]
		if !docfilter.IsOp(op) {
			return nil, fmt.Errorf("where %s: op must be one of eq, ne, gt, gte, lt, lte, in", name)
		}
		if !docfilter.IsField(name) {
			return nil, fmt.Errorf("where %q is not a top-level field of a document: a letter or _ followed by letters, digits or _", name)
		}
		if val.Kind == yaml.ScalarNode && strings.Contains(val.Value, "{{") {
			m := wholeParam.FindStringSubmatch(val.Value)
			switch {
			case m == nil:
				return nil, fmt.Errorf("where %s: a {{parameter}} is the whole value, with nothing before or after it", name)
			case !declared[m[1]]:
				return nil, fmt.Errorf("where %s: {{%s}} is not a declared parameter", name, m[1])
			case op == "in":
				return nil, fmt.Errorf("where %s: in takes a list written in the file; a parameter is one value", name)
			}
			out = append(out, DocsCond{Field: name, Op: op, Value: val.Value})
			continue
		}
		v, err := yamlValue(val, 0)
		if err != nil {
			return nil, fmt.Errorf("where %s: %v", name, err)
		}
		switch list := v.(type) {
		case []any:
			if op != "in" {
				return nil, fmt.Errorf("where %s: %s takes one value, not a list; a list is for in", name, op)
			}
			for _, item := range list {
				if s, isText := item.(string); isText && strings.Contains(s, "{{") {
					return nil, fmt.Errorf("where %s: a {{parameter}} cannot be an item of a list; a list is written out in the file", name)
				}
			}
		case map[string]any:
			return nil, fmt.Errorf("where %s: %s takes one value, not a mapping", name, op)
		default:
			if op == "in" {
				return nil, fmt.Errorf("where %s: in takes a list, as in [status, in, [open, closed]]", name)
			}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("where %s: %v", name, err)
		}
		c, err := docfilter.Cond(name, op, b)
		if err != nil {
			return nil, fmt.Errorf("where %v", docsErr(err))
		}
		out = append(out, DocsCond{Field: name, Op: op, Value: string(c.Value)})
	}
	return out, nil
}
