package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf completion prints a shell completion script. The script is built from the CLI itself:
// the command table, the subcommands below, and each command's flags as its own flag set defines
// them, so a new command or flag completes without anyone editing the scripts. It completes words
// only; it never asks the instance for drop names, and it never edits a shell profile.

func init() {
	commands["completion"] = command{(*app).completion, "a shell completion script: completion bash|zsh|fish|powershell"}
}

// subcommands are the commands that dispatch on a subcommand, and those subcommands. A test runs
// every one of them, so a name here that the command does not know fails the build.
var subcommands = map[string][]string{
	"db":          {"find", "get", "put", "export", "import", "rm", "wipe", "share"},
	"assets":      {"get", "pull", "rm", "upload"},
	"skills":      {"status", "install", "upgrade", "show", "remove"},
	"comments":    {"add", "reply", "resolve"},
	"connections": {"connect", "disconnect"},
	"sources":     {"show", "run"},
	"queries":     {"find", "ask"},
	"migrate":     migrate.Names(),
}

// subSubcommands are the subcommands that dispatch once more, by the words before.
var subSubcommands = map[string][]string{
	"migrate claude": {"scan", "decide", "data", "check"},
}

var shells = []string{"bash", "zsh", "fish", "powershell"}

// flagChoices are the fixed values of the flags that have them, by flag name.
func flagChoices(name string) []string {
	switch name {
	case "skills":
		return []string{"ask", "yes", "no"}
	case "visibility":
		return []string{"public", "restricted", "private"}
	case "can":
		return []string{"view", "edit"}
	case "agent":
		var ids []string
		for _, x := range agents {
			ids = append(ids, x.ID)
		}
		return ids
	}
	return nil
}

const completionSetup = `Load it from your shell's profile:

  bash, in ~/.bashrc:
    eval "$(dropshelf completion bash)"
  zsh, in ~/.zshrc after compinit:
    eval "$(dropshelf completion zsh)"
  fish, in ~/.config/fish/config.fish:
    dropshelf completion fish | source
  PowerShell, in $PROFILE:
    dropshelf completion powershell | Out-String | Invoke-Expression`

func (a *app) completion(args []string) error {
	fs := flag.NewFlagSet("completion", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(a.env.Stdout, "Usage: dropshelf completion bash|zsh|fish|powershell\n\n"+
			"Prints a script that completes dropshelf's commands, subcommands and flags.\n%s\n", completionSetup)
	}
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("completion takes one shell: bash, zsh, fish or powershell.\n%s", completionSetup)
	}
	tree := a.completionTree()
	var script string
	switch pos[0] {
	case "bash":
		script = bashCompletion(tree, false)
	case "zsh":
		script = bashCompletion(tree, true)
	case "fish":
		script = fishCompletion(tree)
	case "powershell", "pwsh":
		script = powershellCompletion(tree)
	default:
		return usage("completion knows bash, zsh, fish and powershell, not %q.\n%s", pos[0], completionSetup)
	}
	_, err = io.WriteString(a.env.Stdout, script)
	return err
}

// A compFlag is one flag of a command: Name as it is typed (-d, --note), whether it takes a value,
// and the value's fixed choices when it has them.
type compFlag struct {
	Name    string
	Usage   string
	Value   bool
	Choices []string
}

// A compNode is a command, or a subcommand, with its flags, its fixed arguments, and its subcommands.
type compNode struct {
	Name    string
	Summary string
	Flags   []compFlag
	Args    []string
	Subs    []compNode
}

// completionTree is every command, sorted, with its subcommands and flags.
func (a *app) completionTree() []compNode {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	var tree []compNode
	for _, n := range names {
		node := compNode{Name: n, Summary: commands[n].summary, Flags: a.flagsOf(n)}
		if n == "completion" {
			node.Args = shells
		}
		for _, sub := range subcommands[n] {
			s := compNode{Name: sub, Flags: a.flagsOf(n, sub)}
			for _, x := range subSubcommands[n+" "+sub] {
				s.Subs = append(s.Subs, compNode{Name: x, Flags: a.flagsOf(n, sub, x)})
			}
			node.Subs = append(node.Subs, s)
		}
		tree = append(tree, node)
	}
	return tree
}

// flagsOf runs a command line with -h on an app of its own that prints nowhere, and reads the flag
// set it parsed. Every command parses its flags before it does anything, so -h returns there.
func (a *app) flagsOf(args ...string) (flags []compFlag) {
	run := &app{env: Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""),
		Getenv: func(string) string { return "" }}, ctx: context.Background()}
	func() {
		// A command that did reach further than its flags must not take completion down with it.
		defer func() { _ = recover() }()
		_ = commands[args[0]].run(run, append(append([]string{}, args[1:]...), "-h"))
	}()
	if run.parsed == nil {
		return nil
	}
	run.parsed.VisitAll(func(f *flag.Flag) {
		name := "--" + f.Name
		if len(f.Name) == 1 {
			name = "-" + f.Name
		}
		b, isBool := f.Value.(interface{ IsBoolFlag() bool })
		value := !isBool || !b.IsBoolFlag()
		cf := compFlag{Name: name, Usage: f.Usage, Value: value}
		if value {
			cf.Choices = flagChoices(f.Name)
		}
		flags = append(flags, cf)
	})
	return flags
}

// compEntry is one command path of the tree, flattened: "", "push", "db find", "migrate claude scan".
type compEntry struct {
	path  string
	words []string // the subcommands, or the fixed arguments, that may come next
	flags []compFlag
}

func flatten(tree []compNode) []compEntry {
	top := compEntry{flags: []compFlag{{Name: "--help"}, {Name: "--version"}}}
	for _, n := range tree {
		top.words = append(top.words, n.Name)
	}
	out := []compEntry{top}
	var add func(before string, n compNode)
	add = func(before string, n compNode) {
		e := compEntry{path: before + n.Name, words: n.Args, flags: n.Flags}
		for _, s := range n.Subs {
			e.words = append(e.words, s.Name)
		}
		out = append(out, e)
		for _, s := range n.Subs {
			add(e.path+" ", s)
		}
	}
	for _, n := range tree {
		add("", n)
	}
	return out
}

func flagNames(flags []compFlag) []string {
	var names []string
	for _, f := range flags {
		names = append(names, f.Name)
	}
	return names
}

// withSubs are the command paths that a subcommand may follow.
func withSubs() []string {
	var names []string
	for n := range subcommands {
		names = append(names, n)
	}
	for n := range subSubcommands {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// quoted is each of s in a shell's quotes.
func quoted(quote func(string) string, s []string) []string {
	out := make([]string, len(s))
	for i, x := range s {
		out[i] = quote(x)
	}
	return out
}

// shq quotes s for a POSIX shell, and for fish, in single quotes.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func fishq(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func psq(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// bashCompletion is the bash script; zsh runs the same function through its bashcompinit. It
// keeps to what bash 3.2, macOS's own, has: no associative arrays.
func bashCompletion(tree []compNode, zsh bool) string {
	entries := flatten(tree)
	var b strings.Builder
	if zsh {
		b.WriteString("# zsh completion for dropshelf. Load it with: eval \"$(dropshelf completion zsh)\"\n" +
			"(( $+functions[compdef] )) || { autoload -Uz compinit && compinit; }\n" +
			"autoload -U +X bashcompinit && bashcompinit\n\n")
	} else {
		b.WriteString("# bash completion for dropshelf. Load it with: eval \"$(dropshelf completion bash)\"\n\n")
	}
	b.WriteString("_dropshelf_words() {\n    case \"$1\" in\n")
	for _, e := range entries {
		if len(e.words) > 0 {
			fmt.Fprintf(&b, "    %s) echo %s ;;\n", shq(e.path), shq(strings.Join(e.words, " ")))
		}
	}
	b.WriteString("    esac\n}\n\n_dropshelf_flags() {\n    case \"$1\" in\n")
	for _, e := range entries {
		if len(e.flags) > 0 {
			fmt.Fprintf(&b, "    %s) echo %s ;;\n", shq(e.path), shq(strings.Join(flagNames(e.flags), " ")))
		}
	}
	b.WriteString("    esac\n}\n\n" +
		"# _dropshelf_values prints the choices of a flag that takes a value, and fails for one that takes none.\n" +
		"_dropshelf_values() {\n    case \"$1|$2\" in\n")
	for _, e := range entries {
		for _, f := range e.flags {
			if f.Value {
				fmt.Fprintf(&b, "    %s) echo %s ;;\n", shq(e.path+"|"+f.Name), shq(strings.Join(f.Choices, " ")))
			}
		}
	}
	b.WriteString("    *) return 1 ;;\n    esac\n}\n\n")
	fmt.Fprintf(&b, `_dropshelf() {
    local cur="${COMP_WORDS[COMP_CWORD]}" at="" i=1 w values
    # at is the command, and its subcommand, typed so far; flags and their values are skipped.
    while [ "$i" -lt "$COMP_CWORD" ]; do
        w="${COMP_WORDS[i]}"
        i=$((i + 1))
        case "$w" in
        -*=*) continue ;;
        -*)
            if _dropshelf_values "$at" "$w" >/dev/null; then i=$((i + 1)); fi
            continue
            ;;
        esac
        if [ -z "$at" ]; then
            at="$w"
        else
            case "$at" in
            %s) at="$at $w" ;;
            esac
        fi
    done
    COMPREPLY=()
    if [ "$COMP_CWORD" -gt 1 ]; then
        w="${COMP_WORDS[COMP_CWORD-1]}"
        case "$w" in
        -*=*) ;;
        -*)
            if values="$(_dropshelf_values "$at" "$w")"; then
                if [ -n "$values" ]; then COMPREPLY=($(compgen -W "$values" -- "$cur")); fi
                return 0
            fi
            ;;
        esac
    fi
    case "$cur" in
    -*) COMPREPLY=($(compgen -W "$(_dropshelf_flags "$at")" -- "$cur")) ;;
    *) COMPREPLY=($(compgen -W "$(_dropshelf_words "$at")" -- "$cur")) ;;
    esac
}

complete -o default -F _dropshelf dropshelf
`, strings.Join(quoted(shq, withSubs()), "|"))
	return b.String()
}

// fishCompletion is the fish script: one complete line per command, subcommand and flag, each
// under a condition on the command path typed so far.
func fishCompletion(tree []compNode) string {
	entries := flatten(tree)
	var valueFlags []string
	for _, e := range entries {
		for _, f := range e.flags {
			if f.Value && !slices.Contains(valueFlags, f.Name) {
				valueFlags = append(valueFlags, f.Name)
			}
		}
	}
	sort.Strings(valueFlags)
	var b strings.Builder
	fmt.Fprintf(&b, `# fish completion for dropshelf. Load it with: dropshelf completion fish | source

# __dropshelf_at succeeds when the command, and its subcommand, typed so far are the arguments.
function __dropshelf_at
    set -l words (commandline -opc)
    set -e words[1]
    set -l at
    set -l i 1
    while test $i -le (count $words)
        set -l w $words[$i]
        set i (math $i + 1)
        if string match -q -- '-*' $w
            if not string match -q -- '*=*' $w; and contains -- $w %s
                set i (math $i + 1)
            end
            continue
        end
        if test (count $at) -eq 0
            set at $w
        else if contains -- "$at" %s
            set at $at $w
        end
    end
    test "$at" = "$argv"
end

complete -c dropshelf -n '__dropshelf_at' -f
`, strings.Join(valueFlags, " "), strings.Join(quoted(fishq, withSubs()), " "))
	for _, n := range tree {
		fmt.Fprintf(&b, "complete -c dropshelf -n '__dropshelf_at' -a %s -d %s\n", fishq(n.Name), fishq(n.Summary))
	}
	for _, e := range entries {
		if e.path == "" {
			continue
		}
		cond := fishq("__dropshelf_at " + e.path)
		if len(e.words) > 0 {
			fmt.Fprintf(&b, "complete -c dropshelf -n %s -f -a %s\n", cond, fishq(strings.Join(e.words, " ")))
		}
		for _, f := range e.flags {
			line := "complete -c dropshelf -n " + cond
			if strings.HasPrefix(f.Name, "--") {
				line += " -l " + f.Name[2:]
			} else {
				line += " -s " + f.Name[1:]
			}
			switch {
			case len(f.Choices) > 0:
				line += " -x -a " + fishq(strings.Join(f.Choices, " "))
			case f.Value:
				line += " -r"
			}
			if f.Usage != "" {
				line += " -d " + fishq(f.Usage)
			}
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// powershellCompletion is the PowerShell script, a native argument completer with the tree inside
// it, so it needs nothing in the session's scope.
func powershellCompletion(tree []compNode) string {
	entries := flatten(tree)
	list := func(s []string) string {
		return "@(" + strings.Join(quoted(psq, s), ", ") + ")"
	}
	var words, flags, values strings.Builder
	for _, e := range entries {
		if len(e.words) > 0 {
			fmt.Fprintf(&words, "        %s = %s\n", psq(e.path), list(e.words))
		}
		if len(e.flags) > 0 {
			fmt.Fprintf(&flags, "        %s = %s\n", psq(e.path), list(flagNames(e.flags)))
		}
		for _, f := range e.flags {
			if f.Value {
				fmt.Fprintf(&values, "        %s = %s\n", psq(e.path+"|"+f.Name), list(f.Choices))
			}
		}
	}
	return fmt.Sprintf(`# PowerShell completion for dropshelf. Load it with: dropshelf completion powershell | Out-String | Invoke-Expression
Register-ArgumentCompleter -Native -CommandName 'dropshelf', 'dropshelf.exe' -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $words = @{
%s    }
    $flags = @{
%s    }
    $values = @{
%s    }
    $subs = %s
    $typed = @($commandAst.CommandElements | Where-Object { $_.Extent.StartOffset -lt $cursorPosition } | ForEach-Object { $_.Extent.Text })
    if ($wordToComplete -ne '') { $typed = @($typed | Select-Object -SkipLast 1) }
    # at is the command, and its subcommand, typed so far; flags and their values are skipped.
    $at = ''
    for ($i = 1; $i -lt $typed.Count; $i++) {
        $w = $typed[$i]
        if ($w.StartsWith('-')) {
            if (-not $w.Contains('=') -and $values.ContainsKey("$at|$w")) { $i++ }
            continue
        }
        if ($at -eq '') { $at = $w } elseif ($subs -contains $at) { $at = "$at $w" }
    }
    $candidates = $null
    if ($typed.Count -gt 1 -and $values.ContainsKey("$at|$($typed[-1])")) {
        $candidates = $values["$at|$($typed[-1])"]
    } elseif ($wordToComplete.StartsWith('-')) {
        $candidates = $flags[$at]
    } else {
        $candidates = $words[$at]
    }
    foreach ($c in $candidates) {
        if ($c -like "$wordToComplete*") {
            [System.Management.Automation.CompletionResult]::new($c, $c, 'ParameterValue', $c)
        }
    }
}
`, words.String(), flags.String(), values.String(), list(withSubs()))
}
