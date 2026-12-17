package migrate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	ada  = "u_testAda0000000000000001"
	bo   = "u_testBo00000000000000002"
	bo2  = "u_testBo20000000000000003" // who is a member here
	blob = "f1e2d3c4b5a69788f1e2d3c4b5a69788"
)

var (
	someIDs = map[string]string{ada: "M1", bo2: "M2", blob: "A1", "b1": "B1"}
	people  = map[string]bool{ada: true, bo: true, bo2: true}
)

func doc(t *testing.T, path, id, data string) Doc {
	t.Helper()
	d, msg := parseDoc([]byte(`{"id":"` + id + `","data":` + data + `}`))
	require.Empty(t, msg)
	d.Path = path + "/" + id
	return d
}

// at is the collection d is in, as a scan has it: {self} where a person's own part is named after them.
func at(d Doc) Collection {
	path := pathSegments(d.Path)
	path = path[:len(path)-1]
	return Collection{Path: strings.Join(claudeNormal(path, []claudeAccess{{Path: "votes/{self}"}}), "/")}
}

// line converts one document and answers it as it is sent.
func line(t *testing.T, d Doc) string {
	t.Helper()
	c := Convert(at(d), []Doc{d}, someIDs, people)
	require.Empty(t, c.Skipped)
	require.Len(t, c.Lines, 1)
	b, err := json.Marshal(c.Lines[0])
	require.NoError(t, err)
	return string(b)
}

func TestConvert(t *testing.T) {
	for name, c := range map[string]struct{ path, id, data, want string }{
		"a person's own document":         {"votes", ada, `{"book":"b1x"}`, `{"id":"M1","createdBy":"M1","book":"b1x"}`},
		"a person who is not here":        {"votes", bo, `{"book":"b1x"}`, `{"id":"` + bo + `","book":"b1x"}`},
		"a value":                         {"books", "dune", `{"coverId":"` + blob + `","n":1.0}`, `{"id":"dune","coverId":"A1","n":1.0}`},
		"values at any depth":             {"books", "dune", `{"voters":["` + ada + `",{"by":"` + bo + `"}]}`, `{"id":"dune","voters":["M1",{"by":"` + bo + `"}]}`},
		"a key":                           {"books", "dune", `{"votes":{"` + ada + `":true}}`, `{"id":"dune","votes":{"M1":true}}`},
		"an upload's address":             {"books", "dune", `{"cover":"/_blob/` + blob + `"}`, `{"id":"dune","cover":"/_dropshelf/assets/A1"}`},
		"an upload's address in text":     {"books", "dune", `{"html":"<img src=\"https://x.example.com/_blob/` + blob + `\">"}`, `{"id":"dune","html":"<img src=\"/_dropshelf/assets/A1\">"}`},
		"an upload that was not moved":    {"books", "dune", `{"cover":"/_blob/ffff"}`, `{"id":"dune","cover":"/_blob/ffff"}`},
		"a person inside an id":           {"votes", "b9_" + ada, `{}`, `{"id":"b9_M1"}`},
		"a short id only as a whole":      {"books", "b1", `{"ref":"b1","text":"b1 is good"}`, `{"id":"B1","ref":"B1","text":"b1 is good"}`},
		"fields a document cannot hold":   {"books", "dune", `{"id":7,"createdAt":"2026-01-02T00:00:00Z","createdBy":"` + ada + `","rev":1}`, `{"id":"dune","_id":7,"_createdAt":"2026-01-02T00:00:00Z","_createdBy":"M1","_rev":1}`},
		"such a name further in is free":  {"books", "dune", `{"a":{"id":7}}`, `{"id":"dune","a":{"id":7}}`},
		"a person's part":                 {"votes/" + ada + "/notes", "n1", `{}`, `{"id":"n1","createdBy":"M1","_person":"M1"}`},
		"the part of one who is not here": {"votes/" + bo + "/notes", "n1", `{}`, `{"id":"n1","_person":"` + bo + `"}`},
		"another's document in a part":    {"votes/" + ada + "/likes", bo2, `{}`, `{"id":"M2","createdBy":"M2","_person":"M1"}`},
		"a part that is no person's own":  {"boards/" + ada + "/cards", "c1", `{}`, `{"id":"c1"}`},
		"an id inside a longer word":      {"books", "dune", `{"a":"` + ada + `9","b":"x` + ada + `","c":"(` + ada + `)"}`, `{"id":"dune","a":"` + ada + `9","b":"x` + ada + `","c":"(M1)"}`},
		"a person's private part":         {"data/users/" + ada, "b1x", `{"text":"mine"}`, `{"id":"b1x","createdBy":"M1","_person":"M1","text":"mine"}`},
	} {
		t.Run(name, func(t *testing.T) {
			require.JSONEq(t, c.want, line(t, doc(t, c.path, c.id, c.data)))
		})
	}
	require.Contains(t, line(t, doc(t, "a", "b", `{"n":12345678901234567890.0}`)), "12345678901234567890.0", "a number keeps its text")
}

func TestConvertSaysWhichDocumentItWasIn(t *testing.T) {
	c := Convert(Collection{Path: "boards/{each}/lists/{each}/cards"}, []Doc{
		doc(t, "boards/b1x/lists/l1/cards", "c1", `{}`), doc(t, "boards/"+ada+"/lists/l1/cards", "c2", `{"_parent":"mine"}`),
	}, someIDs, people)
	require.Equal(t, "b1x/l1", c.Lines[0]["_parent"])
	require.Equal(t, "M1/l1", c.Lines[1]["__parent"], "a field of the document's own keeps its name")
	require.Equal(t, "mine", c.Lines[1]["_parent"])
}

func TestConvertSaysWhatItRenamed(t *testing.T) {
	c := Convert(Collection{Path: "a"}, []Doc{doc(t, "a", "x", `{"createdAt":1}`), doc(t, "a", "y", `{"createdAt":2,"id":3}`), doc(t, "a", "z", `{}`)}, nil, nil)
	require.Equal(t, []string{"createdAt", "id"}, c.Renamed)
	require.Equal(t, []string{"x", "y", "z"}, c.SourceIDs)
}

func TestConvertKeepsBothOfTwoNames(t *testing.T) {
	c := Convert(Collection{Path: "a"}, []Doc{doc(t, "a", "x", `{"id":1,"_id":2}`)}, nil, nil)
	require.JSONEq(t, `{"id":"x","__id":1,"_id":2}`, func() string { b, _ := json.Marshal(c.Lines[0]); return string(b) }())
}

func TestConvertLeavesOutWhatDoesNotFit(t *testing.T) {
	c := Convert(Collection{Path: "votes/{self}/notes"}, []Doc{
		doc(t, "a", "a:b@c", `{}`), doc(t, "a", "fine", `{}`),
		doc(t, "votes/"+ada+"/notes", "n1", `{}`), doc(t, "votes/"+bo+"/notes", "n1", `{}`),
	}, someIDs, people)
	require.Equal(t, []string{"fine"}, c.SourceIDs)
	require.Len(t, c.Lines, 1)
	require.Len(t, c.Skipped, 3)
	require.Equal(t, "a/a:b@c", c.Skipped[0].Path)
	require.Contains(t, c.Skipped[1].Why, "votes/"+bo+"/notes/n1", "neither is picked over the other")
}

func TestConvertDoesNotChangeItsInput(t *testing.T) {
	d := doc(t, "a", "x", `{"by":["`+ada+`"],"id":1}`)
	first := line(t, d)
	require.Equal(t, first, line(t, d), "a dry run comes before the real one")
}

// Two ids of one member would be one key. Which of the two values stays is not for this to pick.
func TestConvertLeavesOutADocumentWhoseKeysBecomeOne(t *testing.T) {
	ids := map[string]string{ada: "M1", bo: "M1"}
	for _, data := range []string{`{"votes":{"` + ada + `":"yes","` + bo + `":"no"}}`, `{"` + ada + `":1,"M1":2}`, `{"a":[{"` + ada + `":1,"` + bo + `":2}]}`} {
		c := Convert(Collection{Path: "a"}, []Doc{doc(t, "a", "x", data), doc(t, "a", "y", `{}`)}, ids, people)
		require.Equal(t, []string{"y"}, c.SourceIDs, data)
		require.Len(t, c.Skipped, 1)
		require.Contains(t, c.Skipped[0].Why, "M1")
		require.Contains(t, c.Skipped[0].Why, ada)
	}
}
