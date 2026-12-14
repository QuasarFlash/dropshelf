package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/blob"
	blobfs "github.com/dropshelf/dropshelf/internal/blob/fs"
	"github.com/dropshelf/dropshelf/internal/deploy"
)

// verifyConfig is the toolbox's seeded instance with the objects of its two versions in the bucket.
func verifyConfig(t *testing.T) (cfg string, bl blob.Store) {
	t.Helper()
	cfg = toolboxConfig(t)
	bl, err := blobfs.New(filepath.Join(filepath.Dir(cfg), "blobs"))
	require.NoError(t, err)
	for _, id := range []string{"D1", "D2"} {
		body := []byte("<h1>" + id + "</h1>")
		ctx := context.Background()
		require.NoError(t, bl.Put(ctx, deploy.ObjectKey("S1", id, "index.html"), bytes.NewReader(body), int64(len(body)), blob.PutOptions{}))
		m, err := json.Marshal(deploy.Manifest{DeployID: id, FileCount: 1, Files: map[string]deploy.FileEntry{
			"index.html": {Size: int64(len(body)), SHA256: hash(body), ContentType: "text/html"}}})
		require.NoError(t, err)
		require.NoError(t, bl.Put(ctx, deploy.ManifestKey("S1", id), bytes.NewReader(m), int64(len(m)), blob.PutOptions{}))
	}
	return cfg, bl
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func runVerify(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(append([]string{"verify-storage"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestVerifyStorageClean(t *testing.T) {
	cfg, _ := verifyConfig(t)
	code, out, errs := runVerify("--config", cfg)
	require.Equal(t, 0, code, errs)
	require.Equal(t, "Checking 2 versions of 1 drop, and 0 assets\n\n2 versions are complete.\n", out)
	for _, args := range [][]string{{"--deep"}, {"--drop", "lunch"}, {"--deep", "--drop", "lunch"}} {
		code, _, errs := runVerify(append(args, "--config", cfg)...)
		require.Equal(t, 0, code, "%v: %s", args, errs)
	}
}

func TestVerifyStorageDamaged(t *testing.T) {
	cfg, bl := verifyConfig(t)
	require.NoError(t, bl.Delete(context.Background(), []string{deploy.ObjectKey("S1", "D2", "index.html")}))
	code, out, errs := runVerify("--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "  FAIL  lunch v2: 1 file missing\n          index.html\n")
	require.Empty(t, errs, "the report is the whole answer")

	code, out, _ = runVerify("--config", cfg, "--json")
	require.Equal(t, 1, code)
	var r map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &r), out)
	require.Len(t, r["findings"], 1)
	require.Contains(t, r, "leftoverKeys")
}

func TestVerifyStorageUsage(t *testing.T) {
	cfg, _ := verifyConfig(t)
	code, _, errs := runVerify("--config", cfg, "--drop", "nope")
	require.Equal(t, 1, code)
	require.Contains(t, errs, "drop nope: not found")
	code, _, errs = runVerify("--config", cfg, "--deep", "--drop", "")
	require.Equal(t, 2, code, "an empty --drop is a mistake, not every drop")
	require.Contains(t, errs, "--drop")
	code, _, _ = runVerify("extra", "--config", cfg)
	require.Equal(t, 2, code)
	code, _, _ = runVerify("--owner", "x", "--config", cfg)
	require.Equal(t, 2, code)
}

// A storage root that is not there is a mount that failed, not an empty bucket: verify-storage
// says so, and makes nothing there.
func TestVerifyStorageOnAMissingRoot(t *testing.T) {
	cfg, _ := verifyConfig(t)
	root := filepath.Join(filepath.Dir(cfg), "blobs")
	require.NoError(t, os.RemoveAll(root))
	code, out, errs := runVerify("--config", cfg)
	require.Equal(t, 1, code)
	require.Empty(t, out)
	require.Equal(t, "storage.fs.root "+root+" does not exist: create it, or mount its volume there\n", errs)
	require.NoDirExists(t, root)
}

// What the deploy pipeline writes is what the check reads: the demo drops, installed the way an
// operator installs them, are complete and leave nothing over.
func TestVerifyStorageOverRealDeploys(t *testing.T) {
	cfg := demoConfigWith(t, true, true)
	code, _, errs := installDemos(t, cfg)
	require.Equal(t, 0, code, errs)
	for _, args := range [][]string{nil, {"--deep"}} {
		code, out, errs := runVerify(append(args, "--config", cfg, "--json")...)
		require.Equal(t, 0, code, "%v: %s%s", args, out, errs)
		var r struct {
			Versions     int   `json:"versions"`
			Findings     []any `json:"findings"`
			LeftoverKeys []any `json:"leftoverKeys"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &r), out)
		require.Positive(t, r.Versions)
		require.Empty(t, r.Findings)
		require.Empty(t, r.LeftoverKeys)
	}
}
