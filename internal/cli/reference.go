package cli

import (
	"context"
	"flag"
	"io"
	"strings"
)

// The CLI described for the documentation site: api/cli.json, which cligen prints. It reads the same
// command table, subcommands and flag sets the completion scripts read (completion.go), so a new
// command or flag reaches the reference without anyone writing it down twice.

// Reference is every command, the flags every command takes, and the exit codes.
type Reference struct {
	GlobalFlags []RefFlag    `json:"globalFlags"`
	Commands    []RefCommand `json:"commands"`
	ExitCodes   []RefExit    `json:"exitCodes"`
}

// RefCommand is one command or subcommand.
type RefCommand struct {
	Name        string       `json:"name"`
	Summary     string       `json:"summary,omitempty"`
	Synopsis    string       `json:"synopsis"`
	Flags       []RefFlag    `json:"flags"`
	Subcommands []RefCommand `json:"subcommands,omitempty"`
}

// RefFlag is one flag. Value is whether it takes one; Default is empty when it has none worth saying.
type RefFlag struct {
	Name    string   `json:"name"`
	Value   bool     `json:"value"`
	Default string   `json:"default,omitempty"`
	Usage   string   `json:"usage"`
	Choices []string `json:"choices,omitempty"`
}

// RefExit is one exit code: its number, the name the --json error document gives it, and what it means.
type RefExit struct {
	Code    int    `json:"code"`
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// exitMeanings say what each exit code means, for the reference. A code missing here fails
// TestDescribeCoversEveryExitCode.
var exitMeanings = map[int]string{
	ExitOK:         "Done.",
	ExitFailure:    "Anything else that went wrong.",
	ExitUsage:      "The command line is wrong, such as a missing argument or a delete without --yes.",
	ExitSignIn:     "Not signed in, or the instance refused the sign-in.",
	ExitConflict:   "Someone published first: pull, then push again.",
	ExitLimit:      "A size or storage limit stopped it.",
	ExitFeatureOff: "The instance has that feature turned off.",
}

// globalFlagNames are the flags every command's flag set carries (app.flags).
var globalFlagNames = []string{"json", "instance", "d"}

// Describe is the CLI's reference.
func Describe() Reference {
	a := &app{env: Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""),
		Getenv: func(string) string { return "" }}, ctx: context.Background()}
	ref := Reference{GlobalFlags: refFlags(a.flags(""), true), Commands: []RefCommand{}}
	for _, node := range a.completionTree() {
		summary, synopsis := splitSummary(node.Name, node.Summary)
		cmd := RefCommand{Name: node.Name, Summary: summary, Synopsis: synopsis, Flags: describedFlags(node.Name)}
		cmd.Subcommands = describeSubs(node.Subs, node.Name)
		ref.Commands = append(ref.Commands, cmd)
	}
	for code := ExitOK; code <= ExitFeatureOff; code++ {
		ref.ExitCodes = append(ref.ExitCodes, RefExit{Code: code, Name: errorCode(code), Meaning: exitMeanings[code]})
	}
	ref.ExitCodes[0].Name = ""
	return ref
}

// describeSubs are the subcommands below a command, and theirs. path is the words before them.
func describeSubs(subs []compNode, path ...string) []RefCommand {
	var out []RefCommand
	for _, sub := range subs {
		words := append(append([]string{}, path...), sub.Name)
		out = append(out, RefCommand{
			Name:        strings.Join(words, " "),
			Synopsis:    subSynopsis(path[0], strings.Join(words[1:], " ")),
			Flags:       describedFlags(words...),
			Subcommands: describeSubs(sub.Subs, words...),
		})
	}
	return out
}

// splitSummary splits "sign in to an instance: login [instance] [--token]" into what the command does
// and how it is called. A summary with no call in it is called by its bare name.
func splitSummary(name, summary string) (string, string) {
	if what, call, ok := strings.Cut(summary, ": "); ok && strings.HasPrefix(call, name) {
		return what, "dropshelf " + call
	}
	return summary, "dropshelf " + name
}

// subSynopsis is a subcommand's call: the usage of db and migrate spells each one out; the others are
// the bare words.
func subSynopsis(cmd, sub string) string {
	text := map[string]string{"db": dbUsage, "migrate": migrateUsage, "queries": queriesUsage}[cmd]
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "dropshelf "+cmd+" "+sub+" ") || line == "dropshelf "+cmd+" "+sub {
			// The usage aligns a note after the call; the call is what comes before the gap.
			call, _, _ := strings.Cut(line, "   ")
			return strings.TrimSpace(call)
		}
	}
	return "dropshelf " + cmd + " " + sub
}

// describedFlags runs a command line with -h, as completion does, and reads its flags other than the
// global ones.
func describedFlags(args ...string) []RefFlag {
	run := &app{env: Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""),
		Getenv: func(string) string { return "" }}, ctx: context.Background()}
	func() {
		defer func() { _ = recover() }()
		_ = commands[args[0]].run(run, append(append([]string{}, args[1:]...), "-h"))
	}()
	if run.parsed == nil {
		return []RefFlag{}
	}
	return refFlags(run.parsed, false)
}

func refFlags(fs *flag.FlagSet, globals bool) []RefFlag {
	out := []RefFlag{}
	fs.VisitAll(func(f *flag.Flag) {
		isGlobal := false
		for _, g := range globalFlagNames {
			isGlobal = isGlobal || f.Name == g
		}
		if isGlobal != globals {
			return
		}
		name := "--" + f.Name
		if len(f.Name) == 1 {
			name = "-" + f.Name
		}
		b, isBool := f.Value.(interface{ IsBoolFlag() bool })
		value := !isBool || !b.IsBoolFlag()
		rf := RefFlag{Name: name, Value: value, Usage: f.Usage}
		if value && f.DefValue != "" && f.DefValue != "0" && f.DefValue != "[]" {
			rf.Default = f.DefValue
		}
		if value {
			rf.Choices = flagChoices(f.Name)
		}
		out = append(out, rf)
	})
	return out
}
