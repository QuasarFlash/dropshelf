package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/dropshelf/dropshelf/internal/client"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf migrate: moves a page made on another platform into a drop. The page comes as a folder
// someone exported, so the command signs in nowhere but here. It reads that folder and writes its
// migration.json, and it never publishes.

func init() {
	commands["migrate"] = command{(*app).migrate, "move a page from another platform into a drop: migrate <source> [scan|decide|data|check] ..."}
}

const migrateUsage = `dropshelf migrate                                        the platforms a page can be moved from
dropshelf migrate claude                                 the steps, from an artifact to a published drop
dropshelf migrate claude scan <folder>                   what the page uses, what each call becomes here, and what its owner has to decide
dropshelf migrate claude decide <folder> <id> <answer>   record the owner's answer to one decision
dropshelf migrate claude data <folder> [--dry-run]       move the uploads and the documents into the drop that <folder>/drop is linked to
dropshelf migrate claude check <folder>                  say what is still missing before the page is published`

func (a *app) migrate(args []string) error {
	name, rest := a.subcommand(args)
	if name == "" {
		return a.migrateSources(args)
	}
	src, ok := migrate.Lookup(name)
	if !ok {
		return usage("dropshelf cannot move a page from %q. It can from: %s", name, strings.Join(migrate.Names(), ", "))
	}
	switch sub, rest := a.subcommand(rest); sub {
	case "":
		return a.migrateSteps(src, rest)
	case "scan":
		return a.migrateScan(src, rest)
	case "decide":
		return a.migrateDecide(src, rest)
	case "data":
		return a.migrateData(src, rest)
	case "check":
		return a.migrateCheck(src, rest)
	default:
		return usage("unknown migrate command %q:\n%s", sub, migrateUsage)
	}
}

func (a *app) migrateSources(args []string) error {
	if _, err := parse(a.flags("migrate"), args); err != nil {
		return err
	}
	list, text := []map[string]string{}, ""
	for _, n := range migrate.Names() {
		src, _ := migrate.Lookup(n)
		list = append(list, map[string]string{"name": n, "title": src.Title()})
		text += n + "  " + src.Title() + "\n"
	}
	return a.out(map[string]any{"sources": list}, text+"\ndropshelf migrate <source> prints the steps.")
}

func (a *app) migrateSteps(src migrate.Source, args []string) error {
	if _, err := parse(a.flags("migrate "+src.Name()), args); err != nil {
		return err
	}
	return a.out(map[string]string{"name": src.Name(), "title": src.Title(), "steps": src.Steps()}, src.Steps())
}

// folderErr is an error of the migrate package as the command ends with it: a folder that is not an
// export is a command used wrong.
func folderErr(err error) error {
	var fe *migrate.FolderError
	if errors.As(err, &fe) {
		return usage("%s", oneLine(fe.Error()))
	}
	return failure("%s", oneLine(err.Error()))
}

// oneLine is text of the export as a terminal can be given it: what would move the cursor, end the
// line or turn its direction is a space.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control) {
			return ' '
		}
		return r
	}, s)
}

func (a *app) migrateScan(src migrate.Source, args []string) error {
	pos, err := parse(a.flags("migrate "+src.Name()+" scan"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("name the folder the page was exported to: dropshelf migrate %s scan <folder>", src.Name())
	}
	f, err := migrate.Open(a.abs(pos[0]))
	if err != nil {
		return folderErr(err)
	}
	if f.Artifact.Source != src.Name() {
		return usage("%s holds a page from %q, not from %s", pos[0], f.Artifact.Source, src.Name())
	}
	old, err := migrate.LoadState(f.Dir)
	if err != nil {
		return folderErr(err)
	}
	if old.Page != "" && f.Artifact.Slug != "" && old.Page != f.Artifact.Slug {
		return usage("%s was used for another page, %s: export this one to a folder of its own", pos[0], oneLine(old.Page))
	}
	st, err := src.Plan(f)
	if err != nil {
		return folderErr(err)
	}
	notes := a.matchConnectors(st)
	again := st.Keep(old)
	if err := st.Save(f.Dir); err != nil {
		return err
	}
	files, more, err := src.Files(f, st)
	if err != nil {
		return folderErr(err)
	}
	var unwritten error
	for _, name := range slices.Sorted(maps.Keys(files)) {
		said, kept, err := writeDropFile(f.Dir, name, files[name], st.Written[name])
		if err != nil {
			unwritten = folderErr(err)
			continue
		}
		if said != "" {
			more = append(more, said)
		}
		if !kept {
			if st.Written == nil {
				st.Written = map[string]string{}
			}
			st.Written[name] = migrate.Digest(files[name])
		}
	}
	reads, err := src.Unasked(f, st, nil)
	if err != nil {
		return folderErr(err)
	}
	for _, name := range slices.Sorted(maps.Keys(st.Written)) {
		if _, made := files[name]; made || slices.ContainsFunc(reads, func(x migrate.Unasked) bool { return x.File == name }) {
			continue
		}
		// The names are the folder's, so only the one that is known is opened.
		at := filepath.Join(f.Dir, "drop", filepath.FromSlash(name))
		i, err := os.Lstat(at)
		switch {
		case !filepath.IsLocal(filepath.FromSlash(name)), errors.Is(err, fs.ErrNotExist):
			delete(st.Written, name)
		case name != queriesName:
			more = append(more, fmt.Sprintf("drop/%s is from an earlier scan, and no attached file goes there now. Everyone who can open the drop reads it: remove it, unless the page still does", name))
		case err == nil && i.Mode().IsRegular() && len(st.Connectors) == 0 && st.WroteQueries(f):
			more = append(more, fmt.Sprintf("drop/%s is from an earlier scan, and the dashboard has no queries now: remove it", name))
		}
	}
	if err := st.Save(f.Dir); err != nil {
		return err
	}
	if a.json {
		for _, n := range slices.Concat(notes, more, again) {
			a.note("%s", oneLine(n))
		}
	}
	if unwritten != nil {
		// What was found is said all the same.
		if a.json {
			return detailed(unwritten, map[string]any{"scan": st})
		}
		return errors.Join(a.out(st, scanText(src, f, st, pos[0], notes, more, again)), unwritten)
	}
	return a.out(st, scanText(src, f, st, pos[0], notes, more, again))
}

// writeDropFile writes a file of the drop that a scan made, and answers what it did when that is worth
// a line, and whether it kept another file. was is the sha256 of the file as an earlier scan wrote it.
// One that is there and is neither is someone's work, so the made one goes beside drop/. The folder came
// from elsewhere, so nothing is written through a link in it: it could name any file.
func writeDropFile(dir, name string, b []byte, was string) (said string, kept bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = root.Close() }()
	in := path.Join("drop", name)
	write := func(to string) error {
		for at := to; at != "."; at = path.Dir(at) {
			if i, err := root.Lstat(at); err == nil && i.Mode()&fs.ModeSymlink != 0 {
				return failure("%s is a symbolic link, and nothing is written through one: remove it, then scan again", at)
			}
		}
		if err := root.MkdirAll(path.Dir(to), 0o755); err != nil {
			return err
		}
		return root.WriteFile(to, b, 0o644)
	}
	switch had, err := root.ReadFile(in); {
	case err == nil && bytes.Equal(had, b):
		return "", false, nil
	case err == nil && migrate.Digest(had) != was:
		ext := path.Ext(name)
		made := strings.TrimSuffix(path.Base(name), ext) + ".generated" + ext
		return fmt.Sprintf("kept %s; the generated one is %s", in, made), true, write(made)
	}
	return "wrote " + in, false, write(in)
}

// matchConnectors finds the instance's source for each server the page calls, and answers what the
// person has to know of how that went. A scan works without the instance, so nothing here fails it.
func (a *app) matchConnectors(st *migrate.State) (notes []string) {
	if len(st.Connectors) == 0 {
		return nil
	}
	const signIn = "sign in to match connectors: dropshelf login, then scan again"
	c, _, err := a.client()
	if err != nil {
		return []string{signIn + " (" + err.Error() + ")"}
	}
	list, err := a.sourceList(c)
	switch exitFor(err) {
	case ExitOK:
	case ExitSignIn:
		return []string{signIn}
	case ExitFeatureOff:
		notes = append(notes, "this instance has connectors switched off: an admin has to switch them on")
	default:
		return []string{"cannot tell which source answers for a connector, the instance could not be asked: " + a.describe(err)}
	}
	var sources []migrate.InstanceSource
	for _, s := range list {
		x := migrate.InstanceSource{Name: s.Name, SQL: s.Kind == "sql"}
		if x.SQL {
			sources = append(sources, x)
			continue
		}
		if !client.Val(s.Connected) {
			x.Unread = true
			notes = append(notes, fmt.Sprintf("cannot tell what %s has, connect first: dropshelf connections connect %s, then scan again", s.Name, s.Name))
		} else {
			var d sourceDetail
			if err := c.Do(a.ctx, "GET", "/api/v1/connectors/"+url.PathEscape(s.Name), nil, "", &d); err != nil {
				x.Unread = true
				notes = append(notes, fmt.Sprintf("cannot tell what %s has: %s", s.Name, a.describe(err)))
			}
			for _, t := range d.Tools {
				if callable(s, t) {
					x.Tools = append(x.Tools, t.Name)
				} else {
					x.Blocked = append(x.Blocked, t.Name)
				}
			}
		}
		sources = append(sources, x)
	}
	st.Match(sources)
	return notes
}

// siteGroups is the order the report lists the calls in, by what becomes of them.
var siteGroups = []struct{ kind, title string }{
	{migrate.KindMapped, "Have a counterpart here"},
	{migrate.KindDecision, "Have one that its owner has to accept"},
	{migrate.KindLost, "Have none"},
	{migrate.KindUnresolved, "Could not be read: look at each"},
}

// pushPlain is how a page that needs no rewriting gets its drop: as a draft, since who may open it is
// for its owner to say first.
func pushPlain(f *migrate.Folder, folder string) string {
	return fmt.Sprintf("Push it as it is, as a draft: cd %s && dropshelf push --draft --type site --slug <slug>. Add --visibility restricted when it is not for every member.", shellQuote(path.Join(folder, f.Root())))
}

// scanText is the report. folder is the export as the person named it, for the commands it says.
func scanText(src migrate.Source, f *migrate.Folder, st *migrate.State, folder string, notes, more, again []string) string {
	switch st.Kind {
	case migrate.ExportPlain:
		return "Plain page: nothing to convert. " + pushPlain(f, folder)
	case migrate.ExportTyped:
		return fmt.Sprintf("This is a %s artifact. Its content is kept in Claude's own format and this command does not convert it.", oneLine(f.Artifact.Type))
	}
	var b strings.Builder
	line := func(format string, args ...any) {
		for i, x := range args {
			if s, ok := x.(string); ok {
				args[i] = oneLine(s)
			}
		}
		fmt.Fprintf(&b, format+"\n", args...)
	}
	what := "A page that uses the platform's page API."
	if st.Kind == migrate.ExportDashboard {
		what = "A dashboard, whose queries are stored beside it."
	}
	if f.Artifact.Title != "" {
		what = f.Artifact.Title + ": " + strings.ToLower(what[:1]) + what[1:]
	}
	line("%s", what)

	line("\nCalls on the page API: %d", len(st.Sites))
	for _, g := range siteGroups {
		first := true
		for _, x := range st.Sites {
			if x.Kind != g.kind {
				continue
			}
			if first {
				line("\n%s:", g.title)
				first = false
			}
			line("  %s/%s:%d:%d  %s  ->  %s", f.Root(), x.File, x.Line, x.Col, x.Call, x.Becomes)
		}
	}
	if len(st.Collections) > 0 {
		line("\nCollections:")
		for _, c := range st.Collections {
			if why := staysBehind(st, c); why != "" {
				line("  %s  ->  %s", migrate.SpokenPath(c.Path), why)
				continue
			}
			line("  %s  ->  %s: %s", migrate.SpokenPath(c.Path), c.Name, c.Becomes)
		}
	}
	if len(st.Connectors) > 0 {
		line("\nConnectors:")
		for _, c := range st.Connectors {
			says := map[string]string{migrate.ConnectorMatched: "the source " + c.Source, migrate.ConnectorSeveral: "several sources could be it",
				migrate.ConnectorNone: "no source here", migrate.ConnectorUnknown: "not known yet", migrate.ConnectorRemoved: "left out by its owner"}[c.State]
			line("  %s (%s)  ->  %s", c.Server, strings.Join(c.Tools, ", "), says)
		}
		for _, n := range notes {
			line("  %s", n)
		}
	}
	if len(more) > 0 {
		line("\nThe drop:")
		for _, n := range more {
			line("  %s", n)
		}
	}
	if len(st.Decisions) > 0 {
		line("\nFor the page's owner to decide:")
		for _, d := range st.Decisions {
			line("\n  [%s] %s", d.ID, d.Question)
			line("    answers: %s", strings.Join(d.Answers, " | "))
			if d.Answer != "" {
				line("    answered: %s", d.Answer)
			}
		}
		if slices.ContainsFunc(st.Decisions, func(d migrate.Decision) bool { return d.Kind == migrate.DecidePrivate }) {
			b.WriteString("\n" + privateText + "\n")
		}
	}
	if len(again) > 0 {
		line("\nAnswers that do not hold any more:")
		for _, x := range again {
			line("  %s", x)
		}
	}
	if n := len(st.Open()); n > 0 {
		line("\n%s: dropshelf migrate %s decide %s <id> <answer>", decisions(n, ""), src.Name(), shellQuote(folder))
	}
	line("\nThe scan reads the code and runs none of it. dropshelf migrate %s check finds what is left once the page is rewritten.", src.Name())
	return b.String()
}

// privateText says what is at stake in the one decision that can give away what people wrote.
const privateText = `  Data of each person's own has no private place in a drop: anyone who can open the drop reads every
  document in it.
    browser    keeps it in each visitor's browser, which does not follow them to another device
    shared     moves it where everyone can read it: only once its owner confirms it holds nothing private
    leave-out  leaves the feature out, and the data behind`

func decisions(n int, still string) string {
	if n == 1 {
		return "1 decision is " + still + "open"
	}
	return fmt.Sprintf("%d decisions are %sopen", n, still)
}

func (a *app) migrateDecide(src migrate.Source, args []string) error {
	pos, err := parse(a.flags("migrate "+src.Name()+" decide"), args)
	if err != nil {
		return err
	}
	if len(pos) != 3 {
		return usage("name the folder, the decision and the answer: dropshelf migrate %s decide <folder> <id> <answer>", src.Name())
	}
	dir, id, answer := a.abs(pos[0]), pos[1], pos[2]
	st, err := migrate.LoadState(dir)
	if err != nil {
		return folderErr(err)
	}
	if st.Source != src.Name() {
		return usage("%s has no scan to decide on: run dropshelf migrate %s scan %s first", pos[0], src.Name(), shellQuote(pos[0]))
	}
	others, err := a.otherSources(st, id, answer)
	if err != nil {
		return err
	}
	if err := st.Answer(id, answer, others...); err != nil {
		return usage("%s", oneLine(err.Error()))
	}
	if err := st.Save(dir); err != nil {
		return err
	}
	open := st.Open()
	text := fmt.Sprintf("[%s] %s\n", id, answer)
	if len(open) == 0 {
		text += "Every decision is answered."
	} else {
		text += decisions(len(open), "still ") + ": " + strings.Join(open, ", ")
	}
	return a.out(map[string]any{"id": id, "answer": answer, "open": open}, text)
}

// otherSources are the instance's sources, when the decision is about a connector and the answer is
// none of those the scan offered: its owner may know a source the scan did not match.
func (a *app) otherSources(st *migrate.State, id, answer string) ([]string, error) {
	i := slices.IndexFunc(st.Decisions, func(d migrate.Decision) bool { return d.ID == id })
	if i < 0 || st.Decisions[i].Kind != migrate.DecideConnector || slices.Contains(st.Decisions[i].Answers, answer) {
		return nil, nil
	}
	var list []client.MemberSource
	c, _, err := a.client()
	if err == nil {
		list, err = a.sourceList(c)
	}
	if err != nil {
		return nil, &exitError{code: exitFor(err), msg: fmt.Sprintf("%s takes %s, or the name of one of the instance's sources, and those could not be read: %s",
			id, oneLine(strings.Join(st.Decisions[i].Answers, ", ")), a.describe(err))}
	}
	var names []string
	var sources []migrate.InstanceSource
	for _, s := range list {
		names = append(names, s.Name)
		sources = append(sources, migrate.InstanceSource{Name: s.Name, SQL: s.Kind == "sql"})
	}
	st.List(sources)
	return names, nil
}
