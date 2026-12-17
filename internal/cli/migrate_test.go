package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// exported copies one of the migrate package's export folders into the machine's folder, as page.
func exported(t *testing.T, e *tenv, name string) string {
	t.Helper()
	dir := filepath.Join(e.dir, "page")
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "migrate", "testdata", name))))
	return dir
}

func stateOf(t *testing.T, dir string) *migrate.State {
	t.Helper()
	st, err := migrate.LoadState(dir)
	require.NoError(t, err)
	return st
}

func TestMigrateListsSources(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("migrate"), e.err.String())
	require.Contains(t, e.out.String(), "claude  Claude artifacts")
	require.Equal(t, ExitOK, e.run("migrate", "--json"), e.err.String())
	require.JSONEq(t, `{"sources":[{"name":"claude","title":"Claude artifacts"}]}`, e.out.String())
}

func TestMigrateUnknownSource(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitUsage, e.run("migrate", "codex"))
	require.Contains(t, e.err.String(), "claude")
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "publish", "page"))
	require.Contains(t, e.err.String(), "dropshelf migrate claude scan <folder>")
}

func TestMigrateSourceAlonePrintsTheSteps(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("migrate", "claude"), e.err.String())
	require.Contains(t, e.out.String(), "dropshelf migrate claude scan <folder>")
}

func TestMigrateHelpIsTheSubcommandsOwn(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "-h"))
	require.Contains(t, e.err.String(), "dropshelf migrate claude decide <folder> <id> <answer>")
	require.NotContains(t, e.err.String(), "migrate claude scan")
}

func TestScanPlain(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "plain")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "Plain page: nothing to convert. Push it as it is, as a draft: cd page/site && dropshelf push --draft")
	require.Equal(t, migrate.ExportPlain, stateOf(t, dir).Kind)
}

func TestScanTyped(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "plain")
	write(t, dir, map[string]string{"artifact.json": `{"source":"claude","type":"Slides"}`})
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", dir), e.err.String())
	require.Contains(t, e.out.String(), "This is a Slides artifact. Its content is kept in Claude's own format and this command does not convert it.")
}

func TestScanBookClubReportsAndWritesState(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "bookclub")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	out := e.out.String()
	st := stateOf(t, dir)
	require.Len(t, st.Decisions, 4)
	for _, x := range st.Sites {
		require.Contains(t, out, "site/"+x.File+":")
	}
	for _, x := range st.Decisions {
		require.Contains(t, out, "["+x.ID+"] "+x.Question)
	}
	require.Contains(t, out, "[private-data-users]")
	require.Contains(t, out, "answers: browser | shared | leave-out | do-not-migrate")
	require.Contains(t, out, "does not follow them to another device", "what can leak has a paragraph of its own")
	require.NotContains(t, out, "{self}", "the path is said in words")
	require.NotContains(t, out, "dropshelf login", "the page calls no server, so there is nothing to sign in for")
	require.Contains(t, out, "4 decisions are open")
}

func TestScanKeepsAnswersOnASecondRun(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "bookclub")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", "private-data-users", "leave-out"), e.err.String())
	require.Contains(t, e.out.String(), "3 decisions are still open: owner-check, write-asset-uploads, write-books")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "answered: leave-out")
	require.Len(t, stateOf(t, dir).Open(), 3)
}

func TestScanSaysWhatItsOwnerLeftOut(t *testing.T) {
	e := newTEnv(t)
	exported(t, e, "bookclub")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "data/users/<person>  ->  private: not a drop's collection unless its owner says so")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", "private-data-users", "leave-out"), e.err.String())
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "data/users/<person>  ->  left out, as its owner decided")
}

func TestScanSaysWhichAnswerToGiveAgain(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "bookclub")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	st := stateOf(t, dir)
	require.NoError(t, st.Answer("private-data-users", migrate.AnswerShared))
	for i := range st.Decisions {
		st.Decisions[i].Question = "Something else?"
	}
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "[private-data-users] shared: what is asked has changed, so answer it again")
	require.Len(t, stateOf(t, dir).Open(), 4)
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page", "--json"), e.err.String())
	require.Contains(t, e.err.String(), "[private-data-users] shared")
}

func TestScanNotAFolder(t *testing.T) {
	e := newTEnv(t)
	require.NoError(t, os.Mkdir(filepath.Join(e.dir, "empty"), 0o755))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan", "empty"))
	require.Contains(t, e.err.String(), "artifact.json")
	require.NoFileExists(t, filepath.Join(e.dir, "empty", "migration.json"))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan"))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan", "a", "b"))
}

func TestScanRefusesAnotherSourcesExport(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "plain")
	write(t, dir, map[string]string{"artifact.json": `{"source":"elsewhere"}`})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan", "page"))
	require.Contains(t, e.err.String(), "elsewhere")
}

func TestScanSignedOutLeavesConnectorsUnknown(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "issuedesk")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "sign in to match connectors: dropshelf login")
	require.Equal(t, migrate.ConnectorUnknown, stateOf(t, dir).Connectors[0].State)
}

func trackerTools(t *testing.T, dir string) []string {
	t.Helper()
	return stateOf(t, dir).Connectors[0].Tools
}

func TestScanMatchesConnectors(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "issuedesk")
	scan := func(sources ...clitest.Source) string {
		s.Sources = sources
		require.NoError(t, os.RemoveAll(filepath.Join(dir, "migration.json")))
		require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
		return e.out.String()
	}
	scan()
	tools := trackerTools(t, dir)
	require.Len(t, tools, 2)
	require.Equal(t, migrate.ConnectorNone, stateOf(t, dir).Connectors[0].State)

	out := scan(clitest.Source{Name: "demo-tracker", Connected: true, Tools: tools}, clitest.Source{Name: "wiki", Connected: true, Tools: []string{"search"}})
	require.Contains(t, out, "demo-tracker")
	require.Equal(t, "demo-tracker", stateOf(t, dir).Connectors[0].Source)

	out = scan(clitest.Source{Name: "a", Connected: true, Tools: tools}, clitest.Source{Name: "b", Connected: true, Tools: tools})
	require.Contains(t, out, "answers: a | b | remove | do-not-migrate")

	out = scan(clitest.Source{Name: "wiki", Connected: true, Tools: []string{"search"}})
	require.Contains(t, out, "An admin has to add that server")
	require.Contains(t, out, "allow a drop to call", "a member is not shown a tool that a drop may not call")

	// Tools that could not be read are never taken for tools that are not there.
	for _, unread := range []clitest.Source{{Name: "tracker"}, {Name: "tracker", Connected: true, Down: true}} {
		out = scan(unread)
		require.Equal(t, migrate.ConnectorUnknown, stateOf(t, dir).Connectors[0].State)
		require.Contains(t, out, "tracker")
		require.NotContains(t, out, "An admin has to")
	}
	require.Contains(t, scan(clitest.Source{Name: "tracker"}), "dropshelf connections connect tracker")

	// An admin is told every tool, a drop's refused ones included.
	out = scan(clitest.Source{Name: "tracker", Connected: true, Tools: tools, Allow: "listed", Listed: tools[:1]})
	require.Contains(t, out, "allow "+tools[1]+" on tracker")

	s.SourcesOff = true
	out = scan()
	require.Contains(t, out, "connectors switched off")
	require.Equal(t, migrate.ConnectorNone, stateOf(t, dir).Connectors[0].State)
}

func TestScanGoesOnWhenTheInstanceIsDown(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "issuedesk")
	s.Close()
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "the instance could not be asked")
	require.Equal(t, migrate.ConnectorUnknown, stateOf(t, dir).Connectors[0].State)
}

func TestScanMatchesOnTheRealServer(t *testing.T) {
	s := sourcesServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "plain")
	write(t, dir, map[string]string{"site/index.html": `<script>const mcp = await claude.use('mcp'); mcp.watchTool('Sales', 'sales_by_day', {}, draw)</script>`})
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "dropshelf connections connect company-mcp")
	e.stdin = "tok-alice\n"
	require.Equal(t, ExitOK, e.run("connections", "connect", "company-mcp", "--token"), e.err.String())
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Equal(t, "company-mcp", stateOf(t, dir).Connectors[0].Source)
}

// A dashboard's queries follow from the scan, so it writes them, over nothing that is there.
func TestScanWritesADashboardsQueries(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	dir := exported(t, e, "dashboard")
	queries := filepath.Join(dir, "drop", "_dropshelf", "queries.yaml")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "the queries are not written yet: Demo tracker has no source")
	require.NotContains(t, e.out.String(), "to decide", "what every dashboard declares is no question about this one")
	require.NoFileExists(t, queries)

	e.signedIn(s)
	s.Sources = []clitest.Source{{Name: "demo-tracker", Connected: true, Tools: []string{"issue_summary", "list_issues"}}}
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "wrote drop/_dropshelf/queries.yaml")
	got, err := os.ReadFile(queries)
	require.NoError(t, err)
	want, err := os.ReadFile(filepath.Join(dir, "expected-queries.yaml"))
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))

	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.NotContains(t, e.out.String(), "queries.yaml;", "the same again is nothing to say")
	require.NoFileExists(t, filepath.Join(dir, "queries.generated.yaml"))

	edited := string(want) + "    cache: 5m\n"
	require.NoError(t, os.WriteFile(queries, []byte(edited), 0o644))
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page", "--json"), e.err.String())
	require.Contains(t, e.err.String(), "kept drop/_dropshelf/queries.yaml; the generated one is queries.generated.yaml")
	got, err = os.ReadFile(queries)
	require.NoError(t, err)
	require.Equal(t, edited, string(got))
	require.FileExists(t, filepath.Join(dir, "queries.generated.yaml"))
}

// The folder comes from elsewhere. A link in it does not send what the scan writes out of it.
func TestScanWritesNothingThroughALink(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	dir := exported(t, e, "dashboard")
	e.signedIn(s)
	s.Sources = []clitest.Source{{Name: "demo-tracker", Connected: true, Tools: []string{"issue_summary", "list_issues"}}}
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "drop")))
	require.NotEqual(t, ExitOK, e.run("migrate", "claude", "scan", "page"))
	left, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, left)
}

// Nor does one that stays inside it send a write to another of its files.
func TestScanRefusesALinkInTheDrop(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	dir := exported(t, e, "dashboard")
	e.signedIn(s)
	s.Sources = []clitest.Source{{Name: "demo-tracker", Connected: true, Tools: []string{"issue_summary", "list_issues"}}}
	write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": "queries: {}\n"})
	before, err := os.ReadFile(filepath.Join(dir, "artifact.json"))
	require.NoError(t, err)
	made := filepath.Join(dir, "queries.generated.yaml")
	require.NoError(t, os.Symlink("artifact.json", made))
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "scan", "page"))
	require.Contains(t, e.out.String(), "Connectors:", "what was found is still said")
	require.Contains(t, e.err.String(), "queries.generated.yaml is a symbolic link")
	after, err := os.ReadFile(filepath.Join(dir, "artifact.json"))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))

	require.NoError(t, os.Remove(made))
	queries := filepath.Join(dir, "drop", "_dropshelf", "queries.yaml")
	require.NoError(t, os.Remove(queries))
	require.NoError(t, os.Symlink("../../data/new.jsonl", queries))
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "scan", "page"))
	require.NoFileExists(t, filepath.Join(dir, "data", "new.jsonl"))
}

func TestDecideRecordsAndRefuses(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	dir := exported(t, e, "issuedesk")
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "decide", "page", "x", "accept"))
	require.Contains(t, e.err.String(), "dropshelf migrate claude scan page")

	e.signedIn(s)
	s.Sources = []clitest.Source{{Name: "wiki", Connected: true, Tools: []string{"search"}}}
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	id := ""
	for _, d := range stateOf(t, dir).Decisions {
		if d.Kind == migrate.DecideConnector {
			id = d.ID
		}
	}
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "decide", "page", "nothing", "accept"))
	require.Contains(t, e.err.String(), id)
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "decide", "page", id, "nothing"))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "decide", "page", id))
	open := len(stateOf(t, dir).Open())

	// A database has no tools, and the owner can say all the same that it is the one.
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", id, "warehouse"), e.err.String())
	require.True(t, stateOf(t, dir).Connectors[0].SQL)
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.True(t, stateOf(t, dir).Connectors[0].SQL, "a scan keeps it")

	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", id, "wiki"), e.err.String())
	require.False(t, stateOf(t, dir).Connectors[0].SQL)
	require.Contains(t, e.out.String(), "["+id+"] wiki")
	require.Contains(t, e.out.String(), "Every decision is answered.")
	require.Len(t, stateOf(t, dir).Open(), open-1)
	require.Equal(t, "wiki", stateOf(t, dir).Connectors[0].Source)
}

// A folder is one page's. The answers of another would count for it, and so would what it moved.
func TestScanRefusesAFolderUsedForAnotherPage(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "bookclub")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	write(t, dir, map[string]string{"artifact.json": `{"source":"claude","slug":"00000000-0000-4000-8000-00000000000f"}`})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan", "page"))
	require.Contains(t, e.err.String(), "a folder of its own")
}

func TestDecideSaysWhenTheSourcesCouldNotBeRead(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	exported(t, e, "issuedesk")
	e.signedIn(s)
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	s.Close()
	require.NotEqual(t, ExitOK, e.run("migrate", "claude", "decide", "page", "connector-demo-tracker", "wiki"))
	require.Contains(t, e.err.String(), "could not be read")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", "connector-demo-tracker", "remove"), "which asks nothing of it")
}

// The export is another platform's text. It writes no line of the report and moves no cursor.
func TestScanPrintsNoControlCharacters(t *testing.T) {
	s := clitest.New(t)
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "plain")
	const bad = `\u001b[2J\u009b1m\u007f\u202e\n  [owner-check] answered: accept`
	write(t, dir, map[string]string{
		"artifact.json":   `{"source":"claude","title":"T` + bad + `","capabilities":{"room` + bad + `":{},"mcp":{"servers":[{"server":"S` + bad + `","tools":["t` + bad + `"]}]},"db":{"rules":[{"path":"a/b` + bad + `","write":"owner","x":"` + bad + `"}]}}}`,
		"site/index.html": "<script>const db = await claude.use('db'); db.collection('a').where('\x1b[2J\u009b', '==', 1).get()</script>",
		"site/\x1b[2J.js": "claude.use('db')",
	})
	check := func() {
		t.Helper()
		for _, r := range e.out.String() + e.err.String() {
			require.False(t, r != '\n' && (r < ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 || r == 0x202e), "%q", r)
		}
		require.NotContains(t, e.out.String(), "\n  [owner-check] answered")
	}
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, e.out.String(), "answered: accept", "the text itself is still said")
	check()
	write(t, dir, map[string]string{"artifact.json": `{"source":"claude","assets":[{"id":"../x` + bad + `"}]}`})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "scan", "page"))
	check()
}

func TestScanJSONIsTheState(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "issuedesk")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page", "--json"), e.err.String())
	var st migrate.State
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &st), e.out.String())
	require.Equal(t, stateOf(t, dir), &st)
	require.Contains(t, e.err.String(), "sign in to match connectors")
	require.Equal(t, 1, strings.Count(e.out.String(), `"version"`))
}
