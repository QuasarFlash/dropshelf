package migrate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func leftIn(t *testing.T, kind string, f *Folder, s *State, files map[string]string) []Leftover {
	t.Helper()
	dir := folderOf(t, files)
	var names []string
	for name := range files {
		names = append(names, name)
	}
	s.Kind = kind
	left, err := claude{}.Left(f, s, dir, names)
	require.NoError(t, err)
	return left
}

// A dashboard's page runs only when a script it loads makes dash.
func TestADashboardsPageNeedsAScriptThatMakesDash(t *testing.T) {
	const draws = `<script>dash.data('x')</script>`
	for name, files := range map[string]map[string]string{
		"nothing makes it":              {"index.html": draws},
		"the script is not loaded":      {"index.html": draws, "dash-lite.js": "window.dash = {}"},
		"the script tag is a comment":   {"index.html": `<!-- <script src="dash-lite.js"></script> -->` + draws, "dash-lite.js": "window.dash = {}"},
		"another thing is named dash":   {"index.html": `<script>function line(d) { const dash = d.dashed ? '4 2' : null; return dash }</script>` + draws},
		"a comment says it":             {"index.html": "<script>// window.dash = the platform's\ndash.data('x')</script>"},
		"another page loads the script": {"index.html": draws, "old.html": `<script src="dash-lite.js"></script>`, "dash-lite.js": "window.dash = {}"},
	} {
		left := leftIn(t, ExportDashboard, &Folder{}, NewState(), files)
		require.Len(t, left, 1, name)
		require.Equal(t, "calls", left[0].Check, name)
		require.Equal(t, "index.html", left[0].File, name)
	}
	for name, files := range map[string]map[string]string{
		"a script before it":  {"index.html": `<script src="./dash-lite.js?v=2"></script>` + draws, "dash-lite.js": "window.dash = {}"},
		"from the root":       {"sub/index.html": `<script src="/js/dash.js"></script>` + draws, "js/dash.js": "globalThis.dash = {}"},
		"a script's own name": {"index.html": `<script src="a.js"></script>` + draws, "a.js": "const dash = { data() {} }"},
		"in the page":         {"index.html": `<script>window.dash = { data() {} }</script>` + draws},
		"an import":           {"index.html": `<script type="module">import dash from './mine.js'; dash.data('x')</script>`, "mine.js": "export default { data() {} }"},
		"a named import":      {"index.html": `<script type="module">import { dash } from './mine.js'; dash.data('x')</script>`, "mine.js": "export const dash = { data() {} }"},
		"what it imports":     {"index.html": `<script type="module" src="main.js"></script>`, "main.js": "import './mine.js'; dash.data('x')", "mine.js": "window.dash = {}"},
	} {
		require.Empty(t, leftIn(t, ExportDashboard, &Folder{}, NewState(), files), name)
	}
}

// A person's id that is written in the page is nobody's here, whether the move met it or not.
func TestAPersonsIDInThePageIsLeft(t *testing.T) {
	f := &Folder{}
	f.Artifact.ExportedBy = "u_x"
	s := NewState()
	s.IDs["u_testAda0000000000000001"] = "m1"
	left := leftIn(t, ExportAPI, f, s, map[string]string{
		"index.html": "<script>const ADA = 'u_testAda0000000000000001',\nOWNER = 'u_testCleo000000000000009'\nu_color_background_primary_hover = 1</script>",
	})
	require.Len(t, left, 2)
	require.Equal(t, []any{"ids", 1, false}, []any{left[0].Check, left[0].Line, left[0].Note})
	require.Contains(t, left[0].Msg, "m1")
	require.Equal(t, []any{"ids", 2, true}, []any{left[1].Check, left[1].Line, left[1].Note}, "a name in a library can look like one")
	require.Contains(t, left[1].Msg, "u_testCleo000000000000009")
}

func TestTheSameRuleIsItsValues(t *testing.T) {
	require.True(t, sameRule(`Was {"path": "a/{self}", "read": "view"} there`, `Was {"read":"view","path":"a/{self}"} there`))
	require.False(t, sameRule(`{"read":"view","write":"admin"}`, `{"read":"admin","write":"view"}`))
}

// A person who is only in the documents is known to be one, so their id in the page has to go.
func TestThePersonOfADocumentIsNoGuess(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude"}`, "site/a.js": "x()", "data/votes.jsonl": `{"id":"u_testCleo000000000000009","data":{}}`}))
	require.NoError(t, err)
	left := leftIn(t, ExportAPI, f, NewState(), map[string]string{"gl.js": "uniform mat4 u_worldInverseTranspose, u_modelViewProjectionMatrix\nif (me === 'u_testCleo000000000000009') x()"})
	require.Len(t, left, 2)
	require.Equal(t, []any{2, false}, []any{left[0].Line, left[0].Note})
	require.Equal(t, []any{1, true}, []any{left[1].Line, left[1].Note})
	require.Contains(t, left[1].Msg, "1 more")
}
