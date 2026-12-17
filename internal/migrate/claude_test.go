package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// claudeSites are the sites of a page whose files are given by name.
func claudeSites(t *testing.T, files map[string]string) []CallSite {
	t.Helper()
	dir := folderOf(t, files)
	names, err := CodeFiles(dir)
	require.NoError(t, err)
	sites, err := claude{}.Sites(dir, names)
	require.NoError(t, err)
	return sites
}

// site is the one site of a script that is not its script element.
func site(t *testing.T, js string) CallSite {
	t.Helper()
	sites := claudeSites(t, map[string]string{"a.js": js})
	require.NotEmpty(t, sites)
	return sites[len(sites)-1]
}

// wantSites compares without the sentences: the expected files hold what each call is, and the
// table's own words are read in the report's tests.
func wantSites(t *testing.T, name string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name, "expected-sites.json"))
	require.NoError(t, err)
	var want []CallSite
	require.NoError(t, json.Unmarshal(b, &want))
	root := filepath.Join("testdata", name, "site")
	files, err := CodeFiles(root)
	require.NoError(t, err)
	got, err := claude{}.Sites(root, files)
	require.NoError(t, err)
	for i := range got {
		require.NotEmpty(t, got[i].Becomes, "%+v", got[i])
		got[i].Becomes = ""
	}
	require.Equal(t, want, got)
}

func TestClaudeSitesMatchTheBookClub(t *testing.T) { wantSites(t, "bookclub") }

func TestClaudeSitesMatchTheIssueDesk(t *testing.T) { wantSites(t, "issuedesk") }

func TestClaudeFindsNothingOnAPlainPage(t *testing.T) {
	require.Empty(t, claudeSites(t, map[string]string{"index.html": "<script>const claude_ = 1; // claude.use('db')\n</script>"}))
}

func TestClaudeRows(t *testing.T) {
	db := "const db = await claude.use('db'); "
	user := "const user = await claude.use('user'); "
	mcp := "const mcp = await claude.use('mcp'); "
	for _, c := range []struct{ js, row, kind, becomes string }{
		{db + "db.collection('a').get()", "db.collection.get", KindMapped, "all("},
		{db + "db.collection('a').where('x', '==', 1).limit(5).onSnapshot(f)", "db.collection.onSnapshot", KindMapped, "eq"},
		{db + "db.collection('a').add(x)", "db.collection.add", KindMapped, "create("},
		{db + "db.collection('a').doc(id).set(x)", "db.doc.set", KindMapped, "put("},
		{db + "db.doc('a/b').collection('c').add(x)", "db.collection.add", KindMapped, "create("},
		{db + "db.doc('a/b').update(x)", "db.doc.update", KindMapped, "patch("},
		{db + "db.doc('a/b').onSnapshot(f)", "db.doc.onSnapshot", KindMapped, "sync("},
		{db + "db.doc('a/b').acquire({})", "db.doc.acquire", KindLost, ""},
		{db + "const votes = db.collection('votes')", "db.collection", KindMapped, "dropshelf.db.collection("},
		{db + "db[name]('a')", "", KindUnresolved, ""},
		{db + "db.somethingNew()", "", KindUnresolved, ""},
		{db + "db.collection('a').somethingNew()", "", KindUnresolved, ""},
		{db + "init(db)", "", KindUnresolved, ""},
		{user + "user.id()", "user.id", KindMapped, "me()"},
		{user + "const me = await user.me(); me.isOwner", "user.isOwner", KindDecision, "canEdit"},
		{user + "const me = await user.me(); me.name", "user.name", KindMapped, "name"},
		{user + "user.canEdit()", "user.canEdit", KindDecision, "canEdit"},
		{user + "user.can('data.write')", "user.can", KindDecision, "canEdit"},
		{user + "user.search('a')", "user.search", KindLost, ""},
		{mcp + "mcp.callTool('S', 't', {})", "mcp.callTool", KindDecision, "queries.yaml"},
		{mcp + "const s = await mcp.server('S'); s.list_issues({})", "mcp.callTool", KindDecision, "queries.yaml"},
		{mcp + "mcp.listTools()", "mcp.listTools", KindLost, ""},
		{"init(await claude.use('db'))", "", KindUnresolved, ""},
		{"claude.use(name)", "", KindUnresolved, ""},
		{"start(window.claude)", "", KindUnresolved, ""},
		{"const x = await claude.use('brandnew')", "", KindUnresolved, ""},
		{"const room = await claude.use('room'); room.send(1)", "capability.room", KindDecision, ""},
		{"start(await claude.use('sample'))", "capability.sample", KindDecision, ""},
		{"const d = await claude.use('downloads'); d.save({ filename: 'a.csv', data })", "downloads.save", KindMapped, "a.download = filename"},
		{"const a = await claude.use('artifact'); a.publish(html)", "capability.artifact", KindDecision, "put('state', x)"},
		{"const a = await claude.use('self'); a.publish(html)", "capability.artifact", KindDecision, "put('state', x)"},
		{"const ui = await claude.use('ui'); ui.share({ at: b, change })", "ui.share", KindLost, "Claude's"},
		// What is not the same here has to be said, or a page rewritten by the table loses data.
		{db + "db.doc('a/b').update(x)", "db.doc.update", KindMapped, "whole"},
		{db + "db.doc('a/b').update(x)", "db.doc.update", KindMapped, "createdAt"},
		{db + "db.doc('a/b').set(x)", "db.doc.set", KindMapped, "createdAt"},
		{db + "db.collection('a').add(x)", "db.collection.add", KindMapped, "createdAt"},
		{db + "db.doc('a/b').delete()", "db.doc.delete", KindMapped, "404"},
		{db + "db.doc('a/b').onSnapshot(f)", "db.doc.onSnapshot", KindMapped, "['id', 'eq', id]"},
		{db + "db.collection('a').limit(5).get()", "db.collection.get", KindMapped, "list({"},
		{db + "db.collection('a').limit(5).onSnapshot(f)", "db.collection.onSnapshot", KindMapped, "cut the list"},
		{db + "db.collection('a').where('tags', 'array-contains', 'x').onSnapshot(f)", "db.collection.onSnapshot", KindLost, "array-contains"},
		{db + "db.collection('a').where('t', 'not-in', []).where('a', '==', 1).get()", "db.collection.get", KindLost, "not-in"},
		{db + "db.collection('a').where('t', op, 1).get()", "", KindUnresolved, "where"},
		{user + "const { id, isOwner } = await user.me()", "user.me", KindMapped, "canEdit"},
		{user + "render(await user.me())", "user.me.*", KindDecision, "canEdit"},
		{mcp + "mcp.callTool('S', 't', {})", "mcp.callTool", KindDecision, "res.result"},
		{"const a = await claude.use('assets')", "claude.use", KindMapped, "canEdit"},
	} {
		t.Run(c.js, func(t *testing.T) {
			s := site(t, c.js)
			require.Equal(t, []string{c.row, c.kind}, []string{s.Row, s.Kind}, s.Call)
			require.Contains(t, s.Becomes, c.becomes)
			require.NotEmpty(t, s.Becomes)
		})
	}
}

func TestClaudeAsksForAModule(t *testing.T) {
	page := func(tag, more string) []CallSite {
		var out []CallSite
		for _, s := range claudeSites(t, map[string]string{
			"index.html": "<p>\n" + tag + "await claude.use('db')</script>" + more, "js/app.js": "const db = await claude.use('db');", "js/other.js": "x()",
		}) {
			if s.Row == "script.module" {
				out = append(out, s)
			}
		}
		return out
	}
	got := page("<script>", "")
	require.Len(t, got, 1)
	require.Equal(t, []any{"index.html", 2, 1, "<script>", KindMapped}, []any{got[0].File, got[0].Line, got[0].Col, got[0].Call, got[0].Kind})
	require.Contains(t, got[0].Becomes, "/_dropshelf/dropshelf.js")
	require.NotContains(t, got[0].Becomes, "inline")

	got = page("<script>", `<button onclick="vote()">`)
	require.Contains(t, got[0].Becomes, "inline", "handlers stop seeing a module's names")

	require.Empty(t, page(`<script type="module">`, ""))

	got = page(`<script type="module">`, `<script src="./js/app.js?v=2"></script><script src="js/other.js"></script><script src="https://example.com/js/app.js"></script>`)
	require.Len(t, got, 1, "the script that holds the call, and no other")
	require.Equal(t, `<script src="./js/app.js?v=2">`, got[0].Call)
}

// What becomes of these needs no client, so their script can stay as it is.
func TestClaudeAsksForNoModuleWithoutTheClient(t *testing.T) {
	for _, js := range []string{"const d = await claude.use('downloads'); d.save({})", "const ui = await claude.use('ui'); ui.share({})"} {
		for _, s := range claudeSites(t, map[string]string{"index.html": "<script>" + js + "</script>"}) {
			require.NotEqual(t, "script.module", s.Row, js)
		}
	}
}

// Claude draws its own buttons where a page has these tags. Here they are tags like any other.
func TestClaudeFindsItsTags(t *testing.T) {
	var got [][]any
	for _, s := range claudeSites(t, map[string]string{
		"index.html": "<!-- <claude-share> -->\n<claude-header class=\"a\"><b>Votes</b>\n<Claude-Share hidden><button>Share</button></claude-share></claude-header><claude-other>", "a.css": "claude-share { color: red }",
	}) {
		got = append(got, []any{s.Line, s.Call, s.Row, s.Kind})
		require.Contains(t, s.Becomes, "keep what is inside")
	}
	require.Equal(t, [][]any{{2, "<claude-header>", "ui.tag", KindLost}, {3, "<claude-share>", "ui.tag", KindLost}}, got)
}

func TestRegistryKnowsClaudeOnly(t *testing.T) {
	require.Equal(t, []string{"claude"}, Names())
	s, ok := Lookup("claude")
	require.True(t, ok)
	require.Equal(t, "Claude artifacts", s.Title())
	require.Contains(t, s.Steps(), "dropshelf migrate claude scan")
	_, ok = Lookup("codex")
	require.False(t, ok)
}

func TestClaudeReportsAnOwnerCheckTakenApart(t *testing.T) {
	var rows []string
	for _, s := range claudeSites(t, map[string]string{"a.js": "const user = await claude.use('user'); const { id, isOwner } = await user.me();"}) {
		rows = append(rows, s.Row)
	}
	require.Equal(t, []string{"claude.use", "user.id", "user.isOwner", "user.me"}, rows)
}

func TestClaudeUploadsInMarkupAreAddresses(t *testing.T) {
	for _, s := range claudeSites(t, map[string]string{
		"index.html": `<img src="/_blob/abc"><style>b { background: url(/_blob/def) }</style>`, "a.css": "b { background: url(/_blob/def) }",
	}) {
		require.Equal(t, "blob", s.Row)
		require.Contains(t, s.Becomes, "/_dropshelf/assets/")
		require.NotContains(t, s.Becomes, "assets.url(")
	}
}

func TestClaudeSaysWhatAModuleBreaks(t *testing.T) {
	module := func(files map[string]string) string {
		for _, s := range claudeSites(t, files) {
			if s.Row == "script.module" {
				return s.Becomes
			}
		}
		t.Fatal("no script.module site")
		return ""
	}
	call := "await claude.use('db');"
	require.Contains(t, module(map[string]string{"index.html": "<script>" + call + "el.innerHTML = `<button onclick=\"vote(1)\">`</script>"}), "inline")
	require.Contains(t, module(map[string]string{"index.html": "<script>" + call + "</script><script>go()</script>"}), "other scripts")
	require.NotContains(t, module(map[string]string{"index.html": "<script>" + call + "</script>"}), "other scripts")
	require.Contains(t, module(map[string]string{"index.html": "<script type='text/babel'>" + call + "</script>"}), "JSX")
	require.NotEmpty(t, module(map[string]string{"sub/page.html": "<script src='/js/app.js'></script>", "js/app.js": call}))
}

// reference is the skill's guide: its code before a page is rewritten, its code after, and its prose.
func reference(t *testing.T) (before, after []string, prose, all string) {
	t.Helper()
	b, err := os.ReadFile("../cli/skill/dropshelf-cli/references/migrate-claude.md")
	require.NoError(t, err)
	var text strings.Builder
	for i, part := range strings.Split(string(b), "```") {
		code, js := strings.CutPrefix(part, "js\n")
		if i%2 == 0 || !js {
			text.WriteString(part)
			continue
		}
		was, is, found := strings.Cut(code, "// after")
		require.True(t, found && strings.HasPrefix(was, "// before"), "a sample shows both: %s", code)
		before, after = append(before, was), append(after, is)
	}
	return before, after, text.String(), string(b)
}

// What a page can call is explained in the skill's reference too, each with what it is here: as a call
// the scan finds in what was there before, or in words.
func TestTheReferenceNamesEveryCall(t *testing.T) {
	before, after, prose, _ := reference(t)
	page := strings.ReplaceAll(strings.Join(before, "\n"), "return; }", "}")
	found := map[string]bool{}
	for _, s := range claudeSites(t, map[string]string{"a.js": page}) {
		require.NotEqual(t, KindUnresolved, s.Kind, "%s at line %d", s.Call, s.Line)
		for key := s.Row; key != ""; key = key[:max(strings.LastIndex(key, "."), 0)] {
			found[key] = true // db.doc is shown where db.doc.get is
		}
	}
	for _, r := range claudeRows {
		call := strings.TrimSuffix(r.Key, ".*") + "("
		if i := strings.LastIndex(call, "."); strings.HasPrefix(call, "db.") {
			call = call[i+1:]
		} else if r.Key == "ui.tag" {
			call = "<" + claudeTags[0] + ">"
		}
		require.True(t, found[r.Key] || strings.Contains(prose, call), r.Key)
	}
	for _, name := range claudeNoCounterpart {
		require.Contains(t, prose, "`"+name+"`")
	}
	for _, code := range after {
		require.Empty(t, claudeSites(t, map[string]string{"a.js": code}), code)
	}
}

// Its artifact.json is one the scan takes.
func TestTheReferencesArtifactIsRead(t *testing.T) {
	_, _, _, all := reference(t)
	_, rest, _ := strings.Cut(all, "```json\n")
	sample, _, _ := strings.Cut(rest, "```")
	sum := sha256.Sum256([]byte("x"))
	sample = strings.NewReplacer("<upload id>", "abc", "<as the tool says>", hex.EncodeToString(sum[:])).Replace(sample)
	dir := folderOf(t, map[string]string{"artifact.json": sample, "site/index.html": "<h1>x</h1>", "assets/abc.png": "x"})
	f, err := Open(dir)
	require.NoError(t, err)
	_, err = claude{}.Plan(f)
	require.NoError(t, err)
}
