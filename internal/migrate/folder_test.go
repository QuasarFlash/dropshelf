package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// folderOf writes a folder for a test: a path inside it to a file's text.
func folderOf(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o644))
	}
	return dir
}

func folderError(t *testing.T, err error) *FolderError {
	t.Helper()
	var fe *FolderError
	require.ErrorAs(t, err, &fe)
	return fe
}

func TestOpenReadsTheArtifact(t *testing.T) {
	f, err := Open("testdata/bookclub")
	require.NoError(t, err)
	require.Equal(t, "claude", f.Artifact.Source)
	require.Equal(t, "Book club picks", f.Artifact.Title)
	require.Equal(t, "u_testAda0000000000000001", f.Artifact.ExportedBy)
	require.Equal(t, "site", f.Root())
	require.Len(t, f.Artifact.Assets, 1)
	require.Equal(t, "image/png", f.Artifact.Assets[0].ContentType)
}

func TestOpenNamesWhatIsMissing(t *testing.T) {
	_, err := Open(t.TempDir())
	require.Equal(t, "artifact.json", folderError(t, err).File)

	_, err = Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude"}`}))
	require.Equal(t, "site", folderError(t, err).File)

	_, err = Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude","type":"Data"}`, "site/index.html": ""}))
	require.Equal(t, "files", folderError(t, err).File)

	_, err = Open(folderOf(t, map[string]string{"artifact.json": `{"source":`, "site/index.html": ""}))
	require.Equal(t, "artifact.json", folderError(t, err).File)
}

// A typed artifact is only named and left alone, so nothing of it has to be saved.
func TestOpenTakesATypedArtifactWithNoFiles(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude","type":"Slides"}`}))
	require.NoError(t, err)
	files, err := f.Files()
	require.NoError(t, err)
	require.Empty(t, files)
}

// The folder is written by an agent from what another platform answered: an upload's file must be in it.
func TestOpenRefusesAnAssetOutsideTheFolder(t *testing.T) {
	_, err := Open(folderOf(t, map[string]string{
		"artifact.json":   `{"source":"claude","assets":[{"id":"a","file":"../secrets.txt"}]}`,
		"site/index.html": "",
	}))
	fe := folderError(t, err)
	require.Equal(t, "artifact.json", fe.File)
	require.Contains(t, fe.Msg, "../secrets.txt")
}

func TestFilesListsPagesAndScripts(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "", "site/js/app.mjs": "", "site/b.JS": "",
		"site/style.css": "", "site/.dropshelf/base/old.js": "", "site/node_modules/x/x.js": "", "site/photo.png": "", "site/app.ts": "",
	}))
	require.NoError(t, err)
	files, err := f.Files()
	require.NoError(t, err)
	require.Equal(t, []string{"app.ts", "b.JS", "index.html", "js/app.mjs", "style.css"}, files)
}

func TestDocsKeysNestedAndPrivatePaths(t *testing.T) {
	f, err := Open("testdata/bookclub")
	require.NoError(t, err)
	docs, err := f.Docs()
	require.NoError(t, err)
	require.Len(t, docs["books"], 4)
	require.Len(t, docs["votes"], 1)
	require.Equal(t, json.Number("1797375600000"), docs["votes"][0].Data["at"], "a number keeps every digit")
	private := docs["data/users/u_testAda0000000000000001"]
	require.Len(t, private, 1)
	require.Equal(t, "hunger", private[0].ID)
	require.True(t, private[0].Private)
	require.False(t, docs["votes"][0].Private)

	f, err = Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "",
		"data/boards/b1/cards.jsonl": `{"id":"c1","data":{"t":1}}` + "\n\n",
		"data/_private.jsonl":        `{"id":"d1","path":"data/users/u_x/habits/days","data":{}}`,
	}))
	require.NoError(t, err)
	docs, err = f.Docs()
	require.NoError(t, err)
	require.Len(t, docs["boards/b1/cards"], 1)
	require.Len(t, docs["data/users/u_x/habits/days"], 1, "a private line may name its collection instead of itself")
}

func TestDocsNamesTheBadLine(t *testing.T) {
	for name, c := range map[string]struct {
		line, msg string
	}{
		"not JSON":     {"not json", "not a JSON"},
		"no id":        {`{"data":{"a":1}}`, "no id"},
		"no data":      {`{"id":"x"}`, "no data"},
		"data a list":  {`{"id":"x","data":[1]}`, "not a JSON"},
		"two in a row": {`{"id":"x","data":{}} {"id":"y","data":{}}`, "not a JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := Open(folderOf(t, map[string]string{
				"artifact.json": `{"source":"claude"}`, "site/index.html": "",
				"data/votes.jsonl": `{"id":"a","data":{}}` + "\n" + c.line + "\n",
			}))
			require.NoError(t, err)
			_, err = f.Docs()
			fe := folderError(t, err)
			require.Equal(t, "data/votes.jsonl", fe.File)
			require.Equal(t, 2, fe.Line)
			require.Contains(t, fe.Msg, c.msg)
		})
	}
}

func TestDocsNamesAPrivateLineWithNoPath(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "", "data/_private.jsonl": `{"id":"a","data":{}}`,
	}))
	require.NoError(t, err)
	_, err = f.Docs()
	require.Contains(t, folderError(t, err).Msg, "no path")
}

// Privacy is decided by where a document was kept, so a path that is not plainly one is refused.
func TestDocsRefusesAPrivatePathItCannotTrust(t *testing.T) {
	for _, p := range []string{
		"votes/d1", "data/users/../../votes/d1", "users/u_x/d1", "data/users/u_x/habits", "data/users//d1", "/", "data/users/u_x/a/d1",
		"data/users/d1", "data/users/./d1",
	} {
		t.Run(p, func(t *testing.T) {
			f, err := Open(folderOf(t, map[string]string{
				"artifact.json": `{"source":"claude"}`, "site/index.html": "",
				"data/_private.jsonl": `{"id":"d1","path":"` + p + `","data":{}}`,
			}))
			require.NoError(t, err)
			_, err = f.Docs()
			fe := folderError(t, err)
			require.Equal(t, 1, fe.Line)
			require.Contains(t, fe.Msg, p)
		})
	}
}

// An agent may save what it fetched as one JSON list. Skipping the file would lose its documents
// without a word.
func TestDocsRefusesAFileThatIsNotLines(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "", "data/votes.json": `[]`, "data/.DS_Store": "x",
	}))
	require.NoError(t, err)
	_, err = f.Docs()
	fe := folderError(t, err)
	require.Equal(t, "data/votes.json", fe.File)
	require.Contains(t, fe.Msg, ".jsonl")

	f, err = Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "", "data/votes.JSONL": `{"id":"a","data":{}}`,
	}))
	require.NoError(t, err)
	docs, err := f.Docs()
	require.NoError(t, err)
	require.Len(t, docs["votes"], 1)
}

// Two pages of a listing can overlap: the same document twice is one, and two that differ are an error.
func TestDocsTakesARepeatOnce(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "",
		"data/votes.jsonl": `{"id":"a","data":{"n":1}}` + "\n" + `{"id":"a","data":{"n":1},"version":2}`,
	}))
	require.NoError(t, err)
	docs, err := f.Docs()
	require.NoError(t, err)
	require.Len(t, docs["votes"], 1)

	f, err = Open(folderOf(t, map[string]string{
		"artifact.json": `{"source":"claude"}`, "site/index.html": "",
		"data/votes.jsonl": `{"id":"a","data":{"n":1}}` + "\n" + `{"id":"a","data":{"n":2}}`,
	}))
	require.NoError(t, err)
	_, err = f.Docs()
	require.Equal(t, 2, folderError(t, err).Line)
}

// A link would hide code from the scan, or bring in a file from outside the folder.
func TestALinkInTheFolderIsRefused(t *testing.T) {
	outside := folderOf(t, map[string]string{"index.html": "x", "votes.jsonl": `{"id":"a","data":{}}`})
	for name, link := range map[string]string{
		"site": "", "site/more": "", "site/a.html": "index.html", "data": "", "data/votes.jsonl": "votes.jsonl", "assets/a.png": "index.html",
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"artifact.json": `{"source":"claude","assets":[{"id":"a","file":"assets/a.png"}]}`, "site/index.html": ""}
			if name == "site" {
				delete(files, "site/index.html")
			}
			dir := folderOf(t, files)
			at := filepath.Join(dir, filepath.FromSlash(name))
			require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(outside, link), at))
			f, err := Open(dir)
			if err == nil {
				_, err = f.Files()
			}
			if err == nil {
				_, err = f.Docs()
			}
			require.Contains(t, folderError(t, err).Msg, "link")
		})
	}
}

func TestOpenRefusesWhatIsNotAnExport(t *testing.T) {
	for name, text := range map[string]string{
		"null": `null`, "no source": `{"title":"x"}`,
		"an asset with no id":        `{"source":"claude","assets":[{"file":"assets/a.png"}]}`,
		"another file of the folder": `{"source":"claude","assets":[{"id":"a","file":"assets/../people.json"}]}`,
		"an asset with no file":      `{"source":"claude","assets":[{"id":"a","file":"."}]}`,
		"two assets with one id":     `{"source":"claude","assets":[{"id":"a","file":"assets/a.png"},{"id":"a","file":"assets/b.png"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Open(folderOf(t, map[string]string{"artifact.json": text, "site/index.html": ""}))
			require.Equal(t, "artifact.json", folderError(t, err).File)
		})
	}
	_, err := Open(filepath.Join(folderOf(t, map[string]string{"a": ""}), "a"))
	require.Equal(t, "artifact.json", folderError(t, err).File)
}

func TestAByteOrderMarkIsSkipped(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{
		"artifact.json": "\ufeff" + `{"source":"claude"}`, "site/index.html": "", "data/a.jsonl": "\ufeff" + `{"id":"a","data":{}}`,
	}))
	require.NoError(t, err)
	docs, err := f.Docs()
	require.NoError(t, err)
	require.Len(t, docs["a"], 1)
}

// A collection's path has an odd number of parts. data/users/u_x.jsonl is a person's private data in
// the wrong place, and would be read as everyone's.
func TestDocsRefusesAPathThatIsNotACollections(t *testing.T) {
	for name, says := range map[string]string{"data/users/u_x.jsonl": "data/_private.jsonl", "data/boards/b1.jsonl": "collection"} {
		f, err := Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude"}`, "site/index.html": "", name: `{"id":"a","data":{}}`}))
		require.NoError(t, err)
		_, err = f.Docs()
		fe := folderError(t, err)
		require.Equal(t, name, fe.File)
		require.Contains(t, fe.Msg, says)
	}
}
