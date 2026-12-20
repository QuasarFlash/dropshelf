package changelog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRoot walks up to the directory that holds go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod in any parent directory")
		}
		dir = parent
	}
}

func sound() Release {
	return Release{
		Version: "0.2.0",
		Summary: "MCP servers become a second kind of connector.",
		ReadFirst: []Change{
			{Area: "agents", Title: "`deploy_site` is gone", Body: "Use `write_drop_files`."},
		},
		Items: []Change{
			{Area: "connectors", Kind: KindNew, Title: "MCP servers as sources", Body: "A page calls declared tools.", Href: "/docs/use/mcp-data"},
			{Area: "dashboard", Kind: KindImproved, Title: "A faster list", Body: "The list opens at once."},
			{Area: "agents", Kind: KindFixed, Title: "A draft previews in the viewer", Body: "The viewer framed no preview."},
		},
	}
}

// The files in the repository are the ones the release workflow and the website read.
func TestRepositoryFilesAreSound(t *testing.T) {
	root := repoRoot(t)
	releases, err := Load(filepath.Join(root, "docs", "changelog"), filepath.Join(root, "docs"))
	if err != nil {
		t.Fatalf("docs/changelog:\n%v", err)
	}
	for _, r := range releases {
		_, first, _ := Find(releases, r.Tag())
		if notes := Notes(r, first, Credits{}); strings.Contains(notes, emDash) {
			t.Errorf("%s: the notes hold an em-dash", r.Tag())
		}
	}
}

// The notes link docs pages by address, so a page that moves fails here and not on a published release.
func TestNotesLinkPagesThatExist(t *testing.T) {
	pages, err := Pages(filepath.Join(repoRoot(t), "docs"))
	if err != nil {
		t.Fatal(err)
	}
	notes := Notes(sound(), false, Credits{}) + Notes(sound(), true, Credits{})
	const prefix = "(" + site
	for _, part := range strings.Split(notes, prefix)[1:] {
		path := part[:strings.IndexAny(part, ")#")]
		if strings.HasPrefix(path, "/docs") && !pages[path] {
			t.Errorf("the notes link %s, which is not a docs page", path)
		}
	}
}

func TestProblems(t *testing.T) {
	pages := map[string]bool{"/docs/use/mcp-data": true}
	if got := Problems(sound(), "0.2.0.json", pages); len(got) != 0 {
		t.Fatalf("a sound file has problems: %v", got)
	}
	cases := []struct {
		name   string
		change func(*Release)
		file   string
		want   string
	}{
		{"a v in the version", func(r *Release) { r.Version = "v0.2.0" }, "", "three numbers"},
		{"a pre-release", func(r *Release) { r.Version = "0.2.0-rc.1" }, "", "three numbers"},
		{"another file's name", nil, "0.3.0.json", "must be named 0.2.0.json"},
		{"no summary", func(r *Release) { r.Summary = " " }, "", "summary is missing"},
		{"no items", func(r *Release) { r.Items = nil }, "", "at least one change"},
		{"an unknown area", func(r *Release) { r.Items[0].Area = "sharing" }, "", `area "sharing" is not one of`},
		{"an unknown kind", func(r *Release) { r.Items[0].Kind = "added" }, "", `kind "added" is not one of`},
		{"a kind on a note", func(r *Release) { r.ReadFirst[0].Kind = KindNew }, "", "has no kind"},
		{"a breaking flag on a note", func(r *Release) { r.ReadFirst[0].Breaking = true }, "", "mark the item as breaking"},
		{"a title with a full stop", func(r *Release) { r.Items[1].Title = "A faster list." }, "", "item 2: a title takes no full stop"},
		{"a body without one", func(r *Release) { r.Items[1].Body = "The list opens at once" }, "", "item 2: a body ends with a full stop"},
		{"an em-dash", func(r *Release) { r.Items[2].Body = "The viewer " + emDash + " framed nothing." }, "", "item 3: no em-dashes"},
		{"an open backtick", func(r *Release) { r.ReadFirst[0].Body = "Use `write_drop_files." }, "", "read first 1: a backtick is not closed"},
		{"a link that is not a docs path", func(r *Release) { r.Items[0].Href = "https://example.com" }, "", "href must be a docs path"},
		{"a docs page that is not there", func(r *Release) { r.Items[0].Href = "/docs/use/nothing" }, "", "is not a docs page"},
		{"a pull request on a note", func(r *Release) { r.ReadFirst[0].PRs = []int{13} }, "", "read first 1: a Read first note names no pull requests"},
		{"a pull request that is no number", func(r *Release) { r.Items[0].PRs = []int{0} }, "", "item 1: pull request 0 is not a number"},
		{"a pull request named twice", func(r *Release) { r.Items[1].PRs = []int{13, 13} }, "", "item 2: pull request 13 is named twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := sound()
			r.Items = append([]Change(nil), r.Items...)
			r.ReadFirst = append([]Change(nil), r.ReadFirst...)
			if c.change != nil {
				c.change(&r)
			}
			got := strings.Join(Problems(r, c.file, pages), "\n")
			if !strings.Contains(got, c.want) {
				t.Errorf("problems are %q, want one with %q", got, c.want)
			}
		})
	}
}

// A release's date is its tag's, so a file that carries one is refused rather than believed.
func TestParseRefusesAFieldTheFormatLacks(t *testing.T) {
	_, err := Parse([]byte(`{"version":"0.2.0","date":"2027-01-27","summary":"s","items":[]}`))
	if err == nil || !strings.Contains(err.Error(), `"date"`) {
		t.Fatalf("err is %v, want the unknown field named", err)
	}
}

func TestBreakingFlag(t *testing.T) {
	const entry = `{"version":"0.2.0","summary":"A fix.","items":[{"area":"security","kind":"fixed","title":"Session checks","body":"Sign in again.","breaking":true}]}`
	r, err := Parse([]byte(entry))
	if err != nil {
		t.Fatal(err)
	}
	if got := Problems(r, "", nil); len(got) > 0 || !r.Items[0].Breaking {
		t.Fatalf("a breaking security fix must be valid: %+v, %v", r, got)
	}
	if !strings.Contains(Notes(r, true, Credits{}), "### Security\n") {
		t.Error("the notes by area lack Security")
	}
	r, err = Parse([]byte(strings.Replace(entry, "true", "false", 1)))
	if err != nil || r.Items[0].Breaking || strings.Contains(Notes(r, false, Credits{}), "Read first") {
		t.Errorf("a false flag must leave the fix out of Read first: %+v, %v", r, err)
	}
	for _, value := range []string{`"true"`, "null", "1", "[]", "{}"} {
		if _, err := Parse([]byte(strings.Replace(entry, "true", value, 1))); err == nil || !strings.Contains(err.Error(), "breaking") {
			t.Errorf("breaking=%s: want an error naming the flag, got %v", value, err)
		}
	}
	for _, data := range []string{
		`{"readFirst":[{"area":"agents","title":"Check the script","body":"Run the check.","breaking":false}]}`,
		strings.Replace(entry, "breaking", "breakng", 1),
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("unexpected field accepted in %s", data)
		}
	}
}

func TestLoadSortsNewestFirstAndRefusesABadFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := func(v string) string {
		return `{"version":"` + v + `","summary":"s","items":[{"area":"agents","kind":"fixed","title":"t","body":"b."}]}`
	}
	if _, err := Load(dir, ""); err == nil {
		t.Fatal("an empty directory loaded")
	}
	for _, v := range []string{"0.2.0", "0.10.0", "0.1.1", "0.1.0"} {
		write(v+".json", file(v))
	}
	releases, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range releases {
		got = append(got, r.Version)
	}
	if want := "0.10.0 0.2.0 0.1.1 0.1.0"; strings.Join(got, " ") != want {
		t.Fatalf("order is %v, want %s", got, want)
	}
	if _, first, ok := Find(releases, "v0.1.0"); !ok || !first {
		t.Errorf("v0.1.0: found %v, first %v, want both", ok, first)
	}
	if _, first, ok := Find(releases, "v0.2.0"); !ok || first {
		t.Errorf("v0.2.0: found %v, first %v, want found and not first", ok, first)
	}
	if _, _, ok := Find(releases, "v0.3.0"); ok {
		t.Error("v0.3.0 was found")
	}

	write("0.3.0.json", strings.Replace(file("0.3.0"), `"agents"`, `"ops"`, 1))
	if _, err := Load(dir, ""); err == nil || !strings.Contains(err.Error(), "0.3.0.json") {
		t.Fatalf("err is %v, want the bad file named", err)
	}
}

func TestPages(t *testing.T) {
	docs := t.TempDir()
	for _, p := range []string{"(docs)/index.mdx", "(docs)/use/share.mdx", "reference/index.mdx", "reference/cli.mdx", "old-guide.md"} {
		path := filepath.Join(docs, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pages, err := Pages(docs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/docs", "/docs/use/share", "/docs/reference", "/docs/reference/cli"} {
		if !pages[want] {
			t.Errorf("%s is missing from %v", want, pages)
		}
	}
	if len(pages) != 4 {
		t.Errorf("pages are %v, want four", pages)
	}
}

func TestNotes(t *testing.T) {
	later := Notes(sound(), false, Credits{})
	for _, want := range []string{
		"MCP servers become a second kind of connector.\n\n## Read first\n\n- **`deploy_site` is gone.** Use `write_drop_files`.\n",
		"\n## New\n\n- **MCP servers as sources.** A page calls declared tools.\n",
		"\n## Improved\n\n- **A faster list.** The list opens at once.\n",
		"\n## Fixed\n\n- **A draft previews in the viewer.** The viewer framed no preview.\n",
		"version `0.2.0`",
		"ghcr.io/dropshelf/dropshelf:v0.2.0",
		"`dropshelf upgrade`",
		"https://dropshelf.ai/changelog#v0.2.0",
	} {
		if !strings.Contains(later, want) {
			t.Errorf("the notes lack %q:\n%s", want, later)
		}
	}
	if order := []int{strings.Index(later, "## Read first"), strings.Index(later, "## New"), strings.Index(later, "## Improved"), strings.Index(later, "## Fixed"), strings.Index(later, "## Get it"), strings.Index(later, "## Links")}; !ascending(order) {
		t.Errorf("the sections are out of order: %v", order)
	}

	// A patch has fixes only, and a section with nothing in it is left out.
	patch := sound()
	patch.ReadFirst, patch.Items = nil, patch.Items[2:]
	if got := Notes(patch, false, Credits{}); strings.Contains(got, "## New") || strings.Contains(got, "## Read first") || !strings.Contains(got, "## Fixed") {
		t.Errorf("a patch's notes have the wrong sections:\n%s", got)
	}

	// The first release lists what is in it by area, in the areas' order, and has nothing to upgrade from.
	first := Notes(sound(), true, Credits{})
	if strings.Contains(first, "## New") || strings.Contains(first, "Upgrade an instance") {
		t.Errorf("the first release's notes compare with an earlier one:\n%s", first)
	}
	if order := []int{strings.Index(first, "## What's in it"), strings.Index(first, "### Agents, MCP and CLI"), strings.Index(first, "### Connectors"), strings.Index(first, "### Dashboard and viewer")}; !ascending(order) {
		t.Errorf("the first release's areas are out of order: %v", order)
	}
}

func TestNotesIncludeBreakingItemsOnceInReadFirst(t *testing.T) {
	r := sound()
	r.Items[1].Breaking = true
	r.Items[1].PRs = []int{13}
	r.Items[2].Breaking = true
	r.ReadFirst = append(r.ReadFirst, Change{Area: "agents", Title: r.Items[2].Title, Body: "Check the draft address."})
	notes := Notes(r, false, Credits{ByPull: map[int][]string{13: {"alex"}}})
	before, changes, ok := strings.Cut(notes, "## New")
	if !ok || !strings.HasSuffix(before, "## Read first\n\n"+
		"- **`deploy_site` is gone.** Use `write_drop_files`.\n"+
		"- **Breaking** · **A draft previews in the viewer.** Check the draft address.\n"+
		"- **Breaking** · **A faster list.** The list opens at once.\n\n") {
		t.Errorf("wrong upgrade instructions:\n%s", before)
	}
	for _, want := range []string{
		"## Improved\n\n- **Breaking** · **A faster list.** The list opens at once. Thanks to @alex.",
		"## Fixed\n\n- **Breaking** · **A draft previews in the viewer.** The viewer framed no preview.",
	} {
		if !strings.Contains(changes, want) {
			t.Errorf("the changes lack %q:\n%s", want, changes)
		}
	}
	if r.ReadFirst[1].Breaking {
		t.Error("printing notes modified the release")
	}
}

func ascending(at []int) bool {
	for i, v := range at {
		if v < 0 || (i > 0 && v <= at[i-1]) {
			return false
		}
	}
	return true
}
