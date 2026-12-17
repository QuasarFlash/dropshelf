package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
	srvconfig "github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf migrate claude check, on the book club as it is once it was converted, pushed and moved.

// convertedClub is the book club's page, rewritten to this platform.
func convertedClub(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../migrate/testdata/converted/bookclub.html")
	require.NoError(t, err)
	return string(b)
}

// movedClub is a migration of the book club that is ready to publish.
func movedClub(t *testing.T) (*tenv, string) {
	t.Helper()
	s := newRealServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "bookclub")
	decided(t, e)
	write(t, dir, map[string]string{"drop/index.html": convertedClub(t)})
	pushDraft(t, e, dir, "club")
	data(t, e)
	return e, dir
}

type checked struct {
	OK       bool
	Failures []struct {
		Check, File, Message string
		Line                 int
	}
}

// failures are the checks that fail, and what the person reads.
func failures(t *testing.T, e *tenv) (checked, string) {
	t.Helper()
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "check", "page", "--json"), e.out.String())
	var doc struct{ Error struct{ Details checked } }
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &doc), e.out.String())
	require.False(t, doc.Error.Details.OK)
	require.NotEmpty(t, doc.Error.Details.Failures, e.out.String())
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "check", "page"))
	return doc.Error.Details, e.err.String()
}

func only(t *testing.T, e *tenv, check string) string {
	t.Helper()
	got, said := failures(t, e)
	require.Len(t, got.Failures, 1, said)
	require.Equal(t, check, got.Failures[0].Check)
	return said
}

func passes(t *testing.T, e *tenv) string {
	t.Helper()
	require.Equal(t, ExitOK, e.run("migrate", "claude", "check", "page"), e.err.String())
	return e.out.String()
}

func TestCheckPasses(t *testing.T) {
	e, _ := movedClub(t)
	out := passes(t, e)
	require.Contains(t, out, "v1--club.")
	require.Contains(t, out, "runs no JavaScript")
	require.Contains(t, out, "dropshelf publish")
}

func TestCheckFindsALeftoverCall(t *testing.T) {
	e, dir := movedClub(t)
	write(t, dir, map[string]string{"drop/js/votes.js": "const x = 1;\nclaude.use('db').then(d => d.collection('votes'));\n"})
	got, said := failures(t, e)
	require.Equal(t, "calls", got.Failures[0].Check)
	require.Equal(t, "drop/js/votes.js", got.Failures[0].File)
	require.Equal(t, 2, got.Failures[0].Line)
	require.Contains(t, said, "drop/js/votes.js:2")
	for _, f := range got.Failures {
		require.Equal(t, "calls", f.Check)
	}
}

func TestCheckIgnoresTheWordInAComment(t *testing.T) {
	e, dir := movedClub(t)
	page := strings.Replace(convertedClub(t), "const me = ", "// moved from claude.use('db')\n  const me = ", 1)
	write(t, dir, map[string]string{"drop/index.html": page})
	require.Contains(t, only(t, e, "pushed"), "dropshelf push")
	pushAgain(t, e, dir)
	require.Contains(t, passes(t, e), "v2--club.")
}

func pushAgain(t *testing.T, e *tenv, dir string) {
	t.Helper()
	was := e.dir
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("push", "--note", "Again"), e.err.String())
	e.dir = was
}

func TestCheckFindsABlobPath(t *testing.T) {
	e, dir := movedClub(t)
	write(t, dir, map[string]string{"drop/a.css": "b {\n background: url(/_blob/abc) }"})
	require.Contains(t, only(t, e, "blob"), "drop/a.css:2")
}

// A page that could not be read whole is settled once it asks the platform for nothing.
func TestCheckHoldsWhatCouldNotBeRead(t *testing.T) {
	e, dir := movedClub(t)
	st := stateOf(t, dir)
	st.Sites = append(st.Sites, migrate.CallSite{File: "index.html", Line: 3, Call: "claude.use(name)", Kind: migrate.KindUnresolved})
	require.NoError(t, st.Save(dir))
	passes(t, e)
	write(t, dir, map[string]string{"drop/a.js": "claude.use('db')"})
	got, said := failures(t, e)
	require.Equal(t, "unresolved", got.Failures[len(got.Failures)-1].Check)
	require.Contains(t, said, "claude.use(name)")
}

func TestCheckNeedsTheCollectionShared(t *testing.T) {
	e, dir := movedClub(t)
	st := stateOf(t, dir)
	for i := range st.Collections {
		st.Collections[i].Share = st.Collections[i].Name != "books"
	}
	require.NoError(t, st.Save(dir))
	// The private notes are to be shared too in this state, and stay in the browser by its decision.
	require.Contains(t, only(t, e, "shared"), "dropshelf db share votes -d club")
	require.Equal(t, ExitOK, e.run("db", "share", "votes", "-d", "club"), e.err.String())
	passes(t, e)
}

func TestCheckNeedsEveryAnswer(t *testing.T) {
	e, dir := movedClub(t)
	st := stateOf(t, dir)
	st.Decisions[0].Answer, st.Decisions[1].Answer = "", migrate.AnswerNo
	require.NoError(t, st.Save(dir))
	got, said := failures(t, e)
	require.Len(t, got.Failures, 2, said)
	for i, f := range got.Failures {
		require.Equal(t, "decisions", f.Check)
		require.Contains(t, f.Message, st.Decisions[i].ID)
	}
}

func TestCheckNeedsTheDataImported(t *testing.T) {
	s := newRealServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "bookclub")
	decided(t, e)
	write(t, dir, map[string]string{"drop/index.html": convertedClub(t)})
	pushDraft(t, e, dir, "club")
	got, said := failures(t, e)
	for _, f := range got.Failures {
		require.Equal(t, "data", f.Check)
	}
	require.Len(t, got.Failures, 3, said)
	require.Contains(t, said, "1 upload is not moved")
	require.Contains(t, said, "books: 4 documents are not moved")
	require.Contains(t, said, "votes: 1 document is not moved")
	require.Contains(t, said, "dropshelf migrate claude data page")
	require.NotContains(t, said, "private: ")

	data(t, e)
	passes(t, e)
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfAda + voteOfBo})
	require.Contains(t, only(t, e, "data"), "votes: 1 document is not moved")
}

// What the move left behind, and said so, does not hold the page back for ever.
func TestCheckTakesWhatTheMoveLeftBehind(t *testing.T) {
	e, dir := movedClub(t)
	write(t, dir, map[string]string{"data/books.jsonl": `{"id":"a:b","data":{}}` + "\n" + `{"id":"fine","data":{}}` + "\n"})
	require.Contains(t, only(t, e, "data"), "books: 2 documents are not moved")
	data(t, e)
	require.Contains(t, passes(t, e), "books: 1 document was left behind")
}

func TestCheckReportsEveryFailureAtOnce(t *testing.T) {
	e, dir := movedClub(t)
	st := stateOf(t, dir)
	st.Decisions[0].Answer = ""
	st.Imported = nil
	require.NoError(t, st.Save(dir))
	write(t, dir, map[string]string{"drop/a.css": "b { background: url(/_blob/abc) }"})
	got, said := failures(t, e)
	var names []string
	for _, f := range got.Failures {
		names = append(names, f.Check)
	}
	require.Equal(t, []string{"blob", "decisions", "data", "data"}, names, said)
	require.Contains(t, said, "4 things")
}

func TestCheckJSON(t *testing.T) {
	e, _ := movedClub(t)
	require.Equal(t, ExitOK, e.run("migrate", "claude", "check", "page", "--json"), e.err.String())
	var doc struct {
		checked
		Preview string
	}
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &doc), e.out.String())
	require.True(t, doc.OK)
	require.NotNil(t, doc.Failures)
	require.Empty(t, doc.Failures)
	require.Contains(t, doc.Preview, "v1--club.")
}

func TestCheckWithoutAScan(t *testing.T) {
	e := newTEnv(t)
	dir := exported(t, e, "bookclub")
	require.Contains(t, only(t, e, "scan"), "dropshelf migrate claude scan page")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	got, said := failures(t, e)
	require.Equal(t, "scan", got.Failures[0].Check)
	require.Contains(t, said, "there is no drop/ folder")
	require.NoDirExists(t, filepath.Join(dir, "drop"))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "check"))
}

func TestCheckWithoutASignIn(t *testing.T) {
	_, dir := movedClub(t)
	out := newTEnv(t)
	require.NoError(t, os.CopyFS(filepath.Join(out.dir, "page"), os.DirFS(dir)))
	require.Contains(t, only(t, out, "shared"), "was not checked")
}

func TestCheckLeavesAPlainPageAlone(t *testing.T) {
	e := newTEnv(t)
	exported(t, e, "plain")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	require.Contains(t, passes(t, e), "nothing to check")
}

// desk is the issue desk, whose connector the instance's source demo-tracker answers for.
func desk(t *testing.T) (*tenv, string) {
	t.Helper()
	s := clitest.New(t)
	s.AddDrop("desk", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "issuedesk")
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	st := stateOf(t, dir)
	st.Connectors[0].State, st.Connectors[0].Source = migrate.ConnectorMatched, "demo-tracker"
	st.Decisions = nil
	require.NoError(t, st.Save(dir))
	write(t, dir, map[string]string{"drop/index.html": "<h1>Issue desk</h1>"})
	require.NoError(t, WriteLink(filepath.Join(dir, "drop"), &Link{Instance: s.URL, Slug: "desk"}, nil))
	return e, dir
}

func TestCheckNeedsAQueryPerTool(t *testing.T) {
	e, dir := desk(t)
	const both = "queries:\n  sum:\n    source: demo-tracker\n    tool: issue_summary\n  list:\n    source: demo-tracker\n    tool: list_issues\n"
	queries := func(s string) { write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": s}) }

	got, said := failures(t, e)
	require.Len(t, got.Failures, 2, said)
	require.Contains(t, said, "issue_summary")

	queries(strings.Split(both, "  list:")[0])
	require.Contains(t, only(t, e, "queries"), "list_issues")

	queries(strings.ReplaceAll(both, "source: demo-tracker\n    tool: list", "source: other\n    tool: list"))
	require.Contains(t, only(t, e, "queries"), "demo-tracker")

	queries("queries: [")
	require.Contains(t, only(t, e, "queries"), "cannot be read")

	queries(both)
	require.Contains(t, only(t, e, "pushed"), "dropshelf push")

	st := stateOf(t, dir)
	st.Connectors[0].State, st.Connectors[0].Source = migrate.ConnectorRemoved, ""
	require.NoError(t, st.Save(dir))
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "_dropshelf", "queries.yaml")))
	only(t, e, "pushed")
}

// Everything a push sends is looked in, by what it can hold.
func TestCheckLooksInEveryFileThatIsPushed(t *testing.T) {
	e, dir := movedClub(t)
	write(t, dir, map[string]string{
		"drop/data.json":        `{"cover": "/_blob/abc"}`,
		"drop/pic.svg":          `<svg xmlns="http://www.w3.org/2000/svg"><script>claude.use('db')</script></svg>`,
		"drop/.cache/x.js":      "claude.use('db')",
		"drop/old.js":           "claude.use('db')",
		"drop/.dropshelfignore": "old.js\n.cache\n",
	})
	got, said := failures(t, e)
	var files []string
	for _, f := range got.Failures {
		files = append(files, f.Check+" "+f.File)
	}
	require.Equal(t, []string{"calls drop/pic.svg", "blob drop/data.json"}, files, said)
}

// The page was rewritten before the data had its ids here.
func TestCheckFindsTheIDsThatWereThere(t *testing.T) {
	e, dir := movedClub(t)
	st := stateOf(t, dir)
	page := convertedClub(t)
	write(t, dir, map[string]string{"drop/index.html": strings.Replace(page, "<ul id", `<img src="/_dropshelf/assets/`+coverID+`"><ul id`, 1), "drop/who.json": `["` + adaThere + `"]`})
	got, said := failures(t, e)
	require.Len(t, got.Failures, 2, said)
	require.Equal(t, "ids", got.Failures[0].Check)
	require.Contains(t, said, st.IDs[coverID])
	require.Contains(t, said, "drop/who.json:1")

	// The picture is in the drop as a file of its own.
	write(t, dir, map[string]string{"drop/index.html": strings.Replace(page, "<ul id", `<img src="img/`+coverID+`.png"><ul id`, 1), "drop/who.json": "[]", "drop/img/" + coverID + ".png": "x"})
	only(t, e, "pushed")
}

func TestCheckNeedsTheDataInTheSameDrop(t *testing.T) {
	e, dir := movedClub(t)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "drop", ".dropshelf")))
	pushDraft(t, e, dir, "other")
	require.Contains(t, only(t, e, "drop"), "club")
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "check", "page", "-d", "club"))
	require.Contains(t, e.err.String(), "other")
	require.Equal(t, ExitOK, e.run("rm", "other", "--yes"), e.err.String())
	got, said := failures(t, e)
	require.Equal(t, "drop", got.Failures[0].Check, said)
}

// The export is saved in two goes, and the second can bring what the scan never saw.
func TestCheckNeedsAScanOfTheExportAsItIs(t *testing.T) {
	e, dir := movedClub(t)
	write(t, dir, map[string]string{"site/new.js": "claude.use('room').then(r => r.join())"})
	require.Contains(t, only(t, e, "scan"), "dropshelf migrate claude scan page")
	require.NoError(t, os.Remove(filepath.Join(dir, "site", "new.js")))
	passes(t, e)
	write(t, dir, map[string]string{"data/comments.jsonl": `{"id":"a","data":{}}` + "\n", "drop/a.css": "b { background: url(/_blob/abc) }"})
	got, said := failures(t, e)
	require.Equal(t, "scan", got.Failures[0].Check, said)
	require.Contains(t, said, "/_blob/", "the rest is said too")
	write(t, dir, map[string]string{"data/comments.jsonl": "nonsense\n"})
	_, said = failures(t, e)
	require.Contains(t, said, "comments.jsonl:1")
	require.Contains(t, said, "/_blob/")
}

func TestCheckTellsTwoPeoplesDocumentsApart(t *testing.T) {
	e, dir := movedClub(t)
	b, err := os.ReadFile(filepath.Join(dir, "artifact.json"))
	require.NoError(t, err)
	rule := `{"path":"lists","read":"view","write":"owner"},{"path":"lists/{self}","read":"view","write":"interact"},`
	write(t, dir, map[string]string{"artifact.json": strings.Replace(string(b), `"rules": [`, `"rules": [`+rule, 1)})
	one := `{"id":"one","data":{}}` + "\n"
	write(t, dir, map[string]string{"data/lists/" + adaThere + "/items.jsonl": one})
	decided(t, e)
	data(t, e)
	write(t, dir, map[string]string{"data/lists/" + boThere + "/items.jsonl": one})
	require.Contains(t, only(t, e, "data"), "lists_items: 1 document is not moved")
	data(t, e)
	require.Contains(t, passes(t, e), "lists_items: 1 document was left behind")
}

func TestCheckSaysWhenNothingWasSaved(t *testing.T) {
	e, dir := movedClub(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "data", "votes.jsonl")))
	st := stateOf(t, dir)
	delete(st.Imported, "votes")
	require.NoError(t, st.Save(dir))
	require.Contains(t, passes(t, e), "votes: no document of it was saved")
}

func TestCheckSaysWhatWasPublishedSince(t *testing.T) {
	e, dir := movedClub(t)
	was := e.dir
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("publish"), e.err.String())
	e.dir = was
	require.Contains(t, passes(t, e), "published already")
	other := t.TempDir()
	e.dir = other
	require.Equal(t, ExitOK, e.run("link", "club"), e.err.String())
	write(t, other, map[string]string{"new.html": "x"})
	require.Equal(t, ExitOK, e.run("push", "--publish", "--note", "Theirs"), e.err.String())
	e.dir = was
	require.Contains(t, only(t, e, "pushed"), "dropshelf pull")
}

// A page that needs no shared collection is checked on an instance without the drop database too.
func TestCheckWithTheDatabaseOff(t *testing.T) {
	s := newRealServer(t, func(c *srvconfig.Config) { c.Platform.DB.Enabled = false })
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "bookclub")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "data")))
	require.NoError(t, os.Remove(filepath.Join(dir, "artifact.json")))
	write(t, dir, map[string]string{"artifact.json": `{"source":"claude","slug":"00000000-0000-4000-8000-000000000001","capabilities":{"user":{}}}`, "site/index.html": "<script>claude.use('user')</script>", "drop/index.html": "<h1>x</h1>"})
	decided(t, e)
	pushDraft(t, e, dir, "club")
	passes(t, e)
}

func TestCheckALinkedDropFolder(t *testing.T) {
	e, dir := movedClub(t)
	require.NoError(t, os.Rename(filepath.Join(dir, "drop"), filepath.Join(dir, "real")))
	require.NoError(t, os.Symlink("real", filepath.Join(dir, "drop")))
	require.Contains(t, only(t, e, "scan"), "is a link")
}

func TestCheckADashboardThatWasNotConverted(t *testing.T) {
	s := clitest.New(t)
	s.AddDrop("dash", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "dashboard")
	decided(t, e)
	page, err := os.ReadFile(filepath.Join(dir, "files", "index.html"))
	require.NoError(t, err)
	write(t, dir, map[string]string{"drop/index.html": string(page)})
	require.NoError(t, WriteLink(filepath.Join(dir, "drop"), &Link{Instance: s.URL, Slug: "dash"}, nil))
	got, said := failures(t, e)
	require.Equal(t, "calls", got.Failures[0].Check)
	require.Contains(t, said, "dash-lite.js")
	write(t, dir, map[string]string{"drop/dash-lite.js": string(skillMigrateDash)})
	_, said = failures(t, e)
	require.Contains(t, said, "[calls]", "the page does not load it")
	write(t, dir, map[string]string{"drop/index.html": `<script src="dash-lite.js"></script>` + string(page)})
	_, said = failures(t, e)
	require.NotContains(t, said, "[calls]")
}

// The page's feature is left out, or its source is another one than its tools say.
func TestCheckTakesTheOwnersWordForATool(t *testing.T) {
	e, dir := desk(t)
	queries := func(s string) { write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": s}) }
	queries("queries:\n  sum:\n    source: demo-tracker\n    tool: issue_summary\n")
	said := only(t, e, "queries")
	const answer = "dropshelf migrate claude decide page tool-demo-tracker-list_issues remove"
	require.Contains(t, said, answer)
	require.Equal(t, ExitOK, e.run(strings.Fields(answer)[1:]...), e.err.String())
	only(t, e, "pushed")

	ask := func(source string, sql bool) {
		st := stateOf(t, dir)
		st.Connectors[0].Source, st.Connectors[0].SQL = source, sql
		st.Decisions = []migrate.Decision{{ID: "connector-demo-tracker", Kind: migrate.DecideConnector, About: st.Connectors[0].Server, Answers: []string{"remove"}, Answer: source}}
		require.NoError(t, st.Save(dir))
	}
	ask("tickets", false)
	require.Contains(t, only(t, e, "queries"), "no query asks tickets")
	queries("queries:\n  all:\n    source: tickets\n    tool: search\n")
	only(t, e, "pushed")
	ask("warehouse", true)
	queries("queries:\n  all:\n    source: warehouse\n    sql: SELECT 1\n")
	only(t, e, "pushed")
}

// An upload the instance does not take is not moved by running the move again.
func TestCheckTakesAnUploadTheInstanceRefused(t *testing.T) {
	_, e, dir := club(t, func(c *srvconfig.Config) { c.Platform.Assets.MaxFileBytes = 100 })
	big := strings.Repeat("x", 500)
	withAssets(t, dir, "assets/big.txt")
	write(t, dir, map[string]string{"assets/big.txt": big, "drop/index.html": convertedClub(t)})
	pushAgain(t, e, dir)
	require.Contains(t, data(t, e), "left behind: assets/big.txt")
	require.Contains(t, passes(t, e), "assets/big.txt was left behind")

	// One that is not in the folder is something to do.
	require.NoError(t, os.Remove(filepath.Join(dir, "assets", "big.txt")))
	data(t, e)
	require.Contains(t, only(t, e, "data"), "1 upload is not moved")
}

func TestCheckNeedsTheUploadsThatDocumentsName(t *testing.T) {
	e, dir := movedClub(t)
	f, err := os.ReadFile(filepath.Join(dir, "data", "books.jsonl"))
	require.NoError(t, err)
	write(t, dir, map[string]string{"data/books.jsonl": string(f) + `{"id":"new","data":{"title":"New","img":"/_blob/0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"}}` + "\n"})
	data(t, e)
	said := only(t, e, "data")
	require.Contains(t, said, "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f")
	require.Contains(t, said, "artifact.json")
}

// The page can change who may write there after it was scanned.
func TestCheckNeedsAScanOfTheRulesAsTheyAre(t *testing.T) {
	e, dir := movedClub(t)
	b, err := os.ReadFile(filepath.Join(dir, "artifact.json"))
	require.NoError(t, err)
	write(t, dir, map[string]string{"artifact.json": strings.Replace(string(b), `{"path": "books", "read": "view", "write": "admin"}`, `{"path": "books", "read": "view", "write": "interact"}`, 1)})
	require.Contains(t, only(t, e, "scan"), "books")
}

func TestCheckNamesTheQueriesADashboardHasNot(t *testing.T) {
	s := clitest.New(t)
	s.AddDrop("dash", clitest.Alice, map[string]string{"index.html": "x"})
	s.Sources = []clitest.Source{{Name: "demo-tracker", Connected: true, Tools: []string{"issue_summary", "list_issues"}}}
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "dashboard")
	b, err := os.ReadFile(filepath.Join(dir, "data", "datasets.jsonl"))
	require.NoError(t, err)
	write(t, dir, map[string]string{"data/datasets.jsonl": strings.TrimSpace(string(b)) + "\n" +
		`{"id":"late-ones","data":{"title":"Late","source":{"kind":"call","connector":"Demo tracker","tool":"list_issues","args":{"q":"x {{q}} y"}}}}` + "\n"})
	decided(t, e)
	require.NoError(t, WriteLink(filepath.Join(dir, "drop"), &Link{Instance: s.URL, Slug: "dash"}, nil))
	_, said := failures(t, e)
	require.NotContains(t, said, "[queries]")
	require.Contains(t, said, "late-ones")
}

func TestCheckFollowsARename(t *testing.T) {
	e, dir := movedClub(t)
	require.Equal(t, ExitOK, e.run("rename", "club-two", "-d", "club"), e.err.String())
	require.Contains(t, only(t, e, "drop"), "dropshelf link <its new name> --force")
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "check", "page", "-d", "club-two"))
	require.Contains(t, e.err.String(), "dropshelf link club-two --force")
	was := e.dir
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("link", "club-two", "--force"), e.err.String())
	require.Equal(t, ExitOK, e.run("push", "--draft"), e.err.String())
	e.dir = was
	passes(t, e)
}
