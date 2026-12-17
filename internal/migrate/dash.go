package migrate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// A dashboard made from the platform's Data type keeps its queries as documents. Each is one call of a
// connector's tool, with blanks for the page's filters and a rule for each blank, which is what a query
// in _dropshelf/queries.yaml is, so they are converted and not rewritten.

type dashboard struct {
	sets     []dataset
	defaults map[string]any    // each filter's, by its name
	look     map[string]any    // its own colours, sizes and fonts
	shared   map[string]string // the connectors that ran with one person's access, and that person's name
}

type dataset struct {
	id     string
	source datasetSource
	broken string // why its source could not be read
}

type datasetSource struct {
	Kind      string                    `json:"kind"`
	Connector string                    `json:"connector"`
	Tool      string                    `json:"tool"`
	Args      map[string]any            `json:"args"`
	Rules     map[string]map[string]any `json:"rules"`
	Path      string                    `json:"path"` // of saved rows
	Name      string                    `json:"name"` // of an attached file
	URL       string                    `json:"url"`
	Format    string                    `json:"format"`
}

// A note is something of a dataset that did not carry over. With decision, the owner has to accept it.
type note struct {
	dataset, param, msg string
	decision            bool
}

// recode reads v, decoded JSON, into another type and keeps its numbers as they were written.
func recode(v, into any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	return dec.Decode(into)
}

func readDashboard(docs map[string][]Doc) (dashboard, error) {
	d := dashboard{defaults: map[string]any{}, shared: map[string]string{}}
	for _, x := range docs["datasets"] {
		s := dataset{id: x.ID}
		if err := recode(x.Data["source"], &s.source); err != nil {
			s.broken = err.Error()
		}
		d.sets = append(d.sets, s)
	}
	slices.SortFunc(d.sets, func(a, b dataset) int { return strings.Compare(a.id, b.id) })
	for _, x := range docs["dash"] {
		switch x.ID {
		case "params":
			d.defaults = x.Data
		case "look":
			d.look = x.Data
		case "settings":
			var s struct {
				Shared map[string]struct {
					Name string `json:"name"`
				} `json:"shared"`
			}
			if err := recode(x.Data, &s); err != nil {
				return d, &FolderError{File: "data/dash.jsonl", Msg: "its settings are not as the platform keeps them: " + err.Error()}
			}
			for name, by := range s.Shared {
				d.shared[name] = by.Name
			}
		}
	}
	return d, nil
}

// rowsAt is the path a dataset's saved rows are at, or nothing when it is none: it has to be below
// data, and not be made when the page runs.
func rowsAt(p string) []string {
	s := pathSegments(p)
	if len(s) < 2 || s[0] != "data" || slices.ContainsFunc(s, func(x string) bool { return !pathPart.MatchString(x) }) {
		return nil
	}
	return s
}

// What a deploy takes of a drop's queries. A name is limited by YAML, which reads no longer key.
const (
	maxQueries      = 100
	maxQueriesBytes = 250 << 10
	maxArgsBytes    = 64 << 10
	maxArgsDepth    = 30
	maxKey          = 1000
	maxDefault      = 1000
)

// refused is why a deploy would refuse v in a call's arguments.
func refused(v any, depth int) string {
	if depth > maxArgsDepth {
		return fmt.Sprintf("arguments nested more than %d deep", maxArgsDepth)
	}
	switch x := v.(type) {
	case json.Number:
		if _, err := x.Float64(); err != nil {
			return "a number too large to send"
		}
	case []any:
		for _, e := range x {
			if why := refused(e, depth+1); why != "" {
				return why
			}
		}
	case map[string]any:
		for k, e := range x {
			if strings.Contains(k, "{{") {
				return "a blank in an argument's name"
			}
			if len(yamlJSON(k)) > maxKey {
				return "an argument whose name is too long"
			}
			if why := refused(e, depth+1); why != "" {
				return why
			}
		}
	}
	return ""
}

const datePattern = `^[0-9]{4}-[01][0-9]-[0-3][0-9]$`

var (
	blank     = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)
	queryName = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)
	paramName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,63}$`)
	camelHump = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	pathPart  = regexp.MustCompile(`^[A-Za-z0-9._~:@+-]+$`)
	plainYAML = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
)

// yamlWords are the plain words YAML reads as something other than text.
var yamlWords = []string{"true", "false", "yes", "no", "on", "off", "y", "n", "null"}

// yamlText is s as YAML. Every JSON string is one, so what is not plainly a word is written as JSON.
func yamlText(s string) string {
	if plainYAML.MatchString(s) && !slices.Contains(yamlWords, strings.ToLower(s)) {
		return s
	}
	return yamlJSON(s)
}

func yamlJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // v came from JSON
	var out strings.Builder
	for _, c := range strings.TrimSpace(b.String()) {
		switch {
		case unicode.IsPrint(c):
			out.WriteRune(c)
		case c > 0xffff:
			fmt.Fprintf(&out, `\U%08x`, c)
		default:
			fmt.Fprintf(&out, `\u%04x`, c)
		}
	}
	return out.String()
}

// scalar is a filter's value as a query takes it, which is text.
func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// queries are _dropshelf/queries.yaml for the calls whose connector has a source here, and what did
// not carry over. With no query there is no file.
func (d dashboard) queries(sources map[string]string) ([]byte, []note) {
	var (
		b     strings.Builder
		notes []note
		had   = map[string]string{}
	)
	for _, s := range d.sets {
		say := func(format string, args ...any) {
			notes = append(notes, note{dataset: s.id, msg: fmt.Sprintf(format, args...)})
		}
		switch {
		case s.broken != "":
			say("left out, its source could not be read: %s", s.broken)
			continue
		case s.source.Kind == "file":
			continue // it is no query, and attachedFiles says where it goes
		case s.source.Kind == "store" && rowsAt(s.source.Path) == nil:
			say("it is rows people save, in a place this cannot read (%q): find where the page keeps them, and read them with dropshelf.db", s.source.Path)
			continue
		case s.source.Kind == "store":
			say("it is rows people save, in %s: the page reads them with dropshelf.db", s.source.Path)
			continue
		case s.source.Kind != "call":
			say("it is in an older form, or of a kind this does not know: write its query by hand")
			continue
		}
		name := queryNameOf(s.id)
		if !queryName.MatchString(name) {
			say("left out, its id cannot be a query's name: that is a to z, 0 to 9 and _, and does not start with _")
			continue
		}
		if other, ok := had[name]; ok {
			say("left out, its query would have the same name as that of %s: %s", other, name)
			continue
		}
		source, ok := sources[s.source.Connector]
		if !ok {
			say("left out, there is no source for the connector %s", s.source.Connector)
			continue
		}
		text, more := d.query(s)
		if text == "" {
			notes = append(notes, more...)
			continue
		}
		text = fmt.Sprintf("  %s:\n    source: %s\n%s", yamlText(name), yamlText(source), text)
		if len(had) == maxQueries || b.Len()+len(text) > maxQueriesBytes {
			say("left out, a drop has at most %d queries in a file of at most %d KiB, and those before it fill that", maxQueries, maxQueriesBytes>>10)
			continue
		}
		if name != s.id {
			say("it is the query %s here: the page asks for it by that name", name)
		}
		had[name] = s.id
		notes = append(notes, more...)
		b.WriteString(text)
	}
	if b.Len() == 0 {
		return nil, notes
	}
	return []byte("queries:\n" + b.String()), notes
}

// fileExts are the endings of the forms an attached file can have.
var fileExts = map[string]string{"csv": ".csv", "tsv": ".tsv", "json": ".json", "text": ".txt"}

var datasetID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// attached is the id of the upload that a dataset's rows are in, or "".
func (s dataset) attached() string {
	if s.source.Kind != "file" || s.broken != "" {
		return ""
	}
	if m := blobAddress.FindStringSubmatch(s.source.URL); m != nil {
		return m[1]
	}
	return ""
}

// file is where in the drop an attached file goes, or "" when its dataset's id cannot be a file's name.
func (s dataset) file() string {
	if !datasetID.MatchString(s.id) {
		return ""
	}
	ext, ok := fileExts[s.source.Format]
	if !ok {
		ext = strings.ToLower(path.Ext(s.source.Name))
		if !slices.Contains(slices.Collect(maps.Values(fileExts)), ext) {
			ext = ".txt"
		}
	}
	return attachedDir + s.id + ext
}

// attachedDir is the folder of the drop that attached files go to.
const attachedDir = "data/"

// saved is the upload's bytes, or why the folder does not have them.
func (f *Folder) saved(id string) ([]byte, string) {
	i := slices.IndexFunc(f.Artifact.Assets, func(a ArtifactAsset) bool { return a.ID == id })
	if i < 0 {
		return nil, fmt.Sprintf("save the upload %s under assets/, list it in artifact.json, and scan again", id)
	}
	x := f.Artifact.Assets[i]
	b, err := os.ReadFile(filepath.Join(f.Dir, filepath.FromSlash(x.File)))
	if err != nil {
		return nil, fmt.Sprintf("the upload %s could not be read from %s. Save it there, and scan again", id, x.File)
	}
	if x.SHA256 != "" && !strings.EqualFold(Digest(b), x.SHA256) {
		return nil, fmt.Sprintf("%s is not the upload %s, by its sha256. Save it again, and scan again", x.File, id)
	}
	return b, ""
}

// Digest is the sha256 of b, as text.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// WroteQueries says whether the drop's queries are as a scan wrote them, so that they are no one's choice.
func (s *State) WroteQueries(f *Folder) bool {
	b, err := os.ReadFile(filepath.Join(f.Dir, "drop", filepath.FromSlash(queriesFile)))
	return err == nil && Digest(b) == s.Written[queriesFile]
}

// declared are the names of the queries that someone wrote in the drop's folder.
func (f *Folder) declared(s *State) []string {
	var file struct {
		Queries map[string]any `yaml:"queries"`
	}
	b, err := os.ReadFile(filepath.Join(f.Dir, "drop", filepath.FromSlash(queriesFile)))
	if err != nil || s.WroteQueries(f) || yaml.Unmarshal(b, &file) != nil {
		return nil // check says what is wrong with it
	}
	return slices.Collect(maps.Keys(file.Queries))
}

// standsFor is which of the queries named is the dataset's, or "". One that a call of the dashboard has
// is not an attached file's as well.
func (d dashboard) standsFor(x dataset, names []string) string {
	for _, q := range names {
		other := func(y dataset) bool {
			return y.source.Kind == "call" && (q == y.id || q == queryNameOf(y.id))
		}
		if (q == x.id || q == queryNameOf(x.id)) && (x.source.Kind == "call" || !slices.ContainsFunc(d.sets, other)) {
			return q
		}
	}
	return ""
}

// attachedFiles are the files of the drop that the dashboard's attached files become, and what to do
// with each. A drop's files are read by everyone who can open it, as an attached file is there.
func (d dashboard) attachedFiles(f *Folder, s *State) (map[string][]byte, []string) {
	files := map[string][]byte{}
	names := map[string]string{}
	declared := f.declared(s)
	var notes []string
	for _, x := range d.sets {
		if x.source.Kind != "file" || x.broken != "" {
			continue
		}
		say := func(format string, args ...any) {
			notes = append(notes, fmt.Sprintf("%s is the attached file %s: ", x.id, x.source.Name)+fmt.Sprintf(format, args...))
		}
		id, at := x.attached(), x.file()
		if q := d.standsFor(x, declared); q != "" {
			say("the query %s stands for it in drop/%s, so the file does not go in the drop", q, queriesFile)
			if _, err := os.Lstat(filepath.Join(f.Dir, "drop", filepath.FromSlash(at))); at != "" && err == nil {
				say("remove drop/%s, unless the page still reads it: everyone who can open the drop can", at)
			}
			continue
		}
		if id == "" {
			say("its address, %q, is not an upload's. Put the file in the drop by hand", x.source.URL)
			continue
		}
		b, why := f.saved(id)
		if why != "" {
			say("%s", why)
			continue
		}
		if at == "" {
			say("its name cannot be a file's. Put the upload %s in the drop by hand, under another name", id)
			continue
		}
		if other, ok := names[strings.ToLower(at)]; ok {
			say("its name differs from that of %s only in case. Put the upload %s in the drop by hand, under another name", other, id)
			continue
		}
		files[at], names[strings.ToLower(at)] = b, x.id
		say("it goes to drop/%s. With dash-lite.js, its line in queries is %s: { file: '%s' }", at, scriptName(x.id), at)
	}
	return files, notes
}

// scriptName is a name as a key in a script.
func scriptName(s string) string {
	if strings.Contains(s, "-") || s[0] >= '0' && s[0] <= '9' {
		return "'" + s + "'"
	}
	return s
}

// placed are the uploads that are saved and are only an attached file, with the sha256 of each. One that
// the page or another document names as well has to be an upload here too.
func (d dashboard) placed(f *Folder, docs map[string][]Doc) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range d.sets {
		if id := s.attached(); id != "" && out[id] == "" {
			if b, why := f.saved(id); why == "" {
				out[id] = Digest(b)
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	drop := func(text []byte) {
		for id := range out {
			if bytes.Contains(text, []byte(id)) {
				delete(out, id)
			}
		}
	}
	for at, list := range docs {
		for _, x := range list {
			if at != "datasets" {
				b, err := json.Marshal(x.Data)
				if err != nil {
					return nil, err
				}
				drop(b)
			}
		}
	}
	err := filepath.WalkDir(filepath.Join(f.Dir, f.Root()), func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		drop(b)
		return err
	})
	if len(out) == 0 {
		out = nil
	}
	return out, err
}

// queryNameOf is the name of a dataset's query.
func queryNameOf(id string) string { return strings.ReplaceAll(strings.ToLower(id), "-", "_") }

// query is a dataset's call below its source, or nothing when a deploy would refuse it.
func (d dashboard) query(s dataset) (string, []note) {
	var notes []note
	say := func(param string, decision bool, format string, args ...any) {
		notes = append(notes, note{s.id, param, fmt.Sprintf(format, args...), decision})
	}
	if s.source.Tool == "" {
		say("", false, "left out, it names no tool")
		return "", notes
	}
	why := refused(s.source.Args, 0)
	if b, _ := json.Marshal(s.source.Args); why == "" && len(b) > maxArgsBytes {
		why = fmt.Sprintf("more than %d KiB of arguments", maxArgsBytes>>10)
	}
	if why != "" {
		say("", false, "left out, it has %s: write its query by hand", why)
		return "", notes
	}
	u := blanks{names: map[string]string{}, inText: map[string]bool{}}
	args := map[string]any{}
	for k, v := range s.source.Args {
		u.arg = k
		args[k] = u.fill(v)
	}
	if u.wrong != "" {
		say("", false, "left out, it has %s: write its query by hand", u.wrong)
		return "", notes
	}

	// Every blank has a parameter. Two whose names differ only in case would share one.
	here := map[string]string{}
	for _, there := range slices.Sorted(maps.Keys(u.names)) {
		name := u.names[there]
		switch {
		case !paramName.MatchString(name) || strings.HasPrefix(name, "viewer_"):
			say(there, false, "left out, %s cannot be a parameter's name: write its query by hand", there)
			return "", notes
		case here[name] != "":
			say(there, false, "left out, %s and %s would both be the parameter %s: write its query by hand", here[name], there, name)
			return "", notes
		case name != there:
			say(there, false, "%s is %s here: the page gives it by that name", there, name)
		}
		here[name] = there
	}
	var params strings.Builder
	for _, name := range slices.Sorted(maps.Keys(here)) {
		there := here[name]
		typ, values, lost := paramOf(s.source.Rules[there], d.defaults[there])
		if typ == "string" && u.inText[there] {
			say(there, false, "left out, it puts the free text of %s inside a longer argument, which a drop's query cannot: for a database source write it as sql: with :%s, else give it values to pick from", there, name)
			return "", notes
		}
		fmt.Fprintf(&params, "      %s: { type: %s", yamlText(name), typ)
		if typ == "enum" {
			fmt.Fprintf(&params, ", values: [%s]", strings.Join(values, ", "))
		}
		if def, set := d.defaults[there]; set {
			if text, ok := defaultOf(def, typ, values); ok {
				fmt.Fprintf(&params, ", default: %s", yamlJSON(text))
			} else {
				say(there, false, "its default, %s, is not one a %s can have here: the page has to give it each time", yamlJSON(def), typ)
			}
		}
		params.WriteString(" }\n")
		if lost != "" {
			say(there, true, "there the value of %s is held to %s. Here it is held to being %s, and a visitor can ask the tool for any value that is", there, lost, spokenType[typ])
		}
	}
	for _, arg := range slices.Sorted(maps.Keys(u.texts)) {
		say("", false, "%s has a blank inside its text. On a database source it becomes sql: with :name in place of each blank, by hand", arg)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "    tool: %s\n", yamlText(s.source.Tool))
	if len(args) > 0 {
		b.WriteString("    args:\n")
		for _, k := range slices.Sorted(maps.Keys(args)) {
			fmt.Fprintf(&b, "      %s: %s\n", yamlText(k), yamlJSON(args[k]))
		}
	}
	if params.Len() > 0 {
		b.WriteString("    params:\n" + params.String())
	}
	return b.String(), notes
}

// blanks reads the {{name}} of a call's arguments and gives each the name it has here.
type blanks struct {
	names  map[string]string
	inText map[string]bool
	texts  map[string]bool // the arguments with a blank inside text
	arg    string
	wrong  string
}

func (u *blanks) fill(v any) any {
	switch x := v.(type) {
	case string:
		found := blank.FindAllStringSubmatch(x, -1)
		if strings.Count(x, "{{") != len(found) {
			u.wrong = "a {{ that is not a blank"
			return x
		}
		for _, m := range found {
			name := m[1]
			if !paramName.MatchString(name) {
				name = strings.ToLower(camelHump.ReplaceAllString(name, "${1}_$2"))
			}
			u.names[m[1]] = name
			if m[0] != x {
				u.inText[m[1]] = true
				if u.texts == nil {
					u.texts = map[string]bool{}
				}
				u.texts[u.arg] = true
			}
		}
		return blank.ReplaceAllStringFunc(x, func(at string) string { return "{{" + u.names[at[2:len(at)-2]] + "}}" })
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = u.fill(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = u.fill(e)
		}
		return out
	}
	return v
}

var spokenType = map[string]string{"string": "text", "number": "a number", "int": "a whole number", "bool": "true or false", "date": "a date", "enum": "one of its values"}

// paramOf is the type of a parameter by a blank's rule, its values as YAML when it is an enum, and
// what the rule held the value to that the type does not. A blank with no rule has the type of its
// default, so that the tool is given a number where it was given one.
func paramOf(rule map[string]any, def any) (typ string, values []string, lost string) {
	said := []string{"description", "title", "type"}
	var limits []string
	types, _ := rule["type"].([]any)
	if rule["type"] != nil && types == nil {
		types = []any{rule["type"]}
	}
	for _, t := range types {
		if t == "null" {
			limits = append(limits, "a value that may be left empty")
			continue
		}
		name, known := map[any]string{"number": "number", "integer": "int", "boolean": "bool", "string": "string"}[t]
		if !known {
			return "string", nil, fmt.Sprintf("being %s, which cannot be given here at all", spokenJSON(t))
		}
		if typ != "" {
			return "string", nil, "being of one of several types"
		}
		typ = name
	}
	if _, list := rule["items"]; list {
		return "string", nil, "being a list, which cannot be given here at all"
	}
	if list, ok := rule["enum"].([]any); ok && len(list) > 0 {
		said = append(said, "enum")
		var texts []string
		numbers, whole, words := 0, 0, 0
		for _, v := range list {
			text, ok := scalar(v)
			if !ok {
				continue
			}
			texts = append(texts, text)
			if _, is := v.(json.Number); is {
				numbers++
				if _, err := strconv.ParseInt(text, 10, 64); err == nil {
					whole++
				}
			} else if _, is := v.(string); is {
				words++
			}
		}
		switch {
		case words == len(list):
			for _, t := range texts {
				values = append(values, yamlText(t))
			}
			typ = "enum"
		case whole == len(list):
			// An enum's value is given as text, and the tool was given a number.
			typ, limits = "int", append(limits, "one of "+strings.Join(texts, ", "))
		case numbers == len(list):
			typ, limits = "number", append(limits, "one of "+strings.Join(texts, ", "))
		default:
			limits = append(limits, "one of "+yamlJSON(list))
		}
	} else if rule["pattern"] == datePattern {
		typ, said = "date", append(said, "pattern")
	}
	for _, k := range slices.Sorted(maps.Keys(rule)) {
		if !slices.Contains(said, k) {
			text, ok := scalar(rule[k])
			if !ok {
				text = yamlJSON(rule[k])
			}
			limits = append(limits, k+" "+text)
		}
	}
	if typ == "" {
		typ = "string"
		switch x := def.(type) {
		case bool:
			typ = "bool"
		case json.Number:
			typ = "number"
			if _, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
				typ = "int"
			}
		}
	}
	return typ, values, strings.Join(limits, ", ")
}

func spokenJSON(v any) string {
	if v == "array" {
		return "a list"
	}
	if s, ok := v.(string); ok {
		return "an " + s
	}
	return yamlJSON(v)
}

// defaultOf is a filter's default as text, when a parameter of the type can have it.
func defaultOf(v any, typ string, values []string) (string, bool) {
	text, ok := scalar(v)
	if !ok {
		return "", false
	}
	var err error
	switch typ {
	case "enum":
		return text, slices.Contains(values, yamlText(text))
	case "int":
		_, err = strconv.ParseInt(text, 10, 64)
	case "number":
		var f float64
		f, err = strconv.ParseFloat(text, 64)
		return text, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case "string":
		return text, utf8.RuneCountInString(text) <= maxDefault
	case "bool":
		return text, text == "true" || text == "false"
	case "date":
		_, err = time.Parse(time.DateOnly, text)
	}
	return text, err == nil
}
