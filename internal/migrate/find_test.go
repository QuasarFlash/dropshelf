package migrate

import (
	"fmt"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testAPI is the page API the finder's tests look for.
var testAPI = API{Global: "claude", Use: "use", Refs: []string{"collection", "doc", "where", "orderBy", "server"}, Literals: []string{"/_blob/"}}

// seen is a Found as the tests compare it: the first argument of each segment, when any of it is text.
type seen struct {
	Cap, Chain, Args string
	Line, Col        int
	Bound            bool
}

func seenIn(file, src string) []seen {
	var out []seen
	for _, f := range Find(file, []byte(src), testAPI) {
		var args []string
		for i := range f.Chain {
			a := f.Arg(i, 0)
			if a.Value == "*" {
				a.Value = ""
			}
			args = append(args, a.Value)
		}
		out = append(out, seen{f.Cap, strings.Join(f.Chain, " "), strings.Join(args, ","), f.Line, f.Col, f.Bound})
	}
	return out
}

func TestFind(t *testing.T) {
	use := func(line, col int, bound bool) seen { return seen{"db", "use", "db", line, col, bound} }
	for _, c := range []struct {
		name, src string
		want      []seen
	}{
		{"bound db chain", "const db = await claude.use('db');\ndb.collection('books').orderBy('title').onSnapshot(f)", []seen{
			use(1, 18, true), {"db", "collection orderBy onSnapshot", "books,title,", 2, 1, true},
		}},
		{"assigned later", "let db;\ndb = await claude.use('db');\ndb.doc('a/b').get()", []seen{
			use(2, 12, true), {"db", "doc get", "a/b,", 3, 1, true},
		}},
		{"path built", "const db = await claude.use('db'); db.doc('votes/' + myId).set(x); db.doc(`votes/${id}/x`).get(); db.doc(p).get()", []seen{
			use(1, 18, true), {"db", "doc set", "votes/*,", 1, 36, true},
			{"db", "doc get", "votes/*/x,", 1, 68, true}, {"db", "doc get", ",", 1, 99, true},
		}},
		{"a name for a string", "const S = 'Demo', C = 'votes';\nconst mcp = await claude.use('mcp'); mcp.callTool(S, 't'); mcp.server(C + '/' + id)", []seen{
			{"mcp", "use", "mcp", 2, 19, true}, {"mcp", "callTool", "Demo", 2, 38, true}, {"mcp", "server", "votes/*", 2, 60, true},
		}},
		{"destructured", "const [db, user] = await Promise.all([claude.use('db'), claude.use('user')]); user.id()", []seen{
			use(1, 39, true), {"user", "use", "user", 1, 57, true}, {"user", "id", "", 1, 79, true},
		}},
		{"then", "claude.use('db').then(db => db.doc('a/b').get()); claude.use('db').then(function (d) { d.doc('c/d').get() })", []seen{
			use(1, 1, true), {"db", "doc get", "a/b,", 1, 29, true}, use(1, 51, true), {"db", "doc get", "c/d,", 1, 88, true},
		}},
		{"then on all", "Promise.all([claude.use('db')]).then(([store]) => { store.doc('a/b').get() })", []seen{
			use(1, 14, true), {"db", "doc get", "a/b,", 1, 53, true},
		}},
		{"unbound", "(await claude.use('db')).collection('x').add(r)", []seen{{"db", "collection add", "x,", 1, 8, false}}},
		{"unbound, its result named", "const c = (await claude.use('db')).collection('x'); c.add(r)", []seen{
			{"db", "collection", "x", 1, 18, false}, {"db", "collection add", "x,", 1, 53, true},
		}},
		{"passed on", "init(await claude.use('db'))", []seen{use(1, 12, false)}},
		{"path chosen", "const db = await claude.use('db'); db.doc(a ? 'x/' + b : 'y/z').get(); db.doc('x/' + f('a', b) + '/y/' + (c + d)).get()", []seen{
			use(1, 18, true), {"db", "doc get", ",", 1, 36, true}, {"db", "doc get", "x/*/y/*,", 1, 72, true},
		}},
		{"handed to a function", "const db = await claude.use('db'); if (!db) stop(); if (db) start(db); useEffect(() => {}, [db]); return db", []seen{
			use(1, 18, true), {"db", "", "", 1, 67, false}, {"db", "", "", 1, 106, false},
		}},
		{"handed on by a callback", "claude.use('db').then(d => setDb(d)); claude.use('user').then(setUser)", []seen{
			use(1, 1, true), {"db", "", "", 1, 34, false}, {"user", "use", "user", 1, 39, false},
		}},
		{"its methods taken out", "const db = await claude.use('db'); const {doc} = db; doc('a/b').get()", []seen{
			use(1, 18, true), {"db", "", "", 1, 50, false},
		}},
		{"on the window", "window.db = await claude.use('db'); function f() { db.doc('a/b').get() }", []seen{
			use(1, 19, true), {"db", "doc get", "a/b,", 1, 52, true},
		}},
		{"a reference kept", "const db = await claude.use('db');\nconst votes = db.collection('votes');\nvotes.doc(id).set(x); const mine = await votes.get(); mine.docs.map(f)", []seen{
			use(1, 18, true), {"db", "collection", "votes", 2, 15, true},
			{"db", "collection doc set", "votes,,", 3, 1, true}, {"db", "collection get", "votes,", 3, 42, true},
		}},
		{"another name for it", "const d = await claude.use('db'); const store = d; store.doc('a/b').get()", []seen{
			use(1, 17, true), {"db", "doc get", "a/b,", 1, 52, true},
		}},
		{"a property", "this.db = await claude.use('db'); this.db.doc('a/b').get(); other.db.doc('a/b').get()", []seen{
			use(1, 17, true), {"db", "doc get", "a/b,", 1, 35, true},
		}},
		{"guarded", "const db = window.claude ? await window.claude.use('db') : null; db?.doc('a/b')?.get()", []seen{
			use(1, 41, true), {"db", "doc get", "a/b,", 1, 66, true},
		}},
		{"optional and caught", "const db = await window.claude?.use?.('db').catch(() => null);\ndb.doc('a/b').get()", []seen{
			use(1, 25, true), {"db", "doc get", "a/b,", 2, 1, true},
		}},
		{"typed", "const db: DB | null = await (window as any).claude.use('db'); db!.doc('a/b').get()", []seen{
			use(1, 45, true), {"db", "doc get", "a/b,", 1, 63, true},
		}},
		{"minified", `const d=await claude.use("db");d.doc("a/b").delete()`, []seen{
			use(1, 15, true), {"db", "doc delete", "a/b,", 1, 32, true},
		}},
		{"a short name reused", `const d=await claude.use("db");d.collection("a").onSnapshot(s=>s.docs.map(d=>d.data()));function f(d){return d.x()}{let d=1;d.y()}`, []seen{
			use(1, 15, true), {"db", "collection onSnapshot", "a,", 1, 32, true},
		}},
		{"dynamic capability", "claude.use(name)", []seen{{"", "use", "", 1, 1, false}}},
		{"another member", "claude.complete('hi')", []seen{{"", "complete", "hi", 1, 1, false}}},
		{"by its key", "const db = await claude['use']('db'); db['doc']('a/b').get(); db[name]('x')", []seen{
			use(1, 18, true), {"db", "doc get", "a/b,", 1, 39, true}, {"db", "[]", "x", 1, 63, true},
		}},
		{"the global itself passed on", "const c = claude; c.use('db');\nstart(window.claude); const {use} = claude;", []seen{use(1, 19, false), {"", "", "", 2, 14, false}, {"", "", "", 2, 37, false}}},
		{"the global only tested", "if (window.claude) {} if (typeof claude !== 'undefined' && claude) {} const o = {claude: 1}; x = !!window.claude && y", nil},
		{"comment", "// claude.use('db')\n/* claude.use('db') */", nil},
		{"string and template", "const s = 'claude.use(\"db\")'; const t = `claude.use('db') ${1}`", nil},
		{"call inside a template", "`a ${ claude.use('db') } b`", []seen{use(1, 7, false)}},
		{"a template in a template", "`a ${ x ? `b ${ y } '` : '' } ' `; claude.use('db')", []seen{use(1, 36, false)}},
		{"url is not a comment", "const u = 'https://example.com'; claude.use('db')", []seen{use(1, 34, false)}},
		{"an apostrophe in JSX", "const p = <p>Don't</p>; claude.use('db')", []seen{use(1, 25, false)}},
		{"regex with a quote", "const r = /'/; claude.use('db')", []seen{use(1, 16, false)}},
		{"regex with a class", "const r = /[/'`]/g; claude.use('db')", []seen{use(1, 21, false)}},
		{"regex after a condition", "if (x) /'/.test(y); claude.use('db')", []seen{use(1, 21, false)}},
		{"division is not a regex", "const x = a / b; claude.use('db') / 2; y = f(1) / 2; z = i++ / 2; claude.use('db')", []seen{use(1, 18, false), use(1, 67, false)}},
		{"blob literal", "img.src = '/_blob/' + id; a.href = `/_blob/${id}`", []seen{{"", "/_blob/", "", 1, 11, false}, {"", "/_blob/", "", 1, 36, false}}},
		{"another object's method", "myclaude.use('db'); x.claude.use('db')", nil},
		{"characters before it", "const s = 'æøå€'; claude.use('db')", []seen{use(1, 19, false)}},
		{"nothing", "", nil},
		{"broken off", "const db = await claude.use('db'); db.doc(", []seen{use(1, 18, true), {"db", "doc", "", 1, 36, true}}},
		{"never closed", "const s = `abc; claude.use('db')", []seen{use(1, 17, false)}},
		{"in JSX, a slash between values", "const p = <p>{done} / {total} {xs.map(i => <b onClick={() => db.doc(i).delete()}>x</b>)}</p>; const db = await claude.use('db')", []seen{
			{"db", "doc delete", ",", 1, 62, true}, use(1, 112, true),
		}},
		{"in JSX, an apostrophe before a string", "const db = await claude.use('db'); const p = <p>Don't want it? {name}'s <b onClick={() => db.doc(id).set({note: ''})}>", []seen{
			use(1, 18, true), {"db", "doc set", ",", 1, 91, true},
		}},
		{"in JSX, slashes as text", "const db = await claude.use('db'); const p = <p>// live <b onClick={() => db.doc(id).delete()}/></p>", []seen{
			use(1, 18, true), {"db", "doc delete", ",", 1, 75, true},
		}},
		{"in JSX, a comment that never ends", "const p = <p>Accepts image/* files</p>; claude.use('db')", []seen{use(1, 41, false)}},
		{"a brace before a division", "const x = {a: 1}/2; claude.use('db'); z = 1/2", []seen{use(1, 21, false)}},
		{"a regex after a block", "if (x) {}\n/'/.test(y); claude.use('db')", []seen{use(2, 14, false)}},
		{"a loop's own variable", "const d = await claude.use('db'); for (const d of xs) d.remove(); for (let d = 0; d.x();) { d.y() } d.doc('a/b').get()", []seen{
			use(1, 17, true), {"db", "doc get", "a/b,", 1, 101, true},
		}},
		{"yield", "const db = yield claude.use('db'); db.doc('a/b').get()", []seen{use(1, 18, true), {"db", "doc get", "a/b,", 1, 36, true}}},
		{"destructured without const", "let db, user;\n[db, user] = await Promise.all([claude.use('db'), claude.use('user')]); db.doc('a/b').get()", []seen{
			use(2, 33, true), {"user", "use", "user", 2, 51, true}, {"db", "doc get", "a/b,", 2, 73, true},
		}},
		{"one of two values", "const db = await claude.use('db'); (a == null ? void 0 : db).doc('a/b').get(); (db || {}).doc('c/d').get(); ((await db) ?? x).doc('e/f').get(); (a, db).doc('g/h')", []seen{
			use(1, 18, true), {"db", "doc get", "a/b,", 1, 58, true}, {"db", "doc get", "c/d,", 1, 81, true}, {"db", "doc get", "e/f,", 1, 117, true},
			{"db", "", "", 1, 149, false},
		}},
		{"a class field", "class S { db = claude.use('db'); #u = claude.use('user'); async f() { (await this.db).collection('v').get(); (await this.#u).id() } }", []seen{
			use(1, 16, true), {"user", "use", "user", 1, 39, true}, {"db", "collection get", "v,", 1, 78, true}, {"user", "id", "", 1, 117, true},
		}},
		{"methods taken out in a callback", "claude.use('db').then(({collection}) => collection('v').get())", []seen{use(1, 1, false)}},
		{"a method of the object given a name", "const ask = window.claude && window.claude.use; ask('db')", []seen{{"", "use", "", 1, 37, false}}},
		{"a guard on the method", "if (window.claude && window.claude.use) {} if (typeof window.claude.use === 'function') {} if (!window.claude?.use) {}", nil},
	} {
		t.Run(c.name, func(t *testing.T) { require.Equal(t, c.want, seenIn("a.js", c.src)) })
	}
}

// The object can be reached by other names than its own. Each of these is the same call.
func TestFindReachesTheObject(t *testing.T) {
	for _, src := range []string{
		"const claude = window.claude; const db = await claude.use('db'); db.doc('a/b').get()",
		"function f() { const claude = window.claude || {}; const db = claude.use('db'); db.doc('a/b').get() }",
		"const { claude } = window; const db = await claude.use('db'); db.doc('a/b').get()",
		"const { claude: c } = window; const db = await c.use('db'); db.doc('a/b').get()",
		"let claude; claude = window.claude; const db = await claude.use('db'); db.doc('a/b').get()",
		"declare const claude: any; const db = await claude.use('db'); db.doc('a/b').get()",
		"const db = await window['claude'].use('db'); db.doc('a/b').get()",
		"const db = await globalThis?.[\"claude\"]?.use('db'); db.doc('a/b').get()",
		"const w = window as any; const db = await w.claude.use('db'); db.doc('a/b').get()",
		"async function f(claude) { const db = await claude.use('db'); db.doc('a/b').get() }",
		"const claude = client(); const db = await claude.use('db'); db.doc('a/b').get()",
	} {
		t.Run(src, func(t *testing.T) {
			got := seenIn("a.ts", src)
			require.Len(t, got, 2)
			require.Equal(t, []any{"db", "use", true, "doc get"}, []any{got[0].Cap, got[0].Chain, got[0].Bound, got[1].Chain})
		})
	}
	require.Empty(t, seenIn("a.js", "const claude = { name: 'Claude' }; claude.greet(); show(claude)"), "a page's own object of the name")
}

func TestFindReportsTheMembersOfAnObject(t *testing.T) {
	api := testAPI
	api.Refs, api.Objects = append([]string{"me"}, api.Refs...), []string{"me"}
	for src, want := range map[string][]string{
		"const me = await user.me(); if (me.isOwner) x(me.id)":      {"me", "me isOwner", "me id"},
		"const { id, isOwner: mine } = await user.me();":            {"me id", "me isOwner", "me"},
		"const me = await user.me(); const { isOwner } = me;":       {"me", "me isOwner"},
		"user.me().then(me => me.isOwner)":                          {"me", "me isOwner"},
		"user.me().then(({ isOwner }) => x(isOwner))":               {"me", "me isOwner"},
		"user.me().then(setMe)":                                     {"me *"},
		"render(await user.me())":                                   {"me *"},
		"const me = await user.me(); render(me)":                    {"me", "me *"},
		"const x = (await user.me()).isOwner; f(user)(me).isOwner;": {"me isOwner", ""},
	} {
		var got []string
		for _, f := range Find("a.js", []byte("const user = await claude.use('user'); "+src), api)[1:] {
			got = append(got, strings.Join(f.Chain, " "))
		}
		require.Equal(t, want, got, src)
	}
}

func TestFindInHTML(t *testing.T) {
	use := func(line, col int, bound bool) seen { return seen{"db", "use", "db", line, col, bound} }
	blob := func(line, col int) seen { return seen{"", "/_blob/", "", line, col, false} }
	for _, c := range []struct {
		name, src string
		want      []seen
	}{
		{"inline script", "<p>claude.use('db')</p>\n<script>\nclaude.use('db')\n</script>", []seen{use(3, 1, false)}},
		{"script ends in a string", "<script>const s = '</script><script>claude.use('db')</script>", []seen{use(1, 37, false)}},
		{"json script skipped", `<script type="application/json">{"a":"claude.use('db')"}</script>`, nil},
		{"json that is not a string", `<script type="importmap">claude.use('db')</script>`, nil},
		{"module", "<SCRIPT type=module>claude.use('db')</SCRIPT>", []seen{use(1, 21, false)}},
		{"a script elsewhere", "<script src='a.js'>claude.use('db')</script>", nil},
		{"a commented script", "<!-- <script>claude.use('db')</script> --><p>", nil},
		{"two scripts share names", "<script>let db;\nclaude.use('db').then(d => { db = d; });</script><script>db.doc('a/b').get()</script>", []seen{
			use(2, 1, true), {"db", "doc get", "a/b,", 2, 58, true},
		}},
		{"a broken script does not hide the next", "<script>const a = {</script>\n<script>claude.use('db')</script>", []seen{use(2, 9, false)}},
		{"an inline handler", "<script>let db; claude.use('db').then(d => { db = d })</script>\n<button onclick=\"db.doc('a/b').delete()\">x</button>", []seen{
			use(1, 17, true), {"db", "doc delete", "a/b,", 2, 18, true},
		}},
		{"a blob in markup and in a style", "<img src=\"/_blob/abc\">\n<style>b { background: url(/_blob/def) }</style><p>about /_blob/ paths</p>", []seen{blob(1, 11), blob(2, 28)}},
		{"a greater-than in an attribute", "<p title=\"a > b <script>\">x</p><script>claude.use('db')</script>", []seen{use(1, 40, false)}},
		{"a framework's attributes", "<div x-data=\"{ db: null }\" x-init=\"db = await claude.use('db')\">\n<b @click=\"db.doc('a/b').delete()\" :title=\"db.doc('c/d').path\" v-on:x=\"db.doc('e/f').get()\">", []seen{
			use(1, 47, true), {"db", "doc delete", "a/b,", 2, 12, true}, {"db", "doc path", "c/d,", 2, 44, true}, {"db", "doc get", "e/f,", 2, 72, true},
		}},
		{"a framework's object", "<div x-data=\"{ db: null, async init() { this.db = await claude.use('db') } }\"><b @click=\"db.doc('a/b').delete()\">", []seen{
			use(1, 57, true), {"db", "doc delete", "a/b,", 1, 90, true},
		}},
		{"a javascript link", "<a href=\"javascript:claude.use('db')\">", []seen{use(1, 21, false)}},
		{"a page in a frame", "<iframe srcdoc=\"<script>claude.use('db')</script>\">", []seen{use(1, 25, false)}},
		{"comments that end early", "<!--><script>claude.use('db')</script><!-- x --!><script>claude.use('db')</script>", []seen{use(1, 14, false), use(1, 58, false)}},
		{"a title in a drawing", "<svg><title/><style/></svg><script>claude.use('db')</script><title>a <script></title>", []seen{use(1, 36, false)}},
	} {
		t.Run(c.name, func(t *testing.T) { require.Equal(t, c.want, seenIn("index.html", c.src)) })
	}
}

func TestFindInCSSLooksForLiteralsOnly(t *testing.T) {
	require.Equal(t, []seen{{"", "/_blob/", "", 2, 9, false}}, seenIn("a.css", "/* '/_blob/' */ b {\n x: url(/_blob/x); content: 'claude.use()' }"))
}

func TestFindText(t *testing.T) {
	src := "const db = await claude.use('db');\ndb.collection('books')\n  .onSnapshot(snap => {\n    render(snap);\n  });\nconst v = db.collection('v');\nv.add(" + strings.Repeat("x", 200) + ")"
	var texts []string
	for _, f := range Find("a.js", []byte(src), testAPI) {
		texts = append(texts, f.Text)
	}
	require.Equal(t, []string{
		"claude.use('db')", "db.collection('books') .onSnapshot(snap => { …", "db.collection('v')", "v.add(" + strings.Repeat("x", 113) + "…",
	}, texts)
}

// A page is a stranger's text: no input may take the finder more than a moment, or stop it.
func TestFindStaysFastOnHostileInput(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(4 << 20)) // what nests ends the process when it is followed all the way
	for name, src := range map[string]string{
		"open templates": strings.Repeat("`${", 50_000),
		"open brackets":  strings.Repeat("([{", 50_000),
		"quotes":         strings.Repeat("'\"/", 50_000),
		"chains":         "const db = await claude.use('db');" + strings.Repeat("db.doc('a/b').get();", 20_000),
		"names":          "const a0 = await claude.use('db');" + strings.Repeat("a = a0; a0 = a;", 20_000),
		"nested calls":   "const db = await claude.use('db');" + strings.Repeat("db.doc(", 20_000),
		"script tags":    strings.Repeat("<script>", 50_000),
		"arrows":         strings.Repeat("a=>", 50_000),
		"assignments":    strings.Repeat("a=", 100_000),
		"callbacks":      "claude.use('db')" + strings.Repeat(".then(a)", 100_000),
		"classes":        strings.Repeat("/[", 200_000),
		"escapes":        strings.Repeat("'\\", 200_000),
		"deep patterns":  "let " + strings.Repeat("[", 100_000) + "a" + strings.Repeat("]", 100_000) + "=b",
		"deep questions": "b = " + strings.Repeat("a?(", 100_000) + "a" + strings.Repeat(")", 100_000),
		"deep frames":    "</script>" + strings.Repeat("<iframe srcdoc='<p>", 50_000),
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			Find("index.html", []byte("<script>"+src+"</script>"), testAPI)
			Find("a.js", []byte(src), testAPI)
			require.Less(t, time.Since(start), 10*time.Second)
		})
	}
}

func TestFindAllFollowsNamesBetweenFiles(t *testing.T) {
	found := FindAll([]SourceFile{
		{"api.js", []byte("export const db = await claude.use('db'); const u = await claude.use('user'); export { u as user };")},
		{"app.js", []byte("import { db as store, user } from './api.js';\nstore.doc('a/b').get(); user.id();")},
		{"list.js", []byte("import * as api from './api.js';\napi.db.collection('c').get();")},
		{"old.js", []byte("function f() { db.doc('a/b').get() } function g(db) { db.doc('a/b').get() }")},
	}, testAPI)
	var got []string
	for _, f := range found {
		got = append(got, fmt.Sprintf("%s:%d:%d %s %s %v", f.File, f.Line, f.Col, f.Cap, strings.Join(f.Chain, " "), f.Bound))
	}
	require.Equal(t, []string{
		"api.js:1:25 db use true", "api.js:1:59 user use true",
		"app.js:2:1 db doc get true", "app.js:2:25 user id true",
		"list.js:2:1 db collection get true",
		"old.js:1:16 db doc get true",
	}, got)
}
