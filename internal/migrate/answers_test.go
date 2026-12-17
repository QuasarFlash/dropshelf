package migrate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func calling(tools ...string) *State {
	s := NewState()
	s.Connectors = []Connector{{Server: "Demo tracker", Tools: tools, State: ConnectorUnknown}}
	return s
}

func TestMatch(t *testing.T) {
	both := []string{"close_issue", "list_issues"}
	for _, c := range []struct {
		name    string
		tools   []string
		sources []InstanceSource
		state   string
		source  string
		asks    string
		answers []string
	}{
		{"one", both, []InstanceSource{{Name: "tracker", Tools: both}, {Name: "wiki", Tools: []string{"search"}}}, ConnectorMatched, "tracker", "", nil},
		{"one, beside one that cannot be read", both, []InstanceSource{{Name: "tracker", Tools: both}, {Name: "wiki", Unread: true}}, ConnectorMatched, "tracker", "", nil},
		{"some of the tools are not enough", both, []InstanceSource{{Name: "tracker", Tools: both[:1]}}, ConnectorNone, "", "admin", []string{"remove", "do-not-migrate"}},
		{"several", both, []InstanceSource{{Name: "a", Tools: both}, {Name: "b", Tools: both}}, ConnectorSeveral, "", "a, b", []string{"a", "b", "remove", "do-not-migrate"}},
		{"none", both, nil, ConnectorNone, "", "close_issue, list_issues", []string{"remove", "do-not-migrate"}},
		{"none that could be read", both, []InstanceSource{{Name: "wiki", Unread: true}}, ConnectorUnknown, "", "", nil},
		{"one that shows some of the tools", both, []InstanceSource{{Name: "tracker", Tools: both[1:]}, {Name: "wiki", Tools: []string{"search"}}}, ConnectorNone, "", "allow close_issue on tracker", []string{"remove", "do-not-migrate"}},
		{"one that refuses a drop", both, []InstanceSource{{Name: "tracker", Tools: both[1:], Blocked: both[:1]}}, ConnectorNone, "", "allow close_issue on tracker", []string{"remove", "do-not-migrate"}},
		{"no tool is named", nil, []InstanceSource{{Name: "tracker", Tools: both}}, ConnectorSeveral, "", "names no tool", []string{"tracker", "remove", "do-not-migrate"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := calling(c.tools...)
			s.Match(c.sources)
			require.Equal(t, c.state, s.Connectors[0].State)
			require.Equal(t, c.source, s.Connectors[0].Source)
			if c.asks == "" {
				require.Empty(t, s.Decisions)
				return
			}
			require.Equal(t, "connector-demo-tracker", s.Decisions[0].ID)
			require.Contains(t, s.Decisions[0].Question, c.asks)
			require.Equal(t, c.answers, s.Decisions[0].Answers)
		})
	}
}

func TestAnswer(t *testing.T) {
	s := calling("list_issues")
	s.Match([]InstanceSource{{Name: "a", Tools: []string{"list_issues"}}, {Name: "b", Tools: []string{"list_issues"}}})
	s.decide(DecideWrite, "votes", "", "Is that right?")
	require.Equal(t, []string{"connector-demo-tracker", "write-votes"}, s.Open())

	require.ErrorContains(t, s.Answer("write-vote", AnswerAccept), "connector-demo-tracker, write-votes")
	require.ErrorContains(t, s.Answer("write-votes", "yes"), "accept, do-not-migrate")
	require.ErrorContains(t, s.Answer("connector-demo-tracker", "c"), "a, b, remove")
	require.Len(t, s.Open(), 2)

	require.NoError(t, s.Answer("write-votes", AnswerAccept))
	require.NoError(t, s.Answer("connector-demo-tracker", "b"))
	require.Empty(t, s.Open())
	require.Equal(t, "b", s.Connectors[0].Source)
	require.NoError(t, s.Answer("connector-demo-tracker", AnswerRemove))
	require.Empty(t, s.Connectors[0].Source, "the feature goes, and the source with it")
	require.Equal(t, ConnectorRemoved, s.Connectors[0].State)
}

func TestKeep(t *testing.T) {
	old := NewState()
	old.Drop, old.IDs["u_test1"], old.Imported["votes"] = "book-club", "M1", []ImportedDoc{{SourceID: "a", Path: "votes/a", ID: "a"}}
	old.decide(DecideWrite, "votes", "", "Only editors write there.")
	old.decide(DecideRule, "board", "", "The rule is A.")
	old.decide(DecideRead, "gone", "", "Gone?")
	for _, id := range old.Open() {
		require.NoError(t, old.Answer(id, old.Decisions[0].Answers[len(old.Decisions[0].Answers)-1]))
	}
	fresh := NewState()
	fresh.decide(DecideWrite, "votes", "", "Only editors write there.")
	fresh.decide(DecideRule, "board", "", "The rule is B.")
	again := fresh.Keep(old)
	require.Len(t, again, 1, "a yes to one rule is not a yes to another")
	require.Contains(t, again[0], "[rule-board]")
	require.Equal(t, []string{"rule-board"}, fresh.Open())
	require.Len(t, fresh.Decisions, 2, "what is no longer asked is gone")
	require.Equal(t, "book-club", fresh.Drop)
	require.Equal(t, old.IDs, fresh.IDs)
	require.Equal(t, old.Imported, fresh.Imported)
}

// Which source answers for a server is found with the instance. A scan that cannot ask it, or that
// finds another list, does not forget what the owner said.
func TestKeepConnectorAnswers(t *testing.T) {
	answered := func(answer string) *State {
		s := calling("list_issues")
		s.Match([]InstanceSource{{Name: "a", Tools: []string{"list_issues"}}, {Name: "b", Tools: []string{"list_issues"}}})
		require.NoError(t, s.Answer("connector-demo-tracker", answer))
		return s
	}
	fresh := calling("list_issues")
	fresh.Match([]InstanceSource{{Name: "a", Unread: true}, {Name: "b", Unread: true}})
	require.Empty(t, fresh.Keep(answered("b")))
	require.Equal(t, ConnectorMatched, fresh.Connectors[0].State)
	require.Equal(t, "b", fresh.Connectors[0].Source)
	require.Empty(t, fresh.Open())

	fresh = calling("list_issues")
	fresh.Match(nil)
	require.Empty(t, fresh.Keep(answered(AnswerRemove)))
	require.Empty(t, fresh.Open())
	require.Len(t, fresh.Decisions, 1)

	require.Equal(t, ConnectorRemoved, fresh.Connectors[0].State)

	// An admin added the source since. The owner still left the feature out.
	fresh = calling("list_issues")
	fresh.Match([]InstanceSource{{Name: "a", Tools: []string{"list_issues"}}})
	require.Empty(t, fresh.Keep(answered(AnswerRemove)))
	require.Equal(t, ConnectorRemoved, fresh.Connectors[0].State)
	require.Empty(t, fresh.Connectors[0].Source)

	// The page calls more than was asked about, with and without the instance.
	for _, asked := range []bool{true, false} {
		fresh = calling("close_issue", "list_issues")
		if asked {
			fresh.Match(nil)
		}
		again := fresh.Keep(answered("b"))
		require.Len(t, again, 1)
		require.Contains(t, again[0], "b")
		require.Empty(t, fresh.Connectors[0].Source)
	}

	old := calling("list_issues")
	old.Match([]InstanceSource{{Name: "a", Tools: []string{"list_issues"}}})
	fresh = calling("list_issues")
	fresh.Keep(old)
	require.Equal(t, "a", fresh.Connectors[0].Source, "found once, and not asked now")
}

// What was found or answered before holds while nothing says otherwise. An instance that answered does.
func TestKeepForgetsASourceThatIsGone(t *testing.T) {
	list := []string{"list_issues"}
	matched := calling(list...)
	matched.Match([]InstanceSource{{Name: "trk", Tools: list}})
	for _, now := range [][]InstanceSource{
		{{Name: "wiki", Unread: true}},
		{{Name: "wiki", Unread: true}, {Name: "trk", Tools: []string{"other"}}},
	} {
		fresh := calling(list...)
		fresh.Match(now)
		fresh.Keep(matched)
		require.Equal(t, ConnectorUnknown, fresh.Connectors[0].State)
	}
	fresh := calling(list...)
	fresh.Match([]InstanceSource{{Name: "trk", Unread: true}})
	fresh.Keep(matched)
	require.Equal(t, "trk", fresh.Connectors[0].Source, "it is there, and only not connected now")

	answered := func(answer string) *State {
		s := calling(list...)
		s.Match([]InstanceSource{{Name: "a", Tools: list}, {Name: "b", Tools: list}, {Name: "c", Tools: []string{"x"}}})
		require.NoError(t, s.Answer("connector-demo-tracker", answer, "a", "b", "c"))
		return s
	}
	for _, now := range [][]InstanceSource{{{Name: "a", Tools: list}}, {{Name: "a", Tools: list}, {Name: "b"}}} {
		fresh = calling(list...)
		fresh.Match(now)
		again := fresh.Keep(answered("b"))
		require.Len(t, again, 1)
		require.Empty(t, fresh.Connectors[0].Source, "the one its owner passed over is not taken for the one they chose")
		require.Equal(t, []string{"connector-demo-tracker"}, fresh.Open())
		require.Contains(t, fresh.Decisions[0].Answers, "a")

		next := calling(list...)
		next.Match(now)
		require.Empty(t, next.Keep(fresh))
		require.Equal(t, []string{"connector-demo-tracker"}, next.Open(), "and still asked at the next scan")
		require.NoError(t, next.Answer("connector-demo-tracker", "a"))
		last := calling(list...)
		last.Match(now)
		require.Empty(t, last.Keep(next))
		require.Equal(t, "a", last.Connectors[0].Source)
		require.Empty(t, last.Open())
	}

	// Offered once, it is held to its tools, also after a scan that could not read it.
	fresh = calling(list...)
	fresh.Match([]InstanceSource{{Name: "a", Tools: list}, {Name: "b", Unread: true}, {Name: "d", Tools: list}})
	require.Empty(t, fresh.Keep(answered("b")))
	next := calling(list...)
	next.Match([]InstanceSource{{Name: "a", Tools: list}, {Name: "b"}})
	require.Len(t, next.Keep(fresh), 1)
	fresh = calling(list...)
	fresh.Match([]InstanceSource{{Name: "a", Tools: list}, {Name: "c", Tools: []string{"x"}}})
	require.Empty(t, fresh.Keep(answered("c")), "its owner named it knowing what the scan said of it")
	require.Equal(t, "c", fresh.Connectors[0].Source)
}

// Two servers whose names make one id are two decisions, and which of them has the plain id depends on
// what else is asked.
func TestKeepTellsServersApart(t *testing.T) {
	two := func(sources ...InstanceSource) *State {
		s := NewState()
		s.Connectors = []Connector{{Server: "Demo Tracker", Tools: []string{"a"}}, {Server: "demo-tracker", Tools: []string{"b"}}}
		s.Match(sources)
		return s
	}
	old := two()
	require.Equal(t, "Demo Tracker", old.Decisions[0].About)
	require.NoError(t, old.Answer(old.Decisions[0].ID, AnswerRemove))

	fresh := two(InstanceSource{Name: "x", Tools: []string{"a"}})
	require.Empty(t, fresh.Keep(old))
	answers := map[string]string{}
	for _, d := range fresh.Decisions {
		answers[d.About] = d.Answer
	}
	require.Equal(t, map[string]string{"Demo Tracker": AnswerRemove, "demo-tracker": ""}, answers)
	require.Len(t, fresh.Open(), 1)
	require.NotEqual(t, fresh.Decisions[0].ID, fresh.Decisions[1].ID)

	fresh = NewState()
	fresh.Connectors = []Connector{{Server: "demo-tracker", Tools: []string{"b"}}}
	fresh.Match(nil)
	require.Empty(t, fresh.Keep(old), "the other has left the page")
	require.Len(t, fresh.Decisions, 1)
	require.Len(t, fresh.Open(), 1)
}
