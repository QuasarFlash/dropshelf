package migrate

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"
)

// The tokens of a page's JavaScript, enough to tell a call from text that looks like one. This is
// not a parser: it knows comments, strings, templates and regular expressions, and where each ends.

type tokenKind int

const (
	tokIdent tokenKind = iota
	tokNumber
	tokString
	tokPunct
	tokRegex
	// A template literal with ${} in it is its pieces of text with the tokens of each ${} between
	// them. One without is a tokString.
	tokTemplateOpen
	tokTemplateMiddle
	tokTemplateClose
)

type token struct {
	kind     tokenKind
	text     string // an identifier, a punctuator, or a string's value
	pos, end int    // offsets in the file
	newline  bool   // a line break comes before it
}

func (t token) is(punct string) bool   { return t.kind == tokPunct && t.text == punct }
func (t token) ident(name string) bool { return t.kind == tokIdent && t.text == name }

// puncts are the punctuators of more than one character, the longest first.
var puncts = []string{
	">>>=", "...", "===", "!==", "**=", "<<=", ">>=", ">>>", "&&=", "||=", "??=",
	"=>", "?.", "==", "!=", "&&", "||", "??", "++", "--", "<=", ">=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "**", "<<", ">>",
}

// beforeRegex are the words an expression may start after, so a slash there opens a regular expression.
var beforeRegex = []string{
	"return", "typeof", "case", "in", "of", "delete", "void", "throw", "new", "else", "do", "instanceof", "yield", "await",
}

// beforeString are the words a string may touch, as in from"x". Any other word that touches a quote
// is text, as in <p>Don't</p>.
var beforeString = append([]string{"from", "import", "export", "default", "as", "extends"}, beforeRegex...)

// afterString are the words that may touch the string before them, as in "a"in b.
var afterString = []string{"in", "instanceof", "of", "as"}

// lex is the tokens of src[from:to].
func lex(src []byte, from, to int) []token {
	toks, open := (&lexer{src: src, to: to, templates: true}).run(from)
	if open {
		// A template that never ends is a page that does not run, or a backtick this lexer misread. Read
		// without templates, nothing after it is hidden.
		toks, _ = (&lexer{src: src, to: to}).run(from)
	}
	return toks
}

type lexer struct {
	src       []byte
	to        int
	templates bool
	// Where the search for a closing quote or slash last gave up, so a line of them is read once.
	noQuote map[byte]int
	noSlash int
}

func (l *lexer) run(i int) (toks []token, openTemplate bool) {
	var (
		braces  []byte // what each open brace is: { of code, or ` of a template's ${
		parens  []bool // whether each open parenthesis holds a condition
		newline bool
		// condition is whether the last token closed the parenthesis of an if or a while.
		condition bool
	)
	add := func(k tokenKind, text string, pos, end int) {
		toks = append(toks, token{kind: k, text: text, pos: pos, end: end, newline: newline})
		newline = false
	}
	for i < l.to {
		c := l.src[i]
		var prev token
		touches := false // whether the last token ends here
		if len(toks) > 0 {
			prev = toks[len(toks)-1]
			touches = prev.end == i
		}
		// The text of an element in a script can start with what opens a comment.
		text := touches && prev.is(">")
		switch {
		case c == '\n':
			newline = true
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '/' && l.at(i+1) == '/' && !text && !l.follows(i, "http:") && !l.follows(i, "https:"):
			for i < l.to && l.src[i] != '\n' {
				i++
			}
		case c == '/' && l.at(i+1) == '*' && !text:
			end := bytes.Index(l.src[i+2:l.to], []byte("*/"))
			if end < 0 { // a file type in an element's text, such as image/*
				add(tokPunct, "/", i, i+1)
				i++
				continue
			}
			newline = newline || bytes.Contains(l.src[i:i+2+end], []byte("\n"))
			i += end + 4
		case c == '\'' || c == '"':
			apostrophe := touches && (prev.kind == tokNumber || prev.kind == tokIdent && !slices.Contains(beforeString, prev.text) || prev.is("}") && c == '\'')
			if end := l.stringEnd(i); end > 0 && !apostrophe {
				add(tokString, unescape(string(l.src[i+1:end-1])), i, end)
				i = end
				continue
			}
			add(tokPunct, string(c), i, i+1)
			i++
		case c == '`' && l.templates:
			end, more := l.templateEnd(i + 1)
			if end < 0 {
				return toks, true
			}
			if more {
				add(tokTemplateOpen, unescape(string(l.src[i+1:end-2])), i, end)
				braces = append(braces, '`')
			} else {
				add(tokString, unescape(string(l.src[i+1:end-1])), i, end)
			}
			i = end
		case c == '}' && len(braces) > 0 && braces[len(braces)-1] == '`':
			end, more := l.templateEnd(i + 1)
			if end < 0 {
				return toks, true
			}
			if more {
				add(tokTemplateMiddle, unescape(string(l.src[i+1:end-2])), i, end)
			} else {
				add(tokTemplateClose, unescape(string(l.src[i+1:end-1])), i, end)
				braces = braces[:len(braces)-1]
			}
			i = end
		case c == '/' && l.regexMayStart(toks, i, condition, newline):
			if end := l.regexEnd(i); end > 0 {
				add(tokRegex, "", i, end)
				i = end
				continue
			}
			add(tokPunct, "/", i, i+1)
			i++
		case c >= '0' && c <= '9':
			end := i + 1
			for end < l.to && (identByte(l.src[end]) || l.src[end] == '.') {
				end++
			}
			add(tokNumber, string(l.src[i:end]), i, end)
			i = end
		case identByte(c):
			end := i + 1
			for end < l.to && identByte(l.src[end]) {
				end++
			}
			add(tokIdent, string(l.src[i:end]), i, end)
			i = end
		default:
			p := string(c)
			for _, x := range puncts {
				if strings.HasPrefix(string(l.src[i:min(i+len(x), l.to)]), x) {
					p = x
					break
				}
			}
			if p == "?." && l.at(i+2) >= '0' && l.at(i+2) <= '9' {
				p = "?" // a ? .5 : b
			}
			condition = false
			switch p {
			case "{":
				braces = append(braces, '{')
			case "}":
				if len(braces) > 0 {
					braces = braces[:len(braces)-1]
				}
			case "(":
				parens = append(parens, isCondition(toks))
			case ")":
				if len(parens) > 0 {
					condition = parens[len(parens)-1]
					parens = parens[:len(parens)-1]
				}
			}
			add(tokPunct, p, i, i+len(p))
			i += len(p)
		}
	}
	return toks, slices.Contains(braces, '`')
}

func (l *lexer) at(i int) byte {
	if i < l.to {
		return l.src[i]
	}
	return 0
}

// follows says whether word ends right before i.
func (l *lexer) follows(i int, word string) bool {
	return i >= len(word) && string(l.src[i-len(word):i]) == word
}

// stringEnd is the end of the string that opens at i, or 0 when the quote opens none: no closing
// quote on its line, or one that runs into a word. Both are an apostrophe in a page's text between
// tags, as in <p>Don't</p>, which must not swallow the code after it.
func (l *lexer) stringEnd(i int) int {
	if i < l.noQuote[l.src[i]] {
		return 0
	}
	j := i + 1
	for ; j < l.to && l.src[j] != '\n'; j++ {
		switch l.src[j] {
		case '\\':
			j++
		case l.src[i]:
			word := j + 1
			for word < l.to && identByte(l.src[word]) {
				word++
			}
			if word > j+1 && !slices.Contains(afterString, string(l.src[j+1:word])) {
				return 0
			}
			return j + 1
		}
	}
	if l.noQuote == nil {
		l.noQuote = map[byte]int{}
	}
	l.noQuote[l.src[i]] = j
	return 0
}

// templateEnd is the end of the piece of template text that starts at i, and whether a ${ ends it.
// It is -1 when nothing does.
func (l *lexer) templateEnd(i int) (int, bool) {
	for ; i < l.to; i++ {
		switch {
		case l.src[i] == '\\':
			i++
		case l.src[i] == '`':
			return i + 1, false
		case l.src[i] == '$' && l.at(i+1) == '{':
			return i + 2, true
		}
	}
	return -1, false
}

// regexMayStart says whether the slash at i can open a regular expression, by what comes before it.
func (l *lexer) regexMayStart(toks []token, i int, condition, newline bool) bool {
	if len(toks) == 0 {
		return true
	}
	prev := toks[len(toks)-1]
	switch prev.kind {
	case tokIdent:
		return slices.Contains(beforeRegex, prev.text)
	case tokPunct:
		switch prev.text {
		case ")":
			return condition
		case "]", "++", "--":
			return false
		case "}": // of a block, after which comes a statement, or of an object or an element's {value}
			return newline && !space(l.at(i+1))
		case "<": // the closing tag of an element in a script
			return prev.end != i
		}
		return l.at(i+1) != '>' // an element that closes itself
	case tokTemplateOpen, tokTemplateMiddle:
		return true
	}
	return false
}

// regexEnd is the end of the regular expression that opens at i, its flags included, or 0 when
// nothing closes it on its line.
func (l *lexer) regexEnd(i int) int {
	if i < l.noSlash {
		return 0
	}
	class := false
	j := i + 1
	for ; j < l.to && l.src[j] != '\n'; j++ {
		switch l.src[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if class {
				continue
			}
			for j++; j < l.to && identByte(l.src[j]); j++ {
			}
			return j
		}
	}
	l.noSlash = j
	return 0
}

// isCondition says whether the parenthesis after toks holds a condition, after which comes a
// statement and not an operator.
func isCondition(toks []token) bool {
	if len(toks) == 0 {
		return false
	}
	t := toks[len(toks)-1]
	return t.ident("if") || t.ident("while") || t.ident("for") || t.ident("with")
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || c == '#' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= utf8.RuneSelf
}

// unescape is a string's value. Escapes by number are left as written: no name this package looks
// for is spelled with one.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	return strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\"`, `"`, "\\`", "`", `\n`, "\n", `\t`, "\t", `\/`, "/", `\$`, "$").Replace(s)
}
