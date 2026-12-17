package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf comments (design 2026-11-14 sections 1.2 and 1.3).

func TestParseNumbers(t *testing.T) {
	got, err := parseNumbers("4,5, 6,#7,5")
	require.NoError(t, err)
	require.Equal(t, []int{4, 5, 6, 7}, got, "a # is allowed, as people write it; repeats count once")
	for _, bad := range []string{"", "0", "x", "4,,5", "-1", "1.5"} {
		_, err := parseNumbers(bad)
		require.Error(t, err, bad)
	}
}

func TestPinWhere(t *testing.T) {
	require.Equal(t, `on /, the heading "Team lunch"`, pinWhere(&client.Anchor{Path: "/", Tag: "h1", Text: "Team lunch"}))
	require.Equal(t, `on /about, the button "Send"`, pinWhere(&client.Anchor{Path: "/about", Tag: "button", Text: "Send"}))
	require.Equal(t, `on /, the image`, pinWhere(&client.Anchor{Path: "/", Tag: "img"}))
	require.Equal(t, `on /, the section "x"`, pinWhere(&client.Anchor{Path: "/", Tag: "section", Text: "x"}))
	long := pinWhere(&client.Anchor{Path: "/", Tag: "p", Text: strings.Repeat("é", 100)})
	require.Contains(t, long, strings.Repeat("é", 60)+`..."`)
	require.Equal(t, `on /, the page`, pinWhere(&client.Anchor{Path: "/", Tag: "html", Text: "Team lunch Friday at 11:30"}), "a pin on the whole page names no text")
	require.Equal(t, `on /about, the page`, pinWhere(&client.Anchor{Path: "/about", Tag: "body", Text: "x"}))
	require.Empty(t, pinWhere(nil))
	// A selector with an id or a class is shown, to search the page's source for; a path of steps is not.
	require.Equal(t, `on /, the button "Add" (#add)`, pinWhere(&client.Anchor{Path: "/", Tag: "button", Text: "Add", Selector: "#add"}))
	require.Equal(t, `on /, the list item (ul.rows > li:first-child)`, pinWhere(&client.Anchor{Path: "/", Tag: "li", Selector: "ul.rows > li:first-child"}))
	require.Equal(t, `on /, the heading "Team lunch"`, pinWhere(&client.Anchor{Path: "/", Tag: "h1", Text: "Team lunch", Selector: "body > main > div:nth-of-type(2) > h1"}))
	require.Equal(t, `on /, the button`, pinWhere(&client.Anchor{Path: "/", Tag: "button", Selector: "#" + strings.Repeat("a", 60)}), "a long one is left out")
}

func TestPinWhereGroup(t *testing.T) {
	const raw = `{"path":"/","selector":"body","tag":"body","text":"Team lunch","additional":[
		{"path":"/","selector":"#t","tag":"h1","text":"Team lunch"},
		{"path":"/","selector":"#menu","tag":"a","text":"Menu"}
	]}`
	var anchor client.Anchor
	require.NoError(t, json.Unmarshal([]byte(raw), &anchor))
	require.Equal(t, `on /, 3 spots
  the page
  the heading "Team lunch" (#t)
  the link "Menu" (#menu)`, pinWhere(&anchor))
}

func TestReactionLine(t *testing.T) {
	require.Empty(t, reactionLine(nil), "no reactions, no line")
	require.Equal(t, "👍 2  🎉 1", reactionLine([]client.Reaction{
		{Emoji: "thumbsup", Count: 2}, {Emoji: "tada", Count: 1},
	}), "the order the API sends is kept")
	require.Equal(t, "❤️ 3", reactionLine([]client.Reaction{
		{Emoji: "heart", Count: 3}, {Emoji: "eyes", Count: 0},
	}), "a reaction nobody gave is left out")
	require.Equal(t, "wave 1", reactionLine([]client.Reaction{
		{Emoji: "wave", Count: 1},
	}), "a name this build does not know shows as itself, as on the web")
}

const pinOnHeading = `{"path":"/","selector":"#t","tag":"h1","text":"Team lunch","box":{"x":0.1,"y":20,"w":0.5,"h":18},"width":1280}`

// feedback is a drop with two open change requests (#1 pinned on the heading, #2 with a reply),
// conversation (#3), and a third change request (#4); its owner is signed in.
func feedback(t *testing.T) (*realServer, *tenv) {
	t.Helper()
	s := newRealServer(t)
	alice, bob := s.alice(), s.bob()
	s.addDrop(alice, "lunch", map[string]string{"index.html": "<h1>Team lunch</h1>"})
	post := func(tok, body string) map[string]any {
		t.Helper()
		status, b := s.do(tok, "POST", s.URL+"/api/v1/drops/lunch/comments", "application/json", []byte(body))
		require.Equal(t, 201, status, string(b))
		var out map[string]any
		require.NoError(t, json.Unmarshal(b, &out))
		return out
	}
	post(bob, `{"body":"Make the title bigger","changeRequest":true,"anchor":`+pinOnHeading+`}`)
	post(bob, `{"body":"The menu link is broken","changeRequest":true}`)
	post(bob, `{"body":"Love the colours"}`)
	post(bob, `{"body":"Add the date","changeRequest":true}`)
	post(alice, `{"body":"and maybe teal?","parentId":"2"}`)
	e := newTEnv(t)
	s.signIn(e, alice)
	return s, e
}

// open is the drop's open change requests, by number, read from the API.
func openNumbers(t *testing.T, s *realServer) []int {
	t.Helper()
	status, b := s.do(s.alice(), "GET", s.URL+"/api/v1/drops/lunch/comments?openChangeRequests=true", "", nil)
	require.Equal(t, 200, status, string(b))
	var page client.CommentPage
	require.NoError(t, json.Unmarshal(b, &page))
	var out []int
	for _, c := range page.Items {
		out = append(out, *c.Number)
	}
	return out
}

func TestCommentsListsOpenChangeRequests(t *testing.T) {
	_, e := feedback(t)
	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch"), e.err.String())
	out := e.out.String()
	require.Less(t, strings.Index(out, "#2  Bob"), strings.Index(out, "#1  Bob"), "newest activity first:\n%s", out)
	require.Contains(t, out, "change request")
	require.Contains(t, out, `on /, the heading "Team lunch" (#t)`)
	require.Contains(t, out, "Make the title bigger")
	require.Contains(t, out, "↳ Alice")
	require.Contains(t, out, "and maybe teal?")
	require.NotContains(t, out, "Love the colours", "conversation is left out by default")
	require.Contains(t, out, "3 open change requests on lunch.")

	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch", "--all"), e.err.String())
	require.Contains(t, e.out.String(), "Love the colours")

	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch", "--json"), e.err.String())
	var items []client.Comment
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &items))
	require.Len(t, items, 3)
	require.NotNil(t, items[0].Number)
}

func TestCommentsOnADropWithNone(t *testing.T) {
	s := newRealServer(t)
	s.addDrop(s.alice(), "quiet", map[string]string{"index.html": "x"})
	e := newTEnv(t)
	s.signIn(e, s.alice())
	require.Equal(t, ExitOK, e.run("comments", "-d", "quiet"), e.err.String())
	require.Equal(t, "No open change requests on quiet.\n", e.out.String())
	require.Equal(t, ExitOK, e.run("comments", "-d", "quiet", "--all"), e.err.String())
	require.Equal(t, "No comments on quiet.\n", e.out.String())
}

func TestCommentsReplyAndResolve(t *testing.T) {
	s, e := feedback(t)
	require.Equal(t, ExitOK, e.run("comments", "reply", "1", "Made it bigger", "--resolve", "-d", "lunch"), e.err.String())
	require.Contains(t, e.out.String(), "#1")
	require.ElementsMatch(t, []int{2, 4}, openNumbers(t, s))
	require.Equal(t, ExitOK, e.run("comments", "resolve", "2,4", "-d", "lunch"), e.err.String())
	require.Empty(t, openNumbers(t, s))
	require.Equal(t, ExitOK, e.run("comments", "resolve", "4", "--reopen", "-d", "lunch"), e.err.String())
	require.Equal(t, []int{4}, openNumbers(t, s))
	e.stdin = "A long answer\non two lines"
	require.Equal(t, ExitOK, e.run("comments", "reply", "4", "-", "-d", "lunch"), e.err.String())
	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch"), e.err.String())
	require.Contains(t, e.out.String(), "on two lines")
}

func TestCommentsAdd(t *testing.T) {
	s, e := feedback(t)
	require.Equal(t, ExitOK, e.run("comments", "add", "The footer overlaps", "--change-request", "-d", "lunch"), e.err.String())
	require.Equal(t, "Added #5 on lunch, a change request.\n", e.out.String())
	require.ElementsMatch(t, []int{1, 2, 4, 5}, openNumbers(t, s))

	require.Equal(t, ExitOK, e.run("comments", "add", "Nice work", "-d", "lunch"), e.err.String())
	require.Equal(t, "Added #6 on lunch.\n", e.out.String())
	require.ElementsMatch(t, []int{1, 2, 4, 5}, openNumbers(t, s), "a comment without --change-request is conversation")
	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch", "--all"), e.err.String())
	require.Contains(t, e.out.String(), "Nice work")

	require.Equal(t, ExitOK, e.run("comments", "add", "Wrong year in the title", "--change-request", "-d", "lunch", "--json"), e.err.String())
	var c client.Comment
	require.NoError(t, json.Unmarshal(e.out.Bytes(), &c))
	require.Equal(t, 7, *c.Number)
	require.True(t, c.ChangeRequest)

	e.stdin = "A long request\non two lines"
	require.Equal(t, ExitOK, e.run("comments", "add", "-", "--change-request", "-d", "lunch"), e.err.String())
	require.Equal(t, ExitOK, e.run("comments", "-d", "lunch"), e.err.String())
	require.Contains(t, e.out.String(), "on two lines")
}

func TestCommentsAddRefusesEmptyText(t *testing.T) {
	s, e := feedback(t)
	for _, args := range [][]string{{"comments", "add", "-d", "lunch"}, {"comments", "add", "", "-d", "lunch"}, {"comments", "add", "  ", "-d", "lunch"}, {"comments", "add", "a", "b", "-d", "lunch"}} {
		require.Equal(t, ExitUsage, e.run(args...), "%v", args)
	}
	e.stdin = " \n"
	require.Equal(t, ExitUsage, e.run("comments", "add", "-", "-d", "lunch"))
	status, b := s.do(s.alice(), "GET", s.URL+"/api/v1/drops/lunch/comments", "", nil)
	require.Equal(t, 200, status)
	var page client.CommentPage
	require.NoError(t, json.Unmarshal(b, &page))
	require.Len(t, page.Items, 4, "nothing was posted")
}

func TestCommentsRefuseBadNumbers(t *testing.T) {
	s, e := feedback(t)
	require.Equal(t, ExitUsage, e.run("comments", "resolve", "1,99", "-d", "lunch"))
	require.Contains(t, e.err.String(), "99")
	require.ElementsMatch(t, []int{1, 2, 4}, openNumbers(t, s), "nothing is resolved when one number is wrong")
	require.Equal(t, ExitUsage, e.run("comments", "resolve", "3", "-d", "lunch"))
	require.Contains(t, e.err.String(), "not a change request")
	require.Equal(t, ExitOK, e.run("comments", "reply", "3", "Thanks!", "--resolve", "-d", "lunch"), e.err.String())
	require.Contains(t, e.err.String()+e.out.String(), "not a change request")
}

// A reply that went in is said to have gone in when resolving it then fails, so a retry does not
// post it twice.
func TestReplyThenAFailedResolveSaysTheReplyWentIn(t *testing.T) {
	s, e := feedback(t)
	e.http = &http.Client{Transport: failResolve{next: s.HTTP.Transport}}
	require.NotEqual(t, ExitOK, e.run("comments", "reply", "1", "Done", "--resolve", "-d", "lunch"))
	require.Contains(t, e.err.String(), "replied to #1")
	require.Contains(t, e.err.String(), "dropshelf comments resolve 1")
}
