package migrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStateRoundTripsAndKeepsAnswers(t *testing.T) {
	dir := t.TempDir()
	s, err := LoadState(dir)
	require.NoError(t, err)
	require.Equal(t, 1, s.Version)
	require.NotNil(t, s.IDs)
	require.NotNil(t, s.Imported)

	s.Source, s.Kind, s.Drop = "claude", "api", "book-club"
	s.Sites = []CallSite{{File: "index.html", Line: 3, Col: 7, Call: "db.doc('a/b').get()", Row: "db.doc.get", Becomes: "get", Kind: KindMapped}}
	s.Decisions = []Decision{{ID: "owner-check", Kind: "owner-check", Question: "a < b?", Answers: []string{"accept"}, Answer: "accept"}}
	s.IDs["u_x"] = "M1"
	s.Imported["votes"] = []ImportedDoc{{SourceID: "u_x", ID: "M1"}}
	require.NoError(t, s.Save(dir))

	again, err := LoadState(dir)
	require.NoError(t, err)
	require.Equal(t, s, again)
	b, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	require.NoError(t, err)
	require.Contains(t, string(b), "a < b?", "a person reads this file too")
	left, err := filepath.Glob(filepath.Join(dir, "*"))
	require.NoError(t, err)
	require.Len(t, left, 1, "no temporary file is left behind")
}

func TestLoadStateRefusesWhatItCannotRead(t *testing.T) {
	_, err := LoadState(folderOf(t, map[string]string{"migration.json": "{"}))
	require.Equal(t, "migration.json", folderError(t, err).File)
	_, err = LoadState(folderOf(t, map[string]string{"migration.json": `{"version":2}`}))
	require.Contains(t, folderError(t, err).Msg, "newer")
	_, err = LoadState(folderOf(t, map[string]string{"migration.json": `{}`}))
	require.Equal(t, "migration.json", folderError(t, err).File)
}
