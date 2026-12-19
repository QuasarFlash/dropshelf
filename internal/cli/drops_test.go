package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/cli/clitest"
)

// Drops, versions, files, types and guides (design 2026-11-11 section 7.3).

func dropsEnv(t *testing.T) (*clitest.Server, *tenv) {
	t.Helper()
	s := clitest.New(t)
	_, v1 := s.AddDrop("dash", clitest.Alice, map[string]string{"index.html": "<h1>hi</h1>", "logo.png": "\x89PNG\x00\x01"})
	s.AddVersion("dash", v1.ID, clitest.Alice, "Fixed the header", map[string]string{"index.html": "<h1>hello</h1>", "logo.png": "\x89PNG\x00\x01"}, false)
	s.AddDrop("other", clitest.Bob, map[string]string{"index.html": "b"})
	e := newTEnv(t)
	e.signedIn(s)
	return s, e
}

func jsonOut(t *testing.T, e *tenv, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(e.out.Bytes(), v), e.out.String())
}

func TestList(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("list"), e.err.String())
	require.Equal(t, "SLUG  TYPE  LIVE  VISIBILITY  URL\ndash  site  v1    public      https://dash.drop.example.com\n", e.out.String())
	require.Equal(t, ExitOK, e.run("list", "--all"))
	require.Contains(t, e.out.String(), "other")
	require.Equal(t, ExitOK, e.run("list", "--json"))
	var drops []map[string]any
	jsonOut(t, e, &drops)
	require.Len(t, drops, 1)
	require.Equal(t, "dash", drops[0]["slug"])
}

func TestGet(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("get", "dash"), e.err.String())
	require.Equal(t, "dash (site)\nAddress:    https://dash.drop.example.com\nOwner:      Alice\nVisibility: public\nRetention:  30d\nLive:       v1\n", e.out.String())
	require.Equal(t, ExitOK, e.run("get", "dash", "--json"))
	var d map[string]any
	jsonOut(t, e, &d)
	require.Equal(t, "site", d["type"])
}

func TestVersions(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("versions", "-d", "dash"), e.err.String())
	require.Contains(t, e.out.String(), "VERSION  STATUS  BY     AGE")
	require.Contains(t, e.out.String(), "v2       draft   Alice")
	require.Contains(t, e.out.String(), "yes          Fixed the header")
	require.Contains(t, e.out.String(), "v1       live    Alice")
	require.Equal(t, ExitOK, e.run("versions", "-d", "dash", "--json"))
	var vs []map[string]any
	jsonOut(t, e, &vs)
	require.Equal(t, "Fixed the header", vs[0]["note"])
}

func TestOpen(t *testing.T) {
	_, e := dropsEnv(t)
	var opened string
	e.browser = func(u string) error { opened = u; return nil }
	e.terminal = true // a browser is opened for a person at a terminal only
	require.Equal(t, ExitOK, e.run("open", "-d", "dash"), e.err.String())
	require.Equal(t, "https://dash.drop.example.com", opened)
}

func TestRmNeedsYes(t *testing.T) {
	s, e := dropsEnv(t)
	require.Equal(t, ExitUsage, e.run("rm", "dash"))
	require.NotNil(t, s.Drop("dash"))
	require.Equal(t, ExitOK, e.run("rm", "dash", "--yes"), e.err.String())
	require.Nil(t, s.Drop("dash"))
}

func TestRenameUpdatesTheLink(t *testing.T) {
	s, e := dropsEnv(t)
	write(t, e.dir, map[string]string{"index.html": "<h1>hi</h1>"})
	require.Equal(t, ExitOK, e.run("link", "dash"), e.err.String())
	require.Equal(t, ExitOK, e.run("rename", "board"), e.err.String())
	require.Contains(t, e.out.String(), "dash is now board")
	l, _, err := ReadLink(e.dir)
	require.NoError(t, err)
	require.Equal(t, "board", l.Slug)
	require.NotNil(t, s.Drop("board"))
}

func TestATakenSlugPrintsAlternatives(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitConflict, e.run("rename", "other", "-d", "dash"))
	require.Contains(t, e.err.String(), "other is taken; free: other-2, other-3")
}

func TestSet(t *testing.T) {
	s, e := dropsEnv(t)
	require.Equal(t, ExitUsage, e.run("set", "-d", "dash"))
	require.Equal(t, ExitOK, e.run("set", "-d", "dash", "--name", "Lunch votes", "--retention", "30d"), e.err.String())
	require.Equal(t, "Changed name, retention of dash.\n", e.out.String())
	require.Equal(t, "Lunch votes", s.Drop("dash").Name)
}

func TestLsAndCat(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("ls", "-d", "dash"), e.err.String())
	require.Contains(t, e.out.String(), "PATH        SIZE  SHA256")
	require.Contains(t, e.out.String(), "index.html  11    ")
	require.Equal(t, ExitOK, e.run("cat", "index.html", "-d", "dash", "--version", "2"), e.err.String())
	require.Equal(t, "<h1>hello</h1>", e.out.String())
}

func TestCatOfABinaryFileWritesBytes(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("cat", "logo.png", "-d", "dash"), e.err.String())
	require.Equal(t, "\x89PNG\x00\x01", e.out.String())
}

func TestTypes(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitOK, e.run("types"), e.err.String())
	require.Equal(t, "site     A static website: an index.html and the files it uses.\n", e.out.String())
}

func TestGuidePlatform(t *testing.T) {
	s := newRealServer(t)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	require.Equal(t, ExitOK, e.run("guide", "platform"), e.err.String())
	require.True(t, strings.HasPrefix(e.out.String(), "# Building on the dropshelf platform"), e.out.String()[:80])
	require.Contains(t, e.out.String(), "/_dropshelf/dropshelf.js")
	require.Equal(t, ExitOK, e.run("guide", "platform", "--json"), e.err.String())
	var out struct{ Type, Guide string }
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &out))
	require.Equal(t, "platform", out.Type)
	require.Contains(t, out.Guide, "# Building on the dropshelf platform")

	// A word of a heading prints that section alone; no section is the whole guide, as before.
	require.Equal(t, ExitOK, e.run("guide", "platform", "company"), e.err.String())
	require.True(t, strings.HasPrefix(e.out.String(), "## Read company data"), e.out.String()[:80])
	require.NotContains(t, e.out.String(), "# Building on the dropshelf platform")
	require.Equal(t, ExitOK, e.run("guide", "platform", "company", "--json"), e.err.String())
	var sec struct{ Type, Section, Guide string }
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &sec))
	require.Equal(t, "Read company data", sec.Section)
	// A query on the drop's own documents is a section of its own, not a part of company data.
	require.Equal(t, ExitOK, e.run("guide", "platform", "documents"), e.err.String())
	require.True(t, strings.HasPrefix(e.out.String(), "## A query on the drop's own documents"), e.out.String()[:80])
	require.Equal(t, ExitUsage, e.run("guide", "platform", "no-such-thing"))
	require.Contains(t, e.err.String(), "The sections are: ")
	require.Equal(t, ExitOK, e.run("guide", "site"), e.err.String())
	require.Contains(t, e.out.String(), "# Sites")
}

func TestGuideWithoutATypeNamesThePlatformGuide(t *testing.T) {
	_, e := dropsEnv(t)
	require.Equal(t, ExitUsage, e.run("guide"))
	require.Contains(t, e.err.String(), "dropshelf guide platform")
}

func TestGuideUsesTheLinkedDropsType(t *testing.T) {
	_, e := dropsEnv(t)
	write(t, e.dir, map[string]string{"index.html": "<h1>hi</h1>"})
	require.Equal(t, ExitOK, e.run("link", "dash"), e.err.String())
	require.Equal(t, ExitOK, e.run("guide"), e.err.String())
	require.Contains(t, e.out.String(), "# Sites")
	require.Equal(t, ExitFailure, e.run("guide", "deck"))
}
