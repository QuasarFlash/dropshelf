package main

import (
	"go/format"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// gen runs the generator on the schemas given as the body of components.schemas.
func run(t *testing.T, schemas string) string {
	t.Helper()
	spec := "openapi: 3.1.0\ncomponents:\n    schemas:\n" + indent(schemas, "        ")
	out, err := generate([]byte(spec), nil)
	require.NoError(t, err)
	_, err = format.Source(out)
	require.NoError(t, err, "the output is formatted Go")
	return string(out)
}

func indent(s, by string) string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = by + l
	}
	return strings.Join(lines, "\n") + "\n"
}

// squash makes whitespace runs one space, so assertions do not depend on gofmt's alignment.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestRequiredScalarsAreValuesAndOptionalOnesArePointers(t *testing.T) {
	out := squash(run(t, `
Thing:
    type: object
    required: [id, count]
    properties:
        id: {type: string}
        count: {type: integer}
        size: {type: integer, format: int64}
        note: {type: string}
        ready: {type: boolean}
        at: {type: string, format: date-time}
`))
	require.Contains(t, out, "type Thing struct {")
	require.Contains(t, out, "ID string `json:\"id\"`")
	require.Contains(t, out, "Count int `json:\"count\"`")
	require.Contains(t, out, "Size *int64 `json:\"size,omitempty\"`")
	require.Contains(t, out, "Note *string `json:\"note,omitempty\"`")
	require.Contains(t, out, "Ready *bool `json:\"ready,omitempty\"`")
	require.Contains(t, out, "At *time.Time `json:\"at,omitempty\"`")
}

func TestNullIsAPointerInEveryForm(t *testing.T) {
	out := squash(run(t, `
Anchor:
    type: object
    properties:
        x: {type: integer}
Thing:
    type: object
    required: [a, b, c, d]
    properties:
        a: {type: [string, "null"], format: date-time}
        b:
            oneOf:
                - $ref: '#/components/schemas/Anchor'
                - type: "null"
        c:
            anyOf:
                - $ref: '#/components/schemas/Anchor'
                - type: "null"
        d:
            allOf:
                - $ref: '#/components/schemas/Anchor'
            nullable: true
`))
	require.Contains(t, out, "A *time.Time `json:\"a\"`")
	require.Contains(t, out, "B *Anchor `json:\"b\"`")
	require.Contains(t, out, "C *Anchor `json:\"c\"`")
	require.Contains(t, out, "D *Anchor `json:\"d\"`")
}

func TestArraysMapsAndFreeObjects(t *testing.T) {
	out := squash(run(t, `
PlanFile:
    type: object
    properties:
        path: {type: string}
Thing:
    type: object
    required: [items, tags, changes, extra, rows]
    properties:
        items: {type: array, items: {$ref: '#/components/schemas/PlanFile'}}
        tags: {type: array, items: {type: string}}
        changes:
            type: object
            additionalProperties:
                allOf:
                    - $ref: '#/components/schemas/PlanFile'
                nullable: true
        extra: {type: object}
        rows: {type: array, items: {type: array, items: {}}}
`))
	require.Contains(t, out, "Items []PlanFile `json:\"items\"`")
	require.Contains(t, out, "Tags []string `json:\"tags\"`")
	require.Contains(t, out, "Changes map[string]*PlanFile `json:\"changes\"`")
	require.Contains(t, out, "Extra json.RawMessage `json:\"extra\"`")
	require.Contains(t, out, "Rows [][]json.RawMessage `json:\"rows\"`")
	require.Contains(t, out, `import "encoding/json"`)
}

func TestAnInlineObjectBecomesANamedType(t *testing.T) {
	out := squash(run(t, `
Thing:
    type: object
    required: [limits, parts]
    properties:
        limits:
            type: object
            required: [maxBytes]
            properties:
                maxBytes: {type: integer, format: int64}
        parts:
            type: array
            items:
                type: object
                properties:
                    name: {type: string}
`))
	require.Contains(t, out, "Limits ThingLimits `json:\"limits\"`")
	require.Contains(t, out, "type ThingLimits struct { MaxBytes int64 `json:\"maxBytes\"` }")
	require.Contains(t, out, "Parts []ThingParts `json:\"parts\"`")
	require.Contains(t, out, "type ThingParts struct { Name *string `json:\"name,omitempty\"` }")
}

func TestAllOfFlattensTheSchemasItJoins(t *testing.T) {
	out := squash(run(t, `
Deploy:
    type: object
    required: [id]
    properties:
        id: {type: string}
Version:
    allOf:
        - $ref: '#/components/schemas/Deploy'
        - type: object
          required: [live]
          properties:
              live: {type: boolean}
`))
	require.Contains(t, out, "type Version struct { ID string `json:\"id\"` Live bool `json:\"live\"` }")
}

func TestAllOfMayAddAFieldNamedLikeTheSchemaItExtends(t *testing.T) {
	out := squash(run(t, `
Token:
    type: object
    required: [id]
    properties:
        id: {type: string}
NewToken:
    allOf:
        - $ref: '#/components/schemas/Token'
        - type: object
          required: [token]
          properties:
              token: {type: string}
`))
	require.Contains(t, out, "type NewToken struct { ID string `json:\"id\"` Token string `json:\"token\"` }")
}

func TestSkippedSchemasAreLeftOut(t *testing.T) {
	spec := "openapi: 3.1.0\ncomponents:\n    schemas:\n        Problem:\n            type: object\n            properties:\n                title: {type: string}\n        Thing:\n            type: object\n            properties:\n                p: {$ref: '#/components/schemas/Problem'}\n"
	out, err := generate([]byte(spec), []string{"Problem"})
	require.NoError(t, err)
	require.NotContains(t, string(out), "type Problem")
	require.Contains(t, squash(string(out)), "P *Problem")
}

func TestInitialismsAndOrder(t *testing.T) {
	out := run(t, `
Zeta:
    type: object
    properties:
        previewUrl: {type: string}
        dropIds: {type: array, items: {type: string}}
        sha256: {type: string}
        dbBytes: {type: integer}
        apiUrl: {type: string}
Alpha:
    type: object
    properties:
        b: {type: string}
        a: {type: string}
`)
	s := squash(out)
	require.Contains(t, s, "PreviewURL *string")
	require.Contains(t, s, "DropIDs []string")
	require.Contains(t, s, "SHA256 *string")
	require.Contains(t, s, "DBBytes *int")
	require.Contains(t, s, "APIURL *string")
	require.Less(t, strings.Index(out, "type Alpha"), strings.Index(out, "type Zeta"), "schemas in name order")
	require.Less(t, strings.Index(out, "A *string"), strings.Index(out, "B *string"), "fields in name order")
	require.True(t, strings.HasPrefix(out, "// Code generated by clientgen from api/openapi.yaml. DO NOT EDIT.\n"))
}

func TestAnEnumIsAStringAndDescriptionsBecomeComments(t *testing.T) {
	out := run(t, `
Thing:
    description: One thing.
    type: object
    required: [status]
    properties:
        status:
            description: Where it is.
            type: string
            enum: [ready, live]
`)
	require.Contains(t, out, "// Thing: One thing.")
	require.Contains(t, out, "// Where it is. One of: ready, live.")
	require.Contains(t, squash(out), "Status string `json:\"status\"`")
}

func TestAnUnknownConstructIsAnError(t *testing.T) {
	_, err := generate([]byte("openapi: 3.1.0\ncomponents:\n    schemas:\n        Thing:\n            type: object\n            properties:\n                x:\n                    not: {type: string}\n"), nil)
	require.ErrorContains(t, err, "Thing.x")
}

// A value that may be any of several types stays as it came, like a free object.
func TestAValueOfSeveralTypesIsRawJSON(t *testing.T) {
	out := squash(run(t, `
Cond:
    type: object
    required: [value]
    properties:
        value: {type: [string, number, boolean, "null", array], description: Any of these.}
`))
	require.Contains(t, out, "Value json.RawMessage `json:\"value\"`")
}
