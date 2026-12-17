package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
)

// dropshelf assets (design 2026-11-11 section 7.8).

func assetsEnv(t *testing.T) (*clitest.Server, *tenv) {
	t.Helper()
	s := clitest.New(t)
	s.LocalHosts = true
	s.AddDrop("board", clitest.Alice, map[string]string{"index.html": "x"})
	s.AddAsset("board", clitest.Asset{ID: "A1", Name: "photo.jpg", Type: "image/jpeg", By: "U2", Bytes: []byte("jpeg-one")})
	s.AddAsset("board", clitest.Asset{ID: "A2", Name: "photo.jpg", Type: "image/jpeg", By: "U2", Bytes: []byte("jpeg-two")})
	e := newTEnv(t)
	e.signedIn(s)
	return s, e
}

func TestAssetsListsWithUsage(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "-d", "board"), e.err.String())
	require.Contains(t, e.out.String(), "A1  photo.jpg  image/jpeg  8     U2")
	require.Contains(t, e.out.String(), "Using 16 of 1048576 bytes")
}

// A drop with no assets says so, where a header over no rows reads as a listing that failed.
func TestAssetsSaysWhenThereAreNone(t *testing.T) {
	s := clitest.New(t)
	s.LocalHosts = true
	s.AddDrop("bare", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	require.Equal(t, ExitOK, e.run("assets", "-d", "bare"), e.err.String())
	require.True(t, strings.HasPrefix(e.out.String(), "No assets on bare.\n"), e.out.String())
	require.NotContains(t, e.out.String(), "NAME")
	require.Equal(t, ExitOK, e.run("assets", "-d", "bare", "--json"), e.err.String())
	require.Contains(t, e.out.String(), `"items": []`)
}

func TestAssetsGetSendsTheTokenToTheDropHost(t *testing.T) {
	s, e := assetsEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "get", "A1", "-d", "board"), e.err.String())
	b, err := os.ReadFile(filepath.Join(e.dir, "A1-photo.jpg"))
	require.NoError(t, err)
	require.Equal(t, "jpeg-one", string(b))
	require.Equal(t, []string{"Bearer pat-alice"}, s.HostAuth())
}

func TestAssetsPullNamesFilesByIdAndName(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "pull", "-o", "backup", "-d", "board"), e.err.String())
	for id, body := range map[string]string{"A1": "jpeg-one", "A2": "jpeg-two"} {
		b, err := os.ReadFile(filepath.Join(e.dir, "backup", id+"-photo.jpg"))
		require.NoError(t, err)
		require.Equal(t, body, string(b))
	}
}

func TestAssetsRmNeedsYes(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitUsage, e.run("assets", "rm", "A1", "-d", "board"))
	require.Equal(t, ExitOK, e.run("assets", "rm", "A1", "-d", "board", "--yes"), e.err.String())
	require.Equal(t, ExitOK, e.run("assets", "-d", "board", "--json"))
	require.NotContains(t, e.out.String(), `"A1"`)
}

func TestAssetsOffExits6(t *testing.T) {
	s, e := assetsEnv(t)
	s.AssetsOff = true
	require.Equal(t, ExitFeatureOff, e.run("assets", "-d", "board"))
}

func TestAssetsPullNeedsAnOutputFolder(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitUsage, e.run("assets", "pull", "-d", "board"))
	require.Contains(t, e.err.String(), "-o")
	_, err := os.Stat(filepath.Join(e.dir, "assets"))
	require.True(t, os.IsNotExist(err), "nothing written into the folder")
}

func TestAssetsGetDoesNotOverwrite(t *testing.T) {
	_, e := assetsEnv(t)
	write(t, e.dir, map[string]string{"A1-photo.jpg": "mine"})
	require.Equal(t, ExitFailure, e.run("assets", "get", "A1", "-d", "board"))
	b, err := os.ReadFile(filepath.Join(e.dir, "A1-photo.jpg"))
	require.NoError(t, err)
	require.Equal(t, "mine", string(b))
}

func TestAssetsGetRefusesARedirect(t *testing.T) {
	s, e := assetsEnv(t)
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("other"))
	}))
	defer other.Close()
	s.AddAsset("board", clitest.Asset{ID: "A3", Name: "x.txt", Type: "text/plain", Bytes: []byte("x"), Redirect: other.URL + "/steal"})
	require.Equal(t, ExitFailure, e.run("assets", "get", "A3", "-d", "board"))
	require.Empty(t, elsewhere, "the token went nowhere else")
	_, err := os.Stat(filepath.Join(e.dir, "A3-x.txt"))
	require.True(t, os.IsNotExist(err))
}

func TestAssetsGetReadsOnlyTheAssetsPath(t *testing.T) {
	s, e := assetsEnv(t)
	s.AddAsset("board", clitest.Asset{ID: "A3", Name: "x.txt", Type: "text/plain", Bytes: []byte("x"), URL: "/index.html"})
	require.Equal(t, ExitFailure, e.run("assets", "get", "A3", "-d", "board"))
	require.Len(t, s.HostAuth(), 0, "no request was sent")
}

func TestAssetsGetSendsTheCLIsUserAgent(t *testing.T) {
	s, e := assetsEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "get", "A1", "-o", "-", "-d", "board"), e.err.String())
	require.Equal(t, "jpeg-one", e.out.String())
	require.Len(t, s.HostAgents(), 1)
	require.True(t, strings.HasPrefix(s.HostAgents()[0], "dropshelf-cli/"), s.HostAgents()[0])
}

func TestAFailedDownloadLeavesNoFile(t *testing.T) {
	s, e := assetsEnv(t)
	s.AddAsset("board", clitest.Asset{ID: "A3", Name: "x.txt", Type: "text/plain", Bytes: []byte("half"), Truncate: true})
	require.Equal(t, ExitFailure, e.run("assets", "get", "A3", "-d", "board"))
	left, err := os.ReadDir(e.dir)
	require.NoError(t, err)
	for _, f := range left {
		require.NotContains(t, f.Name(), "x.txt", "no partial or temporary file")
	}
}

func TestAssetsRmReportsWhatItDeletedBeforeAFailure(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitFailure, e.run("assets", "rm", "A1", "NOPE", "A2", "-d", "board", "--yes"))
	require.Contains(t, e.err.String(), "Deleted A1 before this stop")
	require.Equal(t, ExitOK, e.run("assets", "-d", "board", "--json"))
	require.NotContains(t, e.out.String(), `"A1"`)
	require.Contains(t, e.out.String(), `"A2"`, "it stopped at the failure")
}

// Flags may come before the subcommand, as they may everywhere else.
func TestAssetsSubcommandAfterFlags(t *testing.T) {
	_, e := assetsEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "-d", "board", "rm", "A1", "--yes"), e.err.String())
	require.Equal(t, ExitOK, e.run("assets", "-d", "board", "--json"))
	require.NotContains(t, e.out.String(), `"A1"`)
	require.Equal(t, ExitUsage, e.run("assets", "-d", "board", "frobnicate"))
}

func uploadEnv(t *testing.T) (*clitest.Server, *tenv) {
	t.Helper()
	s := clitest.New(t)
	s.LocalHosts, s.UploadsTo = true, "board"
	s.AddDrop("board", clitest.Alice, map[string]string{"index.html": "x"})
	e := newTEnv(t)
	e.signedIn(s)
	write(t, e.dir, map[string]string{"one.txt": "first", "two words.png": "\x89PNG\r\n\x1a\n", "cover": "GIF89a", "empty.txt": ""})
	return s, e
}

func TestAssetsUploadPrintsEachID(t *testing.T) {
	s, e := uploadEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "upload", "one.txt", "two words.png", "cover", filepath.Join(e.dir, "empty.txt"), "-d", "board"), e.err.String())
	require.Equal(t, "UP1  one.txt\nUP2  two words.png\nUP3  cover\nUP4  empty.txt\n", e.out.String())
	up := s.AssetsOf("board")
	require.Len(t, up, 4)
	require.Equal(t, "first", string(up[0].Bytes))
	require.Equal(t, "image/png", up[1].Type)
	require.Equal(t, "image/gif", up[2].Type, "a name that says nothing leaves it to the bytes: an image has to show")
	for _, h := range s.HostAuth() {
		require.Equal(t, "Bearer pat-alice", h)
	}
}

func TestAssetsUploadJSON(t *testing.T) {
	_, e := uploadEnv(t)
	require.Equal(t, ExitOK, e.run("assets", "upload", "one.txt", "-d", "board", "--json"), e.err.String())
	var got struct {
		Items []struct{ ID, Name, URL string }
	}
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &got))
	require.Len(t, got.Items, 1)
	require.Equal(t, "UP1", got.Items[0].ID)
	require.Equal(t, "/_dropshelf/assets/UP1", got.Items[0].URL)
}

func TestAssetsUploadWaitsOnRetryAfter(t *testing.T) {
	s, e := uploadEnv(t)
	s.UploadAnswers = []clitest.UploadAnswer{{Status: 429, RetryAfter: "7"}, {Status: 503, RetryAfter: "900"}, {Status: 429}}
	require.Equal(t, ExitOK, e.run("assets", "upload", "one.txt", "-d", "board"), e.err.String())
	require.Len(t, s.AssetsOf("board"), 1)
	require.Equal(t, "first", string(s.AssetsOf("board")[0].Bytes), "sent whole again")
	require.Contains(t, e.err.String(), "waiting 7s: the instance limits uploads")
	require.Equal(t, []time.Duration{7 * time.Second, time.Minute, time.Second}, e.waits)
}

func TestAssetsUploadGivesUpWaiting(t *testing.T) {
	s, e := uploadEnv(t)
	for range 9 {
		s.UploadAnswers = append(s.UploadAnswers, clitest.UploadAnswer{Status: 429, RetryAfter: "1"})
	}
	require.Equal(t, ExitFailure, e.run("assets", "upload", "one.txt", "-d", "board"))
	require.Len(t, e.waits, 5)
	require.Contains(t, e.err.String(), "one.txt: ")
}

func TestAssetsUploadStopsAtTheFirstFailure(t *testing.T) {
	s, e := uploadEnv(t)
	s.UploadAnswers = []clitest.UploadAnswer{{}, {Status: 413}}
	require.Equal(t, ExitLimit, e.run("assets", "upload", "one.txt", "two words.png", "cover", "-d", "board"))
	require.Equal(t, "UP1  one.txt\n", e.out.String(), "what is there is said, so the rest can be sent alone")
	require.Contains(t, e.err.String(), "two words.png: ")
	require.Len(t, s.AssetsOf("board"), 1)

	s.UploadAnswers = []clitest.UploadAnswer{{}, {Status: 413}}
	require.Equal(t, ExitLimit, e.run("assets", "upload", "one.txt", "cover", "-d", "board", "--json"))
	var got struct {
		Error struct {
			Details struct{ Items []struct{ ID string } }
		}
	}
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &got), e.out.String())
	require.Len(t, got.Error.Details.Items, 1)
}

// Every file is looked at before the first is sent: a name typed wrong leaves nothing half done.
func TestAssetsUploadNeedsAFile(t *testing.T) {
	s, e := uploadEnv(t)
	require.Equal(t, ExitUsage, e.run("assets", "upload", "-d", "board"))
	require.Equal(t, ExitFailure, e.run("assets", "upload", "one.txt", "gone.txt", "-d", "board"))
	require.Contains(t, e.err.String(), "gone.txt")
	require.Equal(t, ExitFailure, e.run("assets", "upload", "one.txt", ".", "-d", "board"))
	require.Contains(t, e.err.String(), "is a folder")
	require.Empty(t, s.AssetsOf("board"))
}

// A drop that only has a draft takes uploads at the draft's address: its data is the drop's.
func TestAssetsUploadOnADraftOnlyDrop(t *testing.T) {
	s := newRealServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	realFiles(t, e.dir, map[string]string{"index.html": "<h1>Draft</h1>"})
	require.Equal(t, ExitOK, e.run("push", "--type", "site", "--slug", "later", "--draft", "--note", "One"), e.err.String())
	realFiles(t, e.dir, map[string]string{"photo.txt": "a file"})
	require.Equal(t, ExitOK, e.run("assets", "upload", "photo.txt"), e.err.String())
	require.Contains(t, e.out.String(), "  photo.txt\n")
	require.Equal(t, ExitOK, e.run("assets"), e.err.String())
	require.Contains(t, e.out.String(), "photo.txt")
	require.Equal(t, ExitFailure, e.run("fetch", "/"), "what is live is still nothing")
	require.Contains(t, e.err.String(), "no live version yet")
}

// The server stores an image under a type its bytes deny as a download, so it would never show.
func TestAssetsUploadOfAnImageWithAnotherImagesName(t *testing.T) {
	s, e := uploadEnv(t)
	write(t, e.dir, map[string]string{"photo.jpg": "\x89PNG\r\n\x1a\n", "notes.jpg": "plain words"})
	require.Equal(t, ExitOK, e.run("assets", "upload", "photo.jpg", "notes.jpg", "-d", "board"), e.err.String())
	require.Equal(t, "image/png", s.AssetsOf("board")[0].Type)
	require.Equal(t, "image/jpeg", s.AssetsOf("board")[1].Type, "only an image is known better by its bytes")
}

func TestAssetsUploadReadsOddAnswers(t *testing.T) {
	s, e := uploadEnv(t)
	s.UploadAnswers = []clitest.UploadAnswer{{Status: 200}}
	require.Equal(t, ExitFailure, e.run("assets", "upload", "one.txt", "-d", "board"))
	require.Contains(t, e.err.String(), "answered 200 OK to the upload, and no asset")

	e.waits = nil
	s.UploadAnswers = []clitest.UploadAnswer{{Status: 429, RetryAfter: "9223372036854775807"}, {Status: 429, RetryAfter: "36028797018963968"},
		{Status: 429, RetryAfter: time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)}, {Status: 429, RetryAfter: "-4"}}
	require.Equal(t, ExitOK, e.run("assets", "upload", "one.txt", "-d", "board"), e.err.String())
	require.Equal(t, []time.Duration{time.Minute, time.Minute}, e.waits[:2])
	require.Greater(t, e.waits[2], 20*time.Second)
	require.Equal(t, time.Second, e.waits[3])
}

func TestAssetsUploadPrintsNoControlCharacters(t *testing.T) {
	_, e := uploadEnv(t)
	require.Equal(t, ExitFailure, e.run("assets", "upload", "\x1b[31mred\nnope", "-d", "board"))
	require.NotContains(t, e.err.String(), "\x1b")
	require.NotContains(t, e.err.String(), "\nnope")
}

func TestAssetsUploadOffExits6(t *testing.T) {
	s, e := uploadEnv(t)
	s.AssetsOff = true
	require.Equal(t, ExitFeatureOff, e.run("assets", "upload", "one.txt", "-d", "board"))
}

func TestAssetsUploadOnADropWithNoAddress(t *testing.T) {
	s, e := uploadEnv(t)
	d, _ := s.AddDrop("bare", clitest.Alice, nil)
	d.Live = ""
	require.Equal(t, ExitFailure, e.run("assets", "upload", "one.txt", "-d", "bare"))
	require.Contains(t, e.err.String(), "push it first")
}
