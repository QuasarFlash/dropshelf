package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/client"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf migrate <source> check: what is still missing before the rewritten page is published. It
// says everything it finds at once, and changes nothing.

// A checkFailure is one thing that is missing. File is relative to the export folder.
type checkFailure struct {
	Check   string `json:"check"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

type checkReport struct {
	OK       bool           `json:"ok"`
	Failures []checkFailure `json:"failures"`
	Preview  string         `json:"preview,omitempty"`
	Live     bool           `json:"live,omitempty"` // it is published already
	Notes    []string       `json:"notes,omitempty"`
}

// A checker is one run of the command.
type checker struct {
	*app
	src    migrate.Source
	folder string // as the person named it
	f      *migrate.Folder
	st     *migrate.State
	report checkReport
}

func (k *checker) fail(check, file string, line int, format string, args ...any) {
	k.report.Failures = append(k.report.Failures, checkFailure{check, file, line, oneLine(fmt.Sprintf(format, args...))})
}

// command is another step of this migration, as the person runs it.
func (k *checker) command(step string) string {
	return "dropshelf migrate " + k.src.Name() + " " + step + " " + shellQuote(k.folder)
}

func (a *app) migrateCheck(src migrate.Source, args []string) error {
	pos, err := parse(a.flags("migrate "+src.Name()+" check"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("name the folder the page was exported to: dropshelf migrate %s check <folder>", src.Name())
	}
	k := &checker{app: a, src: src, folder: pos[0], report: checkReport{Failures: []checkFailure{}}}
	if k.f, k.st, err = a.scanned(src, pos[0]); err != nil {
		if k.st == nil || k.st.Kind != "" {
			return err
		}
		k.fail("scan", "", 0, "the page was not scanned: run %s first", k.command("scan"))
		return k.done()
	}
	switch i, err := os.Lstat(filepath.Join(k.f.Dir, "drop")); {
	case err == nil && i.IsDir():
	case err == nil:
		k.fail("scan", "", 0, "drop in %s is a link or a file: the rewritten page goes in a folder of its own there", k.folder)
		return k.done()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	case k.st.Kind == migrate.ExportPlain:
		k.report.OK = true
		return a.out(k.report, "Plain page: nothing to check. "+pushPlain(k.f, k.folder))
	default:
		k.fail("scan", "", 0, "there is no drop/ folder in %s: the rewritten page goes there", k.folder)
		return k.done()
	}
	// The folder's own link says which drop it is, as in every command that is run inside it.
	a.env.Dir = filepath.Join(k.f.Dir, "drop")
	l, base, err := ReadLink(a.env.Dir)
	if err != nil {
		return err
	}
	if l != nil && a.drop != "" && a.drop != l.Slug {
		return usage("drop/ is linked to %s, so that is the drop to check, not %s. If %s was renamed to it: cd %s && dropshelf link %s --force, then push it again", l.Slug, a.drop, l.Slug, shellQuote(k.drops()), a.drop)
	}
	switch news, err := migrate.News(src, k.f, k.st); {
	case err != nil:
		k.fail("scan", "", 0, "the export cannot be read as it is now: %s", err)
	case news != "":
		k.fail("scan", "", 0, "the export holds %s, which the scan did not see: run %s again", news, k.command("scan"))
	}
	tree, err := ScanTree(a.env.Dir, base)
	if err != nil {
		k.fail("calls", "", 0, "drop/ cannot be pushed as it is: %s", err)
	} else if err := k.page(tree); err != nil {
		return err
	}
	k.queries(tree)
	var versions []client.Version
	if l == nil {
		k.fail("pushed", "", 0, "drop/ is linked to no drop: push it first: cd %s && dropshelf push --draft --type site --slug <slug>", shellQuote(k.drops()))
	} else if versions, err = k.instance(l); err != nil {
		k.fail("drop", "", 0, "%s", k.describe(err))
	}
	k.decisions()
	k.moved()
	if len(k.report.Failures) == 0 {
		k.pushed(l, base, tree, versions)
	}
	return k.done()
}

// drops is the drop's folder, as the person would name it.
func (k *checker) drops() string { return filepath.Join(k.folder, "drop") }

// page looks for what is left of the platform in what a push sends.
func (k *checker) page(tree *Tree) error {
	var files []string
	for name := range tree.Files {
		// What the push carries over from the version it is built on is not in the folder.
		if i, err := os.Lstat(filepath.Join(k.env.Dir, filepath.FromSlash(name))); err == nil && i.Mode().IsRegular() && leftOutNow(tree, name) == "" {
			files = append(files, name)
		}
	}
	slices.Sort(files)
	left, err := k.src.Left(k.f, k.st, k.env.Dir, files)
	if err != nil {
		return err
	}
	calls := false
	for _, x := range left {
		if x.Note {
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("drop/%s:%d: %s", x.File, x.Line, x.Msg))
			continue
		}
		calls = calls || x.Check == "calls"
		k.fail(x.Check, "drop/"+x.File, x.Line, "%s", x.Msg)
	}
	if calls {
		for _, x := range k.st.Sites {
			if x.Kind == migrate.KindUnresolved {
				k.fail("unresolved", k.f.Root()+"/"+x.File, x.Line, "the scan could not read %s, and the page still asks the platform for something: see what it was for", x.Call)
			}
		}
	}
	return nil
}

// leftOutNow is why a push leaves the file out, or "".
func leftOutNow(tree *Tree, name string) string {
	for _, s := range tree.Skipped {
		if name == s.Path || strings.HasPrefix(name, s.Path+"/") {
			return s.Reason
		}
	}
	return ""
}

// queriesName is where a drop's queries are, in its folder.
const queriesName = "_dropshelf/queries.yaml"

// queries holds the page to a query for each tool it called. What else is wrong in the file a push says.
func (k *checker) queries(tree *Tree) {
	var declared struct {
		Queries map[string]struct {
			Source string `yaml:"source"`
			Tool   string `yaml:"tool"`
			SQL    string `yaml:"sql"`
		} `yaml:"queries"`
	}
	b, err := os.ReadFile(filepath.Join(k.env.Dir, filepath.FromSlash(queriesName)))
	if err == nil {
		err = yaml.Unmarshal(b, &declared)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		k.fail("queries", "drop/"+queriesName, 0, "it cannot be read: %s", err)
		return
	}
	unasked, err := k.src.Unasked(k.f, k.st, slices.Collect(maps.Keys(declared.Queries)))
	if err == nil {
		for _, x := range unasked {
			if x.File != "" {
				k.attached(x, tree)
				continue
			}
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("the dashboard's query %s has none of its name here: what it drew needs one, or is left out of the page.", x.ID))
		}
	}
	asks := func(source, tool string, sql bool) bool {
		for _, q := range declared.Queries {
			if (source == "" || q.Source == source) && (tool == "" || q.Tool == tool) && (!sql || q.SQL != "") {
				return true
			}
		}
		return false
	}
	for _, c := range k.st.Connectors {
		tools := slices.DeleteFunc(slices.Clone(c.Tools), func(t string) bool { return k.st.Removed(c.Server, t) })
		if c.State == migrate.ConnectorRemoved || len(tools) == 0 {
			continue
		}
		if c.Source != "" && !k.st.Offered(c) {
			// The owner named another kind of source, so which of its queries stands for which tool is
			// not for this command to say.
			if !asks(c.Source, "", c.SQL) {
				k.fail("queries", "drop/"+queriesName, 0, "no query asks %s, which answers for %s here", c.Source, c.Server)
			}
			continue
		}
		on := c.Source
		if on == "" {
			on = "the source that answers for " + c.Server
		}
		for _, tool := range tools {
			if !asks(c.Source, tool, false) {
				k.fail("queries", "drop/"+queriesName, 0, "no query calls %s on %s. If its owner leaves out what it was for: %s %s remove", tool, on, k.command("decide"), k.st.ToolDecision(c.Server, tool))
			}
		}
	}
}

// attached holds the drop to a file that the dashboard reads. The page can have it under another name.
func (k *checker) attached(x migrate.Unasked, tree *Tree) {
	if tree == nil {
		return // it cannot be pushed, which is said
	}
	_, there := tree.Files[x.File]
	if x.Query != "" {
		if there {
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("drop/%s is still in the drop, where everyone who can open it can read it, and the query %s stands for it. Remove the file, unless the page reads it.", x.File, x.Query))
		}
		return
	}
	for _, ref := range tree.Files {
		if x.SHA256 != "" && ref.SHA256 == x.SHA256 {
			return
		}
	}
	switch {
	case !there:
		out := ""
		if slices.ContainsFunc(k.f.Artifact.Assets, func(a migrate.ArtifactAsset) bool { return a.ID == x.Upload }) {
			out = ", and the upload " + x.Upload + " out of artifact.json unless the page links it too,"
		}
		k.fail("data", "drop/"+x.File, 0, "the dashboard reads %s from its attached file, which is not in the drop. Save it and run %s again. If its owner leaves out what it drew, take %s out of data/datasets.jsonl%s first", x.ID, k.command("scan"), x.ID, out)
	case x.SHA256 != "":
		k.report.Notes = append(k.report.Notes, fmt.Sprintf("drop/%s is not the file that was attached. That is right if someone changed its rows on purpose.", x.File))
	}
}

// instance asks the instance for the drop: whether it is the one the data went to, whether the
// collections everyone changes are shared on it, and its versions.
func (k *checker) instance(l *Link) ([]client.Version, error) {
	c, _, err := k.client()
	if err != nil {
		return nil, err
	}
	drop, err := c.Drop(k.ctx, l.Slug)
	if exitFor(err) == ExitSignIn {
		k.fail("shared", "", 0, "the drop was not checked: %s", k.describe(err))
		return nil, nil
	}
	if p := (*client.Problem)(nil); errors.As(err, &p) && p.Status == http.StatusNotFound {
		return nil, fmt.Errorf("there is no drop %s that you can open. If it was renamed: cd %s && dropshelf link <its new name> --force, then push it again", l.Slug, shellQuote(k.drops()))
	}
	if err != nil {
		return nil, fmt.Errorf("the drop %s could not be read: %w", l.Slug, err)
	}
	if k.st.Drop != "" && (k.st.Instance != c.BaseURL || !k.st.DropMade.Equal(drop.CreatedAt)) {
		k.fail("drop", "", 0, "the data was moved to the drop %s on %s, and drop/ is linked to another one, %s on %s", k.st.Drop, k.st.Instance, l.Slug, c.BaseURL)
	}
	want := slices.DeleteFunc(slices.Clone(k.st.Collections), func(x migrate.Collection) bool { return !x.Share || staysBehind(k.st, x) != "" })
	if len(want) > 0 {
		on, err := c.DB(k.ctx, l.Slug)
		if err != nil {
			return nil, err
		}
		for _, x := range want {
			if !slices.ContainsFunc(on.Collections, func(y client.CollectionStat) bool { return y.Name == x.Name && y.Shared }) {
				k.fail("shared", "", 0, "everyone changes %s there, and it is not shared here: dropshelf db share %s -d %s", x.Name, x.Name, l.Slug)
			}
		}
	}
	return c.Versions(k.ctx, l.Slug)
}

func (k *checker) decisions() {
	for _, d := range k.st.Decisions {
		switch d.Answer {
		case "":
			k.fail("decisions", "", 0, "%s has no answer: %s", d.ID, d.Question)
		case migrate.AnswerNo:
			k.fail("decisions", "", 0, "%s is answered %s", d.ID, d.Answer)
		}
	}
}

// moved compares the export with what was moved. What a move left behind, it said why, so that is
// said again and fails nothing.
func (k *checker) moved() {
	uploads := 0
	for _, x := range k.f.Artifact.Assets {
		switch why := k.st.Refused[x.ID]; {
		case k.st.IDs[x.ID] != "", k.st.Placed[x.ID] != "":
		case why != "":
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("%s was left behind, since the instance does not take it: %s. What shows it there has nothing to show here.", oneLine(x.File), strings.TrimSuffix(oneLine(why), ".")))
		default:
			uploads++
		}
	}
	if len(k.f.Artifact.Assets) == 0 && slices.ContainsFunc(k.st.Sites, func(x migrate.CallSite) bool { return strings.HasPrefix(x.Row, "assets.") }) {
		k.report.Notes = append(k.report.Notes, "the page takes uploads, and artifact.json lists none. That is right if nobody uploaded anything.")
	}
	again := k.command("data")
	switch {
	case uploads == 1:
		k.fail("data", "", 0, "1 upload is not moved: run %s", again)
	case uploads > 1:
		k.fail("data", "", 0, "%d uploads are not moved: run %s", uploads, again)
	}
	sets, err := k.src.Documents(k.f, k.st)
	if err != nil {
		return // the export is not as it was scanned, which is said
	}
	docs := map[string][]migrate.Doc{}
	for _, set := range sets {
		docs[set.Collection.Name] = set.Docs
	}
	seen := map[string]bool{}
	for _, c := range k.st.Collections {
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		// Whether it moves at all is not decided: that is what is missing, and is said already.
		undecided := slices.ContainsFunc(k.st.Decisions, func(d migrate.Decision) bool {
			return d.ID == c.Decision && (d.Answer == "" || d.Answer == migrate.AnswerNo)
		})
		if undecided {
			continue
		}
		if why := staysBehind(k.st, c); why != "" {
			if len(k.st.Imported[c.Name]) > 0 {
				k.fail("data", "", 0, "%s is to be %s, and was moved before: run %s, which says how to take it out", c.Name, why, again)
			}
			continue
		}
		there := map[string]bool{}
		for _, x := range k.st.Imported[c.Name] {
			there[x.Path] = true
		}
		missing, left := 0, 0
		for _, d := range docs[c.Name] {
			for _, id := range k.f.Unlisted(d) {
				k.fail("data", "", 0, "%s: the document %s shows the upload %s, which artifact.json does not list. Save it, add it to assets there and run %s. If it is gone there too, take its address out of the document in data/", c.Name, d.ID, id, again)
			}
			switch {
			case there[d.Path]:
			case slices.Contains(k.st.Left[c.Name], d.Path):
				left++
			default:
				missing++
			}
		}
		switch {
		case missing == 1:
			k.fail("data", "", 0, "%s: 1 document is not moved: run %s", c.Name, again)
		case missing > 1:
			k.fail("data", "", 0, "%s: %d documents are not moved: run %s", c.Name, missing, again)
		case len(docs[c.Name]) == 0 && len(there) == 0:
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("%s: no document of it was saved in data/, so none was moved. That is right if it was empty.", c.Name))
		}
		if left > 0 {
			were := "documents were"
			if left == 1 {
				were = "document was"
			}
			k.report.Notes = append(k.report.Notes, fmt.Sprintf("%s: %d %s left behind. %s says why.", c.Name, left, were, again))
		}
	}
}

// pushed finds the version that the folder is, so what is published is what was checked.
func (k *checker) pushed(l *Link, base FileList, tree *Tree, versions []client.Version) {
	at := shellQuote(k.drops())
	v, since := published(versions, l.Base)
	switch {
	case l.Base == "" || v == nil || !Compare(base, tree.Files).Empty():
		k.fail("pushed", "", 0, "push what is in drop/ first, so that what was checked is what you publish: cd %s && dropshelf push --draft", at)
	case since != nil:
		k.fail("pushed", "", 0, "%s published v%d since. Bring that in first: cd %s && dropshelf pull", since.CreatedBy.Display(), since.Version, at)
	default:
		k.report.Preview, k.report.Live = client.Val(v.PreviewURL), v.Live
	}
}

// done says what was found.
func (k *checker) done() error {
	var b strings.Builder
	if n := len(k.report.Failures); n > 0 {
		b.WriteString(count(n, "thing is", "things are") + " missing before this page can be published:\n")
		for _, f := range k.report.Failures {
			at := ""
			if f.File != "" {
				at = oneLine(f.File)
				if f.Line > 0 {
					at += fmt.Sprintf(":%d", f.Line)
				}
				at += ": "
			}
			fmt.Fprintf(&b, "  [%s] %s%s\n", f.Check, at, f.Message)
		}
		for _, n := range k.report.Notes {
			b.WriteString("  Note: " + oneLine(n) + "\n")
		}
		return detailed(failure("%s", strings.TrimRight(b.String(), "\n")), map[string]any{"ok": false, "failures": k.report.Failures, "notes": k.report.Notes})
	}
	k.report.OK = true
	for _, n := range k.report.Notes {
		b.WriteString(oneLine(n) + "\n")
	}
	b.WriteString("Nothing is missing. This check reads files and asks the instance. It runs no JavaScript: look at the preview before you publish.\n")
	if k.report.Preview != "" {
		fmt.Fprintf(&b, "\n  %s\n", k.report.Preview)
	}
	if k.report.Live {
		b.WriteString("\nThis version is published already.")
	} else {
		fmt.Fprintf(&b, "\nThen: cd %s && dropshelf publish", shellQuote(filepath.Join(k.folder, "drop")))
	}
	return k.out(k.report, b.String())
}
