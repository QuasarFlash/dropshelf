package migrate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The kinds of a decision, and the answers each takes. A connector takes a source's name too.
const (
	DecidePrivate        = "private"
	DecideRead           = "read"
	DecideWrite          = "write"
	DecideRule           = "rule"
	DecideOwnerCheck     = "owner-check"
	DecideParam          = "param"
	DecideConnector      = "connector"
	DecideConnectorWrite = "connector-write"
	DecideCapability     = "capability"
	DecidePageSave       = "page-save" // a page that saves what people do into itself
	DecideTool           = "tool"      // what one tool was for, when the owner leaves it out
)

// The answers.
const (
	AnswerAccept   = "accept"
	AnswerOpen     = "open"
	AnswerBrowser  = "browser"
	AnswerShared   = "shared"
	AnswerLeaveOut = "leave-out"
	AnswerRemove   = "remove"
	AnswerNo       = "do-not-migrate"
)

var fixedAnswers = map[string][]string{
	DecidePrivate:        {AnswerBrowser, AnswerShared, AnswerLeaveOut, AnswerNo},
	DecideRead:           {AnswerOpen, AnswerLeaveOut, AnswerNo},
	DecideWrite:          {AnswerAccept, AnswerNo},
	DecideRule:           {AnswerAccept, AnswerNo},
	DecideOwnerCheck:     {AnswerAccept, AnswerNo},
	DecideParam:          {AnswerAccept, AnswerNo},
	DecideConnector:      {AnswerRemove, AnswerNo},
	DecideConnectorWrite: {AnswerAccept, AnswerRemove, AnswerNo},
	DecideCapability:     {AnswerRemove, AnswerNo},
	DecidePageSave:       {AnswerAccept, AnswerRemove, AnswerNo},
	DecideTool:           {AnswerRemove, AnswerNo},
}

var notInID = regexp.MustCompile(`[^a-z0-9_]+`)

// decide adds a decision about a subject and answers its id. Asking the same twice asks once, and
// two subjects that would share an id get two.
func (s *State) decide(kind, subject, about, question string) string {
	base := kind
	if subject = strings.Trim(notInID.ReplaceAllString(strings.ToLower(subject), "-"), "-"); subject != "" {
		base += "-" + subject
	}
	id := base
	for n := 2; ; n++ {
		i := slices.IndexFunc(s.Decisions, func(d Decision) bool { return d.ID == id })
		if i < 0 {
			break
		}
		if s.Decisions[i].About == about {
			return id
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
	s.Decisions = append(s.Decisions, Decision{ID: id, Kind: kind, About: about, Question: question, Answers: slices.Clone(fixedAnswers[kind])})
	return id
}

const (
	selfSegment = "{self}"
	// eachSegment stands for any document that holds a collection. A drop has a limited number of
	// collections, so those inside documents are one here, however many documents there are.
	eachSegment = "{each}"
)

// SpokenPath is a collection's path as a person reads it.
func SpokenPath(path string) string { return spoken.Replace(path) }

var spoken = strings.NewReplacer(selfSegment, "<person>", eachSegment, "<document>")

var (
	collectionName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// notInName are the characters a path can hold and a collection's name here cannot.
	notInName = strings.NewReplacer(".", "_", "~", "_", ":", "_", "@", "_", "+", "_")
)

// FlatName is the name here of the collection at path. A drop's collections hold no others, so a
// path of several becomes one name, without the parts that say whose a document is or what it is in.
func FlatName(path string) (string, error) {
	segments := strings.Split(path, "/")
	if slices.Contains(segments, "") {
		return "", fmt.Errorf("the collection %q has no name a drop can use: a part of its path is empty", path)
	}
	if PrivatePath(path) {
		segments = segments[min(3, len(segments)):]
		if len(segments) == 0 {
			return "private", nil
		}
	}
	segments = slices.DeleteFunc(segments, func(s string) bool { return s == selfSegment || s == eachSegment })
	name := strings.TrimLeft(notInName.Replace(strings.ToLower(strings.Join(segments, "_"))), "_-")
	if !collectionName.MatchString(name) {
		return "", fmt.Errorf("the collection %q has no name a drop can use: a name is at most 64 of a to z, 0 to 9, _ and -", path)
	}
	return name, nil
}

// A claudeAccess is one access rule of an artifact: the least level that reads and writes at path
// and below it. A path that ends in {self} is each person's own part of what is before it.
type claudeAccess struct {
	Path, Read, Write string
	raw               string
	odd               bool // the platform's documentation has no rule like it
}

// of is the path the rule is for, without the {self} at its end that says it is for each person's part.
func (a claudeAccess) of() []string {
	at := pathSegments(a.Path)
	if n := len(at); n > 1 && at[n-1] == selfSegment && (n != 3 || !PrivatePath(a.Path)) {
		return at[:n-1]
	}
	return at
}

// known says whether the rule's path is one, whatever its levels are.
func (a claudeAccess) known() bool {
	s := pathSegments(a.Path)
	return len(s) > 0 && !slices.Contains(s, "") && !slices.Contains(s[:len(s)-1], selfSegment) && s[0] != selfSegment
}

// claudeWho is each level as a person says it.
var claudeWho = map[string]string{
	"view": "everyone who can open it", "interact": "Contributors and up", "admin": "editors and the owner", "owner": "the owner", "self": "the person it belongs to",
}

// claudeLevels are the levels a person can hold, the lowest first. self is one nobody holds.
var claudeLevels = []string{"view", "interact", "admin", "owner", "self"}

func parseAccess(raw []json.RawMessage) ([]claudeAccess, error) {
	var out []claudeAccess
	for _, b := range raw {
		a := claudeAccess{raw: string(b)}
		if err := json.Unmarshal(b, &a); err != nil {
			return nil, err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return nil, err
		}
		_, placed := fields["path"]
		level := func(l string) int { return slices.Index(claudeLevels, l) }
		a.odd = !placed || a.Path != "" && !a.known() || a.Read != "" && level(a.Read) < 0 || a.Write != "" && level(a.Write) < 1 ||
			a.Read != "" && a.Write != "" && level(a.Write) < level(a.Read)
		for name := range fields {
			a.odd = a.odd || !slices.Contains([]string{"path", "read", "write"}, name)
		}
		out = append(out, a)
	}
	// A deeper rule overrides one above it.
	slices.SortStableFunc(out, func(a, b claudeAccess) int {
		return len(pathSegments(a.Path)) - len(pathSegments(b.Path))
	})
	return out, nil
}

func pathSegments(p string) []string {
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// within says whether path is at or below prefix.
func within(path, prefix []string) bool {
	return len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
}

// ownPart is the prefix of the {self} rule that path is under, or at: votes for votes and for
// votes/{self}/notes.
func ownPart(rules []claudeAccess, path []string) ([]string, bool) {
	if PrivatePath(strings.Join(path, "/")) && len(path) > 2 {
		return path[:2], true
	}
	for _, r := range slices.Backward(rules) {
		s := pathSegments(r.Path)
		if n := len(s) - 1; n > 0 && s[n] == selfSegment && within(path, s[:n]) && (len(path) == n || path[n] == selfSegment) {
			return s[:n], true
		}
	}
	return nil, false
}

// An access is who reads and writes a collection on the platform.
type access struct {
	read, write string // for anyone's documents
	own         string // what it takes to write one's own, empty when there is no such part
	hidden      bool   // nobody sees another person's
	rules       []string
	odd         bool // a rule the platform's documentation does not describe
}

func accessOf(rules []claudeAccess, path []string) access {
	a := access{read: "view", write: "interact"}
	prefix, own := ownPart(rules, path)
	opened := false
	top := path
	if own {
		top, a.own = prefix, a.write
	}
	for _, r := range rules {
		s := pathSegments(r.Path)
		if r.odd && !r.known() {
			continue // it is a decision of its own
		}
		mine := own && len(s) == len(prefix)+1 && s[len(s)-1] == selfSegment && within(s, prefix)
		if !mine && !within(top, s) {
			continue
		}
		a.rules = append(a.rules, r.raw)
		a.odd = a.odd || r.odd
		if mine {
			if r.Write != "" {
				a.own = r.Write
			}
			continue
		}
		if r.Read != "" {
			a.read = r.Read
		}
		if r.Write != "" {
			a.write = r.Write
			if own {
				a.own = r.Write // until the {self} rule, which is deeper, says otherwise
			}
		}
		opened = opened || own && len(s) == len(prefix) && r.Read != ""
	}
	a.hidden = own && !opened
	return a
}

// addCollection adds the collection at path, with what its access becomes here and the decision that
// takes.
func (s *State) addCollection(rules []claudeAccess, path string) error {
	name, err := FlatName(path)
	if err != nil {
		return &FolderError{File: "artifact.json", Msg: err.Error()}
	}
	for _, c := range s.Collections {
		if c.Name == name {
			return &FolderError{File: "artifact.json", Msg: fmt.Sprintf("the collections %s and %s would both be called %s in a drop: rename one in the export and its page", c.Path, path, name)}
		}
	}
	a := accessOf(rules, pathSegments(path))
	c := Collection{Path: path, Name: name, Rule: strings.Join(a.rules, ", ")}
	spoken := SpokenPath(path)
	below := strings.Contains(path, selfSegment+"/") && !PrivatePath(path)
	who := claudeWho[a.read]
	if a.hidden {
		who = "the person it belongs to"
	}
	c.Share = a.write == "interact" && (a.own == "" || !a.hidden)
	// What is said of who writes, when something else is asked too.
	writes := ""
	switch {
	case c.Share:
		writes = fmt.Sprintf(" Contributors change every document there: for that, run dropshelf db share %s once the drop exists, and everyone who can open it can.", name)
	case a.own == "" || a.own == "admin" || a.own == "owner":
		writes = " Everyone who can open the drop can also add a document, which only editors or the owner do there."
	}
	ask := func(kind, question string) {
		c.Decision = s.decide(kind, strings.NewReplacer(selfSegment, "", eachSegment, "").Replace(path), "collection "+path, question)
	}
	switch {
	case a.odd:
		ask(DecideRule, fmt.Sprintf("%s has a rule with no counterpart here: %s. In a drop everyone who can open it reads and adds documents, and a document is changed by the one who made it, the drop's owner, its editors and admins. Is that right for %s?", spoken, c.Rule, spoken))
		c.Becomes = "decided by its owner"
	case PrivatePath(path) && (a.hidden || a.read != "view"):
		c.Private, c.Share = true, false
		ask(DecidePrivate, fmt.Sprintf("The page keeps data of each person's own in %s, read by %s there. In a drop everyone who can open it reads every document. Keep it in each visitor's browser (browser), let everyone read it (shared), or leave the feature out (leave-out)?", spoken, who))
		c.Becomes = "not a drop's collection unless its owner says so"
	case a.hidden || a.read != "view":
		ask(DecideRead, fmt.Sprintf("%s is read by %s there. In a drop everyone who can open it reads every document.%s Open it to them (open), or leave the feature out (leave-out)?", spoken, who, writes))
		c.Becomes = "readable by everyone who can open the drop"
	case c.Share:
		ask(DecideWrite, fmt.Sprintf("Contributors change any document in %s there, and Viewers none. Here everyone who can open the drop could: run dropshelf db share %s once the drop exists. Is that right?", spoken, name))
		c.Becomes = "changed by everyone, once dropshelf db share " + name + " is run"
	case below:
		ask(DecideWrite, fmt.Sprintf("%s is a collection inside a document there, changed by the person the document is named after if it is named after one, and by editors or the owner if not. Here they are all in one collection, where everyone who can open the drop can add a document, and the owner, editors and admins can change it. Is that right?", spoken))
		c.Becomes = "one collection for them all, with a field that says whose each document is"
	case a.write == "self":
		ask(DecideWrite, fmt.Sprintf("Nobody can change another person's document in %s there, not even the owner. Here the drop's owner, its editors and admins can. Is that right?", spoken))
		c.Becomes = "each person's own, which the drop's owner, editors and admins can change"
	case a.own == "interact":
		c.Becomes = "each person's own, which the drop's owner, editors and admins can change. Count only the documents whose id is their createdBy: anyone can add one under another id"
	default:
		ask(DecideWrite, fmt.Sprintf("Only editors or the owner write in %s there. Here everyone who can open the drop can add a document, though not change another person's. Is that right?", spoken))
		c.Becomes = "added to by everyone who can open the drop, and changed by the one who made the document, the owner, editors and admins"
	}
	if strings.Contains(path, eachSegment) {
		c.Becomes += ". It is one collection for them all, and " + parentField + " in each document is the id of the document it was inside"
	}
	s.Collections = append(s.Collections, c)
	return nil
}
