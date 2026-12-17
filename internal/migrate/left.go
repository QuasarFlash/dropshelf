package migrate

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A Leftover is something of the platform that is still in a rewritten page.
type Leftover struct {
	Check string // calls, blob or ids
	File  string
	Line  int
	Msg   string
	Note  bool // it may be nothing, so it is said and stops nothing
}

// isCode says whether the file can hold a call.
func isCode(name string) bool { return slices.Contains(codeExts, strings.ToLower(path.Ext(name))) }

// isText says whether b is text, by its start.
func isText(b []byte) bool { return bytes.IndexByte(b[:min(len(b), 8000)], 0) < 0 }

// personID is what a person's id looks like inside other text: as claudePerson, and as long as they are.
var personID = regexp.MustCompile(`\bu_[A-Za-z0-9]{20,}\b`)

// Left is what is left of Claude in the rewritten page: files are those a push sends, relative to root.
func (c claude) Left(f *Folder, s *State, root string, files []string) ([]Leftover, error) {
	var code []string
	texts := map[string][]byte{}
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		if s.attachedHere(name, b) {
			continue // what its rows hold is data, and is read as text
		}
		if isText(b) {
			texts[name] = b
		}
		if isCode(name) {
			code = append(code, name)
		}
	}
	sites, err := c.Sites(root, code)
	if err != nil {
		return nil, err
	}
	var calls, blobs, ids []Leftover
	for _, x := range sites {
		if x.Row == "blob" {
			blobs = append(blobs, Leftover{Check: "blob", File: x.File, Line: x.Line, Msg: x.Call + " is an upload's address there. It becomes " + x.Becomes})
			continue
		}
		calls = append(calls, Leftover{Check: "calls", File: x.File, Line: x.Line, Msg: x.Call + " is still there. It becomes " + x.Becomes})
	}
	if s.Kind == ExportDashboard {
		calls = append(calls, dashLeft(code, texts)...)
	}
	people, err := f.People()
	if err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(texts))
	for _, name := range names {
		const at = "/_blob/"
		if i := bytes.Index(texts[name], []byte(at)); i >= 0 && !isCode(name) {
			line, _ := lineAndColumn(texts[name], i)
			blobs = append(blobs, Leftover{Check: "blob", File: name, Line: line, Msg: at + " is an upload's address there. It becomes /_dropshelf/assets/ with its id here"})
		}
	}
	// What an id there is here: an upload that was not moved has none yet, nor has a person nobody knows.
	here, uploads := map[string]string{}, map[string]bool{}
	for _, x := range f.Artifact.Assets {
		here[x.ID], uploads[x.ID] = "", true
	}
	if f.Artifact.ExportedBy != "" {
		here[f.Artifact.ExportedBy] = ""
	}
	for id := range people {
		here[id] = ""
	}
	docs, _ := f.Docs() // a file that cannot be read is for the check of the data to say
	for _, list := range docs {
		for _, id := range c.People(list, nil) {
			here[id] = ""
		}
	}
	maps.Copy(here, s.IDs)
	for _, id := range slices.Sorted(maps.Keys(here)) {
		if len(id) < longID || slices.ContainsFunc(files, func(name string) bool { return strings.Contains(name, id) }) {
			continue // too short to tell, or the name of a file that is in the drop itself
		}
		for _, name := range names {
			i := wordIndex(texts[name], id)
			if i < 0 {
				continue
			}
			line, _ := lineAndColumn(texts[name], i)
			msg := id + " is an id there, and " + here[id] + " here"
			if here[id] == "" && uploads[id] {
				msg = id + " is an upload's id there. It has one here once the data is moved"
			} else if here[id] == "" {
				msg = id + " is a person's id there, and nobody's here. Use the id of the member they are: data finds it when people.json has their email and a document is theirs"
			}
			ids = append(ids, Leftover{Check: "ids", File: name, Line: line, Msg: msg})
		}
	}
	// A name in a library can be as long as a person's id, so one the export does not have is only said.
	maybe, more := Leftover{Check: "ids", Note: true}, map[string]bool{}
	for _, name := range names {
		for _, at := range personID.FindAllIndex(texts[name], -1) {
			id := string(texts[name][at[0]:at[1]])
			if _, known := here[id]; known {
				continue
			}
			if maybe.File == "" {
				maybe.File, maybe.Msg = name, id
				maybe.Line, _ = lineAndColumn(texts[name], at[0])
			}
			more[id] = true
		}
	}
	if len(more) > 0 {
		others := ""
		if n := len(more) - 1; n > 0 {
			others = fmt.Sprintf(", and so do %d more names", n)
			if n == 1 {
				others = ", and so does 1 more name"
			}
		}
		maybe.Msg += " has the form of a person's id there" + others + ". If it is one, use the id of the member they are"
		ids = append(ids, maybe)
	}
	return slices.Concat(calls, blobs, ids), nil
}

// attachedHere says whether a file of the drop is a dashboard's attached file.
func (s *State) attachedHere(name string, b []byte) bool {
	if isCode(name) {
		return false
	}
	if strings.HasPrefix(name, attachedDir) && s.Written[name] != "" {
		return true
	}
	sum := Digest(b)
	for _, x := range s.Placed {
		if x == sum {
			return true
		}
	}
	return false
}

// wordIndex is where id is in b and no part of a longer word, or -1.
func wordIndex(b []byte, id string) int {
	for from := 0; ; {
		i := bytes.Index(b[from:], []byte(id))
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(id)
		if (i == 0 || !alphanumeric(b[i-1])) && (end == len(b) || !alphanumeric(b[end])) {
			return i
		}
		from = i + 1
	}
}

// dashLeft is the first call on a dashboard's object in a page that loads no script which makes it. A
// page is an HTML file with the scripts it names and those they import.
func dashLeft(code []string, texts map[string][]byte) []Leftover {
	finders := map[string]*finder{}
	of := func(name string) *finder {
		if finders[name] == nil {
			finders[name] = newFinder(SourceFile{Name: name, Src: texts[name]}, API{})
		}
		return finders[name]
	}
	seen := map[string]bool{}
	for _, name := range code {
		if !isPage(name) {
			continue
		}
		var page []SourceFile
		made := false
		for todo, had := []string{name}, map[string]bool{}; len(todo) > 0; todo = todo[1:] {
			at := todo[0]
			if _, ok := texts[at]; !ok || had[at] {
				continue
			}
			had[at], seen[at] = true, true
			made = made || of(at).makes("dash")
			if !of(at).importsAs("dash") {
				page = append(page, SourceFile{Name: at, Src: texts[at]})
			}
			todo = append(todo, loads(of(at), at, texts[at])...)
		}
		if left := dashCalls(page); !made && left != nil {
			return left
		}
	}
	// A script that no page names: how it gets into one is not in the code, so what makes dash is not either.
	var apart []SourceFile
	for _, name := range code {
		if !seen[name] && !of(name).makes("dash") && !of(name).importsAs("dash") {
			apart = append(apart, SourceFile{Name: name, Src: texts[name]})
		}
	}
	for _, name := range code {
		if of(name).makes("dash") {
			return nil
		}
	}
	return dashCalls(apart)
}

func dashCalls(page []SourceFile) []Leftover {
	for _, x := range FindAll(page, API{Global: "dash", Use: "use"}) {
		return []Leftover{{Check: "calls", File: x.File, Line: x.Line, Msg: x.Text + " calls the dashboard's dash, which no script the page loads makes. Load dash-lite.js before it (dropshelf skills show migrate-claude-dash), or read each query with dropshelf.connect(source).run(name, params)"}}
	}
	return nil
}

// isPage says whether the file is one a browser opens.
func isPage(name string) bool {
	return slices.Contains([]string{".html", ".htm", ".xhtml"}, strings.ToLower(path.Ext(name)))
}

var (
	markupComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	scriptSource  = regexp.MustCompile(`(?i)<script\b[^>]*?\ssrc\s*=\s*["']?([^"'\s>]+)`)
)

// loads are the drop's own files that the file at name loads as scripts.
func loads(f *finder, name string, src []byte) []string {
	var refs []string
	if isPage(name) {
		for _, m := range scriptSource.FindAllSubmatch(markupComment.ReplaceAll(src, nil), -1) {
			refs = append(refs, string(m[1]))
		}
	}
	for i, t := range f.toks {
		if !t.ident("import") && !t.ident("export") {
			continue
		}
		for j := i + 1; j < len(f.toks) && j < i+200 && !f.toks[j].is(";") && !f.toks[j].is("="); j++ {
			if f.toks[j].kind == tokString {
				refs = append(refs, f.toks[j].text)
				break
			}
		}
	}
	var out []string
	for _, ref := range refs {
		ref, _, _ = strings.Cut(ref, "?")
		ref, _, _ = strings.Cut(ref, "#")
		if strings.Contains(ref, "//") {
			continue // another site's
		}
		if !strings.HasPrefix(ref, "/") {
			ref = path.Join("/", path.Dir(name), ref)
		}
		out = append(out, strings.TrimPrefix(path.Clean(ref), "/"))
	}
	return out
}

// makes says whether the script gives the page's other scripts the name: it sets it on the window, or
// declares it at its top.
func (f *finder) makes(name string) bool {
	for _, d := range f.decls[name] {
		if d.from == 0 && d.to == len(f.toks) {
			return true
		}
	}
	for i, t := range f.toks {
		if t.ident(name) && f.tok(i-1).is(".") && f.onWindow(i-1) && f.tok(i+1).is("=") {
			return true
		}
	}
	return false
}

// importsAs says whether an import gives the script something under the name.
func (f *finder) importsAs(name string) bool {
	for i, t := range f.toks {
		if !t.ident("import") || f.tok(i+1).is("(") || f.tok(i+1).is(".") {
			continue
		}
		for j := i + 1; j < len(f.toks) && !f.toks[j].ident("from") && !f.toks[j].is(";") && f.toks[j].kind != tokString; j++ {
			if f.toks[j].ident(name) && !f.tok(j+1).ident("as") {
				return true
			}
		}
	}
	return false
}

// sameRule says whether two texts that quote access rules are one but for the order of a rule's keys
// and its spaces, which differ each time an export is saved.
func sameRule(a, b string) bool { return a == b || plainRules(a) == plainRules(b) }

// plainRules is text with each rule in it written one way. A path in a rule can hold braces too, so
// where a rule ends is for the decoder to say.
func plainRules(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '{' {
			var v map[string]any
			d := json.NewDecoder(strings.NewReader(text[i:]))
			if d.Decode(&v) == nil {
				out, _ := json.Marshal(v) // which writes the keys in order
				b.Write(out)
				i += int(d.InputOffset()) - 1
				continue
			}
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// News is what the export holds that the scan recorded in s did not see, in a few words, or "".
func News(src Source, f *Folder, s *State) (string, error) {
	now, err := src.Plan(f)
	if err != nil {
		return "", err
	}
	for _, x := range now.Sites {
		if !slices.ContainsFunc(s.Sites, func(y CallSite) bool { return y.File == x.File && y.Call == x.Call && y.Row == x.Row }) {
			return "the call " + x.Call + " in " + x.File, nil
		}
	}
	// A collection of the documents alone can hold a person's id where the scan's has {self}.
	if _, err := src.Documents(f, s); err != nil {
		return "", err
	}
	for _, x := range now.Collections {
		if x.Rule == "" {
			continue
		}
		i := slices.IndexFunc(s.Collections, func(y Collection) bool { return y.Path == x.Path && y.Name == x.Name })
		if i < 0 {
			return "the collection " + SpokenPath(x.Path), nil
		}
		if !sameRule(s.Collections[i].Rule, x.Rule) {
			return "another access rule for " + SpokenPath(x.Path), nil
		}
	}
	for _, x := range f.Artifact.Assets {
		if now.Placed[x.ID] != s.Placed[x.ID] {
			return "another use of the upload " + x.ID + " or other rows in it", nil
		}
	}
	for _, x := range now.Connectors {
		if !slices.ContainsFunc(s.Connectors, func(y Connector) bool { return y.Server == x.Server && has(x.Tools, y.Tools) }) {
			return "what it calls on " + x.Server, nil
		}
	}
	for _, x := range now.Decisions {
		// A connector's question follows the sources there are, so it is not the export's.
		if d := s.decision(x.ID); d == nil || x.Kind != DecideConnector && !sameRule(d.Question, x.Question) {
			return "something its owner has to decide, " + x.ID, nil
		}
	}
	return "", nil
}

// Unlisted are the uploads that the document holds the address of and the export does not list.
func (f *Folder) Unlisted(d Doc) []string {
	b, err := json.Marshal(d.Data)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range blobAddress.FindAllSubmatch(b, -1) {
		id := string(m[1])
		if !slices.ContainsFunc(f.Artifact.Assets, func(a ArtifactAsset) bool { return a.ID == id }) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// Unasked are the datasets of a dashboard that none of the named queries is for, and its attached files.
func (claude) Unasked(f *Folder, s *State, names []string) ([]Unasked, error) {
	if s.Kind != ExportDashboard {
		return nil, nil
	}
	docs, err := f.Docs()
	if err != nil {
		return nil, err
	}
	board, err := readDashboard(docs)
	if err != nil {
		return nil, err
	}
	var out []Unasked
	for _, x := range board.sets {
		i := slices.IndexFunc(s.Connectors, func(c Connector) bool { return c.Server == x.source.Connector })
		left := i >= 0 && (s.Connectors[i].State == ConnectorRemoved || s.Removed(x.source.Connector, x.source.Tool))
		query := board.standsFor(x, names)
		if x.source.Kind == "file" && s.WroteQueries(f) {
			query = ""
		}
		switch {
		case left:
		case x.source.Kind == "call" && query == "":
			out = append(out, Unasked{ID: x.id})
		case x.source.Kind == "file":
			u := Unasked{ID: x.id, File: cmp.Or(x.file(), attachedDir), Upload: x.attached(), Query: query}
			if b, why := f.saved(u.Upload); why == "" {
				u.SHA256 = Digest(b)
			}
			out = append(out, u)
		}
	}
	return out, nil
}
