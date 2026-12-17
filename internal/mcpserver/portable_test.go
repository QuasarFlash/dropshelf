package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/api"
)

// The MCP Inspector's schema-portability lint (v2.8.0), replicated rule for rule, so a schema that
// passes here shows no warning there. Clients that map a tool's schema onto a single-type dialect,
// such as the OpenAPI subset Gemini's function declarations take, are what the rules protect.

const lintMaxDepth = 64

// The keywords a subschema is reached through, by the shape of their value.
var (
	lintMapKeywords    = []string{"properties", "patternProperties", "dependentSchemas", "dependencies", "$defs", "definitions"}
	lintListKeywords   = []string{"allOf", "anyOf", "oneOf", "prefixItems"}
	lintSingleKeywords = []string{"items", "contains", "not", "propertyNames", "if", "then", "else", "additionalProperties",
		"unevaluatedProperties", "additionalItems", "unevaluatedItems", "contentSchema"}
)

// A bare true or false is a schema a single-type dialect has no spelling for, except where the
// keyword itself means "allow" or "forbid".
var lintBooleanAllowed = []string{"additionalProperties", "unevaluatedProperties", "additionalItems", "unevaluatedItems"}

var lintTypeNames = []string{"null", "boolean", "object", "array", "number", "string", "integer"}

// A subschema with none of these says nothing about what it accepts.
var lintConstraining = []string{"type", "enum", "const", "multipleOf", "maximum", "exclusiveMaximum", "minimum",
	"exclusiveMinimum", "maxLength", "minLength", "pattern", "format", "contentMediaType", "contentEncoding",
	"contentSchema", "maxItems", "minItems", "uniqueItems", "maxContains", "minContains", "maxProperties",
	"minProperties", "required", "dependentRequired", "allOf", "anyOf", "oneOf", "not", "items", "prefixItems",
	"contains", "additionalItems", "unevaluatedItems", "properties", "patternProperties", "additionalProperties",
	"unevaluatedProperties", "propertyNames", "dependentSchemas", "dependencies", "$ref", "$dynamicRef", "$recursiveRef"}

// lintSchema runs the four rules over root and every subschema below it and returns one line per
// finding, naming the JSON pointer of the subschema and the rule.
func lintSchema(root any) []string {
	embedsID := false
	walkSchema(root, "", "", 0, func(node any, _, _ string) {
		if m, ok := node.(map[string]any); ok {
			if _, ok := m["$id"]; ok {
				embedsID = true
			}
		}
	})
	var findings []string
	walkSchema(root, "", "", 0, func(node any, path, parent string) {
		if path == "" {
			path = "/"
		}
		if _, ok := node.(bool); ok {
			if !slices.Contains(lintBooleanAllowed, parent) {
				findings = append(findings, path+": boolean-schema")
			}
			return
		}
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		if isTypeUnion(m["type"]) {
			findings = append(findings, path+": type-union")
		}
		if ref, ok := m["$ref"].(string); ok && ref != "" && !strings.HasPrefix(ref, "#") && !embedsID {
			findings = append(findings, path+": remote-ref")
		}
		if parent != "not" && !constrains(m) {
			findings = append(findings, path+": untyped-schema")
		}
	})
	return findings
}

func isTypeUnion(v any) bool {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, e := range list {
		name, ok := e.(string)
		if !ok || !slices.Contains(lintTypeNames, name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func constrains(m map[string]any) bool {
	for _, k := range lintConstraining {
		if _, ok := m[k]; ok {
			return true
		}
	}
	_, hasIf := m["if"]
	_, hasThen := m["then"]
	_, hasElse := m["else"]
	return hasIf && (hasThen || hasElse)
}

// walkSchema calls visit on node and on every subschema the Inspector reaches from it, with the
// JSON pointer of each and the keyword that led to it.
func walkSchema(node any, path, parent string, depth int, visit func(node any, path, parent string)) {
	if depth > lintMaxDepth {
		return
	}
	visit(node, path, parent)
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	for _, k := range lintMapKeywords {
		if children, ok := m[k].(map[string]any); ok {
			for name, child := range children {
				walkSchema(child, path+"/"+k+"/"+name, k, depth+1, visit)
			}
		}
	}
	for _, k := range lintListKeywords {
		if children, ok := m[k].([]any); ok {
			for i, child := range children {
				walkSchema(child, path+"/"+k+"/"+strconv.Itoa(i), k, depth+1, visit)
			}
		}
	}
	for _, k := range lintSingleKeywords {
		child, ok := m[k]
		if !ok {
			continue
		}
		if list, isList := child.([]any); isList && k == "items" {
			for i, c := range list {
				walkSchema(c, path+"/items/"+strconv.Itoa(i), k, depth+1, visit)
			}
			continue
		}
		walkSchema(child, path+"/"+k, k, depth+1, visit)
	}
}

// Every tool the server serves has an inputSchema and outputSchema the Inspector's portability lint
// finds nothing in, so a client that takes one type per schema can call every tool.
func TestEveryToolSchemaPassesThePortabilityLint(t *testing.T) {
	h := newHarnessOpts(t, harnessOpts{connectors: true})
	s := h.session(t, "alice")
	res, err := s.ListTools(context.Background(), nil)
	require.NoError(t, err)
	all := &server{cfg: Config{Instance: api.InstanceRepr{Platform: api.PlatformRepr{Connectors: api.PlatformConnectorsRepr{Enabled: true, ListedQueries: true}}}}}
	require.Len(t, res.Tools, len(all.tools()), "every registered tool is served")
	var findings []string
	for _, tool := range res.Tools {
		require.NotNil(t, tool.InputSchema, tool.Name)
		for _, f := range lintSchema(tool.InputSchema) {
			findings = append(findings, fmt.Sprintf("%s inputSchema %s", tool.Name, f))
		}
		if tool.OutputSchema == nil {
			continue
		}
		for _, f := range lintSchema(tool.OutputSchema) {
			findings = append(findings, fmt.Sprintf("%s outputSchema %s", tool.Name, f))
		}
	}
	slices.Sort(findings)
	require.Empty(t, findings, "schema portability findings:\n%s", strings.Join(findings, "\n"))
}

// The lint itself finds each rule's case, so a pass above is the rules holding rather than a walk
// that reaches nothing.
func TestThePortabilityLintFindsEachRule(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"union":    map[string]any{"type": []any{"string", "null"}},
		"single":   map[string]any{"type": []any{"string"}},
		"repeated": map[string]any{"type": []any{"string", "string"}},
		"bare":     true,
		"open":     map[string]any{"type": "object", "additionalProperties": true},
		"remote":   map[string]any{"$ref": "https://example.com/s.json"},
		"local":    map[string]any{"$ref": "#/$defs/x"},
		"vague":    map[string]any{"description": "anything"},
		"negated":  map[string]any{"not": map[string]any{"description": "anything"}},
		"deep":     map[string]any{"type": "array", "items": []any{map[string]any{"anyOf": []any{map[string]any{"type": []any{"integer", "null"}}}}}},
	}}
	got := lintSchema(schema)
	slices.Sort(got)
	require.Equal(t, []string{
		"/properties/bare: boolean-schema",
		"/properties/deep/items/0/anyOf/0: type-union",
		"/properties/remote: remote-ref",
		"/properties/single: type-union",
		"/properties/union: type-union",
		"/properties/vague: untyped-schema",
	}, got)

	schema["$defs"] = map[string]any{"x": map[string]any{"$id": "https://example.com/x.json", "type": "string"}}
	require.NotContains(t, lintSchema(schema), "/properties/remote: remote-ref", "a root that embeds an $id resolves its own references")
}

// A type union becomes an anyOf of single types, each branch carrying the keywords that constrain
// its type, and the input is left as it was.
func TestPortableSpellsATypeUnionAsAnyOf(t *testing.T) {
	in := map[string]any{"type": "object", "required": []string{"when"}, "properties": map[string]any{
		"when":  map[string]any{"type": []string{"string", "null"}, "format": "date-time", "description": "null when the retention is forever."},
		"tags":  map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"type": []any{"string", "null"}}, "maxItems": 3},
		"one":   map[string]any{"type": []any{"integer"}, "minimum": 1},
		"mixed": map[string]any{"type": []any{"string", "null"}, "anyOf": []any{map[string]any{"minLength": 1}, map[string]any{"const": nil}}},
	}}
	got := portable(in)
	props := got["properties"].(map[string]any)
	require.Equal(t, map[string]any{"description": "null when the retention is forever.", "anyOf": []any{
		map[string]any{"type": "string", "format": "date-time"}, map[string]any{"type": "null"},
	}}, props["when"])
	require.Equal(t, map[string]any{"anyOf": []any{
		map[string]any{"type": "array", "maxItems": 3, "items": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}}},
		map[string]any{"type": "null"},
	}}, props["tags"])
	require.Equal(t, map[string]any{"type": "integer", "minimum": 1}, props["one"])
	require.Equal(t, map[string]any{
		"anyOf": []any{map[string]any{"minLength": 1}, map[string]any{"const": nil}},
		"allOf": []any{map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}}},
	}, props["mixed"])
	require.Empty(t, lintSchema(toJSON(t, got)))

	require.Equal(t, []string{"string", "null"}, in["properties"].(map[string]any)["when"].(map[string]any)["type"], "the input is unchanged")
}

// The Drop schema the tools declare keeps each nullable timestamp's format on its string branch.
func TestTheDeclaredDropSchemaKeepsTheTimestampFormat(t *testing.T) {
	drop := portable(api.ResolvedSchema("Drop"))
	expires := drop["properties"].(map[string]any)["expiresAt"].(map[string]any)
	require.Equal(t, []any{map[string]any{"type": "string", "format": "date-time"}, map[string]any{"type": "null"}}, expires["anyOf"])
	deploy := drop["properties"].(map[string]any)["currentDeploy"].(map[string]any)["oneOf"].([]any)[0].(map[string]any)
	finished := deploy["properties"].(map[string]any)["finishedAt"].(map[string]any)
	require.Equal(t, []any{map[string]any{"type": "string", "format": "date-time"}, map[string]any{"type": "null"}}, finished["anyOf"])
}

// toJSON is v as a client decodes it, lists as []any.
func toJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// write_drop_files's files is a plain optional array of file objects, as the SDK would infer it save
// for the null it adds to a slice.
func TestWriteDropFilesDeclaresFilesAsAPlainArray(t *testing.T) {
	h := newHarness(t)
	s := h.session(t, "alice")
	res, err := s.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		if tool.Name != "write_drop_files" {
			continue
		}
		schema := tool.InputSchema.(map[string]any)
		files := schema["properties"].(map[string]any)["files"].(map[string]any)
		require.Equal(t, "array", files["type"])
		require.Equal(t, "object", files["items"].(map[string]any)["type"])
		require.Contains(t, files["items"].(map[string]any)["required"], "path")
		require.NotEmpty(t, files["description"])
		required, _ := schema["required"].([]any)
		require.NotContains(t, required, "files")
		return
	}
	t.Fatal("write_drop_files is not served")
}
