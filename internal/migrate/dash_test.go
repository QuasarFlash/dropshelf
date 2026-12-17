package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
)

func dashboardOf(t *testing.T, datasets, params string) dashboard {
	t.Helper()
	docs := map[string][]Doc{}
	require.NoError(t, readLines(t, docs, "datasets", datasets))
	if params != "" {
		require.NoError(t, readLines(t, docs, "dash", `{"id":"params","data":`+params+`}`))
	}
	d, err := readDashboard(docs)
	require.NoError(t, err)
	return d
}

func readLines(t *testing.T, docs map[string][]Doc, coll, lines string) error {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.jsonl")
	require.NoError(t, os.WriteFile(p, []byte(lines), 0o644))
	return readDocs(p, "data/"+coll+".jsonl", docs)
}

func call(id, args, rules string) string {
	return `{"id":"` + id + `","data":{"title":"T","source":{"kind":"call","connector":"Demo tracker","tool":"list_issues","args":` + args + `,"rules":` + rules + `}}}`
}

var tracker = map[string]string{"Demo tracker": "demo-tracker"}

// parsed is the queries as a deploy reads them.
func parsed(t *testing.T, yaml []byte) map[string]connector.QueryDef {
	t.Helper()
	defs, err := connector.ParseQueryFile(yaml)
	require.NoError(t, err, string(yaml))
	out := map[string]connector.QueryDef{}
	for _, d := range defs {
		_, err := mcpkind.Scan(d.Args, d.Params)
		require.NoError(t, err, string(yaml))
		out[d.Name] = d
	}
	return out
}

func noteText(notes []note) string {
	var s []string
	for _, n := range notes {
		s = append(s, n.dataset+" "+n.param+": "+n.msg)
	}
	return strings.Join(s, "\n")
}

func TestQueriesMatchTheSpike(t *testing.T) {
	f, err := Open(filepath.Join("testdata", "dashboard"))
	require.NoError(t, err)
	docs, err := f.Docs()
	require.NoError(t, err)
	d, err := readDashboard(docs)
	require.NoError(t, err)
	got, notes := d.queries(tracker)
	want, err := os.ReadFile(filepath.Join("testdata", "dashboard", "expected-queries.yaml"))
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
	require.Empty(t, notes)
	require.Len(t, parsed(t, got), 2)
}

func TestQueriesParameters(t *testing.T) {
	const date = `{"pattern":"^[0-9]{4}-[01][0-9]-[0-3][0-9]$"}`
	for _, c := range []struct {
		name, rule, def string
		typ             connector.ParamType
		want            string // the default here
		decides         string
	}{
		{"enum", `{"enum":["a","no","1","b c",""]}`, `"no"`, connector.ParamEnum, "no", ""},
		{"a default its values do not hold", `{"enum":["a"]}`, `"z"`, connector.ParamEnum, "", ""},
		{"numbers to pick from", `{"enum":[1,2]}`, `2`, connector.ParamInt, "2", "one of 1, 2"},
		{"numbers with parts", `{"type":"number","enum":[1,2.5]}`, `2.5`, connector.ParamNumber, "2.5", "one of 1, 2.5"},
		{"no number", `{"type":"number"}`, `"NaN"`, connector.ParamNumber, "", ""},
		{"a default too long", `{"type":"string"}`, `"` + strings.Repeat("x", 1001) + `"`, connector.ParamString, "", ""},
		{"a type or nothing", `{"type":["integer","null"]}`, `3`, connector.ParamInt, "3", "left empty"},
		{"an object", `{"type":"object"}`, `null`, connector.ParamString, "", "object"},
		{"number", `{"type":"number"}`, `1.5`, connector.ParamNumber, "1.5", ""},
		{"integer", `{"type":"integer"}`, `15`, connector.ParamInt, "15", ""},
		{"a default that is no boolean", `{"type":"boolean"}`, `1`, connector.ParamBool, "", ""},
		{"boolean", `{"type":"boolean"}`, `false`, connector.ParamBool, "false", ""},
		{"date", date, `"2026-11-01"`, connector.ParamDate, "2026-11-01", ""},
		{"a default that is no date", date, `"last week"`, connector.ParamDate, "", ""},
		{"text", `{"type":"string"}`, `"x: {y}"`, connector.ParamString, "x: {y}", ""},
		{"a description is no limit", `{"type":"string","description":"Any name"}`, `"x"`, connector.ParamString, "x", ""},
		{"pattern", `{"pattern":"^[a-z]+$"}`, `"x"`, connector.ParamString, "x", "^[a-z]+$"},
		{"range", `{"type":"number","minimum":1}`, `2`, connector.ParamNumber, "2", "minimum 1"},
		{"list", `{"items":{"enum":["a"]},"minItems":1}`, `["a"]`, connector.ParamString, "", "list"},
		{"length", `{"type":"string","maxLength":5}`, `"x"`, connector.ParamString, "x", "maxLength 5"},
		{"enum and more", `{"enum":["a"],"pattern":"x"}`, `"a"`, connector.ParamEnum, "a", "pattern"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, notes := dashboardOf(t, call("issues", `{"q":"{{p}}"}`, `{"p":`+c.rule+`}`), `{"p":`+c.def+`}`).queries(tracker)
			p := parsed(t, got)["issues"].Params[0]
			require.Equal(t, c.typ, p.Type)
			if c.want == "" {
				require.Nil(t, p.Default)
			} else {
				require.Equal(t, c.want, *p.Default)
			}
			var decides []note
			for _, n := range notes {
				if n.decision {
					decides = append(decides, n)
				}
			}
			if c.decides == "" {
				require.Empty(t, decides)
				return
			}
			require.Len(t, decides, 1)
			require.Equal(t, "p", decides[0].param)
			require.Contains(t, decides[0].msg, c.decides)
		})
	}
}

func TestQueriesABlankWithNoRule(t *testing.T) {
	got, notes := dashboardOf(t, call("issues", `{"q":"{{p}}"}`, `{}`), "").queries(tracker)
	require.Equal(t, connector.ParamString, parsed(t, got)["issues"].Params[0].Type)
	require.Empty(t, notes, "nothing held it there either")
	for def, typ := range map[string]connector.ParamType{`50`: connector.ParamInt, `0.5`: connector.ParamNumber, `true`: connector.ParamBool, `"x"`: connector.ParamString} {
		got, _ := dashboardOf(t, call("issues", `{"q":"{{p}}"}`, `{}`), `{"p":`+def+`}`).queries(tracker)
		require.Equal(t, typ, parsed(t, got)["issues"].Params[0].Type, "a tool is given what it was given there")
	}
}

func TestQueriesBlankInsideText(t *testing.T) {
	got, notes := dashboardOf(t, call("a", `{"sql":"SELECT 1 WHERE d >= '{{start}}'"}`, `{"start":{"pattern":"^[0-9]{4}-[01][0-9]-[0-3][0-9]$"}}`)+"\n"+
		call("b", `{"sql":"SELECT '{{name}}'"}`, `{"name":{"pattern":"^[a-z]+$"}}`), "").queries(tracker)
	require.Contains(t, parsed(t, got), "a")
	require.NotContains(t, parsed(t, got), "b", "a deploy refuses a free text inside another")
	require.Contains(t, noteText(notes), "a : sql")
	require.Contains(t, noteText(notes), ":name")
	require.Contains(t, noteText(notes), "b name")
}

func TestQueriesNames(t *testing.T) {
	got, notes := dashboardOf(t, strings.Join([]string{
		call("Weekly-Signups", `{"from":"{{startDate}}","list":["{{startDate}}"]}`, `{"startDate":{"type":"string"},"unused":{"enum":["a"]}}`),
		call("_x", `{}`, `{}`), call("weekly_signups", `{}`, `{}`),
		call("two", `{"a":"{{aB}}","b":"{{a_b}}"}`, `{}`), call("visitor", `{"a":"{{viewer_id}}"}`, `{}`), call("odd", `{"a":"{{ x }}"}`, `{}`), call("key", `{"{{x}}":1}`, `{}`),
	}, "\n"), `{"startDate":"x"}`).queries(tracker)
	q := parsed(t, got)
	require.Len(t, q, 1)
	require.Len(t, q["weekly_signups"].Params, 1)
	require.Equal(t, "start_date", q["weekly_signups"].Params[0].Name)
	require.Equal(t, "x", *q["weekly_signups"].Params[0].Default)
	require.JSONEq(t, `{"from":"{{start_date}}","list":["{{start_date}}"]}`, string(q["weekly_signups"].Args))
	for _, left := range []string{"_x", "weekly_signups", "two", "visitor", "odd", "key"} {
		require.Contains(t, noteText(notes), left+" ")
	}
	require.Contains(t, noteText(notes), "startDate is start_date here")
}

// What a dataset holds is anyone's text. None of it may end the place it is written in.
func TestQueriesQuotesWhatItWrites(t *testing.T) {
	got, _ := dashboardOf(t, `{"id":"a","data":{"source":{"kind":"call","connector":"Demo tracker","tool":"x\n  b: { source: other }","args":{"a: b":"c\n# d","t":"true","n":1,"z":null,"l":[true,{"k":"2026-01-01"}]}}}}`, "").queries(tracker)
	q := parsed(t, got)
	require.Len(t, q, 1)
	require.Equal(t, "x\n  b: { source: other }", q["a"].Tool)
	require.JSONEq(t, `{"a: b":"c\n# d","t":"true","n":1,"z":null,"l":[true,{"k":"2026-01-01"}]}`, string(q["a"].Args))
}

func TestQueriesLeavesOutOtherKinds(t *testing.T) {
	got, notes := dashboardOf(t, strings.Join([]string{
		`{"id":"f","data":{"source":{"kind":"file","url":"/_blob/x","name":"a.csv","format":"csv"}}}`,
		`{"id":"s","data":{"source":{"kind":"store","path":"data/team/tasks"}}}`,
		`{"id":"old","data":{"source":{"kind":"query","sql":"SELECT 1"}}}`,
		`{"id":"older","data":{"source":{"sql":"SELECT 1"}}}`,
		`{"id":"none","data":{"title":"x"}}`, `{"id":"broken","data":{"source":{"kind":"call","connector":"Demo tracker","tool":"x","args":[1]}}}`,
	}, "\n"), "").queries(tracker)
	require.Empty(t, got)
	for _, says := range []string{"s : it is rows people save, in data/team/tasks", "old : it is in an older form", "older : it is in an older form", "none ", "broken "} {
		require.Contains(t, noteText(notes), says)
	}
}

func TestQueriesLeavesOutAnUnmatchedConnector(t *testing.T) {
	got, notes := dashboardOf(t, call("a", `{}`, `{}`), "").queries(nil)
	require.Empty(t, got)
	require.Contains(t, noteText(notes), "no source for the connector Demo tracker")
}

func dashboardFolder(t *testing.T, more map[string]string) *Folder {
	t.Helper()
	files := map[string]string{"artifact.json": `{"source":"claude","type":"Data"}`, "files/index.html": "<p>hi</p>"}
	for k, v := range more {
		files[k] = v
	}
	f, err := Open(folderOf(t, files))
	require.NoError(t, err)
	return f
}

func TestPlanDashboard(t *testing.T) {
	f := dashboardFolder(t, map[string]string{
		"data/datasets.jsonl": call("issues", `{"a":"{{start}}"}`, `{"start":{"pattern":"^x$"}}`) + "\n" +
			`{"id":"tasks","data":{"source":{"kind":"store","path":"data/team/tasks"}}}` + "\n" +
			`{"id":"days","data":{"source":{"kind":"store","path":"data/users/me/habits/days"}}}` + "\n" +
			`{"id":"goal","data":{"source":{"kind":"store","path":"data/goals/q4/now"}}}`,
		"data/_private.jsonl": `{"id":"check","path":"data/users/` + ada + `/check","data":{"at":1}}` + "\n" + `{"id":"history-1","path":"data/users/` + ada + `/history-1","data":{"at":1}}`,
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Equal(t, ExportDashboard, s.Kind)
	require.Equal(t, []Connector{{Server: "Demo tracker", Tools: []string{"list_issues"}, State: ConnectorUnknown}}, s.Connectors)
	require.Equal(t, []string{"param-issues-start", "private-data-users-habits-days", "write-data-goals-q4", "write-data-team-tasks"}, decisionIDs(s))
	require.Contains(t, s.Decisions[0].Question, "^x$")
	names := []string{}
	for _, c := range s.Collections {
		names = append(names, c.Name)
	}
	require.ElementsMatch(t, []string{"data_goals_q4", "data_team_tasks", "habits_days"}, names, "what the type keeps for itself is no data of the page")
}

func TestFilesOfADashboard(t *testing.T) {
	f := dashboardFolder(t, map[string]string{"data/datasets.jsonl": call("issues", `{}`, `{}`),
		"data/dash.jsonl": `{"id":"settings","data":{"shared":{"Demo tracker":{"id":"` + ada + `","name":"Ada"}}}}`})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	files, notes, err := claude{}.Files(f, s)
	require.NoError(t, err)
	require.Empty(t, files, "half of the queries would be kept as the whole")
	require.Contains(t, strings.Join(notes, "\n"), "scan again")

	s.Connectors[0].State, s.Connectors[0].Source = ConnectorMatched, "demo-tracker"
	files, notes, err = claude{}.Files(f, s)
	require.NoError(t, err)
	require.Len(t, parsed(t, files["_dropshelf/queries.yaml"]), 1)
	require.Contains(t, strings.Join(notes, "\n"), "Ada", "whose access it ran with is not the same here")

	s = calling("list_issues")
	s.Kind = ExportDashboard
	s.Match(nil)
	require.NoError(t, s.Answer("connector-demo-tracker", AnswerRemove))
	files, _, err = claude{}.Files(f, s)
	require.NoError(t, err)
	require.Empty(t, files, "every query of it is left out")
}

const csvID = "0123456789abcdef0123456789abcdef"

func attached(id, asset, format string) string {
	return `{"id":"` + id + `","data":{"source":{"kind":"file","url":"/_blob/` + asset + `","name":"Sales 2026.csv","format":"` + format + `"}}}`
}

// A dashboard's attached file is a file of the drop, which every visitor reads as they read the page.
func TestFilesOfADashboardHoldItsAttachedFile(t *testing.T) {
	f := dashboardFolder(t, map[string]string{
		"artifact.json":       `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`,
		"assets/a.csv":        "team,n\nweb,1\n",
		"data/datasets.jsonl": attached("sales", csvID, "csv") + "\n" + call("issues", `{}`, `{}`),
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("team,n\nweb,1\n"))
	require.Equal(t, map[string]string{csvID: hex.EncodeToString(sum[:])}, s.Placed)
	files, notes, err := claude{}.Files(f, s)
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"data/sales.csv": []byte("team,n\nweb,1\n")}, files, "it does not wait for a connector")
	require.Contains(t, strings.Join(notes, "\n"), `sales: { file: 'data/sales.csv' }`)

	unasked, err := claude{}.Unasked(f, s, nil)
	require.NoError(t, err)
	require.Equal(t, []Unasked{{ID: "issues"}, {ID: "sales", File: "data/sales.csv", Upload: csvID, SHA256: hex.EncodeToString(sum[:])}}, unasked)
	unasked, err = claude{}.Unasked(f, s, []string{"issues", "sales"})
	require.NoError(t, err)
	require.Len(t, unasked, 1)
	require.Equal(t, "sales", unasked[0].Query)
}

func TestAnAttachedFileHasTheNameOfItsForm(t *testing.T) {
	for format, want := range map[string]string{"csv": "data/sales.csv", "tsv": "data/sales.tsv", "json": "data/sales.json", "text": "data/sales.txt", "": "data/sales.csv"} {
		f := dashboardFolder(t, map[string]string{
			"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a"}]}`, "assets/a": "x",
			"data/datasets.jsonl": attached("sales", csvID, format),
		})
		s, err := claude{}.Plan(f)
		require.NoError(t, err)
		files, _, err := claude{}.Files(f, s)
		require.NoError(t, err)
		require.Contains(t, files, want, format)
	}
}

func TestAnAttachedFileThatIsNotSavedIsSaid(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"not listed":   {"artifact.json": `{"source":"claude","type":"Data"}`},
		"not there":    {"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`},
		"another file": {"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv","sha256":"00"}]}`, "assets/a.csv": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			files["data/datasets.jsonl"] = attached("sales", csvID, "csv")
			f := dashboardFolder(t, files)
			s, err := claude{}.Plan(f)
			require.NoError(t, err)
			made, notes, err := claude{}.Files(f, s)
			require.NoError(t, err)
			require.Empty(t, made)
			require.Empty(t, s.Placed, "what is not there goes nowhere with the push")
			require.Contains(t, strings.Join(notes, "\n"), csvID)
			require.Contains(t, strings.Join(notes, "\n"), "scan again")
		})
	}
}

func TestFilesOfADashboardSayItHasALook(t *testing.T) {
	for look, says := range map[string]bool{`{"light":{"ground":"#ffffff"}}`: true, `{"tweaks":{"size":"large"}}`: true, `{}`: false} {
		f := dashboardFolder(t, map[string]string{"data/dash.jsonl": `{"id":"look","data":` + look + `}`})
		s, err := claude{}.Plan(f)
		require.NoError(t, err)
		_, notes, err := claude{}.Files(f, s)
		require.NoError(t, err)
		require.Equal(t, says, strings.Contains(strings.Join(notes, "\n"), "window.DASH_CONFIG as look"), look)
		require.Equal(t, strings.Contains(look, "tweaks"), strings.Contains(strings.Join(notes, "\n"), "by hand"), look)
	}
}

// An id is a file's name, so one that is more than a name writes nothing.
func TestAnAttachedFileOfAnOddNameIsSaid(t *testing.T) {
	for _, id := range []string{"../../evil", "..", "a/b", "q.1"} {
		f := dashboardFolder(t, map[string]string{
			"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
			"data/datasets.jsonl": attached(id, csvID, "csv"),
		})
		s, err := claude{}.Plan(f)
		require.NoError(t, err)
		files, notes, err := claude{}.Files(f, s)
		require.NoError(t, err)
		require.Empty(t, files, id)
		require.Contains(t, strings.Join(notes, "\n"), "its name cannot be a file's", id)
	}
}

func TestAttachedFilesWhoseNamesDifferInCaseOnlyAreSaid(t *testing.T) {
	f := dashboardFolder(t, map[string]string{
		"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
		"data/datasets.jsonl": attached("Sales", csvID, "csv") + "\n" + attached("sales", csvID, "csv"),
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	files, notes, err := claude{}.Files(f, s)
	require.NoError(t, err)
	require.Len(t, files, 1, "some disks take them for one file")
	require.Contains(t, strings.Join(notes, "\n"), "only in case")
}

// The owner chose a query in its place, so its rows do not come back as a file everyone reads.
func TestAnAttachedFileWithAQueryInItsPlaceIsNotWritten(t *testing.T) {
	f := dashboardFolder(t, map[string]string{
		"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
		"data/datasets.jsonl": attached("Sales-26", csvID, "csv"), "drop/_dropshelf/queries.yaml": "queries:\n  sales_26: { source: s, sql: SELECT 1 }\n",
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Contains(t, s.Placed, csvID, "nor is it uploaded, which everyone could read as well")
	files, notes, err := claude{}.Files(f, s)
	require.NoError(t, err)
	require.Empty(t, files)
	require.Contains(t, strings.Join(notes, "\n"), "the query sales_26")
}

// A query that a scan wrote is no one's choice, and one for another dataset stands for that one.
func TestAnAttachedFileWithAnotherQueryOfItsNameIsWritten(t *testing.T) {
	made := "queries:\n  sales: { source: s, tool: t }\n"
	call := `{"id":"Sales","data":{"source":{"kind":"call","connector":"c","tool":"t","args":{}}}}`
	for name, c := range map[string]struct {
		sets    string
		written map[string]string
	}{
		"a scan's own":         {attached("sales", csvID, "csv"), map[string]string{queriesFile: Digest([]byte(made))}},
		"of another dataset's": {call + "\n" + attached("sales", csvID, "csv"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := dashboardFolder(t, map[string]string{
				"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
				"data/datasets.jsonl": c.sets, "drop/" + queriesFile: made,
			})
			s, err := claude{}.Plan(f)
			require.NoError(t, err)
			s.Written = c.written
			files, _, err := claude{}.Files(f, s)
			require.NoError(t, err)
			require.Contains(t, files, "data/sales.csv")
		})
	}
}

func TestNewsOfAnAttachedFile(t *testing.T) {
	saved := func(more map[string]string) *Folder {
		files := map[string]string{
			"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
			"data/datasets.jsonl": attached("sales", csvID, "csv"), "data/data/team/notes.jsonl": `{"id":"n","data":{"text":"x"}}`,
		}
		for k, v := range more {
			files[k] = v
		}
		return dashboardFolder(t, files)
	}
	s, err := claude{}.Plan(saved(nil))
	require.NoError(t, err)
	for name, c := range map[string]struct {
		more map[string]string
		news bool
	}{
		"the same":                 {nil, false},
		"other rows":               {map[string]string{"assets/a.csv": "y"}, true},
		"a document that links it": {map[string]string{"data/data/team/notes.jsonl": `{"id":"n","data":{"text":"/_blob/` + csvID + `"}}`}, true},
	} {
		news, err := News(claude{}, saved(c.more), s)
		require.NoError(t, err)
		require.Equal(t, c.news, news != "", "%s: %s", name, news)
	}
}

// An upload that the page shows too has to be one here as well.
func TestAnAttachedFileThatThePageLinksToIsAnUploadToo(t *testing.T) {
	f := dashboardFolder(t, map[string]string{
		"artifact.json": `{"source":"claude","type":"Data","assets":[{"id":"` + csvID + `","file":"assets/a.csv"}]}`, "assets/a.csv": "x",
		"data/datasets.jsonl": attached("sales", csvID, "csv"), "files/index.html": `<a href="/_blob/` + csvID + `">All rows</a>`,
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Empty(t, s.Placed)
	files, _, err := claude{}.Files(f, s)
	require.NoError(t, err)
	require.Contains(t, files, "data/sales.csv", "the page reads it as data all the same")
}

// One query a deploy refuses is a push refused, so what it would refuse is left out alone, and said.
func TestQueriesLeavesOutWhatADeployRefuses(t *testing.T) {
	deep := strings.Repeat(`[`, 40) + strings.Repeat(`]`, 40)
	got, notes := dashboardOf(t, strings.Join([]string{
		call("fine", `{"a":1}`, `{}`),
		`{"id":"notool","data":{"source":{"kind":"call","connector":"Demo tracker"}}}`,
		call("deep", `{"a":`+deep+`}`, `{}`), call("huge", `{"a":"`+strings.Repeat("x", 70<<10)+`"}`, `{}`),
		call("name", `{"`+strings.Repeat("n", 1100)+`":1}`, `{}`), call("inner", `{"a":{"`+strings.Repeat("n", 1100)+`":1}}`, `{}`),
		call("number", `{"a":1e999}`, `{}`),
	}, "\n"), "").queries(tracker)
	require.Len(t, parsed(t, got), 1)
	for _, left := range []string{"notool", "deep", "huge", "name", "inner", "number"} {
		require.Contains(t, noteText(notes), left+" : left out")
	}
}

func TestQueriesAreAtMostWhatADropHolds(t *testing.T) {
	var many, big []string
	for i := range 103 {
		many = append(many, call(fmt.Sprintf("q%03d", i), `{}`, `{}`))
	}
	for i := range 9 {
		big = append(big, call(fmt.Sprintf("q%03d", i), `{"a":"`+strings.Repeat("x", 40<<10)+`"}`, `{}`))
	}
	got, notes := dashboardOf(t, strings.Join(many, "\n"), "").queries(tracker)
	require.Len(t, parsed(t, got), 100)
	require.Len(t, notes, 3)
	got, notes = dashboardOf(t, strings.Join(big, "\n"), "").queries(tracker)
	require.Len(t, parsed(t, got), 6)
	require.Len(t, notes, 3)
}

func TestQueriesWritesOddCharactersAndNames(t *testing.T) {
	got, _ := dashboardOf(t, call("a", `{"x":"a\u007fb\u0080c\u0085d\ufffee\ud83d\ude00","v":"{{null}}","w":"{{y}}"}`, `{"y":{"enum":["p\u007f","\u0085"]}}`), "").queries(tracker)
	q := parsed(t, got)["a"]
	require.JSONEq(t, `{"x":"a\u007fb\u0080c\u0085d\ufffee\ud83d\ude00","v":"{{null}}","w":"{{y}}"}`, string(q.Args))
	require.Equal(t, []string{"p\u007f", "\u0085"}, q.Params[1].Values)
}

// declaredDashboard is a dashboard with what the type declares for every one of them.
func declaredDashboard(t *testing.T, more map[string]string) *Folder {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "dashboard", "artifact.json"))
	require.NoError(t, err)
	files := map[string]string{"artifact.json": string(b)}
	for name, text := range more {
		files[name] = text
	}
	return dashboardFolder(t, files)
}

// Every dashboard declares what Claude's own frame around it does. That is no feature of this page.
func TestPlanDashboardAsksNothingOfWhatEveryOneDeclares(t *testing.T) {
	s, err := claude{}.Plan(declaredDashboard(t, map[string]string{
		"data/datasets.jsonl":            call("issues", `{}`, `{}`),
		"data/versions.jsonl":            `{"id":"v1","data":{"at":1}}`,
		"data/version-docs.jsonl":        `{"id":"v1-a","data":{"at":1}}`,
		"data/drafts/shared/files.jsonl": `{"id":"index.html","data":{"text":"x"}}`,
		"data/shared-results.jsonl":      `{"id":"org","data":{"at":1}}`,
	}))
	require.NoError(t, err)
	require.Empty(t, decisionIDs(s))
	require.Empty(t, s.Collections)
}

func TestPlanDashboardAsksWhatThePageUses(t *testing.T) {
	s, err := claude{}.Plan(declaredDashboard(t, map[string]string{
		"data/datasets.jsonl": `{"id":"tasks","data":{"source":{"kind":"store","path":"data/team/tasks"}}}`,
		"files/a.js":          useDB + "db.doc('data/users/me/filter').set({v: 1}); const room = await claude.use('room'); room.join();",
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"capability-room", "private-data-users", "write-data-team-tasks"}, decisionIDs(s))
}

// What cannot be read in the code could be about any collection, so nothing goes unasked for it.
func TestPlanDashboardAsksWhenItCannotTell(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "dashboard", "artifact.json"))
	require.NoError(t, err)
	restricted := strings.Replace(string(b), `{"path": "versions", "read": "admin"}`, `{"path": "versions", "read": "admin"}, {"path": "salaries", "read": "admin"}`, 1)
	store := func(path string) string {
		return `{"id":"notes","data":{"source":{"kind":"store","path":"` + path + `"}}}`
	}
	for name, c := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"a rule someone added":            {map[string]string{"artifact.json": restricted, "files/a.js": useDB + "db.collection(t).get()"}, []string{"private-data-users", "read-salaries"}},
		"a rule, and a page that is read": {map[string]string{"artifact.json": restricted}, []string{"read-salaries"}},
		"a path made by a helper":         {map[string]string{"files/a.js": useDB + "const own = (p) => db.doc(p); own('data/users/' + me + '/notes').set({a: 1})"}, []string{"private-data-users"}},
		"rows at a made-up person":        {map[string]string{"data/datasets.jsonl": store("data/users/{{me}}/notes")}, []string{"private-data-users"}},
		"rows at a person, and no rules": {map[string]string{
			"artifact.json": `{"source":"claude","type":"Data"}`, "data/datasets.jsonl": store("data/users/{{me}}/notes"),
		}, []string{"private-data-users"}},
		"a person handed on":         {map[string]string{"files/a.js": "const user = claude.use('user'); show(user)"}, []string{}},
		"a place that is everyone's": {map[string]string{"files/a.js": useDB + "db.collection('data/boards/' + id + '/cards').get(); db.collection('data/team/x').where('a', op, 1).get()"}, []string{}},
		"rows at each person":        {map[string]string{"data/datasets.jsonl": store("data/users/{self}/notes")}, []string{"private-data-users"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := claude{}.Plan(declaredDashboard(t, c.files))
			require.NoError(t, err)
			require.Equal(t, c.want, decisionIDs(s))
		})
	}
}

// A page can have a collection of a name that the type uses for itself.
func TestPlanDashboardMovesACollectionThePageNames(t *testing.T) {
	f := declaredDashboard(t, map[string]string{
		"files/a.js": useDB + "db.collection('drafts').onSnapshot(f)", "data/drafts.jsonl": `{"id":"a","data":{"x":1}}`, "data/versions.jsonl": `{"id":"v","data":{"x":1}}`,
	})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	sets, err := claude{}.Documents(f, s)
	require.NoError(t, err)
	require.Len(t, sets, 1)
	require.Equal(t, "drafts", sets[0].Collection.Name)
}

// A rule for rows below data is the page's own, whether or not its code can be read.
func TestPlanDashboardKeepsItsOwnRules(t *testing.T) {
	f := dashboardFolder(t, map[string]string{"artifact.json": `{"source":"claude","type":"Data","capabilities":{"db":{"rules":[{"path":"","write":"admin"},{"path":"data/pay","read":"admin"},{"path":"versions","read":"admin"}]}}}`})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Equal(t, []string{"rule-data-pay"}, decisionIDs(s))
}

func TestPlanDashboardWithOddRows(t *testing.T) {
	store := func(id, path string) string {
		return `{"id":"` + id + `","data":{"source":{"kind":"store"` + path + `}}}`
	}
	f := dashboardFolder(t, map[string]string{"data/datasets.jsonl": strings.Join([]string{
		store("a", ""), store("b", `,"path":"/data/team/tasks"`), store("c", `,"path":"data/{{team}}/tasks"`), store("d", `,"path":"data"`), store("e", `,"path":"data/team/tasks"`),
	}, "\n")})
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Len(t, s.Collections, 1)
	_, notes, err := claude{}.Files(f, s)
	require.NoError(t, err)
	for _, id := range []string{"a", "b", "c", "d"} {
		require.Contains(t, strings.Join(notes, "\n"), "query "+id+": it is rows people save, in a place this cannot read")
	}
}

func TestAQueryWithAnotherNameIsSaid(t *testing.T) {
	d := dashboardOf(t, call("open-issues", "{}", "{}")+"\n"+call("plain", "{}", "{}"), "")
	_, notes := d.queries(tracker)
	require.Len(t, notes, 1)
	require.Equal(t, "open-issues", notes[0].dataset)
	require.Contains(t, notes[0].msg, "open_issues")
}
