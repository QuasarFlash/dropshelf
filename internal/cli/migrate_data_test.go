package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
	srvconfig "github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf migrate claude data, against a real instance where what it does depends on the import's
// own rules, and against the fake where an answer has to be scripted.

const (
	adaThere  = "u_testAda0000000000000001"
	boThere   = "u_testBo00000000000000002"
	coverID   = "f1e2d3c4b5a69788f1e2d3c4b5a69788"
	adaIs     = `"` + adaThere + `":{"email":"alice@example.com"}` // who saved the page, with the email they have here
	voteOfBo  = `{"id":"` + boThere + `","data":{"book":"hunger","at":1797375600001}}` + "\n"
	voteOfAda = `{"id":"` + adaThere + `","data":{"book":"hunger","at":1797375600000}}` + "\n"
)

// club is the book club's export on a machine signed in as alice, with its drop pushed as a draft and
// every decision answered.
func club(t *testing.T, opts ...realOptions) (*realServer, *tenv, string) {
	t.Helper()
	s := newRealServer(t, opts...)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "bookclub")
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `}`})
	decided(t, e)
	write(t, dir, map[string]string{"drop/index.html": "<h1>Book club</h1>"})
	pushDraft(t, e, dir, "club")
	return s, e, dir
}

func pushDraft(t *testing.T, e *tenv, dir, slug string) {
	t.Helper()
	was := e.dir
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("push", "--draft", "--type", "site", "--slug", slug, "--note", "Moved"), e.err.String())
	e.dir = was
}

// decided scans the page and takes what each decision offers first, and the browser for private data.
func decided(t *testing.T, e *tenv) {
	t.Helper()
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	for _, d := range stateOf(t, filepath.Join(e.dir, "page")).Decisions {
		require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", d.ID, d.Answers[0]), e.err.String())
	}
}

func data(t *testing.T, e *tenv, args ...string) string {
	t.Helper()
	require.Equal(t, ExitOK, e.run(append([]string{"migrate", "claude", "data", "page"}, args...)...), e.err.String())
	return e.out.String()
}

// stored is a collection of the drop, by document id.
func stored(t *testing.T, e *tenv, coll string) map[string]map[string]any {
	t.Helper()
	require.Equal(t, ExitOK, e.run("db", "export", coll, "-d", "club"), e.err.String())
	out := map[string]map[string]any{}
	for _, l := range strings.Split(strings.TrimSpace(e.out.String()), "\n") {
		var d map[string]any
		if l != "" {
			require.NoError(t, json.Unmarshal([]byte(l), &d))
			out[d["id"].(string)] = d
		}
	}
	return out
}

func meID(t *testing.T, e *tenv) string {
	t.Helper()
	require.Equal(t, ExitOK, e.run("whoami", "--json"), e.err.String())
	var me struct{ ID string }
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &me), e.out.String())
	require.NotEmpty(t, me.ID, e.out.String())
	return me.ID
}

func TestDataImportsBookClub(t *testing.T) {
	_, e, dir := club(t)
	out := data(t, e)
	st, me := stateOf(t, dir), meID(t, e)
	require.Equal(t, "club", st.Drop)
	require.Equal(t, me, st.IDs[adaThere])

	books := stored(t, e, "books")
	require.Len(t, books, 4)
	require.Equal(t, st.IDs[coverID], books["hunger"]["coverId"])
	votes := stored(t, e, "votes")
	require.Len(t, votes, 1)
	require.Equal(t, me, votes[me]["createdBy"])
	require.Equal(t, "hunger", votes[me]["book"])

	require.Contains(t, out, "1 upload moved")
	require.Contains(t, out, "books: 4 documents moved")
	require.Contains(t, out, "votes: 1 document moved")
	require.Contains(t, out, "stays behind: kept in each visitor's browser")
}

func TestDataTwiceChangesNothing(t *testing.T) {
	_, e, dir := club(t)
	data(t, e)
	before, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	books := stored(t, e, "books")

	out := data(t, e)
	require.Contains(t, out, "no uploads to move, 1 moved before")
	require.Contains(t, out, "books: nothing to move, 4 documents moved before")
	require.Equal(t, books, stored(t, e, "books"), "not even a rev")
	after, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	require.Equal(t, ExitOK, e.run("assets", "-d", "club", "--json"), e.err.String())
	require.Equal(t, 1, strings.Count(e.out.String(), `"url"`))
}

// The drop is in use once it is there: what people changed since is never put back.
func TestDataNeverOverwritesWhatIsInTheDrop(t *testing.T) {
	_, e, dir := club(t)
	me := meID(t, e)
	e.stdin = `{"book":"middlemarch"}`
	require.Equal(t, ExitOK, e.run("db", "put", "votes", me, "-d", "club"), e.err.String())
	out := data(t, e)
	require.Equal(t, "middlemarch", stored(t, e, "votes")[me]["book"])
	require.Contains(t, out, "votes/"+adaThere+": the drop already has a document with its id, and it is another one")
	require.Empty(t, stateOf(t, dir).Imported["votes"])

	e.stdin = `{"title":"Hunger, corrected"}`
	require.Equal(t, ExitOK, e.run("db", "put", "books", "hunger", "-d", "club"), e.err.String())
	data(t, e)
	require.Equal(t, "Hunger, corrected", stored(t, e, "books")["hunger"]["title"])

	require.Equal(t, ExitOK, e.run("db", "rm", "books", "hunger", "--yes", "-d", "club"), e.err.String())
	data(t, e)
	require.NotContains(t, stored(t, e, "books"), "hunger", "a document deleted since does not come back")
}

func TestDataMovesADocumentWhenPeopleGrow(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	write(t, dir, map[string]string{
		"data/votes.jsonl": voteOfAda + voteOfBo,
		"data/books.jsonl": `{"id":"hunger","data":{"addedBy":"` + boThere + `","readers":{"` + boThere + `":true}}}` + "\n",
	})
	out := data(t, e)
	require.Contains(t, out, "votes: 1 document belongs to someone who is not a member here")
	require.Contains(t, out, boThere+": people.json has no email for them")
	require.Contains(t, stored(t, e, "votes"), boThere)

	// The vote changed since. It is the one that moves, not the one in the export.
	e.stdin = `{"book":"middlemarch"}`
	require.Equal(t, ExitOK, e.run("db", "put", "votes", boThere, "-d", "club"), e.err.String())
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"Bob@Example.com","name":"Bo"}}`})
	out = data(t, e, "--dry-run")
	require.Contains(t, out, "votes: nothing to move, 2 documents moved before, 1 given to its member")
	require.Contains(t, out, "books: nothing to move, 1 document moved before, 1 updated with the ids found since")
	require.Contains(t, stored(t, e, "votes"), boThere)

	out = data(t, e)
	require.Contains(t, out, "votes: nothing to move, 2 documents moved before, 1 given to its member")
	bob := stateOf(t, dir).IDs[boThere]
	require.NotEmpty(t, bob)
	votes := stored(t, e, "votes")
	require.Len(t, votes, 2)
	require.Equal(t, bob, votes[bob]["createdBy"])
	require.Equal(t, "middlemarch", votes[bob]["book"])
	book := stored(t, e, "books")["hunger"]
	require.Equal(t, bob, book["addedBy"], "a field that names them is theirs too")
	require.Equal(t, map[string]any{bob: true}, book["readers"])

	require.Contains(t, data(t, e), "votes: nothing to move, 2 documents moved before\n")
}

// Bo voted in the drop before their old vote was known to be theirs. Which counts is for a person.
func TestDataKeepsBothWhenAMemberHasOneAlready(t *testing.T) {
	s, e, dir := club(t)
	bobTok := s.bob()
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo, "people.json": `{}`})
	data(t, e)
	status, b := s.do(bobTok, "GET", s.URL+"/api/v1/me", "", nil)
	require.Equal(t, http.StatusOK, status)
	var bob struct{ ID string }
	require.NoError(t, json.Unmarshal(b, &bob))
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "theirs.jsonl"), []byte(`{"id":"`+bob.ID+`","createdBy":"`+bob.ID+`","book":"middlemarch"}`), 0o644))
	require.Equal(t, ExitOK, e.run("db", "import", "votes", "theirs.jsonl", "--yes", "-d", "club"), e.err.String())

	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"}}`})
	out := data(t, e)
	votes := stored(t, e, "votes")
	require.Equal(t, "middlemarch", votes[bob.ID]["book"])
	require.Contains(t, votes, boThere)
	require.Contains(t, out, "dropshelf db rm votes "+boThere+" --yes")
}

// A drop that was removed and made again holds nothing, whatever migration.json says.
func TestDataRefusesADropMadeAgain(t *testing.T) {
	_, e, dir := club(t)
	data(t, e)
	require.Equal(t, ExitOK, e.run("rm", "club", "--yes"), e.err.String())
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "drop", ".dropshelf")))
	pushDraft(t, e, dir, "club")
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "another drop than the one")
	require.Empty(t, stored(t, e, "books"))
}

func TestDataFollowsARename(t *testing.T) {
	_, e, dir := club(t)
	data(t, e)
	require.Equal(t, ExitOK, e.run("rename", "club-two", "-d", "club"), e.err.String())
	out := data(t, e, "-d", "club-two")
	require.Contains(t, out, "books: nothing to move, 4 documents moved before")
	require.Equal(t, "club-two", stateOf(t, dir).Drop)
}

// Whose each document is was settled by an email, and another email later is not passed over.
func TestDataSaysWhenAPersonChanged(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	data(t, e)
	write(t, dir, map[string]string{"people.json": `{"` + adaThere + `":{"email":"bob@example.com"}}`})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), adaThere)
	require.Contains(t, e.err.String(), "bob@example.com")
	require.Len(t, stored(t, e, "votes"), 1)

	// Nothing was given to anyone yet, so the email as it is now counts.
	st := stateOf(t, dir)
	st.Imported = nil
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitOK, e.run("db", "wipe", "votes", "--yes", "-d", "club"), e.err.String())
	data(t, e)
	require.Len(t, stored(t, e, "votes"), 1)
	require.NotContains(t, stored(t, e, "votes"), meID(t, e))
}

// A document in a person's part keeps its own id, and one that is in the drop keeps its author.
func TestDataSaysWhatStaysTheImporters(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	st := stateOf(t, dir)
	st.Collections = append(st.Collections, migrate.Collection{Path: "lists/{self}/items", Name: "lists_items"})
	require.NoError(t, st.Save(dir))
	write(t, dir, map[string]string{"data/lists/" + boThere + "/items.jsonl": `{"id":"one","data":{"text":"milk"}}` + "\n"})
	data(t, e)
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"}}`})
	for range 2 {
		out := data(t, e)
		require.NotContains(t, out, "given to its member")
		require.Contains(t, out, "lists_items: nothing to move, 1 document moved before")
		require.Contains(t, out, "1 document keeps you as its author")
	}
	bob := stateOf(t, dir).IDs[boThere]
	got := stored(t, e, "lists_items")["one"]
	require.Equal(t, bob, got["_person"])
	require.Equal(t, meID(t, e), got["createdBy"])
}

// A drop that is nearly full has no room for a second copy of every vote at once.
func TestDataGivesDocumentsInSmallPartsWhenTheDropIsFull(t *testing.T) {
	people := map[string]string{}
	var votes strings.Builder
	s, e, dir := club(t, func(c *srvconfig.Config) { c.Platform.DB.MaxDocsPerDrop, c.Platform.DB.MaxDocsPerMemberPerDrop = 9, 9 })
	for i := range 4 {
		id, email := fmt.Sprintf("u_testVoter%011d", i), fmt.Sprintf("voter%d@example.com", i)
		s.token(email, "Voter")
		fmt.Fprintf(&votes, `{"id":%q,"data":{"book":"hunger"}}`+"\n", id)
		people[id] = email
	}
	write(t, dir, map[string]string{"data/votes.jsonl": votes.String()})
	data(t, e)
	known := map[string]any{}
	for id, email := range people {
		known[id] = map[string]string{"email": email}
	}
	b, err := json.Marshal(known)
	require.NoError(t, err)
	write(t, dir, map[string]string{"people.json": string(b)})
	require.Contains(t, data(t, e), "4 given to their members")
	for id, d := range stored(t, e, "votes") {
		require.Equal(t, id, d["createdBy"])
	}
}

func TestDataLeavesAnUploadTheInstanceRefuses(t *testing.T) {
	_, e, dir := club(t, func(c *srvconfig.Config) { c.Platform.Assets.MaxFileBytes = 100 })
	write(t, dir, map[string]string{"assets/1.txt": strings.Repeat("x", 500), "assets/2.txt": "2"})
	withAssets(t, dir, "assets/1.txt", "assets/2.txt")
	out := data(t, e)
	require.Contains(t, out, "left behind: assets/1.txt: An asset on this drop is at most 100 bytes")
	require.Contains(t, out, "1 upload moved")
	require.Len(t, stored(t, e, "books"), 4)
}

// The owner took the answer back after private data went in: it is still there for everyone.
func TestDataSaysWhenPrivateDataIsInTheDrop(t *testing.T) {
	_, e, dir := club(t)
	answer := func(a string) {
		require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", "private-data-users", a), e.err.String())
	}
	answer("shared")
	data(t, e)
	answer("browser")
	out := data(t, e)
	require.NotContains(t, out, "private stays behind")
	require.Contains(t, out, "1 document of it was moved before")
	require.Contains(t, out, "dropshelf db wipe private --yes -d club")
	require.Equal(t, ExitOK, e.run("db", "wipe", "private", "--yes", "-d", "club"), e.err.String())
	require.Contains(t, data(t, e), "private stays behind")
	require.Empty(t, stateOf(t, dir).Imported["private"])
	answer("shared")
	require.Contains(t, data(t, e), "private: 1 document moved")
}

func TestDataFindsPeopleByAnyIDInPeopleJSON(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	const other = "user_01TESTBOBOBOBOBOBO"
	write(t, dir, map[string]string{"data/votes.jsonl": `{"id":"` + other + `","data":{"book":"hunger"}}` + "\n",
		"people.json": `{"` + other + `":{"email":"nobody@example.com"},"` + boThere + `":{"email":"elsewhere@example.com"}}`})
	out := data(t, e)
	require.Contains(t, out, other+": no member here has nobody@example.com")
	require.NotContains(t, out, boThere, "who is in no document")
	write(t, dir, map[string]string{"people.json": `{"` + other + `":{"email":"bob@example.com"}}`})
	require.Contains(t, data(t, e), "1 given to its member")
}

// Stopped between the two halves of a move: the old document is gone and the record still names it.
func TestDataTakesUpAMoveThatStopped(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo})
	data(t, e)
	before, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"}}`})
	data(t, e)
	bob := stateOf(t, dir).IDs[boThere]
	require.NoError(t, os.WriteFile(filepath.Join(dir, "migration.json"), before, 0o644))
	data(t, e)
	require.Equal(t, bob, stateOf(t, dir).Imported["votes"][0].ID)
}

// Two ids there that are one member here: which vote counts is for a person.
func TestDataKeepsTwoDocumentsOfOneMember(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	const second = "u_testBo00000000000000003"
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo + strings.Replace(voteOfBo, boThere, second, 1)})
	data(t, e)
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"},"` + second + `":{"email":"bob@example.com"}}`})
	out := data(t, e)
	require.Contains(t, out, "1 given to its member")
	require.Contains(t, out, "dropshelf db rm votes "+second)
	require.NotContains(t, out, "left behind")
	require.Len(t, stored(t, e, "votes"), 2)
}

func TestDataPrivateFollowsTheDecision(t *testing.T) {
	_, e, _ := club(t)
	require.Equal(t, ExitOK, e.run("migrate", "claude", "decide", "page", "private-data-users", "shared"), e.err.String())
	data(t, e)
	got := stored(t, e, "private")["hunger"]
	require.Equal(t, "Short, good for January", got["text"])
	require.Equal(t, meID(t, e), got["_person"])
	require.Equal(t, meID(t, e), got["createdBy"])
}

func TestDataDryRunWritesNothing(t *testing.T) {
	_, e, dir := club(t)
	before, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	out := data(t, e, "--dry-run")
	require.Contains(t, out, "Nothing was written")
	require.Contains(t, out, "1 upload to move")
	require.Contains(t, out, "books: 4 documents to move")
	after, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	require.Equal(t, ExitOK, e.run("db", "-d", "club", "--json"), e.err.String())
	require.Contains(t, e.out.String(), `"docs": 0`)
	require.Equal(t, ExitOK, e.run("assets", "-d", "club"), e.err.String())
	require.Contains(t, e.out.String(), "No assets")
}

func TestDataListsWhatItCannotKeep(t *testing.T) {
	_, e, dir := club(t)
	write(t, dir, map[string]string{"data/books.jsonl": `{"id":"a:b","data":{}}` + "\n" + `{"id":"fine","data":{"createdAt":5}}` + "\n" +
		`{"id":"nul","data":{"x":"a\u0000b"}}` + "\n" + `{"id":"big","data":{"x":"` + strings.Repeat("x", 70<<10) + `"}}` + "\n"})
	out := data(t, e)
	books := stored(t, e, "books")
	require.Len(t, books, 1)
	require.EqualValues(t, 5, books["fine"]["_createdAt"])
	require.Contains(t, out, "books/a:b: its id cannot be")
	require.Contains(t, out, "books/nul: a string holds a NUL character")
	require.Contains(t, out, "books/big: the document is over")
	require.Contains(t, out, "createdAt is _createdAt here")
}

func TestDataNeedsTheOwner(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	s.addEditor(s.alice(), "club", "bob@example.com")
	s.signIn(e, s.bob())
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "the drop's owner or an admin")
	require.Empty(t, stateOf(t, dir).IDs)
}

// fakeClub is the same on the fake instance, with no push: the link alone is read.
func fakeClub(t *testing.T) (*clitest.Server, *tenv, string) {
	t.Helper()
	s := clitest.New(t)
	s.LocalHosts, s.UploadsTo = true, "club"
	s.AddDrop("club", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	dir := exported(t, e, "bookclub")
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `}`})
	decided(t, e)
	require.NoError(t, WriteLink(filepath.Join(dir, "drop"), &Link{Instance: s.URL, Slug: "club"}, nil))
	return s, e, dir
}

func withAssets(t *testing.T, dir string, files ...string) {
	t.Helper()
	var list []string
	for i, f := range files {
		list = append(list, fmt.Sprintf(`{"id":"blob-number-%08d","file":%q}`, i, f))
	}
	b, err := os.ReadFile(filepath.Join(dir, "artifact.json"))
	require.NoError(t, err)
	var a map[string]any
	require.NoError(t, json.Unmarshal(b, &a))
	var assets any
	require.NoError(t, json.Unmarshal([]byte("["+strings.Join(list, ",")+"]"), &assets))
	a["assets"] = assets
	b, err = json.Marshal(a)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "artifact.json"), b, 0o644))
}

const salesID = "0123456789abcdef0123456789abcdef"

// attachedSales is a dashboard on one attached file, exported to page and not scanned, and its drop.
func attachedSales(t *testing.T) (*clitest.Server, *tenv, string) {
	t.Helper()
	s := clitest.New(t)
	s.AddDrop("sales", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	dir := filepath.Join(e.dir, "page")
	write(t, dir, map[string]string{
		"artifact.json":       `{"source":"claude","slug":"x","type":"Data","assets":[{"id":"` + salesID + `","file":"assets/s.csv"}]}`,
		"assets/s.csv":        "n,link\n1,/_blob/" + salesID + "\n",
		"files/index.html":    "<p>Sales</p>",
		"data/datasets.jsonl": salesDataset("sales"),
	})
	require.NoError(t, WriteLink(filepath.Join(dir, "drop"), &Link{Instance: s.URL, Slug: "sales"}, nil))
	return s, e, dir
}

func salesDataset(id string) string {
	return `{"id":"` + id + `","data":{"source":{"kind":"file","format":"csv","name":"s.csv","url":"/_blob/` + salesID + `"}}}`
}

func scan(t *testing.T, e *tenv) string {
	t.Helper()
	e.out.Reset()
	require.Equal(t, ExitOK, e.run("migrate", "claude", "scan", "page"), e.err.String())
	return e.out.String()
}

// A dashboard's attached file goes into the drop with its page, so it is no upload as well.
func TestDataLeavesAnAttachedFileToThePush(t *testing.T) {
	s, e, dir := attachedSales(t)
	require.Contains(t, scan(t, e), "wrote drop/data/sales.csv")
	data(t, e)
	require.Empty(t, s.AssetsOf("sales"))
	_, said := failures(t, e)
	require.NotContains(t, said, "[data]")
	require.NotContains(t, said, "[blob]", "what the rows hold is data, and no address of the page's")
	require.NotContains(t, said, "[ids]")

	at := filepath.Join(dir, "drop", "data", "sales.csv")
	require.NoError(t, os.Rename(at, filepath.Join(dir, "drop", "rows.csv")))
	_, said = failures(t, e)
	require.NotContains(t, said, "[data]", "it is there under another name")
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "rows.csv")))
	_, said = failures(t, e)
	require.Contains(t, said, "[data] drop/data/sales.csv: the dashboard reads sales from its attached file, which is not in the drop")

	write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": "queries:\n  sales: { source: s, sql: SELECT 1 }\n"})
	_, said = failures(t, e)
	require.NotContains(t, said, "[data]", "a query stands for it")
	require.NotContains(t, said, "still in the drop")
	write(t, dir, map[string]string{"drop/data/sales.csv": "n\n1\n"})
	_, said = failures(t, e)
	require.Contains(t, said, "drop/data/sales.csv is still in the drop")
	require.Contains(t, scan(t, e), "remove drop/data/sales.csv")
	require.NoError(t, os.Remove(at))
	require.Contains(t, scan(t, e), "the query sales")
	require.NoFileExists(t, at, "its rows are not for everyone to read again")
}

// What check says to do with a file its owner leaves out does not upload it after all.
func TestAnAttachedFileCanBeLeftOut(t *testing.T) {
	s, e, dir := attachedSales(t)
	scan(t, e)
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "data", "sales.csv")))
	_, said := failures(t, e)
	require.Contains(t, said, "take sales out of data/datasets.jsonl, and the upload "+salesID+" out of artifact.json")
	write(t, dir, map[string]string{"data/datasets.jsonl": "", "artifact.json": `{"source":"claude","slug":"x","type":"Data"}`})
	scan(t, e)
	data(t, e)
	require.Empty(t, s.AssetsOf("sales"))
	_, said = failures(t, e)
	require.NotContains(t, said, "[data]")
}

// An upload that the page links as well is moved too, and its rows in the drop are still only data.
func TestAnAttachedFileThatThePageLinks(t *testing.T) {
	_, e, dir := attachedSales(t)
	write(t, dir, map[string]string{
		"files/index.html":    `<a href="/_blob/` + salesID + `">All</a>`,
		"assets/s.csv":        "n,who\n1,u_ABCDEFGHIJKLMNOPQRSTUV\n",
		"data/datasets.jsonl": salesDataset("q.1") + "\n" + salesDataset("sales"),
	})
	scan(t, e)
	_, said := failures(t, e)
	require.NotContains(t, said, "[ids]")
	require.NotContains(t, said, "q.1", "the drop has the file, under another name")
}

func TestCheckNeedsTheAttachedFileSaved(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"not there":    {"artifact.json": `{"source":"claude","slug":"x","type":"Data","assets":[{"id":"` + salesID + `","file":"assets/other.csv"}]}`},
		"another file": {"artifact.json": `{"source":"claude","slug":"x","type":"Data","assets":[{"id":"` + salesID + `","file":"assets/s.csv","sha256":"00"}]}`},
		"not listed":   {"artifact.json": `{"source":"claude","slug":"x","type":"Data"}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, e, dir := attachedSales(t)
			write(t, dir, files)
			scan(t, e)
			_, said := failures(t, e)
			require.Contains(t, said, "[data]")
			require.Equal(t, name != "not listed", strings.Contains(said, "and the upload "+salesID+" out of artifact.json"))
		})
	}
}

// A file of the drop that is as the scan wrote it is the export's, and follows it. One that someone
// changed is theirs.
func TestScanFollowsAnAttachedFileThatChanges(t *testing.T) {
	_, e, dir := attachedSales(t)
	scan(t, e)
	at := filepath.Join(dir, "drop", "data", "sales.csv")
	write(t, dir, map[string]string{"assets/s.csv": "n\n2\n"})
	_, said := failures(t, e)
	require.Contains(t, said, "[scan]", "the export holds other rows than the drop")
	require.Contains(t, scan(t, e), "wrote drop/data/sales.csv")
	b, err := os.ReadFile(at)
	require.NoError(t, err)
	require.Equal(t, "n\n2\n", string(b))

	write(t, dir, map[string]string{"drop/data/sales.csv": "n\n3\n", "assets/s.csv": "n\n4\n"})
	require.Contains(t, scan(t, e), "kept drop/data/sales.csv")
	b, err = os.ReadFile(at)
	require.NoError(t, err)
	require.Equal(t, "n\n3\n", string(b))
	_, said = failures(t, e)
	require.NotContains(t, said, "[data]")
	require.Contains(t, said, "drop/data/sales.csv is not the file that was attached")
}

func TestScanDoesNotDropAFileItCannotReadAgain(t *testing.T) {
	_, e, dir := attachedSales(t)
	scan(t, e)
	require.NoError(t, os.Remove(filepath.Join(dir, "assets", "s.csv")))
	said := scan(t, e)
	require.Contains(t, said, "could not be read")
	require.NotContains(t, said, "remove it")
}

func TestScanSaysWhenItsQueriesAreNotNeededAnyMore(t *testing.T) {
	_, e, dir := attachedSales(t)
	made := "queries:\n  sales: { source: s, tool: t }\n"
	scan(t, e)
	write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": made})
	st, err := migrate.LoadState(dir)
	require.NoError(t, err)
	st.Written["_dropshelf/queries.yaml"] = migrate.Digest([]byte(made))
	require.NoError(t, st.Save(dir))
	said := scan(t, e)
	require.Contains(t, said, "drop/_dropshelf/queries.yaml is from an earlier scan, and the dashboard has no queries now: remove it")
	require.NotContains(t, said, "stands for it")
	_, said = failures(t, e)
	require.NotContains(t, said, "stands for it", "no one chose that query")
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "data", "sales.csv")))
	_, said = failures(t, e)
	require.Contains(t, said, "[data] drop/data/sales.csv")
}

func TestScanSaysWhichAttachedFileIsNotNeededAnyMore(t *testing.T) {
	_, e, dir := attachedSales(t)
	scan(t, e)
	write(t, dir, map[string]string{"data/datasets.jsonl": salesDataset("revenue")})
	for range 2 {
		said := scan(t, e)
		require.Contains(t, said, "drop/data/sales.csv")
		require.Contains(t, said, "remove it")
	}
	require.FileExists(t, filepath.Join(dir, "drop", "data", "revenue.csv"))
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "data", "sales.csv")))
	require.NotContains(t, scan(t, e), "sales.csv")
}

func TestDataResumesAfterAFailedUpload(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"assets/1.txt": "1", "assets/2.txt": "2", "assets/3.txt": "3"})
	withAssets(t, dir, "assets/1.txt", "assets/2.txt", "assets/3.txt")
	s.UploadAnswers = []clitest.UploadAnswer{{}, {}, {Status: 500}}
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "assets/3.txt")
	require.Contains(t, e.err.String(), "run it again")
	require.Len(t, stateOf(t, dir).IDs, 2)
	require.Empty(t, s.Docs("club", "books"))

	data(t, e)
	require.Len(t, s.AssetsOf("club"), 3)
	require.Len(t, s.Docs("club", "books"), 4)
}

// An upload cut off on its way is answered 400. The next try can take it, so it is not left behind.
func TestDataStopsAtAnUploadThatWasCutOff(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"assets/1.txt": "1"})
	withAssets(t, dir, "assets/1.txt")
	s.UploadAnswers = []clitest.UploadAnswer{{Status: 400}}
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "data", "page"))
	require.Empty(t, stateOf(t, dir).Refused)
	data(t, e)
	require.Len(t, s.AssetsOf("club"), 1)
}

func TestDataListsAnUploadThatIsNotThere(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"assets/1.txt": "1", "assets/dir/x": "x"})
	withAssets(t, dir, "assets/1.txt", "assets/gone.txt", "assets/dir")
	out := data(t, e)
	require.Contains(t, out, "assets/gone.txt: it is not in the folder")
	require.Contains(t, out, "assets/dir: it is not a file")
	require.Len(t, s.AssetsOf("club"), 1)
	require.Len(t, s.Docs("club", "books"), 4)

	write(t, dir, map[string]string{"assets/gone.txt": "2"})
	data(t, e)
	require.Len(t, s.AssetsOf("club"), 2)
}

func TestDataChecksAnUploadsDigest(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"assets/" + coverID + ".png": "cut sho"})
	require.Contains(t, data(t, e), "it is not the file the platform has")
	require.Empty(t, s.AssetsOf("club"))
}

func TestDataStopsOnAnOpenDecision(t *testing.T) {
	s, e, dir := fakeClub(t)
	st := stateOf(t, dir)
	st.Decisions[0].Answer = ""
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), st.Decisions[0].ID)
	require.Empty(t, s.AssetsOf("club"))

	st.Decisions[0].Answer = "do-not-migrate"
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitFailure, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "do-not-migrate")
	require.Empty(t, s.AssetsOf("club"))
}

func TestDataNeedsTheScanAndThePushFirst(t *testing.T) {
	s, e, dir := fakeClub(t)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "drop")))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "dropshelf push --draft")
	require.NoError(t, os.Remove(filepath.Join(dir, "migration.json")))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page", "-d", "club"))
	require.Contains(t, e.err.String(), "dropshelf migrate claude scan page")
	require.Empty(t, s.AssetsOf("club"))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data"))
}

func TestDataRefusesAnotherDrop(t *testing.T) {
	s, e, dir := fakeClub(t)
	data(t, e)
	s.AddDrop("other", clitest.Alice, map[string]string{"index.html": "x"})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page", "-d", "other"))
	require.Contains(t, e.err.String(), "club")
	st := stateOf(t, dir)
	st.Instance = "https://elsewhere.example.com"
	require.NoError(t, st.Save(dir))
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "elsewhere.example.com")
}

func TestDataNeedsAScanOfWhatIsThere(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"data/comments.jsonl": `{"id":"a","data":{}}` + "\n"})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "comments")
	require.Contains(t, e.err.String(), "scan")
	require.Empty(t, s.AssetsOf("club"))
}

func TestDataMatchesPeopleByExactEmail(t *testing.T) {
	s, e, dir := fakeClub(t)
	s.Invitable = []clitest.Member{{ID: "U8", Email: "bo@example.com.au", Name: "Bo"}, {ID: "U9", Email: "bo@example.com", Name: "bo"}, {ID: "U7", Email: "jobo@example.com", Name: "Jo"}}
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo, "people.json": `{` + adaIs + `,"` + boThere + `":{"email":" Bo@Example.com "}}`})
	data(t, e)
	require.Equal(t, "U9", stateOf(t, dir).IDs[boThere])
	require.Equal(t, "U9", s.Docs("club", "votes")[0]["id"])
}

// The instance names eight people at most, so it can have the right one and not say so.
func TestDataSaysWhenItCannotTell(t *testing.T) {
	s, e, dir := fakeClub(t)
	for i := range 9 {
		s.Invitable = append(s.Invitable, clitest.Member{ID: fmt.Sprintf("U1%d", i), Email: fmt.Sprintf("a%dbo@example.com", i), Name: "A"})
	}
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo, "people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bo@example.com"}}`})
	require.Contains(t, data(t, e), "too many members match bo@example.com to tell")
}

func TestDataSaysWhoIsNotAMember(t *testing.T) {
	s, e, dir := fakeClub(t)
	s.Invitable = []clitest.Member{{ID: "U7", Email: "jobo@example.com", Name: "Jo"}}
	write(t, dir, map[string]string{"data/votes.jsonl": voteOfBo, "people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bo@example.com","name":"Bo\u001b[2J"}}`})
	out := data(t, e)
	require.Contains(t, out, "Bo [2J ("+boThere+"): no member here has bo@example.com")
	require.NotContains(t, stateOf(t, dir).IDs, boThere)
}

// Whose sign-in exported the page is not always whose sign-in this is, so an email says it.
func TestDataTakesNobodyForTheOneWhoExported(t *testing.T) {
	_, e, dir := club(t)
	write(t, dir, map[string]string{"people.json": `{}`})
	out := data(t, e)
	require.NotContains(t, stateOf(t, dir).IDs, adaThere)
	require.Contains(t, out, adaThere+": people.json has no email for them. They saved the page")
	require.Contains(t, out, "alice@example.com")
	require.Contains(t, stored(t, e, "votes"), adaThere)

	write(t, dir, map[string]string{"people.json": `{` + adaIs + `}`})
	data(t, e)
	require.Contains(t, stored(t, e, "votes"), stateOf(t, dir).IDs[adaThere], "nothing has to start over")
	require.Len(t, stored(t, e, "votes"), 1)
}

// A collection inside each document is one here, so a page with a hundred boards fits in a drop.
func TestDataMovesTheCollectionsInsideDocumentsIntoOne(t *testing.T) {
	_, e, dir := club(t)
	files := map[string]string{}
	for i := range 60 {
		files[fmt.Sprintf("data/boards/b%d/cards.jsonl", i)] = fmt.Sprintf(`{"id":"c%d","data":{"text":"x"}}`+"\n", i)
	}
	write(t, dir, files)
	decided(t, e)
	data(t, e)
	cards := stored(t, e, "boards_cards")
	require.Len(t, cards, 60)
	require.Equal(t, "b7", cards["c7"]["_parent"])
}

func TestDataRefusesABrokenPeopleFile(t *testing.T) {
	s, e, dir := fakeClub(t)
	write(t, dir, map[string]string{"people.json": `["x"]`})
	require.Equal(t, ExitUsage, e.run("migrate", "claude", "data", "page"))
	require.Contains(t, e.err.String(), "people.json")
	require.Empty(t, s.AssetsOf("club"))
}

// An import has a largest size, so a collection goes in parts, each recorded.
func TestDataSplitsALargeCollection(t *testing.T) {
	s, e, dir := fakeClub(t)
	s.MaxImport = 400
	s.ImportRefuses = map[string]string{"b07": "the document is over maxDocBytes"}
	var lines strings.Builder
	for i := range 20 {
		fmt.Fprintf(&lines, `{"id":"b%02d","data":{"title":"Book %d"}}`+"\n", i, i)
	}
	write(t, dir, map[string]string{"data/books.jsonl": lines.String()})
	out := data(t, e)
	require.Len(t, s.Docs("club", "books"), 19)
	require.Len(t, stateOf(t, dir).Imported["books"], 19)
	require.Contains(t, out, "books/b07: the document is over maxDocBytes")
	for _, b := range s.ImportBodies {
		require.LessOrEqual(t, len(b), 400)
	}
}

func TestDataJSON(t *testing.T) {
	_, e, _ := fakeClub(t)
	out := data(t, e, "--json")
	var got struct {
		Drop        string
		DryRun      bool
		Uploads     struct{ Moved, Before int }
		Collections []struct {
			Name  string
			Moved int
			Left  string
		}
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	require.Equal(t, "club", got.Drop)
	require.Equal(t, 1, got.Uploads.Moved)
	require.Len(t, got.Collections, 3)
	require.Equal(t, "books", got.Collections[0].Name)
	require.Equal(t, 4, got.Collections[0].Moved)
	require.NotEmpty(t, got.Collections[1].Left, "private")
}

// The answer to an import can be lost after the import was made. The vote is then in the drop under the
// id it had there, and the next run, which knows whose it is, must not add it once more.
func TestDataFindsWhatALostAnswerLeft(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	write(t, dir, map[string]string{"data/votes.jsonl": `{"id":"` + boThere + `","data":{"book":"hunger"}}` + "\n"})
	before, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	data(t, e)
	require.Contains(t, stored(t, e, "votes"), boThere)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "migration.json"), before, 0o600))
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"}}`})
	data(t, e)
	got := stored(t, e, "votes")
	require.Len(t, got, 1)
	require.NotContains(t, got, boThere)
}

// Only the one a document is named after can be given it.
func TestDataSaysWhatIsGivenToNobody(t *testing.T) {
	s, e, dir := club(t)
	s.bob()
	write(t, dir, map[string]string{"data/votes.jsonl": `{"id":"mine_` + boThere + `","data":{"book":"hunger"}}` + "\n"})
	data(t, e)
	write(t, dir, map[string]string{"people.json": `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com"}}`})
	said := data(t, e)
	require.NotContains(t, said, "given to its member")
	require.Contains(t, said, "1 updated")
}

func TestDataSaysWhenAnEmailIsNobodysAndTheDocumentsAreGiven(t *testing.T) {
	_, e, dir := club(t)
	data(t, e)
	write(t, dir, map[string]string{"people.json": `{"` + adaThere + `":{"email":"nobody@example.com"}}`})
	require.Contains(t, data(t, e), "no member here has nobody@example.com")
}
