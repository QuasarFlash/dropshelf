package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The CLI's own skill, dropshelf-cli: where each agent reads it, and what a copy there is (CLI
// skills design).

// skillEnv is a machine with an empty home and nothing on the PATH, running CLI v9.9.9.
func skillEnv(t *testing.T) (*tenv, *app, string) {
	t.Helper()
	e := newTEnv(t)
	home := t.TempDir()
	e.vars["HOME"] = home
	e.programs = map[string]bool{}
	e.version = "v9.9.9"
	return e, &app{env: e.envFor()}, home
}

func ids(as []agent) []string {
	out := []string{}
	for _, x := range as {
		out = append(out, x.ID)
	}
	return out
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	require.NoError(t, os.MkdirAll(p, 0o755))
	return p
}

func TestAgentsAreFoundByFolderOrProgram(t *testing.T) {
	_, a, home := skillEnv(t)
	require.Empty(t, ids(a.foundAgents()))

	for folder, id := range map[string]string{".claude": "claude-code", ".codex": "codex", ".cursor": "cursor", ".config/opencode": "opencode"} {
		_, a, home := skillEnv(t)
		mkdir(t, home, folder)
		require.Equal(t, []string{id}, ids(a.foundAgents()), folder)
	}
	for program, id := range map[string]string{"claude": "claude-code", "codex": "codex", "cursor": "cursor", "cursor-agent": "cursor", "opencode": "opencode"} {
		e, _, _ := skillEnv(t)
		e.programs[program] = true
		a := &app{env: e.envFor()}
		require.Equal(t, []string{id}, ids(a.foundAgents()), program)
	}

	e, _, _ := skillEnv(t)
	e.vars["CLAUDE_CONFIG_DIR"] = mkdir(t, t.TempDir(), "claude-elsewhere")
	e.vars["CODEX_HOME"] = mkdir(t, t.TempDir(), "codex-elsewhere")
	e.vars["XDG_CONFIG_HOME"] = t.TempDir()
	mkdir(t, e.vars["XDG_CONFIG_HOME"], "opencode")
	a = &app{env: e.envFor()}
	require.Equal(t, []string{"claude-code", "codex", "opencode"}, ids(a.foundAgents()))
	_ = home
}

func TestCodexCursorAndOpenCodeShareOneCopy(t *testing.T) {
	e, a, home := skillEnv(t)
	ts := a.skillTargets([]string{"codex", "cursor", "opencode"})
	require.Len(t, ts, 1)
	require.Equal(t, filepath.Join(home, ".agents", "skills"), ts[0].Folder)
	require.Equal(t, []string{"codex", "cursor", "opencode"}, ts[0].Agents)

	ts = a.skillTargets([]string{"claude-code", "codex", "cursor", "opencode"})
	require.Len(t, ts, 2)
	require.Equal(t, filepath.Join(home, ".claude", "skills"), ts[0].Folder)

	e.vars["CLAUDE_CONFIG_DIR"] = filepath.Join(home, "cc")
	a = &app{env: e.envFor()}
	require.Equal(t, filepath.Join(home, "cc", "skills"), a.skillTargets([]string{"claude-code"})[0].Folder)
}

func TestASymlinkedSkillsFolderIsOneCopy(t *testing.T) {
	_, a, home := skillEnv(t)
	mkdir(t, home, ".claude", "skills")
	mkdir(t, home, ".agents")
	require.NoError(t, os.Symlink(filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".agents", "skills")))
	ts := a.skillTargets([]string{"claude-code", "codex", "cursor", "opencode"})
	require.Len(t, ts, 1)
	require.Equal(t, []string{"claude-code", "codex", "cursor", "opencode"}, ts[0].Agents)
}

func TestAWindowsHomeIsUsedWhenThereIsNoHome(t *testing.T) {
	e, _, _ := skillEnv(t)
	profile := t.TempDir()
	delete(e.vars, "HOME")
	e.vars["USERPROFILE"] = profile
	a := &app{env: e.envFor()}
	require.Equal(t, filepath.Join(profile, ".claude", "skills"), a.skillTargets([]string{"claude-code"})[0].Folder)
}

// placeCopy writes a dropshelf-cli copy by hand: its SKILL.md, and a marker naming version and the
// SHA-256 of marked (no marker when version is "").
func placeCopy(t *testing.T, folder string, body []byte, version string, marked []byte) {
	t.Helper()
	dir := mkdir(t, folder, "dropshelf-cli")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), body, 0o644))
	// A copy of this CLI's own skill is whole: its references are there too.
	if bytes.Equal(body, skillMD) {
		for _, r := range skillRefs {
			at := filepath.Join(dir, filepath.FromSlash(r.Path))
			require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o755))
			require.NoError(t, os.WriteFile(at, r.Body, 0o644))
		}
	}
	if version != "" {
		sum := sha256.Sum256(marked)
		b, _ := json.Marshal(map[string]string{"version": version, "sha256": hex.EncodeToString(sum[:])})
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".dropshelf.json"), b, 0o644))
	}
}

func TestCopyStates(t *testing.T) {
	_, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	state, _ := a.copyState(folder)
	require.Equal(t, stateNone, state)

	require.NoError(t, a.writeCopy(folder))
	state, version := a.copyState(folder)
	require.Equal(t, stateCurrent, state)
	require.Equal(t, "v9.9.9", version)

	old := []byte("---\nname: dropshelf-cli\ndescription: an older one\n---\nold\n")
	for _, c := range []struct {
		name        string
		body        []byte
		version     string
		marked      []byte
		want        skillState
		wantVersion string
	}{
		{"current with a stale marker", skillMD, "v0.1.0", old, stateCurrent, "v0.1.0"},
		{"older", old, "v0.1.0", old, stateOlder, "v0.1.0"},
		{"a development build's copy is older", old, "dev", old, stateOlder, "dev"},
		{"newer", old, "v99.0.0", old, stateNewer, "v99.0.0"},
		{"edited", []byte("mine now"), "v0.1.0", old, stateEdited, "v0.1.0"},
		{"not ours", old, "", nil, stateNotOurs, ""},
	} {
		f := filepath.Join(t.TempDir(), "skills")
		placeCopy(t, f, c.body, c.version, c.marked)
		got, v := a.copyState(f)
		require.Equal(t, c.want, got, c.name)
		require.Equal(t, c.wantVersion, v, c.name)
	}

	f := mkdir(t, t.TempDir(), "skills")
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(f, "dropshelf-cli")))
	got, _ := a.copyState(f)
	require.Equal(t, stateNotOurs, got, "a symlinked dropshelf-cli")

	// A marker that lost its checksum: the embedded skill's bytes are still current, other bytes are
	// not this CLI's to judge.
	f = filepath.Join(t.TempDir(), "skills")
	placeCopy(t, f, skillMD, "", nil)
	require.NoError(t, os.WriteFile(filepath.Join(f, "dropshelf-cli", ".dropshelf.json"), []byte(`{"version":"v0.1.0"}`), 0o644))
	got, _ = a.copyState(f)
	require.Equal(t, stateCurrent, got, "the right bytes with a marker missing its checksum")
	require.NoError(t, os.WriteFile(filepath.Join(f, "dropshelf-cli", "SKILL.md"), old, 0o644))
	got, _ = a.copyState(f)
	require.Equal(t, stateNotOurs, got, "other bytes with a marker missing its checksum")
}

// The skill carries a reference beside SKILL.md (design 2026-11-20 part 3). A copy is current only
// with it, a copy an earlier CLI wrote without it is older and an upgrade completes it, and one a
// person changed or took away is edited and left alone.
func TestTheSkillsReferenceIsPartOfTheCopy(t *testing.T) {
	e, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	dir := filepath.Join(folder, "dropshelf-cli")
	ref := filepath.Join(dir, "references", "platform-patterns.md")
	require.NoError(t, a.writeCopy(folder))
	b, err := os.ReadFile(ref)
	require.NoError(t, err)
	require.Equal(t, skillPatterns, b)
	var m marker
	mb, err := os.ReadFile(filepath.Join(dir, ".dropshelf.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(mb, &m))
	require.Equal(t, sha(skillPatterns), m.Files["references/platform-patterns.md"])

	// An earlier CLI's copy: the same SKILL.md, its own marker with no references, no reference.
	writeMarker := func(version string, files map[string]string) {
		t.Helper()
		out, err := json.Marshal(marker{Version: version, SHA256: sha(skillMD), Files: files})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".dropshelf.json"), out, 0o644))
	}
	require.NoError(t, os.Remove(ref))
	writeMarker("v0.1.0", nil)
	state, _ := a.copyState(folder)
	require.Equal(t, stateOlder, state, "an earlier CLI's copy has no reference")
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	state, _ = a.copyState(folder)
	require.Equal(t, stateCurrent, state)
	_, err = os.Stat(ref)
	require.NoError(t, err)

	// A reference a person changed makes the copy edited, which an upgrade leaves alone.
	require.NoError(t, os.WriteFile(ref, []byte("my own notes"), 0o644))
	state, _ = a.copyState(folder)
	require.Equal(t, stateEdited, state)
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	b, err = os.ReadFile(ref)
	require.NoError(t, err)
	require.Equal(t, "my own notes", string(b))

	// So does one a person took away: it is not put back behind their back.
	require.NoError(t, os.Remove(ref))
	state, _ = a.copyState(folder)
	require.Equal(t, stateEdited, state, "the marker names a reference that is gone")
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	_, err = os.Stat(ref)
	require.ErrorIs(t, err, os.ErrNotExist)

	// Removing the copy takes the reference and its folder with it.
	require.NoError(t, a.writeCopy(folder))
	require.NoError(t, a.removeCopy(folder))
	_, err = os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist, "nothing is left behind")
}

// A newer CLI's copy stays, even when its SKILL.md is this CLI's word for word and only its
// reference differs: an older CLI never puts its own reference over a newer one.
func TestANewerCopysReferenceIsNotReplaced(t *testing.T) {
	e, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	dir := filepath.Join(folder, "dropshelf-cli")
	ref := filepath.Join(dir, "references", "platform-patterns.md")
	extra := filepath.Join(dir, "references", "another.md")
	require.NoError(t, a.writeCopy(folder))
	newer := []byte("the patterns as a newer CLI wrote them")
	require.NoError(t, os.WriteFile(ref, newer, 0o644))
	require.NoError(t, os.WriteFile(extra, []byte("a reference this CLI does not know"), 0o644))
	out, err := json.Marshal(marker{Version: "v99.0.0", SHA256: sha(skillMD), Files: map[string]string{
		"references/platform-patterns.md": sha(newer), "references/another.md": sha([]byte("a reference this CLI does not know")),
		"../escape.md": "x", "references/deep/er.md": "x"}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".dropshelf.json"), out, 0o644))
	state, version := a.copyState(folder)
	require.Equal(t, stateNewer, state)
	require.Equal(t, "v99.0.0", version)
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	b, err := os.ReadFile(ref)
	require.NoError(t, err)
	require.Equal(t, string(newer), string(b), "left as the newer CLI wrote it")

	// Removing it takes the references its marker names too, and only those inside the folder.
	outside := filepath.Join(folder, "escape.md")
	require.NoError(t, os.WriteFile(outside, []byte("not the skill's"), 0o644))
	require.NoError(t, a.removeCopy(folder))
	_, err = os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist, "the newer CLI's extra reference went with the copy")
	_, err = os.Stat(outside)
	require.NoError(t, err, "a path that leaves the skill's folder is never removed")
}

// SKILL.md alone with this CLI's text, as dropshelf skills show sent to a file leaves it, is the
// CLI's own: an install completes it.
func TestTheSkillAloneWithNoMarkerIsCompleted(t *testing.T) {
	e, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	dir := mkdir(t, folder, "dropshelf-cli")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), skillMD, 0o644))
	state, _ := a.copyState(folder)
	require.Equal(t, stateOlder, state)
	require.Equal(t, ExitOK, e.run("skills", "install", "--yes", "--agent", "claude-code"), e.err.String())
	state, _ = a.copyState(folder)
	require.Equal(t, stateCurrent, state)
}

// A references folder that is a symlink is someone's own: nothing is read, written or deleted
// through it.
func TestASymlinkedReferencesFolderIsLeftAlone(t *testing.T) {
	_, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	dir := filepath.Join(folder, "dropshelf-cli")
	require.NoError(t, a.writeCopy(folder))
	shared := t.TempDir()
	kept := filepath.Join(shared, "platform-patterns.md")
	require.NoError(t, os.WriteFile(kept, skillPatterns, 0o644))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "references")))
	require.NoError(t, os.Symlink(shared, filepath.Join(dir, "references")))

	state, _ := a.copyState(folder)
	require.Equal(t, stateNotOurs, state)
	require.NoError(t, a.removeCopy(folder))
	_, err := os.Stat(kept)
	require.NoError(t, err, "nothing was deleted through the link")
	_, err = os.Stat(filepath.Join(dir, "SKILL.md"))
	require.NoError(t, err, "a copy that is not ours is not removed")

	before, err := os.ReadFile(filepath.Join(dir, ".dropshelf.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("theirs"), 0o644))
	err = a.writeCopy(folder)
	require.ErrorContains(t, err, "nothing was written")
	b, rerr := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	require.NoError(t, rerr)
	require.Equal(t, "theirs", string(b), "a refusal leaves the folder as it was")
	after, rerr := os.ReadFile(filepath.Join(dir, ".dropshelf.json"))
	require.NoError(t, rerr)
	require.Equal(t, before, after)
}

func TestSkillsShowPrintsAReference(t *testing.T) {
	e, _, _ := skillEnv(t)
	require.Equal(t, ExitOK, e.run("skills", "show", "platform-patterns"), e.err.String())
	require.Equal(t, string(skillPatterns), e.out.String())
	require.Equal(t, ExitUsage, e.run("skills", "show", "nope"))
	require.Contains(t, e.err.String(), "platform-patterns")
}

func TestSkillsShowTheMigrateReferences(t *testing.T) {
	e, _, _ := skillEnv(t)
	require.Equal(t, ExitOK, e.run("skills", "show", "migrate-claude"), e.err.String())
	require.Contains(t, e.out.String(), "dropshelf migrate claude scan")
	require.Equal(t, ExitOK, e.run("skills", "show", "migrate-claude-dash"), e.err.String())
	require.Contains(t, e.out.String(), "window.dash")
	require.Contains(t, string(skillMD), "dropshelf migrate claude")
	require.Contains(t, string(skillMD), "dropshelf skills show migrate-claude")
	require.Len(t, skillRefs, 3)
}

// writeCopy's marker names this CLI and the checksum of what it wrote.
func TestWriteCopyMarksItsVersionAndChecksum(t *testing.T) {
	_, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	require.NoError(t, a.writeCopy(folder))
	b, err := os.ReadFile(filepath.Join(folder, "dropshelf-cli", ".dropshelf.json"))
	require.NoError(t, err)
	var m struct{ Version, SHA256 string }
	require.NoError(t, json.Unmarshal(b, &m))
	sum := sha256.Sum256(skillMD)
	require.Equal(t, "v9.9.9", m.Version)
	require.Equal(t, hex.EncodeToString(sum[:]), m.SHA256)
}

func TestWriteCopyNeverWritesThroughASymlink(t *testing.T) {
	_, a, _ := skillEnv(t)
	f := mkdir(t, t.TempDir(), "skills")
	elsewhere := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(f, "dropshelf-cli")))
	require.Error(t, a.writeCopy(f))
	entries, err := os.ReadDir(elsewhere)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestSudoWritesNothing(t *testing.T) {
	e, _, _ := skillEnv(t)
	e.root = true
	e.vars["SUDO_UID"] = "501"
	require.True(t, (&app{env: e.envFor()}).sudoed())
	e.root = false
	require.False(t, (&app{env: e.envFor()}).sudoed())
}

// dropshelf skills: what a person sees and runs.

func TestSkillsStatusListsEveryAgent(t *testing.T) {
	e, _, home := skillEnv(t)
	mkdir(t, home, ".claude")
	require.Equal(t, ExitOK, e.run("skills", "--json"), e.err.String())
	var got struct {
		Agents []struct {
			ID, Folder, State string
			Found             bool
		}
	}
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &got))
	require.Len(t, got.Agents, 4)
	require.Equal(t, "claude-code", got.Agents[0].ID)
	require.True(t, got.Agents[0].Found)
	require.Equal(t, "none", got.Agents[0].State)
	require.Equal(t, filepath.Join(home, ".claude", "skills"), got.Agents[0].Folder)
	for _, x := range got.Agents[1:] {
		require.False(t, x.Found, x.ID)
	}
}

func TestSkillsInstallAsksAtATerminal(t *testing.T) {
	e, a, home := skillEnv(t)
	mkdir(t, home, ".claude")
	e.terminal = true
	e.stdin = "\n"
	require.Equal(t, ExitOK, e.run("skills", "install"), e.err.String())
	require.Contains(t, e.err.String(), "Install the dropshelf-cli skill for Claude Code? [Y/n]")
	state, _ := a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateCurrent, state)
	require.Contains(t, e.err.String(), "/reload-skills")
}

func TestSkillsInstallEndOfInputInstallsNothing(t *testing.T) {
	e, a, home := skillEnv(t)
	mkdir(t, home, ".claude")
	e.terminal = true
	e.stdin = ""
	require.Equal(t, ExitOK, e.run("skills", "install"), e.err.String())
	state, _ := a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateNone, state)
	require.Empty(t, a.readConfig().Skills.Declined)
}

func TestSkillsInstallWithoutATerminalNeedsYes(t *testing.T) {
	e, a, home := skillEnv(t)
	mkdir(t, home, ".claude")
	require.Equal(t, ExitUsage, e.run("skills", "install"))
	require.Contains(t, e.err.String(), "dropshelf skills install --yes")
	state, _ := a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateNone, state)
	require.Equal(t, ExitOK, e.run("skills", "install", "--yes"), e.err.String())
	state, _ = a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateCurrent, state)
}

func TestSkillsInstallSkipsWhatIsNotItsToReplace(t *testing.T) {
	old := []byte("---\nname: dropshelf-cli\ndescription: older\n---\n")
	for _, c := range []struct {
		name    string
		body    []byte
		version string
		want    skillState
	}{
		{"edited", []byte("mine"), "v0.1.0", stateEdited},
		{"newer", old, "v99.0.0", stateNewer},
		{"not ours", old, "", stateNotOurs},
	} {
		e, a, home := skillEnv(t)
		folder := filepath.Join(home, ".claude", "skills")
		placeCopy(t, folder, c.body, c.version, old)
		require.Equal(t, ExitOK, e.run("skills", "install", "--yes", "--agent", "claude-code"), e.err.String())
		require.Contains(t, e.err.String(), string(c.want), c.name)
		got, _ := a.copyState(folder)
		require.Equal(t, c.want, got, c.name)
		require.Equal(t, ExitOK, e.run("skills", "install", "--yes", "--agent", "claude-code", "--force"), e.err.String())
		got, _ = a.copyState(folder)
		require.Equal(t, stateCurrent, got, c.name)
	}
}

func TestSkillsInstallForNamedAgents(t *testing.T) {
	e, a, home := skillEnv(t)
	require.Equal(t, ExitOK, e.run("skills", "install", "--yes", "--agent", "codex"), e.err.String())
	state, _ := a.copyState(filepath.Join(home, ".agents", "skills"))
	require.Equal(t, stateCurrent, state)
	state, _ = a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateNone, state)
	require.Equal(t, ExitUsage, e.run("skills", "install", "--yes", "--agent", "bogus"))
	for _, id := range []string{"claude-code", "codex", "cursor", "opencode"} {
		require.Contains(t, e.err.String(), id)
	}
}

func TestSkillsUpgradeRefreshesOlderOnly(t *testing.T) {
	e, a, home := skillEnv(t)
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	require.Empty(t, e.out.String()+e.err.String(), "nothing installed, nothing said")

	old := []byte("---\nname: dropshelf-cli\ndescription: older\n---\n")
	older := filepath.Join(home, ".claude", "skills")
	placeCopy(t, older, old, "v0.1.0", old)
	edited := filepath.Join(home, ".agents", "skills")
	placeCopy(t, edited, []byte("mine"), "v0.1.0", old)
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	got, _ := a.copyState(older)
	require.Equal(t, stateCurrent, got)
	got, _ = a.copyState(edited)
	require.Equal(t, stateEdited, got)
}

func TestSkillsShowPrintsTheSkill(t *testing.T) {
	e, _, _ := skillEnv(t)
	require.Equal(t, ExitOK, e.run("skills", "show"), e.err.String())
	require.Equal(t, string(skillMD), e.out.String())
}

func TestSkillsRemoveRemovesOnlyItsOwn(t *testing.T) {
	e, a, home := skillEnv(t)
	mine := filepath.Join(home, ".claude", "skills")
	require.NoError(t, a.writeCopy(mine))
	theirs := filepath.Join(home, ".agents", "skills")
	placeCopy(t, theirs, []byte("someone else's"), "", nil)
	require.Equal(t, ExitOK, e.run("skills", "remove", "--yes"), e.err.String())
	got, _ := a.copyState(mine)
	require.Equal(t, stateNone, got)
	got, _ = a.copyState(theirs)
	require.Equal(t, stateNotOurs, got)
}

func TestSkillsUnderSudoWriteNothing(t *testing.T) {
	e, a, home := skillEnv(t)
	mkdir(t, home, ".claude")
	e.root = true
	e.vars["SUDO_UID"] = "501"
	require.Equal(t, ExitFailure, e.run("skills", "install", "--yes"))
	require.Contains(t, e.err.String(), "without sudo")
	got, _ := a.copyState(filepath.Join(home, ".claude", "skills"))
	require.Equal(t, stateNone, got)
}

// removeCopy removes only a copy a CLI made: nothing when there is none, and never a folder without
// its marker or one reached through a symlink.
func TestRemoveCopyLeavesWhatIsNotItsOwn(t *testing.T) {
	_, a, home := skillEnv(t)
	absent := filepath.Join(home, ".claude", "skills")
	require.NoError(t, a.removeCopy(absent))

	foreign := filepath.Join(t.TempDir(), "skills")
	placeCopy(t, foreign, []byte("someone else's"), "", nil)
	require.NoError(t, a.removeCopy(foreign))
	_, err := os.Stat(filepath.Join(foreign, "dropshelf-cli", "SKILL.md"))
	require.NoError(t, err, "a folder without the marker stays")

	linked := mkdir(t, t.TempDir(), "skills")
	target := t.TempDir()
	require.NoError(t, (&app{env: a.env}).writeCopy(target))
	require.NoError(t, os.Symlink(filepath.Join(target, "dropshelf-cli"), filepath.Join(linked, "dropshelf-cli")))
	require.NoError(t, a.removeCopy(linked))
	_, err = os.Stat(filepath.Join(target, "dropshelf-cli", "SKILL.md"))
	require.NoError(t, err, "nothing is removed through a symlink")

	own := filepath.Join(t.TempDir(), "skills")
	require.NoError(t, a.writeCopy(own))
	require.NoError(t, a.removeCopy(own))
	_, err = os.Stat(filepath.Join(own, "dropshelf-cli"))
	require.True(t, os.IsNotExist(err))
}

// A dropshelf-cli folder holding someone's own files and no SKILL.md is not the CLI's: install does
// not write into it, and remove deletes nothing there. Remove deletes only the CLI's two files.
func TestAFolderWithOtherFilesIsNotOurs(t *testing.T) {
	e, a, home := skillEnv(t)
	folder := filepath.Join(home, ".claude", "skills")
	notes := filepath.Join(mkdir(t, folder, "dropshelf-cli"), "notes.md")
	require.NoError(t, os.WriteFile(notes, []byte("mine"), 0o644))
	got, _ := a.copyState(folder)
	require.Equal(t, stateNotOurs, got)
	require.Equal(t, ExitOK, e.run("skills", "install", "--yes", "--agent", "claude-code"), e.err.String())
	_, err := os.Stat(filepath.Join(folder, "dropshelf-cli", "SKILL.md"))
	require.True(t, os.IsNotExist(err), "nothing written into it")
	require.Equal(t, ExitOK, e.run("skills", "remove", "--yes"), e.err.String())
	require.FileExists(t, notes)

	// The CLI's own copy with a file of the person's beside it: remove takes only its two files.
	own := filepath.Join(t.TempDir(), "skills")
	require.NoError(t, a.writeCopy(own))
	extra := filepath.Join(own, "dropshelf-cli", "notes.md")
	require.NoError(t, os.WriteFile(extra, []byte("mine"), 0o644))
	require.NoError(t, a.removeCopy(own))
	require.FileExists(t, extra)
	require.NoFileExists(t, filepath.Join(own, "dropshelf-cli", "SKILL.md"))
}

// Removing the copy in a shared folder removes it for every agent that reads it, and says so.
func TestRemovingASharedCopyNamesEveryAgentThatReadsIt(t *testing.T) {
	e, a, home := skillEnv(t)
	mkdir(t, home, ".codex")
	mkdir(t, home, ".cursor")
	require.NoError(t, a.writeCopy(filepath.Join(home, ".agents", "skills")))
	require.Equal(t, ExitOK, e.run("skills", "remove", "--yes", "--agent", "codex"), e.err.String())
	require.Contains(t, e.err.String(), "Codex and Cursor")
}

// Ctrl-C at the question cancels it: no answer, never a yes waiting for the next Enter.
func TestTheQuestionStopsAtCtrlC(t *testing.T) {
	e, _, _ := skillEnv(t)
	env := e.envFor()
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	env.Stdin = r
	ctx, cancel := context.WithCancel(context.Background())
	a := &app{env: env, ctx: ctx}
	done := make(chan bool)
	go func() {
		yes, answered := a.askYesNo("Install? [Y/n] ")
		done <- yes || answered
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case got := <-done:
		require.False(t, got, "a cancelled question is no answer")
	case <-time.After(2 * time.Second):
		t.Fatal("the question kept waiting after Ctrl-C")
	}
}

// A development build of the CLI does not judge released copies older: it leaves them, as it leaves
// a newer one; only a development build's copy counts as older.
func TestADevelopmentBuildLeavesReleasedCopies(t *testing.T) {
	e, _, home := skillEnv(t)
	e.version = "dev"
	a := &app{env: e.envFor()}
	old := []byte("---\nname: dropshelf-cli\ndescription: released\n---\n")
	released := filepath.Join(home, ".claude", "skills")
	placeCopy(t, released, old, "v1.4.2", old)
	got, _ := a.copyState(released)
	require.Equal(t, stateNewer, got)
	devCopy := filepath.Join(t.TempDir(), "skills")
	placeCopy(t, devCopy, old, "dev", old)
	got, _ = a.copyState(devCopy)
	require.Equal(t, stateOlder, got)
}

// skills upgrade refreshes older copies only: a newer one and one that is not ours stay.
func TestSkillsUpgradeLeavesNewerAndForeignCopies(t *testing.T) {
	e, a, home := skillEnv(t)
	old := []byte("---\nname: dropshelf-cli\ndescription: other\n---\n")
	newer := filepath.Join(home, ".claude", "skills")
	placeCopy(t, newer, old, "v99.0.0", old)
	foreign := filepath.Join(home, ".agents", "skills")
	placeCopy(t, foreign, old, "", nil)
	require.Equal(t, ExitOK, e.run("skills", "upgrade"), e.err.String())
	got, _ := a.copyState(newer)
	require.Equal(t, stateNewer, got)
	got, _ = a.copyState(foreign)
	require.Equal(t, stateNotOurs, got)
}
