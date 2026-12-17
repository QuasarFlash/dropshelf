package migrate

import (
	"bytes"
	"slices"
	"strings"
)

// A script is one script element of a page that holds code, or names the file that does.
type script struct {
	pos      int // where its tag starts
	src      string
	from, to int // its text
	kind     string
	module   bool
}

// A page is an HTML file taken apart: where its code is, and where the rest is.
type page struct {
	scripts  []script
	handlers [][2]int // the attribute values that are code: on...= and a framework's
	frames   int
	claude   []tag    // the tags that Claude draws something of its own for
	text     [][2]int // attribute values, stylesheets and data blocks: no code, but they can name an upload
}

// A tag is an element's start, at pos in the file.
type tag struct {
	name string
	pos  int
}

// claudeTags are the header and the buttons Claude draws where a page has their tags.
var claudeTags = []string{"claude-header", "claude-share", "claude-comment", "claude-people"}

// codeAttrs are how the attributes start whose values are code: HTML's own handlers, and those that
// Alpine and Vue read.
var codeAttrs = []string{"on", "@", ":", "x-", "v-"}

// readPage finds the code of an HTML file. It answers src with the escapes in that code written out,
// each in the space it took, so every offset is the file's.
func readPage(src []byte) (page, []byte) {
	src = bytes.Clone(src)
	var p page
	p.read(src, lowerASCII(src), 0)
	return p, src
}

// read adds the code of src, which is at offset base of the file. low is src in lower case.
func (p *page) read(src, low []byte, base int) {
	const frames = 3 // a page in a frame of a page in a frame
	drawing := 0     // how deep in svg elements, where a title is an element like others
	pos := func(from, to int) [2]int { return [2]int{base + from, base + to} }
	for i := 0; i < len(src); {
		if src[i] != '<' {
			next := bytes.IndexByte(src[i:], '<')
			if next < 0 {
				break
			}
			i += next
			continue
		}
		if bytes.HasPrefix(src[i:], []byte("<!--")) {
			rest := src[i+4:]
			if i += 4; bytes.HasPrefix(rest, []byte(">")) || bytes.HasPrefix(rest, []byte("->")) {
				continue // an empty one
			}
			end, other := bytes.Index(rest, []byte("-->")), bytes.Index(rest, []byte("--!>"))
			if end < 0 || other >= 0 && other < end {
				end = other
			}
			if end < 0 {
				break
			}
			i += end + 3
			continue
		}
		if bytes.HasPrefix(low[i:], []byte("</svg")) {
			drawing = max(0, drawing-1)
		}
		if i+1 >= len(src) || low[i+1] < 'a' || low[i+1] > 'z' {
			i++
			continue
		}
		start := i
		for i++; i < len(src) && !tagByte(src[i]); i++ {
		}
		name := string(low[start+1 : i])
		if slices.Contains(claudeTags, name) {
			p.claude = append(p.claude, tag{name, base + start})
		}
		attrs := map[string]string{}
		i = readAttrs(src, low, i, func(attr string, from, to int) {
			attrs[attr] = string(src[from:to])
			switch {
			case to == from:
			case slices.ContainsFunc(codeAttrs, func(s string) bool { return strings.HasPrefix(attr, s) }):
				writeOut(src[from:to])
				p.handlers = append(p.handlers, pos(from, to))
			case bytes.HasPrefix(low[from:to], []byte("javascript:")):
				writeOut(src[from:to])
				p.handlers = append(p.handlers, pos(from+len("javascript:"), to))
			case attr == "srcdoc" && p.frames < frames:
				writeOut(src[from:to])
				p.frames++
				p.read(src[from:to], lowerASCII(src[from:to]), base+from)
				p.frames--
			default:
				p.text = append(p.text, pos(from, to))
			}
		})
		if name == "svg" && src[i-2] != '/' {
			drawing++
		}
		if drawing > 0 && name != "script" || name != "script" && name != "style" && name != "textarea" && name != "title" {
			continue
		}
		// The text of these ends at their closing tag, whatever is in between.
		from, to := i, len(src)
		if end := bytes.Index(low[i:], []byte("</"+name)); end >= 0 {
			to = i + end
		}
		i = to
		file, elsewhere := attrs["src"]
		kind := strings.ToLower(attrs["type"])
		code := !strings.Contains(kind, "json") && kind != "importmap" && kind != "speculationrules"
		switch {
		case name == "script" && elsewhere:
			// What is between its tags does not run.
			p.scripts = append(p.scripts, script{pos: base + start, src: file, from: base + from, to: base + from, kind: kind, module: kind == "module"})
		case name == "script" && code:
			p.scripts = append(p.scripts, script{pos: base + start, from: base + from, to: base + to, kind: kind, module: kind == "module"})
		case name == "script" || name == "style":
			p.text = append(p.text, pos(from, to))
		}
	}
}

// writeOut writes the escapes in b out in place, with spaces for what is left of each.
func writeOut(b []byte) {
	if !bytes.ContainsRune(b, '&') {
		return
	}
	open := false
	for i := 0; i < len(b); i++ {
		for _, e := range []struct{ name, text string }{
			{"&amp;&amp;", "&&"}, {"&amp;", "&"}, {"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&#34;", `"`}, {"&#39;", "'"}, {"&apos;", "'"},
		} {
			if !bytes.HasPrefix(b[i:], []byte(e.name)) {
				continue
			}
			fill := strings.Repeat(" ", len(e.name)-len(e.text))
			out := e.text + fill
			switch e.text {
			case `"`, "'":
				// Inside its quotes, a string keeps its value.
				if open = !open; open {
					out = fill + e.text
				}
			case "<":
				out = fill + e.text
			}
			copy(b[i:], out)
			i += len(e.name) - 1
			break
		}
	}
}

// readAttrs reads a tag's attributes from i, and answers the offset after its >.
func readAttrs(src, low []byte, i int, each func(name string, from, to int)) int {
	for i < len(src) {
		switch {
		case src[i] == '>':
			return i + 1
		case tagByte(src[i]) || src[i] == '=':
			i++
			continue
		}
		start := i
		for i < len(src) && !tagByte(src[i]) && src[i] != '=' {
			i++
		}
		name := string(low[start:i])
		at := i
		for at < len(src) && space(src[at]) {
			at++
		}
		if at >= len(src) || src[at] != '=' {
			each(name, i, i)
			continue
		}
		for at++; at < len(src) && space(src[at]); at++ {
		}
		from := at
		if at < len(src) && (src[at] == '"' || src[at] == '\'') {
			from++
			end := bytes.IndexByte(src[from:], src[at])
			if end < 0 {
				return len(src)
			}
			each(name, from, from+end)
			i = from + end + 1
			continue
		}
		for at < len(src) && !space(src[at]) && src[at] != '>' {
			at++
		}
		each(name, from, at)
		i = at
	}
	return i
}

func space(c byte) bool   { return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\f' }
func tagByte(c byte) bool { return space(c) || c == '>' || c == '/' }

// lowerASCII is b with its ASCII letters in lower case, so its offsets are b's own.
func lowerASCII(b []byte) []byte {
	out := bytes.Clone(b)
	for i, c := range out {
		if c >= 'A' && c <= 'Z' {
			out[i] = c + 'a' - 'A'
		}
	}
	return out
}
