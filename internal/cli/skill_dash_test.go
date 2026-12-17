package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheDashboardScriptRuns(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := filepath.Join(t.TempDir(), "dash-lite.js")
	require.NoError(t, os.WriteFile(script, []byte(skillMigrateDash), 0o644))
	client, err := os.ReadFile("../serve/platform_runtime/dropshelf.js")
	require.NoError(t, err)
	sdk := filepath.Join(t.TempDir(), "dropshelf.mjs")
	require.NoError(t, os.WriteFile(sdk, client, 0o644))
	out, err := exec.Command(node, "testdata/dash-lite.test.mjs", script, sdk).CombinedOutput()
	require.NoError(t, err, string(out))
}
