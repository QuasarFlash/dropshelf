package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// dropshelf completion prints a shell completion script built from the CLI's own commands,
// subcommands and flags, so a new one completes without anyone editing the scripts.

func completionScript(t *testing.T, shell string) string {
	t.Helper()
	e := newTEnv(t)
	require.Equal(t, ExitOK, e.run("completion", shell), e.err.String())
	return e.out.String()
}

func node(t *testing.T, tree []compNode, name string) compNode {
	t.Helper()
	for _, n := range tree {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("no %q in the completion tree", name)
	return compNode{}
}

func TestCompletionKnowsEveryCommandSubcommandAndFlag(t *testing.T) {
	e := newTEnv(t)
	tree := (&app{env: e.envFor()}).completionTree()
	for name := range commands {
		node(t, tree, name)
	}
	require.Contains(t, flagNames(node(t, tree, "push").Flags), "--note")
	require.Contains(t, flagNames(node(t, tree, "pull").Flags), "--theirs")
	require.Contains(t, flagNames(node(t, tree, "pull").Flags), "--mine")
	require.Contains(t, flagNames(node(t, tree, "push").Flags), "-d", "the global flags too")
	skills := node(t, tree, "skills")
	require.Contains(t, flagNames(node(t, skills.Subs, "install").Flags), "--agent")
	require.Contains(t, flagNames(node(t, skills.Subs, "install").Flags), "--force")
	require.Contains(t, flagNames(node(t, node(t, tree, "db").Subs, "find").Flags), "--limit")
	for cmd, subs := range subcommands {
		n := node(t, tree, cmd)
		for _, sub := range subs {
			node(t, n.Subs, sub)
			// A listed subcommand is one the command dispatches.
			e := newTEnv(t)
			e.run(cmd, sub, "-h")
			require.NotContains(t, e.err.String(), "unknown", "%s %s", cmd, sub)
		}
	}
}

func TestCompletionNeedsAShell(t *testing.T) {
	e := newTEnv(t)
	require.Equal(t, ExitUsage, e.run("completion"))
	for _, s := range []string{"bash", "zsh", "fish", "powershell", `eval "$(dropshelf completion bash)"`} {
		require.Contains(t, e.err.String(), s)
	}
	require.Equal(t, ExitUsage, e.run("completion", "tcsh"))
}

// bashes are the bash binaries to try: the PATH's, and macOS's 3.2 at /bin/bash when it differs.
func bashes(t *testing.T) []string {
	var out []string
	if p, err := exec.LookPath("bash"); err == nil {
		out = append(out, p)
	}
	if fi, err := os.Stat("/bin/bash"); err == nil && !fi.IsDir() && !slices.Contains(out, "/bin/bash") {
		out = append(out, "/bin/bash")
	}
	if len(out) == 0 {
		t.Skip("bash is not installed")
	}
	return out
}

// complete runs the bash completion function for a command line, the last word being the one
// completed (empty after a trailing space), and answers what it offers.
func bashComplete(t *testing.T, bash, script, line string) []string {
	t.Helper()
	words := strings.Fields(line)
	if strings.HasSuffix(line, " ") {
		words = append(words, "")
	}
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = "'" + w + "'"
	}
	prog := script + "\nCOMP_WORDS=(" + strings.Join(quoted, " ") + ")\nCOMP_CWORD=" + strconv.Itoa(len(words)-1) +
		"\nCOMP_LINE='" + line + "'\n_dropshelf\nprintf '%s\\n' \"${COMPREPLY[@]}\"\n"
	out, err := exec.Command(bash, "--norc", "--noprofile", "-c", prog).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.Fields(string(out))
}

func TestBashCompletes(t *testing.T) {
	script := completionScript(t, "bash")
	for _, bash := range bashes(t) {
		require.Subset(t, bashComplete(t, bash, script, "dropshelf pu"), []string{"pull", "push", "publish"}, bash)
		require.Subset(t, bashComplete(t, bash, script, "dropshelf skills "), []string{"install", "upgrade", "show", "remove", "status"}, bash)
		require.Equal(t, []string{"--note"}, bashComplete(t, bash, script, "dropshelf push --no"), bash)
		require.Equal(t, []string{"ask", "no", "yes"}, sorted(bashComplete(t, bash, script, "dropshelf login --skills ")), bash)
		require.Equal(t, []string{"claude-code", "codex", "cursor", "opencode"}, sorted(bashComplete(t, bash, script, "dropshelf skills install --agent ")), bash)
		require.Equal(t, []string{"bash", "fish", "powershell", "zsh"}, sorted(bashComplete(t, bash, script, "dropshelf completion ")), bash)
		require.Contains(t, bashComplete(t, bash, script, "dropshelf db -d site f"), "find", "%s: a flag and its value before the subcommand", bash)
		require.Contains(t, bashComplete(t, bash, script, "dropshelf db -d site find --"), "--limit", bash)
		require.Empty(t, bashComplete(t, bash, script, "dropshelf push --note "), "%s: a value of its own, left to the shell", bash)
		require.Contains(t, bashComplete(t, bash, script, "dropshelf skills install --"), "--force", bash)
		require.NotContains(t, bashComplete(t, bash, script, "dropshelf push --"), "--force", bash)
	}
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// zsh uses the bash script through its bashcompinit.
func TestZshCompletes(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "dropshelf.zsh")
	require.NoError(t, os.WriteFile(f, []byte(completionScript(t, "zsh")), 0o644))
	out, err := exec.Command(zsh, "-f", "-c", "autoload -U +X compinit && compinit -u -D; source "+f+
		"; setopt ksharrays; COMP_WORDS=(dropshelf pu); COMP_CWORD=1; _dropshelf; print -r -- ${COMPREPLY[@]}").CombinedOutput()
	require.NoError(t, err, string(out))
	require.Subset(t, strings.Fields(string(out)), []string{"pull", "push", "publish"})
}

func TestPowerShellCompletes(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("PowerShell (pwsh) is not installed")
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "dropshelf.ps1")
	require.NoError(t, os.WriteFile(f, []byte(completionScript(t, "powershell")), 0o644))
	complete := func(line string) []string {
		cmd := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command",
			". '"+f+"'; (TabExpansion2 -inputScript '"+line+"' -cursorColumn "+strconv.Itoa(len(line))+").CompletionMatches | ForEach-Object { $_.CompletionText }")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.Fields(string(out))
	}
	require.Subset(t, complete("dropshelf pu"), []string{"pull", "push", "publish"})
	require.Subset(t, complete("dropshelf skills "), []string{"install", "upgrade"})
	require.Equal(t, []string{"--note"}, complete("dropshelf push --no"))
	require.Equal(t, []string{"ask", "no", "yes"}, sorted(complete("dropshelf login --skills ")))
	require.Contains(t, complete("dropshelf db -d site f"), "find", "a flag and its value before the subcommand")
	require.Equal(t, []string{"claude-code", "codex", "cursor", "opencode"}, sorted(complete("dropshelf skills install --agent ")))
}

// Every script parses in its shell; fish is checked where it is installed.
func TestCompletionScriptsParse(t *testing.T) {
	dir := t.TempDir()
	for shell, check := range map[string][]string{
		"bash": {"bash", "-n"},
		"zsh":  {"zsh", "-n"},
		"fish": {"fish", "-n"},
	} {
		if _, err := exec.LookPath(check[0]); err != nil {
			continue
		}
		f := filepath.Join(dir, "dropshelf."+shell)
		require.NoError(t, os.WriteFile(f, []byte(completionScript(t, shell)), 0o644))
		out, err := exec.Command(check[0], append(check[1:], f)...).CombinedOutput()
		require.NoError(t, err, "%s: %s", shell, out)
	}
	if pwsh, err := exec.LookPath("pwsh"); err == nil {
		f := filepath.Join(dir, "dropshelf.ps1")
		require.NoError(t, os.WriteFile(f, []byte(completionScript(t, "powershell")), 0o644))
		out, err := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command",
			"$e=$null; [void][System.Management.Automation.Language.Parser]::ParseFile('"+f+"',[ref]$null,[ref]$e); if ($e.Count) { $e; exit 1 }").CombinedOutput()
		require.NoError(t, err, string(out))
	}
	fish := completionScript(t, "fish")
	require.Contains(t, fish, "complete -c dropshelf")
	require.Contains(t, fish, "-l note")
}

// migrate takes a platform, and then what to do with a page from it.
func TestCompletionKnowsTheThirdLevel(t *testing.T) {
	e := newTEnv(t)
	tree := (&app{env: e.envFor()}).completionTree()
	for path, subs := range subSubcommands {
		cmd, sub, _ := strings.Cut(path, " ")
		n := node(t, node(t, tree, cmd).Subs, sub)
		for _, x := range subs {
			require.Contains(t, flagNames(node(t, n.Subs, x).Flags), "--json")
			e := newTEnv(t)
			require.Equal(t, ExitOK, e.run(cmd, sub, x, "-h"), e.err.String())
		}
	}
	script := completionScript(t, "bash")
	require.Contains(t, script, "'migrate claude') echo 'scan decide")
	for _, bash := range bashes(t) {
		require.Equal(t, []string{"claude"}, bashComplete(t, bash, script, "dropshelf migrate "), bash)
		require.Equal(t, []string{"scan"}, bashComplete(t, bash, script, "dropshelf migrate claude sc"), bash)
		require.Contains(t, bashComplete(t, bash, script, "dropshelf migrate claude scan --"), "--json", bash)
		require.Empty(t, bashComplete(t, bash, script, "dropshelf migrate claude scan page "), bash)
	}
	require.Contains(t, completionScript(t, "fish"), "'__dropshelf_at migrate claude' -f -a 'scan decide")
	require.Contains(t, completionScript(t, "powershell"), "'migrate claude' = @('scan', 'decide'")
}
