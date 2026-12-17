package migrate

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/dropshelf/dropshelf/internal/store"
)

// A Skipped is a document that cannot be moved, by its path there, and why.
type Skipped struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// A Converted is what becomes of the documents of one collection here.
type Converted struct {
	// Lines are the documents as an import takes them, and SourceIDs the id each had.
	Lines     []map[string]any
	SourceIDs []string
	Paths     []string
	Skipped   []Skipped
	// Renamed are the fields a document here cannot hold. Each has another name in Lines.
	Renamed []string
	// Strangers is how many of Lines belong to someone who has no id here.
	Strangers int
}

// Documents are the exported documents of one collection here.
type Documents struct {
	Collection Collection
	Docs       []Doc
}

// blobAddress is an upload's address there, with the host when one was written.
var blobAddress = regexp.MustCompile(`(?:https?://[^\s"'()<>/]+)?/_blob/([A-Za-z0-9_-]+)`)

// longID is the length from which an id is looked for inside longer text. A shorter one could be a word.
const longID = 16

// A rewriter puts the ids here in the place of those there.
type rewriter struct {
	ids     map[string]string
	lengths []int  // of the long ids, the longest first, so that one that begins with another is read whole
	clash   string // two keys of one object that became the same, when there were any
}

func newRewriter(ids map[string]string) *rewriter {
	r := &rewriter{ids: ids}
	for id := range ids {
		if len(id) >= longID && !slices.Contains(r.lengths, len(id)) {
			r.lengths = append(r.lengths, len(id))
		}
	}
	slices.SortFunc(r.lengths, func(a, b int) int { return b - a })
	return r
}

func alphanumeric(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// long is s with every long id in it replaced, where it is not part of a longer word.
func (r *rewriter) long(s string) string {
	var b strings.Builder
	from := 0
	for i := 0; i < len(s); {
		id, n := "", 0
		if i == 0 || !alphanumeric(s[i-1]) {
			for _, l := range r.lengths {
				if i+l <= len(s) && (i+l == len(s) || !alphanumeric(s[i+l])) {
					if here, ok := r.ids[s[i:i+l]]; ok {
						id, n = here, l
						break
					}
				}
			}
		}
		if n == 0 {
			i++
			continue
		}
		b.WriteString(s[from:i] + id)
		i += n
		from = i
	}
	return b.String() + s[from:]
}

func (r *rewriter) text(s string) string {
	if id, ok := r.ids[s]; ok {
		return id
	}
	if strings.Contains(s, "/_blob/") {
		s = blobAddress.ReplaceAllStringFunc(s, func(at string) string {
			if id, ok := r.ids[blobAddress.FindStringSubmatch(at)[1]]; ok {
				return "/_dropshelf/assets/" + id
			}
			return at
		})
	}
	return r.long(s)
}

// value is v with its ids rewritten, as a copy.
func (r *rewriter) value(v any) any {
	switch x := v.(type) {
	case string:
		return r.text(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = r.value(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		was := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			name := r.text(k)
			r.taken(was, name, k)
			out[name] = r.value(x[k])
		}
		return out
	}
	return v
}

// taken notes that the key there is name here, and the clash when another one already is.
func (r *rewriter) taken(was map[string]string, name, there string) {
	if other, ok := was[name]; ok {
		r.clash = fmt.Sprintf("its keys %s and %s would both be %s here", other, there, name)
	}
	was[name] = there
}

// personOf is the person whose document d is there: the one it is named after, or else the one whose
// own part of the collection at path it is in, which is where path has {self}. part is the latter.
func personOf(d Doc, path string, people map[string]bool) (author, part string) {
	there := pathSegments(d.Path)
	for i, s := range pathSegments(path) {
		if s == selfSegment && i < len(there) && people[there[i]] {
			part = there[i]
		}
	}
	if people[d.ID] {
		return d.ID, part
	}
	return part, part
}

// path is a path with each of its ids as it is here.
func (r *rewriter) path(s string) string {
	parts := pathSegments(s)
	for i, p := range parts {
		parts[i] = r.text(p)
	}
	return strings.Join(parts, "/")
}

// Rewritten is s with the ids in it as they are here.
func Rewritten(s string, ids map[string]string) string { return newRewriter(ids).text(s) }

// Convert turns the documents of one collection into the lines of an import. ids are the ids of
// people and uploads there and what each is here, and people those that are a person's. A person's own
// document becomes theirs here too, when they are a member. No document gets an id of our making: one
// whose id does not fit is left out, and so are two that would have the same.
func Convert(in Collection, docs []Doc, ids map[string]string, people map[string]bool) Converted {
	var c Converted
	r := newRewriter(ids)
	renamed := map[string]bool{}
	at := map[string][]Doc{}
	for _, d := range docs {
		id := r.text(d.ID)
		at[id] = append(at[id], d)
	}
	for _, d := range docs {
		skip := func(why string) { c.Skipped = append(c.Skipped, Skipped{d.Path, why}) }
		id := r.text(d.ID)
		if !store.ValidDocID(id) {
			skip("its id cannot be a document's here: an id is at most 128 letters, digits, _ and -, and starts with a letter or a digit")
			continue
		}
		if same := at[id]; len(same) > 1 {
			other := same[0]
			if other.Path == d.Path {
				other = same[1]
			}
			skip("it would have the same id here as " + other.Path)
			continue
		}
		r.clash = ""
		line, was := map[string]any{"id": id}, map[string]string{}
		// add keeps a field under its name, or under the first free one with _ before it.
		add := func(name, there string, v any, taken bool) {
			for ; taken; _, taken = d.Data[name] {
				name = "_" + name
			}
			r.taken(was, name, there)
			line[name] = v
		}
		for _, k := range slices.Sorted(maps.Keys(d.Data)) {
			reserved := store.ReservedDocKey(k)
			add(r.text(k), k, r.value(d.Data[k]), reserved)
			renamed[k] = renamed[k] || reserved
		}
		author, part := personOf(d, in.Path, people)
		if part != "" {
			_, taken := d.Data[personField]
			add(personField, personField, r.text(part), taken)
		}
		if in := parentOf(d, in.Path); in != "" {
			_, taken := d.Data[parentField]
			add(parentField, parentField, r.path(in), taken)
		}
		if id, ok := ids[author]; ok {
			line["createdBy"] = id
		}
		if r.clash != "" {
			skip(r.clash)
			continue
		}
		if author != "" && ids[author] == "" {
			c.Strangers++
		}
		c.Lines = append(c.Lines, line)
		c.SourceIDs = append(c.SourceIDs, d.ID)
		c.Paths = append(c.Paths, d.Path)
	}
	for k, yes := range renamed {
		if yes {
			c.Renamed = append(c.Renamed, k)
		}
	}
	slices.Sort(c.Renamed)
	return c
}

// Refresh is a document that was moved before, as it is on the drop now, with the ids found since in
// their place: it may have changed since it was moved, so it is not converted again. d is what it was
// there. The answers are the line, whether anything is different, and why it cannot be sent, when it
// cannot.
func Refresh(in Collection, now map[string]any, d Doc, ids map[string]string, people map[string]bool) (map[string]any, bool, string) {
	r := newRewriter(ids)
	changed := false
	was, _ := now["id"].(string)
	id := r.text(was)
	line, keys := map[string]any{"id": id}, map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(now)) {
		if !store.ReservedDocKey(k) {
			name, v := r.text(k), r.value(now[k])
			r.taken(keys, name, k)
			line[name] = v
			changed = changed || name != k || !reflect.DeepEqual(v, now[k])
		}
	}
	for _, k := range []string{"createdBy", "createdAt"} {
		if v, ok := now[k]; ok {
			line[k] = v
		}
	}
	if author, _ := personOf(d, in.Path, people); ids[author] != "" {
		line["createdBy"] = ids[author]
	}
	return line, changed || id != was, r.clash
}

// parentOf is the document whose collection d was in, where path has {each}, and those that one is in,
// outermost first.
func parentOf(d Doc, path string) string {
	var in []string
	there := pathSegments(d.Path)
	for i, s := range pathSegments(path) {
		if s == eachSegment && i < len(there) {
			in = append(in, there[i])
		}
	}
	return strings.Join(in, "/")
}

// parentField says which document's collection a document was in.
const parentField = "_parent"

// personField says whose part a document was in, when the collection's name here does not.
const personField = "_person"
