package connector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/store"
)

// QueriesPath is where a drop declares its queries. _dropshelf/ is reserved, so the file is never
// served from the drop's address (design section 8.1).
const QueriesPath = "_dropshelf/queries.yaml"

// The queries file's limits (design section 8.1).
const (
	MaxQueriesPerDrop = 100
	MaxQueriesBytes   = 256 << 10
	MaxStringParam    = 1000
)

// QueryDef is one query as the file declares it. Cache zero is the source's default.
type QueryDef struct {
	Name, Source, SQL string
	// Tool and Args are a tool call, for a source whose kind calls tools: Args is the file's
	// mapping as canonical JSON, keys sorted.
	Tool string
	Args json.RawMessage
	// Docs is a read of one of the drop's own collections, on the built-in source DocsSource. A
	// query has exactly one of SQL, Tool and Docs.
	Docs *DocsDef
	// As names the grant the query runs under, kind:value, everyone or role; empty lets the deploy
	// pick (grants addendum 3).
	As     string
	Params []Param
	Cache  time.Duration
	// Listed offers the query to be found and asked by a member who may open the drop, under
	// Description, the one line that says what it answers; Note is how to read its answer. None of
	// the three is part of what the query is: its hash does not read them.
	Listed      bool
	Description string
	Note        string
}

// The most a listed query's description and note may hold, in characters.
const (
	MaxDescriptionChars = 200
	MaxNoteChars        = 2000
)

var (
	queryName = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)
	paramName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,63}$`)
)

type fileYAML struct {
	Queries map[string]queryYAML `yaml:"queries"`
}

type queryYAML struct {
	Source      string               `yaml:"source"`
	SQL         string               `yaml:"sql"`
	Tool        string               `yaml:"tool"`
	Args        yaml.Node            `yaml:"args"`
	Params      map[string]paramYAML `yaml:"params"`
	Cache       *string              `yaml:"cache"`
	As          *string              `yaml:"as"`
	Listed      *bool                `yaml:"listed"`
	Description *string              `yaml:"description"`
	Note        *string              `yaml:"note"`
	// A collection query's own keys (queryfile_docs.go).
	Collection string    `yaml:"collection"`
	Where      yaml.Node `yaml:"where"`
	OrderBy    *string   `yaml:"order_by"`
	Order      *string   `yaml:"order"`
	Fields     yaml.Node `yaml:"fields"`
	GroupBy    *string   `yaml:"group_by"`
	Count      *bool     `yaml:"count"`
	Sum        yaml.Node `yaml:"sum"`
	Min        yaml.Node `yaml:"min"`
	Max        yaml.Node `yaml:"max"`
	Avg        yaml.Node `yaml:"avg"`
	// CountDistinct is count_distinct: the field whose different values are counted.
	CountDistinct yaml.Node `yaml:"count_distinct"`
}

type paramYAML struct {
	Type    string   `yaml:"type"`
	Values  []string `yaml:"values"`
	Default *string  `yaml:"default"`
}

// ParseQueryFile reads _dropshelf/queries.yaml. Every error names the query it is about.
func ParseQueryFile(b []byte) ([]QueryDef, error) {
	if len(b) > MaxQueriesBytes {
		return nil, fmt.Errorf("%s is %d bytes; it may be at most 256 KiB", QueriesPath, len(b))
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var f fileYAML
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %v", QueriesPath, err)
	}
	if len(f.Queries) > MaxQueriesPerDrop {
		return nil, fmt.Errorf("%s declares %d queries; a drop may have at most %d", QueriesPath, len(f.Queries), MaxQueriesPerDrop)
	}
	out := make([]QueryDef, 0, len(f.Queries))
	for name, q := range f.Queries {
		d, err := q.def(name)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (q queryYAML) def(name string) (QueryDef, error) {
	fail := func(format string, args ...any) (QueryDef, error) {
		return QueryDef{}, fmt.Errorf("query %s: "+format, append([]any{name}, args...)...)
	}
	if !queryName.MatchString(name) {
		return QueryDef{}, fmt.Errorf("query %s: a name is lower-case letters, digits and _, starting with a letter or digit, at most 64 characters", name)
	}
	hasArgs := q.Args.Kind != 0 && !nullNode(&q.Args)
	collection := q.Collection != ""
	if keys := q.docsKeys(); !collection && len(keys) > 0 {
		return fail("%s is for a collection query, one that names a collection of the drop's own documents", keys[0])
	}
	if collection {
		switch {
		case q.Source != "":
			return fail("names a collection and a source; a collection query reads the drop's own documents and takes no source")
		case q.SQL != "" || q.Tool != "":
			return fail("has a collection beside sql or tool; a query is one statement, one tool call or one collection")
		case hasArgs:
			return fail("has args, which are for a tool call")
		case q.Cache != nil:
			return fail("has a cache, which a collection query does not take: it reads the documents as they are at each ask")
		case q.As != nil:
			return fail("has as, which a collection query does not take: it reads what anyone who can open the drop can read")
		}
		q.Source = DocsSource
	}
	if q.Source == "" {
		return fail("names no source")
	}
	switch {
	case collection:
	case q.SQL == "" && q.Tool == "":
		return fail("has no sql and no tool")
	case q.SQL != "" && q.Tool != "":
		return fail("has both sql and tool; a query is one statement or one tool call")
	case q.SQL != "" && hasArgs:
		return fail("has args, which are for a tool call")
	}
	d := QueryDef{Name: name, Source: q.Source, SQL: q.SQL, Tool: q.Tool}
	if q.Tool != "" {
		args, err := argsJSON(&q.Args)
		if err != nil {
			return fail("args: %v", err)
		}
		d.Args = args
	}
	if q.As != nil {
		as, ok := parseAs(*q.As)
		if !ok {
			return fail("as %q is not one of %s", *q.As, grantForms())
		}
		d.As = as
	}
	if q.Cache != nil {
		var c config.Duration
		if err := c.UnmarshalText([]byte(*q.Cache)); err != nil || c <= 0 {
			return fail("cache %q is not a positive duration such as 15m, 1h or 1d", *q.Cache)
		}
		d.Cache = time.Duration(c)
	}
	for pname, p := range q.Params {
		if isViewerParam(pname) {
			return fail("%s is filled by dropshelf from the visitor and cannot be declared", pname)
		}
		if !paramName.MatchString(pname) {
			return fail("parameter %q: a name is lower-case letters, digits and _", pname)
		}
		param := Param{Name: pname, Type: ParamType(p.Type), Values: p.Values, Default: p.Default}
		switch param.Type {
		case ParamString, ParamInt, ParamNumber, ParamBool, ParamDate, ParamTimestamp:
			if len(p.Values) > 0 {
				return fail("parameter %s: values are only for type enum", pname)
			}
		case ParamEnum:
			if len(p.Values) == 0 {
				return fail("parameter %s: an enum needs values", pname)
			}
		default:
			return fail("parameter %s: type %q is not one of string, int, number, bool, date, timestamp, enum", pname, p.Type)
		}
		if p.Default != nil {
			if _, err := parseValue(param, *p.Default, time.Now()); err != nil {
				return fail("parameter %s: default %q: %s", pname, *p.Default, err.Msg)
			}
		}
		d.Params = append(d.Params, param)
	}
	d.Params = canonicalParams(d.Params)
	if collection {
		docs, err := q.docs(d.Params)
		if err != nil {
			return fail("%v", err)
		}
		d.Docs = docs
	}
	if q.Description != nil {
		d.Description = strings.TrimSpace(*q.Description)
		if strings.ContainsAny(d.Description, "\r\n\v\f\u0085\u2028\u2029") {
			return fail("description is one line; how to read the answer goes in note")
		}
		if n := utf8.RuneCountInString(d.Description); n > MaxDescriptionChars {
			return fail("description may be at most %d characters; this one is %d", MaxDescriptionChars, n)
		}
	}
	if q.Note != nil {
		d.Note = strings.TrimRightFunc(*q.Note, unicode.IsSpace)
		if n := utf8.RuneCountInString(d.Note); n > MaxNoteChars {
			return fail("note may be at most %d characters; this one is %d", MaxNoteChars, n)
		}
	}
	if q.Listed != nil && *q.Listed {
		if d.Description == "" {
			return fail("listed: true needs a description, the one line that says what the query answers")
		}
		d.Listed = true
	}
	return d, nil
}

// parseAs reads a query's as: in its canonical form, the value as grants store it.
func parseAs(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == store.GrantRole {
		return s, true
	}
	kind, value, hasValue := strings.Cut(s, ":")
	k, ok := grantKinds[kind]
	if !ok || hasValue != k.HasValue {
		return "", false
	}
	if !k.HasValue {
		return kind, true
	}
	v, err := k.Canonical(strings.TrimSpace(value))
	if err != nil || v == "" {
		return "", false
	}
	return kind + ":" + v, true
}

// MaxArgsBytes is the most a tool call's args may take, as canonical JSON.
const MaxArgsBytes = 64 << 10

// maxArgsDepth is how deep a call's args may nest.
const maxArgsDepth = 32

// argsJSON is a tool call's args as canonical JSON. It reads the YAML node rather than decoding into
// Go values, so a scalar keeps the text that was written: an unquoted 2026-11-01 stays that string
// instead of becoming a timestamp. json.Marshal sorts an object's keys.
//
// A node is read without the checks a decode into Go values gets, so the limits are here: no
// anchors or aliases (an alias can name its own parent, and nested ones grow without bound), a
// depth, and the size of the result.
func argsJSON(n *yaml.Node) (json.RawMessage, error) {
	// An args key with nothing under it, or only comments, is YAML's null: no arguments, as when the
	// key is left out. An entry whose optional arguments are commented out reads so.
	if n.Kind == 0 || nullNode(n) {
		return json.RawMessage(`{}`), nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("must be a mapping of argument names to values")
	}
	v, err := yamlValue(n, 0)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxArgsBytes {
		return nil, fmt.Errorf("are %d bytes as JSON; they may be at most 64 KiB", len(b))
	}
	return b, nil
}

// nullNode is a node that is YAML's null: an empty value, ~ or null.
func nullNode(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

func yamlValue(n *yaml.Node, depth int) (any, error) {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return nil, fmt.Errorf("line %d: an anchor or an alias is not allowed in args; write the value out", n.Line)
	}
	if depth > maxArgsDepth {
		return nil, fmt.Errorf("line %d: nested too deep; args may nest %d levels", n.Line, maxArgsDepth)
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
				return nil, fmt.Errorf("line %d: a merge key is not allowed in args; write the values out", k.Line)
			}
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Anchor != "" {
				return nil, fmt.Errorf("line %d: a key must be a plain string", k.Line)
			}
			if _, dup := m[k.Value]; dup {
				return nil, fmt.Errorf("line %d: key %q is given twice", k.Line, k.Value)
			}
			v, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := yamlValue(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			if err := n.Decode(&b); err != nil {
				return nil, fmt.Errorf("line %d: %v", n.Line, err)
			}
			return b, nil
		case "!!int", "!!float":
			// Only a number JSON can write stays one; 0x10, .inf and the like stay text.
			if json.Valid([]byte(n.Value)) {
				// One no float holds is a few bytes here and megabytes of digits once a store or
				// a server writes it out in full.
				if _, err := strconv.ParseFloat(n.Value, 64); err != nil {
					return nil, fmt.Errorf("line %d: %s is a number too large to send; write it as text", n.Line, brief(n.Value))
				}
				return json.Number(n.Value), nil
			}
			return n.Value, nil
		}
		return n.Value, nil
	}
	return nil, fmt.Errorf("line %d: not a value", n.Line)
}

// brief is the beginning of s, for a message.
func brief(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
