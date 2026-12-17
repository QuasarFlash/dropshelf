package migrate

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFlatName(t *testing.T) {
	for path, want := range map[string]string{
		"books": "books", "Books": "books", "votes/{self}": "votes", "data/users/u_x": "private", "data/users/{self}": "private",
		"data/users/u_x/habits/days": "habits_days", "boards/b1/cards": "boards_b1_cards", "v1.items": "v1_items", "_meta": "meta",
	} {
		got, err := FlatName(path)
		require.NoError(t, err, path)
		require.Equal(t, want, got, path)
	}
	for _, path := range []string{"Team Notes", "bøker", strings.Repeat("a", 65), "", "{self}"} {
		_, err := FlatName(path)
		require.ErrorContains(t, err, path)
	}
}

// planOf is the plan of a page with one script and what it declares.
func planOf(t *testing.T, capabilities, js string, more map[string]string) (*State, error) {
	t.Helper()
	files := map[string]string{"artifact.json": `{"source":"claude","capabilities":` + capabilities + `}`, "site/a.js": js}
	for name, text := range more {
		files[name] = text
	}
	f, err := Open(folderOf(t, files))
	require.NoError(t, err)
	return claude{}.Plan(f)
}

func planned(t *testing.T, capabilities, js string) *State {
	t.Helper()
	s, err := planOf(t, capabilities, js, nil)
	require.NoError(t, err)
	return s
}

func decisionIDs(s *State) []string {
	ids := []string{}
	for _, d := range s.Decisions {
		ids = append(ids, d.ID)
	}
	return ids
}

func decision(t *testing.T, s *State, id string) Decision {
	t.Helper()
	for _, d := range s.Decisions {
		if d.ID == id {
			return d
		}
	}
	require.Contains(t, decisionIDs(s), id)
	return Decision{}
}

const useDB = "const db = await claude.use('db'); "

// onRules is the plan of a page that reads the collection board under the rules.
func onRules(t *testing.T, rules string) *State {
	t.Helper()
	return planned(t, `{"db":{"rules":[`+rules+`]}}`, useDB+"db.collection('board').onSnapshot(f)")
}

func TestPlanBookClub(t *testing.T) {
	f, err := Open("testdata/bookclub")
	require.NoError(t, err)
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Equal(t, "claude", s.Source)
	require.Equal(t, ExportAPI, s.Kind)
	require.Len(t, s.Sites, 16)
	for _, x := range s.Sites {
		require.NotEqual(t, KindUnresolved, x.Kind, "%+v", x)
	}

	require.Len(t, s.Collections, 3)
	books, private, votes := s.Collections[0], s.Collections[1], s.Collections[2]
	require.Equal(t, []any{"books", "books", "write-books", false, false}, []any{books.Path, books.Name, books.Decision, books.Share, books.Private})
	require.Equal(t, []any{"data/users/{self}", "private", "private-data-users", false, true}, []any{private.Path, private.Name, private.Decision, private.Share, private.Private})
	require.Equal(t, []any{"votes", "votes", "", false, false}, []any{votes.Path, votes.Name, votes.Decision, votes.Share, votes.Private})
	require.NotEmpty(t, votes.Becomes)
	require.Contains(t, votes.Rule, "votes/{self}")

	require.Equal(t, []string{"owner-check", "private-data-users", "write-asset-uploads", "write-books"}, decisionIDs(s))
	require.Equal(t, []string{"browser", "shared", "leave-out", "do-not-migrate"}, decision(t, s, "private-data-users").Answers)
	require.Equal(t, []string{"accept", "do-not-migrate"}, decision(t, s, "write-books").Answers)
	for _, d := range s.Decisions {
		require.NotEmpty(t, d.Question)
		require.Empty(t, d.Answer)
	}
}

func TestPlanEveryoneWritesNeedsSharing(t *testing.T) {
	for name, rules := range map[string]string{
		"its rule": `{"path":"board","read":"view","write":"interact"}`,
		"no rule, where the platform's own is Contributors write": ``,
		"a rule for everything":                                   `{"path":"","write":"interact"}`,
		"a rule above the one that sets read":                     `{"path":"board","read":"view"}`,
		"each writes their own, and Contributors everyone's":      `{"path":"board","read":"view","write":"interact"},{"path":"board/{self}","write":"interact"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := onRules(t, rules)
			require.Len(t, s.Collections, 1)
			require.True(t, s.Collections[0].Share)
			require.Equal(t, []string{"write-board"}, decisionIDs(s))
			require.Contains(t, s.Decisions[0].Question, "dropshelf db share board")
		})
	}
}

func TestPlanOnlyEditorsWrite(t *testing.T) {
	for _, rules := range []string{
		`{"path":"board","read":"view","write":"admin"}`, `{"path":"board","write":"owner"}`, `{"path":"","write":"admin"}`,
		`{"path":"board","read":"view","write":"admin"},{"path":"board/{self}","write":"admin"}`,
	} {
		s := onRules(t, rules)
		require.False(t, s.Collections[0].Share, rules)
		require.Equal(t, []string{"write-board"}, decisionIDs(s), rules)
		require.Contains(t, s.Decisions[0].Question, "add")
	}
}

func TestPlanEachWritesTheirOwn(t *testing.T) {
	s := onRules(t, `{"path":"board","read":"view","write":"admin"},{"path":"board/{self}","write":"interact"}`)
	require.Empty(t, s.Decisions, "this is what a drop does")
	require.NotEmpty(t, s.Collections[0].Becomes)
}

func TestPlanWriteSelfIsADecision(t *testing.T) {
	s := onRules(t, `{"path":"board","read":"view","write":"self"},{"path":"board/{self}","read":"view","write":"interact"}`)
	require.Equal(t, []string{"write-board"}, decisionIDs(s))
	require.Contains(t, s.Decisions[0].Question, "owner")
	require.False(t, s.Collections[0].Share)
}

func TestPlanUnknownRuleShapeIsQuoted(t *testing.T) {
	for _, rule := range []string{`{"path":"board","read":"interact","write":"view"}`, `{"path":"board","read":"view","write":"team"}`} {
		s := onRules(t, rule)
		require.Equal(t, []string{"rule-board"}, decisionIDs(s))
		require.Contains(t, s.Decisions[0].Question, rule)
		require.Equal(t, "rule-board", s.Collections[0].Decision)
	}
	for _, rule := range []string{
		`{"path":"board/{self}/notes","read":"owner","write":"owner"}`, `{"path":"{self}","read":"owner","write":"owner"}`, `{"write":"admin"}`,
		`{"path":"board/{self}","write":"interact","list":"owner"}`, `{"path":"board//x","write":"admin"}`,
	} {
		s := onRules(t, `{"path":"board","read":"view","write":"owner"},{"path":"board/{self}","write":"interact"},`+rule)
		var quoted bool
		for _, d := range s.Decisions {
			quoted = quoted || d.Kind == DecideRule && strings.Contains(d.Question, rule)
		}
		require.True(t, quoted, rule)
	}
	s := onRules(t, `{"path":"board","read":"view","write":"view"}`)
	require.Equal(t, []string{"rule-board"}, decisionIDs(s))
	// A rule for one document. The collection's own is another.
	s = onRules(t, `{"path":"board/main","read":"owner","write":"owner"}`)
	require.Equal(t, []string{"rule-board-main", "write-board"}, decisionIDs(s))
	require.Contains(t, s.Decisions[0].Question, "read by the owner", "who read it is what changes")
	s = onRules(t, `{"path":"board/main","read":"owner","write":"owner"},{"path":"board/main/cards","read":"view","write":"admin"}`)
	require.Equal(t, []string{"rule-board-main", "write-board", "write-board-main-cards"}, decisionIDs(s), "a collection below the document does not answer for it")
	s = planned(t, `{"db":{"rules":[{"path":"data/editors-only","write":"admin"}]}}`, useDB+"db.collection('data/editors-only/notes').get()")
	require.Equal(t, []string{"write-data-editors-only-notes"}, decisionIDs(s), "nothing is kept at the path itself")
}

func TestPlanReadAboveViewOutsideUsers(t *testing.T) {
	for name, rules := range map[string]string{
		"editors read":         `{"path":"board","read":"admin","write":"admin"}`,
		"a suggestion box":     `{"path":"board","read":"admin","write":"self"},{"path":"board/{self}","read":"view","write":"interact"}`,
		"each reads their own": `{"path":"board/{self}","write":"interact"}`,
		"contributors read":    `{"path":"","read":"interact"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := onRules(t, rules)
			require.Equal(t, []string{"read-board"}, decisionIDs(s))
			require.Equal(t, []string{"open", "leave-out", "do-not-migrate"}, s.Decisions[0].Answers)
			require.Contains(t, s.Decisions[0].Question, "everyone who can open")
		})
	}
	s := onRules(t, `{"path":"board","read":"interact","write":"owner"}`)
	require.Contains(t, s.Decisions[0].Question, "add a document", "reading is not all that widens")
	s = onRules(t, `{"path":"","read":"interact"}`)
	require.True(t, s.Collections[0].Share, "it still needs sharing, whoever reads it")
}

func TestPlanPrivateData(t *testing.T) {
	js := useDB + "db.collection('data/users/' + id + '/lists/x').get(); db.doc('data/users/' + id + '/profile').get()"
	s := planned(t, `{"db":{}}`, js)
	require.Equal(t, []string{"private-data-users", "private-data-users-lists-x"}, decisionIDs(s))
	require.Equal(t, []string{"lists_x", "private"}, []string{s.Collections[1].Name, s.Collections[0].Name})

	s = planned(t, `{"db":{"rules":[{"path":"data/users","read":"view","write":"owner"},{"path":"data/users/{self}","write":"interact"}]}}`, js)
	require.Empty(t, s.Decisions, "a rule that opens it to everyone made it public there too")
	require.False(t, s.Collections[0].Private)

	s = planned(t, `{"db":{"rules":[{"path":"data/users","read":"admin","write":"owner"}]}}`, js)
	require.True(t, s.Collections[0].Private)
}

// Below a {self} rule a person's part is each person's own. A part of another name is not.
func TestPlanTellsAPersonFromADocument(t *testing.T) {
	const votes = `{"path":"votes","read":"view","write":"owner"},{"path":"votes/{self}","write":"interact"}`
	on := func(js, more string) *State {
		return planned(t, `{"db":{"rules":[`+votes+more+`]}}`, useDB+js)
	}
	s := on("db.collection('votes/summary/entries').get()", "")
	require.Equal(t, []string{"write-votes-summary-entries"}, decisionIDs(s))
	s = on("db.collection('votes/' + topic + '/entries').get()", "")
	require.Equal(t, []string{"write-votes-entries"}, decisionIDs(s), "what is built can be anything")
	s = on("db.collection('votes/admin/log').get()", `,{"path":"votes/admin","read":"owner","write":"owner"}`)
	require.Equal(t, []string{"read-votes-admin-log", "rule-votes-admin"}, decisionIDs(s))

	s, err := planOf(t, `{"db":{"rules":[`+votes+`]}}`, "x()", map[string]string{
		"data/votes/config/audit.jsonl": `{"id":"a","data":{}}`, "data/votes/u_test1/notes.jsonl": `{"id":"a","data":{}}`,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"write-votes-audit", "write-votes-notes"}, decisionIDs(s))
}

func TestPlanKeepsPrivateWhatNoRuleOpens(t *testing.T) {
	js := useDB + "db.collection('data/users/' + id).get()"
	s := planned(t, `{"db":{"rules":[{"path":"data/users","write":"owner"},{"path":"data/users/{self}","write":"interact"}]}}`, js)
	require.True(t, s.Collections[0].Private, "the rule says nothing of who reads")
	require.NotContains(t, s.Decisions[0].Question, selfSegment)

	s = planned(t, `{"db":{"rules":[{"path":"data/users/u_test1","read":"view"}]}}`, js)
	require.Equal(t, []string{"private-data-users", "rule-data-users-u_test1"}, decisionIDs(s))
}

func TestPlanFailsOnAFlatNameCollision(t *testing.T) {
	_, err := planOf(t, `{"db":{}}`, useDB+"db.collection('a/x/b').get(); db.collection('a_x_b').get()", nil)
	require.ErrorContains(t, err, "a/x/b")
	require.ErrorContains(t, err, "a_x_b")
	_, err = planOf(t, `{"db":{}}`, useDB+"db.collection('Team Notes').get()", nil)
	require.ErrorContains(t, err, "Team Notes")
}

func TestPlanBuiltPath(t *testing.T) {
	for js, want := range map[string]string{
		"db.doc(prefix + id).get()":                           KindUnresolved,
		"db.collection(name).get()":                           KindUnresolved,
		"db.doc('votes').get()":                               KindUnresolved, // a collection's path
		"db.collection('boards/' + b + '/cards').get()":       KindUnresolved,
		"db.doc('boards/' + b).collection('cards').add(x)":    KindUnresolved,
		"db.doc('books/' + id).get()":                         KindMapped,
		"db.doc('votes/' + id + '/notes/' + n).get()":         KindMapped, // below votes/{self}
		"db.collection('books').doc(id).get()":                KindMapped,
		"db.collection('books').doc().set(x)":                 KindMapped,
		"db.collection('data/users/' + id).doc(d).set(x)":     KindMapped,
		"db.doc(`data/users/${id}/a`).collection('b').add(x)": KindMapped,
		"db.collection('boards/main/cards').get()":            KindMapped, // the only one there is
	} {
		t.Run(js, func(t *testing.T) {
			s := planned(t, `{"db":{"rules":[{"path":"votes","read":"view","write":"owner"},{"path":"votes/{self}","write":"interact"}]}}`, useDB+js)
			last := s.Sites[len(s.Sites)-1]
			require.Equal(t, want, last.Kind, last.Becomes)
			require.Equal(t, want == KindUnresolved, last.Row == "")
			for _, c := range s.Collections {
				require.NotContains(t, c.Path, "*")
			}
		})
	}
}

// A collection can be in the data and nowhere in the code the scan could read.
func TestPlanListsTheCollectionsOfTheData(t *testing.T) {
	s, err := planOf(t, `{"db":{}}`, "x()", map[string]string{
		"data/boards/b1/cards.jsonl": `{"id":"c","data":{}}`,
		"data/_private.jsonl":        `{"id":"d1","path":"data/users/u_x/d1","data":{}}`,
	})
	require.NoError(t, err)
	require.Equal(t, ExportAPI, s.Kind)
	require.Equal(t, []string{"boards/{each}/cards", "data/users/{self}"}, []string{s.Collections[0].Path, s.Collections[1].Path})
}

// Each board there has a collection of cards. A drop holds 50 collections, so here they are one.
func TestPlanPutsTheCollectionsInsideDocumentsInOne(t *testing.T) {
	data := map[string]string{"data/boards/b1/cards.jsonl": `{"id":"c","data":{}}`, "data/boards/b2/cards.jsonl": `{"id":"d","data":{}}`}
	s, err := planOf(t, `{"db":{"rules":[{"path":"boards","read":"view","write":"admin"}]}}`, useDB+"db.collection('boards/' + b + '/cards').get()", data)
	require.NoError(t, err)
	require.Equal(t, []string{"boards", "boards_cards"}, []string{s.Collections[0].Name, s.Collections[1].Name})
	require.Len(t, s.Collections, 2)
	require.Contains(t, s.Collections[1].Becomes, "_parent")
	require.NotEmpty(t, s.Collections[1].Decision)
	last := s.Sites[len(s.Sites)-1]
	require.Contains(t, last.Becomes, "boards_cards")
	require.Contains(t, last.Becomes, "_parent")

	data["artifact.json"], data["site/a.js"] = `{"source":"claude"}`, "x()"
	f, err := Open(folderOf(t, data))
	require.NoError(t, err)
	sets, err := claude{}.Documents(f, s)
	require.NoError(t, err)
	require.Len(t, sets, 1)
	require.Len(t, sets[0].Docs, 2)
	c := Convert(sets[0].Collection, sets[0].Docs, nil, nil)
	require.Equal(t, []any{"b1", "b2"}, []any{c.Lines[0]["_parent"], c.Lines[1]["_parent"]})
}

// A collection the page names is its own, unless the page also reads it as one of many.
func TestPlanKeepsANamedCollectionInsideADocument(t *testing.T) {
	const rule = `{"db":{"rules":[{"path":"boards/main/cards","read":"admin","write":"admin"}]}}`
	s := planned(t, rule, "x()")
	require.Len(t, s.Collections, 1)
	require.Equal(t, "boards_main_cards", s.Collections[0].Name)

	s = planned(t, rule, useDB+"db.collection('boards/main/cards').get(); db.collection('boards/' + b + '/cards').get()")
	require.Len(t, s.Collections, 1)
	require.Equal(t, "boards_cards", s.Collections[0].Name)
	require.True(t, slices.ContainsFunc(s.Decisions, func(d Decision) bool {
		return d.Kind == DecideRule && strings.Contains(d.Question, "boards/main/cards")
	}))
}

func TestPlanCapabilities(t *testing.T) {
	s := planned(t, `{"room":{},"user":{}}`, "const r = await claude.use('room'); r.send(1); (await claude.use('sample')).ask('x')")
	require.Equal(t, []string{"capability-room", "capability-sample"}, decisionIDs(s))
	require.Equal(t, []string{"remove", "do-not-migrate"}, s.Decisions[0].Answers)
}

// A browser saves a file by itself, and Claude's own buttons stay with Claude: nobody has to decide that.
func TestPlanAsksNothingAboutDownloadsAndClaudesButtons(t *testing.T) {
	s := planned(t, `{"downloads":true,"ui":{"claims":"all"}}`, "const d = await claude.use('downloads'); d.save(x); (await claude.use('ui')).share(y)")
	require.Empty(t, s.Decisions)
	require.Equal(t, ExportAPI, s.Kind)
	require.Equal(t, ExportPlain, planned(t, `{"downloads":true,"ui":{"claims":"all"}}`, "x()").Kind)
}

// Only its owner and editors save a page into itself. What a drop saves, everyone who opens it reads and can add to.
func TestPlanAsksWhoSavesThePage(t *testing.T) {
	for _, js := range []string{"(await claude.use('artifact')).publish(html)", "(await claude.use('self')).publish(html)", "x()"} {
		s := planned(t, `{"artifact":{},"self":{}}`, js)
		require.Equal(t, []string{"page-save"}, decisionIDs(s), js)
		require.Equal(t, []string{"accept", "remove", "do-not-migrate"}, s.Decisions[0].Answers)
		require.Contains(t, s.Decisions[0].Question, "its owner and editors")
	}
}

func TestPlanUploads(t *testing.T) {
	js := "const a = await claude.use('assets'); a.upload(f)"
	require.Equal(t, []string{"write-asset-uploads"}, decisionIDs(planned(t, `{"assets":{}}`, js)), "only editors could upload there")
	s := planned(t, `{"assets":{"upload":"interact"}}`, js)
	require.Equal(t, []string{"write-asset-uploads"}, decisionIDs(s), "Viewers could not")
	require.Contains(t, s.Decisions[0].Question, "Contributors")
}

func TestPlanListsConnectorsUnknown(t *testing.T) {
	f, err := Open("testdata/issuedesk")
	require.NoError(t, err)
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Equal(t, []Connector{{Server: "Demo tracker", Tools: []string{"issue_summary", "list_issues"}, State: ConnectorUnknown}}, s.Connectors)
	require.Empty(t, s.Decisions)
}

func TestPlanConnectorCalls(t *testing.T) {
	s := planned(t, `{"mcp":{"servers":[{"server":"Demo tracker","tools":["list_issues"]}]}}`,
		"const m = await claude.use('mcp'); m.callTool('Demo tracker', 'close_issue', {}); const w = await m.server('Wiki'); w.search({}); m.watchTool(name, 't', {}, f)")
	require.Equal(t, []Connector{
		{Server: "Demo tracker", Tools: []string{"close_issue", "list_issues"}, State: ConnectorUnknown},
		{Server: "Wiki", Tools: []string{"search"}, State: ConnectorUnknown},
	}, s.Connectors)
	require.Equal(t, []string{"connector-write-demo-tracker-close_issue", "connector-write-wiki-search"}, decisionIDs(s))
	require.Equal(t, []string{"accept", "remove", "do-not-migrate"}, s.Decisions[0].Answers)
	require.Equal(t, KindUnresolved, s.Sites[len(s.Sites)-1].Kind, "which server it calls is not in the code")
}

func TestPlanTypedStops(t *testing.T) {
	f, err := Open(folderOf(t, map[string]string{"artifact.json": `{"source":"claude","type":"Slides","capabilities":{"db":{}}}`}))
	require.NoError(t, err)
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	require.Equal(t, ExportTyped, s.Kind)
	require.Empty(t, s.Sites)
	require.Empty(t, s.Collections)
	require.Empty(t, s.Decisions)
}

func TestPlanPlain(t *testing.T) {
	f, err := Open("testdata/plain")
	require.NoError(t, err)
	s, err := claude{}.Plan(f)
	require.NoError(t, err)
	want := NewState()
	want.Source, want.Page, want.Kind = "claude", f.Artifact.Slug, ExportPlain
	require.Equal(t, want, s)

	// It declares saved data, and the scan sees no call: that is not a plain page.
	require.Equal(t, ExportAPI, planned(t, `{"db":{}}`, "x()").Kind)
}

func TestPlanRefusesCapabilitiesItCannotRead(t *testing.T) {
	_, err := planOf(t, `["db"]`, "x()", nil)
	require.Equal(t, "artifact.json", folderError(t, err).File)
}
