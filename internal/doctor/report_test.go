package doctor

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func fixture() Report {
	outcomes := []Outcome{
		{ID: "config.loads", Group: "Config", Result: Result{Status: OK, Summary: "loads, no problems"}},
		{ID: "database.config", Group: "Database", Result: Result{Status: Fail, Summary: "3 settings are wrong",
			Items: []string{"server.publicBaseURL", "storage.fs.root"}, Fix: "run with --full to see each message",
			Detail: "server.publicBaseURL must be an http or https URL, got \"x\""}},
		{ID: "connectors.sealed", Group: "Connectors", Result: Result{Status: Skip, Summary: "needs the database"}},
		{ID: "connectors.note", Group: "Connectors", Result: Result{Status: Note, Summary: "one thing worth saying",
			Detail: "secret-ish line", Sensitive: true}},
	}
	return NewReport(Header{Name: "dropshelf", Version: "v0.2.0", OS: "linux", Arch: "amd64"}, outcomes,
		[]string{"Config", "Database", "Connectors"}, map[string]string{"Database": "postgres 16"})
}

func text(t *testing.T, r Report, full bool) string {
	t.Helper()
	r.Footer = []string{"See the checklist."}
	var b bytes.Buffer
	require.NoError(t, r.WriteText(&b, full))
	return b.String()
}

func TestWriteText(t *testing.T) {
	want := `dropshelf v0.2.0, linux/amd64

Config
  ok    loads, no problems
Database (postgres 16)
  FAIL  3 settings are wrong
          server.publicBaseURL
          storage.fs.root
        fix: run with --full to see each message
Connectors
  skip  needs the database
  note  one thing worth saying

1 failure, 0 warnings.
See the checklist.
`
	require.Equal(t, want, text(t, fixture(), false))
}

func TestWriteTextFull(t *testing.T) {
	got := text(t, fixture(), true)
	require.Contains(t, got, "        fix: run with --full to see each message\n        detail: server.publicBaseURL must be an http or https URL, got \"x\"\n")
	require.Contains(t, got, "  note  one thing worth saying\n        detail: secret-ish line\n")
}

func TestWriteTextAlignsASecondFixLine(t *testing.T) {
	r := NewReport(Header{Name: "x"}, []Outcome{{ID: "a", Group: "G", Result: Result{Status: Fail, Summary: "s",
		Fix: "put the retired secret back\nor enter it again"}}}, nil, nil)
	require.Contains(t, text(t, r, false), "        fix: put the retired secret back\n             or enter it again\n")
}

func TestWriteTextKeepsEachLineOneLine(t *testing.T) {
	r := NewReport(Header{Name: "x"}, []Outcome{{ID: "a", Group: "G", Result: Result{Status: Warn, Summary: "a\nb",
		Items: []string{"c\rd\te"}, Detail: "e\nf"}}}, nil, nil)
	got := text(t, r, true)
	require.Contains(t, got, "  warn  a\\nb\n")
	require.Contains(t, got, "          c\\rd\\te\n")
	require.Contains(t, got, "        detail: e\n                f\n")
}

func TestWriteJSON(t *testing.T) {
	decode := func(full bool) map[string]any {
		var b bytes.Buffer
		require.NoError(t, fixture().WriteJSON(&b, full))
		var m map[string]any
		require.NoError(t, json.Unmarshal(b.Bytes(), &m))
		return m
	}
	m := decode(false)
	require.Equal(t, "dropshelf", m["name"])
	require.Equal(t, "v0.2.0", m["version"])
	require.Equal(t, "linux", m["os"])
	require.Equal(t, "amd64", m["arch"])
	require.EqualValues(t, 1, m["failures"])
	require.EqualValues(t, 0, m["warnings"])
	groups := m["groups"].([]any)
	require.Len(t, groups, 3)
	config := groups[0].(map[string]any)
	require.Equal(t, "Config", config["name"])
	require.NotContains(t, config, "label", "an empty label is left out")
	first := config["checks"].([]any)[0].(map[string]any)
	require.Equal(t, map[string]any{"id": "config.loads", "status": "ok", "summary": "loads, no problems"}, first)
	db := groups[1].(map[string]any)
	require.Equal(t, "postgres 16", db["label"])
	bad := db["checks"].([]any)[0].(map[string]any)
	require.Equal(t, []any{"server.publicBaseURL", "storage.fs.root"}, bad["items"])
	require.Equal(t, "run with --full to see each message", bad["fix"])
	require.NotContains(t, bad, "detail")

	m = decode(true)
	db = m["groups"].([]any)[1].(map[string]any)
	require.Contains(t, db["checks"].([]any)[0].(map[string]any)["detail"], "publicBaseURL")
	sensitive := m["groups"].([]any)[2].(map[string]any)["checks"].([]any)[1].(map[string]any)
	require.Equal(t, HiddenDetail, sensitive["detail"], "sensitive detail never goes into JSON, only how to see it")
	require.NotContains(t, HiddenDetail, "kubectl", "the engine serves every install and the CLI, not only Kubernetes")
}

func TestWriteJSONOfNoChecksIsAnEmptyList(t *testing.T) {
	var b bytes.Buffer
	require.NoError(t, NewReport(Header{Name: "x"}, nil, nil, nil).WriteJSON(&b, false))
	require.Contains(t, b.String(), `"groups": []`)
}

func TestNewReportOrdersGroups(t *testing.T) {
	var out []Outcome
	for i, g := range []string{"Zebra", "Database", "Apple", "Config", "Database"} {
		out = append(out, Outcome{ID: g + string(rune('0'+i)), Group: g, Result: Result{Status: OK}})
	}
	r := NewReport(Header{}, out, []string{"Config", "Database"}, nil)
	var names []string
	for _, g := range r.Groups {
		names = append(names, g.Name)
	}
	require.Equal(t, []string{"Config", "Database", "Apple", "Zebra"}, names)
	require.Equal(t, "Database1", r.Groups[1].Checks[0].ID)
	require.Equal(t, "Database4", r.Groups[1].Checks[1].ID)
}

func TestExitCode(t *testing.T) {
	r := NewReport(Header{}, []Outcome{{ID: "a", Result: Result{Status: Warn}}, {ID: "b", Result: Result{Status: Note}}}, nil, nil)
	require.Equal(t, 0, r.ExitCode())
	require.Equal(t, 1, fixture().ExitCode())
}

func TestCountsWording(t *testing.T) {
	r := NewReport(Header{}, []Outcome{{ID: "a", Result: Result{Status: Fail}}, {ID: "b", Result: Result{Status: Warn}}}, nil, nil)
	require.True(t, strings.HasSuffix(text(t, r, false), "\n1 failure, 1 warning.\nSee the checklist.\n"))
	r = NewReport(Header{}, []Outcome{{ID: "a", Result: Result{Status: Warn}}, {ID: "b", Result: Result{Status: Warn}}}, nil, nil)
	require.Contains(t, text(t, r, false), "\n0 failures, 2 warnings.\n")
}

func TestWriteJSONKeepsPlaceholdersReadable(t *testing.T) {
	r := NewReport(Header{}, []Outcome{{ID: "a", Group: "G", Result: Result{Status: OK, Summary: "loads from <issuer>"}}}, nil, nil)
	var b bytes.Buffer
	require.NoError(t, r.WriteJSON(&b, false))
	require.Contains(t, b.String(), `"loads from <issuer>"`)
}

func TestWithoutSensitive(t *testing.T) {
	orig := fixture()
	r := orig.WithoutSensitive()
	require.NotContains(t, text(t, r, true), "secret-ish line")
	require.Contains(t, text(t, orig, true), "secret-ish line", "the original keeps it")
	require.Contains(t, text(t, r, true), "publicBaseURL must be", "other detail stays")
	require.Contains(t, text(t, r, true), "detail: "+HiddenDetail, "a detail left out says how to see it")
	var b strings.Builder
	require.NoError(t, orig.WriteJSON(&b, true))
	require.Contains(t, b.String(), `"detail": "`+HiddenDetail+`"`)
	require.NotContains(t, b.String(), "secret-ish line")
}
