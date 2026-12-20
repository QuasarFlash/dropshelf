// Package changelog reads and checks the release files in docs/changelog/, and writes a release's
// notes from its file.
//
// A release is written once, as docs/changelog/<version>.json: what changed, each change filed under
// one area of the product and one kind. The website's changelog is built from these files, and the
// text on the GitHub release is the same file in a shorter form (Notes), so the two cannot disagree.
// A file carries no date: a release's date is its tag's, and whoever copies the files reads it there.
//
// See contributing/release/entry.md for how to write an entry and choose an area.
package changelog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/dropshelf/dropshelf/internal/compat"
)

// Area is a part of the product, as a reader thinks of it. Every change is filed under one.
type Area struct {
	// Key is what a release file carries. It is permanent: it is in every file, in addresses people
	// have saved and in the changelog's feed, so a key is never renamed or merged.
	Key string
	// Short is the label on a chip, Label the area's full name.
	Short, Label string
}

// Areas are the areas, in the order the changelog shows them. The website keeps the same list with a
// glyph for each (lib/changelog.ts there), and refuses a file that names an area it does not have.
var Areas = []Area{
	{"publishing", "Publishing", "Publishing and versions"},
	{"access", "Access", "Access and sharing"},
	{"feedback", "Feedback", "People and feedback"},
	{"platform", "Platform", "Drop platform"},
	{"agents", "Agents", "Agents, MCP and CLI"},
	{"connectors", "Connectors", "Connectors"},
	{"dashboard", "Dashboard", "Dashboard and viewer"},
	{"self-hosting", "Self-hosting", "Self-hosting"},
	{"security", "Security", "Security"},
}

// The kinds of change.
const (
	KindNew      = "new"
	KindImproved = "improved"
	KindFixed    = "fixed"
)

// Kinds are the kinds of change, in the order the notes list them.
var Kinds = []string{KindNew, KindImproved, KindFixed}

// Change is one change in a release, or one note in its Read first, which has no kind.
type Change struct {
	Area string `json:"area"`
	Kind string `json:"kind,omitempty"`
	// Breaking puts the item in Read first as well as under its kind.
	Breaking bool   `json:"breaking,omitempty"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	// Href is a docs page that says more, as a site path: /docs/use/share.
	Href string `json:"href,omitempty"`
	// PRs are the pull requests the change came from, by number. The notes thank the people who
	// opened them and the co-authors their commits name, other than the maintainers (see Credits).
	// An item may carry them; a Read first note may not.
	PRs []int `json:"prs,omitempty"`
}

// UnmarshalJSON distinguishes an omitted breaking flag from null (which encoding/json
// silently accepts for a bool) and from a flag supplied on a note.
func (c *Change) UnmarshalJSON(data []byte) error {
	type plain Change
	var v struct {
		plain
		Breaking json.RawMessage `json:"breaking"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	*c = Change(v.plain)
	if v.Breaking == nil {
		return nil
	}
	if c.Kind == "" {
		return fmt.Errorf("breaking belongs on an item with a kind")
	}
	switch string(v.Breaking) {
	case "true":
		c.Breaking = true
	case "false":
	default:
		return fmt.Errorf("breaking must be true or false")
	}
	return nil
}

// Release is a release file.
type Release struct {
	// Version is three numbers with no "v": 0.2.1. A pre-release gets no file.
	Version string `json:"version"`
	// Summary is one sentence saying what this release is.
	Summary string `json:"summary"`
	// ReadFirst is what an operator must know or do before upgrading to this release.
	ReadFirst []Change `json:"readFirst,omitempty"`
	Items     []Change `json:"items"`
}

// Tag is the release's git tag: v0.2.1.
func (r Release) Tag() string { return "v" + r.Version }

var (
	version = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	docPath = regexp.MustCompile(`^/docs(/[a-z0-9-]+)*$`)
)

// emDash is spelled by its code point so this file passes the rule it enforces.
var emDash = string(rune(0x2014))

// Parse reads a release file. A field the format does not have is an error, so a typo in a name
// never passes as an absent value.
func Parse(data []byte) (Release, error) {
	var r Release
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Release{}, err
	}
	return r, nil
}

// Problems is everything wrong with one release file, as sentences; none means the file is sound.
// name is the file's name, and pages the docs pages an href may lead to (see Pages); either may be
// empty to skip that check.
func Problems(r Release, name string, pages map[string]bool) []string {
	var out []string
	if !version.MatchString(r.Version) {
		out = append(out, `version must be three numbers, such as 0.2.1, with no "v" and no suffix`)
	} else if name != "" && name != r.Version+".json" {
		out = append(out, fmt.Sprintf("the file must be named %s.json", r.Version))
	}
	if strings.TrimSpace(r.Summary) == "" {
		out = append(out, "summary is missing")
	} else if strings.Contains(r.Summary, emDash) {
		out = append(out, "summary: no em-dashes")
	}
	entry := func(where string, c Change, withKind bool) {
		if !isArea(c.Area) {
			out = append(out, fmt.Sprintf("%s: area %q is not one of %s", where, c.Area, strings.Join(areaKeys(), ", ")))
		}
		switch {
		case withKind && !isKind(c.Kind):
			out = append(out, fmt.Sprintf("%s: kind %q is not one of %s", where, c.Kind, strings.Join(Kinds, ", ")))
		case !withKind && c.Kind != "":
			out = append(out, where+": a Read first note has no kind")
		}
		switch t := strings.TrimSpace(c.Title); {
		case t == "":
			out = append(out, where+": title is missing")
		case strings.HasSuffix(t, ".") || strings.HasSuffix(t, "!"):
			out = append(out, where+": a title takes no full stop")
		}
		switch b := strings.TrimSpace(c.Body); {
		case b == "":
			out = append(out, where+": body is missing")
		case !strings.HasSuffix(b, ".") && !strings.HasSuffix(b, ")") && !strings.HasSuffix(b, "`"):
			out = append(out, where+": a body ends with a full stop")
		}
		if strings.Contains(c.Title+c.Body, emDash) {
			out = append(out, where+": no em-dashes")
		}
		if strings.Count(c.Title, "`")%2 != 0 || strings.Count(c.Body, "`")%2 != 0 {
			out = append(out, where+": a backtick is not closed")
		}
		switch {
		case c.Href == "":
		case !docPath.MatchString(c.Href):
			out = append(out, where+": href must be a docs path, such as /docs/use/share")
		case pages != nil && !pages[c.Href]:
			out = append(out, fmt.Sprintf("%s: href %s is not a docs page", where, c.Href))
		}
		if !withKind && len(c.PRs) > 0 {
			out = append(out, where+": a Read first note names no pull requests; name them on the item")
		}
		if !withKind && c.Breaking {
			out = append(out, where+": mark the item as breaking instead of its Read first note")
		}
		seen := map[int]bool{}
		for _, n := range c.PRs {
			switch {
			case n <= 0:
				out = append(out, fmt.Sprintf("%s: pull request %d is not a number GitHub gives", where, n))
			case seen[n]:
				out = append(out, fmt.Sprintf("%s: pull request %d is named twice", where, n))
			}
			seen[n] = true
		}
	}
	if len(r.Items) == 0 {
		out = append(out, "items must hold at least one change")
	}
	for i, c := range r.Items {
		entry(fmt.Sprintf("item %d", i+1), c, true)
	}
	for i, c := range r.ReadFirst {
		entry(fmt.Sprintf("read first %d", i+1), c, false)
	}
	return out
}

func areaKeys() []string {
	keys := make([]string, len(Areas))
	for i, a := range Areas {
		keys[i] = a.Key
	}
	return keys
}

func isArea(key string) bool {
	for _, a := range Areas {
		if a.Key == key {
			return true
		}
	}
	return false
}

func isKind(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Load reads every release file in dir, newest first, and refuses the lot when any file has a
// problem. docs is the documentation tree an href leads into; empty skips that check.
func Load(dir, docs string) ([]Release, error) {
	var pages map[string]bool
	if docs != "" {
		var err error
		if pages, err = Pages(docs); err != nil {
			return nil, err
		}
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s holds no release file", dir)
	}
	var (
		releases []Release
		problems []string
	)
	for _, path := range names {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		r, err := Parse(data)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		for _, p := range Problems(r, filepath.Base(path), pages) {
			problems = append(problems, fmt.Sprintf("%s: %s", path, p))
		}
		releases = append(releases, r)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	// Sound files are named for their versions, so no two hold the same one.
	sort.Slice(releases, func(i, j int) bool { return older(releases[j], releases[i]) })
	return releases, nil
}

func older(a, b Release) bool {
	x, _ := compat.Parse(a.Tag())
	y, _ := compat.Parse(b.Tag())
	return x.Less(y)
}

// Pages is the set of site paths the documentation under docs has a page at: docs/use/share.mdx is
// /docs/use/share. A folder in brackets groups pages without being part of their address, and an
// index page has its folder's address.
func Pages(docs string) (map[string]bool, error) {
	pages := map[string]bool{}
	err := filepath.WalkDir(docs, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".mdx") {
			return err
		}
		rel, err := filepath.Rel(docs, strings.TrimSuffix(path, ".mdx"))
		if err != nil {
			return err
		}
		at := "/docs"
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			if strings.HasPrefix(part, "(") || part == "index" {
				continue
			}
			at += "/" + part
		}
		pages[at] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("%s has no .mdx pages", docs)
	}
	return pages, nil
}

// Find is the release with the given tag (v0.2.1), and whether it is the first release: the oldest
// one the files hold.
func Find(releases []Release, tag string) (r Release, first, ok bool) {
	for i, r := range releases {
		if r.Tag() == tag {
			return r, i == len(releases)-1, true
		}
	}
	return Release{}, false, false
}

const (
	site  = "https://dropshelf.ai"
	repo  = "https://github.com/dropshelf/dropshelf"
	chart = "oci://ghcr.io/dropshelf/charts/dropshelf"
	image = "ghcr.io/dropshelf/dropshelf"
)

// upgradeNotes keeps the author's instructions when a matching note exists, then adds
// the remaining breaking changes in file order. Only the regular items carry credits.
func (r Release) upgradeNotes() []Change {
	notes := slices.Clone(r.ReadFirst)
	for _, item := range r.Items {
		if !item.Breaking {
			continue
		}
		i := slices.IndexFunc(notes, func(n Change) bool {
			return n.Area == item.Area && n.Title == item.Title
		})
		if i >= 0 {
			notes[i].Breaking = true
			continue
		}
		notes = append(notes, Change{Area: item.Area, Title: item.Title, Body: item.Body, Breaking: true})
	}
	return notes
}

// Notes is the text of the release on GitHub, in Markdown: what the release is, what to read before
// upgrading, the changes by kind, how to get it, and where to read more. It says nothing the release
// file does not, so approving the file approves the notes.
//
// first is whether this is the first release, which has no earlier version to compare with: its
// changes are what is in it rather than what is new, and nobody upgrades to it.
//
// credits are the people to thank, as Thank works them out from the pull requests; the zero value
// thanks nobody. An item ends with the people of the pull requests it names, and the people of any
// other pull request in the release are thanked in one line after the changes.
func Notes(r Release, first bool, credits Credits) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	item := func(c Change) {
		var label string
		if c.Breaking {
			label = "**Breaking** · "
		}
		line("- %s**%s.** %s%s", label, c.Title, c.Body, credits.thanks(c))
	}
	list := func(heading string, changes []Change) {
		if len(changes) == 0 {
			return
		}
		line("\n## %s\n", heading)
		for _, c := range changes {
			item(c)
		}
	}
	of := func(kind string) []Change {
		var out []Change
		for _, c := range r.Items {
			if c.Kind == kind {
				out = append(out, c)
			}
		}
		return out
	}

	line("%s", r.Summary)
	list("Read first", r.upgradeNotes())
	if first {
		// Everything is new in the first release, and there is a lot of it: one group per area.
		line("\n## What's in it")
		for _, a := range Areas {
			var in []Change
			for _, c := range r.Items {
				if c.Area == a.Key {
					in = append(in, c)
				}
			}
			if len(in) == 0 {
				continue
			}
			line("\n### %s\n", a.Label)
			for _, c := range in {
				item(c)
			}
		}
	} else {
		list("New", of(KindNew))
		list("Improved", of(KindImproved))
		list("Fixed", of(KindFixed))
	}

	if len(credits.Others) > 0 {
		line("\nAlso thanks to %s for their contributions to this release.", people(credits.Others))
	}

	line("\n## Get it\n")
	if !first {
		line("- **Upgrade an instance:** [Upgrade dropshelf](%s/docs/self-host/operate/upgrade) has the steps.", site)
	}
	line("- **Helm:** `%s`, version `%s`. [Install with Helm](%s/docs/self-host/install/helm)", chart, r.Version, site)
	line("- **Image:** `%s:%s` for `linux/amd64` and `linux/arm64`. [Run on a single host](%s/docs/self-host/install/single-host)", image, r.Tag(), site)
	if first {
		line("- **CLI:** the archives below, or the install line your instance shows, which checks the download against `SHA256SUMS`.")
	} else {
		line("- **CLI:** `dropshelf upgrade`, or the archives below.")
	}

	line("\n## Links\n")
	line("- [Changelog](%s/changelog#%s): this release with its changes sorted by area", site, r.Tag())
	line("- [Docs](%s/docs) and [Releases and versions](%s/docs/reference/project/releases)", site, site)
	line("- [Issues](%s/issues) for questions and bugs", repo)
	line("- [SECURITY.md](%s/blob/main/SECURITY.md) to report a security problem privately", repo)
	return b.String()
}
