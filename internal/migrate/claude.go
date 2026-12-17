package migrate

import (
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

// The Claude artifacts' page API, as its runtime contract 0.2.110 documents it. A page asks
// window.claude for a capability by name, and calls what it gets.

func init() { Register(claude{}) }

type claude struct{}

var claudeAPI = API{
	Global: "claude", Use: "use",
	Refs:     []string{"collection", "doc", "where", "orderBy", "limit", "server", "me"},
	Objects:  []string{"me"},
	Literals: []string{"/_blob/"},
}

// claudeReserved is what a rewritten write has to leave out.
const claudeReserved = ". A document here cannot hold id, rev, createdBy, updatedBy, createdAt or updatedAt of its own: give those fields other names"

// A row is one line of the call table. Its key is the capability with the call's last method, after
// what the method is on: db.doc.set is set on a document.
type row struct {
	Key, Becomes, Kind string
}

// In a sentence, c is the collection's name here, which the scan lists.
var claudeRows = []row{
	{"db.collection", "dropshelf.db.collection(c)", KindMapped},
	{"db.collection.onSnapshot", "collection(c).sync({ where, orderBy, order, onChange }): onChange gets the whole list, each document with its fields beside its id. Without orderBy it is in the order of createdAt, not of id", KindMapped},
	{"db.collection.get", "await collection(c).all({ where, orderBy, order }): a list of documents, each with its fields beside its id. Without orderBy it is in the order of createdAt, not of id", KindMapped},
	{"db.collection.add", "await collection(c).create(x): it answers the document, with its id" + claudeReserved, KindMapped},
	{"db.doc", "dropshelf.db.collection(c), with the document's id given to each call", KindMapped},
	{"db.doc.get", "await collection(c).get(id): the document's fields beside its id, and a DropshelfError with the status 404 when there is none", KindMapped},
	{"db.doc.set", "await collection(c).put(id, x)" + claudeReserved, KindMapped},
	{"db.doc.update", "await collection(c).patch(id, x), which replaces an object inside the document whole where update merged it: send the whole object. A null removes its field" + claudeReserved, KindMapped},
	{"db.doc.delete", "await collection(c).delete(id), which is a DropshelfError with the status 404 when it is already gone", KindMapped},
	{"db.doc.onSnapshot", "collection(c).sync({ where: [['id', 'eq', id]], onChange: ([doc]) => ... }), where doc is undefined when there is none", KindMapped},
	{"db.doc.acquire", "nothing: a document cannot be leased here. Where two people compete for a place, create(x, { id }) is refused for the second one", KindLost},

	{"user.me", "await dropshelf.me(): its canEdit stands for both isOwner and canEdit, and it has no `color`", KindMapped},
	{"user.me.*", "await dropshelf.me(), handed to code the scan does not follow. If that asks isOwner or canEdit, it is canEdit here, which is true for the drop's owner, its editors and admins", KindDecision},
	{"user.id", "(await dropshelf.me()).id", KindMapped},
	{"user.name", "(await dropshelf.me()).name", KindMapped},
	{"user.email", "(await dropshelf.me()).email", KindMapped},
	{"user.avatarUrl", "(await dropshelf.me()).avatarUrl, which can be null", KindMapped},
	{"user.profiles", "await dropshelf.users(ids): name and avatarUrl by id, with the ids nobody here has left out, so ask people[id]?.name", KindMapped},
	{"user.isOwner", "(await dropshelf.me()).canEdit, which is true for the drop's owner, its editors and admins", KindDecision},
	{"user.canEdit", "(await dropshelf.me()).canEdit, which is true for the drop's owner, its editors and admins", KindDecision},
	{"user.can", "(await dropshelf.me()).canEdit, or no check: everyone who can open a drop can add documents and upload", KindDecision},
	{"user.search", "nothing: a page cannot search the members here", KindLost},
	{"user.color", "nothing: a member has no `color` here", KindLost},

	{"assets.upload", "await dropshelf.assets.upload(file): it answers { id, url, size, type }. For another type than the file's own, give it new File([blob], name, { type })", KindMapped},
	{"assets.list", "await dropshelf.assets.all(): a list of { id, url, name, type, size, createdAt }, the newest first. What is used of the space is in dropshelf.limits()", KindMapped},
	{"assets.delete", "await dropshelf.assets.delete(id), with the id and not the address. It is a DropshelfError with the status 404 when it is already gone", KindMapped},
	{"blob", "dropshelf.assets.url(id)", KindMapped},

	{"mcp.server", "dropshelf.connect(source)", KindMapped},
	{"mcp.watchTool", "a query in _dropshelf/queries.yaml, and dropshelf.connect(source).run(name, params) on a timer: res.result stands for result.payload, and res.fetchedAt, which is text, for result.cache.storedAt", KindMapped},
	{"mcp.callTool", "a query in _dropshelf/queries.yaml, and dropshelf.connect(source).run(name, params): res.result stands for result.payload", KindDecision},
	{"mcp.invalidate", "nothing: an answer is cached on the instance for the time the query's cache says", KindLost},
	{"mcp.listTools", "nothing: the queries in _dropshelf/queries.yaml say what the page can ask", KindLost},
	{"mcp.describeTool", "nothing: the queries in _dropshelf/queries.yaml say what the page can ask", KindLost},

	{"downloads.save", "const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob([data])); a.download = filename; a.click()", KindMapped},
	{"ui.share", claudeButton, KindLost},
	{"ui.comment", claudeButton, KindLost},
	{"ui.people", claudeButton, KindLost},
	{"ui.tag", "nothing: Claude draws it. Take the tag out, and keep what is inside when it is the page's own. A button that only opened Claude's goes with it", KindLost},
}

const claudeButton = "nothing: the button opens what is Claude's. Take it out: people share a drop and comment on it in the dashboard"

// claudeSaves is what becomes of a page that saves what people do by publishing itself anew.
const claudeSaves = "a document with what the page has to remember: await dropshelf.db.collection('state').put('state', x) in place of publishing the page, and sync to show it. The drop's owner and its editors change it, so ask canEdit before the page offers to"

// claudeSelf are the names of the capability that has a page publish itself.
var claudeSelf = []string{"artifact", "self"}

// claudeNoClient are the capabilities whose calls become nothing that needs dropshelf's client.
var claudeNoClient = []string{"downloads", "ui"}

// claudeNoCounterpart are the capabilities nothing here stands for.
var claudeNoCounterpart = []string{
	"room", "sample", "comments", "files", "dictation", "tts", "desktop",
}

func (claude) Name() string  { return "claude" }
func (claude) Title() string { return "Claude artifacts" }

func (claude) Steps() string {
	return `1. Save the artifact into a folder with the artifact tools: its files in site/, its documents in
   data/, its uploads in assets/, and what it declares in artifact.json.
2. dropshelf migrate claude scan <folder>
   says what the page uses, what each call becomes here, and what its owner has to decide.
3. The owner answers each decision: dropshelf migrate claude decide <folder> <id> <answer>.
   Then rewrite the page into <folder>/drop/.
4. cd <folder>/drop && dropshelf push --draft --type site --slug <slug>
   makes the drop. Nothing is published.
5. dropshelf migrate claude data <folder>
   moves the uploads and the documents in.
6. dropshelf migrate claude check <folder>
   says whether anything of the old page is left, or undecided.
7. The owner looks at the preview and publishes it: dropshelf publish.

An agent finds how to do each step in: dropshelf skills show migrate-claude
`
}

// A claudeCall is a call with the line of the table it falls under.
type claudeCall struct {
	Found
	CallSite
}

func (claude) Sites(root string, files []string) ([]CallSite, error) {
	calls, err := claudeCalls(root, files)
	if err != nil {
		return nil, err
	}
	var sites []CallSite
	for _, c := range calls {
		sites = append(sites, c.CallSite)
	}
	return sites, nil
}

// claudeCalls are the calls in files, each classified, with one more for every script that has to
// become a module.
func claudeCalls(root string, files []string) ([]claudeCall, error) {
	var page []SourceFile
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		page = append(page, SourceFile{Name: name, Src: b})
	}
	var calls []claudeCall
	byFile := map[string][]Found{}
	for _, f := range FindAll(page, claudeAPI) {
		key, becomes, kind := claudeRow(f)
		calls = append(calls, claudeCall{f, CallSite{File: f.File, Line: f.Line, Col: f.Col, Call: f.Text, Row: key, Becomes: becomes, Kind: kind}})
		if !slices.Contains(claudeNoClient, f.Cap) {
			byFile[f.File] = append(byFile[f.File], f)
		}
	}
	for _, x := range page {
		if ext := strings.ToLower(path.Ext(x.Name)); ext == ".html" || ext == ".htm" {
			p, _ := readPage(x.Src)
			calls = append(calls, claudeModules(x, p, byFile)...)
			for _, t := range p.claude {
				key, becomes, kind := tableRow("ui.tag", "")
				line, col := lineAndColumn(x.Src, t.pos)
				f := Found{File: x.Name, Line: line, Col: col, Chain: []string{"tag"}, Text: "<" + t.name + ">", pos: t.pos}
				calls = append(calls, claudeCall{f, CallSite{File: x.Name, Line: line, Col: col, Call: f.Text, Row: key, Becomes: becomes, Kind: kind}})
			}
		}
	}
	slices.SortStableFunc(calls, func(a, b claudeCall) int {
		if a.CallSite.File != b.CallSite.File {
			return strings.Compare(a.CallSite.File, b.CallSite.File)
		}
		return a.pos - b.pos
	})
	return calls, nil
}

// inlineHandler is a handler in markup that a script writes.
var inlineHandler = regexp.MustCompile(`\son[a-z]{3,}\s*=\s*\\?["']`)

// claudeModules are the classic scripts of a page that hold a call. The client here is imported, and
// only a module can import.
func claudeModules(x SourceFile, p page, calls map[string][]Found) []claudeCall {
	classic, handlers := 0, len(p.handlers) > 0
	for _, s := range p.scripts {
		handlers = handlers || inlineHandler.Match(x.Src[s.from:s.to])
		if !s.module {
			classic++
		}
	}
	becomes := `<script type="module">, with import dropshelf from '/_dropshelf/dropshelf.js'`
	if handlers {
		becomes += `. The page has inline on...="" handlers, which do not see a module's names: use addEventListener`
	}
	if classic > 1 {
		becomes += ". The page's other scripts do not see a module's names either: import what they share"
	}
	var out []claudeCall
	for _, s := range p.scripts {
		holds := false
		if s.src != "" {
			name, _, _ := strings.Cut(s.src, "?")
			if !strings.HasPrefix(name, "/") {
				name = path.Join("/", path.Dir(x.Name), name)
			}
			holds = !strings.Contains(s.src, "//") && len(calls[strings.TrimPrefix(path.Clean(name), "/")]) > 0
		} else {
			holds = slices.ContainsFunc(calls[x.Name], func(f Found) bool { return f.pos >= s.from && f.pos < s.to })
		}
		if s.module || !holds {
			continue
		}
		to := becomes
		if strings.Contains(s.kind, "babel") || strings.Contains(s.kind, "jsx") {
			to += ". A module cannot hold JSX: compile the script first"
		}
		line, col := lineAndColumn(x.Src, s.pos)
		f := Found{File: x.Name, Line: line, Col: col, Chain: []string{"script"}, Text: strings.Join(strings.Fields(string(x.Src[s.pos:s.from])), " "), pos: s.pos}
		out = append(out, claudeCall{f, CallSite{File: x.Name, Line: line, Col: col, Call: f.Text, Row: "script.module", Becomes: to, Kind: KindMapped}})
	}
	return out
}

// claudeRow is where a call falls in the table, what it becomes and its kind.
func claudeRow(f Found) (key, becomes, kind string) {
	unresolved := func(why string) (string, string, string) { return "", why, KindUnresolved }
	last := ""
	if len(f.Chain) > 0 {
		last = f.Chain[len(f.Chain)-1]
	}
	switch {
	case slices.Contains(claudeAPI.Literals, last) && f.Markup:
		return "blob", "/_dropshelf/assets/ with the upload's id here, which dropshelf migrate claude data records in migration.json", KindMapped
	case slices.Contains(claudeAPI.Literals, last):
		return tableRow("blob", "")
	case slices.Contains(claudeSelf, f.Cap):
		return "capability.artifact", claudeSaves, KindDecision
	case slices.Contains(claudeNoCounterpart, f.Cap):
		return "capability." + f.Cap, "nothing: dropshelf has no " + f.Cap + " for a page", KindDecision
	case f.Cap == "" && last == claudeAPI.Use:
		return unresolved("read by hand: the capability's name is made when the page runs")
	case f.Cap == "" && last == "":
		return unresolved("read by hand: window.claude is handed to code the scan cannot follow")
	case f.Cap == "":
		return unresolved("read by hand: window.claude." + last + " is not in the table")
	case !slices.Contains([]string{"db", "user", "assets", "mcp", "downloads", "ui"}, f.Cap):
		return unresolved("read by hand: the capability " + f.Cap + " is not in the table")
	case last == claudeAPI.Use && !f.Bound, last == "":
		return unresolved("read by hand: " + f.Cap + " is handed to code the scan cannot follow")
	case last == claudeAPI.Use:
		return "claude.use", claudeUse[f.Cap], KindMapped
	}
	on, hint, missing := "", "", ""
	for i, m := range f.Chain {
		switch m {
		case "collection", "doc":
			on = m + "."
		case "where":
			hint = ". The conditions are lists, where: [['field', 'eq', value]], with eq, ne, gt, gte, lt, lte and in"
			switch op := f.Arg(i, 1); {
			case !op.Literal:
				return unresolved("read by hand: what a where asks is made when the page runs")
			case op.Value == "not-in" || op.Value == "array-contains":
				missing = op.Value
			}
		case "server":
			if i < len(f.Chain)-1 {
				return tableRow("mcp.callTool", "")
			}
		case "[]":
			return unresolved("read by hand: the method's name is made when the page runs")
		}
	}
	if slices.Contains(f.Chain, "limit") {
		switch last {
		case "onSnapshot":
			hint += ". sync has no limit: cut the list"
		case "get":
			hint += ". For the limit, (await collection(c).list({ where, orderBy, order, limit })).items, at most 200"
		}
	}
	// A query with nothing asked of it yet is its collection, and a member of me() is the method of
	// the same name.
	key = f.Cap + "." + on + last
	if last+"." == on || last == "where" || last == "orderBy" || last == "limit" {
		key = f.Cap + "." + strings.TrimSuffix(on, ".")
	}
	if slices.Contains(f.Chain, "me") && last == "*" {
		key = "user.me.*"
	}
	if key, becomes, kind = tableRow(key, hint); key != "" {
		if missing != "" {
			return key, "nothing asks " + missing + " here: read the documents without that condition, and leave the others out in the page. Else " + becomes, KindLost
		}
		return key, becomes, kind
	}
	return unresolved("read by hand: " + f.Cap + "." + strings.Join(f.Chain, ".") + " is not in the table")
}

// claudeUse is what becomes of asking for each capability.
var claudeUse = map[string]string{
	"db":        "removed: use dropshelf.db. A drop is served to signed-in members only, so nobody is without it",
	"user":      "removed: use dropshelf.me(). A drop is served to signed-in members only, so nobody is without it",
	"assets":    "removed: use dropshelf.assets. It was null for those who could not upload there: if the page hides something by that, ask (await dropshelf.me()).canEdit",
	"mcp":       "removed: use dropshelf.connect(source)",
	"downloads": "removed: a page here saves a file as any page on the web does",
	"ui":        "removed: Claude's own buttons stay with Claude",
}

func tableRow(key, hint string) (string, string, string) {
	for _, r := range claudeRows {
		if r.Key == key {
			return r.Key, r.Becomes + hint, r.Kind
		}
	}
	return "", "", ""
}

// claudeCapabilities is what an artifact declares that it uses.
type claudeCapabilities struct {
	DB *struct {
		Rules []json.RawMessage `json:"rules"`
	} `json:"db"`
	Assets *struct {
		Upload string `json:"upload"`
	} `json:"assets"`
	MCP *struct {
		Servers []struct {
			Server string   `json:"server"`
			Tools  []string `json:"tools"`
		} `json:"servers"`
	} `json:"mcp"`
}

// claudeStored are the collections a dashboard keeps itself in. They are the page, and not its data.
var claudeStored = []string{"datasets", "dash", "files"}

// claudeKept are the collections a dashboard keeps of its own history: earlier versions, drafts, and what
// was shared of its queries' answers. A page that names one has it for itself.
var claudeKept = []string{"versions", "version-docs", "drafts", "shared-results"}

// claudeFrame is what every dashboard declares for what Claude shows around it.
var claudeFrame = []string{"comments", "room", "tts"}

// claudeOwn says whether a dashboard keeps the document at path for itself: what it is made of, and
// what it notes beside each person about how the page ran. names are the collections the page has.
func claudeOwn(path string, names []string) bool {
	s := pathSegments(path)
	return slices.Contains(claudeStored, s[0]) || slices.Contains(claudeKept, s[0]) && !namedBelow(s[0], names) ||
		len(s) == 4 && PrivatePath(path) && (slices.Contains([]string{"check", "runs", "page"}, s[3]) || strings.HasPrefix(s[3], "history-"))
}

// namedBelow says whether one of the paths is at or below top.
func namedBelow(top string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return within(pathSegments(p), []string{top}) })
}

// claudeDashboardRules are who reads and writes the rows saved on a dashboard, as the type's own guide
// has it: everyone reads the shared ones and editors write them. What is below data/users is each
// person's own, as everywhere.
var claudeDashboardRules = []claudeAccess{{Read: "view", Write: "admin", raw: "rows saved on a dashboard"}}

func (c claude) Plan(f *Folder) (*State, error) {
	s := NewState()
	s.Source, s.Page, s.Kind = c.Name(), f.Artifact.Slug, ExportAPI
	switch f.Artifact.Type {
	case "":
	case typeDashboard:
		s.Kind = ExportDashboard
	default:
		s.Kind = ExportTyped
		return s, nil
	}
	var (
		declared claudeCapabilities
		names    map[string]json.RawMessage
		rules    []claudeAccess
	)
	if b := f.Artifact.Capabilities; len(b) > 0 {
		err := json.Unmarshal(b, &names)
		if err == nil {
			err = json.Unmarshal(b, &declared)
		}
		if err == nil && declared.DB != nil {
			rules, err = parseAccess(declared.DB.Rules)
		}
		if err != nil {
			return nil, &FolderError{File: "artifact.json", Msg: "its capabilities are not as the artifact tools give them: " + err.Error()}
		}
	}
	files, err := f.Files()
	if err != nil {
		return nil, err
	}
	calls, err := claudeCalls(filepath.Join(f.Dir, f.Root()), files)
	if err != nil {
		return nil, err
	}
	docs, err := f.Docs()
	if err != nil {
		return nil, err
	}

	var board dashboard
	if s.Kind == ExportDashboard {
		if board, err = readDashboard(docs); err != nil {
			return nil, err
		}
		if rules == nil {
			rules = claudeDashboardRules
		}
	}
	places := claudePlacesOf(calls, rules, board)
	paths := map[string]bool{}
	servers := map[string][]string{}
	if declared.MCP != nil {
		for _, x := range declared.MCP.Servers {
			servers[x.Server] = append(servers[x.Server], x.Tools...)
		}
	}
	for i := range calls {
		x := &calls[i]
		switch {
		case x.Row == "user.isOwner", x.Row == "user.canEdit", x.Row == "user.can", x.Row == "user.me.*":
			s.decide(DecideOwnerCheck, "", "", "The page shows or allows something to its owner or its editors only. Here the check is canEdit, which is true for the drop's owner, its editors and every admin. Is that right?")
		case x.Row == "capability.artifact":
			s.decidePageSave()
		case strings.HasPrefix(x.Row, "capability."):
			s.decideCapability(x.Cap)
		case x.Row == "assets.upload":
			who := "Only editors upload files there"
			if declared.Assets != nil && declared.Assets.Upload == "interact" {
				who = "Contributors upload files there, and Viewers do not"
			}
			s.decide(DecideWrite, "asset-uploads", "uploads", who+". Here everyone who can open the drop can, whatever the page shows them. Is that right?")
		case strings.HasPrefix(x.Row, "db."):
			at, why := places.ofCall(x.Found)
			if at != "" {
				paths[at] = true
			}
			if why != "" {
				x.Row, x.Becomes, x.Kind = "", why, KindUnresolved
			}
		case x.Row == "mcp.watchTool", x.Row == "mcp.callTool":
			server, tool := claudeTool(x.Found)
			if server == "" || tool == "" {
				x.Row, x.Becomes, x.Kind = "", "read by hand: the name of the server or the tool is made when the page runs", KindUnresolved
				continue
			}
			servers[server] = append(servers[server], tool)
			if x.Row == "mcp.callTool" {
				s.decide(DecideConnectorWrite, server+" "+tool, server+": "+tool, fmt.Sprintf("The page calls %s on %s when someone acts. A drop calls a tool through a declared query only, which an admin here has to allow, and an answer can come from the cache. Accept if the tool only reads. If it changes something, remove the feature: a query runs again when the page asks again.", tool, server))
			}
		}
	}
	unread := slices.ContainsFunc(calls, func(x claudeCall) bool { return x.Kind == KindUnresolved && maybePrivate(x.Found) })
	for _, name := range claudeSelf {
		if _, uses := names[name]; uses {
			s.decidePageSave()
		}
	}
	for name := range names {
		if slices.Contains(claudeNoCounterpart, name) && (s.Kind != ExportDashboard || !slices.Contains(claudeFrame, name)) {
			s.decideCapability(name)
		}
	}

	if s.Kind == ExportDashboard {
		if s.Placed, err = board.placed(f, docs); err != nil {
			return nil, err
		}
		every := map[string]string{}
		for _, x := range board.sets {
			switch x.source.Kind {
			case "call":
				every[x.source.Connector] = "source"
				servers[x.source.Connector] = append(servers[x.source.Connector], x.source.Tool)
			case "store":
				if at := claudeRowsIn(x.source.Path); at != nil {
					paths[strings.Join(places.of(at), "/")] = true
				} else if PrivatePath(x.source.Path) {
					paths[privateRoot+"/"+selfSegment] = true
				}
			}
		}
		_, notes := board.queries(every)
		for _, n := range notes {
			if n.decision {
				s.decide(DecideParam, n.dataset+" "+n.param, "dataset "+n.dataset, "In the query "+n.dataset+", "+n.msg+". Is that right?")
			}
		}
		named := slices.Collect(maps.Keys(paths))
		for at := range docs {
			docs[at] = slices.DeleteFunc(docs[at], func(d Doc) bool { return claudeOwn(d.Path, named) })
			if len(docs[at]) == 0 {
				delete(docs, at)
			}
		}
	}
	for at := range docs {
		paths[strings.Join(places.of(pathSegments(at)), "/")] = true
	}
	s.addRulePaths(places, paths, unread)
	for _, at := range slices.Sorted(maps.Keys(paths)) {
		if err := s.addCollection(rules, at); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		tools := servers[name]
		slices.Sort(tools)
		s.Connectors = append(s.Connectors, Connector{Server: name, Tools: slices.Compact(tools), State: ConnectorUnknown})
	}
	slices.SortFunc(s.Decisions, func(a, b Decision) int { return strings.Compare(a.ID, b.ID) })
	for _, x := range calls {
		s.Sites = append(s.Sites, x.CallSite)
	}
	for _, name := range append([]string{"user"}, claudeNoClient...) {
		delete(names, name)
	}
	if s.Kind == ExportAPI && len(s.Sites) == 0 && len(names) == 0 && len(docs) == 0 {
		s.Kind = ExportPlain
	}
	return s, nil
}

func (s *State) decideCapability(name string) {
	s.decide(DecideCapability, name, name, "The page uses "+name+", and a drop has nothing like it. Remove the feature, or do not migrate the page?")
}

func (s *State) decidePageSave() {
	s.decide(DecidePageSave, "", "what the page saves", "The page saves what people do into itself, and only its owner and editors can do that there. Here it saves to a document: the drop's owner, its editors and admins change it, and everyone else who can open the drop reads it and can add documents beside it. Is that right, or is the saving left out?")
}

// addRulePaths adds the collections that only a rule names, and a decision for each rule that no
// collection's access tells: one for a single document, one for a single person, and one of a shape
// the platform's documentation does not have.
func (s *State) addRulePaths(places claudePlaces, paths map[string]bool, unread bool) {
	quote := func(r claudeAccess, name, what string) {
		s.decide(DecideRule, name, "rule "+r.raw, fmt.Sprintf("%s: %s. In a drop everyone who can open it reads every document and can add one, and a document is changed by the one who made it, the drop's owner, its editors and admins. Is that right?", what, r.raw))
	}
	rules := places.rules
	var documents []claudeAccess
	for _, r := range rules {
		at := r.of()
		if s.Kind == ExportDashboard && everyDashboards(at, paths, unread) {
			continue
		}
		name := strings.Join(at, "/")
		switch {
		case r.odd && (len(at)%2 == 0 || !r.known()):
			quote(r, name, "A rule there has no counterpart here")
		case name == "" || name == "data" || name == privateRoot:
			// Where others inherit from.
		case !slices.Equal(claudeNormal(at, rules), at):
			quote(r, name, "One person's data has a rule of its own there")
		case len(at)%2 == 1:
			one := strings.Join(places.of(at), "/")
			paths[one] = true
			if one != name {
				quote(r, name, name+" has a rule of its own there, and here it is in one collection with the others like it")
			}
		default:
			documents = append(documents, r)
		}
	}
	for _, r := range documents {
		// A path with collections below it and no document beside it is only where they inherit from.
		at := pathSegments(r.Path)
		below := false
		for p := range paths {
			below = below || len(pathSegments(p)) > len(at) && within(pathSegments(p), at)
		}
		if below && !paths[strings.Join(at[:len(at)-1], "/")] {
			continue
		}
		a := accessOf(rules, at)
		s.decide(DecideRule, r.Path, "document "+r.Path, fmt.Sprintf("The document %s is read by %s there, and changed by %s. Here it is read by everyone who can open the drop, and changed by the drop's owner, its editors and admins. Is that right?", r.Path, claudeWho[a.read], claudeWho[a.write]))
	}
}

// everyDashboards says whether a rule for what is at path is one that every dashboard declares, for its
// own history and for each person's part, and this page has nothing there. unread is when some of the
// page's calls could not be read: those can be about any person's part, so that rule counts then.
func everyDashboards(at []string, paths map[string]bool, unread bool) bool {
	switch {
	case len(at) == 0:
		return false
	case slices.Equal(at, []string{"data", "users", selfSegment}):
		return !unread
	}
	return slices.Contains(claudeKept, at[0]) && !namedBelow(at[0], slices.Collect(maps.Keys(paths)))
}

// claudePlaces says which collection here each collection there goes to. One that the page, a rule or
// a dashboard's query names is its own. One inside a document that nothing names is one of many, as
// the cards of each board are, and those go into one: a drop has a limited number of collections.
type claudePlaces struct {
	rules []claudeAccess
	named map[string]bool
	many  map[string]bool // those the page reads by a document's id that is made when it runs
}

func claudePlacesOf(calls []claudeCall, rules []claudeAccess, board dashboard) claudePlaces {
	p := claudePlaces{rules, map[string]bool{}, map[string]bool{}}
	name := func(at []string) { p.named[strings.Join(claudeNormal(at, rules), "/")] = true }
	for _, x := range calls {
		if at := claudeCollection(x.Found); strings.HasPrefix(x.Row, "db.") && at != nil {
			if at = claudeNormal(at, rules); slices.ContainsFunc(at, isBuilt) {
				p.many[strings.Join(claudeEach(at), "/")] = true
			} else {
				name(at)
			}
		}
	}
	for _, r := range rules {
		if at := r.of(); len(at)%2 == 1 {
			name(at)
		}
	}
	for _, x := range board.sets {
		if x.source.Kind == "store" {
			name(claudeRowsIn(x.source.Path))
		}
	}
	return p
}

// of is the path of the collection that the one at path goes to.
func (p claudePlaces) of(path []string) []string {
	path = claudeNormal(path, p.rules)
	each := claudeEach(path)
	if p.named[strings.Join(path, "/")] && !p.many[strings.Join(each, "/")] {
		return path
	}
	return each
}

// ofCall is the path of the collection a db call is on, and why the call is for a person to read. The
// path is empty when the code does not tell it.
func (p claudePlaces) ofCall(f Found) (at, why string) {
	path := claudeCollection(f)
	if path != nil {
		path = p.of(path)
	}
	if path == nil || slices.ContainsFunc(path, isBuilt) {
		return "", "read by hand: the collection's name is made when the page runs"
	}
	at = strings.Join(path, "/")
	if name, err := FlatName(at); err == nil && slices.Contains(path, eachSegment) {
		why = fmt.Sprintf("read by hand: the collection inside each document is one here for all of them, %s. Read those whose %s is the document's id, and give each new one that field", name, parentField)
	}
	return at, why
}

// claudeCollection is the path of the collection a db call is on, with * for what is made when the
// page runs, or nil when it is no collection's.
func claudeCollection(f Found) []string {
	var path []string
	doc := false
	for i, m := range f.Chain {
		if m != "collection" && m != "doc" {
			continue
		}
		doc = m == "doc"
		v := f.Arg(i, 0).Value
		if doc && v == "" && (i >= len(f.Args) || len(f.Args[i]) == 0) {
			v = "*" // an id made for a new document
		}
		path = append(path, strings.Split(v, "/")...)
	}
	if slices.Contains(path, "") || doc != (len(path)%2 == 0) {
		return nil
	}
	if doc {
		path = path[:len(path)-1]
	}
	return path
}

// maybePrivate says whether a call that could not be read can be about what is each person's own.
func maybePrivate(f Found) bool {
	if f.Cap != "" && f.Cap != "db" {
		return false
	}
	i := slices.IndexFunc(f.Chain, func(m string) bool { return m == "collection" || m == "doc" })
	if i < 0 {
		return true
	}
	at := strings.Split(f.Arg(i, 0).Value, "/")
	for j, want := range strings.Split(privateRoot, "/") {
		if j == len(at) || at[j] == "" || isBuilt(at[j]) {
			return true
		}
		if at[j] != want {
			return false
		}
	}
	return true
}

func isBuilt(segment string) bool { return strings.Contains(segment, "*") }

// claudeRowsIn is the collection a dashboard's query reads its rows from, or nil.
func claudeRowsIn(at string) []string {
	rows := rowsAt(at)
	if rows == nil {
		return nil
	}
	return rows[:len(rows)-(len(rows)+1)%2] // a single document is in the collection it is in
}

// claudePerson is what a person's id looks like.
var claudePerson = regexp.MustCompile(`^u_[A-Za-z0-9]+$`)

// claudeNormal is path with {self} where a person's id is: after data/users, and where a {self} rule
// has it and the path holds one, or a piece that is made when the page runs.
func claudeNormal(path []string, rules []claudeAccess) []string {
	path = slices.Clone(path)
	if len(path) > 2 && PrivatePath(strings.Join(path, "/")) {
		path[2] = selfSegment
	}
	for _, r := range rules {
		s := pathSegments(r.Path)
		if n := len(s) - 1; n > 0 && n < len(path) && s[n] == selfSegment && within(path, s[:n]) && (strings.Contains(path[n], "*") || claudePerson.MatchString(path[n])) {
			path[n] = selfSegment
		}
	}
	return path
}

// claudeEach is path with {each} for every document that holds a collection and is no person.
func claudeEach(path []string) []string {
	path = slices.Clone(path)
	for i := 1; i < len(path)-1; i += 2 {
		if path[i] != selfSegment && (i != 1 || !PrivatePath(strings.Join(path, "/"))) {
			path[i] = eachSegment
		}
	}
	return path
}

// claudeTool is the server and the tool a call names, each empty when it is not in the code.
func claudeTool(f Found) (server, tool string) {
	literal := func(i, j int) string {
		if a := f.Arg(i, j); a.Literal {
			return a.Value
		}
		return ""
	}
	if f.Chain[0] == "server" {
		return literal(0, 0), f.Chain[1]
	}
	return literal(0, 0), literal(0, 1)
}

// queriesFile is where a drop declares its queries.
const queriesFile = "_dropshelf/queries.yaml"

// Files are a dashboard's attached files and its queries. The queries are written whole or not at all: a
// file with some of them would be the one a person keeps.
func (claude) Files(f *Folder, s *State) (map[string][]byte, []string, error) {
	if s.Kind != ExportDashboard {
		return nil, nil, nil
	}
	docs, err := f.Docs()
	if err != nil {
		return nil, nil, err
	}
	board, err := readDashboard(docs)
	if err != nil {
		return nil, nil, err
	}
	sources := map[string]string{}
	var waits, asked []string
	files, notes := board.attachedFiles(f, s)
	if len(board.look) > 0 {
		notes = append(notes, "the dashboard has a look of its own, the document look in data/dash.jsonl: give its data to window.DASH_CONFIG as look")
		if board.look["tweaks"] != nil {
			notes = append(notes, "its look has tweaks, changes someone made to it by hand, and dash-lite.js does not know them: set those in the page's own CSS by hand")
		}
	}
	for _, c := range s.Connectors {
		switch {
		case c.SQL:
			asked = append(asked, fmt.Sprintf("%s is the database %s here, which is asked in SQL: write its queries by hand, each with sql in place of tool and args", c.Server, c.Source))
		case c.Source != "":
			sources[c.Server] = c.Source
		case c.State != ConnectorRemoved:
			waits = append(waits, c.Server)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(board.shared)) {
		who := board.shared[name]
		if who == "" {
			who = "one person"
		}
		notes = append(notes, fmt.Sprintf("%s: there every reader saw what %s can read. Here each visitor reads an MCP server with a connection of their own, and a database under the publisher's grant", name, who))
	}
	if len(waits) > 0 || len(asked) > 0 {
		// What is no query waits for nothing.
		_, left := board.queries(nil)
		for _, n := range left {
			if i := slices.IndexFunc(board.sets, func(x dataset) bool { return x.id == n.dataset }); board.sets[i].source.Kind != "call" {
				notes = append(notes, n.dataset+": "+n.msg)
			}
		}
	}
	if len(waits) > 0 {
		return files, append(notes, fmt.Sprintf("the queries are not written yet: %s has no source. When it has, scan again", strings.Join(waits, ", "))), nil
	}
	if len(asked) > 0 {
		return files, append(notes, asked...), nil
	}
	yaml, left := board.queries(sources)
	for _, n := range left {
		notes = append(notes, "query "+n.dataset+": "+n.msg)
	}
	if yaml != nil {
		files[queriesFile] = yaml
	}
	return files, notes, nil
}

// Documents are the exported documents, without those a dashboard keeps for itself.
func (claude) Documents(f *Folder, s *State) ([]Documents, error) {
	docs, err := f.Docs()
	if err != nil {
		return nil, err
	}
	by := map[string][]Doc{}
	var named []string
	for _, c := range s.Collections {
		named = append(named, c.Path)
	}
	for _, at := range slices.Sorted(maps.Keys(docs)) {
		list := docs[at]
		if s.Kind == ExportDashboard {
			list = slices.DeleteFunc(slices.Clone(list), func(d Doc) bool { return claudeOwn(d.Path, named) })
		}
		if len(list) == 0 {
			continue
		}
		i := slices.IndexFunc(s.Collections, func(c Collection) bool { return c.Path == at })
		if i < 0 {
			i = slices.IndexFunc(s.Collections, func(c Collection) bool {
				return !strings.Contains(c.Path, eachSegment) && claudeIn(pathSegments(c.Path), pathSegments(at))
			})
		}
		if i < 0 {
			i = slices.IndexFunc(s.Collections, func(c Collection) bool { return claudeIn(pathSegments(c.Path), pathSegments(at)) })
		}
		if i < 0 {
			return nil, &FolderError{File: "data", Msg: fmt.Sprintf("the scan did not see the collection %s: scan the folder again", at)}
		}
		by[s.Collections[i].Name] = append(by[s.Collections[i].Name], list...)
	}
	var out []Documents
	for _, c := range s.Collections {
		if list := by[c.Name]; list != nil {
			out = append(out, Documents{c, list})
		}
	}
	slices.SortFunc(out, func(a, b Documents) int { return strings.Compare(a.Collection.Name, b.Collection.Name) })
	return out, nil
}

// claudeIn says whether path is the collection at pattern, which has {self} where path has a person's
// id, and {each} where it has a document's.
func claudeIn(pattern, path []string) bool {
	if len(pattern) != len(path) {
		return false
	}
	for i := range pattern {
		if pattern[i] != path[i] && pattern[i] != eachSegment && (pattern[i] != selfSegment || !claudePerson.MatchString(path[i])) {
			return false
		}
	}
	return true
}

// claudePeople finds a person's id inside longer text, such as a vote's id that is made of two.
var claudePeople = regexp.MustCompile(`(?:^|[^A-Za-z0-9])(u_[A-Za-z0-9]{16,})`)

// People are the ids in the documents that look like a person's, and those of known that are there.
func (claude) People(docs []Doc, known []string) []string {
	found := map[string]bool{}
	short, long := map[string]bool{}, []string{}
	for _, id := range known {
		if short[id] = true; len(id) >= longID && !claudePerson.MatchString(id) {
			long = append(long, id)
		}
	}
	text := func(s string) {
		if short[s] {
			found[s] = true
		}
		for _, id := range long {
			if strings.Contains(s, id) {
				found[id] = true
			}
		}
		for _, m := range claudePeople.FindAllStringSubmatch(s, -1) {
			found[m[1]] = true
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			text(x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				text(k)
				walk(e)
			}
		}
	}
	for _, d := range docs {
		for _, s := range pathSegments(d.Path) {
			if claudePerson.MatchString(s) {
				found[s] = true
			}
			text(s)
		}
		walk(d.Data)
	}
	return slices.Sorted(maps.Keys(found))
}
