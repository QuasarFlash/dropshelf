package migrate

import (
	"bytes"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// An API is what the finder looks for: a platform's page API.
type API struct {
	Global string // the object it hangs on
	Use    string // the method of it that hands out a capability by name
	// Refs are the methods that answer something to call further, such as a collection. A name given
	// to one is followed.
	Refs []string
	// Objects are those of the Refs that answer an object to read, such as me. Its members are
	// reported like methods, and one handed to code the finder cannot follow ends in "*".
	Objects []string
	// Literals are strings to report wherever the page holds them, such as the address of an upload.
	Literals []string
}

// An Arg is one argument of a call. Literal is an argument that is text as written. Otherwise Value
// has a * for each piece that is not: 'votes/' + id is votes/*, and an argument with no text is *.
type Arg struct {
	Value   string
	Literal bool
}

// A Found is one call the finder saw.
type Found struct {
	File      string
	Line, Col int // of its first character, from 1
	// Cap is the capability the call is on, empty for the API's object itself.
	Cap string
	// Chain is the methods in order, those of a name it goes through included: for
	// const votes = db.collection('votes'); votes.get() it is collection, get. A member by a computed
	// key is "[]". It is empty for the API's object or a capability handed to code the finder cannot
	// follow, and one of the Literals for those.
	Chain []string
	Args  [][]Arg // each method's arguments
	Text  string  // the call as written, cut short
	// Bound is whether what the call stands on has a name the finder follows. For a capability handed
	// out, false means it went somewhere the finder cannot follow.
	Bound bool
	// Markup is a literal found in markup or a stylesheet, where no script can make an address.
	Markup bool

	pos int
}

// Arg is argument j of method i, or nothing when there is none.
func (f Found) Arg(i, j int) Arg {
	if i < len(f.Args) && j < len(f.Args[i]) {
		return f.Args[i][j]
	}
	return Arg{}
}

// A SourceFile is one file of a page.
type SourceFile struct {
	Name string
	Src  []byte
}

// Find finds the calls on api in one file of a page. It reads code, not text: a call in a comment or
// a string is none.
func Find(file string, src []byte, api API) []Found {
	return FindAll([]SourceFile{{file, src}}, api)
}

// FindAll is Find for the files of one page. It follows a name from the file that sets it to the
// others, but not into a function's argument: there it reports what was handed on.
func FindAll(files []SourceFile, api API) []Found {
	finders := make([]*finder, len(files))
	for i, x := range files {
		finders[i] = newFinder(x, api)
	}
	// What one file takes from another it can hand to a third.
	for round := 0; round < 3; round++ {
		shared := map[string]*value{}
		for _, f := range finders {
			f.share(shared)
		}
		for _, f := range finders {
			f.outer = shared
			f.imports()
			f.bindNames()
		}
		if len(files) == 1 || len(shared) == 0 {
			break
		}
	}
	var out []Found
	for _, f := range finders {
		f.report()
		out = append(out, f.place()...)
	}
	return out
}

func newFinder(x SourceFile, api API) *finder {
	f := &finder{api: api, src: x.Src, file: x.Name, decls: map[string][]decl{}, props: map[string]*value{}, followed: map[int]bool{}, classes: map[int]bool{}, taken: map[int]bool{}, attrs: math.MaxInt}
	switch strings.ToLower(filepath.Ext(x.Name)) {
	case ".html", ".htm", ".xhtml", ".svg":
		var p page
		p, f.src = readPage(x.Src)
		for _, s := range p.scripts {
			f.lex(s.from, s.to)
		}
		f.attrs = len(f.toks)
		for _, h := range p.handlers {
			f.lex(h[0], h[1])
		}
		for _, t := range p.text {
			f.literals(t[0], t[1])
		}
	case ".css":
		f.literals(0, len(x.Src))
	default:
		f.lex(0, len(x.Src))
	}
	f.starts = make([]start, len(f.toks))
	for i := len(f.toks) - 1; i >= 0; i-- {
		if f.toks[i].is("=") || f.toks[i].is("=>") {
			f.ends[i] = f.exprEnd(i + 1)
		}
	}
	f.declare()
	f.bindNames()
	return f
}

// A value is what a name stands for: the API's object, a capability, or what its Refs answered.
type value struct {
	window bool // the window, which the API's object hangs on
	global bool
	cap    string
	chain  []string
	args   [][]Arg
}

// A decl is one declaration of a name, and the tokens it holds for. One without a value hides an
// outer one that has.
type decl struct {
	from, to int
	val      *value
	str      *string // the text it is a constant for
}

// A bind is name = expression: the target's tokens, and the expression's.
type bind struct {
	names    []int  // the tokens of the names a list declares, or the one name
	list     bool   // the names are those of [a, b]
	object   int    // the brace of {a, b: c}, when it is one
	prop     string // a.b, when it is a property that is set
	from, to int
}

// A member is a name in a pattern that takes apart one of the Objects.
type member struct {
	at   int // the name's token
	name string
	of   *value
}

type finder struct {
	api  API
	src  []byte
	file string

	toks  []token
	match []int // for a bracket, its other end; for an open one never closed, the end of its script
	encl  []int // the open brace each token is in, -1 for none
	ends  []int // for = and =>, where the expression after it ends; 0 until known

	starts []start // for a dot, what chainStart has found; no steps until known

	decls map[string][]decl
	props map[string]*value
	outer map[string]*value // what the page's other files set
	binds []bind

	attrs   int          // the first token of an attribute's code
	classes map[int]bool // the braces of class bodies
	depth   int          // how deep names or eval is
	// evals is what eval has answered in this round, and is nil outside one.
	evals map[[2]int]*value
	// apart is true while eval reads what a pattern takes apart, which follows no name.
	apart   bool
	taken   map[int]bool // the tokens whose value a pattern takes apart
	members []member

	followed map[int]bool // the tokens whose value has been followed, or that only declare a name
	found    []Found
}

// lex adds the tokens of src[from:to], a script of their own: a bracket it leaves open ends with it.
func (f *finder) lex(from, to int) {
	base := len(f.toks)
	f.toks = append(f.toks, lex(f.src, from, to)...)
	end := len(f.toks)
	open := map[byte]int{}
	var stack []int
	kind := func(t token) (byte, bool) {
		switch {
		case t.kind == tokTemplateOpen:
			return '`', true
		case t.kind == tokTemplateClose:
			return '`', false
		case t.is("(") || t.is("[") || t.is("{"):
			return t.text[0], true
		case t.is(")"):
			return '(', false
		case t.is("]"):
			return '[', false
		case t.is("}"):
			return '{', false
		}
		return 0, false
	}
	brace := []int{-1}
	for i := base; i < end; i++ {
		f.match = append(f.match, i)
		f.ends = append(f.ends, 0)
		k, opens := kind(f.toks[i])
		if k != 0 && !opens && open[k] > 0 {
			for len(stack) > 0 {
				j := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				jk, _ := kind(f.toks[j])
				open[jk]--
				if jk == '{' {
					brace = brace[:len(brace)-1]
				}
				if jk == k {
					f.match[j], f.match[i] = i, j
					break
				}
				f.match[j] = i // left open, so it ends where what holds it does
			}
		}
		f.encl = append(f.encl, brace[len(brace)-1])
		if opens {
			open[k]++
			stack = append(stack, i)
			if k == '{' {
				brace = append(brace, i)
			}
		}
	}
	for _, j := range stack {
		f.match[j] = end
	}
	// Scripts are read as one, with nothing of one running into the next.
	f.toks = append(f.toks, token{kind: tokPunct, text: ";", pos: to, end: to, newline: true})
	f.match = append(f.match, end)
	f.encl = append(f.encl, -1)
	f.ends = append(f.ends, 0)
}

// literals reports the Literals in src[from:to], which is not code. A CSS comment is passed over.
func (f *finder) literals(from, to int) {
	for i := from; i < to; i++ {
		if bytes.HasPrefix(f.src[i:to], []byte("/*")) {
			end := bytes.Index(f.src[i+2:to], []byte("*/"))
			if end < 0 {
				return
			}
			i += end + 3
			continue
		}
		for _, x := range f.api.Literals {
			if bytes.HasPrefix(f.src[i:to], []byte(x)) {
				end := i + len(x)
				for end < to && !space(f.src[end]) && !strings.ContainsRune(`"')>`, rune(f.src[end])) {
					end++
				}
				f.found = append(f.found, Found{Chain: []string{x}, Text: f.text(i, end), Markup: true, pos: i})
				i = end - 1
				break
			}
		}
	}
}

func (f *finder) tok(i int) token {
	if i >= 0 && i < len(f.toks) {
		return f.toks[i]
	}
	return token{kind: tokPunct}
}

// bindNames gives names their values. A name can stand for another that is set further down, so it
// goes on until nothing is new.
func (f *finder) bindNames() {
	for round := 0; round < 5; round++ {
		if !f.bindAll() {
			return
		}
	}
}

// share adds the values that the page's other files can reach: names at the top of a script, and
// what is exported or set on the window.
func (f *finder) share(to map[string]*value) {
	add := func(name string, v *value) {
		if v != nil && !v.window && to[name] == nil {
			to[name] = v
		}
	}
	for name, ds := range f.decls {
		for _, d := range ds {
			if d.from == 0 && d.to == len(f.toks) {
				add(name, d.val)
			}
		}
	}
	for name, v := range f.props {
		if on, rest, ok := strings.Cut(name, "."); ok && windowName(token{kind: tokIdent, text: on}) {
			add(rest, v)
		}
	}
	for i, t := range f.toks {
		if !t.ident("export") || !f.tok(i+1).is("{") {
			continue
		}
		for j := i + 2; j < f.match[i+1]; j++ {
			if f.toks[j].kind != tokIdent {
				continue
			}
			f.followed[j] = true
			if f.tok(j+1).ident("as") && f.tok(j+2).kind == tokIdent {
				if d := f.lookup(f.toks[j].text, j); d != nil {
					add(f.toks[j+2].text, d.val)
				}
				j += 2
			}
		}
	}
}

// imports gives the names that import statements rename what they stand for in other files.
func (f *finder) imports() {
	for i, t := range f.toks {
		if !t.ident("import") || f.tok(i+1).is("(") || f.tok(i+1).is(".") {
			continue
		}
		for j := i + 1; j < len(f.toks) && !f.toks[j].ident("from") && !f.toks[j].is(";") && f.toks[j].kind != tokString; j++ {
			f.followed[j] = true
			if !f.toks[j].ident("as") || f.tok(j+1).kind != tokIdent {
				continue
			}
			name := f.toks[j+1].text
			if f.tok(j - 1).is("*") {
				for member, v := range f.outer {
					f.props[name+"."+member] = v
				}
			} else if v := f.outer[f.toks[j-1].text]; v != nil {
				f.set(j+1, v)
			}
		}
	}
}

// report finds the calls, once every name has its value.
func (f *finder) report() {
	for _, m := range f.members {
		t := f.toks[m.at]
		f.found = append(f.found, Found{Cap: m.of.cap, Chain: append(slices.Clone(m.of.chain), m.name), Args: m.of.args, Text: f.text(t.pos, t.end), Bound: true, pos: t.pos})
	}
	for i, t := range f.toks {
		switch t.kind {
		case tokIdent:
			f.callAt(i)
		case tokString, tokTemplateOpen, tokTemplateMiddle, tokTemplateClose:
			for _, x := range f.api.Literals {
				if strings.Contains(t.text, x) {
					f.found = append(f.found, Found{Chain: []string{x}, Text: f.text(t.pos, t.end), pos: t.pos})
				}
			}
		}
	}
}

// place sorts what was found and gives each its line and column.
func (f *finder) place() []Found {
	slices.SortStableFunc(f.found, func(a, b Found) int { return a.pos - b.pos })
	line, col, at := 1, 1, 0
	for i := range f.found {
		x := &f.found[i]
		for ; at < x.pos; at++ {
			switch {
			case f.src[at] == '\n':
				line, col = line+1, 1
			case utf8.RuneStart(f.src[at]):
				col++
			}
		}
		x.File, x.Line, x.Col = f.file, line, col
	}
	return f.found
}

// lineAndColumn is where pos is in src, both from 1.
func lineAndColumn(src []byte, pos int) (int, int) {
	before := src[:pos]
	return 1 + bytes.Count(before, []byte("\n")), 1 + utf8.RuneCount(before[bytes.LastIndexByte(before, '\n')+1:])
}

// text is src[from:to] on one line, cut at its first line break after a brace or at 120 characters.
func (f *finder) text(from, to int) string {
	const most = 120
	s := string(f.src[from:min(to, from+4*most+4, len(f.src))])
	cut := to > from+len(s)
	if i := strings.Index(s, "{\n"); i >= 0 {
		s, cut = s[:i+1]+" ", true
	}
	s = strings.Join(strings.Fields(s), " ") + strings.Repeat(" ", len(s)-len(strings.TrimRight(s, " \n\t")))
	if r := []rune(s); len(r) >= most {
		return string(r[:most-1]) + "…"
	}
	if cut {
		return strings.TrimRight(s, " ") + " …"
	}
	return strings.TrimSpace(s)
}

// exprEnd is the token an expression starting at i ends before.
func (f *finder) exprEnd(i int) int {
	for start := i; i < len(f.toks); i++ {
		t := f.toks[i]
		if i > start && t.newline && f.startsStatement(i) {
			return i
		}
		switch {
		case t.is(",") || t.is(";") || t.is(")") || t.is("]") || t.is("}") || t.kind == tokTemplateMiddle || t.kind == tokTemplateClose:
			return i
		case f.ends[i] > 0:
			return f.ends[i]
		case f.match[i] > i:
			i = f.match[i]
		}
	}
	return i
}

// startsStatement says whether the token after a line break starts a statement, since a script may
// leave out its semicolons.
func (f *finder) startsStatement(i int) bool {
	t, prev := f.toks[i], f.toks[i-1]
	if t.kind != tokIdent && t.kind != tokString && t.kind != tokNumber && !t.is("{") {
		return false
	}
	if t.ident("in") || t.ident("instanceof") {
		return false
	}
	switch prev.kind {
	case tokPunct:
		return prev.is(")") || prev.is("]") || prev.is("}") || prev.is("++") || prev.is("--")
	case tokIdent:
		return !slices.Contains(beforeRegex, prev.text)
	}
	return true
}

// add declares the name at token n for the tokens from, to.
func (f *finder) add(n, from, to int) {
	name := f.toks[n].text
	f.followed[n] = true
	ds := f.decls[name]
	for i := len(ds) - 1; i >= 0 && ds[i].from >= from; i-- {
		if ds[i].from == from && ds[i].to == to {
			return
		}
	}
	f.decls[name] = append(ds, decl{from: from, to: to})
}

// lookup is the innermost declaration of name that holds at token i.
func (f *finder) lookup(name string, i int) *decl {
	ds := f.decls[name]
	n, _ := slices.BinarySearchFunc(ds, i, func(d decl, i int) int {
		if d.from <= i {
			return -1
		}
		return 1
	})
	for n--; n >= 0; n-- {
		if ds[n].to > i {
			return &ds[n]
		}
	}
	return nil
}

// declare records every declaration of the file and what each sets.
func (f *finder) declare() {
	body := map[int]bool{} // the braces that are a function's body
	params := func(open, from int) {
		// The parameters from open, for the function whose body starts at from.
		end := f.ends[from-1]
		if f.tok(from).is("{") {
			end = f.match[from]
			body[from] = true
		} else if end == 0 {
			end = f.exprEnd(from)
		}
		for _, n := range f.names(open+1, f.match[open], false) {
			f.add(n, open, end)
		}
	}
	for i, t := range f.toks {
		switch {
		case t.ident("class"):
			for j := i + 1; j < i+12 && !f.tok(j).is(";"); j++ {
				if f.tok(j).is("{") {
					f.classes[j] = true
					break
				}
			}
		case t.is("=>"):
			switch prev := f.tok(i - 1); {
			case prev.is(")") && f.match[i-1] < i-1:
				params(f.match[i-1], i+1)
			case prev.kind == tokIdent:
				end := f.ends[i]
				if f.tok(i + 1).is("{") {
					end = f.match[i+1]
					body[i+1] = true
				}
				f.add(i-1, i-1, end)
			}
		case t.is("(") && f.match[i] < len(f.toks) && f.tok(f.match[i]+1).is("{"):
			// function (a) {, catch (e) {, or a method's name (a) {.
			if prev := f.tok(i - 1); prev.kind == tokIdent && !isCondition(f.toks[:i]) && prev.text != "switch" {
				params(i, f.match[i]+1)
			}
		}
	}
	// var holds for its whole function, let and const for their block.
	fn := make([]int, len(f.toks))
	for i := range f.toks {
		fn[i] = f.encl[i]
		if b := f.encl[i]; b >= 0 && !body[b] {
			fn[i] = fn[b]
		}
	}
	for i, t := range f.toks {
		switch {
		case f.tok(i-1).is(".") || f.tok(i-1).is("?."):
		case t.ident("let") || t.ident("const") || t.ident("var"):
			block := f.encl[i]
			if t.text == "var" {
				block = fn[i]
			}
			from, to := 0, len(f.toks)
			if block >= 0 {
				from, to = block, f.match[block]
			}
			if f.tok(i - 1).ident("declare") {
				continue // it says that another script has the name
			}
			if open := i - 1; t.text != "var" && f.tok(open).is("(") && (f.tok(open-1).ident("for") || f.tok(open-1).ident("await")) {
				// A loop's own name holds for the loop.
				body := f.match[open] + 1
				if from = open; f.tok(body).is("{") {
					to = f.match[body]
				} else {
					to = f.exprEnd(body)
				}
			}
			f.declarators(i+1, from, to)
		case (t.ident("function") || t.ident("class")) && f.tok(i+1).kind == tokIdent:
			from, to := 0, len(f.toks)
			if b := f.encl[i]; b >= 0 {
				from, to = b, f.match[b]
			}
			f.add(i+1, from, to)
		case t.is("="):
			f.assigned(i)
		}
	}
	for name, ds := range f.decls {
		slices.SortStableFunc(ds, func(a, b decl) int { return a.from - b.from })
		f.decls[name] = ds
	}
	// What a constant stands for, once every declaration is in its place.
	for _, b := range f.binds {
		if len(b.names) != 1 || b.list || b.object > 0 || b.prop != "" || !f.constant(b.names[0]) {
			continue
		}
		if a := f.arg(b.from, b.to); a.Literal {
			if d := f.lookup(f.toks[b.names[0]].text, b.names[0]); d != nil {
				d.str = &a.Value
			}
		}
	}
}

// constant says whether token i is a name right after const or a comma of the same declaration.
func (f *finder) constant(i int) bool {
	for j := i - 1; j >= 0 && j > i-200; j-- {
		switch t := f.toks[j]; {
		case t.ident("const"):
			return true
		case t.ident("let"), t.ident("var"), t.is(";"), t.is("{"), t.is("}"):
			return false
		}
	}
	return false
}

// declarators reads what follows let, const or var: a = 1, {b} = c, d.
func (f *finder) declarators(i, from, to int) {
	for i < len(f.toks) {
		b := bind{}
		switch t := f.toks[i]; {
		case t.kind == tokIdent:
			b.names = []int{i}
			i++
		case (t.is("[") || t.is("{")) && f.match[i] < len(f.toks):
			b.names, b.list = f.names(i+1, f.match[i], t.is("{")), t.is("[")
			if t.is("{") {
				b.object = i
			}
			i = f.match[i] + 1
		default:
			return
		}
		for _, n := range b.names {
			f.add(n, from, to)
		}
		for f.tok(i).is("!") {
			i++
		}
		if f.tok(i).is(":") { // a type
			for i < len(f.toks) && !f.toks[i].is("=") && !f.toks[i].is(",") && !f.toks[i].is(";") && !f.toks[i].is(")") {
				i = max(f.match[i], i) + 1
			}
		}
		if f.tok(i).is("=") {
			b.from, b.to = i+1, f.ends[i]
			i = f.ends[i]
			f.binds = append(f.binds, b)
		}
		if !f.tok(i).is(",") {
			return
		}
		i++
	}
}

// assigned records a = b and a.b = c, where the = at i is no declaration's.
func (f *finder) assigned(i int) {
	t := f.tok(i - 1)
	b := bind{from: i + 1, to: f.ends[i]}
	if open := i - 1; t.is("]") && f.match[open] < open {
		// [a, b] = c, which is a member when it comes after a name.
		if before := f.tok(f.match[open] - 1); before.kind == tokPunct && !before.is(")") && !before.is("]") || f.toks[f.match[open]].newline {
			b.names, b.list = f.names(f.match[open]+1, open, false), true
			for _, n := range b.names {
				f.followed[n] = true
			}
			f.binds = append(f.binds, b)
		}
		return
	}
	if t.kind != tokIdent {
		return
	}
	switch before := f.tok(i - 2); {
	case before.ident("let") || before.ident("const") || before.ident("var"):
		return
	case before.is("."):
		start := i - 1
		for f.tok(start-1).is(".") && f.tok(start-2).kind == tokIdent && i-start < 6 {
			start -= 2
		}
		if b.prop = f.path(start, i); b.prop == "" {
			return
		}
	default:
		b.names = []int{i - 1}
	}
	f.binds = append(f.binds, b)
}

// path is the tokens from, to as a dotted name, or nothing when they are not one.
func (f *finder) path(from, to int) string {
	if f.tok(from-1).is(".") || f.tok(from-1).is("?.") {
		return ""
	}
	var b strings.Builder
	for i := from; i < to; i++ {
		if t := f.tok(i); t.kind != tokIdent && !t.is(".") {
			return ""
		}
		b.WriteString(f.toks[i].text)
	}
	return b.String()
}

// deepest is how far names and eval follow brackets into each other. Nobody writes code that deep.
const deepest = 200

// names are the tokens of the names a pattern or a parameter list declares. In an object's pattern
// the name comes after the colon; elsewhere what comes after a colon is a type.
func (f *finder) names(i, end int, object bool) []int {
	var out []int
	if f.depth > deepest {
		return nil
	}
	f.depth++
	defer func() { f.depth-- }()
	for i < end {
		t := f.toks[i]
		switch {
		case (t.is("[") || t.is("{")) && f.match[i] < end:
			out = append(out, f.names(i+1, f.match[i], t.is("{"))...)
			i = f.match[i] + 1
		case t.kind == tokIdent && object && f.tok(i+1).is(":"):
			i += 2
			continue
		case t.kind == tokIdent:
			out = append(out, i)
			i++
		default:
			i++
			continue
		}
		for i < end && !f.toks[i].is(",") { // a type, or a default
			i = max(f.match[i], i) + 1
		}
	}
	return out
}

// set gives the name at token n a value, unless it has one, and says whether it did. A name nobody
// declared is the whole page's.
func (f *finder) set(n int, v *value) bool {
	if v == nil {
		return false
	}
	name := f.toks[n].text
	d := f.lookup(name, n)
	if d == nil {
		f.decls[name] = slices.Insert(f.decls[name], 0, decl{from: 0, to: len(f.toks)})
		d = &f.decls[name][0]
	}
	if d.val != nil {
		return false
	}
	d.val = v
	return true
}

// bindAll gives each name the value that is set to it, and says whether one was new.
func (f *finder) bindAll() bool {
	changed := false
	f.evals = map[[2]int]*value{}
	defer func() { f.evals = nil }()
	set := func(n int, v *value) { changed = f.set(n, v) || changed }
	for _, b := range f.binds {
		switch {
		case b.list:
			for k, v := range f.all(b.from, b.to) {
				if k < len(b.names) {
					set(b.names[k], v)
				}
			}
		case b.object > 0:
			changed = f.takeApart(b.object, b.from, b.to) || changed
		case b.prop != "":
			if v := f.eval(b.from, b.to); v != nil && f.props[b.prop] == nil {
				f.props[b.prop], changed = v, true
			}
		case len(b.names) == 1 && f.encl[b.names[0]] >= 0 && f.classes[f.encl[b.names[0]]]:
			// A field of a class.
			if v, name := f.eval(b.from, b.to), "this."+f.toks[b.names[0]].text; v != nil && f.props[name] == nil {
				f.props[name], changed = v, true
			}
		case len(b.names) == 1:
			set(b.names[0], f.eval(b.from, b.to))
		}
	}
	// claude.use('db').then(db => ...), and the same of Promise.all.
	for i, t := range f.toks {
		if !t.ident("then") || !f.tok(i-1).is(".") || !f.tok(i+1).is("(") {
			continue
		}
		open := i + 2 // the callback
		if f.tok(open).ident("async") {
			open++
		}
		if f.tok(open).ident("function") {
			open++
		}
		from := f.chainStart(i - 1)
		if from < 0 {
			continue
		}
		switch p := f.tok(open); {
		case p.kind == tokIdent && f.tok(open+1).is("=>"):
			set(open, f.eval(from, i-1))
		case p.is("(") && f.tok(open+1).is("["):
			names := f.names(open+2, f.match[open+1], false)
			for k, v := range f.all(from, i-1) {
				if k < len(names) {
					set(names[k], v)
				}
			}
		case p.is("(") && f.tok(open+1).is("{"):
			changed = f.takeApart(open+1, from, i-1) || changed
		case p.is("("):
			if names := f.names(open+1, f.match[open], false); len(names) > 0 {
				set(names[0], f.eval(from, i-1))
			}
		}
	}
	return changed
}

// object says whether a value is one of the API's Objects.
func (f *finder) object(v *value) bool {
	return v != nil && len(v.chain) > 0 && slices.Contains(f.api.Objects, v.chain[len(v.chain)-1])
}

// takeApart gives the names of the pattern {a, b: c} at open what they stand for, of the expression
// from, to.
func (f *finder) takeApart(open, from, to int) bool {
	f.apart = true
	v := f.eval(from, to)
	f.apart = false
	if v == nil {
		return false
	}
	changed := false
	for i := open + 1; i < f.match[open] && i < len(f.toks); i++ {
		name, at := f.toks[i].text, i
		if f.toks[i].kind == tokIdent && f.tok(i+1).is(":") {
			at = i + 2
		}
		if f.toks[i].kind == tokIdent && f.tok(at).kind == tokIdent {
			switch {
			case v.window && name == f.api.Global:
				changed = f.set(at, &value{global: true}) || changed
			case v.window:
				changed = f.set(at, f.outer[name]) || changed
			case f.object(v) && !slices.ContainsFunc(f.members, func(m member) bool { return m.at == i }):
				f.members = append(f.members, member{i, name, v})
			}
		}
		for i < f.match[open] && !f.toks[i].is(",") {
			i = max(i, f.match[i]) + 1
		}
	}
	return changed
}

// A start is what chainStart has found for a dot: where the expression before it starts, or -1, and
// how many steps back that is.
type start struct{ at, steps int }

// chainStart is where the expression that ends at the dot i starts: a.b(c).d goes back to a. It
// remembers what it finds, since every call of a long chain asks, and follows no more than 500 steps.
func (f *finder) chainStart(i int) int {
	var passed []int
	at := start{-1, 0}
	for i > 0 {
		if f.starts[i].steps > 0 {
			at = f.starts[i]
			break
		}
		passed = append(passed, i)
		next, from := f.stepBack(i)
		if next < 0 {
			at.at = from
			break
		}
		i = next
	}
	for k := len(passed) - 1; k >= 0; k-- {
		at.steps++
		f.starts[passed[k]] = at
	}
	if at.steps > 500 {
		return -1
	}
	return at.at
}

// stepBack goes one part back from the end i of an expression: to the end of what is before it, or
// with next -1 to where the expression starts, which is -1 when it is none.
func (f *finder) stepBack(i int) (next, from int) {
	j := i - 1
	if t := f.toks[j]; t.is(")") || t.is("]") {
		if f.match[j] >= j {
			return -1, -1
		}
		switch j = f.match[j]; {
		case f.tok(j - 1).is("?."):
			return j - 1, 0
		case f.tok(j-1).kind != tokIdent:
			return -1, j
		}
		return j, 0
	} else if t.kind != tokIdent {
		return -1, -1
	}
	if !f.tok(j-1).is(".") && !f.tok(j-1).is("?.") {
		return -1, j
	}
	return j - 1, 0
}

// eval is what the expression from, to stands for: the value of its one part, or of the first part
// that has one in a ? b : c, a && b and a || b.
func (f *finder) eval(from, to int) *value {
	from, to = f.trim(from, to)
	key := [2]int{from, to}
	if v, ok := f.evals[key]; ok {
		return v
	}
	if f.depth > deepest {
		return nil
	}
	f.depth++
	v := f.evalParts(from, to)
	f.depth--
	if f.evals != nil {
		f.evals[key] = v
	}
	return v
}

func (f *finder) evalParts(from, to int) *value {
	start := from
	var parts [][2]int
	for i := from; i < to; i++ {
		t := f.toks[i]
		switch {
		case t.is("=") || t.is("=>"):
			if t.is("=>") {
				return nil
			}
			return f.eval(i+1, to)
		case t.is("?") || t.is(":") || t.is("&&") || t.is("||") || t.is("??"):
			parts = append(parts, [2]int{start, i})
			start = i + 1
		case t.ident("as") || t.ident("satisfies"):
			parts = append(parts, [2]int{start, i})
			start = to
		case f.match[i] > i:
			i = f.match[i]
		}
	}
	if len(parts) == 0 && start == from {
		return f.single(from, to)
	}
	var global *value
	for _, p := range append(parts, [2]int{start, to}) {
		if p[0] >= p[1] {
			continue
		}
		v := f.eval(p[0], p[1])
		if v != nil && !v.global {
			return v
		}
		// The API's object is most often the question, as in claude ? await claude.use('db') : null.
		if global == nil {
			global = v
		}
	}
	return global
}

// trim takes await and the parentheses around all of it off an expression.
func (f *finder) trim(from, to int) (int, int) {
	to = min(to, len(f.toks))
	for from < to {
		switch {
		case f.toks[from].ident("await") || f.toks[from].ident("yield"):
			from++
		case f.toks[from].is("(") && f.match[from] == to-1:
			from, to = from+1, to-1
		case f.toks[to-1].is("!"):
			to--
		default:
			return from, to
		}
	}
	return from, to
}

// single is the value of an expression that is one chain of calls.
func (f *finder) single(from, to int) *value {
	if to == from+1 && f.isWindow(from) {
		return &value{window: true}
	}
	for i := from; i < to && i < from+8; i++ {
		c, ok := f.chain(i, to)
		if !ok {
			if t := f.toks[i]; t.is("(") || t.is(")") || t.is(".") || t.is("?.") || t.ident("await") || t.ident("as") || t.ident("any") || f.isWindow(i) {
				continue
			}
			return nil
		}
		if c.end != to || c.value == nil {
			return nil
		}
		if f.apart {
			f.taken[i] = true
		} else {
			f.followed[i] = true
		}
		return c.value
	}
	return nil
}

// all is the values of Promise.all([a, b]), in order.
func (f *finder) all(from, to int) []*value {
	from, to = f.trim(from, to)
	if !f.tok(from).ident("Promise") || !f.tok(from+1).is(".") || !f.tok(from+2).ident("all") || !f.tok(from+3).is("(") || !f.tok(from+4).is("[") {
		return nil
	}
	var out []*value
	end := min(f.match[from+4], to)
	for i := from + 5; i < end; i++ {
		e := f.exprEnd(i)
		out = append(out, f.eval(i, min(e, end)))
		i = e
	}
	return out
}

func windowName(t token) bool {
	return t.ident("window") || t.ident("globalThis") || t.ident("self") || t.ident("top") || t.ident("parent")
}

// A chained is a chain of calls read at one token.
type chained struct {
	end    int      // the token after it
	global bool     // it starts at the API's object
	start  int      // its first token
	cap    string   // the capability it is on
	own    int      // how many of chain are the chain's own, and not a name's it goes through
	chain  []string // the methods, through the first that is not one of Refs
	args   [][]Arg
	use    bool   // it is the API's object handing out cap
	called bool   // its first method is called, and not only named
	value  *value // what it stands for, if that can be followed
}

// chain reads the chain of calls that starts at token i and ends by limit, if one on the API does.
func (f *finder) chain(i, limit int) (chained, bool) {
	t := f.tok(i)
	if t.kind != tokIdent {
		return chained{}, false
	}
	after := f.tok(i-1).is(".") || f.tok(i-1).is("?.")
	base, next := (*value)(nil), i+1
	switch {
	case after && !f.onWindow(i-1):
		return chained{}, false
	case after && t.text == f.api.Global:
		base = &value{global: true}
	case after:
		if f.props[f.toks[i-2].text+"."+t.text] == nil {
			base = f.outer[t.text]
		}
	case f.isWindow(i):
		if k := i + 1; f.tok(k).is("[") || f.tok(k).is("?.") && f.tok(k+1).is("[") {
			if f.tok(k).is("?.") {
				k++
			}
			if x := f.tok(k + 1); x.kind == tokString && x.text == f.api.Global && f.match[k] == k+2 {
				base, next = &value{global: true}, k+3
			}
		}
	default:
		d := f.lookup(t.text, i)
		if d != nil {
			base = d.val
		} else if base = f.outer[t.text]; base == nil && i >= f.attrs {
			// An attribute's code sees the fields of the framework's object by their names.
			base = f.props["this."+t.text]
		}
		// Whatever else has the object's name, what hands out capabilities is the object.
		if base == nil && t.text == f.api.Global && (d == nil || (f.tok(i+1).is(".") || f.tok(i+1).is("?.")) && f.tok(i+2).ident(f.api.Use)) {
			base = &value{global: true}
		}
	}
	if base == nil && !after {
		for n, p := i+1, t.text; n < i+7 && f.tok(n).is(".") && f.tok(n+1).kind == tokIdent; n += 2 {
			p += "." + f.toks[n+1].text
			if v := f.props[p]; v != nil {
				base, next = v, n+2
				break
			}
		}
	}
	if base == nil || base.window {
		return chained{}, false
	}
	c := chained{start: i, global: base.global, cap: base.cap}
	c.chain, c.args = slices.Clone(base.chain), slices.Clone(base.args)
	c.own = -len(c.chain)
	from := i // where the expression starts, for the parentheses around it
	if after {
		from = f.chainStart(i - 1)
	}
	done := false // past a method that answers no reference
	onGlobal := base.global
	j := next
	for j < limit {
		name, at := "", j
		switch t := f.tok(j); {
		case t.is("!") && !t.newline && (f.tok(j+1).is(".") || f.tok(j+1).is("[")):
			j++
			continue
		case (t.is(".") || t.is("?.")) && f.tok(j+1).kind == tokIdent:
			name, j = f.toks[j+1].text, j+2
		case t.is("?.") && f.tok(j+1).is("["), t.is("[") && !t.newline:
			if t.is("?.") {
				j++
			}
			name = "[]"
			if f.tok(j+1).kind == tokString && f.match[j] == j+2 {
				name = f.toks[j+1].text
			}
			j = min(f.match[j]+1, len(f.toks))
		case !done && (t.is(")") || t.is("||") || t.is("??") || t.is(":")):
			// The whole of (await a), or one of the values of (a || b), and the chain goes on after it.
			if end := f.exprEnd(j); f.tok(end).is(")") && f.grouping(f.match[end]) && f.continues(end+1) && f.operand(f.match[end], from) {
				from, j = f.match[end], end+1
				continue
			}
		}
		if name == "" {
			j = at
			break
		}
		var args []Arg
		if k := f.callOpen(j); k >= 0 {
			c.called = c.called || len(c.chain) == len(base.chain) && !c.use
			args = f.args(k)
			j = min(f.match[k]+1, len(f.toks))
		}
		switch {
		case name == "then" || name == "catch" || name == "finally":
			done = done || name == "then"
		case done:
		case onGlobal && !c.use && name == f.api.Use && len(args) > 0 && args[0].Literal:
			c.use, c.cap, onGlobal = true, args[0].Value, false
			c.args = append(c.args, args)
		case onGlobal:
			c.chain, c.args, done = append(c.chain, name), append(c.args, args), true
		default:
			c.chain, c.args = append(c.chain, name), append(c.args, args)
			done = !slices.Contains(f.api.Refs, name)
		}
	}
	c.end = j
	c.own += len(c.chain)
	if c.use {
		c.args = c.args[1:]
	}
	if !done {
		c.value = &value{global: onGlobal, cap: c.cap, chain: c.chain, args: c.args}
	}
	return c, true
}

// grouping says whether the parenthesis at i is around an expression, and not a call's.
func (f *finder) grouping(i int) bool {
	t := f.tok(i - 1)
	return i == 0 || t.kind == tokPunct && !t.is(")") && !t.is("]") && !t.is("?.") || t.kind == tokIdent && slices.Contains(beforeRegex, t.text)
}

// onWindow says whether what is before the dot i is the window.
func (f *finder) onWindow(i int) bool {
	if f.tok(i-1).is(")") && f.match[i-1] < i-1 {
		return f.isWindow(f.match[i-1] + 1)
	}
	return f.isWindow(i - 1)
}

// isWindow says whether token i is the window, by one of its names or one the page gave it.
func (f *finder) isWindow(i int) bool {
	t := f.tok(i)
	if t.kind != tokIdent || f.tok(i-1).is(".") || f.tok(i-1).is("?.") {
		return false
	}
	if d := f.lookup(t.text, i); d != nil {
		return d.val != nil && d.val.window
	}
	return windowName(t)
}

// operand says whether what starts at from can be the value of the parenthesis at open: between them
// are conditions and other values, and no list or function.
func (f *finder) operand(open, from int) bool {
	for i := from - 1; i > open; i-- {
		t := f.tok(i)
		if t.is(",") || t.is(";") || t.is("=") || t.is("=>") || f.match[i] > i || t.ident("return") {
			return false
		}
		i = min(i, f.match[i])
	}
	return open < from
}

// continues says whether a chain goes on at j.
func (f *finder) continues(j int) bool {
	t := f.tok(j)
	return t.is(".") || t.is("?.") || t.is("[") || t.is("!") || t.is(")") || t.is("||") || t.is("??") || t.is(":")
}

// callOpen is the parenthesis of the call at j, past a ?. and type arguments, or -1.
func (f *finder) callOpen(j int) int {
	if f.tok(j).is("?.") {
		j++
	}
	if f.tok(j).is("(") {
		return j
	}
	if f.tok(j).is("<") {
		for k := j + 1; k < j+16 && k < len(f.toks); k++ {
			if f.toks[k].is(">") && f.tok(k+1).is("(") {
				return k + 1
			}
		}
	}
	return -1
}

// args reads the arguments in the parenthesis open.
func (f *finder) args(open int) []Arg {
	var out []Arg
	end := min(f.match[open], len(f.toks))
	for i := open + 1; i < end && len(out) < 4; i++ {
		e := min(f.exprEnd(i), end)
		out = append(out, f.arg(i, e))
		i = e
	}
	return out
}

// arg reads one argument, as a sum of its pieces.
func (f *finder) arg(from, to int) Arg {
	if from >= to {
		return Arg{}
	}
	var b strings.Builder
	literal := true
	built := func() { b.WriteByte('*'); literal = false }
	for i, start := from, from; i <= to; i++ {
		if i < to && !f.toks[i].is("+") {
			t := f.toks[i]
			if t.is("?") || t.is("&&") || t.is("||") || t.is("??") || t.is("=>") || t.is("=") {
				return Arg{Value: "*"}
			}
			i = min(max(i, f.match[i]), to-1)
			continue
		}
		piece := f.tok(start)
		switch {
		case i == start:
		case i > start+1 && piece.kind == tokTemplateOpen && f.match[start] == i-1:
			b.WriteString(piece.text)
			for k := start + 1; k < i; k++ {
				if s := f.textOf(k); s != nil && (f.toks[k+1].kind == tokTemplateMiddle || f.toks[k+1].kind == tokTemplateClose) && f.afterTemplate(k-1) {
					b.WriteString(*s)
				} else {
					built()
				}
				for k < i && f.toks[k].kind != tokTemplateMiddle && f.toks[k].kind != tokTemplateClose {
					k = max(k, f.match[k]) + 1
				}
				if k < i {
					b.WriteString(f.toks[k].text)
				}
			}
		case i == start+1 && f.textOf(start) != nil:
			b.WriteString(*f.textOf(start))
		default:
			built()
		}
		start = i + 1
	}
	return Arg{Value: b.String(), Literal: literal}
}

// textOf is the text token i is, or the constant it names.
func (f *finder) textOf(i int) *string {
	t := f.tok(i)
	if t.kind == tokString {
		return &t.text
	}
	if t.kind == tokIdent {
		if d := f.lookup(t.text, i); d != nil {
			return d.str
		}
	}
	return nil
}

func (f *finder) afterTemplate(i int) bool {
	k := f.tok(i).kind
	return k == tokTemplateOpen || k == tokTemplateMiddle
}

// callAt reports the call that starts at token i, if one does.
func (f *finder) callAt(i int) {
	c, ok := f.chain(i, len(f.toks))
	if !ok {
		return
	}
	found := Found{Cap: c.cap, Chain: c.chain, Args: c.args, Text: f.text(f.toks[i].pos, f.toks[c.end-1].end), pos: f.toks[i].pos}
	switch {
	case c.use && len(c.chain) == 0:
		found.Chain, found.Args = []string{f.api.Use}, [][]Arg{{{Value: c.cap, Literal: true}}}
		found.Bound = f.followed[i] || f.thenTakes(c.end, i)
	case c.use:
	case c.value != nil && c.value.global:
		// The object itself. Asking whether it is there is no call; handing it on is.
		if f.followed[i] || !f.passedOn(i, c.end) {
			return
		}
	case c.global && c.cap == "":
		if !c.called && !f.passedOn(i, c.end) {
			return // asking whether the method is there
		}
	case c.own == 0:
		// A name on its own. One for a collection was reported where it was set.
		if f.followed[i] || f.taken[i] && f.object(c.value) || !f.passedOn(i, c.end) {
			return
		}
		if f.object(c.value) {
			found.Chain = append(slices.Clone(c.chain), "*")
		} else if len(c.chain) > 0 {
			return
		}
	default:
		found.Bound = true
		if slices.Contains(f.api.Objects, c.chain[len(c.chain)-1]) && !f.followed[i] && !f.taken[i] && !f.thenTakes(c.end, i) {
			found.Chain = append(slices.Clone(c.chain), "*")
		}
	}
	f.found = append(f.found, found)
}

// thenTakes says whether the chain from i to end hands its value to a callback of then that names it.
func (f *finder) thenTakes(end, i int) bool {
	for j := i; j < end; j++ {
		if f.toks[j].ident("then") && f.tok(j-1).is(".") && f.tok(j+1).is("(") {
			for k := j + 2; k < end && k < j+6; k++ {
				if t := f.toks[k]; t.kind == tokIdent && !t.ident("async") && !t.ident("function") {
					d := f.lookup(t.text, k)
					return d != nil && d.val != nil
				}
			}
			return false
		}
		if f.match[j] > j {
			j = f.match[j]
		}
	}
	return false
}

// passedOn says whether what the name at i stands for is given to a call, returned or put in a list,
// and not only tested.
func (f *finder) passedOn(i, end int) bool {
	next := f.tok(end)
	if !next.is(";") && !next.is(",") && !next.is(")") && !next.is("]") && !next.is("}") && !next.newline {
		return false
	}
	from := i
	if f.tok(i-1).is(".") || f.tok(i-1).is("?.") {
		from = f.chainStart(i - 1)
	}
	// The last of a && b is the value of them all, and goes where they go.
	if p := f.tok(from - 1); p.is("&&") || p.is("||") || p.is("??") {
		for from--; from > 0; from-- {
			p := f.toks[from-1]
			if f.match[from-1] < from-1 {
				from = f.match[from-1] + 1
			} else if f.match[from-1] > from-1 || p.is(",") || p.is(";") || p.is("=") || p.is(":") || p.is("?") || p.is("=>") || p.ident("return") {
				break
			}
		}
	}
	switch prev := f.tok(from - 1); {
	case prev.is("("):
		return !isCondition(f.toks[:from-1])
	case f.watched(from):
		return false
	case prev.is("=") || prev.is(",") || prev.is(":") || prev.is("[") || prev.is("{") || prev.is("=>") || prev.is("?") || prev.ident("return") || prev.ident("default"):
		return true
	}
	return false
}

// watched says whether the name at i is in a list that ends a call after a function, as in
// useEffect(() => { ... }, [db]). Such a list says when to run again, and hands nothing on.
func (f *finder) watched(i int) bool {
	for i--; f.tok(i).is(",") || f.tok(i).kind == tokIdent && i >= 0; i-- {
	}
	return f.tok(i).is("[") && f.tok(i-1).is(",") && (f.tok(i-2).is("}") || f.tok(i-2).is(")")) && f.tok(f.match[i]+1).is(")")
}
