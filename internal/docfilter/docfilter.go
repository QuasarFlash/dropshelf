// Package docfilter is the site database's filter language (site database design, section 5.4): the
// parser for ?where=, and the one total order over JSON values that the SQL side in
// internal/store/postgres implements as well. The two are held equal by a test in that package.
package docfilter

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/store"
)

// MaxConds bounds one query's conditions.
const MaxConds = 8

// MaxInItems bounds an in list. The SQL side compares every row of the collection against every item
// and a stream compares every change, so an unbounded list is one request that stalls a replica.
const MaxInItems = 100

// Error is a caller's mistake in a filter, worth a 400 with Msg as its detail.
type Error struct{ Msg string }

func (e *Error) Error() string { return "docfilter: " + e.Msg }

func bad(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

var (
	fieldPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	orderOps     = map[string]bool{"gt": true, "gte": true, "lt": true, "lte": true}
	allOps       = map[string]bool{"eq": true, "ne": true, "gt": true, "gte": true, "lt": true, "lte": true, "in": true}
)

// columns are the reserved names, with whether they take an order and how their values are typed.
var columns = map[string]struct {
	ordered bool
	kind    string // "text", "int", "time"
}{
	"id": {false, "text"}, "createdBy": {false, "text"}, "updatedBy": {false, "text"},
	"rev": {true, "int"}, "createdAt": {true, "time"}, "updatedAt": {true, "time"},
}

// IsColumn reports whether field is one of the six reserved names, which are columns rather than
// keys of data.
func IsColumn(field string) bool { _, ok := columns[field]; return ok }

// literal parses a where value: a JSON scalar when it is one, else the text as a string. Objects
// and arrays are refused outside "in", whose array must hold scalars.
func literal(field, op, text string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(text)
	if op == "in" {
		var items []json.RawMessage
		// null unmarshals into a nil slice without an error, so the bracket is checked first.
		if !strings.HasPrefix(trimmed, "[") || json.Unmarshal([]byte(trimmed), &items) != nil {
			return nil, bad("%s: in takes a JSON array, got %q", field, text)
		}
		if len(items) > MaxInItems {
			return nil, bad("%s: in takes at most %d values, got %d", field, MaxInItems, len(items))
		}
		for _, it := range items {
			if r := Rank(it); r >= 4 {
				return nil, bad("%s: in takes scalars, got %s", field, string(it))
			}
			if err := bounded(field, it); err != nil {
				return nil, err
			}
		}
		return json.RawMessage(trimmed), nil
	}
	if json.Valid([]byte(trimmed)) {
		v := json.RawMessage(trimmed)
		if Rank(v) >= 4 {
			return nil, bad("%s: a filter value must be a scalar, got %s", field, trimmed)
		}
		if err := bounded(field, v); err != nil {
			return nil, err
		}
		if Rank(v) == 3 {
			// A quoted string is taken as its text, once: "x" and x are the same filter.
			return v, nil
		}
		return v, nil
	}
	b, err := json.Marshal(text)
	if err != nil {
		return nil, bad("%s: %v", field, err)
	}
	return b, nil
}

// maxExponent bounds a filter number's exponent. Compare turns a number into an exact rational, whose
// cost grows with the exponent, and Match runs per change, per subscriber, per condition; 400 is past
// float64's range either way and far inside what Postgres numeric holds.
const maxExponent = 400

// bounded refuses a filter number whose exponent is outside maxExponent.
func bounded(field string, v json.RawMessage) error {
	if Rank(v) != 2 {
		return nil
	}
	s := string(bytes.TrimSpace(v))
	i := strings.IndexAny(s, "eE")
	if i < 0 {
		return nil
	}
	e, err := strconv.Atoi(s[i+1:])
	if err != nil || e > maxExponent || e < -maxExponent {
		return bad("%s: a number's exponent must be between -%d and %d, got %s", field, maxExponent, maxExponent, s)
	}
	return nil
}

// typed checks a column's value against its type and normalises it: a time to RFC 3339 UTC in
// milliseconds, an integer as itself, text as a JSON string.
func typed(field, op string, v json.RawMessage) (json.RawMessage, error) {
	col := columns[field]
	if !col.ordered && orderOps[op] {
		return nil, bad("%s takes eq, ne or in only", field)
	}
	check := func(one json.RawMessage) (json.RawMessage, error) {
		switch col.kind {
		case "text":
			if Rank(one) != 3 {
				return nil, bad("%s takes a string", field)
			}
			return one, nil
		case "int":
			if Rank(one) != 2 {
				return nil, bad("%s takes an integer", field)
			}
			var n int64
			if err := json.Unmarshal(one, &n); err != nil {
				return nil, bad("%s takes an integer", field)
			}
			return one, nil
		default:
			var s string
			if err := json.Unmarshal(one, &s); err != nil {
				return nil, bad("%s takes an RFC 3339 time", field)
			}
			ts, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				return nil, bad("%s takes an RFC 3339 time, got %q", field, s)
			}
			b, _ := json.Marshal(ts.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"))
			return b, nil
		}
	}
	if op != "in" {
		return check(v)
	}
	var items []json.RawMessage
	_ = json.Unmarshal(v, &items)
	out := make([]json.RawMessage, 0, len(items))
	for _, it := range items {
		c, err := check(it)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	b, _ := json.Marshal(out)
	return b, nil
}

// Parse reads ?where= values of the form field:op:value.
func Parse(where []string) ([]store.DocCond, error) {
	if len(where) > MaxConds {
		return nil, bad("at most %d where conditions", MaxConds)
	}
	out := make([]store.DocCond, 0, len(where))
	for _, w := range where {
		field, rest, ok := strings.Cut(w, ":")
		if !ok {
			return nil, bad("where %q: expected field:op:value", w)
		}
		op, text, ok := strings.Cut(rest, ":")
		if !ok || !allOps[op] {
			return nil, bad("where %q: op must be one of eq, ne, gt, gte, lt, lte, in", w)
		}
		if !fieldPattern.MatchString(field) {
			return nil, bad("where %q: a field is a letter or underscore followed by up to 63 letters, digits or underscores", w)
		}
		v, err := literal(field, op, text)
		if err != nil {
			return nil, err
		}
		if IsColumn(field) {
			// A column value arrives as a string the way every value does; a time written without
			// quotes is the common case and a quoted one is refused, so the two spellings cannot mean
			// different things.
			if columns[field].kind == "time" && strings.HasPrefix(strings.TrimSpace(text), `"`) {
				return nil, bad("%s takes an RFC 3339 time without quotes", field)
			}
			if v, err = typed(field, op, v); err != nil {
				return nil, err
			}
		}
		out = append(out, store.DocCond{Field: field, Op: op, Value: v})
	}
	return out, nil
}

// ParseOrder reads ?orderBy= and ?order=. The default order is createdAt ascending.
func ParseOrder(orderBy, order string) (string, bool, error) {
	if orderBy == "" {
		orderBy = "createdAt"
	}
	if !fieldPattern.MatchString(orderBy) {
		return "", false, bad("orderBy %q is not a field", orderBy)
	}
	if col, ok := columns[orderBy]; ok && !col.ordered {
		return "", false, bad("orderBy %s is not an order; use rev, createdAt, updatedAt or a field of the document", orderBy)
	}
	switch order {
	case "", "asc":
		return orderBy, false, nil
	case "desc":
		return orderBy, true, nil
	}
	return "", false, bad("order must be asc or desc")
}

// Rank is the type rank of section 5.4.
func Rank(v json.RawMessage) int {
	t := bytes.TrimSpace(v)
	if len(t) == 0 {
		return 0
	}
	switch t[0] {
	case 'n':
		return 0
	case 't', 'f':
		return 1
	case '"':
		return 3
	case '[':
		return 4
	case '{':
		return 5
	default:
		return 2
	}
}

// Compare is the total order: by rank, then numbers numerically, strings by code point, booleans
// as false < true, and arrays and objects by canonical text. It is the Go half of the comparator;
// the SQL half is fieldKey in internal/store/postgres/docs_list.go.
func Compare(a, b json.RawMessage) int {
	ra, rb := Rank(a), Rank(b)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch ra {
	case 0:
		return 0
	case 1:
		return cmp.Compare(string(bytes.TrimSpace(a)), string(bytes.TrimSpace(b))) // "false" < "true"
	case 2:
		x, _ := new(big.Rat).SetString(string(bytes.TrimSpace(a)))
		y, _ := new(big.Rat).SetString(string(bytes.TrimSpace(b)))
		if x == nil || y == nil {
			return cmp.Compare(string(a), string(b))
		}
		return x.Cmp(y)
	case 3:
		var s, u string
		_ = json.Unmarshal(a, &s)
		_ = json.Unmarshal(b, &u)
		return cmp.Compare(s, u)
	default:
		return cmp.Compare(canonical(a), canonical(b))
	}
}

// canonical renders a compound value the way jsonb's text form does: ", " and ": " between items,
// object keys sorted by length then bytes, strings escaped as Postgres escapes them, and numbers as
// numeric prints them. A filter value is never compound, so this decides ordering among stored
// compound values only, and the parity test in internal/store/postgres holds it to jsonb's text.
func canonical(v json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return string(v)
	}
	var sb strings.Builder
	writeCanonical(&sb, x)
	return sb.String()
}

func writeCanonical(sb *strings.Builder, x any) {
	switch t := x.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, k int) bool {
			if len(keys[i]) != len(keys[k]) {
				return len(keys[i]) < len(keys[k])
			}
			return keys[i] < keys[k]
		})
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeString(sb, k)
			sb.WriteString(": ")
			writeCanonical(sb, t[k])
		}
		sb.WriteByte('}')
	case []any:
		sb.WriteByte('[')
		for i, it := range t {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeCanonical(sb, it)
		}
		sb.WriteByte(']')
	case json.Number:
		sb.WriteString(numericText(t.String()))
	case string:
		writeString(sb, t)
	default:
		b, _ := json.Marshal(t)
		sb.Write(b)
	}
}

// writeString quotes s the way Postgres's escape_json does: the quote, the backslash and \b \f \n
// \r \t by name, any other control character as \u00xx, and everything else as itself. Go's
// encoder would also escape <, >, & and U+2028, which jsonb does not.
func writeString(sb *strings.Builder, s string) {
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			if r < 0x20 {
				_, _ = fmt.Fprintf(sb, `\u%04x`, r)
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
}

// numericText is a JSON number as Postgres numeric prints it: the exponent applied, the scale kept
// (1.50 stays 1.50, 1.5e1 is 15, 1e-3 is 0.001), leading zeros dropped, and no negative zero.
func numericText(lit string) string {
	s, neg := strings.CutPrefix(lit, "-")
	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil {
			return lit
		}
		exp, s = e, s[:i]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	digits := intPart + frac
	point := len(intPart) + exp
	var whole, fraction string
	switch {
	case point <= 0:
		whole, fraction = "", strings.Repeat("0", -point)+digits
	case point >= len(digits):
		whole, fraction = digits+strings.Repeat("0", point-len(digits)), ""
	default:
		whole, fraction = digits[:point], digits[point:]
	}
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	out := whole
	if fraction != "" {
		out += "." + fraction
	}
	if neg && strings.Trim(digits, "0") != "" {
		out = "-" + out
	}
	return out
}

// Fields is the top-level values of a document's data. Data that is not an object is a fault: the
// store never holds one.
func Fields(d *store.Doc) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(d.Data, &m); err != nil || m == nil {
		return nil, errors.New("docfilter: document data is not an object")
	}
	return m, nil
}

// value is what a condition's field holds on this document: a column's value as JSON, or the data
// key, or null when the key is missing.
func value(d *store.Doc, fields map[string]json.RawMessage, field string) json.RawMessage {
	switch field {
	case "id":
		b, _ := json.Marshal(d.ID)
		return b
	case "createdBy":
		b, _ := json.Marshal(d.CreatedBy)
		return b
	case "updatedBy":
		b, _ := json.Marshal(d.UpdatedBy)
		return b
	case "rev":
		b, _ := json.Marshal(d.Rev)
		return b
	case "createdAt":
		b, _ := json.Marshal(d.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
		return b
	case "updatedAt":
		b, _ := json.Marshal(d.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
		return b
	}
	if v, ok := fields[field]; ok {
		return v
	}
	return json.RawMessage("null")
}

func holds(op string, c int) bool {
	switch op {
	case "eq":
		return c == 0
	case "ne":
		return c != 0
	case "gt":
		return c > 0
	case "gte":
		return c >= 0
	case "lt":
		return c < 0
	default:
		return c <= 0
	}
}

// Match reports whether every condition holds on d. It is the filter a subscription applies to a
// change before sending it, with the same answers the SQL side gives a list.
func Match(d *store.Doc, conds []store.DocCond) (bool, error) {
	fields, err := Fields(d)
	if err != nil {
		return false, err
	}
	for _, c := range conds {
		have := value(d, fields, c.Field)
		if c.Op == "in" {
			var items []json.RawMessage
			_ = json.Unmarshal(c.Value, &items)
			found := false
			for _, it := range items {
				if Compare(have, it) == 0 {
					found = true
					break
				}
			}
			if !found {
				return false, nil
			}
			continue
		}
		if !holds(c.Op, Compare(have, c.Value)) {
			return false, nil
		}
	}
	return true, nil
}

// IsField reports whether name can be a top-level field of a document, or one of the reserved
// columns.
func IsField(name string) bool { return fieldPattern.MatchString(name) }

// IsOp reports whether op is one a condition takes.
func IsOp(op string) bool { return allOps[op] }

// Cond is one condition whose value is JSON already, held to the rules Parse holds a written one
// to: a scalar, or for in a list of scalars, and a reserved column's value of the column's type.
func Cond(field, op string, value json.RawMessage) (store.DocCond, error) {
	if !allOps[op] {
		return store.DocCond{}, bad("%s: op must be one of eq, ne, gt, gte, lt, lte, in", field)
	}
	if !fieldPattern.MatchString(field) {
		return store.DocCond{}, bad("%q: a field is a letter or underscore followed by up to 63 letters, digits or underscores", field)
	}
	if !json.Valid(value) {
		return store.DocCond{}, bad("%s: the value is not JSON", field)
	}
	v, err := literal(field, op, string(value))
	if err != nil {
		return store.DocCond{}, err
	}
	if IsColumn(field) {
		if v, err = typed(field, op, v); err != nil {
			return store.DocCond{}, err
		}
	}
	return store.DocCond{Field: field, Op: op, Value: v}, nil
}
