package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// What an asked answer holds at most. A page takes what its source allows; an agent reads every
// byte it is given, so an ask is cut to the leading part and says what it left out.
const (
	askMaxRows  = 200
	askMaxBytes = 64 << 10
)

// errTooLarge is an answer over askMaxBytes that has no leading part to keep.
var errTooLarge = errors.New("api: the answer is too large to cut")

var errNoAnswer = errors.New("api: the run's body is not an answer")

// cutAnswer is the result an ask returns for a run's body: a database's columns and rows, or what
// a tool returned. It is the whole result when that is at most askMaxRows rows and askMaxBytes
// bytes; else the leading rows of a database's answer, the leading items of a list, or the leading
// part of a text, with leftOut counting what was dropped (rows, items or bytes). Anything else
// over the limit is errTooLarge. complete is true exactly when nothing was left out.
//
// Sizes are measured as wire measures them, so the answer fits however it is written on its way to
// the agent.
func cutAnswer(body []byte, isSQL bool) (out []byte, complete bool, leftOut map[string]int64, err error) {
	if isSQL {
		return cutRows(body)
	}
	var tool struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &tool); err != nil || tool.Result == nil {
		return nil, false, nil, errNoAnswer
	}
	result := bytes.TrimSpace(tool.Result)
	if wire(result) <= askMaxBytes {
		return result, true, nil, nil
	}
	switch result[0] {
	case '[':
		return cutList(result)
	case '"':
		var text string
		if err := json.Unmarshal(result, &text); err != nil {
			return nil, false, nil, errNoAnswer
		}
		out, kept := cutText(text)
		if kept == len(text) {
			// It was only its source's spelling that was long.
			return out, true, nil, nil
		}
		return out, false, map[string]int64{"bytes": int64(len(text) - kept)}, nil
	}
	return nil, false, nil, errTooLarge
}

// wire is the most bytes b, a JSON text, takes once an encoder has written it again: one that
// escapes for HTML writes six bytes for each <, > and &, and for the two line separators that are
// three bytes as they stand. An answer goes through such an encoder on its way out of the MCP
// server, so this is the size that is held to askMaxBytes.
func wire(b []byte) int {
	n := len(b)
	for i, c := range b {
		switch c {
		case '<', '>', '&':
			n += 5
		case 0xE2:
			if i+2 < len(b) && b[i+1] == 0x80 && (b[i+2] == 0xA8 || b[i+2] == 0xA9) {
				n += 3
			}
		}
	}
	return n
}

// cutList is the leading items of a list that fit, written compactly, and how many were left out.
// It reads the list item by item and holds only what it keeps: a source's answer may be many times
// the size an ask returns.
func cutList(result []byte) ([]byte, bool, map[string]int64, error) {
	dec := json.NewDecoder(bytes.NewReader(result))
	if _, err := dec.Token(); err != nil {
		return nil, false, nil, errNoAnswer
	}
	out := make([]byte, 0, 4096)
	out = append(out, '[')
	used, kept := len("[]"), 0
	var item json.RawMessage
	var compact bytes.Buffer
	for dec.More() {
		item = item[:0]
		if err := dec.Decode(&item); err != nil {
			return nil, false, nil, errNoAnswer
		}
		compact.Reset()
		if err := json.Compact(&compact, item); err != nil {
			return nil, false, nil, errNoAnswer
		}
		need := wire(compact.Bytes())
		if kept > 0 {
			need++
		}
		if used+need > askMaxBytes {
			// This item and every one after it are left out. They are counted, not read.
			return append(out, ']'), false, map[string]int64{"items": 1 + itemsAfter(result[dec.InputOffset():])}, nil
		}
		if kept > 0 {
			out = append(out, ',')
		}
		out = append(out, compact.Bytes()...)
		used += need
		kept++
	}
	return append(out, ']'), true, nil, nil
}

// itemsAfter counts the items of a list that follow the one rest starts just after: the commas
// between the list's own items, up to the bracket that closes it. rest is the tail of a JSON text
// that has been checked, so it only has to tell a comma of the list from one inside an item.
func itemsAfter(rest []byte) int64 {
	var n int64
	depth, inString := 0, false
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if inString {
			switch c {
			case '\\':
				i++
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			depth++
		case ']', '}':
			if depth == 0 {
				return n
			}
			depth--
		case ',':
			if depth == 0 {
				n++
			}
		}
	}
	return n
}

const rowsOpen, rowsMid, rowsClose = `{"columns":`, `,"rows":`, `}`

func cutRows(body []byte) ([]byte, bool, map[string]int64, error) {
	var ans struct {
		Columns json.RawMessage   `json:"columns"`
		Rows    []json.RawMessage `json:"rows"`
		// Skipped is how many documents a sum over a drop's own documents left out; it is kept.
		Skipped json.RawMessage `json:"skipped"`
	}
	if err := json.Unmarshal(body, &ans); err != nil || ans.Columns == nil || ans.Rows == nil {
		return nil, false, nil, errNoAnswer
	}
	if len(ans.Rows) <= askMaxRows && wire(body) <= askMaxBytes {
		return body, true, nil, nil
	}
	tail := rowsClose
	if len(ans.Skipped) > 0 {
		tail = `,"skipped":` + string(ans.Skipped) + rowsClose
	}
	room := askMaxBytes - len(rowsOpen) - wire(ans.Columns) - len(rowsMid) - len("[]") - len(tail)
	if room < 0 {
		return nil, false, nil, errTooLarge
	}
	kept := leading(ans.Rows, room, askMaxRows)
	out := make([]byte, 0, askMaxBytes)
	out = append(append(append(out, rowsOpen...), ans.Columns...), rowsMid...)
	out = list(out, kept, []byte(tail))
	if len(kept) == len(ans.Rows) {
		return out, true, nil, nil
	}
	return out, false, map[string]int64{"rows": int64(len(ans.Rows) - len(kept))}, nil
}

// leading is the items from the start that fit in room bytes, as wire measures them, with the
// commas between them, at most most of them.
func leading(items []json.RawMessage, room, most int) []json.RawMessage {
	used := 0
	for i, item := range items {
		need := wire(item)
		if i > 0 {
			need++
		}
		if i == most || used+need > room {
			return items[:i]
		}
		used += need
	}
	return items
}

// list appends items as a JSON array, then tail, to out.
func list(out []byte, items []json.RawMessage, tail []byte) []byte {
	out = append(out, '[')
	for i, item := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, item...)
	}
	return append(append(out, ']'), tail...)
}

// cutText is the longest leading part of text, cut between characters, whose JSON is at most
// askMaxBytes as wire measures it, and how many of text's bytes it keeps. The size that counts is
// the encoded one: a quote or a line break takes two bytes there.
func cutText(text string) ([]byte, int) {
	lo, hi := 0, min(len(text), askMaxBytes)
	for lo < hi {
		mid := runeStart(text, (lo+hi+1)/2)
		if mid <= lo {
			// No character boundary above lo within the half: try the next one up.
			if mid = nextRune(text, lo); mid > hi {
				break
			}
		}
		if wire(quoted(text[:mid])) <= askMaxBytes {
			lo = mid
		} else {
			hi = runeStart(text, mid-1)
		}
	}
	return quoted(text[:lo]), lo
}

// runeStart is the nearest character boundary of s at or before i.
func runeStart(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// nextRune is the character boundary of s after i.
func nextRune(s string, i int) int {
	_, n := utf8.DecodeRuneInString(s[i:])
	return i + max(n, 1)
}

// quoted is s as a JSON string, with no escaping for HTML: the answer is JSON for an agent.
func quoted(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimRight(b.Bytes(), "\n")
}
