package mcpkind

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
)

func params(ps ...connector.Param) []connector.Param { return ps }

var (
	pOp    = connector.Param{Name: "op", Type: connector.ParamEnum, Values: []string{"equals", "notEquals"}}
	pDay   = connector.Param{Name: "day", Type: connector.ParamDate}
	pN     = connector.Param{Name: "n", Type: connector.ParamInt}
	pOn    = connector.Param{Name: "on", Type: connector.ParamBool}
	pRate  = connector.Param{Name: "rate", Type: connector.ParamNumber}
	pAt    = connector.Param{Name: "at", Type: connector.ParamTimestamp}
	pName  = connector.Param{Name: "name", Type: connector.ParamString}
	pOther = connector.Param{Name: "other", Type: connector.ParamString}
)

var allParams = params(pOp, pDay, pN, pOn, pRate, pAt, pName, pOther)

func fill(t *testing.T, args string, values map[string]any) string {
	t.Helper()
	out, err := Fill(json.RawMessage(args), allParams, values)
	require.NoError(t, err)
	return string(out)
}

func TestFillWholeValueKeepsType(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	got := fill(t, `{"n":"{{n}}","on":"{{on}}","rate":"{{rate}}","name":"{{name}}","day":"{{day}}","at":"{{at}}"}`,
		map[string]any{"n": int64(5), "on": true, "rate": 2.5, "name": `a"b\c`, "day": "2026-11-01", "at": at})
	require.JSONEq(t, `{"n":5,"on":true,"rate":2.5,"name":"a\"b\\c","day":"2026-11-01","at":"2026-11-01T10:00:00Z"}`, got)
}

func TestFillInsideText(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	got := fill(t, `{"q":"x={{op}}&d={{day}}&n={{n}}&on={{on}}&r={{rate}}&at={{at}}"}`,
		map[string]any{"op": "equals", "day": "2026-11-01", "n": int64(-3), "on": false, "rate": 0.5, "at": at})
	require.JSONEq(t, `{"q":"x=equals&d=2026-11-01&n=-3&on=false&r=0.5&at=2026-11-01T10:00:00Z"}`, got)
}

// A value is never read again for placeholders: what a visitor sends stays what it is.
func TestFillDoesNotExpandValues(t *testing.T) {
	got := fill(t, `{"a":"{{name}}","b":"{{other}}"}`, map[string]any{"name": "{{other}}", "other": "secret"})
	require.JSONEq(t, `{"a":"{{other}}","b":"secret"}`, got)
}

func TestFillNested(t *testing.T) {
	got := fill(t, `{"a":[{"b":{"c":["{{n}}","k={{op}}",7,null,true]}}]}`, map[string]any{"n": int64(1), "op": "equals"})
	require.JSONEq(t, `{"a":[{"b":{"c":[1,"k=equals",7,null,true]}}]}`, got)
}

func TestFillListValue(t *testing.T) {
	got := fill(t, `{"regions":"{{viewer_regions}}"}`, map[string]any{"viewer_regions": []string{"north", "west"}})
	require.JSONEq(t, `{"regions":["north","west"]}`, got)
}

func TestFillMissingValue(t *testing.T) {
	_, err := Fill(json.RawMessage(`{"a":"{{n}}"}`), allParams, map[string]any{})
	require.Error(t, err)
}

func TestScanSplitsUses(t *testing.T) {
	u, err := Scan(json.RawMessage(`{"a":"{{n}}","b":"x={{op}} y={{op}}","c":"{{viewer_email}}","d":"{{name}}"}`), params(pN, pOp, pName))
	require.NoError(t, err)
	require.Equal(t, []string{"n", "name"}, u.Whole)
	require.Equal(t, []string{"op"}, u.InText)
	require.Equal(t, []string{"viewer_email"}, u.Viewer)
	require.Empty(t, u.Unused)
}

func TestScanReportsUnusedParameters(t *testing.T) {
	u, err := Scan(json.RawMessage(`{"a":"{{n}}"}`), params(pN, pOp))
	require.NoError(t, err)
	require.Equal(t, []string{"op"}, u.Unused)
}

func TestFillRefusesFreeStringInText(t *testing.T) {
	_, err := Scan(json.RawMessage(`{"q":"name = '{{name}}'"}`), params(pName))
	require.Error(t, err)
	require.Contains(t, err.Error(), "parameter name is a free string")
	require.Contains(t, err.Error(), "whole value")
}

func TestScanRefusesPlaceholderInKey(t *testing.T) {
	_, err := Scan(json.RawMessage(`{"{{n}}":1}`), params(pN))
	require.Error(t, err)
	require.Contains(t, err.Error(), "key")
}

func TestScanUnknownName(t *testing.T) {
	_, err := Scan(json.RawMessage(`{"a":"{{nope}}"}`), params(pN))
	require.Error(t, err)
	require.Contains(t, err.Error(), "nope")
}

func TestScanMalformedBraces(t *testing.T) {
	for _, s := range []string{`{"a":"{{ n }}"}`, `{"a":"{{N}}"}`, `{"a":"{{n"}`, `{"a":"x {{}} y"}`} {
		_, err := Scan(json.RawMessage(s), params(pN))
		require.Error(t, err, s)
		require.Contains(t, err.Error(), "is not a placeholder", s)
	}
}

func TestScanViewerParamWholeOnly(t *testing.T) {
	_, err := Scan(json.RawMessage(`{"a":"{{viewer_email}}"}`), nil)
	require.NoError(t, err)
	_, err = Scan(json.RawMessage(`{"a":"mail {{viewer_email}}"}`), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "viewer_email")
	_, err = Scan(json.RawMessage(`{"a":"{{viewer_nothing}}"}`), nil)
	require.Error(t, err, "a visitor parameter nothing registered")
}

func TestScanArgsTooLarge(t *testing.T) {
	ok := `{"a":"` + strings.Repeat("x", MaxArgsBytes-8) + `"}`
	require.Len(t, ok, MaxArgsBytes)
	_, err := Scan(json.RawMessage(ok), nil)
	require.NoError(t, err)
	_, err = Scan(json.RawMessage(`{"a":"`+strings.Repeat("x", MaxArgsBytes-7)+`"}`), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "64 KiB")
}

func TestScanArgsNotAnObject(t *testing.T) {
	_, err := Scan(json.RawMessage(`[1]`), nil)
	require.Error(t, err)
}

func TestHashStable(t *testing.T) {
	a := Hash("src1", "tool", json.RawMessage(`{"a":1,"b":"{{op}}"}`), params(pOp))
	require.Equal(t, a, Hash("src1", "tool", json.RawMessage(`{ "b":"{{op}}", "a":1 }`), params(pOp)), "key order and spacing do not change it")
	wider := pOp
	wider.Values = []string{"equals", "notEquals", "contains"}
	for name, other := range map[string]string{
		"another source":   Hash("src2", "tool", json.RawMessage(`{"a":1,"b":"{{op}}"}`), params(pOp)),
		"another tool":     Hash("src1", "tool2", json.RawMessage(`{"a":1,"b":"{{op}}"}`), params(pOp)),
		"another arg":      Hash("src1", "tool", json.RawMessage(`{"a":2,"b":"{{op}}"}`), params(pOp)),
		"a wider enum":     Hash("src1", "tool", json.RawMessage(`{"a":1,"b":"{{op}}"}`), params(wider)),
		"a moved boundary": Hash("src1t", "ool", json.RawMessage(`{"a":1,"b":"{{op}}"}`), params(pOp)),
	} {
		require.NotEqual(t, a, other, name)
	}
}

// Fill holds the same rule as Scan and does not lean on Scan having run: a free string never goes
// inside text, and a value must be of the type its parameter declares.
func TestFillRefusesWhatScanWould(t *testing.T) {
	_, err := Fill(json.RawMessage(`{"q":"name = '{{name}}'"}`), params(pName), map[string]any{"name": "x' OR '1'='1"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "free string")

	_, err = Fill(json.RawMessage(`{"q":"n = {{n}}"}`), params(pN), map[string]any{"n": "1 OR 1=1"})
	require.Error(t, err, "a string where the parameter declares an int")
	_, err = Fill(json.RawMessage(`{"q":"{{n}}"}`), params(pN), map[string]any{"n": "5"})
	require.Error(t, err, "also as a whole value")
	_, err = Fill(json.RawMessage(`{"q":"op = {{op}}"}`), params(pOp), map[string]any{"op": "contains"})
	require.Error(t, err, "an enum value that is not one of its values")
	_, err = Fill(json.RawMessage(`{"q":"{{nope}}"}`), params(pN), map[string]any{"nope": int64(1)})
	require.Error(t, err, "a name that is not declared")
	_, err = Fill(json.RawMessage(`{"q":"x {{viewer_email}}"}`), nil, map[string]any{"viewer_email": "a@example.com"})
	require.Error(t, err, "a visitor parameter inside text")
}

func TestFillBoundsItsOutput(t *testing.T) {
	tiny := 5e-324 // written without an exponent this is some 330 characters
	args := `{"q":"` + strings.Repeat("{{rate}} ", 2000) + `"}`
	_, err := Fill(json.RawMessage(args), params(pRate), map[string]any{"rate": tiny})
	require.Error(t, err)
	require.Contains(t, err.Error(), "too large")
}

// A listing is no part of a call's hash: the same tool, args and params hash the same with a
// description beside them, so listing a call keeps its approval and its stats.
func TestListingStaysOutOfTheCallHash(t *testing.T) {
	const call = "queries:\n  notes:\n    source: tracker\n    tool: list_notes\n    args: { tag: \"{{tag}}\" }\n    params:\n      tag: { type: string }\n"
	hash := func(file string) string {
		qs, err := connector.ParseQueryFile([]byte(file))
		require.NoError(t, err)
		return Hash("src1", qs[0].Tool, qs[0].Args, qs[0].Params)
	}
	require.Equal(t, hash(call), hash(call+"    listed: true\n    description: Notes by tag.\n    note: Newest first.\n"))
}
