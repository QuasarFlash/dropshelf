//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/migrate"
)

// The names come from the folder, which came from elsewhere.
func TestScanReadsNoFileThatItsStateNames(t *testing.T) {
	_, e, dir := attachedSales(t)
	scan(t, e)
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(dir, "drop", "data", "sales.csv")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "drop", "data", "old.csv"), 0o600))
	st, err := migrate.LoadState(dir)
	require.NoError(t, err)
	st.Written["../pipe"], st.Written["data/old.csv"] = "x", "x"
	require.NoError(t, st.Save(dir))
	said := scan(t, e) // which would wait for ever
	require.NotContains(t, said, "pipe")
	require.Contains(t, said, "drop/data/old.csv is from an earlier scan")
}
