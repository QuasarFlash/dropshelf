package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDescribeCoversEveryExitCode(t *testing.T) {
	ref := Describe()
	require.Len(t, ref.ExitCodes, ExitFeatureOff+1)
	for _, e := range ref.ExitCodes {
		require.NotEmpty(t, e.Meaning, "exit code %d has no meaning in exitMeanings", e.Code)
	}
	require.Equal(t, "sign_in", ref.ExitCodes[ExitSignIn].Name)
}

func TestDescribeListsEveryCommandWithItsFlags(t *testing.T) {
	ref := Describe()
	require.Len(t, ref.Commands, len(commands))

	byName := map[string]RefCommand{}
	for _, c := range ref.Commands {
		byName[c.Name] = c
		require.NotEmpty(t, c.Summary, c.Name)
		for _, f := range c.Flags {
			require.NotEmpty(t, f.Usage, "%s %s has no usage text", c.Name, f.Name)
		}
	}

	login := byName["login"]
	require.Equal(t, "sign in to an instance", login.Summary)
	require.Equal(t, "dropshelf login [instance] [--token]", login.Synopsis)

	// The global flags are listed once, not on every command.
	names := func(fs []RefFlag) (out []string) {
		for _, f := range fs {
			out = append(out, f.Name)
		}
		return out
	}
	require.ElementsMatch(t, []string{"--json", "--instance", "-d"}, names(ref.GlobalFlags))
	require.NotContains(t, names(byName["push"].Flags), "--json")
	require.Contains(t, names(byName["push"].Flags), "--publish")

	// Subcommands come with their own flags, and db's with the call its usage spells out.
	var find RefCommand
	for _, s := range byName["db"].Subcommands {
		if s.Name == "db find" {
			find = s
		}
	}
	require.Contains(t, find.Synopsis, "dropshelf db find <coll>")
	queries := byName["queries"]
	findSub := func(list []RefCommand, name string) RefCommand {
		for _, c := range list {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no %q", name)
		return RefCommand{}
	}
	require.Equal(t, "dropshelf queries ask <query> [--param name=value]...", findSub(queries.Subcommands, "queries ask").Synopsis)
	require.Equal(t, "dropshelf queries find [<question>]", findSub(queries.Subcommands, "queries find").Synopsis)
	require.Contains(t, names(find.Flags), "--where")
}

func TestDescribeNestsMigrate(t *testing.T) {
	find := func(list []RefCommand, name string) RefCommand {
		for _, c := range list {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no %q", name)
		return RefCommand{}
	}
	claude := find(find(Describe().Commands, "migrate").Subcommands, "migrate claude")
	require.Equal(t, "dropshelf migrate claude", claude.Synopsis)
	require.Equal(t, "dropshelf migrate claude scan <folder>", find(claude.Subcommands, "migrate claude scan").Synopsis)
}
